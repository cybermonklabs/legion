package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/replay"
)

// `legion replay signals` prints R11's five signals of a window at each moment --at names, each
// limit's next crossing --limit gives, the work in flight, and the window's kills matched between
// the launcher's lines and the daemon's. The window, from 09:00 to 12:00, holds a record of the
// kills alone: the launcher's lines of kills in ACME-1's pod at 09:40, 09:50 and 10:35, and the
// daemon's line of the first. At 09:50 two kills count and the limit 2 binds until 09:40's leaves
// the hour at 10:40; at 10:35 three count, 2 at 10:40 still binds, and the count falls below it at
// 10:50. Every other signal is unrecorded, the approvals change only at events, and no line counts
// the provider's refusals, which are no signal. No issue of the window takes a slot, so the work in
// flight is 0 at both moments, inside the window's span. A limit that names no signal, and a
// missing --at, are usage errors.
func TestReplaySignalsPrintsEachSignalAndItsNextCrossing(t *testing.T) {
	t.Parallel()
	at := func(hour, minute int) time.Time { return time.Date(2001, time.March, 5, hour, minute, 0, 0, time.UTC) }
	kill := func(when time.Time, pid int) replay.LauncherLine {
		return replay.LauncherLine{Time: when, Pod: "legion-acme-acme-1",
			Text: fmt.Sprintf("launcher: memory guard: ended pid=%d role=architect size=9000000000 reading=9000000000 counter=1 limit=8589934592", pid)}
	}
	opening := "daemon: opening the store; a connection error that the next attempt can clear is tried again"
	told := "workflow: the role whose process the memory guard ended is told why"
	window := replay.Window{
		Project:           "ACME",
		From:              at(9, 0),
		To:                at(12, 0),
		Caps:              []replay.CapAt{{At: at(9, 0), Cap: 1}},
		Parts:             []replay.Part{{From: at(9, 0), To: at(12, 0), Release: "fixture", Commit: record.MainRule.Commit, Rule: record.MainRule.Name}},
		TickInterval:      replay.Duration(30 * time.Minute),
		GateSteps:         []record.DesignStep{},
		Linger:            replay.Duration(2 * time.Hour),
		ReviewRoundCap:    3,
		StalledTreeNotice: replay.Duration(6 * time.Hour),
		WorkerSilence:     replay.Duration(4 * time.Hour),
		WorkerBackground:  replay.Duration(4 * time.Hour),
		Experiments:       []config.Experiment{},
		Lines:             []string{opening, told},
		Collector:         record.MainRule.Commit,
		Log: []json.RawMessage{
			json.RawMessage(fmt.Sprintf(`{"time":"2001-03-05T09:00:00Z","level":"INFO","msg":%q}`, opening)),
			json.RawMessage(fmt.Sprintf(`{"time":"2001-03-05T09:40:02Z","level":"INFO","msg":%q,"issue":"ACME-1","role":"legion-acme-acme-1-architect",`+
				`"pod":"00000000-0000-4000-8000-0000000000aa","guard":"guard-1","sequence":1,"pid":100,"cause":"","sizeBytes":9000000000,`+
				`"readingBytes":9000000000,"counterBytes":1,"limitBytes":8589934592}`, told)),
		},
		Launcher: []replay.LauncherLine{kill(at(9, 40), 100), kill(at(9, 50), 101), kill(at(10, 35), 102)},
		Signals:  map[string][]replay.Span{replay.SignalKills: {{From: at(9, 0), To: at(12, 0)}}},
	}
	dir := t.TempDir()
	if err := window.Write(dir); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := legionRun(t, "replay", "signals", "--window", dir, "--at", "2001-03-05T09:50:00Z", "--at", "2001-03-05T10:35:00Z",
		"--limit", "kills=2", "--limit", "approvals=1")
	unrecorded := func(kills string) string {
		return "  idle unrecorded\n  queue unrecorded\n  provider unrecorded\n" + kills +
			"  approvals unrecorded\n    limit 1: no crossing, it changes only at events\n  in flight 0\n"
	}
	want := "the signals of ACME, idle after 1h0m0s\n" +
		"at 2001-03-05T09:50:00Z\n" + unrecorded("  kills 2\n    limit 2: crosses at 2001-03-05T10:40:00Z\n") +
		"at 2001-03-05T10:35:00Z\n" + unrecorded("  kills 3\n    limit 2: crosses at 2001-03-05T10:50:00Z\n") +
		"the memory guard's kills: 1 in both the launcher's lines and the daemon's\n" +
		"  only in the launcher's lines: 2001-03-05T09:50:00Z legion-acme-acme-1 architect pid 101\n" +
		"  only in the launcher's lines: 2001-03-05T10:35:00Z legion-acme-acme-1 architect pid 102\n"
	if code != 0 || stdout != want || stderr != "" {
		t.Errorf("legion replay signals = %d, stderr %q, stdout:\n%s\nwant 0 and:\n%s", code, stderr, stdout, want)
	}
	for _, args := range [][]string{
		{"replay", "signals", "--window", dir, "--at", "2001-03-05T09:50:00Z", "--limit", "nothing=1"},
		{"replay", "signals", "--window", dir},
	} {
		if code, stdout, stderr := legionRun(t, args...); code != 2 || stdout != "" || !strings.Contains(stderr, "legion replay signals") {
			t.Errorf("legion %s = %d, stdout %q, stderr %q; want a usage error, 2", strings.Join(args, " "), code, stdout, stderr)
		}
	}
}

