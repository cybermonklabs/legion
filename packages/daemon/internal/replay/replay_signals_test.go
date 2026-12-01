package replay

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// everyLimit is a limit on each of R11's five signals, each legal (signals.CheckLimit). Under a rule
// that admits by no signal they decide nothing, and a run writes each signal's value at its probes.
var everyLimit = map[string]float64{SignalIdle: 0.5, SignalQueue: 2, SignalProvider: 1, SignalKills: 2, SignalApprovals: 3}

// signalRun is the run of w under rule, at seed 1 with no slowdown, with limits, d and probes, which
// must run.
func signalRun(t *testing.T, w Window, rule string, limits map[string]float64, idleAfter time.Duration, probes ...time.Time) RunResult {
	t.Helper()
	return signalRunWith(t, RunConfig{Window: w, Rule: replayedRule(t, rule), Limits: limits, IdleAfter: idleAfter, Probes: probes})
}

// signalRunWith is the run cfg names, at seed 1 with no slowdown on the replay's server, which must
// run.
func signalRunWith(t *testing.T, cfg RunConfig) RunResult {
	t.Helper()
	cfg.Seed, cfg.Slowdown, cfg.PGDSN, cfg.Out = 1, 1, replayDSN(t), t.TempDir()
	result, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatalf("replay under %s: %v", cfg.Rule.Name, err)
	}
	return result
}

// probed is a signal's value a run writes at a probe: the moment and, recorded, the value, or
// unrecorded; and why, worked out by hand.
type probed struct {
	at       time.Time
	value    float64
	recorded bool
	why      string
}

// valueAt and noValueAt are a probed value recorded at value, and one unrecorded.
func valueAt(at time.Time, value float64, why string) probed {
	return probed{at: at, value: value, recorded: true, why: why}
}
func noValueAt(at time.Time, why string) probed { return probed{at: at, why: why} }

// checkProbed fails for each value of signal at a probe that result gives otherwise than worked
// out.
func checkProbed(t *testing.T, result RunResult, signal string, want []probed) {
	t.Helper()
	for _, w := range want {
		values, read := result.SignalValues[w.at.Format(time.RFC3339Nano)]
		if !read {
			t.Errorf("the run wrote no values at %s", stamp(w.at))
			continue
		}
		got, named := values[signal]
		switch {
		case !named:
			t.Errorf("the run wrote no %s at %s", signal, stamp(w.at))
		case w.recorded && (got == nil || *got != w.value):
			t.Errorf("%s at %s = %s, want %v: %s", signal, stamp(w.at), describeProbed(got), w.value, w.why)
		case !w.recorded && got != nil:
			t.Errorf("%s at %s = %v, want it unrecorded: %s", signal, stamp(w.at), *got, w.why)
		}
	}
}

// describeProbed is a probed value as a failure names it.
func describeProbed(value *float64) string {
	if value == nil {
		return "unrecorded"
	}
	return fmt.Sprint(*value)
}

// probesOf is the moment of each of want.
func probesOf(want []probed) []time.Time {
	moments := make([]time.Time, len(want))
	for i, w := range want {
		moments[i] = w.at
	}
	return moments
}

// idleCourseWindow is idleWindow with ACME-2's first turn ending at 09:55, before the window's
// start, as ACME-1's does, so that no turn stands at the start. The claim of a root's architect at
// admitted beside a phases row that names no entry, which no start state writes, is one the
// admission pass raises an entry for once the claim is idle, sending it work that the record's
// daemon never sent (seeder's waitingArchitects): the start state writes the claim of a turn that
// stands at the start, as idleWindow's ACME-2's ending at 10:00 does, and the stub the claim of a
// turn it runs, as ACME-2's from 11:30 to 12:00.
func idleCourseWindow(t *testing.T) Window {
	b := newWindowBuilder(t, clock(10, 0), clock(14, 0))
	b.boot(clock(9, 0))
	promotedRoot(b, clock(9, 5), "ACME-1", "a1")
	promotedRoot(b, clock(9, 10), "ACME-2", "a2")
	b.turnEnds(clock(9, 30), "ACME-1", claim.RoleArchitect)
	b.turnEnds(clock(9, 55), "ACME-2", claim.RoleArchitect)
	promotedRoot(b, clock(10, 20), "ACME-3", "a3")
	b.turnStarts(clock(11, 30), "ACME-2", claim.RoleArchitect)
	b.turnEnds(clock(12, 0), "ACME-2", claim.RoleArchitect)
	b.turnEnds(clock(13, 0), "ACME-3", claim.RoleArchitect)
	b.window.Signals = map[string][]Span{SignalIdle: {{From: clock(9, 0), To: clock(14, 0)}}}
	return b.build()
}

// A replay reads each of R11's signals from its own course, never from the record (spec R11): the
// idle share from its own slot holders and the stub's claims, the approvals from its copy of
// Dispatch, and the provider's headroom, the kills and the merge queue from the load models at its
// own work in flight. On the windows of TestEachSignalAtAMoment, each replayed under main with a
// limit on every signal and a probe at each moment worked out there, the run writes each signal's
// value: the record's for the kills, the queue and the approvals, whose models give the record at
// the recorded course; and the headroom's tokens as recorded, with no issue in flight in either.
// The idle share is read on idleCourseWindow, whose course is the record's until 12:00: each holder
// idle since the newest end of its turn before the start, ACME-1 at 09:30 and ACME-2 at 09:55, as
// the record has them, not since their slots. At 12:00 ACME-2's turn ends, and the next pass, at
// 12:01, raises an entry for its architect, at admitted beside a phases row that names none, and
// sends it work that no recorded turn takes, so it works in the replay where the record has it
// idle.
func TestTheReplayReadsEachSignalFromItsOwnCourse(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		signal string
		window func(*testing.T) Window
		want   []probed
	}{
		{SignalIdle, idleCourseWindow, []probed{
			valueAt(clock(10, 29), 0, "ACME-1 is idle for 59 minutes, from its turn's end at 09:30, not from its slot at 09:05"),
			valueAt(clock(10, 30), 1.0/3, "ACME-1 is idle for an hour, ACME-2 for 35 minutes, and ACME-3 works"),
			valueAt(clock(11, 0), 2.0/3, "ACME-2 is idle for an hour too"),
			valueAt(clock(11, 30), 1.0/3, "ACME-2 works again"),
			valueAt(clock(13, 0), 1.0/3, "ACME-2 works on the work the pass of 12:01 sent it, where the record has it idle for an hour, and ACME-3's turn has just ended"),
			noValueAt(clock(14, 0), "the record's span ends at 14:00"),
		}},
		{SignalQueue, queueWindow, []probed{
			valueAt(clock(9, 0), 3, "#3 has waited 3 hours, above the median 1.25 of #2's two waits"),
			valueAt(clock(12, 0), 3, "the median of #3's 4 hours and #4's 2, and #5 has waited nothing"),
			valueAt(clock(15, 0), 3, "the median of #3's 4 hours, #4's 2 and #5's 3, with none in the queue"),
			noValueAt(clock(18, 0), "the record's span ends at 18:00"),
		}},
		{SignalProvider, providerWindow, []probed{
			noValueAt(clock(9, 30), "the minute before, 09:29, is before the limit's first observation"),
			valueAt(clock(9, 31), 0.5, "3,000 of 6,000"),
			valueAt(clock(10, 1), 0.8, "4,800 of 6,000"),
			valueAt(clock(10, 2), 1.1, "6,600 of 6,000"),
			noValueAt(clock(11, 31), "the limit was taken away at 11:30"),
			noValueAt(clock(11, 46), "the limit of 11:45 is one model's own"),
		}},
		{SignalKills, killsWindow, []probed{
			valueAt(clock(9, 39), 0, "no kill yet"),
			valueAt(clock(9, 40), 1, "a kill counts from its own moment"),
			valueAt(clock(10, 40), 2, "09:40's kill left the hour, and 09:50's and 10:35's count"),
			valueAt(clock(10, 50), 1, "09:50's kill left the hour"),
			noValueAt(clock(12, 0), "the record's span ends at 12:00"),
		}},
		{SignalApprovals, approvalsWindow, []probed{
			valueAt(clock(9, 35), 3, "A1, A4 and A5; A2 waits on ACME-2's assignee and A3 on the person it was asked of"),
			valueAt(clock(9, 45), 4, "ACME-2's assignee is now the default assignee"),
			valueAt(clock(10, 15), 2, "A4 and A5 wait on their agents"),
			valueAt(clock(10, 45), 4, "A4 was handed back and the agent replied on A5"),
			valueAt(clock(11, 0), 3, "the default assignee moved, so A2 no longer counts"),
			valueAt(clock(12, 30), 1, "A4 was answered and A5 declined"),
			noValueAt(clock(13, 0), "the record's span ends at 13:00"),
		}},
	} {
		t.Run(c.signal, func(t *testing.T) {
			t.Parallel()
			result := signalRun(t, c.window(t), "main", everyLimit, time.Hour, probesOf(c.want)...)
			checkProbed(t, result, c.signal, c.want)
		})
	}
}

