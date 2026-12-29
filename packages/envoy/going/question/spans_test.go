package question

import (
	"strings"
	"testing"
	"time"
)

func spansOf(t *testing.T, words string) map[string]span {
	t.Helper()
	a := newAnswer(&fakeRun{}, Request{Words: words, Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)})
	return a.spans()
}

func TestTheSpansHoldADayAWeekAMonthAYearAndASpanOfTwoDays(t *testing.T) {
	for _, c := range []struct {
		words, id, since, before string
	}{
		{"what was closed on 20 October", "on_2026-10-20", "2026-10-20", "2026-10-21"},
		{"what was closed before 20 October", "before_2026-10-20", "2006-10-20", "2026-10-20"},
		{"what was closed since 20 October", "since_2026-10-20", "2026-10-20", "2026-11-19"},
		{"what was made 1-14 November", "from_2026-11-01_to_2026-11-14", "2026-11-01", "2026-11-15"},
		{"what was made 1 to 14 November", "from_2026-11-01_to_2026-11-14", "2026-11-01", "2026-11-15"},
		{"what was made November 1-14", "from_2026-11-01_to_2026-11-14", "2026-11-01", "2026-11-15"},
		{"what was closed yesterday", "yesterday", "2026-11-17", "2026-11-18"},
		{"what was closed last week", "last_week", "2026-11-09", "2026-11-16"},
		{"what was closed yesterday", "yesterday", "2026-11-17", "2026-11-18"},
		{"what was closed today", "today", "2026-11-18", "2026-11-19"},
		{"what was made last year", "last_year", "2025-01-01", "2026-01-01"},
		{"what was made this month", "this_month", "2026-11-01", "2026-11-19"},
		{"what was made last month", "last_month", "2026-10-01", "2026-11-01"},
		{"what was made in October", "2026-10", "2026-10-01", "2026-11-01"},
	} {
		found, held := spansOf(t, c.words)[c.id]
		if !held {
			t.Errorf("%q gives no span %q", c.words, c.id)
			continue
		}
		if got := found.since.Format(time.DateOnly); got != c.since {
			t.Errorf("%q: the span %q starts %s, want %s", c.words, c.id, got, c.since)
		}
		if got := found.before.Format(time.DateOnly); got != c.before {
			t.Errorf("%q: the span %q ends before %s, want %s", c.words, c.id, got, c.before)
		}
	}
}

func TestATimeTheAnswerCouldNotHoldTheItemsToIsSaid(t *testing.T) {
	run := opsRun(931, "Dispatch read 800 issues of OPS.")
	a := newAnswer(run, Request{Words: "which issues were made in the last quarter", Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)})
	a.shapeListing(decisions{pickShape: {Choice: shapeList}, pickStatus: {Choice: "any"}, pickAssignee: {Choice: "any"},
		pickLabel: {Choice: "any"}, pickWhen: {Choice: "created"}, pickSpan: {Choice: "none"}, pickGroup: {Choice: "none"}}, false, "OPS", "")
	facts := strings.Join(a.facts, "\n")
	if !strings.Contains(facts, "The question names a time") || !strings.Contains(facts, "never say that Dispatch holds nothing") {
		t.Errorf("a time the answer could not read is not said:\n%s", facts)
	}
	plain := newAnswer(run, Request{Words: "which issues of OPS are open", Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)})
	plain.shapeListing(decisions{pickShape: {Choice: shapeList}, pickStatus: {Choice: "open"}, pickAssignee: {Choice: "any"},
		pickLabel: {Choice: "any"}, pickWhen: {Choice: "created"}, pickSpan: {Choice: "none"}, pickGroup: {Choice: "none"}}, false, "OPS", "")
	if said := strings.Join(plain.facts, "\n"); strings.Contains(said, "names a time") {
		t.Errorf("a question that names no time is told it does:\n%s", said)
	}
}
