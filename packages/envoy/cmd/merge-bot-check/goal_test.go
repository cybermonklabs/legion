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
)

// TestGoalFromFile runs each recorded week through goal. A failing week fails for its own fault
// only: its one FAIL line names the fault and nothing is UNKNOWN; an UNKNOWN week names its fault
// on every UNKNOWN line and fails nothing; a passing week prints neither. week.json passes, and each
// fixture of R10's rules changes it in the one way that breaks its rule. The kept evidence rules
// keep their fixtures on the same week.
func TestGoalFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"week", 0, ""},
		{"median-2h06m", 1, "top-ranked 10% median wait 2h6m0s exceeds 2h"},
		{"below-floor", 1, "merges a day"},
		{"backlog-grew", 1, "ready and not merged: 1 at the end, more than the 0 at the start"},
		{"cancelled-20pct", 1, "1 of 5 group runs cancelled"},
		{"new-failed-test", 1, "added failed target //tests:new"},
		{"empty-week", 3, "no ready pull request"},
		{"earlier-ready-head", 1, "top-ranked 10% median wait 4h30m0s exceeds 2h"},
		{"known-failure", 0, ""},
		{"known-target-other-key", 1, "//tests:new"},
		{"incomplete-record", 3, "record"},
		{"failed-target-no-key", 3, "key"},
		{"added-then-fixed", 1, "landed-c"},
		{"evidence-unreadable", 3, "evidence"},
		{"before-records", 3, "created"},
		{"merged-at-null", 3, "#3 merge time is unreadable"},
		{"merged-before-window", 3, "#3 merge time is unreadable"},
		{"merged-not-searched", 3, "#3 merged at 2026-12-09T07:00:00Z"},
		{"merged-unread", 3, "the window's merged pull requests were not read"},
		// The reviewer's planted record: #4 is left out beyond_size by judgement 3 at 07:00:01,
		// after an empty judgement 2 at 07:00:05. In judgement order judgement 3 is the latest group
		// from 07:00:01 on, so #4 waits at the end; the control swaps the two judgements.
		{"judgement-order", 1, "ready and not merged: 1 at the end, more than the 0 at the start"},
		{"judgement-order-control", 0, ""},
		// The no-queue route: the bot squash-merges each member of a tested staging itself and
		// journals the unit. Its confirmed merge and found-done rows are receipts, which bind first,
		// whatever merged_by reads. A merge of the bot's that no receipt holds is UNKNOWN. A group
		// that landed in part is judged on its staging run's failed targets, since that run's tree
		// held each merged member; where that run cannot be read, the week's failed-test rule is
		// UNKNOWN. A person's merge that matches no receipt, the admin bypass, counts as a merge
		// and is outside the rule.
		{"member-no-journal-row", 3, "#2 merged into main at 2026-12-09T07:00:00Z as commit landed-2 by " + goalBotMerger + ", and no receipt of the merge bot holds it"},
		{"partial-group-pass", 0, ""},
		{"partial-group-failed-test", 1, "added failed target //tests:new"},
		{"partial-group-run-unreadable", 3, "the week's failed-test rule is UNKNOWN: staging 019b0234-1234-7000-8000-000000000001's merges #1, #2 have no readable evidence: its staging run cannot be read"},
		{"found-done-by-person", 1, "added failed target //tests:new"},
		{"admin-merge", 0, ""},
		// Plan v34: a pull request merged into main is one whose merge commit is on main's
		// first-parent history, whatever its base, read commit by commit. A native stack's upper
		// layer keeps the layer below as its base and counts, so this week meets its floor of three,
		// which a base:main count falls below. A pull request merged into another branch has no
		// merge commit on main's first-parent history and does not count, so main's two merges
		// fall below a floor of three. A ready pull request whose merge target is not main is not
		// ready, so the top-ranked 10% of those targeting main wait 2h06m. An open stacked layer is
		// newly ready by its stack's trunk, main, which raises the floor to four merges.
		{"stack-landed", 0, ""},
		{"merged-elsewhere-counted", 1, "merges a day 0.29 fall below the floor: 0.43"},
		{"target-elsewhere-ready", 1, "top-ranked 10% median wait 2h6m0s exceeds 2h (1 of 3 ready pull requests)"},
		{"stack-layer-newly-ready", 1, "merges a day 0.43 fall below the floor: 0.57"},
		// A merged pull request, #5, a person's merge outside the receipts, whose facts and
		// commits/pulls answer carry no merge_commit_sha, as a REST API version after 2022-11-28
		// answers, cannot be placed on main: UNKNOWN on both reads, never a merge taken from the
		// association alone.
		{"merged-no-merge-commit-key", 3, "no merge_commit_sha"},
		// Shaped like cybermonklabs/legion's #8503 and #9432: #8, based on a scratch branch, was a
		// fast-forward onto #1's squash commit, so its merge_commit_sha is #1's commit, which
		// GitHub's commits/pulls answer gives to #1 alone. The week passes, #8 outside the count
		// (TestGoalListsAFastForwardOntoAnotherMergeOutsideTheCount).
		{"merge-commit-of-another", 0, ""},
		// admin-merge.json with #5 merged by sjawhar-agent[bot], an App, not a person: with no
		// receipt it cannot leave the failed-test rule as a person's merge does.
		{"merge-by-another-app", 3, "#5 merged into main at 2026-12-09T07:30:00Z as commit admin-c by sjawhar-agent[bot], an account of type Bot, and no receipt of the merge bot holds it"},
		// Final10048's D2 plants: below-floor.json with #90-#94, merged in the week before,
		// committed 33 hours (and, the control, 23 hours) before their merge, as the merge queue's
		// commits of 2026-12-04 to 12-06 were on cybermonklabs/legion (43 hours at most). Each still
		// counts in the week before, so the floor holds and the week fails.
		{"below-floor-queue-gap-33h", 1, "merges a day 0.43 fall below the floor: 0.57"},
		{"below-floor-queue-gap-23h", 1, "merges a day 0.43 fall below the floor: 0.57"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkGoalFile(t, filepath.Join("testdata", "goal", tc.name+".json"), tc)
		})
	}
}

