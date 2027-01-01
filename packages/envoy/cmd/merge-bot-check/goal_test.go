package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

type goalReplay struct {
	code           int
	stdout, stderr string
}

func (g goalReplay) report() string { return g.stdout + g.stderr }

func (g goalReplay) faults(prefix string) []string {
	var faults []string
	for line := range strings.SplitSeq(g.stderr, "\n") {
		if fault, ok := strings.CutPrefix(line, prefix); ok {
			faults = append(faults, fault)
		}
	}
	return faults
}

func replayGoal(t *testing.T, r *goalRecord, raw func(map[string]any), extra ...string) goalReplay {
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
	args := []string{"goal", "--actions-config", "testdata/staging/actions.json", "--main-record-workflow", ".github/workflows/ci-main-record.yaml", "--from-file", path}
	code := run(t.Context(), append(args, extra...), &stdout, &stderr)
	return goalReplay{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

func checkGoalReplay(t *testing.T, g goalReplay, want fixtureCase) {
	t.Helper()
	if g.code != want.code {
		t.Fatalf("exit = %d, want %d: %s", g.code, want.code, g.report())
	}
	if pass := strings.Contains(g.stdout, "PASS"); pass != (want.code == 0) {
		t.Errorf("exit %d and PASS printed %t: %s", g.code, pass, g.stdout)
	}
	judgeGoalFaults(t, g, g.faults("FAIL: "), g.faults("UNKNOWN: "), want)
}

// judgeGoalFaults judges the FAIL and UNKNOWN lines of a replay as want's exit asks: none for a
// pass, one FAIL naming the fault for a failure, and only UNKNOWNs naming the fault for an unknown.
func judgeGoalFaults(t *testing.T, g goalReplay, failures, unknowns []string, want fixtureCase) {
	t.Helper()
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

// goalGitHubFail ends the FAIL of outcome (a) for a group GitHub tested: Dispatch records no run of
// branch for it.
func goalGitHubFail(branch string) string {
	return fmt.Sprintf("no full run tested the new %s: Dispatch records no run of %s for a staging that GitHub tested, and GitHub's runs of %s test only the targets a change affects",
		branch, branch, branch)
}

// checkGoalWeekReplay judges the replay g of the week r. Wherever goal reaches the outcomes of a
// group GitHub tested, outcome (a) fails once with goalGitHubFail, whether or not its staging run
// can be read, and the replay exits 1, also beside an UNKNOWN; the rest of the report is judged as
// want says. A week that would pass otherwise must hold that FAIL; a week judged to fail or be
// unknown before the outcomes are reached holds none. A week whose groups the build service
// tested is judged as want says.
func checkGoalWeekReplay(t *testing.T, r *goalRecord, g goalReplay, want fixtureCase) {
	t.Helper()
	if !slices.ContainsFunc(r.Stagings, func(s stagingRead) bool { return s.Tester != "build" }) {
		checkGoalReplay(t, g, want)
		return
	}
	github := goalGitHubFail(r.Branch)
	failures := g.faults("FAIL: ")
	i := slices.IndexFunc(failures, func(line string) bool { return strings.Contains(line, github) })
	switch {
	case i < 0 && want.code == 0:
		t.Fatalf("a week GitHub tested reports no FAIL %q: exit %d: %s", github, g.code, g.report())
	case i < 0:
		checkGoalReplay(t, g, want)
		return
	case g.code != 1 || strings.Contains(g.stdout, "PASS"):
		t.Fatalf("exit = %d with the FAIL %q, want 1 and no PASS: %s", g.code, github, g.report())
	}
	judgeGoalFaults(t, g, slices.Delete(failures, i, i+1), g.faults("UNKNOWN: "), want)
}

// goalOnlyGitHubFails reports whether g, a replay of a week into main, fails only outcome (a) of
// a group GitHub tested, with no other FAIL and no UNKNOWN.
func goalOnlyGitHubFails(g goalReplay) bool {
	failures := g.faults("FAIL: ")
	return g.code == 1 && len(failures) == 1 && strings.Contains(failures[0], goalGitHubFail(goalMainBranch)) && len(g.faults("UNKNOWN: ")) == 0
}

// goalFailsBesidesGitHub are the FAIL lines of g, a replay of a week into main, other than the
// FAIL of outcome (a) for a group GitHub tested.
func goalFailsBesidesGitHub(g goalReplay) []string {
	return slices.DeleteFunc(g.faults("FAIL: "), func(line string) bool { return strings.Contains(line, goalGitHubFail(goalMainBranch)) })
}

func goalJSONRow(m map[string]any, key string, i int) map[string]any {
	return m[key].([]any)[i].(map[string]any)
}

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
		{"build-week", goalBuildWeekRecord, nil, 0, goalRunAfter + "the build service's run of main at landed-c, launched 2026-12-09T07:00:30Z, passed"},
		{"build-week-median-2h06m", goalBuildWeekRecord, goalMergedAt(goalAt(3*h + 6*m)), 0, "median 2h6m0s, largest 2h6m0s (#1)"},
		{"median-2h06m", goalWeekRecord, goalMergedAt(goalAt(3*h + 6*m)), 0, "median 2h6m0s, largest 2h6m0s (#1)"},
		{"backlog-grew", goalWeekRecord, goalWaiting, 0, "ready pull requests not merged: 0 at the start; at each day's end: 1, 1, 1, 1, 1, 1, 1"},
		{"cancelled-20pct", goalWeekRecord, func(r *goalRecord) {
			for i, conclusion := range []string{"success", "success", "cancelled"} {
				r.Runs = append(r.Runs, workflowRun{ID: int64(203 + i), Event: "push", Path: ".github/workflows/ci.yaml", HeadSHA: "staged-c", Attempt: 1, Status: "completed", Conclusion: conclusion, CreatedAt: goalAt(time.Duration(4+24*i) * h)})
			}
		}, 0, "group runs cancelled: 1 of 5 (20.0%)"},
		{"new-failed-test", goalWeekRecord, goalFailedTest, 1, "added failed target //tests:new"},
		{"new-failed-test-not-on-record", goalWeekRecord, goalFailedTest, 1, "added failed target //tests:new at input key " + strings.Repeat("1", 64) + ", which is not on main's record"},
		{"new-failed-test-no-owner", goalWeekRecord, goalEdits(goalFailedTest, goalOnMainRecord("//tests:new", goalNewTestKey, "")), 1,
			"added failed target //tests:new at input key " + strings.Repeat("1", 64) + ", and main's record names no owner of its fix"},
		{"new-failed-test-on-a-later-record", goalWeekRecord, goalEdits(goalFailedTest, goalLaterMainRecord), 0,
			"new failed test on main: //tests:new at input key " + strings.Repeat("1", 64) + ", added by landed commit landed-c, the last merge of staging 019b0234-1234-7000-8000-000000000001 (#1, #2, #3), owner of its fix on main's record: ACME-9"},
		{"no-full-run-of-the-tree", goalWeekRecord, func(r *goalRecord) { r.Landed[0].EvidenceTree = "tree-other" }, 1,
			"after staging 019b0234-1234-7000-8000-000000000001's last merge, commit landed-c, no full run tested the new main"},
		{"no-full-run-pushed", goalWeekRecord, func(r *goalRecord) { r.Stagings[0].Pushes = []stagingPushRead{} }, 1,
			"after staging 019b0234-1234-7000-8000-000000000001's last merge, commit landed-c, no full run tested the new main"},
		{"empty-week", goalNoneReady, nil, 3, "no ready pull request"},
		{"earlier-ready-head", goalWeekRecord, func(r *goalRecord) {
			r.PullRequests[0].CreatedAt = goalAt(-28*h - 30*m)
			old := groupRecord{ID: "old-head", PassAt: goalAt(-150 * m), Judgement: 2, LeftOut: []goalLeftOut{},
				Members: []goalMember{{Number: 1, Head: strings.Repeat("d", 40), Rank: r.Groups[1].Members[0].Rank}}}
			r.Groups[1].Judgement = 3
			r.Groups = slices.Insert(r.Groups, 1, old)
		}, 0, "median 4h30m0s, largest 4h30m0s (#1)"},
		{"known-failure", goalWeekRecord, goalKnownFailure, 0, "new failed test on main: //tests:new at input key " + strings.Repeat("1", 64) + ", added by landed commit landed-c"},
		{"known-target-other-key", goalWeekRecord, goalEdits(goalFailedTest, goalFailingOnMain(strings.Repeat("2", 64))), 1, "//tests:new"},
		{"incomplete-record", goalWeekRecord, goalEdits(goalFailedTest, goalMainRecord(func(m *mergebotgithub.MainRecord) { m.Complete = false })), 3, "main record is incomplete"},
		{"failed-target-no-key", goalWeekRecord, goalFailedJob(goalFailedTargets()), 3, "has no failed input key"},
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
		{"judgement-order", goalWeekRecord, goalJudged(3, 4), 0, "ready pull requests not merged: 0 at the start; at each day's end: 1, 1, 1, 1, 1, 1, 1"},
		{"judgement-order-control", goalWeekRecord, goalJudged(4, 3), 0, ""},
		{"member-no-journal-row", goalWeekRecord, goalWithoutReceipt(2), 3, "#2 merged into main at 2026-12-09T07:00:00Z as commit landed-2 by " + goalBotMerger + ", and no receipt of the merge bot holds it"},
		{"partial-group-no-full-run", goalWeekRecord, goalStopped, 1,
			"after staging 019b0234-1234-7000-8000-000000000001's last merge, commit landed-2, no full run tested the new main: its staging run 201 tested tree tree-c, and the new main has tree tree-landed-2; the group merged #1, #2 of its 3 members"},
		{"partial-group-failed-test", goalWeekRecord, goalEdits(goalStopped, goalFailedTest), 1, "no full run tested the new main"},
		{"partial-group-run-unreadable", goalWeekRecord, goalEdits(goalStopped, goalNoStagingRun), 3, "outcome (b) of staging 019b0234-1234-7000-8000-000000000001 is UNKNOWN: its merges #1, #2 have no readable evidence: its staging run cannot be read"},
		{"found-done-by-person", goalWeekRecord, goalFoundDoneByPerson, 1, "added failed target //tests:new"},
		{"admin-merge", goalWeekRecord, goalPersonMerge("sjawhar", goalPersonAccount), 0, ""},
		{"stack-landed", goalWeekRecord, func(r *goalRecord) {
			three := &r.PullRequests[2]
			three.Base, three.Stack, three.StackRead = "legion/ACME-2", &goalStack{Number: 40, Trunk: goalMainBranch}, true
			goalCommitOf(r, "landed-c").Pulls[0].Base = "legion/ACME-2"
		}, 0, ""},
		{"target-elsewhere-ready", goalWeekRecord, goalEdits(goalMergedAt(goalAt(3*h+6*m)), func(r *goalRecord) {
			r.PullRequests = append(r.PullRequests, pullRequest{Number: 6, Head: goalHead(6), Base: "release/1", StackRead: true, MergedBy: "sjawhar", MergedByType: goalPersonAccount,
				CreatedAt: goalAt(20 * m), MergedAt: new(goalAt(90 * m)), MergeCommitSHA: "release-6"})
			r.Merged = append(r.Merged, 6)
			r.Groups[1].Members = append(r.Groups[1].Members, goalMember{Number: 6, Head: goalHead(6), Rank: goalRankOf(6, 1, "0")})
		}), 0, "top-ranked 10%: 1 of 3 ready pull requests; wait from the first ready head to the merge: median 2h6m0s, largest 2h6m0s (#1)"},
		{"merge-commit-of-another", goalWeekRecord, goalFastForward, 0, ""},
		{"merge-by-another-app", goalWeekRecord, goalPersonMerge("sjawhar-agent[bot]", "Bot"), 3, "#5 merged into main at 2026-12-09T07:30:00Z as commit admin-c by sjawhar-agent[bot], an account of type Bot, and no receipt of the merge bot holds it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := tc.base(t)
			if tc.edit != nil {
				tc.edit(r)
			}
			checkGoalWeekReplay(t, r, replayGoal(t, r, nil), fixtureCase{tc.name, tc.code, tc.fault})
		})
	}
}

