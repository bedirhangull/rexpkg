// Package recipe works out how rexpkg installs a listed plugin.
//
// The registry does not yet say in a machine-readable way where a plugin's
// Lua lives. Until it does, rexpkg reads the listing's own install steps,
// and only follows the two simple shapes it can be sure about:
//
//   - git clone <the plugin's repository> ~/.config/rex/...
//   - curl one .lua file from the plugin's repository on raw.githubusercontent.com
//
// with an init.lua line that is a plain require("...").setup(...). Anything
// else, such as an install script, is left to the listing's own steps.
// rexpkg never runs a listing's commands: it only reads where the code is.
package recipe

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/bedirhangull/rexpkg/internal/registry"
)

// Kind is what rexpkg copies out of a plugin's repository.
type Kind string

const (
	// Dir copies a folder (the repository root, or the listing's path)
	// that has an init.lua.
	Dir Kind = "dir"
	// File copies one Lua file and installs it as init.lua.
	File Kind = "file"
)

// Source is where a plugin's Lua is inside its repository.
type Source struct {
	Kind Kind   `json:"kind"`
	Path string `json:"path,omitempty"` // folder or file inside the repository; "" is the root
	Ref  string `json:"ref,omitempty"`  // branch the listing names; "" is the default branch
}

// Plan says whether and how rexpkg installs a plugin.
type Plan struct {
	Managed bool
	Reason  string // why rexpkg leaves it to the listing's steps, when not Managed

	Source Source
	// Module is what the loader requires: always plugins.<id>, so every
	// plugin rexpkg installs lives in plugins/<id>.
	Module string
	// Options is the Lua table the listing passes to setup, "{}" if none.
	Options string
	// ListedModule is the module the listing's init.lua line requires. A
	// line like that already in init.lua means the plugin was installed by hand.
	ListedModule string
}

// ModuleFor returns the module rexpkg loads a plugin as.
func ModuleFor(id string) string { return "plugins." + id }

// For works out the plan for a listed plugin.
func For(e registry.Entry) Plan {
	p := Plan{Module: ModuleFor(e.ID), Options: "{}"}

	switch e.Type {
	case "action", "keymap":
	case "script", "events":
		p.Reason = "it's a script you run with rex do, not something init.lua loads"
		return p
	default:
		p.Reason = fmt.Sprintf("it's %s plugin with its own install steps", article(e.Type))
		return p
	}

	cmd := strings.TrimSpace(e.Install.Command)
	if cmd == "" {
		p.Reason = "its listing has no install command to go by"
		return p
	}
	src, ok := parseCommand(cmd, e)
	if !ok {
		p.Reason = "it installs with its own script"
		return p
	}
	cfg := strings.TrimSpace(e.Install.Config)
	if cfg == "" {
		p.Reason = "its listing has no init.lua line to go by"
		return p
	}
	mod, opts, ok := parseConfig(cfg)
	if !ok {
		p.Reason = "its init.lua line does more than require(...).setup(...)"
		return p
	}

	p.Source, p.ListedModule, p.Options = src, mod, opts
	p.Managed = true
	return p
}

func article(word string) string {
	if word != "" && strings.ContainsRune("aeiou", rune(word[0])) {
		return "an " + word
	}
	return "a " + word
}

var (
	cloneRE = regexp.MustCompile(`^git\s+clone\s+(?:--depth[ =]1\s+)?(\S+?)\s+(\S+)$`)
	rawRE   = regexp.MustCompile(`https://raw\.githubusercontent\.com/([\w.-]+)/([\w.-]+)/([\w.-]+)/([\w./-]+\.lua)(?:\s|$)`)
)

