package claudebridge

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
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

// startCapture starts the capture (capture.go) on journal, open already, and answers Claude
// Code's command line, what its environment gains for the capture, and how to stop it. Where it
// cannot start, Claude Code runs with the bridge's own command line and calls its model directly,
// and the hand-overs name no capture, so no restart replays one (recoverAttempt): the bridge runs,
// and recovery stays closed.
func (b *bridge) startCapture(ctx context.Context, journal *Journal) (env, argv []string, stop func()) {
	argv = b.cfg.Argv
	if journal == nil {
		b.log.Printf("Claude Code calls its model directly: the journal a capture records in is not open")
		return nil, argv, func() {}
	}
	if why := b.cfg.captureBypass(); why != "" {
		b.log.Printf("Claude Code calls its model directly, and no capture starts: %s, so not every model call would go through it", why)
		return nil, argv, func() {}
	}
	route, err := b.cfg.captureRoute()
	var upstream *url.URL
	if err == nil {
		upstream, err = url.Parse(route.upstream)
	}
	if err == nil {
		id, gate, holds := newCaptureID(), &CaptureGate{}, newCaptureHolds()
		version, setting := b.captureCoverage()
		var base string
		var stopped func() error
		base, stopped, err = StartCapture(context.WithoutCancel(ctx), CaptureConfig{ID: id, Journal: journal, Gate: gate,
			Upstream: upstream, Log: b.log, Clock: b.cfg.clock(), ClaudeVersion: version, UncoveredSetting: setting, holds: holds})
		if err == nil {
			var flag string
			if flag, err = b.cfg.writeCaptureSettings(route.settingsFor(base)); err != nil {
				_ = stopped()
			} else {
				b.captureID, b.captureGate, b.captureHolds = id, gate, holds
				b.log.Printf("capture %s forwards Claude Code's model calls to %s, the ANTHROPIC_BASE_URL of %s", id, upstream.Redacted(), route.from)
				return captureEnv(b.cfg.Env, base), route.argv(flag), func() { _ = stopped(); _ = os.Remove(flag) }
			}
		}
	}
	b.log.Printf("Claude Code calls its model directly: the capture cannot start: %v", err)
	return nil, argv, func() {}
}

// captureRoute is how Claude Code's model calls reach their provider through the capture.
type captureRoute struct {
	// upstream is the provider Claude Code would call without the capture, and from is the
	// source of its ANTHROPIC_BASE_URL.
	upstream, from string
	// settings are the flag settings of the bridge's own command line, {} where it passes none,
	// and rest is that command line without its --settings arguments.
	settings map[string]any
	rest     []string
}

// chainedTiers are the settings sources the capture chains behind, in Claude Code's order, each
// later one winning: Claude Code 2.1.310 and 2.1.311 apply the global config's env over their own
// environment, then the env of each settings file in this order, and managed settings' last
// (Oe.applyConfigEnvironmentVariables), and the settings files' again when one changes while they
// run; the global config's env stays as they read it at their start.
var chainedTiers = []settingsTier{globalConfig, userSettings, projectSettings, localSettings, flagSettings}

// captureRoute is where the capture forwards Claude Code's model calls: the ANTHROPIC_BASE_URL of
// the last of chainedTiers whose env sets one, else the bridge's environment's, else Claude Code's
// default. A tier read from both the working directory and its repository's root chains only
// where every one of its files sets the same URL, since the capture forwards only to the one URL
// Claude Code would call.
func (cfg Config) captureRoute() (captureRoute, error) {
	route := captureRoute{upstream: envValue(cfg.Env, "ANTHROPIC_BASE_URL"), from: "the bridge's environment", settings: map[string]any{}}
	sources, why := cfg.settingsSources()
	if why != "" {
		return route, errors.New(why)
	}
	for _, tier := range chainedTiers {
		var named settingsSource
		value, files, set := "", 0, 0
		for _, source := range sources {
			if source.tier != tier {
				continue
			}
			files++
			data, exists, why := source.read()
			if why != "" {
				return route, errors.New(why)
			}
			if !exists {
				continue
			}
			found, ok, err := settingsBaseURL(source.name(), data)
			switch {
			case err != nil:
				return route, err
			case !ok:
				continue
			case set > 0 && found != value:
				return route, fmt.Errorf("%s and %s set different ANTHROPIC_BASE_URLs, and which one Claude Code applies cannot be told", named.name(), source.name())
			}
			named, value, set = source, found, set+1
		}
		switch {
		case set == 0:
		case set < files:
			return route, fmt.Errorf("%s sets ANTHROPIC_BASE_URL where another file Claude Code may read in its place does not, so which one Claude Code applies cannot be told", named.name())
		default:
			route.upstream, route.from = value, named.name()
		}
	}
	if route.upstream == "" {
		route.upstream, route.from = anthropicDefault, "Claude Code's default"
	}
	route.rest = []string{cfg.Argv[0]}
	for i := 1; i < len(cfg.Argv); i++ {
		switch arg := cfg.Argv[i]; {
		case strings.HasPrefix(arg, "--settings="):
		case arg == "--settings" && i+1 < len(cfg.Argv):
			i++
		default:
			route.rest = append(route.rest, arg)
		}
	}
	flag, ok := settingsFlag(cfg.Argv)
	if !ok {
		return route, nil
	}
	text, name := []byte(flag), "the --settings JSON"
	if !strings.HasPrefix(strings.TrimSpace(flag), "{") {
		var err error
		if text, err = os.ReadFile(flag); err != nil {
			return route, err
		}
		name = flag
	}
	// Numbers stay as written: a float64 would round a large one.
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(&route.settings); err != nil || route.settings == nil {
		return route, fmt.Errorf("%s holds no JSON object: %v", name, err)
	}
	if env, ok := route.settings["env"]; ok {
		if _, isObject := env.(map[string]any); !isObject {
			return route, fmt.Errorf("the env of %s is no JSON object", name)
		}
	}
	return route, nil
}

