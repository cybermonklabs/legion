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
// so each window gets its last-minute line (I6). A try in one window's last minute marks that
// window alone; a later reading whose reset of that window drifted a second keeps its mark, so a
// drifted header asks for no second pass; a reset that has passed is forgotten. The reading's own
// answer's reset is held beside the windows, idle or not, as the reading took it at main, so a
// counter no window holds (a client with no Counter, an idle installation) keeps main's schedule;
// where it lies within ResetDrift of a window's reset, the two are one reset.
func TestResetsKeepEveryWindowsLastMinute(t *testing.T) {
	start := time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC)
	x, y := start.Add(15*time.Minute), start.Add(20*time.Minute)
	windows := []githubrate.Bucket{{Used: 5076, Limit: 15000, Reset: x}, {Used: 803, Limit: 15000, Reset: y}}

	var resets githubrate.Resets
	wantUntried(t, &resets, start, "the zero value")
	resets.Read(windows, x, start)
	wantUntried(t, &resets, start, "a reading of two windows", x, y)
	if resets.InLastMinute(start) || resets.UntriedInLastMinute(start) {
		t.Fatalf("a reading 15 minutes before either reset is in a last minute")
	}

	inX := x.Add(-githubrate.BeforeReset)
	if !resets.UntriedInLastMinute(inX) {
		t.Fatalf("at %s, X's last minute, no untried reset is in its last minute", inX.Format(time.TimeOnly))
	}
	resets.Read(windows, x, inX)
	if !resets.InLastMinute(inX) {
		t.Fatalf("a reading at %s is not in X's last minute", inX.Format(time.TimeOnly))
	}
	if resets.UntriedInLastMinute(inX) {
		t.Fatalf("X, read in its last minute at %s, is still untried there", inX.Format(time.TimeOnly))
	}
	// X's header drifts later; a reading after X's last-minute pass, outside the drifted reset's
	// last minute, keeps X tried, so the drift asks for no second last-minute pass.
	drift := x.Add(30 * time.Second)
	resets.Read([]githubrate.Bucket{{Used: 5100, Limit: 15000, Reset: drift}, windows[1]}, drift, x.Add(-40*time.Second))
	wantUntried(t, &resets, x.Add(-40*time.Second), "X's reset drifted 30 s after its last-minute read", y)

	// After X's reset, X is forgotten.
	wantUntried(t, &resets, drift.Add(time.Second), "after X's reset", y)
	inY := y.Add(-githubrate.BeforeReset)
	resets.Tried(inY)
	wantUntried(t, &resets, inY, "Y tried in its last minute by a line that read nothing")
	if !resets.InLastMinute(inY) {
		t.Fatalf("a line at %s is not in Y's last minute", inY.Format(time.TimeOnly))
	}

	// With no window (a client with no Counter, or an idle counter), the reading's own reset is
	// the one held.
	var own githubrate.Resets
	own.Read(nil, x, start)
	wantUntried(t, &own, start, "no window and the reading's own reset", x)

	// The reading's own reset within ResetDrift of a window's is that window's: one reset.
	var near githubrate.Resets
	near.Read([]githubrate.Bucket{{Used: 803, Limit: 15000, Reset: y}}, y.Add(-time.Minute), start)
	wantUntried(t, &near, start, "the reading's own reset within ResetDrift of Y's", y)

	// The reading's own reset further than ResetDrift from every window's is held beside them.
	var apart githubrate.Resets
	apart.Read([]githubrate.Bucket{{Used: 803, Limit: 15000, Reset: y}}, x.Add(-time.Minute), start)
	wantUntried(t, &apart, start, "the reading's own reset apart from Y's", x.Add(-time.Minute), y)
}
