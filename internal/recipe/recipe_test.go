package recipe

import (
	"os"
	"testing"

	"github.com/bedirhangull/rexpkg/internal/registry"
)

// testdata/registry.json is the published registry as of 2026-12-17.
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
		if got.Module != "plugins."+e.ID {
			t.Errorf("%s: module = %q", e.ID, got.Module)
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
