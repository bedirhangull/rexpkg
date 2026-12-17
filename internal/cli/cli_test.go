package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bedirhangull/rexpkg/internal/gitsrc"
	"github.com/bedirhangull/rexpkg/internal/registry"
	"github.com/bedirhangull/rexpkg/internal/store"
)

// These tests run the real rex config check against a throwaway config
// folder and clone local git repositories. They never touch the person's own
// Rex config and never reload Rex.

type env struct {
	t        *testing.T
	cfg      string // init.lua
	repos    string
	registry string
	bin      string // where commands are linked, when a test passes --bin-dir
	releases string // base address of the test release server
}

func newEnv(t *testing.T) *env {
	t.Helper()
	for _, tool := range []string{"git", "rex"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	root := t.TempDir()
	e := &env{
		t: t, cfg: filepath.Join(root, "config", "init.lua"), repos: filepath.Join(root, "repos"),
		registry: filepath.Join(root, "registry.json"), bin: filepath.Join(root, "bin"),
	}
	os.MkdirAll(filepath.Dir(e.cfg), 0o755)
	os.WriteFile(e.cfg, []byte("rex.bind(\"alt+cmd+1\", \"pane.zoom\")\n"), 0o644)

	old := newFetcher
	newFetcher = func() gitsrc.Fetcher {
		return gitsrc.Fetcher{
			CloneURL: func(repo string) string {
				return "file://" + filepath.Join(e.repos, filepath.Base(repo))
			},
			ReleaseURL: func(repo string) string { return e.releases + "/" + filepath.Base(repo) },
		}
	}
	oldReload := reloadFunc
	reloadFunc = func() error { t.Fatal("tests must not reload Rex"); return nil }
	t.Cleanup(func() { newFetcher, reloadFunc = old, oldReload })
	return e
}

func (e *env) repo(name string, files map[string]string) {
	e.t.Helper()
	dir := filepath.Join(e.repos, name)
	if _, err := os.Stat(dir); err != nil {
		e.git("", "init", "-q", "-b", "main", dir)
	}
	for path, text := range files {
		p := filepath.Join(dir, path)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			e.t.Fatal(err)
		}
	}
	e.git(dir, "add", "-A")
	e.git(dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "change")
}

