package gitsrc

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bedirhangull/rexpkg/internal/registry"
)

type entry struct {
	name string
	body string
	mode int64
	link string // a symlink to this, when set
}

func archive(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: e.mode, Size: int64(len(e.body)), Typeflag: tar.TypeReg}
		if e.link != "" {
			h.Typeflag, h.Linkname, h.Size = tar.TypeSymlink, e.link, 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.link == "" {
			tw.Write([]byte(e.body))
		}
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

// releases serves one repository's releases the way github.com does: a
// redirect from /releases/latest, and files under /releases/download/<tag>/.
func releases(t *testing.T, latest string, files map[string][]byte) Fetcher {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/o/r/releases/latest" && latest != "":
			http.Redirect(w, r, "/o/r/releases/tag/"+latest, http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/o/r/releases/download/"):
			if data, ok := files[strings.TrimPrefix(r.URL.Path, "/o/r/releases/download/")]; ok {
				w.Write(data)
				return
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	old := Platform
	Platform = func() (string, string) { return "testos", "testarch" }
	t.Cleanup(func() { Platform = old })
	return Fetcher{ReleaseURL: func(string) string { return srv.URL + "/o/r" }}
}

func sums(files map[string][]byte, names ...string) []byte {
	var b strings.Builder
	for _, n := range names {
		s := sha256.Sum256(files[n])
		b.WriteString(hex.EncodeToString(s[:]) + "  " + filepath.Base(n) + "\n")
	}
	return []byte(b.String())
}

var rel = registry.Release{Asset: "tool-{tag}-{os}-{arch}.tar.gz", Checksums: "SHA256SUMS", Strip: 1}

func TestFetchReleaseUnpacksTheLatest(t *testing.T) {
	const asset = "v1.2.0/tool-v1.2.0-testos-testarch.tar.gz"
	files := map[string][]byte{asset: archive(t,
		entry{name: "tool/lua/tool/init.lua", body: "return {}", mode: 0o644},
		entry{name: "tool/bin/tool", body: "#!/bin/sh\n", mode: 0o755},
		entry{name: "tool/bin/alias", link: "/etc/passwd"},
	)}
	files["v1.2.0/SHA256SUMS"] = sums(files, asset)

	co, err := releases(t, "v1.2.0", files).FetchRelease("https://github.com/o/r", rel, "")
	if err != nil {
		t.Fatal(err)
	}
	defer co.Close()
	if co.Tag != "v1.2.0" || co.Commit != "" || len(co.Digest) != 64 {
		t.Fatalf("checkout = %+v", co)
	}
	if data, _ := os.ReadFile(filepath.Join(co.Dir, "lua/tool/init.lua")); string(data) != "return {}" {
		t.Fatalf("lua not unpacked with the top folder dropped: %q", data)
	}
	st, err := os.Stat(filepath.Join(co.Dir, "bin/tool"))
	if err != nil || st.Mode().Perm()&0o111 == 0 {
		t.Fatalf("the program lost its executable bit: %v %v", st, err)
	}
	if _, err := os.Lstat(filepath.Join(co.Dir, "bin/alias")); err == nil {
		t.Fatal("a link in the archive was unpacked")
	}
}

func TestFetchReleaseRefuses(t *testing.T) {
	const asset = "v1.0.0/tool-v1.0.0-testos-testarch.tar.gz"
	good := archive(t, entry{name: "tool/lua/tool.lua", body: "return {}", mode: 0o644})
	escape := archive(t, entry{name: "../../outside", body: "x", mode: 0o644})

	cases := []struct {
		name   string
		latest string
		files  map[string][]byte
		tag    string
		want   string
	}{
		{"no release", "", nil, "", "no release to install from"},
		{"no build for this machine", "v1.0.0", map[string][]byte{}, "", "no build for this machine (testos/testarch)"},
		{"no checksum line", "v1.0.0", map[string][]byte{asset: good, "v1.0.0/SHA256SUMS": []byte("abc  other.tar.gz\n")}, "", "no line for tool-v1.0.0"},
		{"wrong checksum", "v1.0.0", map[string][]byte{asset: good, "v1.0.0/SHA256SUMS": []byte(strings.Repeat("0", 64) + "  tool-v1.0.0-testos-testarch.tar.gz\n")}, "", "doesn't match its checksum"},
		{"path outside the archive", "v1.0.0", func() map[string][]byte {
			f := map[string][]byte{asset: escape}
			f["v1.0.0/SHA256SUMS"] = sums(f, asset)
			return f
		}(), "", "outside it"},
		{"a tag that isn't a file name", "v1.0.0", map[string][]byte{}, "../x", "usable file name"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			co, err := releases(t, c.latest, c.files).FetchRelease("https://github.com/o/r", rel, c.tag)
			if err == nil {
				co.Close()
				t.Fatal("no error")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %q, want it to mention %q", err, c.want)
			}
		})
	}
}

func TestArrange(t *testing.T) {
	src := t.TempDir()
	write := func(rel, text string) {
		p := filepath.Join(src, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(text), 0o644)
	}
	write("lua/init.lua", "return {}")
	write("bin/tool", "#!/bin/sh\n")
	write("libexec/a.sh", "a")
	write("docs/readme.md", "not copied")
	write("LICENSE", "MIT")
	os.Symlink("/etc/passwd", filepath.Join(src, "libexec", "leak"))
	os.Symlink("/etc", filepath.Join(src, "out"))
	c := &Checkout{Dir: src}

	dest := filepath.Join(t.TempDir(), "plugin")
	skipped, err := Arrange(c, map[string]string{"lua/init.lua": "lua/tool/init.lua", "bin/tool": "bin/tool", "libexec": "libexec"}, dest)
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 1 || skipped[0] != "libexec/leak" {
		t.Fatalf("skipped = %v", skipped)
	}
	for _, rel := range []string{"lua/tool/init.lua", "bin/tool", "libexec/a.sh", "LICENSE"} {
		if _, err := os.Stat(filepath.Join(dest, rel)); err != nil {
			t.Errorf("%s wasn't copied", rel)
		}
	}
	if _, err := os.Stat(filepath.Join(dest, "docs")); err == nil {
		t.Error("docs was copied though the recipe doesn't name it")
	}

	for name, files := range map[string]map[string]string{
		"which its recipe copies":    {"lua/gone.lua": "lua/gone.lua"},
		"leads outside the plugin":   {"out/hosts": "lua/hosts"},
		"copies two things to lua/x": {"lua/init.lua": "lua/x", "bin/tool": "lua/x"},
	} {
		if _, err := Arrange(c, files, filepath.Join(t.TempDir(), "p")); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("Arrange(%v) = %v, want an error mentioning %q", files, err, name)
		}
	}
}
