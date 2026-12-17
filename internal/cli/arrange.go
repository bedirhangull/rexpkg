package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/bedirhangull/rexpkg/internal/gitsrc"
	"github.com/bedirhangull/rexpkg/internal/recipe"
	"github.com/bedirhangull/rexpkg/internal/store"
)

// fetch gets the plugin's files: a release archive when its recipe names
// one, otherwise a clone. ref is a branch, tag or commit for a clone, and a
// release tag for an archive.
func (a *app) fetch(repo string, plan recipe.Plan, ref string) (*gitsrc.Checkout, error) {
	if plan.Source.Kind == recipe.Release {
		return a.fetcher.FetchRelease(repo, *plan.Recipe.Release, ref)
	}
	return a.fetcher.Fetch(repo, ref)
}

// at names what a fetch brought: the release tag, or the short commit.
func at(co *gitsrc.Checkout) string {
	if co.Tag != "" {
		return co.Tag
	}
	return gitsrc.Short(co.Commit)
}

// finishTree does what a recipe asks for once its files are copied into
// staging: it fills in placeholders, and checks that the Lua module and the
// commands are where the loader and the links expect them. dest is where
// the folder ends up, which is what {dir} and {bin} stand for.
func finishTree(staging, dest string, plan recipe.Plan) error {
	r := plan.Recipe
	stale := "the plugin changed, and its recipe in the registry needs updating"

	files := make([]string, 0, len(r.Replace))
	for file := range r.Replace {
		files = append(files, file)
	}
	sort.Strings(files)
	for _, file := range files {
		path := filepath.Join(staging, filepath.FromSlash(file))
		st, err := os.Lstat(path)
		if err != nil || !st.Mode().IsRegular() {
			return fmt.Errorf("its recipe fills in %s, which isn't there: %s", file, stale)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := string(data)
		for placeholder, with := range r.Replace[file] {
			if !strings.Contains(text, placeholder) {
				return fmt.Errorf("%s no longer has %s for its recipe to fill in: %s", file, placeholder, stale)
			}
			text = strings.ReplaceAll(text, placeholder, recipe.Fill(with, dest))
		}
		if err := os.WriteFile(path, []byte(text), st.Mode().Perm()); err != nil {
			return err
		}
	}

	flat, nested := recipe.ModuleFile(r.Module)
	if !isFile(filepath.Join(staging, "lua", filepath.FromSlash(flat))) &&
		!isFile(filepath.Join(staging, "lua", filepath.FromSlash(nested))) {
		return fmt.Errorf("its Lua module %s isn't at lua/%s or lua/%s: %s", r.Module, flat, nested, stale)
	}
	for _, name := range r.Bin {
		path := filepath.Join(staging, "bin", name)
		st, err := os.Lstat(path)
		if err != nil || !st.Mode().IsRegular() {
			return fmt.Errorf("its command bin/%s isn't there: %s", name, stale)
		}
		if err := os.Chmod(path, st.Mode().Perm()|0o111); err != nil {
			return err
		}
	}
	return nil
}

func isFile(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode().IsRegular()
}

// checkArranged refuses an install from a recipe that couldn't work here.
func (a *app) checkArranged(plan recipe.Plan, id string) error {
	if plan.Recipe == nil {
		return nil
	}
	// {dir} and {bin} end up inside Lua strings.
	if strings.ContainsAny(a.paths.PluginDir(id), "\"\n\r") {
		return fmt.Errorf("%s has a quote or a line break in its path, which this plugin's files can't hold", a.paths.Dir)
	}
	// A copy beside init.lua comes first on package.path, so it would load
	// instead of the one rexpkg installs.
	flat, nested := recipe.ModuleFile(plan.Module)
	for _, rel := range []string{flat, nested} {
		by := filepath.Join(a.paths.Dir, filepath.FromSlash(rel))
		if !fileExists(by) {
			continue
		}
		if a.o.force {
			a.warn("%s is already there and Rex will load it instead of rexpkg's copy until you remove it", by)
			return nil
		}
		return fmt.Errorf("%s is already there, installed by hand, and Rex would load it instead. Remove it (the plugin's own uninstaller does), or pass --force", by)
	}
	return nil
}

// ours reports whether path is a link rexpkg made to a command of plugin id.
func (a *app) ours(path, id string) bool {
	to, err := os.Readlink(path)
	if err != nil {
		return false
	}
	return strings.HasPrefix(to, filepath.Join(a.paths.PluginDir(id), "bin")+string(filepath.Separator))
}

// linked is what link did, to report once the change is known to be kept.
type linked struct {
	dir    string   // the bin folder; "" when nothing is linked
	names  []string // commands the recipe names
	done   []string // linked into the bin folder
	left   []string // paths held by something rexpkg didn't put there
	others []string // commands of the same name found elsewhere on PATH
}

// link makes the plugin's commands runnable from a shell by linking them
// into the bin folder, and takes away links of a version before that the
// plugin no longer has. A name something else already holds is left alone
// unless --force. It returns the links that are there afterwards.
func (a *app) link(t *txn, id string, names []string, prev []store.Link) ([]store.Link, linked, error) {
	var links []store.Link
	// An update keeps the plugin's commands where the install linked them,
	// unless it is told where to link them now.
	dir := a.binDir
	if !a.binChosen && len(prev) > 0 {
		dir = filepath.Dir(prev[0].Path)
	}
	rep := linked{dir: dir, names: names}
	keep := map[string]bool{}

	if dir != "" {
		for _, name := range names {
			target := filepath.Join(a.paths.PluginDir(id), "bin", name)
			path := filepath.Join(dir, name)
			// A link here could run in place of a command the person
			// already has, or lose to it: either way they should choose.
			if other := elsewhere(name, dir); other != "" && !a.ours(path, id) && !a.o.force {
				rep.others = append(rep.others, other)
				continue
			}
			if fileExists(path) && !a.ours(path, id) {
				if !a.o.force {
					rep.left = append(rep.left, path)
					continue
				}
				if err := t.moveAway(path); err != nil {
					return nil, rep, err
				}
			}
			if err := t.symlink(target, path); err != nil {
				return nil, rep, err
			}
			links = append(links, store.Link{Name: name, Path: path})
			keep[path] = true
			rep.done = append(rep.done, name)
		}
	}
	for _, l := range prev {
		if !keep[l.Path] && a.ours(l.Path, id) {
			if err := t.moveAway(l.Path); err != nil {
				return nil, rep, err
			}
		}
	}
	return links, rep, nil
}

// sayLinks reports where a plugin's commands are.
func (a *app) sayLinks(id string, rep linked) {
	if len(rep.names) == 0 {
		return
	}
	switch {
	case rep.dir == "":
		a.say("  links:   none for %s, in plugins/%s/bin: %s", strings.Join(rep.names, ", "), id, a.noBin)
	case len(rep.done) > 0:
		a.say("  links:   %s in %s", strings.Join(rep.done, ", "), tilde(rep.dir))
		if !onPath(rep.dir) {
			a.warn("%s isn't on your PATH, so a shell won't find them until you add it", tilde(rep.dir))
		}
	}
	for _, path := range rep.left {
		a.warn("%s already exists and rexpkg didn't put it there, so it was left alone. --force replaces it", tilde(path))
	}
	for _, path := range rep.others {
		a.warn("%s is already on your PATH, so rexpkg didn't link another %s. --force links it anyway", tilde(path), filepath.Base(path))
	}
}

// elsewhere finds a command of this name on PATH outside the bin folder.
func elsewhere(name, binDir string) string {
	found, err := exec.LookPath(name)
	if err != nil {
		return ""
	}
	if abs, err := filepath.Abs(found); err == nil {
		found = abs
	}
	if store.SameFile(filepath.Dir(found), binDir) {
		return ""
	}
	return found
}

// tilde shortens a path in the home folder to ~/..., as people write it.
func tilde(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	if rel, err := filepath.Rel(home, path); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		return "~/" + filepath.ToSlash(rel)
	}
	return path
}

func onPath(dir string) bool {
	for _, p := range filepath.SplitList(os.Getenv("PATH")) {
		if p != "" && store.SameFile(p, dir) {
			return true
		}
	}
	return false
}

// binFolder works out where commands are linked: --bin-dir, then
// REXPKG_BIN, then ~/.local/bin for the configuration Rex reads by default.
// For any other configuration nothing is linked, so trying a plugin with
// --config leaves the account's own bin folder alone.
func (a *app) binFolder() error {
	if runtime.GOOS == "windows" {
		a.noBin = "rexpkg doesn't link commands on Windows"
		return nil
	}
	dir := a.o.binDir
	if dir == "" {
		dir = os.Getenv("REXPKG_BIN")
	}
	if dir != "" {
		abs, err := store.Expand(dir)
		if err != nil {
			return err
		}
		a.binDir, a.binChosen = abs, true
		return nil
	}
	if !a.live {
		a.noBin = "this isn't the config Rex reads by default (--bin-dir DIR links them)"
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return errors.New("rexpkg couldn't find your home folder to link commands into: pass --bin-dir")
	}
	a.binDir = filepath.Join(home, ".local", "bin")
	return nil
}
