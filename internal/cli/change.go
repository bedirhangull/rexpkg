package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bedirhangull/rexpkg/internal/gitsrc"
	"github.com/bedirhangull/rexpkg/internal/recipe"
	"github.com/bedirhangull/rexpkg/internal/registry"
	"github.com/bedirhangull/rexpkg/internal/rex"
	"github.com/bedirhangull/rexpkg/internal/store"
)

// Seams for tests.
var (
	validateFunc = rex.Validate
	reloadFunc   = rex.Reload
	nowFunc      = time.Now
)

const initSnippet = "\n-- Plugins installed with rexpkg: https://github.com/bedirhangull/rexpkg\nrequire(\"rexpkg\")\n"

func (a *app) cmdInit(args []string) error {
	if len(args) != 0 {
		return errors.New("usage: rexpkg init")
	}
	if err := rex.Available(); err != nil {
		return err
	}
	p := a.paths
	lock, err := store.ReadLock(p.Lock)
	if err != nil {
		return err
	}
	initText, err := readOptional(p.Config)
	if err != nil {
		return err
	}
	line, _ := store.FindRequire(initText, "rexpkg")

	var base *rex.Result
	if line == 0 {
		if base, err = validateFunc(p.Config); err != nil {
			return err
		}
	}

	t := newTxn()
	defer t.cleanup()
	if err := t.write(p.Loader, []byte(store.Loader(lock))); err != nil {
		return t.fail(err)
	}
	if _, err := os.Stat(p.Options); errors.Is(err, fs.ErrNotExist) {
		if err := t.write(p.Options, []byte(store.InitialOptions)); err != nil {
			return t.fail(err)
		}
	}
	if _, err := os.Stat(p.Lock); errors.Is(err, fs.ErrNotExist) {
		if err := t.write(p.Lock, lock.Encode()); err != nil {
			return t.fail(err)
		}
	}

	if line != 0 {
		t.commit()
		a.say("rexpkg is already set up: %s loads it on line %d.", p.Config, line)
		return nil
	}

	verb := "add these lines to"
	if !fileExists(p.Config) {
		verb = "create"
	}
	a.say("rexpkg will %s %s:\n%s", verb, p.Config, indent(strings.TrimPrefix(initSnippet, "\n"), "  "))
	ok, err := a.confirm("Go ahead?")
	if err != nil || !ok {
		t.rollback()
		if err == nil {
			err = errors.New("nothing changed")
		}
		return err
	}
	text := initText
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	snippet := initSnippet
	if strings.TrimSpace(text) == "" {
		// An empty or new file gets the lines alone, without a blank line above them.
		text, snippet = "", strings.TrimPrefix(initSnippet, "\n")
	}
	if err := t.write(p.Config, []byte(text+snippet)); err != nil {
		return t.fail(err)
	}

	now, err := validateFunc(p.Config)
	if err != nil {
		return t.fail(err)
	}
	if problems := a.problems(base, now, ""); len(problems) > 0 {
		t.rollback()
		return fmt.Errorf("adding require(\"rexpkg\") broke the config, so rexpkg put it back:\n%s", bullets(problems))
	}
	if !now.Report.Ran {
		t.rollback()
		return fmt.Errorf("rexpkg's loader didn't run from %s, so rexpkg put it back", p.Config)
	}
	t.commit()
	a.say("rexpkg is set up in %s. Install a plugin with rexpkg install <id>; rexpkg search lists them.", p.Dir)
	if len(lock.Plugins) > 0 {
		a.reload = true
		a.reloadRex()
	}
	return nil
}

// ready checks that rexpkg can change this configuration.
func (a *app) ready() (*store.Lock, error) {
	if err := gitsrc.Available(); err != nil {
		return nil, err
	}
	if err := rex.Available(); err != nil {
		return nil, err
	}
	text, err := readOptional(a.paths.Config)
	if err != nil {
		return nil, err
	}
	if line, _ := store.FindRequire(text, "rexpkg"); line == 0 || !fileExists(a.paths.Loader) {
		return nil, fmt.Errorf("rexpkg isn't set up in %s yet: run rexpkg init", a.paths.Config)
	}
	return store.ReadLock(a.paths.Lock)
}

