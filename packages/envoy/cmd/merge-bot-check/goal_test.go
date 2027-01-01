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
		{"median-2h06m", goalWeekRecord, goalMergedAt(goalAt(3*h + 6*m)), 1, "top-ranked 10% median wait 2h6m0s exceeds 2h"},
		{"below-floor", goalWeekRecord, goalBelowFloor(0), 1, "merges a day"},
		{"backlog-grew", goalWeekRecord, goalWaiting, 1, "ready and not merged: 1 at the end, more than the 0 at the start"},
		{"cancelled-20pct", goalWeekRecord, func(r *goalRecord) {
			for i, conclusion := range []string{"success", "success", "cancelled"} {
				r.Runs = append(r.Runs, workflowRun{ID: int64(203 + i), Event: "push", Path: ".github/workflows/ci.yaml", HeadSHA: "staged-c", Attempt: 1, Status: "completed", Conclusion: conclusion, CreatedAt: goalAt(time.Duration(4+24*i) * h)})
			}
		}, 1, "1 of 5 group runs cancelled"},
		{"new-failed-test", goalWeekRecord, goalFailedTest, 1, "added failed target //tests:new"},
		{"empty-week", goalNoneReady, nil, 3, "no ready pull request"},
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
		{"judgement-order", goalWeekRecord, goalJudged(3, 4), 1, "ready and not merged: 1 at the end, more than the 0 at the start"},
		{"judgement-order-control", goalWeekRecord, goalJudged(4, 3), 0, ""},
		{"member-no-journal-row", goalWeekRecord, goalWithoutReceipt(2), 3, "#2 merged into main at 2026-12-09T07:00:00Z as commit landed-2 by " + goalBotMerger + ", and no receipt of the merge bot holds it"},
		{"partial-group-pass", goalWeekRecord, goalStopped, 0, ""},
		{"partial-group-failed-test", goalWeekRecord, goalEdits(goalStopped, goalFailedTest), 1, "added failed target //tests:new"},
		{"partial-group-run-unreadable", goalWeekRecord, goalEdits(goalStopped, goalNoStagingRun), 3, "the week's failed-test rule is UNKNOWN: staging 019b0234-1234-7000-8000-000000000001's merges #1, #2 have no readable evidence: its staging run cannot be read"},
		{"found-done-by-person", goalWeekRecord, goalFoundDoneByPerson, 1, "added failed target //tests:new"},
		{"admin-merge", goalWeekRecord, goalPersonMerge("sjawhar", goalPersonAccount), 0, ""},
		{"stack-landed", goalWeekRecord, goalEdits(goalWeekBefore(0, 90, 91, 92), func(r *goalRecord) {
			three := &r.PullRequests[2]
			three.Base, three.Stack, three.StackRead = "legion/ACME-2", &goalStack{Number: 40, Trunk: goalMainBranch}, true
			goalCommitOf(r, "landed-c").Pulls[0].Base = "legion/ACME-2"
		}), 0, ""},
		{"merged-elsewhere-counted", goalWeekRecord, goalEdits(goalWeekBefore(0, 90, 91, 92), goalLandsTwo, func(r *goalRecord) {
			three := &r.PullRequests[2]
			three.Base, three.MergeCommitSHA, three.StackRead = "legion/ACME-1", "elsewhere-3", true
		}, goalReadyThenDropped(4, goalMainBranch, nil)), 1, "merges a day 0.29 fall below the floor: 0.43"},
		{"target-elsewhere-ready", goalWeekRecord, goalEdits(goalMergedAt(goalAt(3*h+6*m)), func(r *goalRecord) {
			r.PullRequests = append(r.PullRequests, pullRequest{Number: 6, Head: goalHead(6), Base: "release/1", StackRead: true, MergedBy: "sjawhar", MergedByType: goalPersonAccount,
				CreatedAt: goalAt(20 * m), MergedAt: new(goalAt(90 * m)), MergeCommitSHA: "release-6"})
			r.Merged = append(r.Merged, 6)
			r.Groups[1].Members = append(r.Groups[1].Members, goalMember{Number: 6, Head: goalHead(6), Rank: goalRankOf(6, 1, "0")})
		}), 1, "top-ranked 10% median wait 2h6m0s exceeds 2h (1 of 3 ready pull requests)"},
		{"stack-layer-newly-ready", goalWeekRecord, goalEdits(goalWeekBefore(0, 90, 91, 92, 93), goalReadyThenDropped(7, "legion/ACME-6", &goalStack{Number: 41, Trunk: goalMainBranch})),
			1, "merges a day 0.43 fall below the floor: 0.57"},
		{"merge-commit-of-another", goalWeekRecord, goalFastForward, 0, ""},
		{"merge-by-another-app", goalWeekRecord, goalPersonMerge("sjawhar-agent[bot]", "Bot"), 3, "#5 merged into main at 2026-12-09T07:30:00Z as commit admin-c by sjawhar-agent[bot], an account of type Bot, and no receipt of the merge bot holds it"},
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

