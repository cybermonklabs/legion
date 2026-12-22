package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

// goalReplay is what goal --from-file answered for a recorded input.
type goalReplay struct {
	code           int
	stdout, stderr string
}

// report is every line goal printed: the summary, then each FAIL and each UNKNOWN.
func (g goalReplay) report() string { return g.stdout + g.stderr }

// faults are the FAIL or UNKNOWN lines, as prefix names them, without the prefix.
func (g goalReplay) faults(prefix string) []string {
	var faults []string
	for line := range strings.SplitSeq(g.stderr, "\n") {
		if fault, ok := strings.CutPrefix(line, prefix); ok {
			faults = append(faults, fault)
		}
	}
	return faults
}

// replayGoal writes r as goal's recorded input and runs goal --from-file on it, as a recording is
// replayed. A non-nil raw edits the record's JSON before the replay, for a key the record must
// lack, since a typed edit can only write null.
func replayGoal(t *testing.T, r *goalRecord, raw func(map[string]any)) goalReplay {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if raw != nil {
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		raw(m)
		if b, err = json.Marshal(m); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"goal", "--from-file", path}, &stdout, &stderr)
	return goalReplay{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// checkGoalReplay holds a replay to want. Exit want.code; a FAIL (exit 1) is one FAIL line naming
// want.fault and no UNKNOWN; an UNKNOWN (exit 3) names want.fault on every UNKNOWN line and fails
// nothing; a PASS (exit 0) prints PASS, neither of the others, and want.fault in its summary.
func checkGoalReplay(t *testing.T, g goalReplay, want fixtureCase) {
	t.Helper()
	if g.code != want.code {
		t.Fatalf("exit = %d, want %d: %s", g.code, want.code, g.report())
	}
	if pass := strings.Contains(g.stdout, "PASS"); pass != (want.code == 0) {
		t.Errorf("exit %d and PASS printed %t: %s", g.code, pass, g.stdout)
	}
	failures, unknowns := g.faults("FAIL: "), g.faults("UNKNOWN: ")
	switch want.code {
	case 0:
		if len(failures)+len(unknowns) != 0 {
			t.Errorf("a passing week reports %q and %q", failures, unknowns)
		}
		if !strings.Contains(g.stdout, want.fault) {
			t.Errorf("the report omits %q: %s", want.fault, g.stdout)
		}
	case 1:
		if len(failures) != 1 || !strings.Contains(failures[0], want.fault) || len(unknowns) != 0 {
			t.Errorf("want one FAIL naming %q and no UNKNOWN; got %q and %q", want.fault, failures, unknowns)
		}
	case 3:
		if len(failures) != 0 || len(unknowns) == 0 {
			t.Errorf("want UNKNOWN naming %q and no FAIL; got %q and %q", want.fault, failures, unknowns)
		}
		for _, line := range unknowns {
			if !strings.Contains(line, want.fault) {
				t.Errorf("an UNKNOWN of another fault: %q", line)
			}
		}
	}
}

// goalJSONRow is element i of the list key of a record's JSON object m.
func goalJSONRow(m map[string]any, key string, i int) map[string]any {
	return m[key].([]any)[i].(map[string]any)
}

// TestGoalFromFile replays each row, a base record with one edit, through goal --from-file. A
// failing row fails for its own fault only: its one FAIL line names the fault and nothing is
// UNKNOWN; an UNKNOWN row names its fault on every UNKNOWN line and fails nothing; a passing row
// prints neither. week passes, and each row of R10's rules changes it in the one way that breaks
// its rule.
func TestGoalFromFile(t *testing.T) {
	t.Parallel()
	const h, m = time.Hour, time.Minute
	for _, tc := range []struct {
		name  string
		base  func(*testing.T) *goalRecord
		edit  func(*goalRecord)
		code  int
		fault string
	}{
		{"week", goalWeekRecord, nil, 0, ""},
		{"median-2h06m", goalWeekRecord, goalMergedAt(goalAt(3*h + 6*m)), 1, "top-ranked 10% median wait 2h6m0s exceeds 2h"},
		{"below-floor", goalWeekRecord, goalBelowFloor(0), 1, "merges a day"},
		{"backlog-grew", goalWeekRecord, goalWaiting, 1, "ready and not merged: 1 at the end, more than the 0 at the start"},
		{"cancelled-20pct", goalWeekRecord, func(r *goalRecord) {
			for i, conclusion := range []string{"success", "success", "cancelled"} {
				r.Runs = append(r.Runs, workflowRun{ID: int64(203 + i), Event: "push", HeadSHA: "staged-c", Attempt: 1, Status: "completed", Conclusion: conclusion, CreatedAt: goalAt(time.Duration(4+24*i) * h)})
			}
		}, 1, "1 of 5 group runs cancelled"},
		{"new-failed-test", goalWeekRecord, goalFailedTest, 1, "added failed target //tests:new"},
		{"empty-week", goalNoneReady, nil, 3, "no ready pull request"},
		// #1, created the day before, was in a group at 02:30 at an earlier head: its wait runs from
		// there, not from the group at 06:00 that holds its merged head.
		{"earlier-ready-head", goalWeekRecord, func(r *goalRecord) {
			r.PullRequests[0].CreatedAt = goalAt(-28*h - 30*m)
			old := groupRecord{ID: "old-head", PassAt: goalAt(-150 * m), Judgement: 2, LeftOut: []goalLeftOut{},
				Members: []goalMember{{Number: 1, Head: strings.Repeat("d", 40), Rank: r.Groups[1].Members[0].Rank}}}
			r.Groups[1].Judgement = 3
			r.Groups = slices.Insert(r.Groups, 1, old)
		}, 1, "top-ranked 10% median wait 4h30m0s exceeds 2h"},
		{"known-failure", goalWeekRecord, goalKnownFailure, 0, ""},
		{"known-target-other-key", goalWeekRecord, goalEdits(goalFailedTest, goalFailingOnMain(strings.Repeat("2", 64))), 1, "//tests:new"},
		{"incomplete-record", goalWeekRecord, goalMainRecord(func(m *mergebotgithub.MainRecord) { m.Complete = false }), 3, "main record is incomplete"},
		{"failed-target-no-key", goalWeekRecord, goalFailedJob(goalFailedTargets()), 3, "has no failed input key"},
		// A later run that passes never replaces the exact-tree evidence of the staging run.
		{"added-then-fixed", goalWeekRecord, goalEdits(goalFailedTest, func(r *goalRecord) {
			r.Landed[0].Descendants = []runEvidence{{
				Run:           workflowRun{ID: 205, Event: "workflow_dispatch", HeadSHA: "fixed-descendant", Attempt: 1, Status: "completed", Conclusion: "success"},
				Jobs:          []job{{ID: 31, Name: "test-x86_64 (2)", Status: "completed", Conclusion: "success"}},
				FailedTargets: map[string]*mergebot.FailedTargetsFile{},
			}}
		}), 1, "landed commit landed-c, the last merge of staging 019b0234-1234-7000-8000-000000000001 (#1, #2, #3), added failed target //tests:new at input key " + strings.Repeat("1", 64)},
		{"before-records", goalWeekRecord, func(r *goalRecord) { r.PullRequests[0].CreatedAt = goalAt(-53 * h) }, 3, "#1 was created before the first recorded group"},
		{"merged-before-window", goalWeekRecord, goalEdits(goalLandsTwo, func(r *goalRecord) { r.PullRequests[2].MergedAt = new(goalAt(-h)) }), 3, "#3 merge time is unreadable"},
		{"merged-not-searched", goalWeekRecord, func(r *goalRecord) { r.Merged = []int{1, 2} }, 3, "#3 merged at 2026-12-09T07:00:00Z"},
		// #4 is left out beyond_size by judgement 4 at 07:00:01, after an empty judgement 3 at
		// 07:00:05. In judgement order judgement 4 is the latest group from 07:00:01 on, so #4 waits
		// at the end, although its pass_at is the earlier; the control swaps the two judgements.
		{"judgement-order", goalWeekRecord, goalJudged(3, 4), 1, "ready and not merged: 1 at the end, more than the 0 at the start"},
		{"judgement-order-control", goalWeekRecord, goalJudged(4, 3), 0, ""},
		// The no-queue route: the bot squash-merges each member of a tested staging itself and
		// journals the unit. Its confirmed merge and found-done rows are receipts, which bind first,
		// whatever merged_by reads. A merge of the bot's that no receipt holds is UNKNOWN. A group
		// that landed in part is judged on its staging run's failed targets, since that run's tree
		// held each merged member; where that run cannot be read, the week's failed-test rule is
		// UNKNOWN. A person's merge that matches no receipt, the admin bypass, counts as a merge
		// and is outside the rule.
		{"member-no-journal-row", goalWeekRecord, goalWithoutReceipt(2), 3, "#2 merged into main at 2026-12-09T07:00:00Z as commit landed-2 by " + goalBotMerger + ", and no receipt of the merge bot holds it"},
		{"partial-group-pass", goalWeekRecord, goalStopped, 0, ""},
		{"partial-group-failed-test", goalWeekRecord, goalEdits(goalStopped, goalFailedTest), 1, "added failed target //tests:new"},
		{"partial-group-run-unreadable", goalWeekRecord, goalEdits(goalStopped, goalNoStagingRun), 3, "the week's failed-test rule is UNKNOWN: staging 019b0234-1234-7000-8000-000000000001's merges #1, #2 have no readable evidence: its staging run cannot be read"},
		{"found-done-by-person", goalWeekRecord, goalFoundDoneByPerson, 1, "added failed target //tests:new"},
		{"admin-merge", goalWeekRecord, goalPersonMerge("sjawhar", goalPersonAccount), 0, ""},
		// A pull request merged into main is one whose merge commit is on main's first-parent
		// history, whatever its base. A native stack's upper layer keeps the layer below as its base
		// and counts, so this week meets its floor of three, which a base:main count falls below.
		{"stack-landed", goalWeekRecord, goalEdits(goalWeekBefore(0, 90, 91, 92), func(r *goalRecord) {
			three := &r.PullRequests[2]
			three.Base, three.Stack, three.StackRead = "legion/ACME-2", &goalStack{Number: 40, Trunk: goalMainBranch}, true
			goalCommitOf(r, "landed-c").Pulls[0].Base = "legion/ACME-2"
		}), 0, ""},
		// A pull request merged into another branch has no merge commit on main's first-parent
		// history and does not count, so main's two merges fall below a floor of three.
		{"merged-elsewhere-counted", goalWeekRecord, goalEdits(goalWeekBefore(0, 90, 91, 92), goalLandsTwo, func(r *goalRecord) {
			three := &r.PullRequests[2]
			three.Base, three.MergeCommitSHA, three.StackRead = "legion/ACME-1", "elsewhere-3", true
		}, goalReadyThenDropped(4, goalMainBranch, nil)), 1, "merges a day 0.29 fall below the floor: 0.43"},
		// #6, ranked above #1, is ready and merged into release/1 within 30 minutes: a pull request
		// whose merge target is not main is not ready, so the top-ranked 10% of those targeting main
		// is #1, which waits 2h06m.
		{"target-elsewhere-ready", goalWeekRecord, goalEdits(goalMergedAt(goalAt(3*h+6*m)), func(r *goalRecord) {
			r.PullRequests = append(r.PullRequests, pullRequest{Number: 6, Head: goalHead(6), Base: "release/1", StackRead: true, MergedBy: "sjawhar", MergedByType: goalPersonAccount,
				CreatedAt: goalAt(20 * m), MergedAt: new(goalAt(90 * m)), MergeCommitSHA: "release-6"})
			r.Merged = append(r.Merged, 6)
			r.Groups[1].Members = append(r.Groups[1].Members, goalMember{Number: 6, Head: goalHead(6), Rank: goalRankOf(6, 1, "0")})
		}), 1, "top-ranked 10% median wait 2h6m0s exceeds 2h (1 of 3 ready pull requests)"},
		// An open stacked layer is newly ready by its stack's trunk, main, which raises the floor to
		// four merges.
		{"stack-layer-newly-ready", goalWeekRecord, goalEdits(goalWeekBefore(0, 90, 91, 92, 93), goalReadyThenDropped(7, "legion/ACME-6", &goalStack{Number: 41, Trunk: goalMainBranch})),
			1, "merges a day 0.43 fall below the floor: 0.57"},
		// #8's merge_commit_sha is #1's commit, which GitHub's commits/pulls answer gives to #1
		// alone: the week passes, #8 outside the count
		// (TestGoalListsAFastForwardOntoAnotherMergeOutsideTheCount).
		{"merge-commit-of-another", goalWeekRecord, goalFastForward, 0, ""},
		// #5 merged by an App, not a person: with no receipt it cannot leave the failed-test rule as
		// a person's merge does.
		{"merge-by-another-app", goalWeekRecord, goalPersonMerge("sjawhar-agent[bot]", "Bot"), 3, "#5 merged into main at 2026-12-09T07:30:00Z as commit admin-c by sjawhar-agent[bot], an account of type Bot, and no receipt of the merge bot holds it"},
		// below-floor with each merge of the week before committed 33 hours, and 23, before it
		// merged: each still counts in the week before, so the floor holds and the week fails.
		{"below-floor-queue-gap-33h", goalWeekRecord, goalBelowFloor(33 * h), 1, "merges a day 0.43 fall below the floor: 0.57"},
		{"below-floor-queue-gap-23h", goalWeekRecord, goalBelowFloor(23 * h), 1, "merges a day 0.43 fall below the floor: 0.57"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := tc.base(t)
			if tc.edit != nil {
				tc.edit(r)
			}
			checkGoalReplay(t, replayGoal(t, r, nil), fixtureCase{tc.name, tc.code, tc.fault})
		})
	}
}