// A pass's snapshot holds the reading of each of the five series, each with its limit where it has
// one, read from the replay at the pass's instant, and the back-off's setbacks (readSignals). On
// killsWindow, replayed under signals-backoff with a limit on the kills alone, each pass's snapshot
// names the back-off's mode and a reading of each of the five series, the kills alone limited, at
// 2, valued as the run's probe of the kills at that instant gives it; its setbacks are the kills by
// the pass, 09:40's, 09:50's and 10:35's, each one, those the allowance still reads. Under main no
// pass reads the signals.
func TestAPassSnapshotReadsTheReplaysSignals(t *testing.T) {
	t.Parallel()
	w := killsWindow(t)
	var snapshots []signals.Snapshot
	limits := map[string]float64{SignalKills: 2}
	result := signalRunWith(t, RunConfig{Window: w, Rule: replayedRule(t, "signals-backoff"), Limits: limits,
		onSnapshot: func(s signals.Snapshot) { snapshots = append(snapshots, s) }})
	if len(snapshots) == 0 {
		t.Fatal("no pass read the signals under signals-backoff")
	}
	kills := []time.Time{clock(9, 40), clock(9, 50), clock(10, 35)}
	for _, s := range snapshots {
		reading, read := s.Readings[SignalKills]
		if s.Mode != signals.Backoff || len(s.Readings) != len(signals.Names()) || !read || reading.Limit == nil || *reading.Limit != 2 {
			t.Errorf("the snapshot at %s is %+v, want the back-off's mode and a reading of each of the five series, the kills limited at 2", stamp(s.At), s)
			continue
		}
		for name, other := range s.Readings {
			if name != SignalKills && other.Limit != nil {
				t.Errorf("the snapshot at %s limits %s at %v, which the run does not limit", stamp(s.At), name, *other.Limit)
			}
		}
		count := 0
		var setbacks []signals.Setback
		for _, kill := range kills {
			if !kill.After(s.At) {
				setbacks = append(setbacks, signals.Setback{At: kill, Count: 1})
			}
			if !kill.After(s.At) && kill.After(s.At.Add(-time.Hour)) {
				count++
			}
		}
		if !reading.Recorded || reading.Value.Value != float64(count) {
			t.Errorf("the kills at %s read %s, want %d", stamp(s.At), describeValue(reading.Value), count)
		}
		if signals.Allowance(4, s.Setbacks, s.At) != signals.Allowance(4, setbacks, s.At) {
			t.Errorf("the setbacks at %s are %+v, which fold otherwise than the kills by then, %+v", stamp(s.At), s.Setbacks, setbacks)
		}
	}
	if len(result.Deadlines) == 0 {
		t.Error("the run under signals-backoff set no deadline")
	}
	var none []signals.Snapshot
	signalRunWith(t, RunConfig{Window: w, Rule: mainRule(t), Limits: limits, onSnapshot: func(s signals.Snapshot) { none = append(none, s) }})
	if len(none) != 0 {
		t.Errorf("under main the passes read %d snapshots, want none", len(none))
	}
}

// runFacts is the facts a run applied, as its run.json gives them.
func runFacts(t *testing.T, out string) int {
	t.Helper()
	var ran runRecord
	if err := readJSON(filepath.Join(out, runFile), &ran); err != nil {
		t.Fatal(err)
	}
	return ran.Facts
}

// The project's one deadline is set, moved and fired (spec R11), on no-crossing-due under signals
// with its limit of 2 kills. The second kill at 09:50 sets it for 10:40, when 09:40's leaves the
// hour; the third at 10:35 moves it to 10:50, since the count at 10:40 would still be 2; at 10:50 it
// fires, and nothing is due after. A kill runs no pass, the replay leaving its fact out (assumption
// 31): the kill moments 09:40, 09:50 and 10:35 compute the deadline and apply no fact, so the run
// applies one fact more than the same window under main, the deadline's own at 10:50.
func TestTheDeadlineIsSetMovedAndFiredAndAKillRunsNoPass(t *testing.T) {
	t.Parallel()
	w, _ := readFixture(t, "no-crossing-due")
	dsn := replayDSN(t)
	run := func(rule string, limits map[string]float64) (RunResult, int) {
		out := t.TempDir()
		result, err := Run(context.Background(), RunConfig{Window: w, Rule: replayedRule(t, rule), Seed: 1, Slowdown: 1, PGDSN: dsn, Out: out, Limits: limits})
		if err != nil {
			t.Fatalf("replay under %s: %v", rule, err)
		}
		return result, runFacts(t, out)
	}
	signalled, signalFacts := run("signals", map[string]float64{SignalKills: 2})
	_, mainFacts := run("main", nil)
	want := []DeadlineEntry{
		{Action: deadlineSet, At: clock(9, 50), Due: clock(10, 40), Signal: SignalKills},
		{Action: deadlineMoved, At: clock(10, 35), Due: clock(10, 50), Signal: SignalKills, Previous: clock(10, 40)},
		{Action: deadlineFired, At: clock(10, 50), Due: clock(10, 50), Signal: SignalKills},
	}
	if !reflect.DeepEqual(signalled.Deadlines, want) {
		t.Errorf("the deadlines are %+v, want %+v", signalled.Deadlines, want)
	}
	if signalFacts != mainFacts+1 {
		t.Errorf("the run under signals applied %d facts and under main %d, want one more, the deadline's alone", signalFacts, mainFacts)
	}
}

