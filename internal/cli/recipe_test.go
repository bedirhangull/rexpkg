package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bedirhangull/rexpkg/internal/gitsrc"
	"github.com/bedirhangull/rexpkg/internal/registry"
	"github.com/bedirhangull/rexpkg/internal/store"
)

// toolLua is a plugin that needs its helper command: the action only gets
// defined when the path its recipe filled in leads to the command.
const toolLua = `local M = {}
local BINDIR = "@BINDIR@"
function M.setup(opts)
  local f = io.open(BINDIR .. "/tool", "r")
  if not f then error("tool: no command in " .. BINDIR, 0) end
  f:close()
  local part = require("tool.part")
  rex.action{ name = part.name, title = "Tool Go", run = function() return { ok = true } end }
end
return M
`

const toolRecipe = `{
  "module": "tool",
  "files": { "lua/init.lua": "lua/tool/init.lua", "lua/part.lua": "lua/tool/part.lua", "bin/tool": "bin/tool" },
  "bin": ["tool"],
  "replace": { "lua/tool/init.lua": { "@BINDIR@": "{bin}" } },
  "notes": ["Run {bin}/tool doctor once."]
}`

// withRecipe is a listing rexpkg can't follow by itself, an install script,
// with the recipe the registry publishes for it.
func withRecipe(id, recipeJSON string) registry.Entry {
	e := plugin(id, `require("`+id+`").setup{}`)
	e.Type = "integration"
	e.Install.Command = "curl -fsSL https://raw.githubusercontent.com/test/" + id + "/main/install.sh | sh"
	e.Recipe = json.RawMessage(recipeJSON)
	return e
}

func (e *env) lock() *store.Lock {
	e.t.Helper()
	l, err := store.ReadLock(filepath.Join(filepath.Dir(e.cfg), "rexpkg", "lock.json"))
	if err != nil {
		e.t.Fatal(err)
	}
	return l
}

func TestRecipeInstallUpdateRemove(t *testing.T) {
	e := newEnv(t)
	e.repo("tool", map[string]string{
		"lua/init.lua": toolLua,
		"lua/part.lua": "return { name = \"tool_go\" }\n",
		"bin/tool":     "#!/bin/sh\necho tool\n",
		"install.sh":   "#!/bin/sh\nexit 1\n",
		"LICENSE":      "MIT",
	})
	e.list(withRecipe("tool", toolRecipe))
	e.mustRun("init")
	dir := filepath.Dir(e.cfg)
	link := filepath.Join(e.bin, "tool")
	command := filepath.Join(dir, "plugins", "tool", "bin", "tool")

	if out := e.mustRun("info", "tool"); !strings.Contains(out, `require("tool").setup(options)`) || !strings.Contains(out, "links these commands") {
		t.Fatalf("info doesn't describe the recipe:\n%s", out)
	}

	// Without a bin folder the plugin installs, and nothing is linked.
	out := e.mustRun("install", "tool")
	if !strings.Contains(out, "actions: tool_go") || !strings.Contains(out, "links:   none for tool") {
		t.Fatalf("install without a bin folder:\n%s", out)
	}
	if !strings.Contains(out, "note: Run "+filepath.Join(dir, "plugins", "tool", "bin")+"/tool doctor once.") {
		t.Fatalf("the recipe's note wasn't shown with the folder filled in:\n%s", out)
	}
	if fileExists(link) {
		t.Fatal("a command was linked though no bin folder was given")
	}
	if fileExists(filepath.Join(dir, "plugins", "tool", "install.sh")) {
		t.Fatal("a file the recipe doesn't name was copied")
	}
	if st, err := os.Stat(command); err != nil || st.Mode().Perm()&0o111 == 0 {
		t.Fatalf("the command isn't executable: %v %v", st, err)
	}
	if !strings.Contains(e.read("rexpkg/init.lua"), `load_plugin("tool", "tool", true)`) {
		t.Fatalf("loader doesn't add the plugin's Lua root:\n%s", e.read("rexpkg/init.lua"))
	}
	if l := e.lock(); l.Version != 2 || l.Get("tool").Recipe == "" || len(l.Get("tool").Links) != 0 {
		t.Fatalf("lock = %+v", l)
	}
	e.mustRun("remove", "tool")
	if l := e.lock(); l.Version != 1 {
		t.Fatalf("lock version after removing the only recipe plugin = %d", l.Version)
	}

	// With one, the command is linked, and a name already taken is left alone.
	os.MkdirAll(e.bin, 0o755)
	os.WriteFile(link, []byte("mine"), 0o755)
	out = e.mustRun("install", "tool", "--bin-dir", e.bin)
	if !strings.Contains(out, "already exists and rexpkg didn't put it there") {
		t.Fatalf("no warning about the name that was taken:\n%s", out)
	}
	if data, _ := os.ReadFile(link); string(data) != "mine" {
		t.Fatal("rexpkg replaced a file it didn't make")
	}
	e.mustRun("remove", "tool")
	if data, _ := os.ReadFile(link); string(data) != "mine" {
		t.Fatal("remove deleted a file rexpkg didn't make")
	}
	os.Remove(link)

	out = e.mustRun("install", "tool", "--bin-dir", e.bin)
	if to, err := os.Readlink(link); err != nil || to != command {
		t.Fatalf("link = %q, %v, want %s\n%s", to, err, command, out)
	}
	if l := e.lock().Get("tool"); len(l.Links) != 1 || l.Links[0].Path != link {
		t.Fatalf("lock links = %+v", l.Links)
	}
	if out := e.mustRun("doctor"); !strings.Contains(out, "tool loaded") {
		t.Fatalf("doctor:\n%s", out)
	}

	// A new commit updates, and the link stays.
	e.repo("tool", map[string]string{"lua/part.lua": "return { name = \"tool_went\" }\n"})
	out = e.mustRun("update")
	if !strings.Contains(out, "✓ updated tool") || !strings.Contains(out, "actions: tool_went") {
		t.Fatalf("update:\n%s", out)
	}
	if to, _ := os.Readlink(link); to != command {
		t.Fatalf("the link was lost in the update: %q", to)
	}

	// A new recipe installs again though the code didn't move, and takes
	// away the link of a command the plugin no longer has.
	e.repo("tool", map[string]string{"bin/tool2": "#!/bin/sh\n"})
	e.mustRun("update")
	changed := strings.Replace(toolRecipe, `"bin": ["tool"]`, `"bin": ["tool2"]`, 1)
	changed = strings.Replace(changed, `"bin/tool": "bin/tool" }`, `"bin/tool": "bin/tool", "bin/tool2": "bin/tool2" }`, 1)
	e.list(withRecipe("tool", changed))
	out = e.mustRun("update")
	if !strings.Contains(out, "the registry changed how it's installed") || !strings.Contains(out, "links:   tool2") {
		t.Fatalf("update after a recipe change:\n%s", out)
	}
	if fileExists(link) || !fileExists(filepath.Join(e.bin, "tool2")) {
		t.Fatal("links don't follow the new recipe")
	}
	if out := e.mustRun("update"); !strings.Contains(out, "up to date") {
		t.Fatalf("second update:\n%s", out)
	}

	// A plugin that moved on from its recipe fails cleanly and stays as it was.
	e.repo("tool", map[string]string{"lua/init.lua": strings.Replace(toolLua, "@BINDIR@", "@BIN@", 1)})
	_, _, err := e.run("update")
	if err == nil {
		t.Fatal("an update the recipe no longer fits went through")
	}
	if !strings.Contains(e.read("plugins/tool/lua/tool/part.lua"), "tool_went") || !fileExists(filepath.Join(e.bin, "tool2")) {
		t.Fatal("the failed update didn't leave the plugin as it was")
	}

	e.mustRun("remove", "tool")
	if fileExists(filepath.Join(e.bin, "tool2")) || fileExists(filepath.Join(dir, "plugins", "tool")) {
		t.Fatal("remove left the link or the folder behind")
	}
	if strings.Contains(e.read("rexpkg/init.lua"), `"tool"`) {
		t.Fatal("remove left the plugin in the loader")
	}
}