func goalJudged(empty, beyond int64) func(*goalRecord) {
	return func(r *goalRecord) {
		r.PullRequests = append(r.PullRequests, pullRequest{Number: 4, Head: goalHead(4), Base: goalMainBranch, CreatedAt: goalAt(55 * time.Minute)})
		r.Groups = append(r.Groups,
			groupRecord{ID: "empty", PassAt: goalAt(2*time.Hour + 5*time.Second), Judgement: empty, Members: []goalMember{}, LeftOut: []goalLeftOut{}},
			groupRecord{ID: "beyond", PassAt: goalAt(2*time.Hour + time.Second), Judgement: beyond, Members: []goalMember{},
				LeftOut: []goalLeftOut{{Number: 4, Head: goalHead(4), Reason: "beyond_size", Rank: goalRankOf(4, 2, "a3")}}})
	}
}

func TestGoalReadsAKeyAbsentAndAKeySetToNull(t *testing.T) {
	t.Parallel()
	thirdMergeUnread := goalEdits(goalLandsTwo, func(r *goalRecord) { r.PullRequests[2].MergedAt = nil })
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
		{"main-record-data-null", goalEdits(goalFailedTest, func(r *goalRecord) { r.Landed[0].Publications[0].Data = nil }), nil, 3, "landed commit landed-c record: main record has no read_through"},
		{"main-record-data-absent", goalFailedTest, func(m map[string]any) { delete(goalJSONRow(goalJSONRow(m, "landed", 0), "publications", 0), "data") },
			3, "landed commit landed-c record: read main record artifact 701: artifact 701 has no recorded bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := goalWeekRecord(t)
			if tc.edit != nil {
				tc.edit(r)
			}
			checkGoalWeekReplay(t, r, replayGoal(t, r, tc.raw), fixtureCase{tc.name, tc.code, tc.fault})
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestGoalListsAFastForwardOntoAnotherMergeOutsideTheCount(t *testing.T) {
	t.Parallel()
	r := goalWeekRecord(t)
	goalFastForward(r)
	g := replayGoal(t, r, nil)
	for _, want := range []string{
		"merged in the window with a merge commit that main's first-parent history gives to another pull request, outside the count: #8 into scratch/i8778-base (commit landed-1, #1's merge)",
		"merges a day into main on main's first-parent history at origin/main, from 2026-12-09T05:00:00Z: 3, 0, 0, 0, 0, 0, 0",
	} {
		if !strings.Contains(g.stdout, want) {
			t.Errorf("the report omits %q:\n%s", want, g.stdout)
		}
	}
	if !goalOnlyGitHubFails(g) {
		t.Errorf("exit %d, unknown %q and failures %q; want only the FAIL %q", g.code, g.faults("UNKNOWN: "), g.faults("FAIL: "), goalGitHubFail(goalMainBranch))
	}
}

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
func TestGoalJudgesTheWaitsWhenOnlyTheCountIsUnplaced(t *testing.T) {
	t.Parallel()
	r := goalBuildWeekRecord(t)
	goalMergedAt(goalAt(3*time.Hour + 6*time.Minute))(r)
	goalAddCommit(r, goalPushAt("d1d1d1d1d1d1", goalAt(24*time.Hour)))
	g := replayGoal(t, r, nil)
	report := g.report()
	for _, want := range []string{
		"top-ranked 10%: 1 of 3 ready pull requests; wait from the first ready head to the merge: median 2h6m0s, largest 2h6m0s (#1)",
		"UNKNOWN: commit d1d1d1d1d1d1 (committed 2026-12-10T05:00:00Z) on main's first-parent history at origin/main is the merge commit of no pull request",
		"merges a day: UNKNOWN (main's first-parent history does not place every merge into main)",
		"ready pull requests not merged: 0 at the start; at each day's end: 0, 0, 0, 0, 0, 0, 0",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("the report omits %q:\n%s", want, report)
		}
	}
	if g.code != 3 || strings.Contains(report, "the population is UNKNOWN") || strings.Contains(report, "FAIL: ") {
		t.Errorf("exit %d; want 3, the waits reported and no FAIL:\n%s", g.code, report)
	}
}

// goalLaterMainRecord adds a main record published after the week's landing whose failing_on_main
// row names the new failed test and the owner of its fix: a failure goes on main's record after the
// merge that adds it.
func goalLaterMainRecord(r *goalRecord) {
	later := r.Landed[0].Publications[0]
	later.Publication.ID, later.Publication.CreatedAt = 703, goalAt(7*time.Hour)
	later.Data = json.RawMessage(`{"version":1,"repository":"acme/widgets","read_from":"2026-12-01T00:00:00Z","read_through":"2026-12-09T11:59:00Z","complete":true,"confirmed_flaky":[],` +
		`"failing_on_main":[{"target":"//tests:new","input_key":"` + goalNewTestKey + `","since_run":205,"owner":"ACME-9"}]}`)
	r.Landed[0].Publications = append(r.Landed[0].Publications, later)
}

// The report of a recorded week gives the numbers a hand count of the record gives. The week is over
// every limit the goal judged before v155: its top-ranked pull request waits 5h30m, one stays ready
// and not merged, one build-service run in five ended with no result, and the week before merged
// more a day. The build service tested the week's group, and its run of main after the last merge
// passed, so both outcomes hold and the week passes.
func TestGoalReportsTheNumbersAHandCountGives(t *testing.T) {
	t.Parallel()
	r := goalBuildWeekRecord(t)
	goalMergedAt(goalAt(6*time.Hour + 30*time.Minute))(r)
	goalWaiting(r)
	// Four more build-service runs of pushes in the week; the one that ended with no result is not a
	// cancelled run, and is counted on its own line.
	for i, outcome := range []string{"passed", "passed", "none", "passed"} {
		r.Stagings[0].Pushes = append(r.Stagings[0].Pushes, stagingPushRead{N: 2 + i, IntendedAt: goalAt(time.Duration(4+24*i) * time.Hour), Build: goalServiceRun(outcome)})
	}
	for _, number := range []int{92, 93, 94} {
		goalAddCommit(r, goalCommitAt(number, goalAt(-7*24*time.Hour+time.Duration(number-89)*time.Minute)))
	}
	g := replayGoal(t, r, func(m map[string]any) { m["merged_before"] = []int{90, 91, 92, 93, 94} })
	const want = `merges a day into main on main's first-parent history at origin/main, from 2026-12-09T05:00:00Z: 3, 0, 0, 0, 0, 0, 0
window 2026-12-09T05:00:00Z to 2026-12-16T05:00:00Z: 4 ready pull requests; 0 take their rank from another of their records, their first ready record having none
top-ranked 10%: 1 of 4 ready pull requests; wait from the first ready head to the merge: median 5h30m0s, largest 5h30m0s (#1)
ready pull requests not merged: 0 at the start; at each day's end: 1, 1, 1, 1, 1, 1, 1
group runs cancelled: 0 of 5 (0.0%)
build-service group runs that ended with no result: 1 of 5 (20.0%)
landed through the merge journal: staging 019b0234-1234-7000-8000-000000000001 merged #1, #2, #3; its last commit landed-c
after staging 019b0234-1234-7000-8000-000000000001's last merge, commit landed-c, a full run tested the new main: the build service's run of main at landed-c, launched 2026-12-09T11:30:30Z, passed
new failed tests on main: none
PASS: goal
`
	if g.code != 0 || g.stdout != want || g.stderr != "" {
		t.Fatalf("exit %d, stdout:\n%s\nstderr:\n%s\nwant exit 0, no stderr and stdout:\n%s", g.code, g.stdout, g.stderr, want)
	}
}

// A week with no ready pull request reads UNKNOWN, and its report still gives the numbers it has.
func TestGoalReportsTheNumbersOfAWeekWithNoReadyPullRequest(t *testing.T) {
	t.Parallel()
	g := replayGoal(t, goalNoneReady(t), nil)
	const want = `merges a day into main on main's first-parent history at origin/main, from 2026-12-09T05:00:00Z: 0, 0, 0, 0, 0, 0, 0
window 2026-12-09T05:00:00Z to 2026-12-16T05:00:00Z: 0 ready pull requests; 0 take their rank from another of their records, their first ready record having none
group runs cancelled: 0 of 1 (0.0%)
`
	if g.code != 3 || g.stdout != want || g.stderr != "UNKNOWN: the window has no ready pull request\n" {
		t.Fatalf("exit %d, stdout:\n%s\nstderr:\n%s\nwant exit 3, the one UNKNOWN and stdout:\n%s", g.code, g.stdout, g.stderr, want)
	}
}

// A week whose top-ranked pull request waits the whole week passes when both outcomes hold. The
// wait counts only the top-ranked pull requests that merged; #1, still waiting ready at the
// window's end, is named as waiting, not given a wait.
func TestGoalFromFileReportsTheStarvedTop(t *testing.T) {
	t.Parallel()
	g := replayGoal(t, goalTopStarvedRecord(), nil)
	checkGoalReplay(t, g, fixtureCase{"top-starved", 0, "PASS: goal"})
	for _, want := range []string{
		"merges a day into main on main's first-parent history at origin/main, from 2026-12-09T05:00:00Z: 120, 120, 120, 120, 120, 100, 0",
		"top-ranked 10%: 71 of 701 ready pull requests; wait from the first ready head to the merge, of the 70 merged: median 50m0s, largest 50m0s (#100); waiting ready, not merged: #1",
		"ready pull requests not merged: 1 at the start; at each day's end: 1, 1, 1, 1, 1, 1, 1",
		"group runs cancelled: 0 of 70 (0.0%)",
		"new failed tests on main: none",
	} {
		if !strings.Contains(g.stdout, want) {
			t.Errorf("the report omits %q:\n%s", want, g.stdout)
		}
	}
}

func TestGoalRefusesTheJobMinutesFlag(t *testing.T) {
	t.Parallel()
	g := replayGoal(t, goalWeekRecord(t), nil, "--job-minutes-file", "minutes.json")
	if g.code != 2 || strings.Contains(g.stdout, "PASS") {
		t.Fatalf("exit %d: %s; want exit 2, --job-minutes-file being no flag of goal", g.code, g.report())
	}
}

func TestGoalHelpNamesTheTwoOutcomes(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"goal", "--help"}, &stdout, &stderr); code != 0 {
		t.Fatalf("help exit %d: %s%s", code, &stdout, &stderr)
	}
	help := stdout.String() + stderr.String()
	for _, want := range []string{"with no limit", "Only two outcomes decide", "a full run tested the new branch", "with an owner of its fix", "no ready pull request"} {
		if !strings.Contains(help, want) {
			t.Errorf("help omits %q: %s", want, help)
		}
	}
	for _, absent := range []string{"job-minutes", "at most 2 hours", "20%"} {
		if strings.Contains(help, absent) {
			t.Errorf("help gives %q: %s", absent, help)
		}
	}
}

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
			code := run(t.Context(), []string{"goal", "--actions-config", "testdata/staging/actions.json", "--main-record-workflow", ".github/workflows/ci-main-record.yaml", "--repo", "acme/widgets", "--branch", goalMainBranch, "--bot-login", goalBotMerger, "--from", tc.from, "--github-api", "http://127.0.0.1:1"}, &stdout, &stderr)
			if code != tc.code {
				t.Fatalf("--from %s exit=%d, want %d: %s%s", tc.from, code, tc.code, &stdout, &stderr)
			}
			if tc.code == 2 && !strings.Contains(stderr.String(), "RFC 3339") {
				t.Errorf("--from %s refusal does not name RFC 3339: %s", tc.from, &stderr)
			}
		})
	}
}