func (e *env) git(dir string, args ...string) {
	e.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		e.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (e *env) list(entries ...registry.Entry) {
	e.t.Helper()
	data, _ := json.Marshal(registry.Registry{Version: 1, Plugins: entries})
	os.WriteFile(e.registry, data, 0o644)
}

func (e *env) run(args ...string) (string, string, error) {
	var out, errw bytes.Buffer
	args = append(args, "--config", e.cfg, "--registry", e.registry, "--yes")
	err := run(args, "test", &out, &errw)
	return out.String(), errw.String(), err
}

func (e *env) mustRun(args ...string) string {
	e.t.Helper()
	out, errs, err := e.run(args...)
	if err != nil {
		e.t.Fatalf("rexpkg %v: %v\nstdout:\n%s\nstderr:\n%s", args, err, out, errs)
	}
	return out + errs
}

func (e *env) read(rel string) string {
	data, _ := os.ReadFile(filepath.Join(filepath.Dir(e.cfg), rel))
	return string(data)
}

func plugin(id, config string) registry.Entry {
	return registry.Entry{
		ID: id, Name: id, Description: "A plugin used in rexpkg's tests.", Type: "action",
		Repository: "https://github.com/test/" + id, License: "MIT",
		Install: registry.Install{
			Command: "git clone https://github.com/test/" + id + " ~/.config/rex/plugins/" + id,
			Config:  config,
		},
	}
}

const goodPlugin = `local M = {}
function M.setup(opts)
  rex.action{ name = "good_hello", title = "Good Hello", run = function() return { ok = true } end }
  if opts.key then rex.bind(opts.key, "good_hello") end
end
return M
`

func TestInstallUpdateRemove(t *testing.T) {
	e := newEnv(t)
	e.repo("good", map[string]string{"init.lua": goodPlugin, "LICENSE": "MIT"})
	e.repo("bad", map[string]string{"init.lua": "local M = {}\nfunction M.setup() error(\"boom\") end\nreturn M\n"})
	e.repo("single", map[string]string{"lua/single.lua": "return { setup = function() rex.action{ name = \"single_go\", title = \"Go\", run = function() end } end }\n"})
	single := plugin("single", `require("single").setup()`)
	single.Install.Command = "mkdir -p ~/.config/rex && curl -fsSL -o ~/.config/rex/single.lua https://raw.githubusercontent.com/test/single/main/lua/single.lua"
	e.list(
		plugin("good", `require("plugins.good").setup{ key = "alt+cmd+1" }`),
		plugin("bad", `require("plugins.bad").setup()`),
		single,
	)

	if _, _, err := e.run("install", "good"); err == nil || !strings.Contains(err.Error(), "rexpkg init") {
		t.Fatalf("install before init: %v", err)
	}
	e.mustRun("init")
	if n, _ := store.FindRequire(e.read("init.lua"), "rexpkg"); n == 0 {
		t.Fatal("init didn't add require(\"rexpkg\")")
	}

	out := e.mustRun("install", "good")
	for _, want := range []string{"actions: good_hello", "keys:    alt+cmd+1 → good_hello", "alt+cmd+1 is bound by your init.lua and good", "installed good"} {
		if !strings.Contains(out, want) {
			t.Errorf("install output lacks %q:\n%s", want, out)
		}
	}
	if !strings.Contains(e.read("rexpkg/options.lua"), `["good"] = { key = "alt+cmd+1" },`) {
		t.Errorf("options not seeded:\n%s", e.read("rexpkg/options.lua"))
	}
	if e.read("plugins/good/LICENSE") != "MIT" {
		t.Error("plugin files not copied")
	}

	// A plugin whose setup fails is put back completely.
	lockBefore, optionsBefore := e.read("rexpkg/lock.json"), e.read("rexpkg/options.lua")
	_, errs, err := e.run("install", "bad")
	if err == nil || !strings.Contains(errs, "boom") {
		t.Fatalf("bad install: err=%v stderr=%s", err, errs)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(e.cfg), "plugins", "bad")); err == nil {
		t.Error("plugins/bad left behind")
	}
	if e.read("rexpkg/lock.json") != lockBefore || e.read("rexpkg/options.lua") != optionsBefore {
		t.Error("lock or options not restored")
	}

	// A single file becomes plugins/<id>/init.lua.
	out = e.mustRun("install", "single")
	if !strings.Contains(out, "actions: single_go") || e.read("plugins/single/init.lua") == "" {
		t.Errorf("single-file install:\n%s", out)
	}

	out = e.mustRun("doctor")
	for _, want := range []string{"good loaded", "single loaded", "No problems found."} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor lacks %q:\n%s", want, out)
		}
	}

	// Update shows the new commit and swaps the files.
	e.repo("good", map[string]string{"init.lua": strings.Replace(goodPlugin, "Good Hello", "Good Hello Again", 1)})
	out = e.mustRun("update", "good", "--check")
	if !strings.Contains(out, "change") || strings.Contains(e.read("plugins/good/init.lua"), "Again") {
		t.Errorf("update --check:\n%s", out)
	}
	e.mustRun("update", "good")
	if !strings.Contains(e.read("plugins/good/init.lua"), "Again") {
		t.Error("update didn't swap the files")
	}
	if out := e.mustRun("update"); !strings.Contains(out, "good is up to date") {
		t.Errorf("second update:\n%s", out)
	}

	// Local edits block an update or removal without --force.
	os.WriteFile(filepath.Join(filepath.Dir(e.cfg), "plugins", "good", "init.lua"), []byte(goodPlugin+"-- mine\n"), 0o644)
	if out := e.mustRun("list"); !strings.Contains(out, "edited") {
		t.Errorf("list doesn't show the edit:\n%s", out)
	}
	if _, _, err := e.run("remove", "good"); err == nil {
		t.Fatal("removed an edited plugin without --force")
	}
	e.mustRun("remove", "good", "--force")
	if _, err := os.Stat(filepath.Join(filepath.Dir(e.cfg), "plugins", "good")); err == nil {
		t.Error("plugins/good still there")
	}
	if strings.Contains(e.read("rexpkg/init.lua"), `"good"`) {
		t.Error("loader still loads good")
	}
}

func TestRefusesPluginLoadedByHand(t *testing.T) {
	e := newEnv(t)
	e.repo("good", map[string]string{"init.lua": goodPlugin})
	e.list(plugin("good", `require("plugins.good").setup()`))
	e.mustRun("init")
	os.WriteFile(e.cfg, []byte(e.read("init.lua")+"require(\"plugins.good\").setup()\n"), 0o644)
	if _, _, err := e.run("install", "good"); err == nil {
		t.Fatal("installed a plugin init.lua already loads")
	}
}

func TestUnmanagedShowsListingSteps(t *testing.T) {
	e := newEnv(t)
	p := plugin("tool", "")
	p.Type = "integration"
	p.Install = registry.Install{Command: "curl -fsSL https://example.com/install.sh | sh"}
	e.list(p)
	out := e.mustRun("info", "tool")
	if !strings.Contains(out, "rexpkg doesn't install this one") || !strings.Contains(out, "install.sh | sh") {
		t.Errorf("info:\n%s", out)
	}
}
