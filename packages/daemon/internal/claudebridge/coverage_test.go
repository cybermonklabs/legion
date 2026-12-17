package claudebridge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// fakeClaudeVersion is what this test binary, the fake Claude Code, prints for a lone --version: a
// listed version, so a rig's capture records one that recovery opens for, as a pod's pinned Claude
// Code's does. The bridge's probe passes no FAKE_CLAUDE variable, so the answer comes before
// TestMain.
const fakeClaudeVersion = "2.1.311"

func init() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println(fakeClaudeVersion + " (Claude Code)")
		os.Exit(0)
	}
}

// writeProgram writes a shell script that a test runs, as internal/execfile says a test writes
// one, and answers its path.
func writeProgram(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := execfile.Write(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// The coverage list is releases with their direct client-factory call counts, read whole: a list
// that is not one panics in every test binary, before any build ships it.
func TestTheCoverageListIsReleasesWithTheirCallSiteCounts(t *testing.T) {
	t.Parallel()
	if len(coveredVersions) == 0 {
		t.Fatal("the shipped coverage list holds no version")
	}
	for _, row := range []struct{ name, data string }{
		{name: "not JSON", data: `{"2.1.311":`},
		{name: "an unknown field", data: `{"2.1.311": {"client_factory_calls": 11, "calls": 11}}`},
		{name: "not a release", data: `{"2.1": {"client_factory_calls": 11}}`},
		{name: "no count", data: `{"2.1.311": {}}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("readCoveredVersions(%s) did not panic", row.data)
				}
			}()
			readCoveredVersions([]byte(row.data))
		})
	}
}

// The version a capture records is the first word Claude Code prints for --version, read with
// PATH and HOME alone and within its bound; anything else is no version, and the probe never
// waits past its bound, even for a child that keeps its output open.
func TestClaudeCodesVersionIsTheFirstWordItPrintsForVersion(t *testing.T) {
	t.Parallel()
	credential := "fixture-only-key"
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=/fixture-home", "ANTHROPIC_API_KEY=" + credential, "CLAUDE_CONFIG_DIR=/fixture-config"}
	recorded := filepath.Join(t.TempDir(), "env")
	for _, row := range []struct {
		name, body, want, fails string
	}{
		{name: "a release", body: "echo '2.1.311 (Claude Code)'\n", want: "2.1.311"},
		{name: "another program's version", body: "echo 'GNU bash, version 5.2.15(1)-release'\n", fails: "printed no version"},
		{name: "nothing", body: "exit 0\n", fails: "printed no version"},
		{name: "a failure", body: "echo '2.1.311 (Claude Code)'; exit 3\n", fails: "failed"},
		{name: "only the path and home", body: "env > " + shellprefix.Literal(recorded) + "\necho '2.1.310 (Claude Code)'\n", want: "2.1.310"},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := claudeVersionOf(context.Background(), wallClock{}, writeProgram(t, "claude", row.body), env, 10*time.Second)
			switch {
			case row.fails == "" && (err != nil || got != row.want):
				t.Fatalf("claudeVersionOf = %q, %v; want %q", got, err, row.want)
			case row.fails != "" && (err == nil || !strings.Contains(err.Error(), row.fails)):
				t.Fatalf("claudeVersionOf = %q, %v; want an error that says %q", got, err, row.fails)
			}
		})
	}
	seen, err := os.ReadFile(recorded)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(seen), "\n") {
		if strings.HasPrefix(line, "ANTHROPIC_API_KEY=") || strings.HasPrefix(line, "CLAUDE_CONFIG_DIR=") {
			t.Errorf("the probe ran with %s, beyond PATH and HOME", line)
		}
	}
	if !strings.Contains(string(seen), "\nHOME=/fixture-home\n") && !strings.HasPrefix(string(seen), "HOME=/fixture-home\n") {
		t.Errorf("the probe ran without the launch's HOME:\n%s", seen)
	}
	t.Run("a probe that does not answer", func(t *testing.T) {
		started := time.Now()
		_, err := claudeVersionOf(context.Background(), wallClock{}, writeProgram(t, "claude", "sleep 30\n"), env, 200*time.Millisecond)
		if took := time.Since(started); err == nil || !strings.Contains(err.Error(), "did not answer within") || took > 3*time.Second {
			t.Fatalf("claudeVersionOf = %v after %s; want it to give up within its bound and the wait for the pipe", err, took)
		}
	})
	t.Run("no such program", func(t *testing.T) {
		if _, err := claudeVersionOf(context.Background(), wallClock{}, filepath.Join(t.TempDir(), "absent"), env, time.Second); err == nil {
			t.Fatal("a missing program answered a version")
		}
	})
}

// A listed setting is one that can make Claude Code send a model call the coverage runs did not
// drive: an attended CLAUDE_CODE_ENTRYPOINT, CLAUDE_CODE_ENABLE_CFC set to anything but off, or
// --chrome, in the environment, on the command line or in a settings source's env, or
// --managed-settings on the command line in either form, whatever it holds. sdk-cli, a Legion
// launch's own entrypoint, and an explicit off are not, nor is an argument that only begins so.
func TestAListedSettingIsNamedWhereverItIsSet(t *testing.T) {
	t.Parallel()
	type row struct {
		name     string
		env      []string
		argv     []string
		settings string
		names    string
	}
	rows := []row{
		{name: "none"},
		{name: "sdk-cli", env: []string{"CLAUDE_CODE_ENTRYPOINT=sdk-cli"}},
		{name: "an unlisted entrypoint", env: []string{"CLAUDE_CODE_ENTRYPOINT=cli"}},
		{name: "CLAUDE_CODE_ENABLE_CFC=1", env: []string{"CLAUDE_CODE_ENABLE_CFC=1"}, names: "CLAUDE_CODE_ENABLE_CFC"},
		{name: "CLAUDE_CODE_ENABLE_CFC=enabled", env: []string{"CLAUDE_CODE_ENABLE_CFC=enabled"}, names: "CLAUDE_CODE_ENABLE_CFC"},
		{name: "CLAUDE_CODE_ENABLE_CFC=0", env: []string{"CLAUDE_CODE_ENABLE_CFC=0"}},
		{name: "CLAUDE_CODE_ENABLE_CFC=false", env: []string{"CLAUDE_CODE_ENABLE_CFC=false"}},
		{name: "CLAUDE_CODE_ENABLE_CFC= Off ", env: []string{"CLAUDE_CODE_ENABLE_CFC= Off "}},
		{name: "--chrome", argv: []string{"--chrome"}, names: "--chrome"},
		{name: "--managed-settings", argv: []string{"--managed-settings", `{"disableAllHooks":true}`}, names: "passes --managed-settings"},
		{name: "--managed-settings=", argv: []string{"--managed-settings=/etc/elsewhere.json"}, names: "passes --managed-settings"},
		{name: "--managed-settings-like", argv: []string{"--managed-settingsx"}},
		{name: "an entrypoint in settings", settings: `{"env":{"CLAUDE_CODE_ENTRYPOINT":"remote_desktop"}}`, names: "settings.json sets CLAUDE_CODE_ENTRYPOINT=remote_desktop"},
		{name: "CLAUDE_CODE_ENABLE_CFC in settings, any case", settings: `{"env":{"claude_code_enable_cfc":true}}`, names: "settings.json sets CLAUDE_CODE_ENABLE_CFC"},
		{name: "CLAUDE_CODE_ENABLE_CFC off in settings", settings: `{"env":{"CLAUDE_CODE_ENABLE_CFC":false}}`},
		{name: "an entrypoint in inline --settings", argv: []string{"--settings", `{"env":{"CLAUDE_CODE_ENTRYPOINT":"ssh-remote"}}`}, names: "--settings sets CLAUDE_CODE_ENTRYPOINT=ssh-remote"},
	}
	for _, entrypoint := range attendedEntrypoints {
		rows = append(rows, row{name: "entrypoint " + entrypoint, env: []string{"CLAUDE_CODE_ENTRYPOINT=" + entrypoint},
			names: "the bridge's environment sets CLAUDE_CODE_ENTRYPOINT=" + entrypoint})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			config := t.TempDir()
			if row.settings != "" {
				if err := os.WriteFile(filepath.Join(config, "settings.json"), []byte(row.settings), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cfg := Config{Argv: append([]string{"claude", "-p"}, row.argv...), Env: append([]string{"CLAUDE_CONFIG_DIR=" + config}, row.env...)}
			got := cfg.UncoveredSetting()
			if row.names == "" && got != "" || row.names != "" && !strings.Contains(got, row.names) {
				t.Fatalf("UncoveredSetting() = %q; want one that names %q", got, row.names)
			}
		})
	}
}

// Recovery rests on a capture's start only where it names a version the coverage runs read and no
// listed setting: an unlisted version, an unknown one, a setting, or no start at all bars replay,
// each with words that say which.
func TestACapturesStartBarsReplayUnlessItNamesAListedVersionAndNoSetting(t *testing.T) {
	t.Parallel()
	setting := "the bridge's environment sets CLAUDE_CODE_ENTRYPOINT=remote, with which Claude Code compacts an idle session"
	for _, row := range []struct {
		name   string
		starts []JournalRecord
		bars   string
	}{
		{name: "2.1.310", starts: []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: "2.1.310"}}},
		{name: "2.1.311", starts: []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: "2.1.311"}}},
		{name: "an unlisted version", starts: []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: "2.1.399"}},
			bars: "Claude Code 2.1.399 is not a version the coverage runs read"},
		{name: "an unknown version", starts: []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture"}},
			bars: "the Claude Code version is unknown"},
		{name: "a listed setting", starts: []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: "2.1.311", Reason: setting}},
			bars: setting},
		{name: "another capture's start", starts: []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "another", ClaudeVersion: "2.1.311"}},
			bars: "no durable start of capture capture"},
		{name: "no start", bars: "no durable start of capture capture"},
	} {
		t.Run(row.name, func(t *testing.T) {
			j := journalOpen(t, JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session")})
			if len(row.starts) > 0 {
				journalAppend(t, j, row.starts...)
			}
			got := j.captureCoverageBar("capture")
			if row.bars == "" && got != "" || row.bars != "" && !strings.Contains(got, row.bars) {
				t.Fatalf("captureCoverageBar = %q; want one that says %q", got, row.bars)
			}
		})
	}
}

// coverageRig is a bridge over the fake Claude Code, run through a wrapper that answers a lone
// --version with version where it is set (garbage where it is "garbage"), and the fake otherwise.
func coverageRig(t *testing.T, version string, extra ...string) *rig {
	t.Helper()
	files := &journalFiles{}
	r := startRigWith(t, append(extra, readAhead...), nil, func(cfg *Config) {
		cfg.journalFile = files.open
		if version != "" {
			answerVersion(t, cfg, version)
		}
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	return r
}

// answerVersion runs cfg's Claude Code through a wrapper that answers a lone --version with
// version, and runs the fake otherwise.
func answerVersion(t *testing.T, cfg *Config, version string) {
	t.Helper()
	cfg.Argv[0] = writeProgram(t, "claude", `if [ "$#" = 1 ] && [ "$1" = --version ]; then echo `+shellprefix.Literal(version)+`; exit 0; fi
exec `+shellprefix.Literal(cfg.Argv[0])+` "$@"
`)
}

// The capture's start and each hand-over name the version Claude Code printed for --version; the
// start also names a listed setting. A probe that fails records no version and the launch goes on:
// the Send is taken all the same.
func TestTheCapturesStartAndEachHandoverNameTheClaudeCodeVersion(t *testing.T) {
	for _, row := range []struct {
		name, answers, version, setting, logs string
		extra                                 []string
	}{
		{name: "the fake's listed version", version: fakeClaudeVersion},
		{name: "an unlisted version", answers: "2.1.399 (Claude Code)", version: "2.1.399", logs: "Claude Code 2.1.399 is not a version the coverage runs read"},
		{name: "no version", answers: "garbage", logs: "its version is unknown"},
		{name: "a listed setting", version: fakeClaudeVersion, extra: []string{"CLAUDE_CODE_ENTRYPOINT=remote"},
			setting: "the bridge's environment sets CLAUDE_CODE_ENTRYPOINT=remote", logs: "CLAUDE_CODE_ENTRYPOINT=remote"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := coverageRig(t, row.answers, row.extra...)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, sendScript))
			r.takenOnceSynced(inbox, "send")
			var start *JournalRecord
			for _, record := range r.journal() {
				if record.Kind == JournalCaptureStart {
					start = &record
				}
			}
			if start == nil || start.ClaudeVersion != row.version || !strings.Contains(start.Reason, row.setting) || (row.setting == "") != (start.Reason == "") {
				t.Fatalf("the capture's start is %+v; want version %q and setting %q", start, row.version, row.setting)
			}
			if handover := r.journalHolds(JournalHandover, dispatchUUID); handover == nil || handover.ClaudeVersion != row.version {
				t.Fatalf("the hand-over is %+v; want it to name version %q", handover, row.version)
			}
			if row.logs != "" {
				r.logged(row.logs)
			}
		})
	}
}

// The bridge probes the Claude Code version at every start, so a session whose capture does not
// start knows it too: each hand-over names the version --version printed, and a probe that fails
// names none and is logged. 2.1.205 is a release older than any the coverage runs read.
func TestABridgeWhoseCaptureDoesNotStartKnowsTheClaudeCodeVersion(t *testing.T) {
	for _, row := range []struct {
		name, answers, version, logs string
	}{
		{name: "a version", answers: "2.1.205 (Claude Code)", version: "2.1.205"},
		{name: "no version", answers: "garbage", logs: "the Claude Code version is unknown: "},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := coverageRig(t, row.answers, "CLAUDE_CODE_USE_FOUNDRY=1")
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, sendScript))
			r.takenOnceSynced(inbox, "send")
			r.logged("no capture starts")
			if start := r.journalHolds(JournalCaptureStart, ""); start != nil {
				t.Fatalf("a capture started: %+v", start)
			}
			handover := r.journalHolds(JournalHandover, dispatchUUID)
			if handover == nil {
				t.Fatal("no hand-over recorded")
			}
			if handover.CaptureID != "" || handover.ClaudeVersion != row.version {
				t.Fatalf("the hand-over names capture %q and version %q; want no capture and version %q", handover.CaptureID, handover.ClaudeVersion, row.version)
			}
			if row.logs != "" {
				r.logged(row.logs)
			}
		})
	}
}

// The scan finds Claude Code's one model-client factory and counts its direct calls: the name
// followed by `({`, after a byte that ends no identifier or member access. A binary with one more
// call than the list says for its version fails the comparison, as does a version not on the list.
func TestTheScanCountsTheDirectClientFactoryCalls(t *testing.T) {
	t.Parallel()
	head := "async function m$(e){let{apiKey:a,maxRetries:b,model:c,fetchOverride:d}=e;}"
	binary := func(calls int) []byte {
		var b strings.Builder
		b.WriteString("\x00bytes " + head)
		for range calls {
			b.WriteString(";x=await m$({model:y})")
		}
		b.WriteString(";this.m$({});am$({});_m$({});$m$({})\x00")
		return []byte(b.String())
	}
	listed := coveredVersions[fakeClaudeVersion].ClientFactoryCalls
	name, calls, err := clientFactoryCalls(binary(listed))
	if err != nil || name != "m$" || calls != listed {
		t.Fatalf("clientFactoryCalls = %q, %d, %v; want m$ with %d calls", name, calls, err, listed)
	}
	if why := callSitesBar(fakeClaudeVersion, calls); why != "" {
		t.Fatalf("a binary with the listed count is refused: %s", why)
	}
	if _, calls, _ := clientFactoryCalls(binary(listed + 1)); callSitesBar(fakeClaudeVersion, calls) == "" {
		t.Fatalf("a binary with %d calls, one more than the listed %d, passes the scan", calls, listed)
	}
	if callSitesBar("2.1.399", listed) == "" {
		t.Fatal("a version not on the list passes the scan")
	}
	for _, refused := range [][]byte{[]byte("no factory here"), []byte(head + head)} {
		if _, _, err := clientFactoryCalls(refused); err == nil {
			t.Fatalf("clientFactoryCalls(%q) found one factory", refused)
		}
	}
}
