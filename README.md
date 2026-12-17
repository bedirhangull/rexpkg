# rexpkg

Install [Rex](https://www.superlogical.com/rex) plugins from the [community plugin registry](https://github.com/bedirhangull/rex-plugin-registry) with one command, then update or remove them the same way.

```sh
rexpkg init             # once: adds require("rexpkg") to your init.lua
rexpkg search jira
rexpkg install jira
rexpkg update
rexpkg remove jira
```

rexpkg is a community project. It is not affiliated with or endorsed by Superlogical, who make Rex.

## Install

rexpkg needs `git` and Rex's `rex` command.

```sh
brew install bedirhangull/tap/rexpkg
rexpkg init
```

Or with Go: `go install github.com/bedirhangull/rexpkg@latest`. The [releases](https://github.com/bedirhangull/rexpkg/releases) have builds for macOS and Linux.

## What it does

- **Keeps to its own files.** rexpkg adds one line to your `init.lua`, once, and works in its own files beside it:

  ```
  ~/.config/rex/
  ├── init.lua             yours; rexpkg init adds require("rexpkg")
  ├── rexpkg/
  │   ├── init.lua         the loader, written by rexpkg
  │   ├── options.lua      plugin options, yours to edit
  │   └── lock.json        what is installed, from which commit
  └── plugins/
      └── <id>/            each plugin rexpkg installed
  ```

  A plugin with a helper command also gets a link to it in `~/.local/bin`, so a shell finds it.

- **Checks before it keeps a change.** Every install, update and removal is loaded with `rex config check` first. If the plugin fails to load, or the config gains an error, rexpkg puts every file back the way it was.
- **Loads each plugin on its own.** When a config raises an error while loading, Rex drops its actions. rexpkg loads every plugin inside its own `pcall`, so one that fails leaves the others working. `rexpkg doctor` shows why it failed.
- **Shows what a plugin adds.** After an install it lists the plugin's actions and keys, and warns about keys that something else already binds, whether in your `init.lua` or in another plugin.
- **Records the commit.** `lock.json` has the commit of every plugin, or the release and its checksum for one that ships a built program. `rexpkg update` lists the new commits and changed files first, and won't overwrite your edits to a plugin without `--force`.
- **Reloads Rex** after a change to the config Rex reads. It doesn't when you point it at another file with `--config`, or pass `--no-reload`.

## Which plugins it installs

rexpkg never runs a listing's install commands. It installs a plugin in one of two ways.

**From the listing.** A plugin that `init.lua` loads (the `action` and `keymap` types) installs with nothing more when its listing fetches it in a way rexpkg can follow exactly:

- `git clone` of the plugin's repository into `~/.config/rex/`
- `curl` of one `.lua` file from the plugin's repository

rexpkg puts it in `plugins/<id>` and loads it as `plugins.<id>`, wherever its listing puts it. A single-file plugin such as `download` becomes `plugins/download/init.lua`.

**From a recipe.** A plugin that needs more, such as a helper command beside its Lua or a program from a release, installs from a recipe: a short file in the registry that says which files go where. The registry's maintainers write it, so the plugin's author doesn't have to change anything. rexpkg then:

- copies the files the recipe names into `plugins/<id>`, with the Lua under `lua/` and the commands under `bin/`, and adds `plugins/<id>/lua` to `package.path` so the plugin loads under its own module name;
- links the commands into `~/.local/bin`, or the folder `--bin-dir` or `REXPKG_BIN` names. It leaves a name alone when something else already has it, there or anywhere on your `PATH`, unless you pass `--force`;
- for a plugin that ships a built program, downloads the archive for your machine from the repository's latest release and checks it against the release's checksum file before unpacking it;
- prints what the recipe leaves to you, such as a hook to turn on.

`rexpkg info <id>` shows all of that before you install. rexpkg itself runs nothing it downloads. The plugin does, the way any plugin does once Rex loads it.

Everything else keeps the listing's own steps, which `rexpkg info <id>` shows: programs that only talk to Rex from outside, scripts run with `rex do`, and plugins that keep a background service running. In December 2026 rexpkg installs 14 of the registry's 23 plugins, four of them from recipes.

Listing a plugin of your own? The registry's [guide](https://github.com/bedirhangull/rex-plugin-registry/blob/main/AGENTS.md#installable-with-rexpkg) says what makes it installable, and how to try it before you open the pull request.

## Options

`rexpkg/options.lua` holds the table each plugin's `setup` receives, by plugin id:

```lua
return {
  ["jira"] = { site = "your-team.atlassian.net", email = "you@example.com" },
  ["download"] = { key = "alt+cmd+s", selection_key = "alt+shift+cmd+s" },
}
```

On install, rexpkg adds an entry with the options the listing's `setup{...}` line shows, including any keys it binds, or the ones its recipe starts with. `--bare` adds `{}` instead. After that the entry is yours: rexpkg never changes it, and leaves it there when you remove the plugin. Each plugin's README lists its options. After editing, run `rex config reload`.

## Commands

| Command | What it does |
| --- | --- |
| `rexpkg init` | Sets up rexpkg: writes its files and adds `require("rexpkg")` to `init.lua`. |
| `rexpkg search [words]` | Lists the registry's plugins, or the ones matching the words. |
| `rexpkg info <id>` | Shows a plugin and how rexpkg installs it, or the listing's own steps. |
| `rexpkg install <id>...` | Installs plugins. `--ref` picks a branch, tag or commit, or a release for a plugin installed from one. |
| `rexpkg update [id...]` | Updates plugins, all of them without ids. `--check` only shows what would change. |
| `rexpkg remove <id>...` | Removes plugins. |
| `rexpkg list` | Lists installed plugins, their commits or releases, and which ones you edited. |
| `rexpkg doctor` | Loads your config and reports every plugin that fails, key clashes, command links that went missing, and files out of place. Changes nothing. |

Flags: `--config PATH` to manage another `init.lua`, `--registry URL` to read another registry, `--bin-dir DIR` for where commands are linked, `-y` to skip questions, `--no-reload`, `--refresh` to fetch the registry again. `rexpkg help` lists them all.

With `--config`, rexpkg links no commands unless you also pass `--bin-dir`, so trying a plugin in a throwaway config leaves your own bin folder alone.

## Already installed a plugin by hand?

rexpkg won't install over it, since the plugin would then load twice, or Rex would load your copy in place of rexpkg's. Delete its folder and its `require` line in `init.lua` first, or run the plugin's own uninstaller if it has one, then `rexpkg install <id>`. `--force` goes ahead anyway.

## Development

```sh
go test ./...
```

The tests in `internal/cli` run the real `rex config check` against a temporary folder, local git repositories and a local release server. They skip when `rex` isn't installed, as in CI.

`internal/recipe` decides what rexpkg can install. The registry mirrors it in `scripts/rexpkg.mjs` to set the `rexpkg` flag the marketplace reads, and both test the same published registry file: change them together.

## License

MIT