// If this test fails because it is brittle, delete it.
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

func TestGoalFromFileFailsTheStarvedTop(t *testing.T) {
	t.Parallel()
	checkGoalReplay(t, replayGoal(t, goalTopStarvedRecord(), nil), fixtureCase{"top-starved", 1, "at the hourly reading of 2026-12-09T09:00:00Z #1 has waited 4h1m0s, over 4h"})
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
	const minutes = "capture/week-minutes.json"
	record := goalWeekRecord(t)
	withMinutesPath := func(m map[string]any) { m["job_minutes_file"] = minutes }
	for _, tc := range []struct{ name, flag, supplied, recorded string }{
		{"from", "--from", "2026-12-09T06:00:00Z", "2026-12-09T05:00:00Z"},
		{"days", "--days", "6", "7"},
		{"main-ref", "--main-ref", "origin/trunk", "origin/main"},
		{"reflog ref", "--main-ref", "HEAD@{10 minutes ago}", "origin/main"},
		{"job-minutes-file", "--job-minutes-file", "other.json", minutes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := replayGoal(t, record, withMinutesPath, tc.flag, tc.supplied)
			t.Logf("exit %d, stderr %q", g.code, g.stderr)
			if g.code != 3 || !strings.Contains(g.stderr, "UNKNOWN: "+tc.flag) ||
				!strings.Contains(g.stderr, `"`+tc.supplied+`"`) || !strings.Contains(g.stderr, `"`+tc.recorded+`"`) ||
				strings.Contains(g.stdout, "PASS") {
				t.Fatalf("exit %d, want UNKNOWN naming %s, %q and %q: %s", g.code, tc.flag, tc.supplied, tc.recorded, g.report())
			}
		})
	}
	t.Run("recorded selectors", func(t *testing.T) {
		g := replayGoal(t, record, withMinutesPath,
			"--from", "2026-12-09T06:00:00+01:00", "--days", "7", "--main-ref", "origin/main", "--job-minutes-file", minutes)
		checkGoalReplay(t, g, fixtureCase{"recorded selectors", 0, "PASS: goal"})
	})
	t.Run("unrecorded job-minutes path", func(t *testing.T) {
		legacy := goalWeekRecord(t)
		legacy.JobMinutes = goalJobMinutesFor(legacy, nil)
		dir := t.TempDir()
		minutesFile := filepath.Join(dir, "week-minutes.json")
		if err := os.WriteFile(minutesFile, legacy.JobMinutes, 0o600); err != nil {
			t.Fatal(err)
		}
		want := fixtureCase{"unrecorded job-minutes path", 0, "runner job-minutes, the window: 900 over 30 runs"}
		checkGoalReplay(t, replayGoal(t, legacy, nil), want)
		saved := filepath.Join(dir, "replay.json")
		g := replayGoal(t, legacy, nil, "--job-minutes-file", minutesFile, "--record", saved)
		t.Logf("exit %d: %s", g.code, g.report())
		checkGoalReplay(t, g, want)
		data, err := os.ReadFile(saved)
		if err != nil {
			t.Fatal(err)
		}
		var replayed goalRecord
		if err := json.Unmarshal(data, &replayed); err != nil {
			t.Fatal(err)
		}
		if replayed.JobMinutesFile != minutesFile {
			t.Errorf("saved job_minutes_file = %q, want %q", replayed.JobMinutesFile, minutesFile)
		}
	})
}

