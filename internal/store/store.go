// Package store keeps rexpkg's files inside a Rex configuration folder:
//
//	init.lua              the person's own file; rexpkg adds require("rexpkg") once
//	rexpkg/init.lua       the loader, generated from the lock file
//	rexpkg/options.lua    plugin options, the person's to edit
//	rexpkg/lock.json      what is installed, from which commit
//	plugins/<id>/         each plugin rexpkg installed
//
// A plugin installed from a registry recipe keeps its Lua in plugins/<id>/lua
// and its commands in plugins/<id>/bin. rexpkg links those commands into a
// bin folder, ~/.local/bin unless told otherwise.
package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/bedirhangull/rexpkg/internal/recipe"
)

// Paths are the files rexpkg reads and writes for one Rex configuration.
type Paths struct {
	Config  string // init.lua
	Dir     string // the folder init.lua is in
	PkgDir  string // <dir>/rexpkg
	Loader  string // <dir>/rexpkg/init.lua
	Options string // <dir>/rexpkg/options.lua
	Lock    string // <dir>/rexpkg/lock.json
	Plugins string // <dir>/plugins
}

// DefaultConfigPath finds init.lua the way Rex does: REX_CONFIG when it is
// set, otherwise rex/init.lua in the account's configuration folder.
func DefaultConfigPath() (string, error) {
	if v := os.Getenv("REX_CONFIG"); v != "" {
		return Expand(v)
	}
	if runtime.GOOS == "windows" {
		if v := os.Getenv("AppData"); v != "" {
			return filepath.Join(v, "rex", "init.lua"), nil
		}
	}
	if v := os.Getenv("XDG_CONFIG_HOME"); v != "" {
		return filepath.Join(v, "rex", "init.lua"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "rex", "init.lua"), nil
}

// Expand turns a leading ~/ into the home folder and makes the path absolute.
func Expand(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, p[1:])
	}
	return filepath.Abs(p)
}

// For returns the paths for the init.lua at config.
func For(config string) Paths {
	dir := filepath.Dir(config)
	pkg := filepath.Join(dir, "rexpkg")
	return Paths{
		Config:  config,
		Dir:     dir,
		PkgDir:  pkg,
		Loader:  filepath.Join(pkg, "init.lua"),
		Options: filepath.Join(pkg, "options.lua"),
		Lock:    filepath.Join(pkg, "lock.json"),
		Plugins: filepath.Join(dir, "plugins"),
	}
}

// PluginDir is where a plugin is installed.
func (p Paths) PluginDir(id string) string { return filepath.Join(p.Plugins, id) }