// killsBuilder builds a window from 09:00 to 12:00 under a cap of 1, with no issue, the daemon
// booting at 09:00, and the kills of a pod of no issue at each moment of kills, recorded over the
// whole span.
func killsBuilder(t *testing.T, kills ...time.Time) *windowBuilder {
	b := newWindowBuilder(t, clock(9, 0), clock(12, 0))
	b.capped(1)
	b.boot(clock(9, 0))
	b.killed("legion-acme-acme-1", kills...)
	b.window.Signals = map[string][]Span{SignalKills: {{From: clock(9, 0), To: clock(12, 0)}}}
	return b
}

// downtimeWindow is no-crossing-due's course with the daemon down from 10:30 to 10:45: killsBuilder's
// window with the daemon stopping at 10:30 and booting again at 10:45, and kills at 09:40, 09:50 and
// 10:35.
func downtimeWindow(t *testing.T) Window {
	b := killsBuilder(t, clock(9, 40), clock(9, 50), clock(10, 35))
	b.stopped(clock(10, 30))
	b.boot(clock(10, 45))
	return b.build()
}

// The daemon keeps its one timer in memory (spec R11), so a deadline that falls while it is down
// does not fire, and the boot's first pass computes it again. On downtimeWindow under signals with
// a limit of 2 kills, 09:50's kill sets the deadline for 10:40, which falls in the downtime and does
// not fire; the kill at 10:35, while the daemon is down, computes nothing. The boot at 10:45 drops the
// deadline, and its first pass reads 2 kills, 09:50's and 10:35's, and sets it for 10:50, when
// 09:50's leaves the hour, and there it fires.
func TestADeadlineThatFallsWhileTheDaemonIsDownDoesNotFire(t *testing.T) {
	t.Parallel()
	result := signalRun(t, downtimeWindow(t), "signals", map[string]float64{SignalKills: 2}, 0)
	want := []DeadlineEntry{
		{Action: deadlineSet, At: clock(9, 50), Due: clock(10, 40), Signal: SignalKills},
		{Action: deadlineDropped, At: clock(10, 45), Due: clock(10, 40), Signal: SignalKills},
		{Action: deadlineSet, At: clock(10, 45), Due: clock(10, 50), Signal: SignalKills},
		{Action: deadlineFired, At: clock(10, 50), Due: clock(10, 50), Signal: SignalKills},
	}
	if !reflect.DeepEqual(result.Deadlines, want) {
		t.Errorf("the deadlines are %+v, want %+v", result.Deadlines, want)
	}
}

// pausedKillsWindow is killsBuilder's window with kills at 09:50, 10:00, 10:55 and 11:05, and the
// operator's pause of the project from 09:45 to 11:10.
func pausedKillsWindow(t *testing.T) Window {
	b := killsBuilder(t, clock(9, 50), clock(10, 0), clock(10, 55), clock(11, 5))
	b.paused(clock(9, 45), clock(11, 10))
	return b.build()
}

// While the project is paused the replay computes no deadline, and the resume's pass sets it
// (spec R11; recomputeDeadline; admit's commitDeadline states the rule). On pausedKillsWindow
// under signals with a limit of 2 kills, the pause spans two crossings: unpaused, 10:00's kill
// would set the deadline for 10:50, when 09:50's leaves the hour, which would fire, and 10:55's
// would set it for 11:00, when 10:00's leaves it. Paused, nothing sets, moves or fires a deadline.
// The resume's pass at 11:10 reads 2 kills, 10:55's and 11:05's, and sets it for 11:55, when
// 10:55's leaves the hour, and there it fires.
func TestAPausedProjectKeepsNoDeadlineAndItsResumeSetsIt(t *testing.T) {
	t.Parallel()
	result := signalRun(t, pausedKillsWindow(t), "signals", map[string]float64{SignalKills: 2}, 0)
	want := []DeadlineEntry{
		{Action: deadlineSet, At: clock(11, 10), Due: clock(11, 55), Signal: SignalKills},
		{Action: deadlineFired, At: clock(11, 55), Due: clock(11, 55), Signal: SignalKills},
	}
	if !reflect.DeepEqual(result.Deadlines, want) {
		t.Errorf("the deadlines are %+v, want %+v", result.Deadlines, want)
	}
}

// The replay's ticks are tick passes (spec R11): on signal-crosses-with-no-event, the tick at
// 10:31 takes back ACME-1's slot and gives ACME-2, a P0 issue, its slot under main and under signals
// alike, each as a pass of the tick. Under main it gives ACME-3, below P0, its slot at the tick too.
// Under signals no tick gives a slot below P0: with no limit, ACME-3 starts at an event's pass, and
// with a limit of 2 kills at the deadline's pass at 10:40.
func TestTheReplaysTicksAreTickPasses(t *testing.T) {
	t.Parallel()
	w, _ := readFixture(t, "signal-crosses-with-no-event")
	tick := clock(10, 31)
	pass := func(issue string, at time.Time, action string, kind signals.PassKind) SlotPass {
		return SlotPass{Issue: issue, At: at, Action: action, PassKind: kind}
	}
	main := signalRun(t, w, "main", nil, 0)
	if want := []SlotPass{pass("ACME-1", tick, slotTake, signals.PassTick), pass("ACME-2", tick, slotGive, signals.PassTick),
		pass("ACME-3", tick, slotGive, signals.PassTick)}; !reflect.DeepEqual(main.SlotPasses, want) {
		t.Errorf("under main the slots moved %+v, want %+v", main.SlotPasses, want)
	}
	limited := signalRun(t, w, "signals", map[string]float64{SignalKills: 2}, 0)
	if want := []SlotPass{pass("ACME-1", tick, slotTake, signals.PassTick), pass("ACME-2", tick, slotGive, signals.PassTick),
		pass("ACME-3", clock(10, 40), slotGive, signals.PassDeadline)}; !reflect.DeepEqual(limited.SlotPasses, want) {
		t.Errorf("under signals with a limit the slots moved %+v, want %+v", limited.SlotPasses, want)
	}
	free := signalRun(t, w, "signals", nil, 0)
	if len(free.SlotPasses) != 3 || !reflect.DeepEqual(free.SlotPasses[:2], limited.SlotPasses[:2]) ||
		free.SlotPasses[2].Issue != "ACME-3" || free.SlotPasses[2].Action != slotGive || free.SlotPasses[2].PassKind != signals.PassEvent {
		t.Errorf("under signals with no limit the slots moved %+v, want the tick's two moves and ACME-3 given its slot at an event's pass", free.SlotPasses)
	}
	if len(free.Deadlines) != 0 {
		t.Errorf("with no limit the run kept the deadlines %+v, want none", free.Deadlines)
	}
}

