package claudebridge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// anthropicDefault is where Claude Code sends its model calls when its environment names no
// ANTHROPIC_BASE_URL.
const anthropicDefault = "https://api.anthropic.com"

// recordingBacklogLimit bounds what the loop holds of Claude Code's stdout not acted on
// (bridge.backlog): while a hand-over's record is made durable, and while output waits for its
// record (outputwire.go), past which Claude Code's writes wait on the pipe. The capture holds as
// much of one model answer (captureHoldDefault), so a hand-over waiting for Claude Code to read
// that answer finds its stdout read at least as far.
const recordingBacklogLimit = captureHoldDefault

// startCapture starts the capture (capture.go) on journal, open already, and answers what Claude
// Code's environment gains for it and how to stop it. Where it cannot start, Claude Code calls
// its model directly and the hand-overs name no capture, so no restart replays one
// (recoverAttempt): the bridge runs, and recovery stays closed.
func (b *bridge) startCapture(ctx context.Context, journal *Journal) (env []string, stop func()) {
	if journal == nil {
		b.log.Printf("Claude Code calls its model directly: the journal a capture records in is not open")
		return nil, func() {}
	}
	if why := b.cfg.captureBypass(); why != "" {
		b.log.Printf("Claude Code calls its model directly, and no capture starts: %s, so not every model call would go through it", why)
		return nil, func() {}
	}
	upstream, err := url.Parse(captureUpstream(b.cfg.Env))
	if err == nil {
		id, gate, holds := newCaptureID(), &CaptureGate{}, newCaptureHolds()
		version, setting := b.captureCoverage(ctx)
		var base string
		var stopped func() error
		base, stopped, err = StartCapture(context.WithoutCancel(ctx), CaptureConfig{ID: id, Journal: journal, Gate: gate,
			Upstream: upstream, Log: b.log, Clock: b.cfg.clock(), ClaudeVersion: version, UncoveredSetting: setting, holds: holds})
		if err == nil {
			b.captureID, b.captureGate, b.captureHolds, b.claudeVersion = id, gate, holds, version
			b.log.Printf("capture %s forwards Claude Code's model calls to %s", id, upstream.Redacted())
			return captureEnv(b.cfg.Env, base), func() { _ = stopped() }
		}
	}
	b.log.Printf("Claude Code calls its model directly: the capture cannot start: %v", err)
	return nil, func() {}
}

// captureUpstream is the provider Claude Code would call without the capture.
func captureUpstream(env []string) string {
	if upstream := envValue(env, "ANTHROPIC_BASE_URL"); upstream != "" {
		return upstream
	}
	return anthropicDefault
}