// SameFile reports whether a and b name the same file, following symlinks.
// Files that do not exist are compared by their cleaned paths.
func SameFile(a, b string) bool {
	if ra, err := filepath.EvalSymlinks(a); err == nil {
		a = ra
	}
	if rb, err := filepath.EvalSymlinks(b); err == nil {
		b = rb
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// Locked is one installed plugin.
type Locked struct {
	ID         string        `json:"id"`
	Repository string        `json:"repository"`
	Commit     string        `json:"commit"`
	Source     recipe.Source `json:"source"`
	Module     string        `json:"module"`
	Files      string        `json:"files"` // HashTree of plugins/<id> right after rexpkg wrote it
	Installed  time.Time     `json:"installed"`
	Updated    *time.Time    `json:"updated,omitempty"`

	// The rest is set for a plugin installed from a registry recipe.

	// Recipe is the hash of the recipe that arranged the files.
	Recipe string `json:"recipe,omitempty"`
	// Tag and Digest are the release and the SHA-256 of its archive, for a
	// plugin installed from one. Commit is empty then.
	Tag    string `json:"tag,omitempty"`
	Digest string `json:"digest,omitempty"`
	// Links are the commands rexpkg linked into a bin folder.
	Links []Link `json:"links,omitempty"`
}

// Link is one command linked into a bin folder: Path is the link, and it
// points at plugins/<id>/bin/<Name>.
type Link struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// Arranged reports whether a registry recipe arranged the plugin's files,
// so its Lua is under plugins/<id>/lua.
func (l Locked) Arranged() bool {
	return l.Source.Kind == recipe.Tree || l.Source.Kind == recipe.Release
}

// At names the version that is installed: the release tag, or the short commit.
func (l Locked) At() string {
	if l.Tag != "" {
		return l.Tag
	}
	if len(l.Commit) > 7 {
		return l.Commit[:7]
	}
	return l.Commit
}

// Lock is rexpkg/lock.json. Plugins load in the order they appear.
//
// The file is version 1 until a plugin installed from a recipe is in it, and
// version 2 from then on, so a rexpkg from before recipes says it is too old
// instead of writing a loader that leaves those plugins out.
type Lock struct {
	Version int      `json:"version"`
	Plugins []Locked `json:"plugins"`
}

// ReadLock reads the lock file. A missing file is an empty lock.
func ReadLock(path string) (*Lock, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return &Lock{Version: 1, Plugins: []Locked{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var l Lock
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if l.Version != 1 && l.Version != 2 {
		return nil, fmt.Errorf("%s is version %d and this rexpkg reads versions 1 and 2: update rexpkg", path, l.Version)
	}
	if l.Plugins == nil {
		l.Plugins = []Locked{}
	}
	return &l, nil
}

// Encode returns the lock file's text.
func (l *Lock) Encode() []byte {
	l.Version = 1
	for _, p := range l.Plugins {
		if p.Arranged() {
			l.Version = 2
		}
	}
	data, _ := json.MarshalIndent(l, "", "  ")
	return append(data, '\n')
}

// Get returns the plugin with this id, or nil.
func (l *Lock) Get(id string) *Locked {
	for i := range l.Plugins {
		if l.Plugins[i].ID == id {
			return &l.Plugins[i]
		}
	}
	return nil
}

// Put adds a plugin, or replaces the one with the same id in place.
func (l *Lock) Put(p Locked) {
	for i := range l.Plugins {
		if l.Plugins[i].ID == p.ID {
			l.Plugins[i] = p
			return
		}
	}
	l.Plugins = append(l.Plugins, p)
}

// Remove drops a plugin and reports whether it was there.
func (l *Lock) Remove(id string) bool {
	for i := range l.Plugins {
		if l.Plugins[i].ID == id {
			l.Plugins = append(l.Plugins[:i], l.Plugins[i+1:]...)
			return true
		}
	}
	return false
}

// ReportEnv names the environment variable that makes the loader write a
// report of what it loaded. rexpkg sets it when it runs rex config check.
const ReportEnv = "REXPKG_REPORT"

const loaderHead = `-- Generated by rexpkg from rexpkg/lock.json. Don't edit it: rexpkg rewrites
-- this file whenever it installs, updates or removes a plugin.
--
-- Each plugin loads on its own, so one that fails leaves the others working.
-- ` + "`rexpkg doctor`" + ` shows why a plugin failed. Plugin options are in
-- rexpkg/options.lua.

local report = { plugins = {} }

local ok, options = pcall(require, "rexpkg.options")
if not ok then
  report.options_error = tostring(options)
  options = {}
elseif type(options) ~= "table" then
  report.options_error = "rexpkg/options.lua must return a table"
  options = {}
end

-- The folder init.lua is in, worked out from where this file is.
local here = debug.getinfo(1, "S").source:gsub("^@", ""):match("^(.*)[/\\]rexpkg[/\\]init%.lua$")

-- A plugin installed from a registry recipe keeps its Lua in
-- plugins/<id>/lua, which goes on package.path after your own folders.
local function add_root(id)
  if not here then error("rexpkg couldn't work out which folder its loader is in", 0) end
  local root = here .. "/plugins/" .. id .. "/lua/"
  if not package.path:find(root, 1, true) then
    package.path = package.path .. ";" .. root .. "?.lua;" .. root .. "?/init.lua"
  end
end

local function load_plugin(id, module, root)
  local loaded, err = pcall(function()
    if root then add_root(id) end
    local plugin = require(module)
    if type(plugin) == "table" and type(plugin.setup) == "function" then
      plugin.setup(options[id] or {})
    end
  end)
  report.plugins[#report.plugins + 1] = { id = id, ok = loaded, error = (not loaded) and tostring(err) or nil }
end

`

const loaderTail = `
local report_path = os.getenv("` + ReportEnv + `")
if report_path then
  report.bindings = {}
  for _, b in ipairs(rex.bindings()) do
    report.bindings[#report.bindings + 1] = { key = b.key, mode = b.mode, action = b.action, source = b.source }
  end
  local file = io.open(report_path, "w")
  if file then
    file:write(rex.json.encode(report))
    file:close()
  end
end
`

// Loader returns the text of rexpkg/init.lua for this lock.
func Loader(l *Lock) string {
	var b strings.Builder
	b.WriteString(loaderHead)
	for _, p := range l.Plugins {
		if p.Arranged() {
			fmt.Fprintf(&b, "load_plugin(%s, %s, true)\n", luaString(p.ID), luaString(p.Module))
			continue
		}
		fmt.Fprintf(&b, "load_plugin(%s, %s)\n", luaString(p.ID), luaString(p.Module))
	}
	if len(l.Plugins) == 0 {
		b.WriteString("-- No plugins yet. Install one with: rexpkg install <id>\n")
	}
	b.WriteString(loaderTail)
	return b.String()
}

func luaString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `"` + r.Replace(s) + `"`
}

// InitialOptions is the text of a new rexpkg/options.lua.
const InitialOptions = `-- Options for the plugins rexpkg installed, by plugin id. This file is yours:
-- rexpkg adds an entry when it installs a plugin and never changes one after.
-- ` + "`rexpkg info <id>`" + ` links to each plugin, whose README lists its options.
return {
}
`

// HasOption reports whether options.lua already has an entry for id.
func HasOption(text, id string) bool {
	q := regexp.QuoteMeta(id)
	if regexp.MustCompile(`(?m)^[^\n-]*\[\s*["']` + q + `["']\s*\]\s*=`).MatchString(text) {
		return true
	}
	ident := regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(id)
	return ident && regexp.MustCompile(`(?m)^\s*`+q+`\s*=`).MatchString(text)
}

// AddOption inserts ["id"] = table before the closing brace of the table
// options.lua returns.
func AddOption(text, id, table string) (string, error) {
	end := strings.LastIndexByte(text, '}')
	if end < 0 {
		return "", errors.New("rexpkg/options.lua has no table to add to")
	}
	at, lineStart := end, false
	if ls := strings.LastIndexByte(text[:end], '\n'); ls >= 0 && strings.TrimSpace(text[ls+1:end]) == "" {
		at, lineStart = ls+1, true
	}
	before := text[:at]
	trimmed := strings.TrimRight(before, " \t\r\n")
	if trimmed != "" {
		last := trimmed[len(trimmed)-1]
		if last != '{' && last != ',' && last != ';' && !lastLineIsComment(trimmed) {
			before = trimmed + "," + before[len(trimmed):]
		}
	}
	entry := "  [" + luaString(id) + "] = " + table + ",\n"
	if !lineStart {
		entry = "\n" + entry
	}
	return before + entry + text[at:], nil
}

func lastLineIsComment(s string) bool {
	line := s[strings.LastIndexByte(s, '\n')+1:]
	return strings.HasPrefix(strings.TrimSpace(line), "--")
}

// FindRequire returns the first line of text that requires module outside a
// comment, with its 1-based number, or 0 when none does.
func FindRequire(text, module string) (int, string) {
	re := regexp.MustCompile(`\brequire\s*\(?\s*["']` + regexp.QuoteMeta(module) + `["']`)
	for i, line := range strings.Split(text, "\n") {
		code := line
		if k := strings.Index(code, "--"); k >= 0 {
			code = code[:k]
		}
		if re.MatchString(code) {
			return i + 1, strings.TrimSpace(line)
		}
	}
	return 0, ""
}

// HashTree hashes every file under dir, by relative path and content.
func HashTree(dir string) (string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)
	h := sha256.New()
	for _, p := range files {
		rel, _ := filepath.Rel(dir, p)
		io.WriteString(h, filepath.ToSlash(rel))
		h.Write([]byte{0})
		f, err := os.Open(p)
		if err != nil {
			return "", err
		}
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil {
			return "", err
		}
		h.Write([]byte{0})
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// WriteFileAtomic writes data to a temporary file beside path, then renames it.
func WriteFileAtomic(path string, data []byte, perm fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, perm); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