func TestGoalReplaySelectors(t *testing.T) {
	t.Parallel()
	record := goalBuildWeekRecord(t)
	for _, tc := range []struct{ name, flag, supplied, recorded string }{
		{"from", "--from", "2026-12-09T06:00:00Z", "2026-12-09T05:00:00Z"},
		{"days", "--days", "6", "7"},
		{"main-ref", "--main-ref", "origin/trunk", "origin/main"},
		{"reflog ref", "--main-ref", "HEAD@{10 minutes ago}", "origin/main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := replayGoal(t, record, nil, tc.flag, tc.supplied)
			t.Logf("exit %d, stderr %q", g.code, g.stderr)
			if g.code != 3 || !strings.Contains(g.stderr, "UNKNOWN: "+tc.flag) ||
				!strings.Contains(g.stderr, `"`+tc.supplied+`"`) || !strings.Contains(g.stderr, `"`+tc.recorded+`"`) ||
				strings.Contains(g.stdout, "PASS") {
				t.Fatalf("exit %d, want UNKNOWN naming %s, %q and %q: %s", g.code, tc.flag, tc.supplied, tc.recorded, g.report())
			}
		})
	}
	t.Run("recorded selectors", func(t *testing.T) {
		g := replayGoal(t, record, nil, "--from", "2026-12-09T06:00:00+01:00", "--days", "7", "--main-ref", "origin/main")
		checkGoalReplay(t, g, fixtureCase{"recorded selectors", 0, "PASS: goal"})
	})
}