// providerSwitches are the variables with which Claude Code sends its model calls somewhere
// ANTHROPIC_BASE_URL does not name. Claude Code 2.1.310 and 2.1.311 choose the provider in one
// function (Ae and Te): a gateway credential first, then the first of the six CLAUDE_CODE_USE_*
// read as on, else ANTHROPIC_BASE_URL's provider. CLAUDE_CODE_USE_GATEWAY sets that gateway
// credential.
var providerSwitches = []string{"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_USE_ANTHROPIC_AWS",
	"CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD", "CLAUDE_CODE_USE_MANTLE", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_GATEWAY"}

// switchOn is Claude Code's reading of a boolean variable (Le in both versions): 1, true, yes or
// on, in any case, spaces trimmed.
func switchOn(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// managedSettingsDir is where Claude Code on Linux reads managed settings.
const managedSettingsDir = "/etc/claude-code"

// captureBypass is why some model call of Claude Code's may not go through the capture, or "":
// a provider switch in the environment, or a settings source Claude Code applies to its own
// environment (settingsSources) whose env sets ANTHROPIC_BASE_URL or a switch, or a gateway login
// the configuration directory stores. A source that exists and cannot be read or parsed counts as
// one that sets them: the capture is a witness only where it sees every call.
func (cfg Config) captureBypass() string {
	for _, name := range providerSwitches {
		if switchOn(envValue(cfg.Env, name)) {
			return name + " in the bridge's environment"
		}
	}
	if why := cfg.eachSettingsSource(envBypass); why != "" {
		return why
	}
	config, err := claudeConfigDir(cfg.Env)
	if err != nil {
		return "the Claude configuration directory is unknown: " + err.Error()
	}
	return gatewayLogin(filepath.Join(config, ".credentials.json"))
}

// foreignPromptHook is why a UserPromptSubmit hook Legion does not own may run when Claude Code
// takes a frame, or "": a settings source Claude Code reads (settingsSources) names one. Legion's
// own hooks come from its plugins' hooks.json and the launcher writes none into a settings
// source, so each hook a settings source names is another's. A source that exists and cannot be
// read or parsed counts as one that names one.
func (cfg Config) foreignPromptHook() string {
	return cfg.eachSettingsSource(promptHook)
}

// eachSettingsSource is the first reason check gives for a settings source Claude Code reads
// (settingsSources), or why a source that exists cannot be read, or "".
func (cfg Config) eachSettingsSource(check func(source string, settings []byte) string) string {
	paths, inline, why := cfg.settingsSources()
	if why != "" {
		return why
	}
	if inline != "" {
		if why := check("--settings", []byte(inline)); why != "" {
			return why
		}
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return path + " cannot be read: " + err.Error()
		}
		if why := check(path, data); why != "" {
			return why
		}
	}
	return ""
}

// settingsSources is where Claude Code reads its settings: userSettings, the global config,
// policySettings and its drop-ins, projectSettings and localSettings of each project directory,
// and flagSettings, a file or, where the --settings argument is JSON, inline. why is why they
// cannot all be named, or "".
func (cfg Config) settingsSources() (paths []string, inline, why string) {
	config, err := claudeConfigDir(cfg.Env)
	if err != nil {
		return nil, "", "the Claude configuration directory is unknown: " + err.Error()
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, "", "the working directory Claude Code reads project settings from is unknown: " + err.Error()
	}
	global := filepath.Join(config, ".claude.json")
	if envValue(cfg.Env, "CLAUDE_CONFIG_DIR") == "" {
		global = filepath.Join(filepath.Dir(config), ".claude.json")
	}
	paths = []string{filepath.Join(config, "settings.json"), global, filepath.Join(managedSettingsDir, "managed-settings.json")}
	dropIns, err := filepath.Glob(filepath.Join(managedSettingsDir, "managed-settings.d", "*.json"))
	if err != nil {
		return nil, "", "the managed settings cannot be listed: " + err.Error()
	}
	paths = append(paths, dropIns...)
	for _, dir := range projectDirs(cwd) {
		paths = append(paths, filepath.Join(dir, ".claude", "settings.json"), filepath.Join(dir, ".claude", "settings.local.json"))
	}
	if flag, ok := settingsFlag(cfg.Argv); ok {
		if strings.HasPrefix(strings.TrimSpace(flag), "{") {
			inline = flag
		} else {
			paths = append(paths, flag)
		}
	}
	return paths, inline, ""
}

// envBypass is why settings, the text of source, set Claude Code's model calls elsewhere, or "".
func envBypass(source string, settings []byte) string {
	var parsed struct {
		Env map[string]any `json:"env"`
	}
	if err := json.Unmarshal(settings, &parsed); err != nil {
		return source + " cannot be parsed: " + err.Error()
	}
	for name, value := range parsed.Env {
		name = strings.ToUpper(name)
		if name == "ANTHROPIC_BASE_URL" || slices.Contains(providerSwitches, name) && switchOn(fmt.Sprint(value)) {
			return source + " sets " + name
		}
	}
	return ""
}

// promptHook is why settings, the text of source, name a UserPromptSubmit hook, or "".
func promptHook(source string, settings []byte) string {
	var parsed struct {
		Hooks map[string]json.RawMessage `json:"hooks"`
	}
	if err := json.Unmarshal(settings, &parsed); err != nil {
		return source + " cannot be parsed: " + err.Error()
	}
	raw, ok := parsed.Hooks["UserPromptSubmit"]
	if !ok {
		return ""
	}
	var groups []struct {
		Hooks []json.RawMessage `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &groups); err != nil {
		return source + "'s UserPromptSubmit hooks cannot be parsed: " + err.Error()
	}
	for _, group := range groups {
		if len(group.Hooks) > 0 {
			return source + " names a UserPromptSubmit hook"
		}
	}
	return ""
}

// gatewayLogin is why a stored gateway login could make Claude Code call a gateway, or "": the
// credential store Claude Code keeps on Linux in its configuration directory holds one
// (enterpriseGateway), or cannot be read.
func gatewayLogin(path string) string {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if err != nil {
		return path + " cannot be read: " + err.Error()
	}
	var stored map[string]json.RawMessage
	if err := json.Unmarshal(data, &stored); err != nil {
		return path + " cannot be parsed: " + err.Error()
	}
	if _, ok := stored["enterpriseGateway"]; ok {
		return path + " holds a gateway login"
	}
	return ""
}

// projectDirs is where Claude Code reads project and local settings: the working directory, and
// the root of the git repository it is in where that is another directory.
func projectDirs(cwd string) []string {
	dirs := []string{cwd}
	for dir := cwd; ; {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			if dir != cwd {
				dirs = append(dirs, dir)
			}
			return dirs
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return dirs
		}
		dir = parent
	}
}

// settingsFlag is the value of the --settings argument of argv, Claude Code's command line.
func settingsFlag(argv []string) (string, bool) {
	for i, arg := range argv {
		if value, ok := strings.CutPrefix(arg, "--settings="); ok {
			return value, true
		}
		if arg == "--settings" && i+1 < len(argv) {
			return argv[i+1], true
		}
	}
	return "", false
}

// captureEnv points Claude Code's model calls at the capture's base URL, and keeps any proxy its
// environment names from carrying them: the loopback address joins NO_PROXY and no_proxy.
func captureEnv(env []string, base string) []string {
	return []string{"ANTHROPIC_BASE_URL=" + base,
		"NO_PROXY=" + withLoopback(envValue(env, "NO_PROXY")),
		"no_proxy=" + withLoopback(envValue(env, "no_proxy"))}
}

func withLoopback(hosts string) string {
	for _, host := range strings.Split(hosts, ",") {
		if strings.TrimSpace(host) == "127.0.0.1" {
			return hosts
		}
	}
	if strings.TrimSpace(hosts) == "" {
		return "127.0.0.1"
	}
	return hosts + ",127.0.0.1"
}

func newCaptureID() string {
	var id [16]byte
	_, _ = rand.Read(id[:]) // crypto/rand.Read always fills its buffer
	return hex.EncodeToString(id[:])
}
