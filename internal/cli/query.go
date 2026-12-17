package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/bedirhangull/rexpkg/internal/gitsrc"
	"github.com/bedirhangull/rexpkg/internal/recipe"
	"github.com/bedirhangull/rexpkg/internal/registry"
	"github.com/bedirhangull/rexpkg/internal/store"
)

func (a *app) cmdSearch(args []string) error {
	reg, err := a.registry()
	if err != nil {
		return err
	}
	words := make([]string, len(args))
	for i, w := range args {
		words[i] = strings.ToLower(w)
	}
	tw := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	n := 0
	for _, e := range reg.Plugins {
		if !matches(e, words) {
			continue
		}
		how := "rexpkg"
		if !recipe.For(e).Managed {
			how = "own steps"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", e.ID, e.Type, how, truncate(e.Description, 72))
		n++
	}
	tw.Flush()
	if n == 0 {
		a.say("No plugins match %q.", strings.Join(args, " "))
		return nil
	}
	a.say("\n%d plugins. \"rexpkg\" ones install with rexpkg install <id>; for the others, rexpkg info <id> shows their own steps.", n)
	return nil
}

func matches(e registry.Entry, words []string) bool {
	hay := strings.ToLower(strings.Join(append([]string{e.ID, e.Name, e.Description, e.Type}, e.Tags...), " "))
	for _, w := range words {
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}

func (a *app) cmdInfo(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: rexpkg info <id>")
	}
	reg, err := a.registry()
	if err != nil {
		return err
	}
	e := reg.Find(args[0])
	if e == nil {
		return fmt.Errorf("the registry has no plugin %q: try rexpkg search", args[0])
	}
	plan := recipe.For(*e)

	a.say("%s (%s)", e.Name, e.ID)
	a.say("%s", e.Description)
	a.say("")
	tw := tabwriter.NewWriter(a.out, 0, 0, 1, ' ', 0)
	fmt.Fprintf(tw, "type:\t%s\n", e.Type)
	fmt.Fprintf(tw, "repository:\t%s\n", e.Repository)
	if e.Path != "" {
		fmt.Fprintf(tw, "path:\t%s\n", e.Path)
	}
	if e.Homepage != "" {
		fmt.Fprintf(tw, "homepage:\t%s\n", e.Homepage)
	}
	author := e.Author.Name
	if e.Author.GitHub != "" {
		author += " (@" + e.Author.GitHub + ")"
	}
	fmt.Fprintf(tw, "author:\t%s\n", author)
	fmt.Fprintf(tw, "license:\t%s\n", e.License)
	if len(e.Platforms) > 0 {
		fmt.Fprintf(tw, "platforms:\t%s\n", strings.Join(e.Platforms, ", "))
	}
	if len(e.Tags) > 0 {
		fmt.Fprintf(tw, "tags:\t%s\n", strings.Join(e.Tags, ", "))
	}
	if lock, err := store.ReadLock(a.paths.Lock); err == nil {
		if l := lock.Get(e.ID); l != nil {
			fmt.Fprintf(tw, "installed:\t%s on %s\n", gitsrc.Short(l.Commit), l.Installed.Local().Format("2006-01-02"))
		}
	}
	tw.Flush()
	a.say("")

	if !plan.Managed {
		a.say("rexpkg doesn't install this one: %s. The listing's steps:", plan.Reason)
		if c := e.Install.Command; c != "" {
			a.say("\n  # in a shell\n%s", indent(c, "  "))
		}
		if c := e.Install.Config; c != "" {
			a.say("\n  -- in init.lua\n%s", indent(c, "  "))
		}
		if c := e.Install.Run; c != "" {
			a.say("\n  # to run it\n%s", indent(c, "  "))
		}
		return nil
	}
	what := "the repository"
	switch {
	case plan.Source.Kind == recipe.File:
		what = plan.Source.Path + " from the repository"
	case plan.Source.Path != "":
		what = plan.Source.Path + "/ from the repository"
	}
	branch := "its default branch"
	if plan.Source.Ref != "" {
		branch = "branch " + plan.Source.Ref
	}
	a.say("rexpkg install %s copies %s (%s) into plugins/%s and loads it with", e.ID, what, branch, e.ID)
	a.say("  require(%q).setup(options)", plan.Module)
	a.say("Its options start as the listing's: %s", plan.Options)
	return nil
}

func (a *app) cmdList(args []string) error {
	if len(args) != 0 {
		return errors.New("usage: rexpkg list")
	}
	lock, err := store.ReadLock(a.paths.Lock)
	if err != nil {
		return err
	}
	if len(lock.Plugins) == 0 {
		a.say("rexpkg hasn't installed any plugins in %s. Find one with rexpkg search.", a.paths.Dir)
		return nil
	}
	tw := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	for _, l := range lock.Plugins {
		date := l.Installed
		if l.Updated != nil {
			date = *l.Updated
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", l.ID, gitsrc.Short(l.Commit), date.Local().Format("2006-01-02"), a.localState(l))
	}
	return tw.Flush()
}

// localState says whether plugins/<id> is still as rexpkg left it.
func (a *app) localState(l store.Locked) string {
	dir := a.paths.PluginDir(l.ID)
	if _, err := os.Stat(dir); err != nil {
		return "missing"
	}
	sum, err := store.HashTree(dir)
	if err != nil {
		return "unreadable"
	}
	if sum != l.Files {
		return "edited"
	}
	return ""
}