func TestGoalReplayCacheSelectors(t *testing.T) {
	t.Parallel()
	record := goalBuildWeekRecord(t)
	record.MainCacheWorkflow, record.MainCacheJob = "trunk-tests.yml", "Verify trunk"
	for _, tc := range []struct {
		name string
		args []string
		code int
		want string
	}{
		{"matching pair", []string{"--main-cache-workflow", "trunk-tests.yml", "--main-cache-job", "Verify trunk"}, 0, "PASS: goal"},
		{"matching workflow", []string{"--main-cache-workflow", "trunk-tests.yml"}, 0, "PASS: goal"},
		{"matching job", []string{"--main-cache-job", "Verify trunk"}, 0, "PASS: goal"},
		{"different workflow", []string{"--main-cache-workflow", "other.yml"}, 3, `--main-cache-workflow="other.yml" differs from recorded "trunk-tests.yml"`},
		{"different job", []string{"--main-cache-job", "Verify other"}, 3, `--main-cache-job="Verify other" differs from recorded "Verify trunk"`},
		{"empty workflow", []string{"--main-cache-workflow="}, 2, "--main-cache-workflow"},
		{"empty job", []string{"--main-cache-job="}, 2, "--main-cache-job"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := replayGoal(t, record, nil, tc.args...)
			t.Logf("exit %d: %s", g.code, g.report())
			if tc.code == 2 {
				checkReplayUsage(t, tc.want, g.code, g.report())
				return
			}
			checkGoalReplay(t, g, fixtureCase{tc.name, tc.code, tc.want})
		})
	}
}

