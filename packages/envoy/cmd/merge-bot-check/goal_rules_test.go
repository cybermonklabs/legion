package main

import (
	"encoding/json"
	"slices"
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
//   - the floor scales the week before's merges a day to --days, and after a week before with no
//     merges it is 0, the smaller of the two, and cannot fail;
//   - the week before's merges not read, a ready pull request with no ready record from its
//     creation or with no GitHub facts, a staging with members and no start, no group at or before
//     the start, no group runs and a number a merged search lists twice are each UNKNOWN.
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
		}, []string{"merges a day: 2.00; the week before's: 1.00; newly ready a day: 3.00; the floor: 1.00, the smaller of the week before's merges a day and the window's newly ready a day"},
			[]string{"FAIL: merges a day", "cannot fail"}},
		{"a week before with no merges gives a floor of 0, which cannot fail", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).pr(2, 2, goalAt(-h), goalNotMerged).
				group("ready", goalAt(h), goalIn(1), goalIn(2)).group("dropped", goalAt(3*h), goalOut(2, "check_not_passed")).record()
		}, []string{
			"merges a day: 0.14; the week before's: 0.00; newly ready a day: 0.29; the floor: 0.00, the smaller of the week before's merges a day and the window's newly ready a day, which cannot fail after a week before with no merges",
		}, []string{"FAIL: merges a day"}},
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
		// A group with no judgement leaves which group is the latest at a time unknown: the readiness
		// records are UNKNOWN, so R10's population rules are not judged, though one pull request is
		// ready.
		{"a group with no judgement", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).group("ready", goalAt(h), goalIn(1)).group("old", goalAt(30*m)).judged(0).record()
		}, []string{"UNKNOWN: group old has no judgement", "R10's population rules are not judged: the population is UNKNOWN"}, []string{"top-ranked 10%: "}},
		// A pull request a group leaves out fact_not_read or not_judged has an unknown readiness at
		// that group's times, unless a staging in flight holds it.
		{"an unread record before the first ready record makes the first ready record unknown", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalAt(3*h)).group("unread", goalAt(h), goalOut(1, "fact_not_read")).group("ready", goalAt(2*h), goalIn(1)).record()
		}, []string{"UNKNOWN: #1's first ready record is unknown: the group of 2026-12-09T06:00:00Z left it out fact_not_read, before its first ready record at 2026-12-09T07:00:00Z"}, nil},
		{"a top-ranked pull request unread at an hourly reading after 4 hours makes the reading UNKNOWN", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalNotMerged).group("ready", goalWeekStart, goalIn(1)).group("unread", goalAt(30*m), goalOut(1, "not_judged")).record()
		}, []string{"UNKNOWN: at the hourly reading of 2026-12-09T10:00:00Z the readiness of #1, which has waited 5h0m0s, over 4h, is unknown: the latest group left it out not_judged (164 of 169 readings unknown)"}, []string{"FAIL: at the hourly reading"}},
		{"an unread top-ranked pull request that has waited 4 hours or less leaves its reading known", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalAt(3*h)).
				group("ready", goalWeekStart, goalIn(1)).group("unread", goalAt(30*m), goalOut(1, "fact_not_read")).group("back", goalAt(2*h), goalIn(1)).record()
		}, []string{"oldest wait of the top-ranked 10% at the hourly readings: 2h0m0s, #1 at 2026-12-09T07:00:00Z"}, []string{"at the hourly reading of", "#1's first ready record", "is unknown"}},
		{"a ready top-ranked pull request over 4 hours fails its reading whatever another's unknown readiness", func() *goalRecord {
			b := newGoalBuild().pr(1, 1, goalAt(-h), goalNotMerged).pr(2, 1, goalAt(-h), goalNotMerged)
			rows := []goalRow{goalIn(1), goalIn(2)}
			for n := 3; n <= 11; n++ {
				b.pr(n, 3, goalAt(-h), goalAt(30*m))
				rows = append(rows, goalIn(n))
			}
			return b.group("ready", goalWeekStart, rows...).group("unread", goalAt(45*m), goalIn(1), goalOut(2, "fact_not_read")).record()
		}, []string{"top-ranked 10%: 2 of 11", "FAIL: at the hourly reading of 2026-12-09T10:00:00Z #1 has waited 5h0m0s, over 4h"}, []string{"UNKNOWN: at the hourly reading"}},
		{"a staging in flight makes a pull request the latest group left unread ready", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalAt(3*h)).group("unread", goalWeekStart, goalOut(1, "fact_not_read")).staging("s", goalAt(-30*m), goalAt(3*h), 1).record()
		}, []string{"1 ready pull requests", "ready and not merged: 1 at the start, 0 at the end"}, []string{"#1's first ready record", "is unknown"}},
		{"the backlog fails when those known to wait at the end outnumber all that may wait at the start", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalNotMerged).pr(2, 2, goalAt(-h), goalNotMerged).pr(3, 3, goalAt(-3*h), goalAt(20*m)).
				group("early", goalAt(-2*h), goalIn(3)).group("unread", goalAt(-h), goalOut(3, "fact_not_read")).group("again", goalAt(10*m), goalIn(3)).
				group("late", goalAt(h), goalOut(1, "beyond_size"), goalOut(2, "beyond_size")).record()
		}, []string{
			"ready and not merged: 0 at the start, 2 at the end; the readiness of #3 at the start is unknown",
			"FAIL: ready and not merged: 2 at the end, more than the 1 at the start",
		}, []string{"UNKNOWN: whether more"}},
		{"the backlog is UNKNOWN when an unknown readiness could change it", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-2*h), goalNotMerged).pr(2, 2, goalAt(-30*m), goalNotMerged).
				group("before", goalAt(-h), goalIn(1)).group("both", goalAt(h), goalIn(1), goalIn(2)).
				group("unread", goalAt(2*h), goalOut(1, "beyond_size"), goalOut(2, "fact_not_read")).record()
		}, []string{"UNKNOWN: whether more are ready and not merged at the end than at the start is unknown: 1 at the start and 1 at the end, and the readiness of #2 at the end is unknown"}, []string{"FAIL: ready and not merged"}},
		{"the backlog is UNKNOWN, not failed, when more wait at the end than are known at the start but no more than may be", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalNotMerged).pr(3, 3, goalAt(-3*h), goalAt(20*m)).
				group("early", goalAt(-2*h), goalIn(3)).group("unread", goalAt(-h), goalOut(3, "fact_not_read")).group("again", goalAt(10*m), goalIn(3)).
				group("late", goalAt(h), goalOut(1, "beyond_size")).record()
		}, []string{"UNKNOWN: whether more are ready and not merged at the end than at the start is unknown: 0 at the start and 1 at the end, and the readiness of #3 at the start is unknown"}, []string{"FAIL: ready and not merged"}},
		{"of one judgement at one pass_at the higher id is the latest group, whichever was recorded first", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalNotMerged).
				group("a", goalAt(h), goalOut(1, "beyond_size")).judged(2).group("b", goalAt(h)).judged(2).record()
		}, []string{"2026-12-16T05:00:00Z: 0 ready pull requests"}, nil},
		{"a group a higher judgement replaces at its own pass_at makes nothing ready", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalAt(3*h)).
				group("a", goalAt(h), goalIn(1)).judged(2).group("b", goalAt(h), goalOut(1, "check_not_passed")).judged(3).group("c", goalAt(2*h), goalIn(1)).record()
		}, []string{"top-ranked 10%: 1 of 1 ready pull requests; median wait 1h0m0s"}, nil},
		{"a merged-search number with no GitHub facts", func() *goalRecord {
			r := newGoalBuild().record()
			r.Merged = append(r.Merged, 9)
			return r
		}, []string{"UNKNOWN: #9 is in GitHub's merged search of the window and has no GitHub facts"}, nil},
		// A recorded file can list a number twice; the live searches refuse a repeat. Counted twice,
		// it would add a merge to merges a day, or to the week before's and so to the floor.
		{"a number GitHub's merged search of the window lists twice", func() *goalRecord {
			r := newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).group("ready", goalAt(h), goalIn(1)).record()
			r.Merged = append(r.Merged, 1)
			return r
		}, []string{"UNKNOWN: #1 is listed more than once in GitHub's merged search of the window"}, []string{"merges a day: 0.29"}},
		{"a number GitHub's merged search of the week before lists twice", func() *goalRecord {
			b := newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).group("ready", goalAt(h), goalIn(1))
			b.r.MergedBefore = []int{90, 90}
			return b.record()
		}, []string{"UNKNOWN: #90 is listed more than once in GitHub's merged search of the week before"}, []string{"the week before's: 0.29"}},
		// Merges a day count merges into main, read from main's first-parent history: a pull
		// request merged into another branch has no merge commit there and is outside the count,
		// never UNKNOWN and never a landed commit, and is not ready, its merge target not being
		// main. A native stack's upper layer, based on the layer below, counts, is ready by its
		// stack's trunk, and is a merge into main the failed-test rule judges. A merge in the window
		// with no merge commit in its facts is UNKNOWN naming it, and so is a merge into main by its
		// facts whose merge commit main's history lacks, and a ready pull request whose merge target
		// cannot be read.
		{"a pull request merged into another branch", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).pr(6, 6, goalAt(-h), goalAt(3*h)).based(6, "legion/ACME-1").
				group("ready", goalAt(h), goalIn(1), goalIn(6)).record()
		}, []string{"merges a day: 0.14", "merged in the window with no merge commit on main's first-parent history, outside the count: #6 into legion/ACME-1",
			"ready with a merge target other than main, not counted: #6 into legion/ACME-1", "1 ready pull requests"}, []string{"UNKNOWN: #6", "#6 maps to"}},
		{"a native stack's upper layer", func() *goalRecord {
			return newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).pr(6, 6, goalAt(-h), goalAt(3*h)).stacked(6, "legion/ACME-1", 40, "main").
				group("ready", goalAt(h), goalIn(1), goalIn(6)).record()
		}, []string{"merges a day: 0.29", "2 ready pull requests", "0 in the week before, 2 in the window", "#6 merged into main at 2026-12-09T08:00:00Z as commit merged-6"},
			[]string{"UNKNOWN: #6 is", "outside the count", "not counted"}},
		{"a merge in the window with no merge commit in its facts", func() *goalRecord {
			r := newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).group("ready", goalAt(h), goalIn(1)).record()
			r.PullRequests[0].MergeCommitSHA = ""
			return r
		}, []string{"UNKNOWN: #1 merged at 2026-12-09T07:00:00Z in the window with no merge_commit_sha in its GitHub facts"}, nil},
		{"a merge into main whose merge commit main's history lacks", func() *goalRecord {
			r := newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).group("ready", goalAt(h), goalIn(1)).record()
			r.MainHistory.Commits = []goalCommit{goalBoundaryCommit(r.From)}
			return r
		}, []string{"UNKNOWN: #1 merged at 2026-12-09T07:00:00Z in the window into main by its GitHub facts, and its merge commit merged-1 is not on main's first-parent history at origin/main"}, nil},
		{"a merge whose base was not read and whose merge commit main's history lacks", func() *goalRecord {
			r := newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).group("ready", goalAt(h), goalIn(1)).record()
			r.PullRequests[0].Base = ""
			r.MainHistory.Commits = []goalCommit{goalBoundaryCommit(r.From)}
			return r
		}, []string{"UNKNOWN: #1 merged at 2026-12-09T07:00:00Z in the window, its base was not read, and its merge commit merged-1 is not on main's first-parent history at origin/main"}, nil},
		// CheckerStack's decision (b): a first-parent commit belongs to the one merged pull request
		// its commits/pulls answer names with a matching merge_commit_sha. Another whose
		// merge_commit_sha is that commit, a fast-forward onto it into a scratch base as #9432 was
		// onto #8503's commit, did not merge into main: it is listed outside the count.
		{"a fast-forward onto another pull request's merge commit", func() *goalRecord {
			b := newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).pr(9, 9, goalAt(h), goalAt(4*h)).based(9, "scratch/x").group("ready", goalAt(h), goalIn(1))
			r := b.record()
			r.PullRequests[1].MergeCommitSHA = "merged-1"
			return r
		}, []string{"merges a day: 0.14", "0 in the week before, 1 in the window",
			"merged in the window with a merge commit that main's first-parent history gives to another pull request, outside the count: #9 into scratch/x (commit merged-1, #1's merge)"},
			[]string{"UNKNOWN: #9", "UNKNOWN: #1's"}},
		// A pull request whose base was not read may have merged into main: one whose commit
		// GitHub gives to another is UNKNOWN, not a fast-forward listed outside the count.
		{"a merge whose base was not read, whose commit GitHub gives to another", func() *goalRecord {
			b := newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).pr(9, 9, goalAt(h), goalAt(4*h)).based(9, "").group("ready", goalAt(h), goalIn(1))
			r := b.record()
			r.PullRequests[1].MergeCommitSHA = "merged-1"
			return r
		}, []string{"UNKNOWN: #9 merged at 2026-12-09T09:00:00Z in the window into main by its GitHub facts, and GitHub's commits/pulls answer gives its merge commit merged-1 to #1"},
			[]string{"outside the count: #9"}},
		// An unread window search leaves every merge time unknown, so the waits are not judged.
		{"a window whose merged search was not read", func() *goalRecord {
			r := newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).group("ready", goalAt(h), goalIn(1)).record()
			r.Merged = nil
			return r
		}, []string{"UNKNOWN: the window's merged pull requests were not read", "R10's population rules are not judged: the population is UNKNOWN"}, []string{"top-ranked 10%: "}},
		// The commit's subject number is a hint: the commits/pulls answer says whose merge it is.
		{"a squash commit whose subject ends with another number", func() *goalRecord {
			r := newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).group("ready", goalAt(h), goalIn(1)).record()
			r.MainHistory.Commits[0].Number = 12
			return r
		}, []string{"0 in the week before, 1 in the window", "#1 merged into main at 2026-12-09T07:00:00Z as commit merged-1"}, []string{"outside the count", "UNKNOWN: #12"}},
		{"a merged stacked layer whose facts carry no stack key", func() *goalRecord {
			b := newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).pr(6, 6, goalAt(-h), goalAt(3*h)).stacked(6, "legion/ACME-1", 40, "main").
				group("ready", goalAt(h), goalIn(1), goalIn(6))
			r := b.record()
			r.PullRequests[1].Stack, r.PullRequests[1].StackRead = nil, false
			return r
		}, []string{"2 ready pull requests", "0 in the week before, 2 in the window"}, []string{"merge target is unknown", "not counted"}},
		{"a ready pull request whose stack was not read", func() *goalRecord {
			b := newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).pr(6, 6, goalAt(-h), goalNotMerged).stacked(6, "legion/ACME-1", 40, "main").
				group("ready", goalAt(h), goalIn(1), goalIn(6))
			b.r.PullRequests[1].Stack, b.r.PullRequests[1].StackRead = nil, false
			return b.record()
		}, []string{"UNKNOWN: #6 is ready in the window and its merge target is unknown: its base is legion/ACME-1 and its stack was not read"}, nil},
		{"a ready pull request whose base was not read", func() *goalRecord {
			b := newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).pr(6, 6, goalAt(-h), goalNotMerged).group("ready", goalAt(h), goalIn(1), goalIn(6))
			b.r.PullRequests[1].Base = ""
			return b.record()
		}, []string{"UNKNOWN: #6 is ready in the window and its merge target is unknown: its base was not read"}, nil},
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