// goalJudged adds #4, never merged, and two groups after the ready one: "empty" at 07:00:05 with
// judgement empty, which holds nothing, and "beyond" at 07:00:01 with judgement beyond, which
// leaves #4 out beyond_size.
func goalJudged(empty, beyond int64) func(*goalRecord) {
	return func(r *goalRecord) {
		r.PullRequests = append(r.PullRequests, pullRequest{Number: 4, Head: goalHead(4), Base: goalMainBranch, CreatedAt: goalAt(55 * time.Minute)})
		r.Groups = append(r.Groups,
			groupRecord{ID: "empty", PassAt: goalAt(2*time.Hour + 5*time.Second), Judgement: empty, Members: []goalMember{}, LeftOut: []goalLeftOut{}},
			groupRecord{ID: "beyond", PassAt: goalAt(2*time.Hour + time.Second), Judgement: beyond, Members: []goalMember{},
				LeftOut: []goalLeftOut{{Number: 4, Head: goalHead(4), Reason: "beyond_size", Rank: goalRankOf(4, 2, "a3")}}})
	}
}

// A key absent from a record and the same key set to null are two rows, side by side. The decoder
// reads merged_at, merged, merge_commit_sha, main_history, ranked and a left-out row's rank (whose
// absent row is TestGoalRanksEachReadyPullRequestAtItsFirstReadyRecord's first) as one value either
// way, so both rows give one answer. It tells job_minutes and the main record's data apart
// (json.RawMessage keeps a null), and each gives its own answer, neither a pass the other is not;
// and it tells a failed job's failed-target file apart (a map key with a null value, or no key),
// which the check reads as unreadable either way.
func TestGoalReadsAKeyAbsentAndAKeySetToNull(t *testing.T) {
	t.Parallel()
	thirdMergeUnread := goalEdits(goalLandsTwo, func(r *goalRecord) { r.PullRequests[2].MergedAt = nil })
	// A REST API version after 2022-11-28 answers no merge_commit_sha on a pull request: #5, a
	// person's merge outside the receipts, cannot be placed on main from its facts or from
	// GitHub's commits/pulls answer, never a merge taken from the association alone.
	noMergeCommit := goalEdits(goalPersonMerge("sjawhar", goalPersonAccount), func(r *goalRecord) { goalCommitOf(r, "admin-c").Pulls[0].MergeCommitSHA = "" })
	noLanding := func(r *goalRecord) { r.Landed = nil }
	for _, tc := range []struct {
		name  string
		edit  func(*goalRecord)
		raw   func(map[string]any)
		code  int
		fault string
	}{
		{"merged-at-null", thirdMergeUnread, nil, 3, "#3 merge time is unreadable: GitHub's merged search lists it in the window, and its merged_at is null"},
		{"merged-at-absent", goalLandsTwo, func(m map[string]any) { delete(goalJSONRow(m, "pull_requests", 2), "merged_at") },
			3, "#3 merge time is unreadable: GitHub's merged search lists it in the window, and its merged_at is null"},
		{"merged-null", func(r *goalRecord) { r.Merged = nil }, nil, 3, "the window's merged pull requests were not read"},
		{"merged-unread", nil, func(m map[string]any) { delete(m, "merged") }, 3, "the window's merged pull requests were not read"},
		{"merged-empty-merge-commit", goalEdits(noMergeCommit, func(r *goalRecord) { r.PullRequests[3].MergeCommitSHA = "" }), nil, 3, "no merge_commit_sha"},
		{"merged-no-merge-commit-key", noMergeCommit, func(m map[string]any) { delete(goalJSONRow(m, "pull_requests", 3), "merge_commit_sha") }, 3, "no merge_commit_sha"},
		{"main-history-null", goalEdits(noLanding, func(r *goalRecord) { r.MainHistory = nil }), nil, 3, "main's first-parent history was not read"},
		{"main-history-absent", noLanding, func(m map[string]any) { delete(m, "main_history") }, 3, "main's first-parent history was not read"},
		{"ranked-null", func(r *goalRecord) { r.Groups[1].Members[0].Rank.Ranked = nil }, nil, 3, "#1's rank (ACME-1) carries no delivery order: Dispatch answered no ranked, because the record predates ranks keeping their ordering inputs or the issue that lends its effective rank is in a project this token does not see: use a Dispatch token that sees every project"},
		{"ranked-absent", nil, func(m map[string]any) {
			delete(goalJSONRow(goalJSONRow(m, "groups", 1), "members", 0)["rank"].(map[string]any), "ranked")
		}, 3, "#1's rank (ACME-1) carries no delivery order: Dispatch answered no ranked, because the record predates ranks keeping their ordering inputs or the issue that lends its effective rank is in a project this token does not see: use a Dispatch token that sees every project"},
		{"left-out-rank-null", goalLeftOutUnranked, func(m map[string]any) { goalJSONRow(goalJSONRow(m, "groups", 1), "left_out", 0)["rank"] = nil },
			0, "1 take their rank from another"},
		{"evidence-unreadable", goalFailedJob(nil), nil, 3, "landed commit landed-c evidence job test-x86_64 (2) has no complete failed-target file"},
		{"evidence-unreadable-file-absent", goalEdits(goalFailedJob(nil), func(r *goalRecord) { delete(r.Landed[0].Evidence.FailedTargets, "31") }), nil, 3, "landed commit landed-c evidence job test-x86_64 (2) has no complete failed-target file"},
		{"main-record-data-null", func(r *goalRecord) { r.Landed[0].Publications[0].Data = nil }, nil, 3, "landed commit landed-c record: main record has no read_through"},
		{"main-record-data-absent", nil, func(m map[string]any) { delete(goalJSONRow(goalJSONRow(m, "landed", 0), "publications", 0), "data") },
			3, "landed commit landed-c record: read main record artifact 701: artifact 701 has no recorded bytes"},
		{"job-minutes-null", nil, func(m map[string]any) { m["job_minutes"] = nil }, 0, "runner job-minutes, the window: UNKNOWN (the job-minutes file names no repository: it is not job-minutes.sh's output)"},
		{"job-minutes-absent", nil, nil, 0, "runner job-minutes, the window: UNKNOWN (no --job-minutes-file was given)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := goalWeekRecord(t)
			if tc.edit != nil {
				tc.edit(r)
			}
			checkGoalReplay(t, replayGoal(t, r, tc.raw), fixtureCase{tc.name, tc.code, tc.fault})
		})
	}
}