func TestGoalReplayInvalidSelectors(t *testing.T) {
	t.Parallel()
	record := goalWeekRecord(t)
	for _, arg := range []string{
		"--from=", "--days=0", "--main-ref=", "--branch=", "--bot-login=", "--main-record-workflow=",
	} {
		t.Run(arg, func(t *testing.T) {
			name, _, _ := strings.Cut(arg, "=")
			g := replayGoal(t, record, nil, arg)
			checkReplayUsage(t, name, g.code, g.report())
		})
	}
}

func TestGoalReplayActionsConfigMismatch(t *testing.T) {
	t.Parallel()
	record := goalWeekRecord(t)
	verdict := record.Actions.VerdictJob
	if verdict == "" {
		t.Fatal("control: the week's record names no verdict job to leave out")
	}
	// The merge bot reads only its own names, so the settings differ by leaving one out.
	record.Actions.VerdictJob = ""
	path := filepath.Join(t.TempDir(), "other-actions.json")
	settings, err := json.Marshal(record.Actions)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, settings, 0o600); err != nil {
		t.Fatal(err)
	}
	g := replayGoal(t, goalWeekRecord(t), nil, "--actions-config", path)
	t.Logf("exit %d: %s", g.code, g.stderr)
	for _, want := range []string{"UNKNOWN: --actions-config differs from the recorded Actions settings", "VerdictJob:" + verdict} {
		if g.code != 3 || !strings.Contains(g.stderr, want) {
			t.Errorf("exit %d, want UNKNOWN with %q: %s", g.code, want, g.report())
		}
	}
}