// A pull request whose merge_commit_sha is another pull request's first-parent commit, as GitHub's
// commits/pulls answer names it, did not merge into main: the report lists it outside the count,
// counts one merge for the commit, and names no UNKNOWN.
func TestGoalListsAFastForwardOntoAnotherMergeOutsideTheCount(t *testing.T) {
	t.Parallel()
	r := readFixture[goalRecord](t, "goal", "merge-commit-of-another")
	out := checkGoal(&r, options{})
	report := strings.Join(out.summary, "\n")
	for _, want := range []string{
		"merged in the window with a merge commit that main's first-parent history gives to another pull request, outside the count: #8 into scratch/i8778-base (commit landed-1, #1's merge)",
		"merges into main on main's first-parent history at origin/main: 2 in the week before, 3 in the window",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("the report omits %q:\n%s", want, report)
		}
	}
	if len(out.unknown)+len(out.failures) != 0 {
		t.Errorf("unknown %q and failures %q; want none", out.unknown, out.failures)
	}
}

// Final10048's D4 plant: GitHub's commits/pulls answer gives #1's merge commit, landed-1, to #8, a
// fast-forward into a scratch branch, and #1's receipt is gone. #1 merged into main by its facts,
// so a commit its answer gives to another is UNKNOWN naming #1, never a listing outside the count
// that also lets #1's missing receipt pass unread.
func TestGoalRefusesAMergeIntoMainWhoseCommitGitHubGivesToAnother(t *testing.T) {
	t.Parallel()
	r := readFixture[goalRecord](t, "goal", "merge-commit-owner-swapped")
	out := checkGoal(&r, options{})
	want := "#1 merged at 2026-12-09T07:00:00Z in the window into main by its GitHub facts, and GitHub's commits/pulls answer gives its merge commit landed-1 to #8"
	if !slices.Contains(out.unknown, want) || strings.Contains(strings.Join(out.summary, "\n"), "#1 into main") {
		t.Errorf("unknown %q, summary %q; want %q and #1 never listed outside the count", out.unknown, out.summary, want)
	}
}

// Final10048's D3 plant: median-2h06m.json plus one direct push in the window. The push leaves the
// count of merges unplaced, so merges a day and the floor are UNKNOWN and the week exits 3; the
// median, the hourly readings and the backlog, which do not depend on the count, are judged still,
// so the median's FAIL is reported.
func TestGoalJudgesTheWaitsWhenOnlyTheCountIsUnplaced(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"goal", "--from-file", filepath.Join("testdata", "goal", "median-plus-direct-push.json")}, &stdout, &stderr)
	report := stdout.String() + stderr.String()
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
	if code != 3 || strings.Contains(report, "the population is UNKNOWN") || strings.Contains(report, "fall below the floor") {
		t.Errorf("exit %d; want 3, the population judged and no floor judged:\n%s", code, report)
	}
}