// A pull request whose merge_commit_sha is another pull request's first-parent commit, as GitHub's
// commits/pulls answer names it, did not merge into main: the report lists it outside the count,
// counts one merge for the commit, and names no UNKNOWN.
func TestGoalListsAFastForwardOntoAnotherMergeOutsideTheCount(t *testing.T) {
	t.Parallel()
	r := goalWeekRecord(t)
	goalFastForward(r)
	g := replayGoal(t, r, nil)
	for _, want := range []string{
		"merged in the window with a merge commit that main's first-parent history gives to another pull request, outside the count: #8 into scratch/i8778-base (commit landed-1, #1's merge)",
		"merges into main on main's first-parent history at origin/main: 2 in the week before, 3 in the window",
	} {
		if !strings.Contains(g.stdout, want) {
			t.Errorf("the report omits %q:\n%s", want, g.stdout)
		}
	}
	if unknowns, failures := g.faults("UNKNOWN: "), g.faults("FAIL: "); len(unknowns)+len(failures) != 0 {
		t.Errorf("unknown %q and failures %q; want none", unknowns, failures)
	}
}

// GitHub's commits/pulls answer gives #1's merge commit, landed-1, to #8, a fast-forward into a
// scratch branch, and #1's receipt is gone. #1 merged into main by its facts, so a commit its
// answer gives to another is UNKNOWN naming #1, never a listing outside the count that also lets
// #1's missing receipt pass unread.
func TestGoalRefusesAMergeIntoMainWhoseCommitGitHubGivesToAnother(t *testing.T) {
	t.Parallel()
	r := goalWeekRecord(t)
	goalEdits(goalFastForward, goalWithoutReceipt(1), func(r *goalRecord) {
		goalCommitOf(r, "landed-1").Pulls[0] = goalCommitPull{Number: 8, MergedAt: goalAt(270 * time.Minute), Base: "scratch/i8778-base", MergeCommitSHA: "landed-1"}
	})(r)
	g := replayGoal(t, r, nil)
	want := "#1 merged at 2026-12-09T07:00:00Z in the window into main by its GitHub facts, and GitHub's commits/pulls answer gives its merge commit landed-1 to #8"
	if !slices.Contains(g.faults("UNKNOWN: "), want) || strings.Contains(g.stdout, "#1 into main") {
		t.Errorf("unknown %q, summary %q; want %q and #1 never listed outside the count", g.faults("UNKNOWN: "), g.stdout, want)
	}
}