// Each week's runner job-minutes come from the file job-minutes.sh writes, which goal records
// (goalJobMinutesFor builds one): the window's figure when the file holds goal's own window, for
// goal's repository, with each UTC day it touches loaded whole and at least one run. Anything else
// is UNKNOWN naming why, and gates nothing.
func TestGoalJobMinutesComeFromTheFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		build        func(r *goalRecord)
		want, absent []string
	}{
		{"a complete pair", func(r *goalRecord) { r.JobMinutes = goalJobMinutesFor(r, nil) },
			[]string{"runner job-minutes, the week before: 600 over 20 runs", "runner job-minutes, the window: 900 over 30 runs"}, []string{"job-minutes, the week before: UNKNOWN", "job-minutes, the window: UNKNOWN"}},
		{"a day of the week before not loaded whole", func(r *goalRecord) {
			r.JobMinutes = goalJobMinutesFor(r, func(d *goalJobMinutesDoc) {
				d.Windows[0].Days[2] = goalJobMinutesDay{Day: "2026-12-04", Reason: "37 runs left unread (the run had not completed)"}
			})
		}, []string{"runner job-minutes, the week before: UNKNOWN (2026-12-04 is not loaded whole: 37 runs left unread (the run had not completed))", "runner job-minutes, the window: 900 over 30 runs"}, nil},
		{"a day of the window missing from the file", func(r *goalRecord) {
			r.JobMinutes = goalJobMinutesFor(r, func(d *goalJobMinutesDoc) { d.Windows[1].Days = slices.Delete(d.Windows[1].Days, 3, 4) })
		}, []string{"runner job-minutes, the window: UNKNOWN (2026-12-12 is not in the job-minutes file)", "runner job-minutes, the week before: 600 over 20 runs"}, nil},
		{"no file given", func(*goalRecord) {},
			[]string{"runner job-minutes, the week before: UNKNOWN (no --job-minutes-file was given)", "runner job-minutes, the window: UNKNOWN (no --job-minutes-file was given)"}, nil},
		{"a file that could not be read", func(r *goalRecord) { r.JobMinutesError = "--job-minutes-file minutes.json cannot be read" },
			[]string{"runner job-minutes, the week before: UNKNOWN (--job-minutes-file minutes.json cannot be read)", "runner job-minutes, the window: UNKNOWN (--job-minutes-file minutes.json cannot be read)"}, nil},
		{"windows that are not goal's", func(r *goalRecord) {
			r.JobMinutes = goalJobMinutesFor(r, func(d *goalJobMinutesDoc) { d.Windows[1].From = d.Windows[1].From.Add(time.Hour) })
		}, []string{"runner job-minutes, the window: UNKNOWN (the job-minutes file has no window from 2026-12-09T05:00:00Z to 2026-12-16T05:00:00Z)", "runner job-minutes, the week before: 600 over 20 runs"}, nil},
		{"a window with goal's start and another end", func(r *goalRecord) {
			r.JobMinutes = goalJobMinutesFor(r, func(d *goalJobMinutesDoc) { d.Windows[1].To = d.Windows[1].To.Add(time.Hour) })
		}, []string{"runner job-minutes, the window: UNKNOWN (the job-minutes file has no window from 2026-12-09T05:00:00Z to 2026-12-16T05:00:00Z)"}, []string{"over 30 runs"}},
		{"another repository's file", func(r *goalRecord) {
			r.JobMinutes = goalJobMinutesFor(r, func(d *goalJobMinutesDoc) { d.Repo = "acme/other" })
		}, []string{"runner job-minutes, the window: UNKNOWN (the job-minutes file is for acme/other, not acme/widgets)"}, []string{"over 30 runs"}},
		{"a window with no runs", func(r *goalRecord) {
			r.JobMinutes = goalJobMinutesFor(r, func(d *goalJobMinutesDoc) {
				zero := int64(0)
				d.Windows[0].Runs, d.Windows[0].JobMinutes = &zero, &zero
			})
		}, []string{"runner job-minutes, the week before: UNKNOWN (the job-minutes file counts no ci.yaml run)"}, []string{"over 0 runs"}},
		{"a window with no figure", func(r *goalRecord) {
			r.JobMinutes = goalJobMinutesFor(r, func(d *goalJobMinutesDoc) { d.Windows[1].JobMinutes = nil })
		}, []string{"runner job-minutes, the window: UNKNOWN (the job-minutes file gives no runs or job-minutes for the window)"}, nil},
		{"a file that is not job-minutes.sh's", func(r *goalRecord) { r.JobMinutes = json.RawMessage(`{"windows":"none"}`) },
			[]string{"runner job-minutes, the window: UNKNOWN (the job-minutes file is not job-minutes.sh's output"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newGoalBuild().record()
			tc.build(r)
			out := checkGoal(r, options{})
			report := goalReport(r)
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
			for _, unknown := range out.unknown {
				if strings.Contains(unknown, "job-minutes") {
					t.Errorf("job-minutes gate the verdict: UNKNOWN %q", unknown)
				}
			}
		})
	}
}