// inversionWindow is the fixture window of the replay package in which a holder ranks below an
// issue that waits for a slot.
var inversionWindow = filepath.Join("..", "..", "internal", "replay", "testdata", "windows", "priority-inversion")

// `legion replay signals` prints, after the signals at each moment, the work in flight: the issues
// the daemon has started and that are not done, as the scorecard counts them, which is no signal.
// On inversionWindow, from 09:00 to 13:00 under a cap of 2, the record's slot lines and moves give:
// ACME-1 takes a slot at 09:00 and is done at 12:40; ACME-2 takes one at 09:05, gives it back at its
// review_approved at 11:00 and is done at 11:40; ACME-3, filed at 09:30, takes ACME-2's slot at
// 11:00; ACME-4, filed at 10:00, takes ACME-1's at 12:00. So 1 is in flight at 09:00, ACME-1; 2 at
// 10:30, ACME-1 and ACME-2, while ACME-3 and ACME-4 wait; 3 at 11:15, ACME-2 in retro with no slot
// among them, though two issues hold one; and 2 at 11:50, ACME-1 and ACME-3, where 3 have started
// (ACME-2 too, done at 11:40) and 3 are open (ACME-4 too, waiting since 10:00). 08:30, before the
// window's start, and 13:00, its end, are outside its span, so the work in flight there is
// unrecorded. The window holds no record of any signal.
func TestReplaySignalsPrintsTheWorkInFlight(t *testing.T) {
	t.Parallel()
	moments := []struct{ at, inFlight string }{
		{"2001-03-05T08:30:00Z", "unrecorded"},
		{"2001-03-05T09:00:00Z", "1"},
		{"2001-03-05T10:30:00Z", "2"},
		{"2001-03-05T11:15:00Z", "3"},
		{"2001-03-05T11:50:00Z", "2"},
		{"2001-03-05T13:00:00Z", "unrecorded"},
	}
	args := []string{"replay", "signals", "--window", inversionWindow}
	want := "the signals of ACME, idle after 1h0m0s\n"
	for _, moment := range moments {
		args = append(args, "--at", moment.at)
		want += "at " + moment.at + "\n  idle unrecorded\n  queue unrecorded\n  provider unrecorded\n  kills unrecorded\n  approvals unrecorded\n" +
			"  in flight " + moment.inFlight + "\n"
	}
	if code, stdout, stderr := legionRun(t, args...); code != 0 || stdout != want || stderr != "" {
		t.Errorf("legion %s = %d, stderr %q, stdout:\n%s\nwant 0 and:\n%s", strings.Join(args, " "), code, stderr, stdout, want)
	}
}

// The provider's refusals are no signal of admission (spec R11, v52): `legion replay run` and
// `legion replay signals` refuse a limit on them as a usage error that names the five signals a
// limit can name, before they read a window, and neither command's help, nor that of `legion replay
// limits`, says that a limit or a sweep rests on them.
func TestAReplayLimitOnTheProvidersRefusalsIsRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const five = "the signal one of idle, queue, provider, kills, approvals"
	for _, args := range [][]string{
		{"replay", "run", "--window", dir, "--rule", "signals", "--pg-dsn", "postgres://nobody@127.0.0.1:1/none", "--out", dir, "--limit", "refusals=1"},
		{"replay", "signals", "--window", dir, "--at", "2001-03-05T09:50:00Z", "--limit", "refusals=1"},
	} {
		code, stdout, stderr := legionRun(t, args...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, `--limit "refusals=1" names no signal`) || !strings.Contains(stderr, five) {
			t.Errorf("legion %s = %d, stdout %q, stderr %q; want a usage error, 2, naming no signal and %q", strings.Join(args, " "), code, stdout, stderr, five)
		}
	}
	for _, command := range []string{"run", "signals", "limits"} {
		code, stdout, stderr := legionRun(t, "replay", command, "--help")
		help := strings.Join(strings.Fields(stdout), " ")
		if code != 0 || stderr != "" {
			t.Fatalf("legion replay %s --help = %d, stderr %q", command, code, stderr)
		}
		for _, old := range []string{"its refusals", "refusals, the refusals", "headroom and refusals", "headroom and its refusals"} {
			if strings.Contains(help, old) {
				t.Errorf("legion replay %s --help still says %q, as if the refusals were a signal:\n%s", command, old, stdout)
			}
		}
	}
}
