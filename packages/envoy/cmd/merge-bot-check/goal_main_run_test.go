package main

import (
	"testing"
	"time"
)

const (
	goalWeekStaging = "019b0234-1234-7000-8000-000000000001"
	// goalNoRunAfter is the start of each FAIL of outcome (a) for the week's group, whose last merge
	// made commit landed-c at 2026-12-09T07:00:00Z.
	goalNoRunAfter = "after staging " + goalWeekStaging + "'s last merge, commit landed-c, no full run tested the new main: "
	goalRunAfter   = "after staging " + goalWeekStaging + "'s last merge, commit landed-c, a full run tested the new main: "
)

// goalBuildRun is a build-service run as Dispatch's staging route gives it, with a result of
// outcome, or with no result yet where outcome is empty.
func goalBuildRun(outcome, reason string) map[string]any {
	run := map[string]any{"jobs": []any{map[string]any{
		"name": "mbb-main-plan", "run": "mbb-main-plan", "role": "plan", "part": 0, "manager_uid": "uid-plan", "end": "complete", "objects": []any{},
	}}, "result": nil}
	if outcome != "" {
		run["result"] = map[string]any{"outcome": outcome, "reason": reason, "recorded_at": "2026-12-09T08:00:00Z"}
	}
	return run
}

// goalMainRun is one entry of a staging's main_runs: the bot's run of main at commit, launched at
// intended.
func goalMainRun(commit, intended, outcome, reason string) map[string]any {
	return map[string]any{"commit": commit, "intended_at": intended, "build": goalBuildRun(outcome, reason)}
}

// goalTestedBy makes the week's one group a group that tester tested. A group the build service
// tested holds its build-service run on its push, launched a minute after the staging started, and
// the runs of main Dispatch records; main_runs is left out where mainRuns is nil.
func goalTestedBy(tester string, mainRuns []any) func(map[string]any) {
	return func(m map[string]any) {
		staging := goalJSONRow(m, "stagings", 0)
		staging["tester"] = tester
		push := staging["pushes"].([]any)[0].(map[string]any)
		delete(staging, "main_runs")
		delete(push, "build")
		if tester != "build" {
			return
		}
		push["run"] = 0
		push["intended_at"] = "2026-12-09T06:06:00Z"
		push["build"] = goalBuildRun("passed", "")
		if mainRuns != nil {
			staging["main_runs"] = mainRuns
		}
	}
}

// After each group's last merge, a full run must test the new main: the build service's run of
// main at the commit that merge made, launched at or after it, with a result. Dispatch's staging
// route records those runs for a group the build service tested. It records none for a group
// GitHub tested, and GitHub's runs of main test only the targets a change affects, so such a
// group fails. A run of main that is still running, or that Dispatch's record does not hold, is
// UNKNOWN.
func TestGoalJudgesTheBuildServicesRunOfTheNewMain(t *testing.T) {
	t.Parallel()
	const after, before = "2026-12-09T07:00:30Z", "2026-12-09T06:59:00Z"
	for _, tc := range []struct {
		name string
		edit func(*goalRecord)
		raw  func(map[string]any)
		code int
		line string
	}{
		{name: "github-tested-group", raw: goalTestedBy("github", nil), code: 1,
			line: goalNoRunAfter + "Dispatch records no run of main for a staging that GitHub tested, and GitHub's runs of main test only the targets a change affects"},
		{name: "github-run-before-the-last-merge", edit: func(r *goalRecord) { r.Landed[0].Evidence.Run.CreatedAt = r.Landed[0].MergedAt.Add(-time.Hour) },
			raw: goalTestedBy("github", nil), code: 1,
			line: goalNoRunAfter + "Dispatch records no run of main for a staging that GitHub tested, and GitHub's runs of main test only the targets a change affects"},
		{name: "build-run-of-main-after-the-merge-passed", raw: goalTestedBy("build", []any{goalMainRun("landed-c", after, "passed", "")}), code: 0,
			line: goalRunAfter + "the build service's run of main at landed-c, launched 2026-12-09T07:00:30Z, passed"},
		{name: "build-run-of-main-at-the-merge-time", raw: goalTestedBy("build", []any{goalMainRun("landed-c", "2026-12-09T07:00:00Z", "passed", "")}), code: 0,
			line: goalRunAfter + "the build service's run of main at landed-c, launched 2026-12-09T07:00:00Z, passed"},
		{name: "build-run-of-main-before-the-merge", raw: goalTestedBy("build", []any{goalMainRun("landed-c", before, "passed", "")}), code: 1,
			line: goalNoRunAfter + "the build service's run of main at landed-c launched at 2026-12-09T06:59:00Z, before the merge at 2026-12-09T07:00:00Z"},
		{name: "build-run-of-main-at-another-commit", raw: goalTestedBy("build", []any{goalMainRun("landed-d", after, "passed", "")}), code: 1,
			line: goalNoRunAfter + "Dispatch records no run of main at landed-c"},
		{name: "build-no-run-of-main", raw: goalTestedBy("build", []any{}), code: 1,
			line: goalNoRunAfter + "Dispatch records no run of main at landed-c"},
		{name: "build-run-of-main-with-no-result", raw: goalTestedBy("build", []any{goalMainRun("landed-c", after, "none", "job mbb-main-plan is lost")}), code: 1,
			line: goalNoRunAfter + "the build service's run of main at landed-c, launched 2026-12-09T07:00:30Z, ended with no result (job mbb-main-plan is lost)"},
		{name: "build-run-of-main-still-running", raw: goalTestedBy("build", []any{goalMainRun("landed-c", after, "", "")}), code: 3,
			line: "the build service's run of main at landed-c, launched 2026-12-09T07:00:30Z, has no result yet"},
		{name: "build-runs-of-main-unread", raw: goalTestedBy("build", nil), code: 3,
			line: "Dispatch's staging record holds no main_runs for staging " + goalWeekStaging + ", which the build service tested, so its runs of main were not read"},
		{name: "build-two-runs-of-main", raw: goalTestedBy("build", []any{goalMainRun("landed-c", after, "passed", ""), goalMainRun("landed-c", "2026-12-09T07:10:00Z", "failed", "")}), code: 3,
			line: "Dispatch records 2 runs of main at landed-c with a result, not one"},
		// A failed run of main still tested the new main; goal does not read which tests failed, so
		// outcome (b) is UNKNOWN, never a pass.
		{name: "build-run-of-main-failed", raw: goalTestedBy("build", []any{goalMainRun("landed-c", after, "failed", "")}), code: 3,
			line: "the build service's run of main at landed-c failed, and goal does not read that run's failed tests or main's failure document"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := goalWeekRecord(t)
			if tc.edit != nil {
				tc.edit(r)
			}
			checkGoalReplay(t, replayGoal(t, r, tc.raw), fixtureCase{tc.name, tc.code, tc.line})
		})
	}
}