// A tick, a turn's end of the stub and a fact that runs no pass, at a deadline's very instant,
// leave the deadline as it stands (spec R11, S4), as the daemon's do: the tick and the fact by the
// one rule signals.KeepsDue, as commitDeadline keeps it, and the turn's end, of an issue that holds
// no slot, by computing nothing. Each runs before the deadline's own item at one instant
// (itemQueue), and none of them starts an issue below P0 that takes a slot, a tick's pass holding
// each such start under signals, and a turn's end and a fact that runs no pass starting nothing. On
// signal-crosses-with-no-event under signals with a limit of 2 kills, the 10:31 tick sets the
// deadline for 10:40, when 09:40's kill leaves the hour, and it still fires at 10:40 and gives
// ACME-3 its slot at the deadline's pass: with a tick added at 10:40; with a turn's end of ACME-1's
// implementer recorded at 10:40, ACME-1 holding no slot since the 10:31 tick took it back, so that
// the edge moves no series and computes nothing (holderTurnEdge; a slot holder's edge there would
// run an event's pass, the kills' hold having moved since the tick's pass); and with a comment on
// ACME-4 in Dispatch at 10:40 that replies on an ask the record does not hold, whose fact
// (intake.DispatchAskReply) writes nothing admission reads and so runs no pass (the pass rule's
// promoteWritten), which the run must take for a writer that runs none, not for an event's pass,
// or it drops the deadline and ACME-3 waits for the 10:50 event. Computed again at 10:40, the
// crossing has passed, since signals.FirstChange answers only moments after the instant, so no
// deadline would be due there and the run would drop it. A slot holder's turn's end that moves no
// series at a deadline's instant is
// TestASlotHoldersTurnEndThatMovesNoSeriesAtADeadlinesInstantLeavesItsPass's.
func TestATickOrATurnsEndAtADeadlinesInstantLeavesItsPass(t *testing.T) {
	t.Parallel()
	due := clock(10, 40)
	turnEnd := jsonLine(t, due, slog.LevelInfo, turnEndedLine, "claim", "legion-acme-acme-1-implementer", "generation", 1, "delivery", "outbox:3")
	quiet := privateEvent(t, 9401, 2, "ACME-4", "ACME", "comment.created", due, map[string]any{"kind": "user", "id": "acme-person"},
		map[string]any{"id": "comment-9401", "ask_id": "ask-9401", "ask_state": "resolved", "ask_waiting_on": ""})
	pass := func(issue string, at time.Time, action string, kind signals.PassKind) SlotPass {
		return SlotPass{Issue: issue, At: at, Action: action, PassKind: kind}
	}
	for _, row := range []struct {
		name   string
		ticks  []time.Time
		lines  []json.RawMessage
		events map[string][]json.RawMessage
	}{
		{"a tick at the deadline's instant", []time.Time{due}, nil, nil},
		{"a turn's end at the deadline's instant", nil, []json.RawMessage{turnEnd}, nil},
		{"a fact that runs no pass at the deadline's instant", nil, nil, map[string][]json.RawMessage{"ACME-4": {quiet}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			w, _ := readFixture(t, "signal-crosses-with-no-event")
			w.Log = append(w.Log, row.lines...)
			for key, events := range row.events {
				w.Events[key] = append(w.Events[key], events...)
			}
			in, err := newWindowInputs(w)
			if err != nil {
				t.Fatalf("read the window's inputs: %v", err)
			}
			in.trace.Ticks = append(in.trace.Ticks, row.ticks...)
			result := signalRunWith(t, RunConfig{Window: w, Rule: replayedRule(t, "signals"), Limits: map[string]float64{SignalKills: 2},
				inputs: func() (*windowInputs, error) { return in, nil }})
			tick := clock(10, 31)
			if want := []SlotPass{pass("ACME-1", tick, slotTake, signals.PassTick), pass("ACME-2", tick, slotGive, signals.PassTick),
				pass("ACME-3", due, slotGive, signals.PassDeadline)}; !reflect.DeepEqual(result.SlotPasses, want) {
				t.Errorf("the slots moved %+v, want %+v", result.SlotPasses, want)
			}
			if want := []DeadlineEntry{
				{Action: deadlineSet, At: tick, Due: due, Signal: SignalKills},
				{Action: deadlineFired, At: due, Due: due, Signal: SignalKills},
			}; !reflect.DeepEqual(result.Deadlines, want) {
				t.Errorf("the deadlines are %+v, want %+v", result.Deadlines, want)
			}
		})
	}
}

// tickFreedBuilder builds a window from 10:00 to 14:00 under a cap of 2, the daemon booting at
// 09:00 and ticking a minute after it and every hour: ACME-1, a root promoted at 09:05, implements
// from 09:20 and is blocked from 09:50 by ACME-5, an open issue Legion does not run, which the
// record's rule leaves its slot through; ACME-2, a root, holds a slot from 09:15, its architect at
// work; ACME-3, below P0, is filed todo and handed to Legion at 09:40, with no slot free; and a pod
// of no issue is killed at 09:30 and at each moment of kills. The idle share and the kills are
// recorded over the whole span.
func tickFreedBuilder(t *testing.T, kills ...time.Time) *windowBuilder {
	b := newWindowBuilder(t, clock(10, 0), clock(14, 0))
	b.capped(2)
	b.boot(clock(9, 0))
	rootThrough(b, "ACME-1", "a1", clock(9, 5), clock(9, 10), moveAt(9, 20, phase.Implementing, workflow.TriggerPlannerCompleted))
	promotedRoot(b, clock(9, 15), "ACME-2", "a2")
	b.file(clock(9, 40), "ACME-3", filing{Title: "Ship the ACME-3 change", Status: "todo", Rank: "a3", Labels: handedToLegion})
	b.file(clock(9, 45), "ACME-5", filing{Title: "Agree the shelf names with the warehouse", Status: "backlog", Rank: "c5"})
	b.edit(clock(9, 50), "ACME-1", func(issue *builtIssue) { issue.BlockedBy = []string{"ACME-5"} })
	b.killed("legion-acme-acme-9", clock(9, 30))
	b.killed("legion-acme-acme-9", kills...)
	whole := []Span{{From: clock(9, 0), To: clock(14, 0)}}
	b.window.Signals = map[string][]Span{SignalIdle: whole, SignalKills: whole}
	return b
}

// A slot holder's turn's end that moves no series at a deadline's very instant leaves the deadline
// as it stands (spec R11, S4), as the daemon's report that moves no series does: it runs no pass,
// and a writer that runs no pass leaves a due deadline (signals.KeepsDue; admit's commitDeadline
// states the rule). On tickFreedBuilder's window with a kill at 10:05 and ACME-2's turn ending at
// 10:30, under signals with a limit of 2 kills: the 10:01 tick's pass reads 1 kill, 09:30's, under
// the limit, takes back ACME-1's slot, which its link to ACME-5 holds, and holds the start of
// ACME-3, below P0, as a tick holds every start below P0 that takes a slot. The kill at 10:05
// brings the kills to 2, which holds, and sets the deadline for 10:30, when 09:30's leaves the
// hour. A turn's end comes before the deadline's own item at one instant (itemQueue), and ACME-2's
// at 10:30 reads 1 kill again, as the tick's pass took it, and the idle share at 0 as that pass
// did, ACME-2 idle for no time yet: it moves no series, so it runs no pass, and the deadline fires
// at 10:30 and gives ACME-3 the slot at the deadline's pass. Taken for a writer that may start an
// issue below P0 that takes a slot, the edge drops the deadline, since computed again at 10:30 the
// crossing has passed, and ACME-3 waits for an event that never comes.
func TestASlotHoldersTurnEndThatMovesNoSeriesAtADeadlinesInstantLeavesItsPass(t *testing.T) {
	t.Parallel()
	b := tickFreedBuilder(t, clock(10, 5))
	b.turnEnds(clock(10, 30), "ACME-2", claim.RoleArchitect)
	result := signalRun(t, b.build(), "signals", map[string]float64{SignalKills: 2}, 0)
	if want := []SlotPass{{Issue: "ACME-1", At: clock(10, 1), Action: slotTake, PassKind: signals.PassTick},
		{Issue: "ACME-3", At: clock(10, 30), Action: slotGive, PassKind: signals.PassDeadline}}; !reflect.DeepEqual(result.SlotPasses, want) {
		t.Errorf("the slots moved %+v, want %+v", result.SlotPasses, want)
	}
	if want := []DeadlineEntry{
		{Action: deadlineSet, At: clock(10, 5), Due: clock(10, 30), Signal: SignalKills},
		{Action: deadlineFired, At: clock(10, 30), Due: clock(10, 30), Signal: SignalKills},
	}; !reflect.DeepEqual(result.Deadlines, want) {
		t.Errorf("the deadlines are %+v, want %+v", result.Deadlines, want)
	}
}