func parseCommand(cmd string, e registry.Entry) (Source, bool) {
	if m := cloneRE.FindStringSubmatch(cmd); m != nil {
		if !sameRepo(m[1], e.Repository) || !strings.HasPrefix(m[2], "~/.config/rex/") {
			return Source{}, false
		}
		dir := strings.Trim(e.Path, "/")
		if dir != "" && !safeRel(dir) {
			return Source{}, false
		}
		return Source{Kind: Dir, Path: dir}, true
	}

	var src Source
	found := false
	for _, part := range strings.Split(cmd, "&&") {
		part = strings.TrimSpace(part)
		switch {
		case strings.HasPrefix(part, "mkdir -p ") && !strings.ContainsAny(part, "|;`$&"):
		case strings.HasPrefix(part, "curl "):
			if found || strings.ContainsAny(part, "|;`$&") {
				return Source{}, false
			}
			m := rawRE.FindStringSubmatch(part)
			if m == nil || !sameRepo("https://github.com/"+m[1]+"/"+m[2], e.Repository) || !safeRel(m[4]) {
				return Source{}, false
			}
			src = Source{Kind: File, Path: m[4], Ref: m[3]}
			found = true
		default:
			return Source{}, false
		}
	}
	return src, found
}

func sameRepo(a, b string) bool {
	norm := func(s string) string {
		s = strings.ToLower(strings.TrimRight(s, "/"))
		return strings.TrimSuffix(s, ".git")
	}
	return norm(a) == norm(b)
}

func safeRel(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, `\`) {
		return false
	}
	clean := path.Clean(p)
	return clean == p && clean != ".." && !strings.HasPrefix(clean, "../")
}

var requireRE = regexp.MustCompile(`^require\s*\(?\s*["']([\w.-]+)["']\s*\)?`)

// parseConfig reads a line like require("x").setup{ key = "v" } and returns
// the module and the options table.
func parseConfig(cfg string) (string, string, bool) {
	cfg = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(cfg), ";"))
	m := requireRE.FindStringSubmatchIndex(cfg)
	if m == nil {
		return "", "", false
	}
	mod := cfg[m[2]:m[3]]
	rest := strings.TrimSpace(cfg[m[1]:])
	if rest == "" {
		return mod, "{}", true
	}
	if !strings.HasPrefix(rest, ".setup") {
		return "", "", false
	}
	rest = strings.TrimSpace(rest[len(".setup"):])
	arg, tail, ok := Balanced(rest)
	if !ok || strings.TrimSpace(tail) != "" {
		return "", "", false
	}
	if arg[0] == '{' {
		return mod, arg, true
	}
	inner := strings.TrimSpace(arg[1 : len(arg)-1])
	if inner == "" {
		return mod, "{}", true
	}
	if inner[0] != '{' {
		return "", "", false
	}
	table, tail, ok := Balanced(inner)
	if !ok || strings.TrimSpace(tail) != "" {
		return "", "", false
	}
	return mod, table, true
}

// Balanced splits s, which starts with ( or {, into the bracketed part and
// what follows it. It skips Lua strings and comments.
func Balanced(s string) (string, string, bool) {
	if s == "" || (s[0] != '(' && s[0] != '{') {
		return "", "", false
	}
	depth := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '"', '\'':
			j := i + 1
			for ; j < len(s) && s[j] != c; j++ {
				if s[j] == '\\' {
					j++
				}
			}
			if j >= len(s) {
				return "", "", false
			}
			i = j
		case '[':
			if level, ok := longBracket(s[i:]); ok {
				end := "]" + strings.Repeat("=", level) + "]"
				k := strings.Index(s[i+level+2:], end)
				if k < 0 {
					return "", "", false
				}
				i += level + 2 + k + len(end) - 1
				continue
			}
			depth++
		case '-':
			if i+1 < len(s) && s[i+1] == '-' {
				k := strings.IndexByte(s[i:], '\n')
				if k < 0 {
					return "", "", false
				}
				i += k
			}
		case '(', '{':
			depth++
		case ')', '}', ']':
			depth--
			if depth == 0 {
				return s[:i+1], s[i+1:], true
			}
		}
	}
	return "", "", false
}

// longBracket reports whether s starts a long string such as [[ or [==[,
// and its level.
func longBracket(s string) (int, bool) {
	level := 0
	for level+1 < len(s) && s[level+1] == '=' {
		level++
	}
	return level, level+1 < len(s) && s[level+1] == '['
}
