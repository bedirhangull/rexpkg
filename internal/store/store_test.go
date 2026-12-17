package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAddOption(t *testing.T) {
	text := InitialOptions
	var err error
	text, err = AddOption(text, "clickup", "{}")
	if err != nil {
		t.Fatal(err)
	}
	text, err = AddOption(text, "rex-routines", `{ key = "shift+cmd+r" }`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(text, "return {\n  [\"clickup\"] = {},\n  [\"rex-routines\"] = { key = \"shift+cmd+r\" },\n}\n") {
		t.Fatalf("unexpected text:\n%s", text)
	}
	if !HasOption(text, "clickup") || !HasOption(text, "rex-routines") || HasOption(text, "jira") {
		t.Fatal("HasOption is wrong")
	}
}

func TestAddOptionAddsMissingComma(t *testing.T) {
	text := "return {\n  jira = { site = \"x\" }\n}\n"
	got, err := AddOption(text, "linear", "{}")
	if err != nil {
		t.Fatal(err)
	}
	want := "return {\n  jira = { site = \"x\" },\n  [\"linear\"] = {},\n}\n"
	if got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
	if !HasOption(got, "jira") {
		t.Fatal("HasOption missed an identifier key")
	}
}

func TestAddOptionOnOneLine(t *testing.T) {
	got, err := AddOption("return {}", "x", "{}")
	if err != nil {
		t.Fatal(err)
	}
	if got != "return {\n  [\"x\"] = {},\n}" {
		t.Fatalf("got %q", got)
	}
}

func TestHasOptionIgnoresComments(t *testing.T) {
	if HasOption("return {\n  -- [\"x\"] = {},\n}\n", "x") {
		t.Fatal("matched a commented-out entry")
	}
}

func TestFindRequire(t *testing.T) {
	text := "-- require(\"rexpkg\")\nlocal a = 1\nrequire 'rexpkg' -- plugins\n"
	if n, _ := FindRequire(text, "rexpkg"); n != 3 {
		t.Fatalf("line = %d, want 3", n)
	}
	if n, _ := FindRequire("require(\"rexpkg.options\")", "rexpkg"); n != 0 {
		t.Fatal("matched a longer module name")
	}
}

func TestLoaderListsPluginsInOrder(t *testing.T) {
	l := &Lock{Version: 1, Plugins: []Locked{{ID: "b", Module: "plugins.b"}, {ID: "a", Module: "plugins.a"}}}
	text := Loader(l)
	ib := strings.Index(text, `load_plugin("b", "plugins.b")`)
	ia := strings.Index(text, `load_plugin("a", "plugins.a")`)
	if ib < 0 || ia < 0 || ib > ia {
		t.Fatalf("loader order wrong:\n%s", text)
	}
}

func TestLockRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lock.json")
	l, err := ReadLock(path)
	if err != nil || len(l.Plugins) != 0 {
		t.Fatalf("missing lock: %v %v", l, err)
	}
	l.Put(Locked{ID: "a", Commit: "1"})
	l.Put(Locked{ID: "b", Commit: "2"})
	l.Put(Locked{ID: "a", Commit: "3"})
	if err := WriteFileAtomic(path, l.Encode(), 0o644); err != nil {
		t.Fatal(err)
	}
	back, err := ReadLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(back.Plugins) != 2 || back.Plugins[0].Commit != "3" {
		t.Fatalf("round trip: %+v", back.Plugins)
	}
	if !back.Remove("a") || back.Remove("a") || back.Get("b") == nil {
		t.Fatal("Remove/Get wrong")
	}
}

func TestHashTreeSeesEdits(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "init.lua"), []byte("return {}"), 0o644)
	a, err := HashTree(dir)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "init.lua"), []byte("return { }"), 0o644)
	b, _ := HashTree(dir)
	if a == b {
		t.Fatal("hash did not change")
	}
}