func (a *app) cmdInstall(ids []string) error {
	if len(ids) == 0 {
		return errors.New("usage: rexpkg install <id>...")
	}
	if a.o.ref != "" && len(ids) > 1 {
		return errors.New("--ref works with one plugin at a time")
	}
	lock, err := a.ready()
	if err != nil {
		return err
	}
	reg, err := a.registry()
	if err != nil {
		return err
	}
	failed := 0
	for i, id := range ids {
		if i > 0 {
			a.say("")
		}
		if err := a.install(reg, lock, id); err != nil {
			fmt.Fprintf(a.errw, "rexpkg: %s: %v\n", id, err)
			failed++
		}
	}
	return summarize(failed, len(ids), "installed")
}

func (a *app) install(reg *registry.Registry, lock *store.Lock, id string) error {
	e := reg.Find(id)
	if e == nil {
		return errors.New("the registry has no plugin by that id: try rexpkg search")
	}
	if l := lock.Get(id); l != nil {
		a.say("%s is already installed at %s. rexpkg update %s gets the latest.", id, gitsrc.Short(l.Commit), id)
		return nil
	}
	plan := recipe.For(*e)
	if !plan.Managed {
		return fmt.Errorf("rexpkg doesn't install this one: %s. rexpkg info %s shows the listing's steps", plan.Reason, id)
	}
	p := a.paths
	dest := p.PluginDir(id)
	if fileExists(dest) && !a.o.force {
		return fmt.Errorf("%s already exists and rexpkg didn't make it. Remove it, and its require line in init.lua, or pass --force to replace it", dest)
	}
	if err := a.checkNotLoadedByHand(plan, id); err != nil {
		return err
	}
	a.warnPlatform(*e)

	base, err := validateFunc(p.Config)
	if err != nil {
		return err
	}

	ref := plan.Source.Ref
	if a.o.ref != "" {
		ref = a.o.ref
	}
	co, err := a.fetcher.Fetch(e.Repository, ref)
	if err != nil {
		return err
	}
	defer co.Close()
	a.say("%s: %s at %s (%s)", id, e.Repository, gitsrc.Short(co.Commit), e.License)

	t := newTxn()
	defer t.cleanup()
	files, err := a.stage(t, co, plan.Source, id)
	if err != nil {
		return t.fail(err)
	}

	optionsText, err := os.ReadFile(p.Options)
	if err != nil {
		return t.fail(fmt.Errorf("read %s: %w (rexpkg init makes it)", p.Options, err))
	}
	seeded := ""
	if !store.HasOption(string(optionsText), id) {
		seeded = plan.Options
		if a.o.bare {
			seeded = "{}"
		}
		updated, err := store.AddOption(string(optionsText), id, seeded)
		if err != nil {
			return t.fail(err)
		}
		if err := t.write(p.Options, []byte(updated)); err != nil {
			return t.fail(err)
		}
	}

	source := plan.Source
	source.Ref = ref
	lock.Put(store.Locked{
		ID: id, Repository: e.Repository, Commit: co.Commit, Source: source,
		Module: plan.Module, Files: files, Installed: nowFunc().UTC(),
	})
	if err := a.writeLock(t, lock); err != nil {
		lock.Remove(id)
		return t.fail(err)
	}

	now, err := validateFunc(p.Config)
	if err != nil {
		lock.Remove(id)
		return t.fail(err)
	}
	if problems := a.problems(base, now, id); len(problems) > 0 {
		lock.Remove(id)
		t.rollback()
		return fmt.Errorf("it didn't load, so rexpkg put everything back:\n%s", bullets(problems))
	}
	t.commit()
	a.reload = true

	a.describe(id, base, now)
	switch {
	case seeded == "{}":
		a.say("  options: none set. Add any to [%q] in rexpkg/options.lua.", id)
	case seeded != "":
		a.say("  options: the listing's %s. Check them in rexpkg/options.lua.", seeded)
	default:
		a.say("  options: kept the [%q] entry already in rexpkg/options.lua.", id)
	}
	a.say("✓ installed %s", id)
	return nil
}

func (a *app) cmdUpdate(ids []string) error {
	lock, err := a.ready()
	if err != nil {
		return err
	}
	if len(lock.Plugins) == 0 {
		a.say("rexpkg hasn't installed any plugins yet.")
		return nil
	}
	if len(ids) == 0 {
		for _, l := range lock.Plugins {
			ids = append(ids, l.ID)
		}
	}
	reg, err := a.registry()
	if err != nil {
		return err
	}
	failed := 0
	for _, id := range ids {
		if err := a.update(reg, lock, id); err != nil {
			fmt.Fprintf(a.errw, "rexpkg: %s: %v\n", id, err)
			failed++
		}
	}
	return summarize(failed, len(ids), "updated")
}

