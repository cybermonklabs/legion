package githubrate_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
)

// wantUntried requires resets' untried resets at now to be want, in any order.
func wantUntried(t *testing.T, resets *githubrate.Resets, now time.Time, what string, want ...time.Time) {
	t.Helper()
	got := resets.Untried(now)
	slices.SortFunc(got, time.Time.Compare)
	slices.SortFunc(want, time.Time.Compare)
	if !slices.EqualFunc(got, want, time.Time.Equal) {
		t.Fatalf("%s: untried resets at %s = %v, want %v", what, now.Format(time.TimeOnly), got, want)
	}
}

// A reading keeps the reset of every live window of a counter, each with its own last-minute try,
// so each window gets its last-minute line. A try in one window's last minute marks that window
// alone; a later reading whose reset of that window drifted 30 s keeps its mark, so a drifted
// header asks for no second pass; a reset that has passed is answered by none. The reading's own
// answer's reset is held beside the windows, idle or not, so a counter no window holds (a client
// with no Counter, an idle installation) keeps its reading's reset; where it lies within
// ResetDrift of a window's reset, the two are one reset.
func TestResetsKeepEveryWindowsLastMinute(t *testing.T) {
	start := time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC)
	x, y := start.Add(15*time.Minute), start.Add(21*time.Minute)
	now := start
	counter := githubrate.NewCounterWithClock(func() time.Time { return now })
	observe := func(used int, reset time.Time) {
		t.Helper()
		if _, err := counter.Observe("77", githubrate.Core, githubrate.Bucket{Used: used, Limit: 15000, Reset: reset}); err != nil {
			t.Fatal(err)
		}
	}
	observe(5076, x)
	observe(803, y)

	var resets githubrate.Resets
	wantUntried(t, &resets, start, "the zero value")
	resets.Read(snapshotWindows(counter, "77", githubrate.Core), x, start)
	wantUntried(t, &resets, start, "a reading of two windows", x, y)
	if resets.InLastMinute(start) || resets.UntriedInLastMinute(start) {
		t.Fatalf("a reading 15 minutes before either reset is in a last minute")
	}

	inX := x.Add(-githubrate.BeforeReset)
	if !resets.UntriedInLastMinute(inX) {
		t.Fatalf("at %s, X's last minute, no untried reset is in its last minute", inX.Format(time.TimeOnly))
	}
	now = inX
	resets.Read(snapshotWindows(counter, "77", githubrate.Core), x, inX)
	if !resets.InLastMinute(inX) {
		t.Fatalf("a reading at %s is not in X's last minute", inX.Format(time.TimeOnly))
	}
	if resets.UntriedInLastMinute(inX) {
		t.Fatalf("X, read in its last minute at %s, is still untried there", inX.Format(time.TimeOnly))
	}
	// X's header drifts later; a reading after X's last-minute pass, outside the drifted reset's
	// last minute, keeps X tried, so the drift asks for no second last-minute pass.
	drift := x.Add(30 * time.Second)
	now = x.Add(-40 * time.Second)
	observe(5100, drift)
	resets.Read(snapshotWindows(counter, "77", githubrate.Core), drift, now)
	wantUntried(t, &resets, now, "X's reset drifted 30 s after its last-minute read", y)

	// A drifted reset that carries no window identity (a reading's own header, a client with no
	// Counter) keeps the mark of the held reset within ResetDrift of it, so it too asks for no second
	// last-minute pass.
	var plain githubrate.Resets
	plain.Read([]githubrate.Window{{Used: 5076, Limit: 15000, Reset: x}, {Used: 803, Limit: 15000, Reset: y}}, x, inX)
	plain.Read([]githubrate.Window{{Used: 5100, Limit: 15000, Reset: drift}, {Used: 803, Limit: 15000, Reset: y}}, drift, now)
	wantUntried(t, &plain, now, "a reset with no identity drifted 30 s after its last-minute read", y)

	// After X's reset, Untried answers Y alone.
	wantUntried(t, &resets, drift.Add(time.Second), "after X's reset", y)
	inY := y.Add(-githubrate.BeforeReset)
	resets.Tried(inY)
	wantUntried(t, &resets, inY, "Y tried in its last minute by a line that read nothing")
	if !resets.InLastMinute(inY) {
		t.Fatalf("a line at %s is not in Y's last minute", inY.Format(time.TimeOnly))
	}

	// A zero own reset is a line that did not read the counter: the resets held stay, each marked
	// tried where the line is in its last minute.
	var unread githubrate.Resets
	unread.Read([]githubrate.Window{{Used: 803, Limit: 15000, Reset: y}}, y, start)
	unread.Read(nil, time.Time{}, inY)
	if !unread.InLastMinute(inY) {
		t.Fatalf("a line that read nothing dropped the resets held")
	}
	wantUntried(t, &unread, inY, "Y, marked tried by a line in its last minute that read nothing")

	// With no window (a client with no Counter, or an idle counter), the reading's own reset is
	// the one held.
	var own githubrate.Resets
	own.Read(nil, x, start)
	wantUntried(t, &own, start, "no window and the reading's own reset", x)

	// The reading's own reset within ResetDrift of a window's is that window's: one reset.
	var near githubrate.Resets
	near.Read([]githubrate.Window{{Used: 803, Limit: 15000, Reset: y}}, y.Add(-time.Minute), start)
	wantUntried(t, &near, start, "the reading's own reset within ResetDrift of Y's", y)

	// The reading's own reset further than ResetDrift from every window's is held beside them.
	var apart githubrate.Resets
	apart.Read([]githubrate.Window{{Used: 803, Limit: 15000, Reset: y}}, x.Add(-time.Minute), start)
	wantUntried(t, &apart, start, "the reading's own reset apart from Y's", x.Add(-time.Minute), y)

	// An untried reset is answered by none once it passes.
	var expiring githubrate.Resets
	expiring.Read([]githubrate.Window{{Used: 803, Limit: 15000, Reset: y}}, y, start)
	wantUntried(t, &expiring, y.Add(-time.Second), "Y before its reset", y)
	wantUntried(t, &expiring, y, "Y at its reset")
	if expiring.UntriedInLastMinute(y.Add(time.Second)) {
		t.Fatalf("a reset that has passed holds an untried last minute")
	}
}

