package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bedirhangull/rexpkg/internal/gitsrc"
	"github.com/bedirhangull/rexpkg/internal/rex"
	"github.com/bedirhangull/rexpkg/internal/store"
)

// cmdDoctor checks rexpkg's files and loads the configuration to find
// problems. It changes nothing.
func (a *app) cmdDoctor(args []string) error {
	if len(args) != 0 {
		return errors.New("usage: rexpkg doctor")
	}
	p := a.paths
	errorsFound := 0
	ok := func(format string, args ...any) { a.say("  ok    "+format, args...) }
	bad := func(format string, args ...any) { errorsFound++; a.say("  error "+format, args...) }
	note := func(format string, args ...any) { a.say("  note  "+format, args...) }

	a.say("Tools")
	if err := gitsrc.Available(); err != nil {
		bad("%v", err)
	} else {
		ok("git")
	}
	rexReady := rex.Available() == nil
	if !rexReady {
		bad("%v", rex.ErrNoRex)
	} else if v, err := rex.Version(); err == nil {
		ok("%s", v)
	}

	a.say("\nFiles in %s", p.Dir)
	text, err := readOptional(p.Config)
	if err != nil {
		return err
	}
	if line, _ := store.FindRequire(text, "rexpkg"); line == 0 {
		bad("init.lua doesn't load rexpkg: run rexpkg init")
	} else {
		ok("init.lua loads rexpkg on line %d", line)
	}
	lock, err := store.ReadLock(p.Lock)
	if err != nil {
		bad("%v", err)
		return fmt.Errorf("%d problems", errorsFound)
	}
	loader, err := os.ReadFile(p.Loader)
	switch {
	case err != nil:
		bad("rexpkg/init.lua is missing: run rexpkg init")
	case string(loader) != store.Loader(lock):
		// A loader from an older rexpkg still loads the plugins that
		// version could install, so only the newer kind makes it an error.
		say := note
		for _, l := range lock.Plugins {
			if l.Arranged() {
				say = bad
			}
		}
		say("rexpkg/init.lua isn't what this rexpkg writes for rexpkg/lock.json: run rexpkg init to write it again")
	default:
		ok("rexpkg/init.lua matches rexpkg/lock.json (%d plugins)", len(lock.Plugins))
	}
	if !fileExists(p.Options) {
		bad("rexpkg/options.lua is missing: run rexpkg init")
	}
	var offPath []string
	for _, l := range lock.Plugins {
		switch a.localState(l) {
		case "missing":
			bad("plugins/%s is missing: rexpkg remove %s, then install it again", l.ID, l.ID)
		case "edited":
			note("plugins/%s has local edits; rexpkg update won't overwrite them without --force", l.ID)
		}
		for _, link := range l.Links {
			dir := filepath.Dir(link.Path)
			switch {
			case !a.ours(link.Path, l.ID):
				note("%s is no longer rexpkg's link to %s's %s: remove %s and install it again to link it", tilde(link.Path), l.ID, link.Name, l.ID)
			case !onPath(dir):
				if !slices.Contains(offPath, dir) {
					offPath = append(offPath, dir)
				}
			}
		}
	}
	for _, dir := range offPath {
		note("%s isn't on your PATH, so a shell won't find the commands rexpkg linked there", tilde(dir))
	}

	if !rexReady {
		return fmt.Errorf("%d problems", errorsFound)
	}
	a.say("\nLoading %s", p.Config)
	res, err := validateFunc(p.Config)
	if err != nil {
		bad("%v", err)
		return fmt.Errorf("%d problems", errorsFound)
	}
	for _, e := range res.Errors() {
		bad("%s", oneLine(e))
	}
	for _, w := range res.Warnings() {
		note("%s", oneLine(w))
	}
	if !res.Report.Ran {
		bad("rexpkg's loader didn't run")
	} else {
		if res.Report.OptionsError != "" {
			bad("rexpkg/options.lua: %s", oneLine(res.Report.OptionsError))
		}
		for _, st := range res.Report.Plugins {
			if st.OK {
				ok("%s loaded", st.ID)
			} else {
				bad("%s failed to load: %s", st.ID, oneLine(st.Error))
			}
		}
		for _, c := range conflicts(res.Report.Bindings, a.configDirs()) {
			note("%s is bound by %s; the last one wins", c.key, strings.Join(c.labels, " and "))
		}
	}

	if errorsFound > 0 {
		return fmt.Errorf("%d problems", errorsFound)
	}
	a.say("\nNo problems found.")
	return nil
}

func oneLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i] + " …"
	}
	return s
}