func (a *app) update(reg *registry.Registry, lock *store.Lock, id string) error {
	old := lock.Get(id)
	if old == nil {
		return errors.New("rexpkg didn't install it: rexpkg list shows what it did")
	}
	prev := *old

	// An update follows the branch, tag or commit the plugin was installed
	// from, so one installed with --ref <commit> stays where it is. Where the
	// Lua is comes from the listing, in case it moved.
	repo, src, module := prev.Repository, prev.Source, prev.Module
	if e := reg.Find(id); e == nil {
		a.warn("%s is no longer in the registry; updating it from %s", id, repo)
	} else if plan := recipe.For(*e); plan.Managed {
		if e.Repository != repo || plan.Source.Kind != src.Kind || plan.Source.Path != src.Path {
			a.say("%s: its listing moved to %s %s", id, e.Repository, describeSource(plan.Source))
		}
		repo, module = e.Repository, plan.Module
		src = recipe.Source{Kind: plan.Source.Kind, Path: plan.Source.Path, Ref: prev.Source.Ref}
	}

	co, err := a.fetcher.Fetch(repo, src.Ref)
	if err != nil {
		return err
	}
	defer co.Close()
	if co.Commit == prev.Commit && repo == prev.Repository && src == prev.Source {
		a.say("%s is up to date (%s).", id, gitsrc.Short(co.Commit))
		return nil
	}

	a.say("%s: %s → %s", id, gitsrc.Short(prev.Commit), gitsrc.Short(co.Commit))
	if repo == prev.Repository {
		if commits, err := co.Log(prev.Commit, co.Commit, src.Path); err != nil {
			a.say("  %v", err)
		} else {
			for _, c := range commits {
				a.say("  %s", c)
			}
			if stat, err := co.DiffStat(prev.Commit, co.Commit, src.Path); err == nil && stat != "" {
				a.say("%s", indent(stat, "  "))
			}
		}
	}
	if a.o.check {
		return nil
	}
	if state := a.localState(prev); state == "edited" && !a.o.force {
		return fmt.Errorf("plugins/%s has local edits that updating would overwrite: pass --force to update anyway", id)
	}
	ok, err := a.confirm(fmt.Sprintf("Update %s?", id))
	if err != nil {
		return err
	}
	if !ok {
		a.say("Left %s at %s.", id, gitsrc.Short(prev.Commit))
		return nil
	}

	base, err := validateFunc(a.paths.Config)
	if err != nil {
		return err
	}
	t := newTxn()
	defer t.cleanup()
	files, err := a.stage(t, co, src, id)
	if err != nil {
		return t.fail(err)
	}
	updated := prev
	updated.Repository, updated.Commit, updated.Source, updated.Module, updated.Files = repo, co.Commit, src, module, files
	when := nowFunc().UTC()
	updated.Updated = &when
	lock.Put(updated)
	if err := a.writeLock(t, lock); err != nil {
		lock.Put(prev)
		return t.fail(err)
	}
	now, err := validateFunc(a.paths.Config)
	if err != nil {
		lock.Put(prev)
		return t.fail(err)
	}
	if problems := a.problems(base, now, id); len(problems) > 0 {
		lock.Put(prev)
		t.rollback()
		return fmt.Errorf("the new version didn't load, so rexpkg kept %s:\n%s", gitsrc.Short(prev.Commit), bullets(problems))
	}
	t.commit()
	a.reload = true
	a.describe(id, base, now)
	a.say("✓ updated %s to %s", id, gitsrc.Short(co.Commit))
	return nil
}

func (a *app) cmdRemove(ids []string) error {
	if len(ids) == 0 {
		return errors.New("usage: rexpkg remove <id>...")
	}
	lock, err := a.ready()
	if err != nil {
		return err
	}
	failed := 0
	for _, id := range ids {
		if err := a.remove(lock, id); err != nil {
			fmt.Fprintf(a.errw, "rexpkg: %s: %v\n", id, err)
			failed++
		}
	}
	return summarize(failed, len(ids), "removed")
}