func TestRecipeRefusesACopyInstalledByHand(t *testing.T) {
	e := newEnv(t)
	e.repo("tool", map[string]string{"lua/init.lua": toolLua, "lua/part.lua": "return { name = \"tool_go\" }\n", "bin/tool": "#!/bin/sh\n"})
	e.list(withRecipe("tool", toolRecipe))
	e.mustRun("init")
	byHand := filepath.Join(filepath.Dir(e.cfg), "tool", "init.lua")
	os.MkdirAll(filepath.Dir(byHand), 0o755)
	os.WriteFile(byHand, []byte("return { setup = function() end }\n"), 0o644)

	_, _, err := e.run("install", "tool")
	if err == nil {
		t.Fatal("installed beside a copy Rex would load instead")
	}
	if fileExists(filepath.Join(filepath.Dir(e.cfg), "plugins", "tool")) {
		t.Fatal("a refused install left files behind")
	}
}

func TestRecipeDoesNotShadowACommandOnPath(t *testing.T) {
	e := newEnv(t)
	// "sh" is on every PATH these tests run with.
	e.repo("tool", map[string]string{"lua/tool.lua": "return { setup = function() end }\n", "bin/sh": "#!/bin/sh\n"})
	e.list(withRecipe("tool", `{"module":"tool","bin":["sh"]}`))
	e.mustRun("init")

	out := e.mustRun("install", "tool", "--bin-dir", e.bin)
	if !strings.Contains(out, "is already on your PATH, so rexpkg didn't link another sh") {
		t.Fatalf("no warning about the command already on PATH:\n%s", out)
	}
	if fileExists(filepath.Join(e.bin, "sh")) {
		t.Fatal("linked a command that would shadow one already on PATH")
	}
	e.mustRun("remove", "tool")
	e.mustRun("install", "tool", "--bin-dir", e.bin, "--force")
	if !fileExists(filepath.Join(e.bin, "sh")) {
		t.Fatal("--force didn't link it")
	}
}

