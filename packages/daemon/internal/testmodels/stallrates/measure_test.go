package stallrates

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func instantOf(t *testing.T, text string) instant {
	t.Helper()
	var i instant
	if err := json.Unmarshal([]byte(`"`+text+`"`), &i); err != nil {
		t.Fatal(err)
	}
	return i
}

func TestStallRatesRefuseAChangedNumber(t *testing.T) {
	t.Parallel()
	err := compare(object{{key: "main_pushes", value: 603.0}}, object{{key: "main_pushes", value: 604.0}}, "")
	if err == nil || !regexp.MustCompile(`main_pushes.*expected 603.*got 604`).MatchString(err.Error()) {
		t.Fatalf("a changed number gave %v, want a refusal naming main_pushes, 603 and 604", err)
	}
}

func TestStallRatesEmptyPopulationIsUnknown(t *testing.T) {
	t.Parallel()
	if _, err := distribution(nil, true); err == nil || !strings.Contains(err.Error(), "UNKNOWN") {
		t.Fatalf("an empty population gave %v, want UNKNOWN", err)
	}
}

func TestStallRatesNonMainMergeIsNoMainPush(t *testing.T) {
	t.Parallel()
	mergedPRs := []merged{
		{Number: 1, MergedAt: instantOf(t, "2026-11-22T11:29:26Z")},
		{Number: 2, MergedAt: instantOf(t, "2026-11-22T12:29:26Z")},
	}
	histories := []history{
		{Number: 1, BaseRefName: "main"},
		{Number: 2, BaseRefName: "main", Events: []event{{Typename: "BaseRefChangedEvent",
			CreatedAt: instantOf(t, "2026-11-23T10:29:26Z"), PreviousRefName: "stack", CurrentRefName: "main"}}},
	}
	pushes, err := mainPushTimes(mergedPRs, histories)
	if err != nil {
		t.Fatal(err)
	}
	if want := []float64{windowStart + 3600}; !slices.Equal(pushes, want) {
		t.Fatalf("main pushes %v, want %v: #2 merged into stack before its base changed to main", pushes, want)
	}
}

func TestStallRatesClosedBeforeWindowNeedsNoOldBase(t *testing.T) {
	t.Parallel()
	pr := history{Number: 3, CreatedAt: instantOf(t, "2026-11-20T10:29:26Z"),
		Events: []event{{Typename: "ClosedEvent", CreatedAt: instantOf(t, "2026-11-21T10:29:26Z")}}}
	spans, err := mainIntervals(pr)
	if err != nil || len(spans) != 0 {
		t.Fatalf("a pull request closed before the window gave %v, %v; want no interval and no error", spans, err)
	}
}

func TestStallRatesBaseChangeAndReopenChangeConcurrency(t *testing.T) {
	t.Parallel()
	// One PR leaves main while open, returns while closed, then reopens. The current base and
	// final closedAt alone would falsely count the whole interval on main.
	pr := history{Number: 1, CreatedAt: instantOf(t, "2026-11-22T10:29:26Z"), BaseRefName: "main", Events: []event{
		{Typename: "BaseRefChangedEvent", CreatedAt: instantOf(t, "2026-11-22T11:29:26Z"), PreviousRefName: "main", CurrentRefName: "other"},
		{Typename: "ClosedEvent", CreatedAt: instantOf(t, "2026-11-22T12:29:26Z")},
		{Typename: "BaseRefChangedEvent", CreatedAt: instantOf(t, "2026-11-22T13:29:26Z"), PreviousRefName: "other", CurrentRefName: "main"},
		{Typename: "ReopenedEvent", CreatedAt: instantOf(t, "2026-11-22T14:29:26Z")},
		{Typename: "MergedEvent", CreatedAt: instantOf(t, "2026-11-22T15:29:26Z")},
	}}
	spans, err := mainIntervals(pr)
	if err != nil {
		t.Fatal(err)
	}
	want := []span{{windowStart, windowStart + 3600}, {windowStart + 14400, windowStart + 18000}}
	if !slices.Equal(spans, want) {
		t.Fatalf("intervals on main %v, want %v", spans, want)
	}
	pr.Events = nil
	if broken, err := mainIntervals(pr); err != nil || slices.Equal(broken, spans) {
		t.Fatalf("with no events the intervals are %v, %v; want them to differ from %v", broken, err, spans)
	}
}

// A pull request's history can skip a base: a change from main can follow a change to another
// branch with no change to main between them. Only the window's part of the history decides the
// intervals, so such a gap after the window refuses nothing, and one inside it is UNKNOWN.
func TestStallRatesAGapInTheBaseHistoryAfterTheWindowIsNoUnknown(t *testing.T) {
	t.Parallel()
	pr := history{Number: 5603, CreatedAt: instantOf(t, "2026-11-26T00:54:29Z"), BaseRefName: "legion/INFRA-8576", Events: []event{
		{Typename: "BaseRefChangedEvent", CreatedAt: instantOf(t, "2026-12-01T22:08:24Z"), PreviousRefName: "legion/INFRA-3199", CurrentRefName: "legion/INFRA-7203"},
		{Typename: "BaseRefChangedEvent", CreatedAt: instantOf(t, "2026-12-09T06:27:11Z"), PreviousRefName: "main", CurrentRefName: "legion/INFRA-8576"},
	}}
	if spans, err := mainIntervals(pr); err != nil || len(spans) != 0 {
		t.Fatalf("a pull request on another base through the window gave %v, %v; want no interval and no error", spans, err)
	}
	pr.Events[0].CreatedAt = instantOf(t, "2026-11-27T22:08:24Z")
	pr.Events[1].CreatedAt = instantOf(t, "2026-11-28T06:27:11Z")
	if _, err := mainIntervals(pr); err == nil || !strings.Contains(err.Error(), "discontinuous base history") {
		t.Fatalf("a gap inside the window gave %v; want the history refused", err)
	}
}

// GitHub retargets a pull request whose base branch is deleted and records that as an
// AutomaticBaseChangeSucceededEvent, not a BaseRefChangedEvent: its old base is the base the pull
// request stood on before it, whatever the base is now.
func TestStallRatesAnAutomaticRetargetIsABaseChange(t *testing.T) {
	t.Parallel()
	pr := history{Number: 6098, CreatedAt: instantOf(t, "2026-11-28T19:20:11Z"), BaseRefName: "main", Events: []event{
		{Typename: "AutomaticBaseChangeSucceededEvent", CreatedAt: instantOf(t, "2026-11-30T22:25:09Z"), OldBase: "legion/INFRA-6371", NewBase: "main"},
	}}
	if spans, err := mainIntervals(pr); err != nil || len(spans) != 0 {
		t.Fatalf("a pull request retargeted to main after the window gave %v, %v; want no interval on main and no error", spans, err)
	}
	pushes, err := mainPushTimes([]merged{{Number: 6098, MergedAt: instantOf(t, "2026-11-29T09:00:00Z")}}, []history{pr})
	if err != nil || len(pushes) != 0 {
		t.Fatalf("a merge into the base GitHub later retargeted from gave main pushes %v, %v; want none", pushes, err)
	}
}

func TestStallRatesHalfOpenWindowExcludesItsEnd(t *testing.T) {
	t.Parallel()
	if inWindow(instantOf(t, endText).at) {
		t.Errorf("the window holds its end %s", endText)
	}
	if !inWindow(instantOf(t, startText).at) {
		t.Errorf("the window does not hold its start %s", startText)
	}
}