func (a *app) remove(lock *store.Lock, id string) error {
	old := lock.Get(id)
	if old == nil {
		return errors.New("rexpkg didn't install it: rexpkg list shows what it did")
	}
	prev := *old
	if state := a.localState(prev); state == "edited" && !a.o.force {
		return fmt.Errorf("plugins/%s has local edits: pass --force to remove it anyway", id)
	}
	base, err := validateFunc(a.paths.Config)
	if err != nil {
		return err
	}
	t := newTxn()
	defer t.cleanup()
	dir := a.paths.PluginDir(id)
	if fileExists(dir) {
		if err := t.moveAway(dir); err != nil {
			return t.fail(err)
		}
	}
	lock.Remove(id)
	if err := a.writeLock(t, lock); err != nil {
		lock.Put(prev)
		return t.fail(err)
	}
	now, err := validateFunc(a.paths.Config)
	if err != nil {
		lock.Put(prev)
		return t.fail(err)
	}
	if problems := a.problems(base, now, ""); len(problems) > 0 {
		lock.Put(prev)
		t.rollback()
		return fmt.Errorf("removing it broke the config, so rexpkg put it back:\n%s", bullets(problems))
	}
	t.commit()
	a.reload = true
	a.say("✓ removed %s. Its entry in rexpkg/options.lua stays; delete it if you don't need it.", id)
	return nil
}

// stage copies the plugin into place and returns the hash of its files.
func (a *app) stage(t *txn, co *gitsrc.Checkout, src recipe.Source, id string) (string, error) {
	dest := a.paths.PluginDir(id)
	staging := filepath.Join(a.paths.Plugins, "."+id+".rexpkg-new")
	os.RemoveAll(staging)
	t.removeAlways(staging)
	skipped, err := gitsrc.Stage(co, src, staging)
	if err != nil {
		return "", err
	}
	for _, s := range skipped {
		a.warn("skipped %s: rexpkg copies only regular files", s)
	}
	files, err := store.HashTree(staging)
	if err != nil {
		return "", err
	}
	if fileExists(dest) {
		if err := t.moveAway(dest); err != nil {
			return "", err
		}
	}
	if err := t.move(staging, dest); err != nil {
		return "", err
	}
	return files, nil
}

func (a *app) writeLock(t *txn, lock *store.Lock) error {
	if err := t.write(a.paths.Lock, lock.Encode()); err != nil {
		return err
	}
	return t.write(a.paths.Loader, []byte(store.Loader(lock)))
}

// checkNotLoadedByHand stops an install that would load a plugin twice.
func (a *app) checkNotLoadedByHand(plan recipe.Plan, id string) error {
	text, err := readOptional(a.paths.Config)
	if err != nil {
		return err
	}
	for _, mod := range []string{plan.Module, plan.ListedModule} {
		if mod == "" {
			continue
		}
		if n, line := store.FindRequire(text, mod); n != 0 {
			if a.o.force {
				a.warn("init.lua line %d already loads it (%s), so it will load twice until you remove that line", n, line)
				return nil
			}
			return fmt.Errorf("init.lua already loads it on line %d (%s). Remove that line and the files it loads, or pass --force", n, line)
		}
	}
	return nil
}

func (a *app) warnPlatform(e registry.Entry) {
	if len(e.Platforms) == 0 {
		return
	}
	here := map[string]string{"darwin": "macos", "linux": "linux", "windows": "windows", "freebsd": "freebsd"}[runtime.GOOS]
	if !slices.Contains(e.Platforms, here) {
		a.warn("%s lists %s, not this machine's %s", e.ID, strings.Join(e.Platforms, ", "), runtime.GOOS)
	}
}

// problems compares a check after a change with the one before it. id, when
// set, is the plugin that must have loaded.
func (a *app) problems(base, now *rex.Result, id string) []string {
	var out []string
	var before []string
	if base != nil {
		before = base.Errors()
	}
	for _, e := range now.Errors() {
		if !slices.Contains(before, e) {
			out = append(out, e)
		}
	}
	if now.Report.OptionsError != "" && (base == nil || base.Report.OptionsError != now.Report.OptionsError) {
		out = append(out, "rexpkg/options.lua: "+now.Report.OptionsError)
	}
	if id != "" && now.Report.Ran {
		if st := now.Report.Status(id); st == nil {
			out = append(out, "the loader didn't load it")
		} else if !st.OK {
			out = append(out, st.Error)
		}
	}
	return out
}