// settingsFor is the flag settings Claude Code is to read: their env points its model calls at
// base, the capture's, and turns every provider switch off, and flag settings win over user,
// project and local settings, also when one of them changes while Claude Code runs, so none of
// them can send a model call past the capture. They hold the bridge's own flag settings too, since
// Claude Code reads one --settings.
func (r captureRoute) settingsFor(base string) []byte {
	env := map[string]any{}
	if own, ok := r.settings["env"].(map[string]any); ok {
		maps.Copy(env, own)
	}
	env["ANTHROPIC_BASE_URL"] = base
	for _, name := range providerSwitches {
		env[name] = "0"
	}
	settings := maps.Clone(r.settings)
	settings["env"] = env
	flag, _ := json.Marshal(settings) // decoded JSON and strings always encode
	return flag
}

// argv is Claude Code's command line with one --settings argument, path, the file of settingsFor.
// It follows the command line's own arguments, which keep their order, and comes before a "--"
// that ends its options.
func (r captureRoute) argv(path string) []string {
	end := slices.Index(r.rest, "--")
	if end < 0 {
		end = len(r.rest)
	}
	return slices.Concat(r.rest[:end], []string{"--settings", path}, r.rest[end:])
}

// writeCaptureSettings writes settings, Claude Code's flag settings, to a file beside the journal
// that only the bridge's user can read, and answers its path: on the command line they would show
// in the process list, and the launch's own may hold credentials. A file an earlier bridge left
// there, or a link to another, is removed first, never written through.
func (cfg Config) writeCaptureSettings(settings []byte) (string, error) {
	journal, err := cfg.JournalPath()
	if err != nil {
		return "", err
	}
	path := strings.TrimSuffix(journal, ".jsonl") + ".settings.json"
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, err = file.Write(settings)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

// settingsBaseURL is the ANTHROPIC_BASE_URL that the env of settings, the text of source, sets,
// and whether it sets one. Claude Code on Linux keeps the case of each name, so only that name
// sets it.
func settingsBaseURL(source string, settings []byte) (string, bool, error) {
	var parsed struct {
		Env map[string]any `json:"env"`
	}
	if err := json.Unmarshal(settings, &parsed); err != nil {
		return "", false, fmt.Errorf("%s cannot be parsed: %w", source, err)
	}
	value, ok := parsed.Env["ANTHROPIC_BASE_URL"]
	if !ok {
		return "", false, nil
	}
	base, isString := value.(string)
	if !isString {
		return "", false, fmt.Errorf("%s sets ANTHROPIC_BASE_URL to %v, which is no URL", source, value)
	}
	return base, true, nil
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

// managedSettingsDir is where Claude Code on Linux reads managed settings; a test points it at a
// directory of its own.
var managedSettingsDir = "/etc/claude-code"

// captureBypass is why some model call of Claude Code's may not go through the capture, or "":
// a provider switch or ANTHROPIC_UNIX_SOCKET in the environment, a --setting-sources argument,
// a settings source Claude Code applies to its own environment (settingsSources) whose env turns
// a switch on or, outside chainedTiers, sets ANTHROPIC_BASE_URL (envBypass), or a gateway login the
// configuration directory stores. A source that exists and cannot be read or parsed counts as one
// that sets them: the capture is a witness only where it sees every call.
//
// Claude Code 2.1.310 and 2.1.311 send each model call to ANTHROPIC_UNIX_SOCKET where it names one,
// whatever ANTHROPIC_BASE_URL says, and no settings file can set it. --setting-sources leaves out
// settings sources the capture would otherwise read to choose its upstream.
func (cfg Config) captureBypass() string {
	for _, name := range providerSwitches {
		if switchOn(envValue(cfg.Env, name)) {
			return name + " in the bridge's environment"
		}
	}
	if envValue(cfg.Env, "ANTHROPIC_UNIX_SOCKET") != "" {
		return "ANTHROPIC_UNIX_SOCKET in the bridge's environment"
	}
	if slices.ContainsFunc(cfg.Argv[1:], func(arg string) bool {
		return arg == "--setting-sources" || strings.HasPrefix(arg, "--setting-sources=")
	}) {
		return "Claude Code's command line passes --setting-sources, which changes the settings it reads"
	}
	if why := cfg.eachSettingsFile(envBypass); why != "" {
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
	return cfg.eachSettingsFile(func(source settingsSource, settings []byte) string { return check(source.name(), settings) })
}

// eachSettingsFile is eachSettingsSource with each source's tier.
func (cfg Config) eachSettingsFile(check func(source settingsSource, settings []byte) string) string {
	sources, why := cfg.settingsSources()
	if why != "" {
		return why
	}
	for _, source := range sources {
		data, exists, why := source.read()
		if why != "" {
			return why
		}
		if !exists {
			continue
		}
		if why := check(source, data); why != "" {
			return why
		}
	}
	return ""
}

// settingsTier is the kind of a settings source: Claude Code's userSettings, projectSettings,
// localSettings, flagSettings and policySettings, managed settings, and the global config.
type settingsTier int

const (
	globalConfig settingsTier = iota
	userSettings
	projectSettings
	localSettings
	flagSettings
	managedSettings
)

// settingsSource is a file Claude Code reads settings from, or the --settings argument's JSON,
// inline, where path is "".
type settingsSource struct {
	tier         settingsTier
	path, inline string
}

func (s settingsSource) name() string {
	if s.path == "" {
		return "--settings"
	}
	return s.path
}

// read is the source's text, whether it exists, and why it cannot be read, or "".
func (s settingsSource) read() (settings []byte, exists bool, why string) {
	if s.path == "" {
		return []byte(s.inline), true, ""
	}
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, ""
	}
	if err != nil {
		return nil, false, s.path + " cannot be read: " + err.Error()
	}
	return data, true, ""
}

// settingsSources is where Claude Code reads its settings: userSettings, the global config,
// policySettings and its drop-ins, projectSettings and localSettings of each project directory,
// and flagSettings, a file or, where the --settings argument is JSON, inline. why is why they
// cannot all be named, or "".
func (cfg Config) settingsSources() (sources []settingsSource, why string) {
	config, err := claudeConfigDir(cfg.Env)
	if err != nil {
		return nil, "the Claude configuration directory is unknown: " + err.Error()
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, "the working directory Claude Code reads project settings from is unknown: " + err.Error()
	}
	global := filepath.Join(config, ".claude.json")
	if envValue(cfg.Env, "CLAUDE_CONFIG_DIR") == "" {
		global = filepath.Join(filepath.Dir(config), ".claude.json")
	}
	sources = []settingsSource{{tier: userSettings, path: filepath.Join(config, "settings.json")}, {tier: globalConfig, path: global},
		{tier: managedSettings, path: filepath.Join(managedSettingsDir, "managed-settings.json")}}
	dropIns, err := filepath.Glob(filepath.Join(managedSettingsDir, "managed-settings.d", "*.json"))
	if err != nil {
		return nil, "the managed settings cannot be listed: " + err.Error()
	}
	for _, path := range dropIns {
		sources = append(sources, settingsSource{tier: managedSettings, path: path})
	}
	for _, dir := range projectDirs(cwd) {
		sources = append(sources, settingsSource{tier: projectSettings, path: filepath.Join(dir, ".claude", "settings.json")},
			settingsSource{tier: localSettings, path: filepath.Join(dir, ".claude", "settings.local.json")})
	}
	if flag, ok := settingsFlag(cfg.Argv); ok {
		if strings.HasPrefix(strings.TrimSpace(flag), "{") {
			sources = append(sources, settingsSource{tier: flagSettings, inline: flag})
		} else {
			sources = append(sources, settingsSource{tier: flagSettings, path: flag})
		}
	}
	return sources, ""
}

// envBypass is why settings, the text of source, set Claude Code's model calls elsewhere, or "":
// a provider switch it turns on, or an ANTHROPIC_BASE_URL outside chainedTiers, which is one of
// managed settings: they win over the --settings the capture passes (captureRoute.argv).
func envBypass(source settingsSource, settings []byte) string {
	var parsed struct {
		Env map[string]any `json:"env"`
	}
	if err := json.Unmarshal(settings, &parsed); err != nil {
		return source.name() + " cannot be parsed: " + err.Error()
	}
	for name, value := range parsed.Env {
		name = strings.ToUpper(name)
		switch {
		case slices.Contains(providerSwitches, name) && switchOn(fmt.Sprint(value)):
			return source.name() + " sets " + name
		case name == "ANTHROPIC_BASE_URL" && !slices.Contains(chainedTiers, source.tier):
			return source.name() + " sets " + name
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