// The plan's top-starved.json is built in memory (goalTopStarvedRecord) and replayed from a file:
// the highest-ranked ready pull request is unmerged all week while 700 lower-ranked ones each merge
// within an hour, and the one failure is the hourly reading at which #1 has waited over 4 hours.
func TestGoalFromFileFailsTheStarvedTop(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(goalTopStarvedRecord())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "top-starved.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	checkGoalFile(t, path, fixtureCase{"top-starved", 1, "at the hourly reading of 2026-12-09T09:00:00Z #1 has waited 4h1m0s, over 4h"})
}

// checkGoalFile runs goal --from-file on path. Exit tc.code; a FAIL (exit 1) is one FAIL line
// naming tc.fault and no UNKNOWN; an UNKNOWN (exit 3) names tc.fault on every UNKNOWN line and
// fails nothing; a PASS (exit 0) prints PASS and neither.
func checkGoalFile(t *testing.T, path string, tc fixtureCase) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"goal", "--from-file", path}, &stdout, &stderr)
	if code != tc.code {
		t.Fatalf("exit = %d, want %d: %s%s", code, tc.code, &stdout, &stderr)
	}
	if pass := strings.Contains(stdout.String(), "PASS"); pass != (tc.code == 0) {
		t.Errorf("exit %d and PASS printed %t: %s", code, pass, &stdout)
	}
	var failures, unknowns []string
	for _, line := range strings.Split(stderr.String(), "\n") {
		if strings.HasPrefix(line, "FAIL: ") {
			failures = append(failures, line)
		}
		if strings.HasPrefix(line, "UNKNOWN: ") {
			unknowns = append(unknowns, line)
		}
	}
	switch tc.code {
	case 0:
		if len(failures)+len(unknowns) != 0 {
			t.Errorf("a passing week reports %q and %q", failures, unknowns)
		}
	case 1:
		if len(failures) != 1 || !strings.Contains(failures[0], tc.fault) || len(unknowns) != 0 {
			t.Errorf("want one FAIL naming %q and no UNKNOWN; got %q and %q", tc.fault, failures, unknowns)
		}
	case 3:
		if len(failures) != 0 || len(unknowns) == 0 {
			t.Errorf("want UNKNOWN naming %q and no FAIL; got %q and %q", tc.fault, failures, unknowns)
		}
		for _, line := range unknowns {
			if !strings.Contains(line, tc.fault) {
				t.Errorf("an UNKNOWN of another fault: %q", line)
			}
		}
	}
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