// median-2h06m plus one direct push in the window. The push leaves the count of merges unplaced,
// so merges a day and the floor are UNKNOWN; the median, the hourly readings and the backlog, which
// do not depend on the count, are judged still, and the median's FAIL decides the week: exit 1,
// with the UNKNOWN reported beside it.
func TestGoalJudgesTheWaitsWhenOnlyTheCountIsUnplaced(t *testing.T) {
	t.Parallel()
	r := goalWeekRecord(t)
	goalMergedAt(goalAt(3*time.Hour + 6*time.Minute))(r)
	goalAddCommit(r, goalPushAt("d1d1d1d1d1d1", goalAt(24*time.Hour)))
	g := replayGoal(t, r, nil)
	report := g.report()
	for _, want := range []string{
		"FAIL: top-ranked 10% median wait 2h6m0s exceeds 2h (1 of 3 ready pull requests)",
		"UNKNOWN: commit d1d1d1d1d1d1 (committed 2026-12-10T05:00:00Z) on main's first-parent history at origin/main is the merge commit of no pull request",
		"merges a day: UNKNOWN (main's first-parent history does not place every merge into main)",
		"ready and not merged: 0 at the start, 0 at the end",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("the report omits %q:\n%s", want, report)
		}
	}
	if g.code != 1 || strings.Contains(report, "the population is UNKNOWN") || strings.Contains(report, "fall below the floor") {
		t.Errorf("exit %d; want 1, the population judged and no floor judged:\n%s", g.code, report)
	}
}

