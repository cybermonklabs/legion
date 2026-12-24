package claudebridge

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

//go:embed coverage-versions.json
var coverageVersionsJSON []byte

type coveredVersion struct {
	ClientFactoryCalls int `json:"client_factory_calls"`
}

var coveredVersions = readCoveredVersions(coverageVersionsJSON)

var claudeVersionWord = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

func readCoveredVersions(data []byte) map[string]coveredVersion {
	var versions map[string]coveredVersion
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&versions); err != nil {
		panic("coverage-versions.json: " + err.Error())
	}
	for version, read := range versions {
		if !claudeVersionWord.MatchString(version) || read.ClientFactoryCalls < 1 {
			panic(fmt.Sprintf("coverage-versions.json: %q with %d client factory calls is not a release with its count", version, read.ClientFactoryCalls))
		}
	}
	return versions
}

var attendedEntrypoints = []string{"claude-vscode", "claude-desktop", "claude-desktop-3p", "local-agent", "local_agent",
	"remote", "remote_desktop", "remote_mobile", "remote_projects", "remote_cowork", "ssh-remote", "claude-in-slack",
	"claude_in_slack", "claude-in-teams", "claude-coworker", "claude-coworker-terminal"}

const claudeVersionTimeout = 5 * time.Second

func (b *bridge) probeClaudeVersion(ctx context.Context) string {
	version, err := claudeVersionOf(ctx, b.cfg.clock(), b.cfg.Argv[0], b.cfg.Env, claudeVersionTimeout)
	if err != nil {
		b.log.Printf("the Claude Code version is unknown: %v", err)
	}
	return version
}

const firstLifecycleVersion = "2.1.206"

func writesLifecycle(version string) (writes, known bool) {
	if version == "" {
		return false, false
	}
	return versionAtLeast(version, firstLifecycleVersion), true
}

func versionAtLeast(a, b string) bool {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := range min(len(as), len(bs)) {
		x, _ := strconv.Atoi(as[i])
		y, _ := strconv.Atoi(bs[i])
		if x != y {
			return x > y
		}
	}
	return len(as) >= len(bs)
}

func (b *bridge) captureCoverage() (version, setting string) {
	version = b.claudeVersion
	if version == "" {
		b.log.Printf("no restart replays a hand-over to this Claude Code: its version is unknown")
	} else if why := uncoveredVersion(version); why != "" {
		b.log.Printf("no restart replays a hand-over to this Claude Code: %s", why)
	}
	if setting = b.cfg.UncoveredSetting(); setting != "" {
		b.log.Printf("no restart replays a hand-over to this Claude Code: %s", setting)
	}
	return version, setting
}

func claudeVersionOf(ctx context.Context, clock Clock, argv0 string, env []string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var timedOut atomic.Bool
	go func() {
		select {
		case <-clock.After(timeout):
			timedOut.Store(true)
			cancel()
		case <-ctx.Done():
		}
	}()
	cmd := exec.CommandContext(ctx, argv0, "--version")
	cmd.Env = []string{}
	for _, name := range []string{"PATH", "HOME"} {
		if value := envValue(env, name); value != "" {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil && timedOut.Load() {
		return "", fmt.Errorf("%s --version did not answer within %s", argv0, timeout)
	}
	if err != nil {
		return "", fmt.Errorf("%s --version failed: %w", argv0, err)
	}
	first, _, _ := bytes.Cut(out, []byte("\n"))
	fields := strings.Fields(string(first))
	if len(fields) == 0 || !claudeVersionWord.MatchString(fields[0]) {
		return "", fmt.Errorf("%s --version printed no version: %q", argv0, first)
	}
	return fields[0], nil
}

func uncoveredVersion(version string) string {
	if _, ok := coveredVersions[version]; ok {
		return ""
	}
	read := strings.Join(slices.Sorted(maps.Keys(coveredVersions)), ", ")
	if version == "" {
		return "the Claude Code version is unknown, and the coverage runs read only " + read
	}
	return "Claude Code " + version + " is not a version the coverage runs read (" + read + ")"
}

// UncoveredSetting is why a setting of this launch can make Claude Code send a model call the
// coverage runs did not drive, or "": a listed CLAUDE_CODE_ENTRYPOINT (attendedEntrypoints), which
// arms idle compaction, or CLAUDE_CODE_ENABLE_CFC or --chrome, which can wire the Claude in Chrome
// server, whether in the environment, on the command line or in the env of a settings source Claude
// Code applies (settingsSources); or --managed-settings on the command line, whatever it holds:
// Claude Code 2.1.310 and 2.1.311 load managed settings from it, and the bridge reads none of them.
// The capture still starts and sees whatever comes through it.
// It is exported because recovery opens only on the condition that no Legion launch sets a listed
// setting, which each runtime's tests hold the launches it builds to.
func (cfg Config) UncoveredSetting() string {
	if why := listedSetting("the bridge's environment", func(name string) string { return envValue(cfg.Env, name) }); why != "" {
		return why
	}
	if slices.Contains(cfg.Argv[1:], "--chrome") {
		return "Claude Code's command line passes --chrome, with which it can wire the Claude in Chrome server"
	}
	if slices.ContainsFunc(cfg.Argv[1:], func(arg string) bool {
		return arg == "--managed-settings" || strings.HasPrefix(arg, "--managed-settings=")
	}) {
		return "Claude Code's command line passes --managed-settings, which loads managed settings the bridge does not read"
	}
	return cfg.eachSettingsSource(settingsListed)
}

func settingsListed(source string, settings []byte) string {
	var parsed struct {
		Env map[string]any `json:"env"`
	}
	if err := json.Unmarshal(settings, &parsed); err != nil {
		return source + " cannot be parsed: " + err.Error()
	}
	values := make(map[string]string, len(parsed.Env))
	for name, value := range parsed.Env {
		values[strings.ToUpper(name)] = fmt.Sprint(value)
	}
	return listedSetting(source, func(name string) string { return values[name] })
}

func listedSetting(source string, value func(name string) string) string {
	if entrypoint := value("CLAUDE_CODE_ENTRYPOINT"); slices.Contains(attendedEntrypoints, entrypoint) {
		return source + " sets CLAUDE_CODE_ENTRYPOINT=" + entrypoint + ", with which Claude Code compacts an idle session"
	}
	if cfc := strings.TrimSpace(value("CLAUDE_CODE_ENABLE_CFC")); cfc != "" && !switchOff(cfc) {
		return source + " sets CLAUDE_CODE_ENABLE_CFC, with which Claude Code can wire the Claude in Chrome server"
	}
	return ""
}

func switchOff(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "0", "false", "no", "off":
		return true
	}
	return false
}

func (j *Journal) captureCoverageBar(captureID string) string {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, entry := range j.entries[:j.durable] {
		r := entry.record
		if r.Kind != JournalCaptureStart || r.CaptureID != captureID {
			continue
		}
		if r.Reason != "" {
			return "capture " + captureID + " started where Claude Code can send a model call the coverage runs did not drive: " + r.Reason
		}
		if why := uncoveredVersion(r.ClaudeVersion); why != "" {
			return "capture " + captureID + " served a Claude Code whose every model call it is not known to see: " + why
		}
		return ""
	}
	return "the journal holds no durable start of capture " + captureID
}