// A window that opens after another has reset is a window of its own for the schedule too: it takes
// no last-minute mark from the reset that passed, however near the two resets lie. Core X resets at
// +20m and was read in its last minute; after X has reset, the process meets window Z, resetting at
// +24m, 4 minutes from X. Z is untried until a line is written in its own last minute.
func TestAWindowAfterAnotherResetTakesNoMarkFromIt(t *testing.T) {
	start := time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC)
	x, z := start.Add(20*time.Minute), start.Add(24*time.Minute)
	var resets githubrate.Resets
	inX := x.Add(-githubrate.BeforeReset)
	resets.Read([]githubrate.Window{{Used: 9000, Limit: 15000, Reset: x}}, x, inX)
	wantUntried(t, &resets, inX, "X read in its last minute")

	after := start.Add(21*time.Minute + 15*time.Second)
	resets.Read([]githubrate.Window{{Used: 3, Limit: 15000, Reset: z}}, z, after)
	wantUntried(t, &resets, after, "Z, met after X reset", z)
	if !resets.UntriedInLastMinute(z.Add(-githubrate.BeforeReset)) {
		t.Fatalf("Z's last minute holds no untried reset, so Z gets no last-minute line")
	}
}

// A Counter's window keeps its last-minute mark by which window it is, not by how near its reset
// lies to another's: window X, first reset +15m, drifts to +19m and is read in its last minute; then
// window Y opens at +21m, more than ResetDrift from X's first reset though 2 minutes from X's
// latest. Y is untried, and keeps its own last minute.
func TestADriftedWindowGivesNoMarkToTheNextWindow(t *testing.T) {
	start := time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC)
	now := start
	counter := githubrate.NewCounterWithClock(func() time.Time { return now })
	observe := func(used int, reset time.Time) {
		t.Helper()
		if _, err := counter.Observe("77", githubrate.Core, githubrate.Bucket{Used: used, Limit: 15000, Reset: reset}); err != nil {
			t.Fatal(err)
		}
	}
	observe(10, start.Add(15*time.Minute))
	observe(11, start.Add(19*time.Minute))
	x := start.Add(19 * time.Minute)
	var resets githubrate.Resets
	now = x.Add(-githubrate.BeforeReset)
	resets.Read(snapshotWindows(counter, "77", githubrate.Core), x, now)
	wantUntried(t, &resets, now, "X read in its last minute")

	y := start.Add(21 * time.Minute)
	now = x.Add(-30 * time.Second)
	observe(3, y)
	resets.Read(snapshotWindows(counter, "77", githubrate.Core), y, now)
	wantUntried(t, &resets, now, "Y, a window of its own 2 minutes after drifted X", y)
}