// The starved top is built in memory (goalTopStarvedRecord) and replayed from a file: the
// highest-ranked ready pull request is unmerged all week while 700 lower-ranked ones each merge
// within an hour, and the one failure is the hourly reading at which #1 has waited over 4 hours.
func TestGoalFromFileFailsTheStarvedTop(t *testing.T) {
	t.Parallel()
	checkGoalReplay(t, replayGoal(t, goalTopStarvedRecord(), nil), fixtureCase{"top-starved", 1, "at the hourly reading of 2026-12-09T09:00:00Z #1 has waited 4h1m0s, over 4h"})
}

// goal --from takes the cutover's time, RFC 3339, not a date: a date is a usage error (exit 2),
// and a time passes the arguments and reaches the reads, which here fail (exit 3).
func TestGoalFromIsTheCutoverTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from string
		code int
	}{
		{"2026-12-09", 2},
		{"2026-12-09T05:00:00", 2},
		{"2026-12-09T05:00:00Z", 3},
		{"2026-12-09T06:00:00+01:00", 3},
	} {
		t.Run(tc.from, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"goal", "--repo", "acme/widgets", "--from", tc.from, "--github-api", "http://127.0.0.1:1"}, &stdout, &stderr)
			if code != tc.code {
				t.Fatalf("--from %s exit=%d, want %d: %s%s", tc.from, code, tc.code, &stdout, &stderr)
			}
			if tc.code == 2 && !strings.Contains(stderr.String(), "RFC 3339") {
				t.Errorf("--from %s refusal does not name RFC 3339: %s", tc.from, &stderr)
			}
		})
	}
}