// turnEdgeWindow is a window from 10:00 to 14:00 under a cap of 3, the daemon booting at 09:00:
// ACME-1 and ACME-2 hold slots from 09:05 and 09:10, their architects idle since 09:30 and 09:55;
// ACME-3, below P0, is filed todo and handed to Legion at 11:00, which the record does not start;
// and ACME-2's architect works from 11:30 to 12:00. The idle share is recorded over the whole span.
func turnEdgeWindow(t *testing.T) Window {
	b := newWindowBuilder(t, clock(10, 0), clock(14, 0))
	b.capped(3)
	b.boot(clock(9, 0))
	promotedRoot(b, clock(9, 5), "ACME-1", "a1")
	promotedRoot(b, clock(9, 10), "ACME-2", "a2")
	b.turnEnds(clock(9, 30), "ACME-1", claim.RoleArchitect)
	b.turnEnds(clock(9, 55), "ACME-2", claim.RoleArchitect)
	b.file(clock(11, 0), "ACME-3", filing{Title: "Ship the ACME-3 change", Status: "todo", Rank: "a3", Labels: handedToLegion})
	b.turnStarts(clock(11, 30), "ACME-2", claim.RoleArchitect)
	b.turnEnds(clock(12, 0), "ACME-2", claim.RoleArchitect)
	b.window.Signals = map[string][]Span{SignalIdle: {{From: clock(9, 0), To: clock(14, 0)}}}
	return b.build()
}

// S4: a replay of a recorded window gives the daemon's own decisions; S5: a slot holder's turn
// start or end runs an admission pass where it changes a signal's hold against the last committed
// pass. On turnEdgeWindow under signals with a limit of 0.6 on the idle share, d an hour, ACME-3's
// filing at 11:00 finds both holders idle an hour or more, a share of 1, which holds its start.
// ACME-2's turn start at 11:30 brings the share to 0.5, under the limit: the daemon's turn edge
// changes the idle share's hold, so it runs an event's pass there, which gives ACME-3 the free
// slot at 11:30. The replay must give it at 11:30 too, by an event's pass.
func TestAHoldersTurnStartThatMovesTheIdleHoldStartsTheRootAtThatEdge(t *testing.T) {
	t.Parallel()
	w := turnEdgeWindow(t)
	probes := []time.Time{clock(11, 0), clock(11, 30)}
	result := signalRun(t, w, "signals", map[string]float64{SignalIdle: 0.6}, time.Hour, probes...)
	checkProbed(t, result, SignalIdle, []probed{
		valueAt(clock(11, 0), 1, "ACME-1 idle since 09:30 and ACME-2 since 09:55, both an hour or more by 11:00"),
		valueAt(clock(11, 30), 1.0/3, "ACME-2's architect works from 11:30 and ACME-3 holds the third slot from the edge's pass, so ACME-1 alone is idle"),
	})
	gives := givesOf(result, "ACME-3")
	want := SlotPass{Issue: "ACME-3", At: clock(11, 30), Action: slotGive, PassKind: signals.PassEvent}
	if len(gives) == 0 || gives[0] != want {
		t.Errorf("ACME-3 was given a slot at %+v, want first %+v: the daemon runs an event's pass at the turn start that moves the idle share's hold, and the replay must too (every slot pass: %+v)",
			gives, want, result.SlotPasses)
	}
}

// givesOf is each slot result's passes gave issue, in their order.
func givesOf(result RunResult, issue string) []SlotPass {
	var gives []SlotPass
	for _, pass := range result.SlotPasses {
		if pass.Issue == issue && pass.Action == slotGive {
			gives = append(gives, pass)
		}
	}
	return gives
}

// S4: a replay of a recorded window gives the daemon's own decisions, and the daemon's slot
// holder's turn edge runs a pass where any of the five series moved against what its passes took,
// a series with no limit among them (admit's signalsMoved). On tickFreedBuilder's window with
// ACME-2's architect idle from 09:20 to its turn from 10:10, under signals with a limit of 3 kills,
// which its one kill never reaches, no limit on the idle share and d half an hour: the idle share
// is 1/2 at the window's start and at the gate of the 10:01 tick's pass, ACME-1 at work and ACME-2
// idle. The tick takes back ACME-1's slot, which its link to ACME-5 holds, and holds the start of
// ACME-3, below P0, as a tick holds every start below P0 that takes a slot, so the slot stays
// free. ACME-2's turn start at 10:10 brings the idle share to 0, a move of more than its step
// against the tick's 1/2: the daemon runs an event's pass there, which gives ACME-3 the free slot
// at 10:10. The replay must too, though the idle share has no limit.
func TestAHoldersTurnStartThatMovesASeriesWithNoLimitStartsTheRootAtThatEdge(t *testing.T) {
	t.Parallel()
	b := tickFreedBuilder(t)
	b.turnEnds(clock(9, 20), "ACME-2", claim.RoleArchitect)
	b.turnStarts(clock(10, 10), "ACME-2", claim.RoleArchitect)
	tick, edge := clock(10, 1), clock(10, 10)
	idle := map[time.Time]signals.Reading{}
	result := signalRunWith(t, RunConfig{Window: b.build(), Rule: replayedRule(t, "signals"), Limits: map[string]float64{SignalKills: 3},
		IdleAfter: 30 * time.Minute, onSnapshot: func(s signals.Snapshot) {
			if _, read := idle[s.At]; !read {
				idle[s.At] = s.Readings[SignalIdle]
			}
		}})
	if len(result.Unlimited) != 0 {
		t.Errorf("the run names %v with no limit, want the kills' limit in force", result.Unlimited)
	}
	for _, want := range []struct {
		at    time.Time
		share float64
	}{{tick, 0.5}, {edge, 0}} {
		got, read := idle[want.at]
		switch {
		case !read:
			t.Errorf("no pass read the signals at %s, want one that reads the idle share %v with no limit", stamp(want.at), want.share)
		case got.Limit != nil || !got.Value.Recorded || got.Value.Value != want.share:
			t.Errorf("the first pass at %s read the idle share %+v, want %v with no limit", stamp(want.at), got, want.share)
		}
	}
	if want := []SlotPass{{Issue: "ACME-1", At: tick, Action: slotTake, PassKind: signals.PassTick},
		{Issue: "ACME-3", At: edge, Action: slotGive, PassKind: signals.PassEvent}}; len(result.SlotPasses) < len(want) ||
		!reflect.DeepEqual(result.SlotPasses[:len(want)], want) {
		t.Errorf("the slots moved %+v, want first %+v: the daemon runs an event's pass at the turn start that moves the idle share by its step, with no limit on it, and the replay must too",
			result.SlotPasses, want)
	}
}

