// Package registry reads the published Rex plugin registry.
package registry

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DefaultURL is the registry the Publish workflow of rex-plugin-registry builds.
const DefaultURL = "https://bedirhangull.github.io/rex-plugin-registry/registry.json"

// Author is who wrote a plugin.
type Author struct {
	Name   string `json:"name"`
	GitHub string `json:"github,omitempty"`
}

// Install holds the copy-paste steps a listing shows.
type Install struct {
	Command string `json:"command,omitempty"`
	Config  string `json:"config,omitempty"`
	Run     string `json:"run,omitempty"`
}

// Recipe says how rexpkg installs a plugin whose listing it can't follow:
// one with helper commands, its Lua in a folder of its own, or a release
// archive. The registry's maintainers write it; the plugin's author doesn't
// have to do anything.
//
// rexpkg arranges the plugin as plugins/<id>/ with its Lua under lua/ (which
// goes on package.path) and its commands under bin/.
type Recipe struct {
	// Module is what init.lua would require, such as rex-beside.
	Module string `json:"module"`
	// Files maps a path in the repository, or in the release archive, to
	// where it goes in the plugin's folder. Empty copies everything as it is.
	Files map[string]string `json:"files,omitempty"`
	// Bin names the commands in the plugin's bin/ to link into the person's
	// own bin folder.
	Bin []string `json:"bin,omitempty"`
	// Replace swaps placeholders in a file of the plugin's folder: file,
	// then placeholder, then its text. {dir} and {bin} stand for the
	// plugin's folder and its bin/.
	Replace map[string]map[string]string `json:"replace,omitempty"`
	// Options is the Lua table the plugin's setup starts with. {dir} and
	// {bin} work here too.
	Options string `json:"options,omitempty"`
	// Notes are shown after an install: what is left for the person to do.
	Notes []string `json:"notes,omitempty"`
	// Release takes the files from the repository's latest GitHub release
	// instead of its source tree.
	Release *Release `json:"release,omitempty"`
}

// Release names the archive of a GitHub release to install from.
type Release struct {
	// Asset is the archive's name. {tag}, {version} (the tag without a
	// leading v), {os} and {arch} are filled in.
	Asset string `json:"asset"`
	// Checksums is the release file listing each asset's SHA-256.
	Checksums string `json:"checksums,omitempty"`
	// Strip drops this many leading folders from every path in the archive.
	Strip int `json:"strip,omitempty"`
}

// Entry is one listed plugin.
type Entry struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	Type          string   `json:"type"`
	Repository    string   `json:"repository"`
	Author        Author   `json:"author"`
	License       string   `json:"license"`
	Path          string   `json:"path,omitempty"`
	Homepage      string   `json:"homepage,omitempty"`
	Tags          []string `json:"tags,omitempty"`
	Platforms     []string `json:"platforms,omitempty"`
	MinRexVersion string   `json:"minRexVersion,omitempty"`
	Install       Install  `json:"install"`
	// Recipe is kept as published, so a recipe this rexpkg can't read
	// leaves the rest of the registry readable. recipe.For decodes it.
	Recipe json.RawMessage `json:"recipe,omitempty"`
}

// Registry is the published file.
type Registry struct {
	Version     int     `json:"version"`
	GeneratedAt string  `json:"generatedAt"`
	Plugins     []Entry `json:"plugins"`
}

// Find returns the entry with this id, or nil.
func (r *Registry) Find(id string) *Entry {
	for i := range r.Plugins {
		if r.Plugins[i].ID == id {
			return &r.Plugins[i]
		}
	}
	return nil
}

// Parse reads a registry file.
func Parse(data []byte) (*Registry, error) {
	var r Registry
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("read the registry: %w", err)
	}
	if r.Version != 1 {
		return nil, fmt.Errorf("the registry is version %d and this rexpkg reads version 1: update rexpkg", r.Version)
	}
	return &r, nil
}

// Source says where to read the registry from.
type Source struct {
	Location  string // an http(s) URL or a file path
	CacheDir  string // where to keep the last copy; "" for none
	MaxAge    time.Duration
	Refresh   bool // fetch even when the cached copy is fresh
	UserAgent string
}

// Load returns the registry. When the fetch failed and an older cached copy
// was used instead, the second result says so.
func (s Source) Load() (*Registry, string, error) {
	if !strings.HasPrefix(s.Location, "https://") && !strings.HasPrefix(s.Location, "http://") {
		data, err := os.ReadFile(s.Location)
		if err != nil {
			return nil, "", fmt.Errorf("read the registry: %w", err)
		}
		r, err := Parse(data)
		return r, "", err
	}

	cache := ""
	if s.CacheDir != "" {
		sum := sha256.Sum256([]byte(s.Location))
		cache = filepath.Join(s.CacheDir, "registry-"+hex.EncodeToString(sum[:6])+".json")
		if !s.Refresh {
			if st, err := os.Stat(cache); err == nil && time.Since(st.ModTime()) < s.MaxAge {
				if data, err := os.ReadFile(cache); err == nil {
					if r, err := Parse(data); err == nil {
						return r, "", nil
					}
				}
			}
		}
	}

	data, err := fetch(s.Location, s.UserAgent)
	if err != nil {
		if cache != "" {
			if old, rerr := os.ReadFile(cache); rerr == nil {
				if r, perr := Parse(old); perr == nil {
					when := "earlier"
					if st, serr := os.Stat(cache); serr == nil {
						when = st.ModTime().Format("2006-01-02 15:04")
					}
					return r, fmt.Sprintf("couldn't fetch the registry (%v), so this uses the copy from %s", err, when), nil
				}
			}
		}
		return nil, "", fmt.Errorf("fetch the registry: %w", err)
	}
	r, err := Parse(data)
	if err != nil {
		return nil, "", err
	}
	if cache != "" {
		if err := os.MkdirAll(s.CacheDir, 0o755); err == nil {
			tmp := cache + ".tmp"
			if os.WriteFile(tmp, data, 0o644) == nil {
				_ = os.Rename(tmp, cache)
			}
		}
	}
	return r, "", nil
}

func fetch(url, userAgent string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 16<<20))
}