func TestGoalReplayVerifiesJobMinutesFile(t *testing.T) {
	legacy := goalWeekRecord(t)
	legacy.JobMinutes = goalJobMinutesFor(legacy, nil)
	dir := t.TempDir()
	t.Chdir(dir)
	var same bytes.Buffer
	if err := json.Indent(&same, legacy.JobMinutes, "", "  "); err != nil {
		t.Fatal(err)
	}
	different := goalJobMinutesFor(legacy, func(doc *goalJobMinutesDoc) {
		doc.Windows[1].JobMinutes = new(int64(901))
	})
	for name, content := range map[string][]byte{" ": same.Bytes(), "different.json": different, "invalid.json": []byte("{")} {
		if err := os.WriteFile(name, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, path, want string
		code             int
		hasMinutes       bool
	}{
		{"different contents", "different.json", `--job-minutes-file="different.json" differs from job_minutes in --from-file="record.json"`, 3, true},
		{"missing file", "missing.json", "--job-minutes-file missing.json cannot be read", 3, true},
		{"invalid JSON", "invalid.json", "--job-minutes-file invalid.json is not JSON", 3, true},
		{"one-space filename", " ", "runner job-minutes, the window: 900 over 30 runs", 0, true},
		{"no embedded minutes", "missing.json", "runner job-minutes, the window: UNKNOWN (no --job-minutes-file was given)", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := *legacy
			if !tc.hasMinutes {
				record.JobMinutes = nil
			}
			data, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile("record.json", data, 0o600); err != nil {
				t.Fatal(err)
			}
			saved := filepath.Join(t.TempDir(), "saved.json")
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"goal", "--from-file", "record.json", "--job-minutes-file", tc.path, "--record", saved}, &stdout, &stderr)
			g := goalReplay{code: code, stdout: stdout.String(), stderr: stderr.String()}
			t.Logf("exit %d: %s", code, g.report())
			if code != 2 {
				data, err := os.ReadFile(saved)
				if err != nil {
					t.Fatal(err)
				}
				var replayed goalRecord
				if err := json.Unmarshal(data, &replayed); err != nil {
					t.Fatal(err)
				}
				// A path is saved only when replay compared that file with the recorded minutes.
				var wantPath string
				if tc.code == 0 && tc.hasMinutes {
					wantPath = tc.path
				}
				if replayed.JobMinutesFile != wantPath {
					t.Errorf("saved job_minutes_file = %q, want %q", replayed.JobMinutesFile, wantPath)
				}
				if !bytes.Equal(replayed.JobMinutes, record.JobMinutes) {
					var compact bytes.Buffer
					if err := json.Compact(&compact, replayed.JobMinutes); err != nil || !bytes.Equal(compact.Bytes(), record.JobMinutes) {
						t.Errorf("saved job_minutes changed: %s", replayed.JobMinutes)
					}
				}
			}
			checkGoalReplay(t, g, fixtureCase{tc.name, tc.code, tc.want})
		})
	}
}

func TestGoalReplayCacheSelectors(t *testing.T) {
	t.Parallel()
	record := goalWeekRecord(t)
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
	record.JobMinutesFile = "capture/week-minutes.json"
	for _, arg := range []string{
		"--from=", "--days=0", "--main-ref=", "--branch=", "--bot-login=", "--main-record-workflow=", "--job-minutes-file=",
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
		g := replayGoal(t, week(t), nil)
		want := "merges into " + branch + " on " + branch + "'s first-parent history at origin/" + branch + ": 2 in the week before, 3 in the window"
		checkGoalReplay(t, g, fixtureCase{"second operator", 0, want})
	})
	t.Run("a merge the bot does not hold is unknown", func(t *testing.T) {
		t.Parallel()
		r := week(t)
		goalWithoutReceipt(2)(r)
		want := "#2 merged into " + branch + " at 2026-12-09T07:00:00Z as commit landed-2 by " + bot + ", and no receipt of the merge bot holds it"
		checkGoalReplay(t, replayGoal(t, r, nil), fixtureCase{"no receipt", 3, want})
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
			g := replayGoal(t, week(t), goalWithoutOperator, "--branch", branch, "--bot-login", bot)
			checkGoalReplay(t, g, fixtureCase{"flags alone", 0, "merges into " + branch + " on " + branch + "'s first-parent history"})
		})
		for _, tc := range []struct {
			name, want string
			extra      []string
		}{
			{name: "with no flag at all", want: "--branch"},
			{name: "with the branch alone", want: "--bot-login", extra: []string{"--branch", branch}},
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
