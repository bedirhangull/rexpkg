// Package gitsrc fetches a plugin's repository with git and copies its Lua out.
package gitsrc

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/bedirhangull/rexpkg/internal/recipe"
)

// Fetcher clones repositories.
type Fetcher struct {
	// CloneURL turns a repository address into what git clones. Nil clones
	// the address with .git added. Tests point it at local repositories.
	CloneURL func(repo string) string
	// ReleaseURL turns a repository address into the one its releases are
	// downloaded from. Nil uses the repository itself. Tests set it.
	ReleaseURL func(repo string) string
}

// Checkout is a clone of a repository at one commit, in a temporary folder.
type Checkout struct {
	Dir    string
	Commit string
	root   string
	// Tag and Digest are set for a release: its tag, and the SHA-256 of the
	// archive it was unpacked from. Commit is empty then.
	Tag    string
	Digest string
}

// Close deletes the clone.
func (c *Checkout) Close() {
	if c != nil && c.root != "" {
		os.RemoveAll(c.root)
	}
}

func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", args[0], msg)
	}
	return strings.TrimSpace(out.String()), nil
}

// Fetch clones repo and checks out ref: a branch, tag or commit, or the
// default branch when ref is empty. The clone has the full history, so Log
// and DiffStat work between any two commits.
func (f Fetcher) Fetch(repo, ref string) (*Checkout, error) {
	url := repo + ".git"
	if f.CloneURL != nil {
		url = f.CloneURL(repo)
	}
	root, err := os.MkdirTemp("", "rexpkg-")
	if err != nil {
		return nil, err
	}
	c := &Checkout{Dir: filepath.Join(root, "repo"), root: root}
	if _, err := git(root, "clone", "--quiet", "--filter=blob:none", "--no-checkout", url, c.Dir); err != nil {
		c.Close()
		return nil, err
	}
	target := "HEAD"
	if ref != "" {
		target = ref
	}
	sha, err := git(c.Dir, "rev-parse", "--verify", "--quiet", target+"^{commit}")
	if err != nil && ref != "" {
		sha, err = git(c.Dir, "rev-parse", "--verify", "--quiet", "origin/"+ref+"^{commit}")
	}
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("%s has no branch, tag or commit named %q", repo, ref)
	}
	if _, err := git(c.Dir, "checkout", "--quiet", "--detach", sha); err != nil {
		c.Close()
		return nil, err
	}
	c.Commit = sha
	return c, nil
}

// Log returns up to 20 one-line commits after from up to to, touching path
// ("" for all). It fails when from is no longer in the history.
func (c *Checkout) Log(from, to, path string) ([]string, error) {
	if _, err := git(c.Dir, "cat-file", "-e", from+"^{commit}"); err != nil {
		return nil, fmt.Errorf("commit %s is no longer in the repository's history", Short(from))
	}
	args := []string{"log", "--oneline", "--no-decorate", "-n", "20", from + ".." + to}
	if path != "" {
		args = append(args, "--", path)
	}
	out, err := git(c.Dir, args...)
	if err != nil || out == "" {
		return nil, err
	}
	return strings.Split(out, "\n"), nil
}

// DiffStat returns git's summary of what changed between two commits in path.
func (c *Checkout) DiffStat(from, to, path string) (string, error) {
	args := []string{"diff", "--stat", from, to}
	if path != "" {
		args = append(args, "--", path)
	}
	return git(c.Dir, args...)
}

// Short returns the first seven characters of a commit.
func Short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// Stage copies a plugin's Lua out of the checkout into dest, which must not
// exist yet. A single file becomes dest/init.lua. The repository's license
// file comes along when it is not already in what was copied. It returns the
// paths it skipped, such as symlinks.
func Stage(c *Checkout, src recipe.Source, dest string) ([]string, error) {
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return nil, err
	}
	var skipped []string
	switch src.Kind {
	case recipe.Dir:
		from := filepath.Join(c.Dir, filepath.FromSlash(src.Path))
		if st, err := os.Stat(from); err != nil || !st.IsDir() {
			return nil, fmt.Errorf("the repository has no folder %s", src.Path)
		}
		if !inside(c.Dir, from) {
			return nil, fmt.Errorf("%s leads outside the repository", src.Path)
		}
		if _, err := os.Stat(filepath.Join(from, "init.lua")); err != nil {
			where := "its root"
			if src.Path != "" {
				where = src.Path
			}
			return nil, fmt.Errorf("the repository has no init.lua in %s", where)
		}
		s, err := copyTree(from, dest)
		if err != nil {
			return nil, err
		}
		skipped = s
	case recipe.File:
		from := filepath.Join(c.Dir, filepath.FromSlash(src.Path))
		if st, err := os.Lstat(from); err != nil || !st.Mode().IsRegular() {
			return nil, fmt.Errorf("the repository has no file %s", src.Path)
		}
		if err := copyFile(from, filepath.Join(dest, "init.lua")); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unknown source kind %q", src.Kind)
	}
	if err := copyLicense(c.Dir, dest); err != nil {
		return nil, err
	}
	return skipped, nil
}

// inside reports whether path, with symlinks resolved, is within root.
func inside(root, path string) bool {
	r, err1 := filepath.EvalSymlinks(root)
	p, err2 := filepath.EvalSymlinks(path)
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(r, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func copyTree(from, dest string) ([]string, error) {
	var skipped []string
	err := filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		target := filepath.Join(dest, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case d.Type().IsRegular():
			return copyFile(p, target)
		default:
			skipped = append(skipped, filepath.ToSlash(rel))
			return nil
		}
	})
	return skipped, err
}

func copyLicense(repo, dest string) error {
	for _, name := range []string{"LICENSE", "LICENSE.md", "LICENSE.txt", "COPYING", "LICENCE"} {
		if _, err := os.Stat(filepath.Join(dest, name)); err == nil {
			return nil
		}
	}
	for _, name := range []string{"LICENSE", "LICENSE.md", "LICENSE.txt", "COPYING", "LICENCE"} {
		p := filepath.Join(repo, name)
		if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() {
			return copyFile(p, filepath.Join(dest, name))
		}
	}
	return nil
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, st.Mode().Perm()|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// ErrNoGit means git is not installed.
var ErrNoGit = errors.New("rexpkg needs git: install it and try again")

// Available reports whether git can be run.
func Available() error {
	if _, err := exec.LookPath("git"); err != nil {
		return ErrNoGit
	}
	return nil
}
