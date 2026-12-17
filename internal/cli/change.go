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
		a.say("%s is already installed at %s. rexpkg update %s gets the latest.", id, l.At(), id)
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
	if err := a.checkArranged(plan, id); err != nil {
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
	co, err := a.fetch(e.Repository, plan, ref)
	if err != nil {
		return err
	}
	defer co.Close()
	a.say("%s: %s at %s (%s)", id, e.Repository, at(co), e.License)

	t := newTxn()
	defer t.cleanup()
	files, err := a.stage(t, co, plan, plan.Source, id)
	if err != nil {
		return t.fail(err)
	}
	links, rep, err := a.link(t, id, commandsOf(plan), nil)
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
		if plan.Recipe != nil {
			seeded = recipe.Fill(seeded, dest)
		}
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
		Recipe: plan.RecipeHash, Tag: co.Tag, Digest: co.Digest, Links: links,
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
	a.sayLinks(id, rep)
	switch {
	case seeded == "{}":
		a.say("  options: none set. Add any to [%q] in rexpkg/options.lua.", id)
	case seeded != "" && plan.Recipe != nil:
		a.say("  options: start as %s. Check them in rexpkg/options.lua.", seeded)
	case seeded != "":
		a.say("  options: the listing's %s. Check them in rexpkg/options.lua.", seeded)
	default:
		a.say("  options: kept the [%q] entry already in rexpkg/options.lua.", id)
	}
	a.say("✓ installed %s", id)
	if plan.Recipe != nil {
		for _, note := range plan.Recipe.Notes {
			a.say("  note: %s", recipe.Fill(note, dest))
		}
	}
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
	// files are comes from the registry, in case that changed.
	plan := recipe.Plan{Managed: true, Source: prev.Source, Module: prev.Module}
	repo := prev.Repository
	e := reg.Find(id)
	var listed recipe.Plan
	if e != nil {
		listed = recipe.For(*e)
	}
	switch {
	case e != nil && listed.Managed:
		if e.Repository != repo || listed.Source.Kind != prev.Source.Kind || listed.Source.Path != prev.Source.Path {
			a.say("%s: its listing moved to %s %s", id, e.Repository, describeSource(listed.Source))
		}
		repo, plan = e.Repository, listed
		plan.Source.Ref = prev.Source.Ref
		if (plan.Source.Kind == recipe.Release) != (prev.Source.Kind == recipe.Release) {
			// A branch isn't a release tag, nor the other way round.
			plan.Source.Ref = ""
		}
	case prev.Arranged():
		why := "it's no longer in the registry"
		if e != nil {
			why = "rexpkg no longer installs it (" + listed.Reason + ")"
		}
		return fmt.Errorf("%s, and rexpkg needs its recipe from there to update it. It stays at %s", why, prev.At())
	case e == nil:
		a.warn("%s is no longer in the registry; updating it from %s", id, repo)
	}
	src := plan.Source

	co, err := a.fetch(repo, plan, src.Ref)
	if err != nil {
		return err
	}
	defer co.Close()
	same := co.Commit == prev.Commit && co.Tag == prev.Tag && repo == prev.Repository
	if same && src == prev.Source && plan.RecipeHash == prev.Recipe {
		a.say("%s is up to date (%s).", id, at(co))
		return nil
	}

	switch {
	case same:
		a.say("%s: the registry changed how it's installed; %s gets installed again", id, at(co))
	case co.Tag != "":
		a.say("%s: %s → %s", id, prev.At(), at(co))
		a.say("  what changed: %s/releases/tag/%s", repo, co.Tag)
	default:
		a.say("%s: %s → %s", id, prev.At(), at(co))
		if repo == prev.Repository && prev.Commit != "" {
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
	}
	if a.o.check {
		return nil
	}
	if state := a.localState(prev); state == "edited" && !a.o.force {
		return fmt.Errorf("plugins/%s has local edits that updating would overwrite: pass --force to update anyway", id)
	}
	if err := a.checkArranged(plan, id); err != nil {
		return err
	}
	ok, err := a.confirm(fmt.Sprintf("Update %s?", id))
	if err != nil {
		return err
	}
	if !ok {
		a.say("Left %s at %s.", id, prev.At())
		return nil
	}

	base, err := validateFunc(a.paths.Config)
	if err != nil {
		return err
	}
	t := newTxn()
	defer t.cleanup()
	files, err := a.stage(t, co, plan, src, id)
	if err != nil {
		return t.fail(err)
	}
	links, rep, err := a.link(t, id, commandsOf(plan), prev.Links)
	if err != nil {
		return t.fail(err)
	}
	updated := prev
	updated.Repository, updated.Commit, updated.Source, updated.Module, updated.Files = repo, co.Commit, src, plan.Module, files
	updated.Recipe, updated.Tag, updated.Digest, updated.Links = plan.RecipeHash, co.Tag, co.Digest, links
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
		return fmt.Errorf("the new version didn't load, so rexpkg kept %s:\n%s", prev.At(), bullets(problems))
	}
	t.commit()
	a.reload = true
	a.describe(id, base, now)
	a.sayLinks(id, rep)
	a.say("✓ updated %s to %s", id, at(co))
	return nil
}

// commandsOf lists the commands a plan's recipe links.
func commandsOf(plan recipe.Plan) []string {
	if plan.Recipe == nil {
		return nil
	}
	return plan.Recipe.Bin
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
	for _, l := range prev.Links {
		if a.ours(l.Path, id) {
			if err := t.moveAway(l.Path); err != nil {
				return t.fail(err)
			}
		}
	}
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
func (a *app) stage(t *txn, co *gitsrc.Checkout, plan recipe.Plan, src recipe.Source, id string) (string, error) {
	dest := a.paths.PluginDir(id)
	staging := filepath.Join(a.paths.Plugins, "."+id+".rexpkg-new")
	os.RemoveAll(staging)
	t.removeAlways(staging)
	var skipped []string
	var err error
	if plan.Recipe != nil {
		if skipped, err = gitsrc.Arrange(co, plan.Recipe.Files, staging); err == nil {
			err = finishTree(staging, dest, plan)
		}
	} else {
		skipped, err = gitsrc.Stage(co, src, staging)
	}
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

const maxKeysShown = 8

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
	// A plugin with a key mode of its own binds dozens; the first few say enough.
	if more := len(keys) - maxKeysShown; more > 1 {
		keys = append(keys[:maxKeysShown], fmt.Sprintf("and %d more", more))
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
	switch s.Kind {
	case recipe.Tree:
		return "(arranged by the registry's recipe)"
	case recipe.Release:
		return "(its latest release, arranged by the registry's recipe)"
	}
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
