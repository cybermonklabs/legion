package main

import (
	"strings"
	"testing"
	"time"
)

// Each of R10's population rules below, and each record the check cannot read a population from,
// gives a line of its own in the report of a record built in memory (goalBuild). A case names the
// lines its rule gives and the lines it must not give, so a checker without the rule fails it:
//   - a pull request ready at the window's start only through a group recorded before the window
//     is in the population and ready at the start;
//   - its first ready record is the first record that makes it ready, not its first record;
//   - an hourly reading counts only the top-ranked pull requests ready and not merged at that hour,
//     and the readings run through the one at the window's end;
//   - a staging in flight at a time makes its members ready then, at the start and at a reading;
//   - the top-ranked 10% rounds up;
//   - two ranks mergewindow.CompareRank leaves equal are ordered by board rank, then project;
//   - newly ready counts a first ready record inside the window only;
//   - the floor scales the week before's merges a day to --days;
//   - the week before's merges not read, a ready pull request with no ready record from its
//     creation or with no GitHub facts, a staging with members and no start, no group at or before
//     the start and no group runs are each UNKNOWN.
func TestGoalPopulationRulesEachGiveTheirOwnLine(t *testing.T) {
	t.Parallel()
	const h, m = time.Hour, time.Minute
	end := goalAt(7 * 24 * h)
	for _, tc := range []struct {
		name         string
		build        func() *goalRecord
		want, absent []string
	}{
		{"ready at the start only through a group recorded before the window", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-2*h), goalNotMerged).group("before", goalAt(-h), goalIn(1)).group("after", goalAt(h)).record()
		}, []string{"2026-12-16T05:00:00Z: 1 ready pull requests", "ready and not merged: 1 at the start, 0 at the end"}, nil},
		{"the first ready record is the first that makes it ready", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).
				group("checks", goalAt(30*m), goalOut(1, "check_not_passed")).group("ready", goalAt(h), goalIn(1)).record()
		}, []string{"top-ranked 10%: 1 of 1 ready pull requests; median wait 1h0m0s"}, nil},
		{"an hourly reading counts only those ready at that hour", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalAt(72*h)).
				group("ready", goalAt(-30*m), goalIn(1)).group("dropped", goalAt(90*m), goalOut(1, "check_not_passed")).record()
		}, []string{"oldest wait of the top-ranked 10% at the hourly readings: 1h30m0s, #1 at 2026-12-09T06:00:00Z"}, []string{"FAIL: at the hourly reading"}},
		{"the hourly readings run through the one at the window's end", func() *goalRecord {
			return newGoalBuild().pr(1, 1, end.Add(-5*h), goalNotMerged).group("late", end.Add(-270*m), goalIn(1)).record()
		}, []string{"FAIL: at the hourly reading of 2026-12-16T05:00:00Z #1 has waited 4h30m0s, over 4h, the oldest of the top-ranked 10% ready and not merged (1 of 169 readings over 4h)"}, nil},
		{"a staging in flight at the start makes its members ready", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalAt(3*h)).staging("s", goalAt(-30*m), goalAt(5*h), 1).record()
		}, []string{"1 ready pull requests", "ready and not merged: 1 at the start, 0 at the end", "hourly readings: 2h30m0s, #1 at 2026-12-09T07:00:00Z"}, nil},
		{"a staging in flight at an hourly reading makes its members ready then", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalAt(6*h)).
				group("ready", goalWeekStart, goalIn(1)).group("dropped", goalAt(30*m)).staging("s", goalAt(45*m), goalAt(6*h), 1).record()
		}, []string{"FAIL: at the hourly reading of 2026-12-09T10:00:00Z #1 has waited 5h0m0s, over 4h"}, nil},
		{"the top-ranked 10% rounds up", func() *goalRecord {
			b := newGoalBuild()
			var rows []goalRow
			for n := 1; n <= 11; n++ {
				b.pr(n, 2, goalAt(-h), goalAt(2*h))
				rows = append(rows, goalIn(n))
			}
			return b.group("ready", goalAt(h), rows...).record()
		}, []string{"top-ranked 10%: 2 of 11 ready pull requests"}, nil},
		{"ranks CompareRank leaves equal go by board rank", func() *goalRecord {
			one := 1
			return newGoalBuild().pr(1, 1, goalAt(-h), goalAt(h)).pr(2, 1, goalAt(-h), goalAt(3*h)).
				ranked(1, goalRank{Known: true, HasIssue: true, IssueKey: "BETA-1", Project: "BETA", ResolvedPriority: &one, BoardRank: "b9"}).
				ranked(2, goalRank{Known: true, HasIssue: true, IssueKey: "ACME-2", Project: "ACME", ResolvedPriority: &one, BoardRank: "a0"}).
				group("ready", goalWeekStart, goalIn(1), goalIn(2)).record()
		}, []string{"top-ranked 10%: 1 of 2 ready pull requests; median wait 3h0m0s"}, nil},
		{"ranks CompareRank leaves equal at one board rank go by project", func() *goalRecord {
			one := 1
			return newGoalBuild().pr(1, 1, goalAt(-h), goalAt(h)).pr(2, 1, goalAt(-h), goalAt(3*h)).
				ranked(1, goalRank{Known: true, HasIssue: true, IssueKey: "BETA-1", Project: "BETA", ResolvedPriority: &one, BoardRank: "a0"}).
				ranked(2, goalRank{Known: true, HasIssue: true, IssueKey: "ACME-2", Project: "ACME", ResolvedPriority: &one, BoardRank: "a0"}).
				group("ready", goalWeekStart, goalIn(1), goalIn(2)).record()
		}, []string{"top-ranked 10%: 1 of 2 ready pull requests; median wait 3h0m0s"}, nil},
		{"newly ready counts a first ready record inside the window only", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-2*h), goalAt(30*m)).pr(2, 2, goalAt(-h), goalAt(2*h)).
				group("before", goalAt(-h), goalIn(1)).group("ready", goalAt(h), goalIn(2)).record()
		}, []string{"newly ready a day: 0.14"}, nil},
		{"the floor scales the week before to --days", func() *goalRecord {
			b := newGoalBuild().pr(1, 1, goalAt(-h), goalAt(30*m)).pr(2, 2, goalAt(-h), goalAt(30*m)).pr(3, 3, goalAt(-h), goalNotMerged).
				group("ready", goalAt(10*m), goalIn(1), goalIn(2), goalIn(3)).group("dropped", goalAt(2*h), goalOut(3, "check_not_passed"))
			b.r.Days, b.r.MergedBefore = 1, []int{90, 91, 92, 93, 94, 95, 96}
			return b.record()
		}, []string{"merges a day: 2.00; the week before's: 1.00; newly ready a day: 3.00"}, []string{"FAIL: merges a day"}},
		{"a week before with no merges leaves newly ready a day as the floor", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).pr(2, 2, goalAt(-h), goalNotMerged).
				group("ready", goalAt(h), goalIn(1), goalIn(2)).group("dropped", goalAt(3*h), goalOut(2, "check_not_passed")).record()
		}, []string{
			"merges a day: 0.14; the week before's: 0.00; newly ready a day: 0.29; the floor: 0.29, the window's newly ready a day, since the week before had no merges",
			"FAIL: merges a day 0.14 fall below the floor 0.29, the window's newly ready a day, since the week before had no merges",
		}, nil},
		{"a week before with no merges and merges a day at newly ready a day", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).group("ready", goalAt(h), goalIn(1)).record()
		}, []string{"merges a day: 0.14; the week before's: 0.00; newly ready a day: 0.14; the floor: 0.14"}, []string{"FAIL: merges a day"}},
		{"the week before's merges not read", func() *goalRecord {
			b := newGoalBuild()
			b.r.MergedBefore = nil
			return b.record()
		}, []string{"UNKNOWN: the week before's merged pull requests were not read"}, nil},
		{"a ready pull request with no ready record from its creation", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(2*h), goalNotMerged).group("early", goalAt(h), goalIn(1)).record()
		}, []string{"UNKNOWN: #1 has no ready record from its creation"}, nil},
		{"a ready pull request with no GitHub facts", func() *goalRecord {
			return newGoalBuild().group("ready", goalAt(h), goalIn(9)).record()
		}, []string{"UNKNOWN: #9 is ready in the window and has no GitHub facts"}, nil},
		{"a staging with members and no start", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalNotMerged).staging("unstarted", time.Time{}, time.Time{}, 1).record()
		}, []string{"UNKNOWN: staging unstarted has members and no start time"}, nil},
		{"no group at or before the start", func() *goalRecord {
			b := newGoalBuild()
			b.r.Groups = nil
			return b.group("late", goalAt(h)).record()
		}, []string{"UNKNOWN: no recorded group at or before the window's start 2026-12-09T05:00:00Z"}, nil},
		{"no group runs", func() *goalRecord {
			b := newGoalBuild()
			b.r.Runs = nil
			return b.record()
		}, []string{"UNKNOWN: window enumerated no group runs"}, nil},
		{"a higher judgement recorded at an earlier pod clock stays the latest group", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalNotMerged).
				group("full", goalAt(h), goalOut(1, "beyond_size")).judged(3).group("empty", goalAt(2*h)).judged(2).record()
		}, []string{"ready and not merged: 0 at the start, 1 at the end"}, nil},
		{"a recheck of one judgement at a later pass_at is the latest group", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalNotMerged).
				group("b-first", goalAt(h), goalOut(1, "beyond_size")).judged(2).group("a-recheck", goalAt(2*h)).judged(2).record()
		}, []string{"ready and not merged: 0 at the start, 0 at the end"}, nil},
		{"of one judgement at one pass_at the higher id is the latest group", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalNotMerged).
				group("b", goalAt(h), goalOut(1, "beyond_size")).judged(2).group("a", goalAt(h)).judged(2).record()
		}, []string{"ready and not merged: 0 at the start, 1 at the end"}, nil},
		{"a group with no judgement", func() *goalRecord {
			return newGoalBuild().group("old", goalAt(h)).judged(0).record()
		}, []string{"UNKNOWN: group old has no judgement"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			report := goalReport(tc.build())
			for _, want := range tc.want {
				if !strings.Contains(report, want) {
					t.Errorf("the report omits %q:\n%s", want, report)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(report, absent) {
					t.Errorf("the report gives %q:\n%s", absent, report)
				}
			}
		})
	}
}
