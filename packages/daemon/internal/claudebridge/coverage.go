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

// coverageVersionsJSON is each Claude Code release whose model calls the coverage runs read, with
// the number of direct call sites of its model-client factory they found. The capture witnesses
// only the calls that go through ANTHROPIC_BASE_URL; those runs, and a reading of these binaries,
// showed that every model call of these releases under a Legion launch does. A release no run read
// may call its model some other way, so recovery replays nothing into one
// (Journal.captureCoverageBar). The list is a file of its own because CI reads it: a pin change to
// a version it does not hold is refused (.github/scripts/check-claude-code-pin.sh), and a change
// that adds a version runs the coverage test for it (TestEveryModelCallOfALegionLaunchGoesThroughTheCaptureOrRecoveryStaysClosed).
//
//go:embed coverage-versions.json
var coverageVersionsJSON []byte

// coveredVersion is what the coverage runs read of one release: the count is how that test's scan
// of a binary tells that its factory's callers are the ones read.
type coveredVersion struct {
	ClientFactoryCalls int `json:"client_factory_calls"`
}

var coveredVersions = readCoveredVersions(coverageVersionsJSON)

// claudeVersionWord is a Claude Code release as --version prints it first: `2.1.311 (Claude Code)`.
var claudeVersionWord = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

// readCoveredVersions is the list data holds. It panics on a list that is not one, which the
// package's tests read before any build ships it.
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

// attendedEntrypoints are the values of CLAUDE_CODE_ENTRYPOINT with which Claude Code 2.1.310 and
// 2.1.311 arm idle compaction in a session that is not interactive, as a `-p` launch is: the idle
// timer's gate (eF and CF) accepts these entrypoints and not sdk-cli, the one a Legion launch has
// and the coverage runs had, so they never drove that summary call.
var attendedEntrypoints = []string{"claude-vscode", "claude-desktop", "claude-desktop-3p", "local-agent", "local_agent",
	"remote", "remote_desktop", "remote_mobile", "remote_projects", "remote_cowork", "ssh-remote", "claude-in-slack",
	"claude_in_slack", "claude-in-teams", "claude-coworker", "claude-coworker-terminal"}

// claudeVersionTimeout bounds the version probe, so a Claude Code that does not answer --version
// delays a launch by this much at most.
const claudeVersionTimeout = 5 * time.Second

// probeClaudeVersion is the version of the Claude Code cfg.Argv runs, as its --version prints it
// (claudeVersionOf), or "" where that fails, which it logs. The bridge probes at every start,
// whether or not a capture starts, and neither fails nor holds the launch on it.
func (b *bridge) probeClaudeVersion(ctx context.Context) string {
	version, err := claudeVersionOf(ctx, b.cfg.clock(), b.cfg.Argv[0], b.cfg.Env, claudeVersionTimeout)
	if err != nil {
		b.log.Printf("the Claude Code version is unknown: %v", err)
	}
	return version
}

// firstLifecycleVersion is the first Claude Code release that writes command_lifecycle rows on
// stdout for a user input that carries a UUID: 2.1.206 emits them, with all four states from the
// first, and 2.1.205 does not, as each release's code and a run of each binary show; every release
// from 2.1.206 to 2.1.347 writes them.
const firstLifecycleVersion = "2.1.206"

// writesLifecycle is whether a Claude Code of version writes command_lifecycle rows for its inputs
// (writes), and whether its version is known at all: "" is a probe that failed or printed none. A
// known version before firstLifecycleVersion predates those rows.
func writesLifecycle(version string) (writes, known bool) {
	if version == "" {
		return false, false
	}
	return versionAtLeast(version, firstLifecycleVersion), true
}

// versionAtLeast is whether release a, a claudeVersionWord, is release b or a later one.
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

// captureCoverage is what the capture's start records of the Claude Code it serves: its version
// (bridge.claudeVersion), "" where unknown, and a listed setting (UncoveredSetting). Each that
// keeps recovery closed is logged.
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

// claudeVersionOf runs `argv0 --version` with PATH and HOME of env alone, and answers the version
// it prints first, waiting timeout at most on clock. Claude Code 2.1.310 and 2.1.311 answer a lone
// --version before they read any setting or file; the session's other variables, its credential
// among them, have no place in a command that runs no session.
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
	// A child of the probe that keeps its stdout open would otherwise hold the read past the
	// timeout.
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

// uncoveredVersion is why the capture's witness cannot stand for every model call of a Claude Code
// of version, or "": a version that is unknown, or one the coverage runs did not read.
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

// settingsListed is why the env of settings, the text of source, holds a listed setting, or "".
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

// listedSetting is why the variables value reads, those of source, hold a listed setting, or "".
func listedSetting(source string, value func(name string) string) string {
	if entrypoint := value("CLAUDE_CODE_ENTRYPOINT"); slices.Contains(attendedEntrypoints, entrypoint) {
		return source + " sets CLAUDE_CODE_ENTRYPOINT=" + entrypoint + ", with which Claude Code compacts an idle session"
	}
	if cfc := strings.TrimSpace(value("CLAUDE_CODE_ENABLE_CFC")); cfc != "" && !switchOff(cfc) {
		return source + " sets CLAUDE_CODE_ENABLE_CFC, with which Claude Code can wire the Claude in Chrome server"
	}
	return ""
}

// switchOff is Claude Code's reading of a boolean variable as off (ms in 2.1.311): 0, false, no or
// off, in any case, spaces trimmed. Any other value set may turn the setting on.
func switchOff(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "0", "false", "no", "off":
		return true
	}
	return false
}

// captureCoverageBar is why the durable start of capture captureID cannot stand for every model
// call of the Claude Code that capture served, or "": it names a listed setting, or no version the
// coverage runs read. A capture serves one Claude Code process, so its start speaks for each
// hand-over that names it, and no later record changes what it says.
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