func TestRecipeNewerThanRexpkg(t *testing.T) {
	e := newEnv(t)
	e.list(withRecipe("tool", `{"module":"tool","something_new":true}`))
	e.mustRun("init")
	_, _, err := e.run("install", "tool")
	if err == nil {
		t.Fatal("installed from a recipe it can't read")
	}
	if out := e.mustRun("info", "tool"); !strings.Contains(out, "newer than this rexpkg") || !strings.Contains(out, "install.sh") {
		t.Fatalf("info doesn't say why, or doesn't fall back to the listing's steps:\n%s", out)
	}
}

func tarball(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		mode := int64(0o644)
		if strings.Contains(name, "/bin/") {
			mode = 0o755
		}
		tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

// builtLua needs the program its options point at, as a plugin that ships a
// built binary does: setup runs it, and fails without the right answer.
const builtLua = `local M = {}
function M.setup(opts)
  local r = rex.exec({ opts.binary, "protocol" }, { timeout = 5 })
  local have = r and r.ok and (r.stdout or ""):match("%d+")
  if not have then error("built: " .. tostring(opts.binary) .. " didn't answer", 0) end
  rex.action{ name = "built_v" .. have, title = "Built", run = function() end }
end
return M
`

func TestReleaseInstallAndUpdate(t *testing.T) {
	e := newEnv(t)
	latest := "v1.0.0"
	files := map[string][]byte{}
	publish := func(tag, answer string) {
		asset := tag + "/built-" + tag + "-testos-testarch.tar.gz"
		files[asset] = tarball(t, map[string]string{
			"built/lua/built/init.lua": builtLua,
			"built/bin/built":          "#!/bin/sh\necho " + answer + "\n",
			"built/LICENSE":            "MIT",
		})
		sum := sha256.Sum256(files[asset])
		files[tag+"/SHA256SUMS"] = []byte(hex.EncodeToString(sum[:]) + "  " + filepath.Base(asset) + "\n")
	}
	publish("v1.0.0", "1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const base = "/built/releases/"
		switch {
		case r.URL.Path == base+"latest":
			http.Redirect(w, r, base+"tag/"+latest, http.StatusFound)
		case strings.HasPrefix(r.URL.Path, base+"download/"):
			if data, ok := files[strings.TrimPrefix(r.URL.Path, base+"download/")]; ok {
				w.Write(data)
				return
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e.releases = srv.URL
	old := gitsrc.Platform
	gitsrc.Platform = func() (string, string) { return "testos", "testarch" }
	defer func() { gitsrc.Platform = old }()

	e.list(withRecipe("built", `{
	  "module": "built",
	  "release": { "asset": "built-{tag}-{os}-{arch}.tar.gz", "checksums": "SHA256SUMS", "strip": 1 },
	  "options": "{ binary = \"{bin}/built\" }"
	}`))
	e.mustRun("init")
	dir := filepath.Dir(e.cfg)

	out := e.mustRun("install", "built")
	if !strings.Contains(out, "at v1.0.0") || !strings.Contains(out, "actions: built_v1") {
		t.Fatalf("install from a release:\n%s", out)
	}
	if !strings.Contains(e.read("rexpkg/options.lua"), `binary = "`+filepath.Join(dir, "plugins", "built", "bin")+`/built"`) {
		t.Fatalf("options don't point at the program:\n%s", e.read("rexpkg/options.lua"))
	}
	l := e.lock().Get("built")
	if l.Tag != "v1.0.0" || l.Commit != "" || len(l.Digest) != 64 || l.Source.Ref != "" {
		t.Fatalf("lock = %+v", l)
	}
	if out := e.mustRun("list"); !strings.Contains(out, "v1.0.0") {
		t.Fatalf("list:\n%s", out)
	}
	if out := e.mustRun("update"); !strings.Contains(out, "built is up to date (v1.0.0)") {
		t.Fatalf("update with nothing new:\n%s", out)
	}

	publish("v1.1.0", "2")
	latest = "v1.1.0"
	out = e.mustRun("update")
	if !strings.Contains(out, "v1.0.0 → v1.1.0") || !strings.Contains(out, "/releases/tag/v1.1.0") || !strings.Contains(out, "actions: built_v2") {
		t.Fatalf("update to a new release:\n%s", out)
	}

	// A release whose archive doesn't match its checksum changes nothing.
	publish("v1.2.0", "3")
	files["v1.2.0/SHA256SUMS"] = []byte(strings.Repeat("0", 64) + "  built-v1.2.0-testos-testarch.tar.gz\n")
	latest = "v1.2.0"
	if _, _, err := e.run("update"); err == nil {
		t.Fatal("updated to an archive that doesn't match its checksum")
	}
	if l := e.lock().Get("built"); l.Tag != "v1.1.0" {
		t.Fatalf("lock moved to %s after a refused update", l.Tag)
	}

	// --ref pins a release.
	e.mustRun("remove", "built")
	out = e.mustRun("install", "built", "--ref", "v1.0.0")
	if !strings.Contains(out, "at v1.0.0") {
		t.Fatalf("install --ref:\n%s", out)
	}
	if out := e.mustRun("update"); !strings.Contains(out, "up to date (v1.0.0)") {
		t.Fatalf("a pinned release moved:\n%s", out)
	}
}
