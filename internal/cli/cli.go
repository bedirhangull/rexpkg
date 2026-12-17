// Package cli implements rexpkg's commands.
package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bedirhangull/rexpkg/internal/gitsrc"
	"github.com/bedirhangull/rexpkg/internal/registry"
	"github.com/bedirhangull/rexpkg/internal/store"
)

const usage = `rexpkg installs Rex plugins listed in the community plugin registry.

Usage:
  rexpkg <command> [arguments] [flags]

Commands:
  init               Set up rexpkg in your Rex config: adds require("rexpkg") to init.lua
  search [words]     List the registry's plugins, or the ones matching words
  info <id>          Show a plugin and how rexpkg installs it
  install <id>...    Install plugins
  update [id...]     Update installed plugins, all of them when no id is given
  remove <id>...     Remove plugins
  list               List the plugins rexpkg installed
  doctor             Check rexpkg's files and load every plugin to find problems
  version            Print rexpkg's version

Flags:
  --config PATH      The init.lua to manage (default: REX_CONFIG, else ~/.config/rex/init.lua)
  --registry URL     The registry to read, a URL or a file (default: the community registry)
  --refresh          Fetch the registry again instead of using the copy from the last 10 minutes
  -y, --yes          Don't ask before changing anything
  --no-reload        Don't reload Rex's configuration after a change
  --ref REF          install: a branch, tag or commit instead of the listing's branch
  --bare             install: start with empty options instead of the listing's setup{...}
  --check            update: show what would change and change nothing
  --bin-dir DIR      install, update: where a plugin's commands are linked (default:
                     REXPKG_BIN, else ~/.local/bin)
  --force            install: replace a plugins/<id> folder or a command rexpkg didn't
                     make, or install when init.lua already loads the plugin; update,
                     remove: go ahead over local edits

rexpkg checks every change with rex config check before keeping it, and puts
everything back when the plugin fails to load.

rexpkg is a community project. It is not affiliated with or endorsed by
Superlogical, who make Rex.
`

type options struct {
	config   string
	registry string
	ref      string
	binDir   string
	yes      bool
	noReload bool
	refresh  bool
	force    bool
	bare     bool
	check    bool
}

type app struct {
	o         options
	version   string
	out       io.Writer
	errw      io.Writer
	in        *os.File
	paths     store.Paths
	live      bool   // paths.Config is the account's own init.lua
	binDir    string // where plugins' commands are linked; "" links nothing
	binChosen bool   // binDir came from --bin-dir or REXPKG_BIN
	noBin     string // why, when binDir is ""
	reg       *registry.Registry
	fetcher   gitsrc.Fetcher
	reload    bool // a change was kept and Rex should read its configuration again
}

// newFetcher makes the git fetcher. Tests replace it to clone local repositories.
var newFetcher = func() gitsrc.Fetcher { return gitsrc.Fetcher{} }

// Run runs rexpkg with these arguments.
func Run(args []string, version string) error {
	return run(args, version, os.Stdout, os.Stderr)
}

func run(args []string, version string, out, errw io.Writer) error {
	o, rest, err := parseArgs(args)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		fmt.Fprint(out, usage)
		return nil
	}
	cmd, rest := rest[0], rest[1:]
	a := &app{o: o, version: version, out: out, errw: errw, in: os.Stdin, fetcher: newFetcher()}

	switch cmd {
	case "help", "-h", "--help":
		fmt.Fprint(out, usage)
		return nil
	case "version", "--version":
		fmt.Fprintln(a.out, "rexpkg", version)
		return nil
	}

	if err := a.setup(); err != nil {
		return err
	}
	switch cmd {
	case "init":
		return a.cmdInit(rest)
	case "search":
		return a.cmdSearch(rest)
	case "info":
		return a.cmdInfo(rest)
	case "install", "add":
		return a.finish(a.cmdInstall(rest))
	case "update", "upgrade":
		return a.finish(a.cmdUpdate(rest))
	case "remove", "uninstall", "rm":
		return a.finish(a.cmdRemove(rest))
	case "list", "ls":
		return a.cmdList(rest)
	case "doctor":
		return a.cmdDoctor(rest)
	default:
		return fmt.Errorf("unknown command %q: run rexpkg help", cmd)
	}
}

func parseArgs(args []string) (options, []string, error) {
	var o options
	values := map[string]*string{
		"--config": &o.config, "--registry": &o.registry, "--ref": &o.ref, "--bin-dir": &o.binDir,
	}
	bools := map[string]*bool{
		"-y": &o.yes, "--yes": &o.yes, "--no-reload": &o.noReload, "--refresh": &o.refresh,
		"--force": &o.force, "--bare": &o.bare, "--check": &o.check,
	}
	var rest []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			rest = append(rest, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			rest = append(rest, arg)
			continue
		}
		if arg == "-h" || arg == "--help" || arg == "--version" {
			rest = append(rest, arg)
			continue
		}
		name, value, hasValue := strings.Cut(arg, "=")
		if p, ok := values[name]; ok {
			if !hasValue {
				if i+1 >= len(args) {
					return o, nil, fmt.Errorf("%s needs a value", name)
				}
				i++
				value = args[i]
			}
			*p = value
			continue
		}
		if p, ok := bools[name]; ok && !hasValue {
			*p = true
			continue
		}
		return o, nil, fmt.Errorf("unknown flag %s: run rexpkg help", arg)
	}
	return o, rest, nil
}

func (a *app) setup() error {
	def, err := store.DefaultConfigPath()
	if err != nil {
		return err
	}
	config := def
	if a.o.config != "" {
		if config, err = store.Expand(a.o.config); err != nil {
			return err
		}
		if st, err := os.Stat(config); err == nil && st.IsDir() {
			config = filepath.Join(config, "init.lua")
		}
	}
	a.paths = store.For(config)
	a.live = store.SameFile(config, def)
	return a.binFolder()
}

// registry loads the registry once.
func (a *app) registry() (*registry.Registry, error) {
	if a.reg != nil {
		return a.reg, nil
	}
	loc := a.o.registry
	if loc == "" {
		loc = os.Getenv("REXPKG_REGISTRY")
	}
	if loc == "" {
		loc = registry.DefaultURL
	}
	cache := ""
	if dir, err := os.UserCacheDir(); err == nil {
		cache = filepath.Join(dir, "rexpkg")
	}
	src := registry.Source{
		Location:  loc,
		CacheDir:  cache,
		MaxAge:    10 * time.Minute,
		Refresh:   a.o.refresh,
		UserAgent: "rexpkg/" + a.version,
	}
	r, warning, err := src.Load()
	if err != nil {
		return nil, err
	}
	if warning != "" {
		a.warn("%s", warning)
	}
	a.reg = r
	return r, nil
}

// finish reloads Rex after a command that kept a change, even one that
// failed partway, since the changes before the failure were kept.
func (a *app) finish(err error) error {
	if a.reload {
		a.reloadRex()
	}
	return err
}

func (a *app) reloadRex() {
	if a.o.noReload {
		fmt.Fprintln(a.out, "Run rex config reload to apply the changes.")
		return
	}
	if !a.live {
		fmt.Fprintf(a.out, "%s isn't the config Rex reads by default, so rexpkg didn't reload Rex.\n", a.paths.Config)
		return
	}
	if err := reloadFunc(); err != nil {
		a.warn("couldn't reload Rex (%v). The changes apply the next time Rex reads its config.", err)
		return
	}
	fmt.Fprintln(a.out, "Reloaded Rex's config.")
}