// goal --main-ref names a ref: one that starts with '-' would read as an option of git, so it is a
// usage error (exit 2) naming the flag, before any read.
func TestGoalMainRefRefusesAnOption(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{"-x", "--output=written"} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"goal", "--repo", "acme/widgets", "--from", "2026-12-09T05:00:00Z", "--main-ref", ref, "--github-api", "http://127.0.0.1:1"}, &stdout, &stderr)
		if code != 2 || !strings.Contains(stderr.String(), "--main-ref") {
			t.Errorf("--main-ref %s exit=%d, want 2 naming --main-ref: %s%s", ref, code, &stdout, &stderr)
		}
	}
}

// goalLeftOutUnranked makes the ready group leave #1 out beyond_size in a row recorded before the
// groups read answered a left-out row's rank; the staging that starts at 06:05 ranks it.
func goalLeftOutUnranked(r *goalRecord) {
	r.Groups[1].LeftOut = []goalLeftOut{{Number: 1, Head: r.Groups[1].Members[0].Head, Reason: "beyond_size"}}
	r.Groups[1].Members = r.Groups[1].Members[1:]
}

// A ready pull request is ranked at its first ready record. Where that record is a left-out row
// made before the groups read answered its rank, the pull request takes the rank of its earliest
// record that has one, and the report counts it; a rank never recorded, not read, redacted or with
// an issue and no delivery order (ranked) is UNKNOWN, never ranked. The top-ranked 10% is chosen
// by delivery rank (mergewindow.CompareRank on ranked), not by number or board rank: with #3's
// effective rank, inherited from a higher issue, above #1's, and #3 merged 2h06m after it became
// ready, the median fails, as it would not if #1 were taken. A staging in flight makes its members
// ready: with no group listing them, week's pull requests are first ready at the staging's start,
// 06:05.
func TestGoalRanksEachReadyPullRequestAtItsFirstReadyRecord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		change  func(*goalRecord)
		fault   string
		summary string
	}{
		{"a left-out row recorded before ranks takes a later record's rank", goalLeftOutUnranked, "", "1 take their rank from another"},
		{"no record ranks it", func(r *goalRecord) {
			goalLeftOutUnranked(r)
			r.Stagings[0].Members[0].Rank = nil
		}, "#1 has no recorded rank", ""},
		{"a rank not read", func(r *goalRecord) { r.Groups[1].Members[0].Rank = &goalRank{Unread: "the Dispatch issue of #1"} }, "#1's rank was not read", ""},
		{"a redacted rank", func(r *goalRecord) { r.Groups[1].Members[0].Rank = &goalRank{Known: true, HasIssue: true} }, "#1's rank is redacted", ""},
		{"a rank with an issue and no ranked", func(r *goalRecord) { r.Groups[1].Members[0].Rank.Ranked = nil }, "#1's rank (ACME-1) carries no delivery order: Dispatch answered no ranked", ""},
		{"ranked by delivery rank, not number or board rank alone", func(r *goalRecord) {
			three := goalRankOf(3, 1, "a9")
			three.Ranked.Effective = goalRankBase{Issue: "ACME-9", Project: "ACME", Board: "0", CreatedAt: goalIssueCreated}
			r.Groups[1].Members[0].Rank, r.Groups[1].Members[2].Rank = goalRankOf(1, 2, "a0"), three
			late := r.Groups[1].PassAt.Add(2*time.Hour + 6*time.Minute)
			// #3, the staging's last merge, merges later, and so does the landing its commit ends.
			r.PullRequests[2].MergedAt = &late
			r.Landed[0].MergedAt = late
		}, "top-ranked 10% median wait 2h6m0s exceeds 2h", ""},
		{"a staging in flight makes its members ready", func(r *goalRecord) { r.Groups[1].Members = nil }, "", "3 ready pull requests; median wait 55m0s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := goalWeekRecord(t)
			tc.change(r)
			g := replayGoal(t, r, nil)
			faults := append(g.faults("FAIL: "), g.faults("UNKNOWN: ")...)
			if tc.fault == "" && len(faults) != 0 {
				t.Fatalf("want a pass; got %q", faults)
			}
			for _, fault := range faults {
				if !strings.Contains(fault, tc.fault) {
					t.Errorf("a fault other than %q: %q", tc.fault, fault)
				}
			}
			if tc.fault != "" && len(faults) == 0 {
				t.Errorf("want %q; got a pass: %q", tc.fault, g.stdout)
			}
			if !strings.Contains(g.stdout, tc.summary) {
				t.Errorf("the report omits %q: %s", tc.summary, g.stdout)
			}
		})
	}
}