// A Counter's window keeps its last-minute mark when its latest reset moves past the reset the
// schedule held, and that held reset passes before the next reading: window X, reset x, is read in
// its last minute; a call then names x+2m, which the Counter takes into X; at x+30s, past x, the
// schedule's Untried and the next Read keep X tried, so X asks for no second last-minute pass.
func TestAWindowKeepsItsMarkWhenItsHeldResetPasses(t *testing.T) {
	start := time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC)
	x := start.Add(20 * time.Minute)
	now := start
	counter := githubrate.NewCounterWithClock(func() time.Time { return now })
	if _, err := counter.Observe("77", githubrate.Core, githubrate.Bucket{Used: 10, Limit: 15000, Reset: x}); err != nil {
		t.Fatal(err)
	}
	var resets githubrate.Resets
	now = x.Add(-githubrate.BeforeReset)
	resets.Read(snapshotWindows(counter, "77", githubrate.Core), x, now)
	wantUntried(t, &resets, now, "X read in its last minute")

	now = x.Add(-30 * time.Second)
	if _, err := counter.Observe("77", githubrate.Core, githubrate.Bucket{Used: 11, Limit: 15000, Reset: x.Add(2 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	now = x.Add(30 * time.Second)
	wantUntried(t, &resets, now, "X's held reset passed, before the next reading")
	resets.Read(snapshotWindows(counter, "77", githubrate.Core), x.Add(2*time.Minute), now)
	wantUntried(t, &resets, now, "X, whose reset moved to x+2m, read again at x+30s")
}

// A reading whose own probe failed still takes every window its counter holds, beside the resets
// held before: a line that read X, then an ordinary call that opened Y, then a line whose probe of
// the counter failed. Y keeps its last-minute pass, and X its own; neither is dropped by the one
// failed probe. A failed line in X's last minute marks X tried, and leaves Y untried.
func TestAFailedProbeKeepsEveryWindowTheCounterHolds(t *testing.T) {
	start := time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC)
	x, y := start.Add(15*time.Minute), start.Add(22*time.Minute)
	now := start
	counter := githubrate.NewCounterWithClock(func() time.Time { return now })
	if _, err := counter.Observe("77", githubrate.GraphQL, githubrate.Bucket{Used: 10, Limit: 5000, Reset: x}); err != nil {
		t.Fatal(err)
	}
	var resets githubrate.Resets
	resets.Read(snapshotWindows(counter, "77", githubrate.GraphQL), x, start)
	wantUntried(t, &resets, start, "the line that read X", x)

	// An ordinary query opens Y; the next line's probe of the counter fails.
	now = start.Add(5 * time.Minute)
	if _, err := counter.Observe("77", githubrate.GraphQL, githubrate.Bucket{Used: 40, Limit: 5000, Reset: y}); err != nil {
		t.Fatal(err)
	}
	resets.Read(snapshotWindows(counter, "77", githubrate.GraphQL), time.Time{}, now)
	wantUntried(t, &resets, now, "a failed probe after Y opened", x, y)

	inX := x.Add(-githubrate.BeforeReset)
	now = inX
	resets.Read(snapshotWindows(counter, "77", githubrate.GraphQL), time.Time{}, inX)
	wantUntried(t, &resets, inX, "a failed probe in X's last minute", y)

	// With no window the counter holds, a failed probe keeps the resets held before.
	var bare githubrate.Resets
	bare.Read(nil, y, start)
	bare.Read(nil, time.Time{}, start.Add(time.Minute))
	wantUntried(t, &bare, start.Add(time.Minute), "a failed probe with no window", y)
}