// S4: the daemon compares a slot holder's turn edge with its record of changes, which its passes
// before the window wrote, and the replay with each series' reading at the window's start, which
// stands for them: an edge before the run's first pass that moves no series runs no pass. On
// idleWindow under signals with a limit of 0.6 on the idle share, d an hour, ACME-2's architect's
// turn, which stands at the window's start, ends there at 10:00. The idle share is 0 before and
// after it, ACME-1 idle for 30 minutes and ACME-2 working until then, so no pass runs at 10:00, and
// the run's first pass is the tick's at 10:01.
func TestAHoldersEdgeThatMovesNoSeriesBeforeTheFirstPassRunsNone(t *testing.T) {
	t.Parallel()
	var passes []time.Time
	signalRunWith(t, RunConfig{Window: idleWindow(t), Rule: replayedRule(t, "signals"), Limits: map[string]float64{SignalIdle: 0.6}, IdleAfter: time.Hour,
		onSnapshot: func(s signals.Snapshot) { passes = append(passes, s.At) }})
	if len(passes) == 0 || !passes[0].Equal(clock(10, 1)) {
		t.Errorf("the run's passes read the signals at %v, want the first at 10:01, the tick's: ACME-2's turn end at 10:00 moves no series against the window's start",
			passes)
	}
}

// flipBackWindow is a window from 10:00 to 14:00 under a cap of 4, the daemon booting at 09:00:
// ACME-1, ACME-2 and ACME-3 hold slots from 09:05, 09:10 and 09:15, their architects idle since
// 09:10, 09:30 and 09:50; ACME-3's architect works from 10:20; ACME-4, below P0, is filed todo and
// handed to Legion at 10:45; and ACME-2's architect works from 11:00. The idle share is recorded
// over the whole span.
func flipBackWindow(t *testing.T) Window {
	b := newWindowBuilder(t, clock(10, 0), clock(14, 0))
	b.capped(4)
	b.boot(clock(9, 0))
	promotedRoot(b, clock(9, 5), "ACME-1", "a1")
	promotedRoot(b, clock(9, 10), "ACME-2", "a2")
	promotedRoot(b, clock(9, 15), "ACME-3", "a3")
	b.turnEnds(clock(9, 10), "ACME-1", claim.RoleArchitect)
	b.turnEnds(clock(9, 30), "ACME-2", claim.RoleArchitect)
	b.turnEnds(clock(9, 50), "ACME-3", claim.RoleArchitect)
	b.turnStarts(clock(10, 20), "ACME-3", claim.RoleArchitect)
	b.file(clock(10, 45), "ACME-4", filing{Title: "Ship the ACME-4 change", Status: "todo", Rank: "a4", Labels: handedToLegion})
	b.turnStarts(clock(11, 0), "ACME-2", claim.RoleArchitect)
	b.window.Signals = map[string][]Span{SignalIdle: {{From: clock(9, 0), To: clock(14, 0)}}}
	return b.build()
}

// S5: what the replay compares a slot holder's turn edge with moves at each pass that moves a
// series, as the daemon's record of changes does, so an edge that flips a hold back against the
// last pass that moved it runs an event's pass, though the series reads as it did before that pass.
// Under signals, d an hour:
//   - The idle share, limited at 0.6, on flipBackWindow: it is 0 at the window's start and at the
//     10:01 tick's pass. ACME-3's turn start at 10:20 finds ACME-1 idle an hour, a share of 1/3, a
//     move of more than its step, and its event's pass takes 1/3, under the limit. ACME-2, idle an
//     hour at 10:30, brings the share to 2/3, over the limit, and the deadline's pass there takes
//     that flip. ACME-4's filing at 10:45 finds the share there, which holds its start. ACME-2's
//     turn start at 11:00 flips the hold back, to 1/3: against the 10:30 pass the hold moved, so
//     the daemon runs an event's pass there, which gives ACME-4 the free slot at 11:00. The replay
//     must too, though the share is the 1/3 that the first pass to move it took.
//   - The kills, limited at 2, on tickFreedBuilder's window with a kill at 10:05 and ACME-2's
//     architect's turn ending at 10:15, starting again at 10:20 and ending at 10:30: the kills read
//     1, 09:30's, at the window's start and at the 10:01 tick's pass, which takes back ACME-1's slot
//     and holds ACME-3's start. 10:05's kill brings them to 2, which holds, and sets the deadline for
//     10:30, when 09:30's leaves the hour. ACME-2's turn end at 10:15 finds the kills' hold moved,
//     and its event's pass takes it and holds ACME-3. ACME-2's turn end at 10:30 comes before the
//     deadline's own item at that instant (itemQueue) and reads the kills at 1 again: against the
//     10:15 pass the hold flipped back, so the daemon runs an event's pass there, which gives ACME-3
//     the free slot at 10:30. The replay must too, though the kills read as at the window's start;
//     compared with that, the edge would run no pass, and the deadline's pass would give the slot.
func TestAHoldersEdgeThatFlipsAHoldBackAfterAPassTookItsFlipRunsAPass(t *testing.T) {
	t.Parallel()
	killsCourse := func(t *testing.T) Window {
		b := tickFreedBuilder(t, clock(10, 5))
		b.turnEnds(clock(10, 15), "ACME-2", claim.RoleArchitect)
		b.turnStarts(clock(10, 20), "ACME-2", claim.RoleArchitect)
		b.turnEnds(clock(10, 30), "ACME-2", claim.RoleArchitect)
		return b.build()
	}
	for _, row := range []struct {
		signal string
		limit  float64
		window func(*testing.T) Window
		probes []probed
		root   string
		at     time.Time
	}{
		{SignalIdle, 0.6, flipBackWindow, []probed{
			valueAt(clock(10, 20), 1.0/3, "ACME-1 idle since 09:10, and ACME-3 works from 10:20"),
			valueAt(clock(10, 45), 2.0/3, "ACME-2 idle since 09:30 too"),
		}, "ACME-4", clock(11, 0)},
		{SignalKills, 2, killsCourse, []probed{
			valueAt(clock(10, 15), 2, "09:30's and 10:05's kills"),
			valueAt(clock(10, 30), 1, "09:30's kill left the hour"),
		}, "ACME-3", clock(10, 30)},
	} {
		t.Run(row.signal, func(t *testing.T) {
			t.Parallel()
			result := signalRun(t, row.window(t), "signals", map[string]float64{row.signal: row.limit}, time.Hour, probesOf(row.probes)...)
			checkProbed(t, result, row.signal, row.probes)
			gives := givesOf(result, row.root)
			if first := (SlotPass{Issue: row.root, At: row.at, Action: slotGive, PassKind: signals.PassEvent}); len(gives) == 0 || gives[0] != first {
				t.Errorf("%s was given a slot at %+v, want first %+v: a slot holder's edge there flips the hold of %s back against the last pass that moved it (every slot pass: %+v)",
					row.root, gives, first, row.signal, result.SlotPasses)
			}
		})
	}
}