// A ready pull request is ranked at its first ready record. Where that record is a left-out row
// made before the groups read answered its rank, the pull request takes the rank of its earliest
// record that has one, and the report counts it; a rank never recorded, not read or redacted is
// UNKNOWN, never ranked. The top-ranked 10% is chosen by delivery rank (mergewindow.CompareRank),
// not by number: with #3 ranked above #1 and merged 2h06m after it became ready, the median fails,
// as it would not if #1 were taken. A staging in flight makes its members ready: with no group
// listing them, week.json's pull requests are first ready at the staging's start, 06:05.
func TestGoalRanksEachReadyPullRequestAtItsFirstReadyRecord(t *testing.T) {
	t.Parallel()
	one, two := 1, 2
	leftOutUnranked := func(r *goalRecord) {
		r.Groups[1].LeftOut = []goalLeftOut{{Number: 1, Head: r.Groups[1].Members[0].Head, Reason: "beyond_size"}}
		r.Groups[1].Members = r.Groups[1].Members[1:]
	}
	for _, tc := range []struct {
		name    string
		change  func(*goalRecord)
		fault   string
		summary string
	}{
		{"a left-out row recorded before ranks takes a later record's rank", leftOutUnranked, "", "1 take their rank from another"},
		{"no record ranks it", func(r *goalRecord) {
			leftOutUnranked(r)
			r.Stagings[0].Members[0].Rank = nil
		}, "#1 has no recorded rank", ""},
		{"a rank not read", func(r *goalRecord) { r.Groups[1].Members[0].Rank = &goalRank{Unread: "the Dispatch issue of #1"} }, "#1's rank was not read", ""},
		{"a redacted rank", func(r *goalRecord) { r.Groups[1].Members[0].Rank = &goalRank{Known: true, HasIssue: true} }, "#1's rank is redacted", ""},
		{"ranked by delivery rank, not number or board rank alone", func(r *goalRecord) {
			r.Groups[1].Members[0].Rank = &goalRank{Known: true, HasIssue: true, IssueKey: "ACME-1", Project: "ACME", ResolvedPriority: &two, BoardRank: "a0"}
			r.Groups[1].Members[2].Rank = &goalRank{Known: true, HasIssue: true, IssueKey: "ACME-3", Project: "ACME", ResolvedPriority: &one, BoardRank: "a9"}
			late := r.Groups[1].PassAt.Add(2*time.Hour + 6*time.Minute)
			// #3, the staging's last merge, merges later, and so does the landing its commit ends.
			r.PullRequests[2].MergedAt = &late
			r.Landed[0].MergedAt = late
		}, "top-ranked 10% median wait 2h6m0s exceeds 2h", ""},
		{"a staging in flight makes its members ready", func(r *goalRecord) { r.Groups[1].Members = nil }, "", "3 ready pull requests; median wait 55m0s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[goalRecord](t, "goal", "week")
			tc.change(&r)
			out := checkGoal(&r, options{})
			faults := append(slices.Clone(out.failures), out.unknown...)
			if tc.fault == "" && len(faults) != 0 {
				t.Fatalf("want a pass; got %q", faults)
			}
			for _, fault := range faults {
				if !strings.Contains(fault, tc.fault) {
					t.Errorf("a fault other than %q: %q", tc.fault, fault)
				}
			}
			if tc.fault != "" && len(faults) == 0 {
				t.Errorf("want %q; got a pass: %q", tc.fault, out.summary)
			}
			if summary := strings.Join(out.summary, "\n"); !strings.Contains(summary, tc.summary) {
				t.Errorf("the report omits %q: %s", tc.summary, summary)
			}
		})
	}
}

// A group leaves a pull request out and it stays ready only for beyond_size, waits_for_cap and
// stack_not_proven (a stacked layer whose stack is not yet proved, a reason the bot gains later):
// backlog-grew.json's #4, left out at the window's last group, is ready and not merged at the end
// for each of those, and for check_not_passed it is not ready, so nothing is waiting at the end.
// Left out fact_not_read or not_judged, its readiness is unknown, since the group made no readiness
// judgement of it: never "not ready". #4 is in no other record, so whether it is in the population
// at all is unknown, and the check is UNKNOWN naming it.
func TestGoalCountsALeftOutPullRequestReadyOnlyForItsReadyReasons(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		reason, state string
	}{
		{"beyond_size", "ready"},
		{"waits_for_cap", "ready"},
		{"stack_not_proven", "ready"},
		{"check_not_passed", "not ready"},
		{"waits_for_layer", "not ready"},
		{"fact_not_read", "unknown"},
		{"not_judged", "unknown"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			t.Parallel()
			r := readFixture[goalRecord](t, "goal", "backlog-grew")
			r.Groups[1].LeftOut[0].Reason = tc.reason
			out := checkGoal(&r, options{})
			summary := strings.Join(out.summary, "\n")
			switch tc.state {
			case "ready":
				if len(out.unknown) != 0 || len(out.failures) != 1 || !strings.Contains(out.failures[0], "1 at the end") || !strings.Contains(summary, "4 ready pull requests") {
					t.Fatalf("#4 left out %s is not ready: failures %q, unknown %q, report %s", tc.reason, out.failures, out.unknown, summary)
				}
			case "not ready":
				if len(out.unknown)+len(out.failures) != 0 || !strings.Contains(summary, "3 ready pull requests") {
					t.Fatalf("#4 left out %s counts as ready: failures %q, unknown %q, report %s", tc.reason, out.failures, out.unknown, summary)
				}
			case "unknown":
				want := "#4's readiness at 2026-12-09T06:00:00Z is unknown: the latest group left it out " + tc.reason
				if len(out.failures) != 0 || len(out.unknown) != 1 || !strings.Contains(out.unknown[0], want) {
					t.Fatalf("#4 left out %s: failures %q, unknown %q; want only UNKNOWN %q", tc.reason, out.failures, out.unknown, want)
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
