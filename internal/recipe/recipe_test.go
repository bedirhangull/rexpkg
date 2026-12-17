package recipe

import (
	"os"
	"strings"
	"testing"

	"github.com/bedirhangull/rexpkg/internal/registry"
)

// testdata/registry.json is the registry as it is published with its first
// recipes, on 2026-12-17. The registry keeps the same file as
// scripts/testdata/registry-2026-12-17.json and expects the same answers.
func loadFixture(t *testing.T) *registry.Registry {
	t.Helper()
	data, err := os.ReadFile("testdata/registry.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := registry.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestEveryListedPlugin(t *testing.T) {
	want := map[string]Plan{
		"handoff":      {Source: Source{Kind: Dir}, ListedModule: "plugins.handoff", Options: "{}"},
		"clickup":      {Source: Source{Kind: Dir}, ListedModule: "plugins.clickup", Options: "{}"},
		"diffdeck":     {Source: Source{Kind: Dir}, ListedModule: "plugins.diffdeck", Options: "{}"},
		"jira":         {Source: Source{Kind: Dir}, ListedModule: "plugins.jira", Options: `{ site = "your-team.atlassian.net", email = "you@example.com" }`},
		"linear":       {Source: Source{Kind: Dir}, ListedModule: "plugins.linear", Options: "{}"},
		"rex-routines": {Source: Source{Kind: Dir}, ListedModule: "rex-routines", Options: `{ key = "shift+cmd+r" }`},
		"diffnote":     {Source: Source{Kind: File, Path: "rex/diffnote.lua", Ref: "main"}, ListedModule: "plugins.diffnote", Options: `{ key = "cmd+shift+r" }`},
		"homemade":     {Source: Source{Kind: File, Path: "homemade.lua", Ref: "main"}, ListedModule: "homemade", Options: "{}"},
		"download":     {Source: Source{Kind: File, Path: "download.lua", Ref: "main"}, ListedModule: "download", Options: `{ key = "alt+cmd+s", selection_key = "alt+shift+cmd+s" }`},
		"filecmd":      {Source: Source{Kind: File, Path: "filecmd.lua", Ref: "main"}, ListedModule: "filecmd", Options: `{ key = "alt+cmd+o" }`},

		// Installed from the registry's recipes.
		"rex-worktree":     {Source: Source{Kind: Tree}, Module: "rex-worktree", ListedModule: "rex-worktree", Options: "{}"},
		"rex-agent-resume": {Source: Source{Kind: Tree}, Module: "rex-agent-resume", ListedModule: "rex-agent-resume", Options: "{}"},
		"rex-beside":       {Source: Source{Kind: Tree}, Module: "rex-beside", ListedModule: "rex-beside", Options: "{}"},
		"rex-fingers":      {Source: Source{Kind: Release}, Module: "rex-fingers", Options: `{ binary = "{bin}/rex-fingers" }`},
	}

	r := loadFixture(t)
	if len(r.Plugins) != 23 {
		t.Fatalf("fixture has %d plugins, want 23", len(r.Plugins))
	}
	for _, e := range r.Plugins {
		got := For(e)
		w, managed := want[e.ID]
		if got.Managed != managed {
			t.Errorf("%s: managed = %v (%s), want %v", e.ID, got.Managed, got.Reason, managed)
			continue
		}
		if !managed {
			if got.Reason == "" {
				t.Errorf("%s: unmanaged without a reason", e.ID)
			}
			continue
		}
		if got.Source != w.Source {
			t.Errorf("%s: source = %+v, want %+v", e.ID, got.Source, w.Source)
		}
		if got.ListedModule != w.ListedModule {
			t.Errorf("%s: listed module = %q, want %q", e.ID, got.ListedModule, w.ListedModule)
		}
		if got.Options != w.Options {
			t.Errorf("%s: options = %q, want %q", e.ID, got.Options, w.Options)
		}
		wantModule := "plugins." + e.ID
		if w.Module != "" {
			wantModule = w.Module
		}
		if got.Module != wantModule {
			t.Errorf("%s: module = %q, want %q", e.ID, got.Module, wantModule)
		}
		if (got.Recipe != nil) != (w.Module != "") {
			t.Errorf("%s: recipe = %v", e.ID, got.Recipe)
		}
	}
}

func TestParseConfig(t *testing.T) {
	cases := []struct {
		in, mod, opts string
		ok            bool
	}{
		{`require("plugins.x").setup()`, "plugins.x", "{}", true},
		{`require("plugins.x").setup{}`, "plugins.x", "{}", true},
		{`require('x').setup({ a = 1 })`, "x", "{ a = 1 }", true},
		{`require "x".setup { a = "}" }`, "x", `{ a = "}" }`, true},
		{`require("x").setup{ a = [[ } ]] }`, "x", `{ a = [[ } ]] }`, true},
		{`require("x").setup{ a = 1 } -- trailing`, "", "", false},
		{"require(\"x\").setup{\n  a = 1, -- one }\n}", "x", "{\n  a = 1, -- one }\n}", true},
		{`require("x")`, "x", "{}", true},
		{`require("x").setup("str")`, "", "", false},
		{`local x = require("x")`, "", "", false},
		{"require(\"x\").setup()\nrequire(\"y\").setup()", "", "", false},
	}
	for _, c := range cases {
		mod, opts, ok := parseConfig(c.in)
		if ok != c.ok || mod != c.mod || opts != c.opts {
			t.Errorf("parseConfig(%q) = %q, %q, %v; want %q, %q, %v", c.in, mod, opts, ok, c.mod, c.opts, c.ok)
		}
	}
}

func TestParseCommandRejectsOtherShapes(t *testing.T) {
	e := registry.Entry{ID: "x", Type: "action", Repository: "https://github.com/o/r"}
	for _, cmd := range []string{
		"git clone https://github.com/someone/else ~/.config/rex/plugins/x",
		"git clone https://github.com/o/r /tmp/x",
		"git clone https://github.com/o/r ~/.config/rex/plugins/x && ./install.sh",
		"curl -fsSL https://raw.githubusercontent.com/o/r/main/install.sh | sh",
		"curl -fsSL https://raw.githubusercontent.com/other/r/main/x.lua -o ~/.config/rex/x.lua",
		"curl -fsSL https://raw.githubusercontent.com/o/r/main/../x.lua -o ~/.config/rex/x.lua",
		"mkdir -p ~/.config/rex && rm -rf ~/.config/rex/x",
	} {
		if src, ok := parseCommand(cmd, e); ok {
			t.Errorf("parseCommand(%q) = %+v, want rejected", cmd, src)
		}
	}
}

func TestPathFromListingMustStayInside(t *testing.T) {
	e := registry.Entry{
		ID: "x", Type: "action", Repository: "https://github.com/o/r", Path: "../etc",
		Install: registry.Install{
			Command: "git clone https://github.com/o/r ~/.config/rex/plugins/x",
			Config:  `require("plugins.x").setup()`,
		},
	}
	if p := For(e); p.Managed {
		t.Fatalf("managed a listing whose path leaves the repository: %+v", p)
	}
}

func withRecipe(text string) registry.Entry {
	return registry.Entry{
		ID: "tool", Type: "integration", Repository: "https://github.com/o/tool",
		Install: registry.Install{Command: "curl -fsSL https://example.com/install.sh | sh", Config: `require("tool").setup{}`},
		Recipe:  []byte(text),
	}
}

func TestRecipePlans(t *testing.T) {
	tree := For(withRecipe(`{"module":"tool","files":{"lua/init.lua":"lua/tool/init.lua","bin/tool":"bin/tool"},"bin":["tool"],"replace":{"lua/tool/init.lua":{"@BIN@":"{bin}"}},"notes":["Run {bin}/tool once."]}`))
	if !tree.Managed || tree.Source.Kind != Tree || tree.Module != "tool" || tree.ListedModule != "tool" || tree.Options != "{}" {
		t.Fatalf("tree plan = %+v", tree)
	}
	if tree.Recipe == nil || len(tree.RecipeHash) != 16 {
		t.Fatalf("tree plan has no recipe or hash: %+v", tree)
	}

	rel := For(withRecipe(`{"module":"a.b","release":{"asset":"tool-{tag}-{os}-{arch}.tar.gz","checksums":"SHA256SUMS","strip":1},"options":"{ binary = \"{bin}/tool\" }"}`))
	if !rel.Managed || rel.Source.Kind != Release || rel.Module != "a.b" || rel.Options != `{ binary = "{bin}/tool" }` {
		t.Fatalf("release plan = %+v", rel)
	}

	// The same recipe written another way is the same recipe.
	again := For(withRecipe(`{ "bin": ["tool"], "notes": ["Run {bin}/tool once."],
		"replace": {"lua/tool/init.lua": {"@BIN@": "{bin}"}},
		"files": {"bin/tool": "bin/tool", "lua/init.lua": "lua/tool/init.lua"}, "module": "tool" }`))
	if again.RecipeHash != tree.RecipeHash {
		t.Errorf("hash changed with the formatting: %s, %s", tree.RecipeHash, again.RecipeHash)
	}
	if rel.RecipeHash == tree.RecipeHash {
		t.Error("two recipes share a hash")
	}
}

func TestRecipeRefused(t *testing.T) {
	cases := map[string]string{
		`{"module":"tool","later":true}`:                                     "newer than this rexpkg",
		`{"module":"tool","files":"all"}`:                                    "newer than this rexpkg",
		`{}`:                                                                 "isn't a Lua module name",
		`{"module":"../tool"}`:                                               "isn't a Lua module name",
		`{"module":"tool","files":{"../x":"lua/x"}}`:                         "inside the plugin",
		`{"module":"tool","files":{"lua":"/etc/x"}}`:                         "inside the plugin",
		`{"module":"tool","bin":["a/b"]}`:                                    "isn't one command name",
		`{"module":"tool","bin":["a","a"]}`:                                  "isn't one command name",
		`{"module":"tool","replace":{"../x":{"@A@":"b"}}}`:                   "isn't a path inside the plugin",
		`{"module":"tool","replace":{"lua/x.lua":{"@A@":"{home}"}}}`:         "{home} isn't something rexpkg fills in",
		`{"module":"tool","options":"os.exit()"}`:                            "isn't one Lua table",
		`{"module":"tool","options":"{} os.exit()"}`:                         "isn't one Lua table",
		`{"module":"tool","release":{"asset":"../{tag}.tar.gz"}}`:            "isn't a file name",
		`{"module":"tool","release":{"asset":"t-{sha}.tar.gz"}}`:             "{sha} isn't something rexpkg fills in",
		`{"module":"tool","release":{"asset":"t.tar.gz","strip":9}}`:         "strip must be",
		`{"module":"tool","release":{"asset":"t.tar.gz","checksums":"a/b"}}`: "isn't a file name",
	}
	for text, want := range cases {
		got := For(withRecipe(text))
		if got.Managed || !strings.Contains(got.Reason, want) {
			t.Errorf("%s: managed = %v, reason = %q, want it to mention %q", text, got.Managed, got.Reason, want)
		}
	}
}

func TestFill(t *testing.T) {
	got := Fill(`{ binary = "{bin}/tool", home = "{dir}" }`, "/c/plugins/tool")
	if got != `{ binary = "/c/plugins/tool/bin/tool", home = "/c/plugins/tool" }` {
		t.Fatalf("Fill = %s", got)
	}
}