// Run refuses a limit that signals.CheckLimit refuses, a limit on the provider's refusals among them,
// which are no signal (spec R11, v52), a d below zero and a token limit below zero, naming it, before
// it replays: each run is given the replay's own server, on which it would otherwise run.
func TestARunRefusesAnIllegalLimit(t *testing.T) {
	t.Parallel()
	w, _ := readFixture(t, "no-crossing-due")
	dsn := replayDSN(t)
	for _, c := range []struct {
		cfg  RunConfig
		want string
	}{
		{RunConfig{Limits: map[string]float64{SignalKills: 1.5}}, "no whole number"},
		{RunConfig{Limits: map[string]float64{"memory": 1}}, "no signal a limit can name"},
		{RunConfig{Limits: map[string]float64{"refusals": 4}}, "no signal a limit can name"},
		{RunConfig{Limits: map[string]float64{SignalIdle: 0}}, "not above 0"},
		{RunConfig{IdleAfter: -time.Minute}, "d is below zero"},
		{RunConfig{TokenLimit: -6000}, "token limit is -6000"},
	} {
		cfg := c.cfg
		cfg.Window, cfg.Rule, cfg.Seed, cfg.Slowdown, cfg.PGDSN, cfg.Out = w, mainRule(t), 1, 1, dsn, t.TempDir()
		if _, err := Run(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("Run with the limits %v, d %s and the token limit %d answered %v, want a refusal naming %q", cfg.Limits, cfg.IdleAfter, cfg.TokenLimit, err, c.want)
		}
	}
}

// backoffWindow is providerWindow's record of the provider, whose project's own limit of 6,000
// tokens a minute refuses 3 at 10:01 and 1 at 10:30, beside killsWindow's record of the kills, at
// 09:40, 09:50 and 10:35: a window from 09:00 to 12:00 under a cap of 4, with no issue.
func backoffWindow(t *testing.T) Window {
	w := providerWindow(t)
	kills := killsWindow(t)
	w.Launcher = kills.Launcher
	w.Signals[SignalKills] = kills.Signals[SignalKills]
	return w
}

// The back-off rule backs off on a memory kill alone (spec R11, v52): a refusal of the provider's is
// no setback. On backoffWindow, replayed under signals-backoff with no limit, the tokens model gives
// the minute 10:01, 6,600 tokens over the project's own limit of 6,000, two refusals of the
// project's own (the record's 4 over its 2 refused minutes), which ended at 10:02. Each pass's
// setbacks are kills by the pass, one at each kill's moment, and nothing at 10:02. A pass after
// 10:35 and before 11:35 folds all three: the allowance of the cap of 4 is 3 after 09:40's, 2 after
// 09:50's and 1 after 10:35's, with no quiet hour between, so it stands below 4 there.
func TestTheBackoffFoldsTheKillsAndNoRefusal(t *testing.T) {
	t.Parallel()
	var snapshots []signals.Snapshot
	signalRunWith(t, RunConfig{Window: backoffWindow(t), Rule: replayedRule(t, "signals-backoff"),
		onSnapshot: func(s signals.Snapshot) { snapshots = append(snapshots, s) }})
	if len(snapshots) == 0 {
		t.Fatal("no pass read the signals under signals-backoff")
	}
	kills := []time.Time{clock(9, 40), clock(9, 50), clock(10, 35)}
	backedOff := false
	for _, s := range snapshots {
		for _, setback := range s.Setbacks {
			if !slices.ContainsFunc(kills, setback.At.Equal) || setback.Count != 1 {
				t.Errorf("the pass at %s folds the setback %+v, which is no kill", stamp(s.At), setback)
			}
		}
		if s.At.After(clock(10, 35)) && s.At.Before(clock(11, 35)) {
			backedOff = true
			if got := signals.Allowance(4, s.Setbacks, s.At); got != 1 {
				t.Errorf("the allowance at the pass at %s is %d, want 1 after the three kills", stamp(s.At), got)
			}
		}
	}
	if !backedOff {
		t.Errorf("no pass read the signals between 10:35 and 11:35, where the back-off folds the three kills: %d passes", len(snapshots))
	}
}

// A start below P0 is held by no refusal (spec R11, v52). signal-crosses-with-no-event, given a
// record of the provider from 09:00 to 10:55 in which the project's own limit of 6,000 refuses 50
// requests and the provider 50 in every minute, each of 7,000 tokens, and replayed under signals with
// the limit of 2 kills and a limit of 10 on the headroom, moves its slots as it does with no record
// of the provider (TestTheReplaysTicksAreTickPasses): the tick at 10:31 takes back ACME-1's slot and
// gives ACME-2 its, and ACME-3 takes its slot at the deadline's pass at 10:40, once 09:40's kill
// leaves the hour. Its 6,000 refusals of the hour before hold nothing, and the headroom, 7,000 of
// 6,000 scaled by the replay's work in flight over the record's, reads far below 10. The tokens
// model passes its daily test, each of the span's 35 minutes refused in the record and in the model,
// so the limit on the headroom is in force.
func TestAWindowWithManyRefusalsStillGivesOutItsSlots(t *testing.T) {
	t.Parallel()
	w, _ := readFixture(t, "signal-crosses-with-no-event")
	limit, source, scope := int64(6000), "dispatch", projectLimitScope
	w.Provider = nil
	for minute := clock(9, 0); minute.Before(clock(10, 55)); minute = minute.Add(time.Minute) {
		w.Provider = append(w.Provider, ProviderMinute{Minute: minute, Uncached: 7000, Limit: &limit, LimitSource: &source, LimitScope: &scope,
			Own: 50, Provider: 50})
	}
	w.Signals[SignalProvider] = []Span{{From: clock(9, 0), To: clock(10, 55)}}
	tick := clock(10, 31)
	pass := func(issue string, at time.Time, action string, kind signals.PassKind) SlotPass {
		return SlotPass{Issue: issue, At: at, Action: action, PassKind: kind}
	}
	result := signalRun(t, w, "signals", map[string]float64{SignalKills: 2, SignalProvider: 10}, 0)
	if want := []SlotPass{pass("ACME-1", tick, slotTake, signals.PassTick), pass("ACME-2", tick, slotGive, signals.PassTick),
		pass("ACME-3", clock(10, 40), slotGive, signals.PassDeadline)}; !reflect.DeepEqual(result.SlotPasses, want) {
		t.Errorf("with the refusals recorded the slots moved %+v, want %+v", result.SlotPasses, want)
	}
	if len(result.Unlimited) != 0 {
		t.Errorf("the run names %v with no limit, want the kills and the headroom both in force", result.Unlimited)
	}
}

// A signal whose load model gives no limit has none in the run, which names it (spec R11): on
// signal-crosses-with-no-event, whose window holds no record of the merge queue, the queue's model
// is not fitted, so a limit on the queue is none and run.json's unlimited names the model.
func TestASignalWhoseModelGivesNoLimitHasNone(t *testing.T) {
	t.Parallel()
	w, _ := readFixture(t, "signal-crosses-with-no-event")
	result := signalRun(t, w, "signals", map[string]float64{SignalQueue: 1, SignalKills: 2}, 0)
	if want := map[string]string{SignalQueue: ModelQueue}; !reflect.DeepEqual(result.Unlimited, want) {
		t.Errorf("the run names the signals with no limit %v, want %v", result.Unlimited, want)
	}
	raw, err := json.Marshal(result.Deadlines)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(result.Deadlines, func(e DeadlineEntry) bool { return e.Signal == SignalKills }) {
		t.Errorf("the deadlines %s hold none of the kills, whose limit is in force", raw)
	}
}

