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

- **Checks before it keeps a change.** Every install, update and removal is loaded with `rex config check` first. If the plugin fails to load, or the config gains an error, rexpkg puts every file back the way it was.
- **Loads each plugin on its own.** When a config raises an error while loading, Rex drops its actions. rexpkg loads every plugin inside its own `pcall`, so one that fails leaves the others working. `rexpkg doctor` shows why it failed.
- **Shows what a plugin adds.** After an install it lists the plugin's actions and keys, and warns about keys that something else already binds, whether in your `init.lua` or in another plugin.
- **Records the commit.** `lock.json` has the commit of every plugin. `rexpkg update` lists the new commits and changed files first, and won't overwrite your edits to a plugin without `--force`.
- **Reloads Rex** after a change to the config Rex reads. It doesn't when you point it at another file with `--config`, or pass `--no-reload`.

## Which plugins it installs

rexpkg installs plugins that `init.lua` loads (the `action` and `keymap` types) when their listing installs them in one of two ways rexpkg can follow exactly:

- `git clone` of the plugin's repository into `~/.config/rex/`
- `curl` of one `.lua` file from the plugin's repository

Everything else, such as install scripts, programs, or scripts run with `rex do`, keeps the listing's own steps: `rexpkg info <id>` shows them. rexpkg never runs a listing's commands. It only reads them to find where the Lua is. In December 2026 that made 10 of the registry's 23 plugins installable with rexpkg.

rexpkg installs every plugin into `plugins/<id>` and loads it as `plugins.<id>`, wherever its listing puts it. A single-file plugin such as `download` becomes `plugins/download/init.lua`.

## Options

`rexpkg/options.lua` holds the table each plugin's `setup` receives, by plugin id:

```lua
return {
  ["jira"] = { site = "your-team.atlassian.net", email = "you@example.com" },
  ["download"] = { key = "alt+cmd+s", selection_key = "alt+shift+cmd+s" },
}
```

On install, rexpkg adds an entry with the options the listing's `setup{...}` line shows, including any keys it binds. `--bare` adds `{}` instead. After that the entry is yours: rexpkg never changes it, and leaves it there when you remove the plugin. Each plugin's README lists its options. After editing, run `rex config reload`.

## Commands

| Command | What it does |
| --- | --- |
| `rexpkg init` | Sets up rexpkg: writes its files and adds `require("rexpkg")` to `init.lua`. |
| `rexpkg search [words]` | Lists the registry's plugins, or the ones matching the words. |
| `rexpkg info <id>` | Shows a plugin and how rexpkg installs it, or the listing's own steps. |
| `rexpkg install <id>...` | Installs plugins. `--ref` picks a branch, tag or commit. |
| `rexpkg update [id...]` | Updates plugins, all of them without ids. `--check` only shows what would change. |
| `rexpkg remove <id>...` | Removes plugins. |
| `rexpkg list` | Lists installed plugins, their commits, and which ones you edited. |
| `rexpkg doctor` | Loads your config and reports every plugin that fails, key clashes, and files out of place. Changes nothing. |

Flags: `--config PATH` to manage another `init.lua`, `--registry URL` to read another registry, `-y` to skip questions, `--no-reload`, `--refresh` to fetch the registry again. `rexpkg help` lists them all.

## Already installed a plugin by hand?

rexpkg won't install over it, since the plugin would then load twice. Delete its folder and its `require` line in `init.lua` first, then `rexpkg install <id>`. `--force` goes ahead anyway.

## Development

```sh
go test ./...
```

The tests in `internal/cli` run the real `rex config check` against a temporary folder and local git repositories. They skip when `rex` isn't installed, as in CI.

## License

MIT
