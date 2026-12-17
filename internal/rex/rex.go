// Package rex runs the rex command: to check a configuration without
// applying it, and to reload the running server's configuration.
package rex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/bedirhangull/rexpkg/internal/store"
)

// Diagnostic is an error or warning from loading a configuration.
type Diagnostic struct {
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

// Action is one action a configuration defines.
type Action struct {
	Name   string `json:"name"`
	Title  string `json:"title"`
	Source string `json:"source"`
}

// Check is the part of rex config check --json rexpkg reads.
type Check struct {
	Path        string       `json:"path"`
	Exists      bool         `json:"exists"`
	Bindings    int          `json:"bindings"`
	Actions     []Action     `json:"actions"`
	Diagnostics []Diagnostic `json:"diagnostics"`
}

// PluginStatus says whether the loader loaded one plugin.
type PluginStatus struct {
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

// Binding is a key binding the configuration had made by the end of the loader.
type Binding struct {
	Key    string `json:"key"`
	Mode   string `json:"mode"`
	Action string `json:"action"`
	Source string `json:"source"`
}

// Report is what rexpkg's loader writes when ReportEnv is set.
type Report struct {
	Ran          bool // false when the loader never ran
	OptionsError string
	Plugins      []PluginStatus
	Bindings     []Binding
}

// Status returns the loader's result for one plugin, or nil.
func (r Report) Status(id string) *PluginStatus {
	for i := range r.Plugins {
		if r.Plugins[i].ID == id {
			return &r.Plugins[i]
		}
	}
	return nil
}

// Result is one check of a configuration.
type Result struct {
	Check  Check
	Report Report
}

// Errors returns the messages of the error diagnostics.
func (r *Result) Errors() []string { return r.messages("error") }

// Warnings returns the messages of the warning diagnostics.
func (r *Result) Warnings() []string { return r.messages("warning") }

func (r *Result) messages(severity string) []string {
	var out []string
	for _, d := range r.Check.Diagnostics {
		if d.Severity == severity {
			out = append(out, d.Message)
		}
	}
	return out
}

// ErrNoRex means the rex command is not installed.
var ErrNoRex = errors.New("rexpkg needs the rex command to check your configuration: https://www.superlogical.com/rex")

// Available reports whether rex can be run.
func Available() error {
	if _, err := exec.LookPath("rex"); err != nil {
		return ErrNoRex
	}
	return nil
}

// Version returns the first line of rex version.
func Version() (string, error) {
	out, err := exec.Command("rex", "version").Output()
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(string(out), "\n")
	return strings.TrimSpace(line), nil
}

// Validate loads the configuration at config with rex config check, which
// runs it in this process without touching the server, and collects the
// report rexpkg's loader writes.
func Validate(config string) (*Result, error) {
	dir, err := os.MkdirTemp("", "rexpkg-check-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	reportPath := filepath.Join(dir, "report.json")

	cmd := exec.Command("rex", "config", "check", "--json", config)
	cmd.Env = append(os.Environ(), store.ReportEnv+"="+reportPath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()

	var res Result
	if err := json.Unmarshal(stdout.Bytes(), &res.Check); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" && runErr != nil {
			msg = runErr.Error()
		}
		return nil, fmt.Errorf("rex config check: %s", msg)
	}
	if data, err := os.ReadFile(reportPath); err == nil {
		rep, err := decodeReport(data)
		if err != nil {
			return nil, fmt.Errorf("read the loader's report: %w", err)
		}
		res.Report = rep
	}
	return &res, nil
}

// Rex encodes an empty Lua table as {}, so a list may arrive as an object.
func decodeReport(data []byte) (Report, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return Report{}, err
	}
	r := Report{Ran: true}
	if v, ok := raw["options_error"]; ok {
		if err := json.Unmarshal(v, &r.OptionsError); err != nil {
			return Report{}, err
		}
	}
	if err := list(raw["plugins"], &r.Plugins); err != nil {
		return Report{}, err
	}
	if err := list(raw["bindings"], &r.Bindings); err != nil {
		return Report{}, err
	}
	return r, nil
}

func list(raw json.RawMessage, v any) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return nil
	}
	return json.Unmarshal(raw, v)
}

// Reload asks the running server to read its configuration again. It does
// not start a server that isn't running.
func Reload() error {
	cmd := exec.Command("rex", "config", "reload", "--autostart=false")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return errors.New(msg)
	}
	return nil
}