// S2: a signal the daemon cannot compute holds nothing. So an input of a signal that the run cannot
// read, where no limit on that signal and, for the kills, no back-off needs it, leaves the signal
// unrecorded, and run.json names it under unreadable with the reader's refusal; the run goes on
// (setupSignals, shadow.unreadApprovals). Where a limit or the back-off needs the input, the run is
// refused. On killsBuilder's window with kills at 09:40 and 09:50 and the approvals recorded over
// the whole span beside the kills, one input at a time cannot be read: a launcher line at 10:00 of
// a kill that names no pid; a memory guard line at 10:00 that records no kill and names a field
// twice, which the kills' reader refuses before it asks whether the line is a kill; the one line
// of a queue file, which is no JSON object, the queue recorded over the span; a settings event
// that is no JSON object; and an ask event at 09:20 on ACME-1, a person's issue filed at 08:30,
// whose asked_of is no person. Under signals with no limit, each pass reads that signal
// unrecorded — the approvals of the ask event from its moment on, and recorded before it — and
// every pass reads the kills recorded where their line is not the one refused, so the models still
// read the rest. Under signals with a limit on that signal, and for either launcher line under
// signals-backoff with no limit, the same window is refused. The queue line and the settings event
// go into the window built in memory, since ReadWindow refuses either when it loads a window from
// disk: those rows hold Run's rule for a caller that hands it a window not read from disk.
func TestAnInputTheRunCannotReadLeavesItsSignalUnrecordedWhereNoLimitNeedsIt(t *testing.T) {
	t.Parallel()
	whole := []Span{{From: clock(9, 0), To: clock(12, 0)}}
	type refusal struct {
		rule   string
		limits map[string]float64
	}
	for _, row := range []struct {
		name, signal, reason string
		from                 time.Time
		before               func(b *windowBuilder)
		after                func(w *Window)
		refused              []refusal
	}{
		{name: "a launcher line", signal: SignalKills, reason: "line 3 of " + launcherFile,
			before: func(b *windowBuilder) {
				b.window.Launcher = append(b.window.Launcher, LauncherLine{Time: clock(10, 0), Pod: "legion-acme-acme-1",
					Text: "launcher: memory guard: ended role=architect size=9000000000"})
			},
			refused: []refusal{{"signals", map[string]float64{SignalKills: 2}}, {"signals-backoff", nil}}},
		{name: "a launcher line of no kill", signal: SignalKills, reason: "line 3 of " + launcherFile,
			before: func(b *windowBuilder) {
				b.window.Launcher = append(b.window.Launcher, LauncherLine{Time: clock(10, 0), Pod: "legion-acme-acme-1",
					Text: "launcher: memory guard: started act_percent=85 act_percent=90 floor_percent=10 limit=8589934592"})
			},
			refused: []refusal{{"signals", map[string]float64{SignalKills: 2}}, {"signals-backoff", nil}}},
		{name: "a queue line", signal: SignalQueue, reason: "line 1 of the merge queue of " + builtRepository,
			after: func(w *Window) {
				w.Queue = map[string][]json.RawMessage{builtRepository: {json.RawMessage("5")}}
				w.Signals[SignalQueue] = whole
			},
			refused: []refusal{{"signals", map[string]float64{SignalQueue: 1}}}},
		{name: "a settings event", signal: SignalApprovals, reason: settingsFile,
			after:   func(w *Window) { w.Settings = append(slices.Clone(w.Settings), json.RawMessage("5")) },
			refused: []refusal{{"signals", map[string]float64{SignalApprovals: 1}}}},
		{name: "an ask event", signal: SignalApprovals, reason: "the ask.opened event of ACME-1", from: clock(9, 20),
			before: func(b *windowBuilder) {
				b.file(clock(8, 30), "ACME-1", filing{Title: "Agree the shelf names with the warehouse", Status: "backlog", Rank: "c1"})
				b.event(clock(9, 20), "ACME-1", "ask.opened", builtPerson, map[string]any{"id": "ask-1", "issue_key": "ACME-1",
					"author": builtPerson, "kind": record.AskQuestion, "state": "open", "asked_of": 5})
			},
			refused: []refusal{{"signals", map[string]float64{SignalApprovals: 1}}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			b := killsBuilder(t, clock(9, 40), clock(9, 50))
			b.window.Signals[SignalApprovals] = whole
			if row.before != nil {
				row.before(b)
			}
			w := b.build()
			if row.after != nil {
				row.after(&w)
			}
			dsn := replayDSN(t)
			var snapshots []signals.Snapshot
			out := t.TempDir()
			if _, err := Run(context.Background(), RunConfig{Window: w, Rule: replayedRule(t, "signals"), Seed: 1, Slowdown: 1, PGDSN: dsn, Out: out,
				onSnapshot: func(s signals.Snapshot) { snapshots = append(snapshots, s) }}); err != nil {
				t.Fatalf("replay under signals with no limit: %v, want the run to go on with %s unrecorded", err, row.signal)
			}
			var ran struct {
				Unreadable map[string]string `json:"unreadable"`
			}
			if err := readJSON(filepath.Join(out, runFile), &ran); err != nil {
				t.Fatal(err)
			}
			if reason, named := ran.Unreadable[row.signal]; len(ran.Unreadable) != 1 || !named || !strings.Contains(reason, row.reason) {
				t.Errorf("run.json names %v under unreadable, want %s alone, with a refusal that names %q", ran.Unreadable, row.signal, row.reason)
			}
			from := 0
			for _, s := range snapshots {
				reading := s.Readings[row.signal]
				switch {
				case !s.At.Before(row.from):
					from++
					if reading.Value.Recorded || reading.Limit != nil {
						t.Errorf("the pass at %s read %s %+v, want it unrecorded with no limit", stamp(s.At), row.signal, reading)
					}
				case !reading.Value.Recorded:
					t.Errorf("the pass at %s read %s unrecorded, before the event the run cannot read", stamp(s.At), row.signal)
				}
				if row.signal != SignalKills && !s.Readings[SignalKills].Value.Recorded {
					t.Errorf("the pass at %s read the kills unrecorded, want them recorded: their line reads", stamp(s.At))
				}
			}
			if from == 0 || from == len(snapshots) && !row.from.IsZero() {
				t.Errorf("the run's passes read the signals at %d moments, %d of them from %s on: want some, and some before that where the input comes later",
					len(snapshots), from, stamp(row.from))
			}
			for _, r := range row.refused {
				_, err := Run(context.Background(), RunConfig{Window: w, Rule: replayedRule(t, r.rule), Seed: 1, Slowdown: 1, PGDSN: dsn, Out: t.TempDir(),
					Limits: r.limits})
				if err == nil || !strings.Contains(err.Error(), row.reason) {
					t.Errorf("replay under %s with the limits %v: %v, want it refused for %q", r.rule, r.limits, err, row.reason)
				}
			}
		})
	}
}