// The last group's reason and its record of a stacked layer's own readiness decide whether #4
// enters the population. If no record can say whether #4 belongs, the check is UNKNOWN.
func TestGoalCountsALeftOutPullRequestReadyOnlyForItsReadyReasons(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		reason, ownReadiness, state string
	}{
		{"beyond_size", "", "ready"},
		{"waits_for_cap", "", "not ready"},
		{"stack_not_proven", "", "unknown"},
		{"stack_not_proven", "ready", "ready"},
		{"stack_not_proven", "ci_ok_not_passed", "not ready"},
		{"stack_not_proven", "left_staging", "not ready"},
		{"stack_not_proven", "fact_not_read", "unknown"},
		{"check_not_passed", "", "not ready"},
		{"waits_for_layer", "", "not ready"},
		{"fact_not_read", "", "unknown"},
		{"not_judged", "", "unknown"},
	} {
		name := tc.reason
		if tc.ownReadiness != "" {
			name += "/" + tc.ownReadiness
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := goalWeekRecord(t)
			goalWaiting(r)
			if tc.reason == "stack_not_proven" {
				pr := &r.PullRequests[len(r.PullRequests)-1]
				pr.Base, pr.Stack, pr.StackRead = "lower-layer", &goalStack{Number: 4, Trunk: "main"}, true
			}
			r.Groups[1].LeftOut[0].Reason = tc.reason
			g := replayGoal(t, r, func(m map[string]any) {
				if tc.ownReadiness != "" {
					goalJSONRow(goalJSONRow(m, "groups", 1), "left_out", 0)["own_readiness"] = tc.ownReadiness
				}
			})
			failures, unknowns := g.faults("FAIL: "), g.faults("UNKNOWN: ")
			switch tc.state {
			case "ready":
				if len(unknowns) != 0 || len(failures) != 1 || !strings.Contains(failures[0], "1 at the end") || !strings.Contains(g.stdout, "4 ready pull requests") {
					t.Fatalf("#4 left out %s is not ready: failures %q, unknown %q, report %s", tc.reason, failures, unknowns, g.stdout)
				}
			case "not ready":
				if len(unknowns)+len(failures) != 0 || !strings.Contains(g.stdout, "3 ready pull requests") {
					t.Fatalf("#4 left out %s counts as ready: failures %q, unknown %q, report %s", tc.reason, failures, unknowns, g.stdout)
				}
			case "unknown":
				want := "#4's readiness at 2026-12-09T06:00:00Z is unknown: the latest group left it out " + tc.reason
				if len(failures) != 0 || len(unknowns) != 1 || !strings.Contains(unknowns[0], want) {
					t.Fatalf("#4 left out %s: failures %q, unknown %q; want only UNKNOWN %q", tc.reason, failures, unknowns, want)
				}
			}
		})
	}
}

// --job-minutes-file is read whole and recorded as it is; a missing or unreadable file, or one that
// is not JSON, is recorded as the reason in its place, and no flag records neither.
func TestGoalReadsTheJobMinutesFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	good, bad := filepath.Join(dir, "minutes.json"), filepath.Join(dir, "minutes.txt")
	if err := os.WriteFile(good, []byte(`{"repo":"acme/widgets","windows":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bad, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, content, reason string }{
		{"", "", ""},
		{good, `{"repo":"acme/widgets","windows":[]}`, ""},
		{filepath.Join(dir, "missing.json"), "", "--job-minutes-file " + filepath.Join(dir, "missing.json") + " cannot be read"},
		{bad, "", "--job-minutes-file " + bad + " is not JSON"},
	} {
		content, reason := goalReadJobMinutes(tc.path)
		if string(content) != tc.content || !strings.HasPrefix(reason, tc.reason) || (tc.reason == "") != (reason == "") {
			t.Errorf("%q read %q with reason %q; want %q and %q", tc.path, content, reason, tc.content, tc.reason)
		}
	}
}