func checkReplayUsage(t *testing.T, flag string, code int, text string) {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(text), "\n")
	t.Logf("exit %d: %s", code, lines[len(lines)-1])
	if code != 2 || !strings.HasPrefix(text, flag+" ") || strings.Contains(text, "PASS:") {
		t.Fatalf("exit %d, want usage error naming %s: %s", code, flag, text)
	}
}

func TestGoalMainRefRefusesAnOption(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{"-x", "--output=written"} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"goal", "--actions-config", "testdata/staging/actions.json", "--main-record-workflow", ".github/workflows/ci-main-record.yaml", "--repo", "acme/widgets", "--branch", goalMainBranch, "--bot-login", goalBotMerger, "--from", "2026-12-09T05:00:00Z", "--main-ref", ref, "--github-api", "http://127.0.0.1:1"}, &stdout, &stderr)
		if code != 2 || !strings.Contains(stderr.String(), "--main-ref") {
			t.Errorf("--main-ref %s exit=%d, want 2 naming --main-ref: %s%s", ref, code, &stdout, &stderr)
		}
	}
}

func goalLeftOutUnranked(r *goalRecord) {
	r.Groups[1].LeftOut = []goalLeftOut{{Number: 1, Head: r.Groups[1].Members[0].Head, Reason: "beyond_size"}}
	r.Groups[1].Members = r.Groups[1].Members[1:]
}