// describe prints what a plugin defines and binds, and what it clashes with.
func (a *app) describe(id string, base, now *rex.Result) {
	dirs := a.configDirs()
	var actions []string
	for _, act := range now.Check.Actions {
		if originOf(act.Source, dirs) == id {
			actions = append(actions, act.Name)
		}
	}
	if len(actions) > 0 {
		a.say("  actions: %s", strings.Join(actions, ", "))
	} else {
		a.say("  actions: none")
	}
	var keys []string
	for _, b := range now.Report.Bindings {
		if originOf(b.Source, dirs) == id {
			keys = append(keys, keyName(b)+" → "+target(b))
		}
	}
	if len(keys) > 0 {
		a.say("  keys:    %s", strings.Join(keys, ", "))
	} else {
		a.say("  keys:    none")
	}
	for _, c := range conflicts(now.Report.Bindings, dirs) {
		if slices.Contains(c.origins, id) {
			a.warn("%s is bound by %s; the last one wins. Change it in rexpkg/options.lua or your init.lua", c.key, strings.Join(c.labels, " and "))
		}
	}
	var before []string
	if base != nil {
		before = base.Warnings()
	}
	for _, w := range now.Warnings() {
		if !slices.Contains(before, w) {
			a.warn("%s", w)
		}
	}
}

func (a *app) configDirs() []string {
	dirs := []string{a.paths.Dir}
	if real, err := filepath.EvalSymlinks(a.paths.Dir); err == nil && real != a.paths.Dir {
		dirs = append(dirs, real)
	}
	return dirs
}

// originOf returns the id of the plugin a source like
// /…/plugins/clickup/init.lua:12 is in, or "" for any other file.
func originOf(source string, dirs []string) string {
	src := source
	if i := strings.LastIndexByte(src, ':'); i > 0 {
		if _, err := strconv.Atoi(src[i+1:]); err == nil {
			src = src[:i]
		}
	}
	rel := filepath.ToSlash(src)
	for _, d := range dirs {
		prefix := filepath.ToSlash(d) + "/"
		if strings.HasPrefix(rel, prefix) {
			rel = rel[len(prefix):]
			break
		}
	}
	if strings.HasPrefix(rel, "plugins/") {
		if id, _, ok := strings.Cut(rel[len("plugins/"):], "/"); ok {
			return id
		}
	}
	return ""
}

func fileOf(source string, dirs []string) string {
	src := source
	if i := strings.LastIndexByte(src, ':'); i > 0 {
		src = src[:i]
	}
	for _, d := range dirs {
		if rel, err := filepath.Rel(d, src); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return src
}

type conflict struct {
	key     string
	origins []string // plugin ids, "" for the person's own files
	labels  []string
}

// conflicts finds keys bound from more than one place.
func conflicts(bindings []rex.Binding, dirs []string) []conflict {
	type group struct {
		origins []string
		labels  []string
	}
	groups := map[string]*group{}
	var order []string
	for _, b := range bindings {
		k := keyName(b)
		g, ok := groups[k]
		if !ok {
			g = &group{}
			groups[k] = g
			order = append(order, k)
		}
		origin := originOf(b.Source, dirs)
		label := origin
		if origin == "" {
			label = "your " + fileOf(b.Source, dirs)
		}
		if !slices.Contains(g.labels, label) {
			g.origins = append(g.origins, origin)
			g.labels = append(g.labels, label)
		}
	}
	var out []conflict
	for _, k := range order {
		if g := groups[k]; len(g.labels) > 1 {
			out = append(out, conflict{key: k, origins: g.origins, labels: g.labels})
		}
	}
	return out
}

func keyName(b rex.Binding) string {
	if b.Mode != "" {
		return b.Mode + "/" + b.Key
	}
	return b.Key
}

func target(b rex.Binding) string {
	if b.Action != "" {
		return b.Action
	}
	return "a function"
}

func describeSource(s recipe.Source) string {
	if s.Path == "" {
		return "(repository root)"
	}
	return "(" + s.Path + ")"
}

func summarize(failed, total int, verb string) error {
	if failed == 0 {
		return nil
	}
	if total == 1 {
		return errors.New("nothing changed")
	}
	return fmt.Errorf("%d of %d plugins weren't %s", failed, total, verb)
}

func bullets(lines []string) string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = "  - " + strings.ReplaceAll(strings.TrimSpace(l), "\n", "\n    ")
	}
	return strings.Join(out, "\n")
}

func readOptional(path string) (string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return string(data), err
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