// If this test fails because it is brittle, delete it.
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
			r.PullRequests[2].MergedAt = &late
			r.Landed[0].MergedAt = late
		}, "", "top-ranked 10%: 1 of 3 ready pull requests; wait from the first ready head to the merge: median 2h6m0s, largest 2h6m0s (#3)"},
		{"a staging in flight makes its members ready", func(r *goalRecord) { r.Groups[1].Members = nil }, "", "3 ready pull requests; wait from the first ready head to the merge: median 55m0s, largest 55m0s (#1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := goalWeekRecord(t)
			tc.change(r)
			g := replayGoal(t, r, nil)
			faults := append(goalFailsBesidesGitHub(g), g.faults("UNKNOWN: ")...)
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

// If this test fails because it is brittle, delete it.
func TestGoalCountsALeftOutPullRequestReadyOnlyForItsReadyReasons(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		reason, ownReadiness, state string
	}{
		{"beyond_size", "", "ready"},
		{"cooling_down", "", "ready"},
		{"waits_for_cap", "", "not ready"},
		{"stack_not_proven", "", "unknown"},
		{"stack_not_proven", "ready", "ready"},
		{"stack_not_proven", "ci_ok_not_passed", "not ready"},
		{"stack_not_proven", "left_staging", "not ready"},
		{"stack_not_proven", "fact_not_read", "unknown"},
		{"check_not_passed", "", "not ready"},
		{"waits_for_layer", "", "not ready"},
		{"fact_not_read", "", "unknown"},
		{"github_silent", "", "unknown"},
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
			failures, unknowns := goalFailsBesidesGitHub(g), g.faults("UNKNOWN: ")
			switch tc.state {
			case "ready":
				if len(unknowns)+len(failures) != 0 || !strings.Contains(g.stdout, "at each day's end: 1, 1, 1, 1, 1, 1, 1") || !strings.Contains(g.stdout, "4 ready pull requests") {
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

// goalForOperator remakes a week for a second operator: another branch to merge into and another
// merge bot. Every expected string in the tests below is built from these two values.
func goalForOperator(r *goalRecord, branch, bot string) *goalRecord {
	for i := range r.PullRequests {
		pr := &r.PullRequests[i]
		if pr.Base == goalMainBranch {
			pr.Base = branch
		}
		if pr.MergedBy == goalBotMerger {
			pr.MergedBy = bot
		}
		if pr.Stack != nil && pr.Stack.Trunk == goalMainBranch {
			pr.Stack.Trunk = branch
		}
	}
	for i := range r.MainHistory.Commits {
		for j := range r.MainHistory.Commits[i].Pulls {
			if pull := &r.MainHistory.Commits[i].Pulls[j]; pull.Base == goalMainBranch {
				pull.Base = branch
			}
		}
	}
	r.MainHistory.Ref = "origin/" + branch
	r.Branch, r.BotLogin = branch, bot
	return r
}

// goalWithoutOperator is a record taken before the checker recorded the branch and the bot.
func goalWithoutOperator(m map[string]any) {
	delete(m, "branch")
	delete(m, "bot_login")
}

func TestGoalJudgesTheOperatorsBranchAndMergeBot(t *testing.T) {
	t.Parallel()
	const branch, bot = "release/stable", "widget-delivery[bot]"
	const otherBranch, otherBot = "trunk", "acme-release[bot]"
	week := func(t *testing.T) *goalRecord { return goalForOperator(goalWeekRecord(t), branch, bot) }
	t.Run("the week passes and the report names the branch", func(t *testing.T) {
		t.Parallel()
		r := week(t)
		g := replayGoal(t, r, nil)
		want := "merges a day into " + branch + " on " + branch + "'s first-parent history at origin/" + branch + ", from 2026-12-09T05:00:00Z: 3, 0, 0, 0, 0, 0, 0"
		checkGoalWeekReplay(t, r, g, fixtureCase{"second operator", 0, want})
	})
	t.Run("a merge the bot does not hold is unknown", func(t *testing.T) {
		t.Parallel()
		r := week(t)
		goalWithoutReceipt(2)(r)
		want := "#2 merged into " + branch + " at 2026-12-09T07:00:00Z as commit landed-2 by " + bot + ", and no receipt of the merge bot holds it"
		checkGoalWeekReplay(t, r, replayGoal(t, r, nil), fixtureCase{"no receipt", 3, want})
	})
	t.Run("a flag that differs from the record is unknown", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, want string
			extra      []string
		}{
			{name: "branch", want: "--branch", extra: []string{"--branch", otherBranch}},
			{name: "bot login", want: "--bot-login", extra: []string{"--bot-login", otherBot}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				g := replayGoal(t, week(t), nil, tc.extra...)
				if g.code != 3 || !strings.Contains(g.stderr, tc.want) || strings.Contains(g.stdout, "PASS") {
					t.Fatalf("exit %d: %s; want exit 3 naming %s", g.code, g.report(), tc.want)
				}
			})
		}
	})
	t.Run("a record without them", func(t *testing.T) {
		t.Parallel()
		t.Run("takes the flags", func(t *testing.T) {
			t.Parallel()
			r := week(t)
			g := replayGoal(t, r, goalWithoutOperator, "--branch", branch, "--bot-login", bot)
			checkGoalWeekReplay(t, r, g, fixtureCase{"flags alone", 0, "merges a day into " + branch + " on " + branch + "'s first-parent history"})
		})
		t.Run("with the branch alone, takes the merge bot from its receipts", func(t *testing.T) {
			t.Parallel()
			r := week(t)
			g := replayGoal(t, r, goalWithoutOperator, "--branch", branch)
			checkGoalWeekReplay(t, r, g, fixtureCase{"branch alone", 0, "merges a day into " + branch + " on " + branch + "'s first-parent history"})
		})
		t.Run("with the branch alone, a merge no receipt holds names the merge bot its receipts give", func(t *testing.T) {
			t.Parallel()
			r := week(t)
			goalWithoutReceipt(2)(r)
			want := "#2 merged into " + branch + " at 2026-12-09T07:00:00Z as commit landed-2 by " + bot + ", and no receipt of the merge bot holds it"
			checkGoalWeekReplay(t, r, replayGoal(t, r, goalWithoutOperator, "--branch", branch), fixtureCase{"no receipt, no bot login", 3, want})
		})
		for _, tc := range []struct {
			name, want string
			extra      []string
		}{
			{name: "with no flag at all", want: "--branch"},
			{name: "with the bot alone", want: "--branch", extra: []string{"--bot-login", bot}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				g := replayGoal(t, week(t), goalWithoutOperator, tc.extra...)
				if g.code != 3 || !strings.Contains(g.stderr, tc.want) || strings.Contains(g.stdout, "PASS") {
					t.Fatalf("exit %d: %s; want exit 3 naming %s", g.code, g.report(), tc.want)
				}
			})
		}
	})
}
