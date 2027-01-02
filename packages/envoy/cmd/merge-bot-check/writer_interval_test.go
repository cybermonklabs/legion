package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

var (
	acmeAdmin = &runActor{Login: "acme-admin", ID: 7001}
	acmeDev   = &runActor{Login: "acme-dev", ID: 7002}
)

func findings(output string) int {
	n := 0
	for line := range strings.Lines(output) {
		if strings.HasPrefix(line, "FAIL: ") || strings.HasPrefix(line, "UNKNOWN: ") {
			n++
		}
	}
	return n
}

func beforeWrite(r *writerRecord) { r.RulesetHistory = r.RulesetHistory[1:] }

func rolledBackAt(cutover, rollback string) func(*writerRecord) {
	return func(r *writerRecord) {
		r.RulesetHistory[0].UpdatedAt = at(cutover)
		back := writerRulesetVersion{VersionID: 3, UpdatedAt: at(rollback), State: r.RulesetHistory[1].State}
		r.RulesetHistory = slices.Insert(r.RulesetHistory, 0, back)
	}
}

// otherAppMerge merges #112 with no journal row, by another App, on a head that holds no bot check.
func otherAppMerge(r *writerRecord) {
	insertBelow(r, sha("c107"), sha("c1b2"), "2026-12-22T08:00:00Z", "2026-12-22T08:00:00Z", "pr_merge")
	r.Merges[sha("c1b2")] = []writerPull{mergedPull(112, sha("a112"), sha("c1b2"), "2026-12-22T08:00:00Z", otherBot)}
	r.Checks[sha("a112")] = []writerCheckRun{}
}

func ordinaryMergesOnly(r *writerRecord) {
	r.Journal = []writerJournalRow{}
	otherAppMerge(r)
}

type writerIntervalCase struct {
	name  string
	edit  func(*writerRecord)
	code  int
	fault string
}

func writerIntervalCases() []writerIntervalCase {
	return []writerIntervalCase{
		{"interval-pass", nil, 0, "main: 6 commits from 2026-12-22T01:00:00Z until 2026-12-23T01:00:00Z"},
		{"agent-merge-under-standing-success-passes", nil, 0, "within the known limit, from the cutover's write: commit " + sha("c107") + " (#107, merged by legion-implementer[bot] at 2026-12-23T00:05:00Z), under merge-bot success (check run 9207, posted 2026-12-23T00:04:58Z)"},
		{"admin-merge-passes", nil, 0, "admin's merge, from the cutover's write: commit " + sha("c111") + " (#111, merged by acme-admin at 2026-12-22T06:00:00Z)"},
		{"admin-direct-push-passes", nil, 0, "admin's push, from the cutover's write: commit " + sha("d0d1") + " (no pull request's merge, pushed by acme-admin at 2026-12-22T07:00:00Z)"},
		{"app-merge-no-row-no-success", func(r *writerRecord) { r.Checks[sha("a107")] = []writerCheckRun{} }, 1,
			"commit " + sha("c107") + " on main (#107, merged by legion-implementer[bot] at 2026-12-23T00:05:00Z) has no journal row, and no merge-bot success of App 5341240 stood on #107's head " + sha("a107") + " when it merged"},
		{"app-merge-no-row-success-replaced", func(r *writerRecord) {
			r.Checks[sha("a107")] = append(r.Checks[sha("a107")], botRun(9208, "failure", "2026-12-23T00:04:59Z"))
		}, 1, "commit " + sha("c107") + " on main (#107, merged by legion-implementer[bot] at 2026-12-23T00:05:00Z) has no journal row, and no merge-bot success of App 5341240 stood on #107's head " + sha("a107") + " when it merged"},
		{"known-limit-replacement-started-after-main-update", func(r *writerRecord) {
			run := botRun(9208, "failure", "2026-12-23T00:05:01Z")
			r.Checks[sha("a107")] = append(r.Checks[sha("a107")], run)
		}, 0, "under merge-bot success (check run 9207"},
		{"success-before-read", func(r *writerRecord) { r.Checks[sha("a102")][0].StartedAt = at("2026-12-22T01:59:00Z") }, 1,
			"#102's merge-bot success (check run 9102) was posted at 2026-12-22T01:59:00Z, before its row read main at 2026-12-22T02:00:00.25Z"},
		{"read-main-not-held", func(r *writerRecord) {
			r.Journal[1].Action, r.Journal[1].MainBefore = "success_posted", sha("c102")
		}, 1, "the row of #104 read main at " + sha("c102") + ", which main no longer held: " + sha("c103") + " replaced it at 2026-12-22T02:00:06Z, before the row's write at 2026-12-22T03:00:00.4Z"},
		{"found-done-other-head", func(r *writerRecord) {
			r.Merges[sha("c104")][0].Head.SHA = sha("a1f4")
			r.Checks[sha("a1f4")] = []writerCheckRun{botRun(9204, "success", "2026-12-22T03:00:00Z")}
		}, 1, "found done: #104 merged at " + sha("a1f4") + ", not at " + sha("a104") + ", the head its group tested"},
		{"found-done-on-an-admin-merge-passes", func(r *writerRecord) {
			insertBelow(r, sha("c104"), sha("c1b1"), "2026-12-22T02:30:00Z", "2026-12-22T02:30:00Z", "pr_merge")
			r.Merges[sha("c1b1")] = []writerPull{mergedPull(110, sha("a110"), sha("c1b1"), "2026-12-22T02:30:00Z", acmeAdmin)}
		}, 0, "admin's merge, from the cutover's write: commit " + sha("c1b1") + " (#110, merged by acme-admin at 2026-12-22T02:30:00Z)"},
		{"found-done-other-parent", func(r *writerRecord) { r.Journal[1].MainBefore = sha("c102") }, 1,
			"found done: #104's squash commit " + sha("c104") + " is on " + sha("c103") + ", which holds the bot's merge of #103 (" + sha("c103") + ") above " + sha("c102") + ", the commit its row read"},
		{"journaled-merge-by-admin-passes", func(r *writerRecord) { r.Merges[sha("c102")][0].MergedBy = acmeAdmin }, 0,
			"bot merge: #102 at " + sha("a102") + " onto " + sha("0a0a") + ", merged 2026-12-22T02:00:05Z, 4s after its merge-bot success (check run 9102), layer 1 of 2 of #102+#103"},
		{"other-app-merge-outside-known-limit", otherAppMerge, 1, otherAppMergeFault},
		{"non-admin-push-outside-known-limit", func(r *writerRecord) {
			insertBelow(r, sha("c107"), sha("e0f1"), "2026-12-22T08:00:00Z", "2026-12-22T08:00:00Z", "push")
			r.Activity[slices.IndexFunc(r.Activity, func(a mainUpdate) bool { return a.After == sha("e0f1") })].Actor = acmeDev
			r.Merges[sha("e0f1")] = []writerPull{}
			r.Permissions["acme-dev"] = "write"
		}, 1, "commit " + sha("e0f1") + " on main (no pull request's merge, pushed by acme-dev at 2026-12-22T08:00:00Z) has no journal row, and from the cutover's write a push by acme-dev (write permission) is neither a merge within the known limit nor an admin's through the bypass"},
		{"before-write-ordinary-merge-not-a-violation", func(r *writerRecord) {
			beforeWrite(r)
			ordinaryMergesOnly(r)
		}, 0, "merge that main's rules allowed, before the cutover's write: commit " + sha("c1b2") + " (#112, merged by sjawhar-agent[bot] at 2026-12-22T08:00:00Z)"},
		{"after-rollback-ordinary-merge-not-a-violation", func(r *writerRecord) {
			rolledBackAt("2026-12-20T01:00:00Z", "2026-12-22T00:30:00Z")(r)
			ordinaryMergesOnly(r)
		}, 0, "merge that main's rules allowed, after a rollback of the cutover: commit " + sha("c1b2") + " (#112, merged by sjawhar-agent[bot] at 2026-12-22T08:00:00Z)"},
		{"before-write-bot-merge-fails", beforeWrite, 1,
			"commit " + sha("c102") + " on main (#102, merged by legion-implementer[bot] at 2026-12-22T02:00:05Z) is a merge by the bot before the cutover's write, when the bot merges nothing"},
		{"after-rollback-bot-merge-fails", rolledBackAt("2026-12-20T01:00:00Z", "2026-12-22T00:30:00Z"), 1,
			"commit " + sha("c102") + " on main (#102, merged by legion-implementer[bot] at 2026-12-22T02:00:05Z) is a merge by the bot after a rollback of the cutover, when the bot merges nothing"},
		{"rollback-write-inside-interval", rolledBackAt("2026-12-22T01:00:00Z", "2026-12-22T05:00:00Z"), 0,
			"admin's merge, after a rollback of the cutover: commit " + sha("c111") + " (#111, merged by acme-admin at 2026-12-22T06:00:00Z)"},
		{"success-standing-at-interval-end", func(r *writerRecord) {
			r.Checks[sha("a106")] = append(r.Checks[sha("a106")], botRun(9108, "success", "2026-12-22T05:00:00Z"))
		}, 1, "a merge-bot success from App 5341240 (check run 9108, posted 2026-12-22T05:00:00Z) stands at the interval's end on #106's head " + sha("a106") + ", which the bot is not merging"},
		{"history-unreadable", func(r *writerRecord) { r.Main = nil }, 3, "origin/main's first-parent history was not read"},
		{"check-runs-unreadable", func(r *writerRecord) { delete(r.Checks, sha("a102")) }, 3, "merge-bot check runs at #102's merged head " + sha("a102") + " were not read"},
		{"known-limit-check-runs-unreadable", func(r *writerRecord) { delete(r.Checks, sha("a107")) }, 3, "merge-bot check runs at #107's merged head " + sha("a107") + " were not read"},
		{"ruleset-history-unreadable", func(r *writerRecord) { r.RulesetHistory = nil }, 3, "ruleset 12331919's version history was not read"},
		{"ruleset-history-starts-in-interval", func(r *writerRecord) {
			r.RulesetHistory = r.RulesetHistory[:1]
			r.RulesetHistory[0].UpdatedAt = at("2026-12-22T02:30:00Z")
		}, 3, "ruleset 12331919's history holds no version from before 2026-12-22T02:00:05Z, when " + sha("c102") + " landed"},
		{"ruleset-version-unread", func(r *writerRecord) { r.RulesetHistory[0].State = nil }, 3, "version 2 of ruleset 12331919: its state was not read"},
		{"admin-permission-unread", func(r *writerRecord) { delete(r.Permissions, "acme-admin") }, 3,
			"the repository permission of acme-admin, who made commit " + sha("c111") + " on main, was not read"},
		{"read-before-interval-end", func(r *writerRecord) { r.ReadAt = at("2026-12-23T00:59:00Z") }, 3, "the reading began at 2026-12-23T00:59:00Z, before the interval's end"},
	}
}

func writerIntervalSoleFaults() []writerIntervalCase {
	return []writerIntervalCase{
		{"ruleset-version-empty-state", func(r *writerRecord) {
			r.RulesetHistory[0].State = json.RawMessage(`{}`)
			ordinaryMergesOnly(r)
		}, 3, "version 2 of ruleset 12331919: its state holds no rules"},
		{"known-limit-success-after-main-update", func(r *writerRecord) {
			landAt(r, sha("c107"), "2026-12-23T00:04:59Z")
			run := &r.Checks[sha("a107")][0]
			run.StartedAt, run.CompletedAt = at("2026-12-23T00:05:00Z"), atp("2026-12-23T00:05:00Z")
		}, 1, "commit " + sha("c107") + " on main (#107, merged by legion-implementer[bot] at 2026-12-23T00:05:00Z) has no journal row, and no merge-bot success of App 5341240 stood on #107's head " + sha("a107") + " when it merged: main took it at 2026-12-23T00:04:59Z"},
		{"known-limit-success-completed-after-main-update", func(r *writerRecord) {
			r.Checks[sha("a107")][0].CompletedAt = atp("2026-12-23T00:05:01Z")
		}, 1, "commit " + sha("c107") + " on main (#107, merged by legion-implementer[bot] at 2026-12-23T00:05:00Z) has no journal row, and no merge-bot success of App 5341240 stood on #107's head " + sha("a107") + " when it merged: main took it at 2026-12-23T00:05:00Z"},
		{"known-limit-replacement-completion-unreadable", func(r *writerRecord) {
			run := botRun(9208, "failure", "2026-12-23T00:04:59Z")
			run.CompletedAt = nil
			r.Checks[sha("a107")] = append(r.Checks[sha("a107")], run)
		}, 3, ""},
		{"known-limit-replacement-completed-after-main-update", func(r *writerRecord) {
			run := botRun(9208, "failure", "2026-12-23T00:04:59Z")
			run.CompletedAt = atp("2026-12-23T00:05:10Z")
			r.Checks[sha("a107")] = append(r.Checks[sha("a107")], run)
		}, 1, "no merge-bot success of App 5341240 stood on #107's head"},
		{"known-limit-replacement-still-in-progress", func(r *writerRecord) {
			run := botRun(9208, "", "2026-12-23T00:04:59Z")
			run.Status, run.CompletedAt = "in_progress", nil
			r.Checks[sha("a107")] = append(r.Checks[sha("a107")], run)
		}, 1, "no merge-bot success of App 5341240 stood on #107's head"},
		{"open-at-end-merged-after-success-stands", func(r *writerRecord) {
			r.Until = at("2026-12-23T00:04:59Z")
			pull := r.Merges[sha("c107")][0]
			pull.CreatedAt, pull.ClosedAt = atp("2026-12-22T23:00:00Z"), atp("2026-12-23T00:05:00Z")
			pull.UpdatedAt, pull.Head.Ref = pull.ClosedAt, "topic"
			r.PullHistory = map[int]writerPullHistory{107: {
				Timeline: []writerPullEvent{{ID: 1071, Event: "merged", CreatedAt: *pull.ClosedAt}},
				Activity: []repoActivity{{ID: 1072, Before: strings.Repeat("0", 40), After: sha("a107"), Ref: "refs/heads/topic", Timestamp: *pull.CreatedAt, ActivityType: "branch_creation"}},
			}}
			r.ClosedPulls = append(r.ClosedPulls, pull)
		}, 1, "a merge-bot success from App 5341240 (check run 9207, posted 2026-12-23T00:04:58Z) stands at the interval's end on #107's head " + sha("a107") + ", which the bot is not merging"},
		{"cutover-second-merge-judged-from-write", func(r *writerRecord) {
			ordinaryMergesOnly(r)
			r.RulesetHistory[0].UpdatedAt = at("2026-12-22T08:00:00Z")
		}, 1, otherAppMergeFault},
		{"bot-user-with-admin-permission-not-an-admin", func(r *writerRecord) {
			otherAppMerge(r)
			r.Permissions["sjawhar-agent[bot]"] = "admin"
		}, 1, otherAppMergeFault},
		{"rollback-second-merge-judged-from-write", func(r *writerRecord) {
			rolledBackAt("2026-12-22T07:30:00Z", "2026-12-22T08:00:00Z")(r)
			ordinaryMergesOnly(r)
		}, 1, otherAppMergeFault},
	}
}

var otherAppMergeFault = "commit " + sha("c1b2") + " on main (#112, merged by sjawhar-agent[bot] at 2026-12-22T08:00:00Z) has no journal row, and no merge-bot success of App 5341240 stood on #112's head " + sha("a112") + " when it merged: main took it at 2026-12-22T08:00:00Z"

func runIntervalCase(t *testing.T, tc writerIntervalCase) string {
	t.Helper()
	r := readFixture[writerRecord](t, "writer", "interval-pass")
	if tc.edit != nil {
		tc.edit(&r)
	}
	code, text := runWriter(t, r)
	checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
	return text
}

func TestWriterIntervalFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range writerIntervalCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runIntervalCase(t, tc)
		})
	}
	for _, tc := range writerIntervalSoleFaults() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if text := runIntervalCase(t, tc); findings(text) != 1 {
				t.Errorf("%d findings, want only %q: %s", findings(text), tc.fault, text)
			}
		})
	}
}

func TestWriterIntervalCutoverEvidenceFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, omit, fault string
		code              int
	}{
		{name: "complete-state", code: 1, fault: "#107, merged by " + otherBot.Login},
		{name: "missing-conditions", omit: "conditions", code: 3},
		{name: "missing-enforcement", omit: "enforcement", code: 3},
		{name: "missing-required-check-parameters", omit: "parameters", code: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[map[string]any](t, "writer", "interval-pass")
			r["journal"] = []any{}
			merge := r["merges"].(map[string]any)[sha("c107")].([]any)[0].(map[string]any)
			merge["merged_by"] = otherBot
			update := r["main_activity"].([]any)[0].(map[string]any)
			update["actor"] = otherBot
			r["checks"].(map[string]any)[sha("a107")] = []any{}
			version := r["ruleset_history"].([]any)[0].(map[string]any)
			version["updated_at"] = "2026-12-22T08:00:00Z"
			state := version["state"].(map[string]any)
			switch tc.omit {
			case "":
			case "parameters":
				delete(state["rules"].([]any)[0].(map[string]any), tc.omit)
			default:
				delete(state, tc.omit)
			}
			code, text := runWriter(t, r)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
			if n := findings(text); n != 1 {
				t.Errorf("writer reports %d findings, want one: %s", n, text)
			}
		})
	}
}

// cutoverDay is the interval fixture in the form the run line records it: the UTC day
// 2026-12-22, which the cutover's write at 01:00 opens, with the merge of #107 within the known
// limit moved inside the day.
func cutoverDay(r *writerRecord) {
	r.Day, r.From, r.Until = "2026-12-22", at("2026-12-22T00:00:00Z"), at("2026-12-23T00:00:00Z")
	commitOf(r, sha("c107")).CommittedAt = at("2026-12-22T23:05:00Z")
	r.Merges[sha("c107")][0].MergedAt = atp("2026-12-22T23:05:00Z")
	landAt(r, sha("c107"), "2026-12-22T23:05:00Z")
	run := &r.Checks[sha("a107")][0]
	run.StartedAt, run.CompletedAt = at("2026-12-22T23:04:58Z"), atp("2026-12-22T23:04:59Z")
}

// mergedBy makes actor the one who merged commit's pull request, in GitHub's pull request and in
// the branch's activity log.
func mergedBy(r *writerRecord, commit string, actor *runActor) {
	r.Merges[commit][0].MergedBy = actor
	r.Activity[slices.IndexFunc(r.Activity, func(a mainUpdate) bool { return a.After == commit })].Actor = actor
}

// mergeOutside merges #112 at 08:00 with no journal row, by actor, with runs as the bot check
// runs on its head.
func mergeOutside(r *writerRecord, actor *runActor, runs ...writerCheckRun) {
	insertBelow(r, sha("c107"), sha("c1b2"), "2026-12-22T08:00:00Z", "2026-12-22T08:00:00Z", "pr_merge")
	r.Merges[sha("c1b2")] = []writerPull{mergedPull(112, sha("a112"), sha("c1b2"), "2026-12-22T08:00:00Z", actor)}
	mergedBy(r, sha("c1b2"), actor)
	r.Checks[sha("a112")] = append([]writerCheckRun{}, runs...)
}

// TestWriterCutoverDayFromFile replays a day as c-writer's run line reads it, writer --repo R
// --day D, from the cutover's write. Each fault of the check's negative control fails, a day whose
// history or check runs cannot be read is UNKNOWN, and each route that the check allows passes and
// is listed.
func TestWriterCutoverDayFromFile(t *testing.T) {
	t.Parallel()
	standing := botRun(9212, "success", "2026-12-22T07:59:58Z")
	for _, tc := range []writerIntervalCase{
		{"day-after-cutover-passes", nil, 0, "main: 6 commits on 2026-12-22"},
		{"bot-merge-with-row-and-success", func(r *writerRecord) { r.Journal[1].Action = "success_posted" }, 0,
			"bot merge: #104 at " + sha("a104") + " onto " + sha("c103") + ", merged 2026-12-22T03:00:03Z, 3s after its merge-bot success (check run 9104)"},
		{"merge-found-done-at-tested-head", nil, 0,
			"found done: #104 at " + sha("a104") + " onto " + sha("c103") + ", merged 2026-12-22T03:00:03Z, 3s after its merge-bot success (check run 9104)"},
		{"merge-found-done-by-another-actor", func(r *writerRecord) { mergedBy(r, sha("c104"), acmeDev) }, 0,
			"found done: #104 at " + sha("a104") + " onto " + sha("c103") + ", merged 2026-12-22T03:00:03Z, 3s after its merge-bot success (check run 9104)"},
		{"stack-merged-in-stack-order", nil, 0,
			"bot merge: #103 at " + sha("a103") + " onto " + sha("c102") + ", merged 2026-12-22T02:00:06Z, 5s after its merge-bot success (check run 9103), layer 2 of 2 of #102+#103"},
		{"human-admin-merge-through-bypass", nil, 0,
			"admin's merge, from the cutover's write: commit " + sha("c111") + " (#111, merged by acme-admin at 2026-12-22T06:00:00Z)"},
		{"human-admin-push-through-bypass", nil, 0,
			"admin's push, from the cutover's write: commit " + sha("d0d1") + " (no pull request's merge, pushed by acme-admin at 2026-12-22T07:00:00Z)"},
		{"app-merge-within-known-limit", nil, 0,
			"within the known limit, from the cutover's write: commit " + sha("c107") + " (#107, merged by legion-implementer[bot] at 2026-12-22T23:05:00Z), under merge-bot success (check run 9207, posted 2026-12-22T23:04:58Z)"},
		{"auto-merge-within-known-limit", func(r *writerRecord) {
			mergedBy(r, sha("c107"), acmeDev)
			r.Permissions["acme-dev"] = "write"
		}, 0, "within the known limit, from the cutover's write: commit " + sha("c107") + " (#107, merged by acme-dev at 2026-12-22T23:05:00Z), under merge-bot success (check run 9207, posted 2026-12-22T23:04:58Z)"},
		{"other-app-merge-within-known-limit", func(r *writerRecord) { mergeOutside(r, otherBot, standing) }, 0,
			"within the known limit, from the cutover's write: commit " + sha("c1b2") + " (#112, merged by sjawhar-agent[bot] at 2026-12-22T08:00:00Z), under merge-bot success (check run 9212, posted 2026-12-22T07:59:58Z)"},
		{"success-on-merged-head-at-day-end", func(r *writerRecord) {
			r.Checks[sha("a105")] = slices.DeleteFunc(r.Checks[sha("a105")], withoutRun(9106))
			pull := &r.Merges[sha("c111")][0]
			pull.Number, pull.Head.SHA = 105, sha("a105")
			r.OpenPulls = slices.DeleteFunc(r.OpenPulls, func(p writerPull) bool { return p.Number == 105 })
		}, 0, "admin's merge, from the cutover's write: commit " + sha("c111") + " (#105, merged by acme-admin at 2026-12-22T06:00:00Z)"},

		{"app-merge-without-row-or-success", func(r *writerRecord) { r.Checks[sha("a107")] = []writerCheckRun{} }, 1,
			"commit " + sha("c107") + " on main (#107, merged by legion-implementer[bot] at 2026-12-22T23:05:00Z) has no journal row, and no merge-bot success of App 5341240 stood on #107's head " + sha("a107") + " when it merged: main took it at 2026-12-22T23:05:00Z"},
		{"other-actor-merge-outside-bypass-and-known-limit", func(r *writerRecord) { mergeOutside(r, otherBot) }, 1, otherAppMergeFault},
		{"other-actor-push-outside-bypass", func(r *writerRecord) {
			insertBelow(r, sha("c107"), sha("e0f1"), "2026-12-22T08:00:00Z", "2026-12-22T08:00:00Z", "push")
			r.Activity[slices.IndexFunc(r.Activity, func(a mainUpdate) bool { return a.After == sha("e0f1") })].Actor = acmeDev
			r.Merges[sha("e0f1")] = []writerPull{}
			r.Permissions["acme-dev"] = "write"
		}, 1, "commit " + sha("e0f1") + " on main (no pull request's merge, pushed by acme-dev at 2026-12-22T08:00:00Z) has no journal row, and from the cutover's write a push by acme-dev (write permission) is neither a merge within the known limit nor an admin's through the bypass"},
		{"stack-layer-merged-as-merge-commit", func(r *writerRecord) { commitOf(r, sha("c103")).Parents = []string{sha("c102"), sha("d0d0")} }, 1,
			"#103's squash commit " + sha("c103") + " has 2 parents, not one"},
		{"known-limit-merge-as-merge-commit", func(r *writerRecord) { commitOf(r, sha("c107")).Parents = []string{sha("d0d1"), sha("d0d0")} }, 1,
			"commit " + sha("c107") + " on main (#107, merged by legion-implementer[bot] at 2026-12-22T23:05:00Z) has no journal row and 2 parents: from the cutover's write a merge within the known limit is one squash commit with one parent"},
		{"stack-layers-out-of-stack-order", func(r *writerRecord) { slices.Reverse(r.Journal[0].Layers) }, 1,
			"#103's squash commit " + sha("c103") + " is on " + sha("c102") + ", which holds the bot's merge of #102 (" + sha("c102") + ") above " + sha("0a0a") + ", the commit its row read"},
		{"success-stands-at-day-end-on-unmerged-head", func(r *writerRecord) {
			r.Checks[sha("a106")] = append(r.Checks[sha("a106")], botRun(9108, "success", "2026-12-22T05:00:00Z"))
		}, 1, "a merge-bot success from App 5341240 (check run 9108, posted 2026-12-22T05:00:00Z) stands at the day's end on #106's head " + sha("a106") + ", which the bot is not merging"},
		{"bot-merge-before-cutover", beforeWrite, 1,
			"commit " + sha("c102") + " on main (#102, merged by legion-implementer[bot] at 2026-12-22T02:00:05Z) is a merge by the bot before the cutover's write, when the bot merges nothing"},

		{"history-unreadable", func(r *writerRecord) { r.Main = nil }, 3, "origin/main's first-parent history was not read"},
		{"activity-unreadable", func(r *writerRecord) { r.Activity = nil }, 3, "main's activity log was not read"},
		{"ruleset-history-unreadable", func(r *writerRecord) { r.RulesetHistory = nil }, 3, "ruleset 12331919's version history was not read"},
		{"bot-merge-check-runs-unreadable", func(r *writerRecord) { delete(r.Checks, sha("a102")) }, 3,
			"merge-bot check runs at #102's merged head " + sha("a102") + " were not read"},
		{"known-limit-check-runs-unreadable", func(r *writerRecord) { delete(r.Checks, sha("a107")) }, 3,
			"merge-bot check runs at #107's merged head " + sha("a107") + " were not read"},
		{"other-actor-check-runs-unreadable", func(r *writerRecord) {
			mergeOutside(r, otherBot)
			delete(r.Checks, sha("a112"))
		}, 3, "merge-bot check runs at #112's merged head " + sha("a112") + " were not read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[writerRecord](t, "writer", "interval-pass")
			cutoverDay(&r)
			if tc.edit != nil {
				tc.edit(&r)
			}
			code, text := runWriter(t, r, "--repo", "acme/widgets", "--day", "2026-12-22")
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
		})
	}
}

// trainSession writes the merge-bot session's record as --session reads it, with merges as the
// times of the train's merges for each UTC day.
func trainSession(t *testing.T, merges map[string][]string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"train_merges": merges})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "session.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// withTrainMerges is the record r holding the merge-bot session's record with merges as the
// train's merges of each day, or holding no session's record where merges is nil.
func withTrainMerges(t *testing.T, r writerRecord, merges map[string][]string) map[string]any {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	delete(m, "session")
	if merges != nil {
		m["session"] = map[string]any{"train_merges": merges}
	}
	return m
}

// TestWriterTrainMergesFromSession replays the cutover's day with the merge-bot session's record,
// which gives the times of the train's merges for each day, from the train's own log. None may be
// between the cutover's write and a way back. A day from the write that the record does not give,
// or a record that was not read, is UNKNOWN; a day before the write needs no record.
func TestWriterTrainMergesFromSession(t *testing.T) {
	t.Parallel()
	const listed = "the train's merges on 2026-12-22, from the merge-bot session's record: "
	for _, tc := range []struct {
		name    string
		edit    func(*writerRecord)
		merges  map[string][]string
		code    int
		message string
	}{
		{name: "train-merge-before-the-write-passes", merges: map[string][]string{"2026-12-22": {"2026-12-22T00:30:00Z"}},
			message: listed + "2026-12-22T00:30:00Z, before the cutover's write"},
		{name: "no-train-merge-passes", merges: map[string][]string{"2026-12-22": {}}, message: listed + "none"},
		{name: "train-merge-after-a-way-back-passes", edit: rolledBackAt("2026-12-22T01:00:00Z", "2026-12-22T05:00:00Z"),
			merges:  map[string][]string{"2026-12-22": {"2026-12-22T06:00:00Z"}},
			message: listed + "2026-12-22T06:00:00Z, after a rollback of the cutover"},
		{name: "train-merge-from-the-write-fails", merges: map[string][]string{"2026-12-22": {"2026-12-22T00:30:00Z", "2026-12-22T09:00:00Z"}}, code: 1,
			message: "FAIL: the merge-bot session's record gives a merge of the train at 2026-12-22T09:00:00Z, from the cutover's write: between the cutover and a way back the train merges nothing"},
		{name: "train-merges-of-the-day-not-given", merges: map[string][]string{"2026-12-21": {}}, code: 3,
			message: "UNKNOWN: the merge-bot session's record gives no times of the train's merges on 2026-12-22, a day from the cutover's write"},
		{name: "train-merge-under-another-day", merges: map[string][]string{"2026-12-22": {"2026-12-23T00:30:00Z"}}, code: 3,
			message: "UNKNOWN: the merge-bot session's record lists a merge of the train at 2026-12-23T00:30:00Z under 2026-12-22, another day"},
		{name: "train-merges-under-no-day", merges: map[string][]string{"2026-12-22": {}, "Tuesday": {}}, code: 3,
			message: `UNKNOWN: the merge-bot session's record gives the train's merges under "Tuesday", which is no UTC day YYYY-MM-DD`},
		{name: "session-not-read", code: 3,
			message: "UNKNOWN: the merge-bot session's record was not read, so the train's merges on 2026-12-22, a day from the cutover's write, are unknown"},
		// The control: a day wholly before the cutover's write needs no session's record.
		{name: "day-before-the-write-needs-no-session", edit: func(r *writerRecord) {
			beforeWrite(r)
			ordinaryMergesOnly(r)
		}, message: "PASS: writer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[writerRecord](t, "writer", "interval-pass")
			cutoverDay(&r)
			if tc.edit != nil {
				tc.edit(&r)
			}
			code, text := runWriter(t, withTrainMerges(t, r, tc.merges), "--repo", "acme/widgets", "--day", "2026-12-22")
			checkResult(t, fixtureCase{tc.name, tc.code, tc.message}, code, text)
			if tc.code != 0 && findings(text) != 1 {
				t.Errorf("%d findings, want only %q: %s", findings(text), tc.message, text)
			}
		})
	}
	t.Run("session-refused-on-replay", func(t *testing.T) {
		t.Parallel()
		r := readFixture[writerRecord](t, "writer", "interval-pass")
		path := trainSession(t, map[string][]string{"2026-12-22": {}})
		code, text := runWriter(t, withTrainMerges(t, r, map[string][]string{"2026-12-22": {}, "2026-12-23": {}}), "--session", path)
		checkResult(t, fixtureCase{"session-refused-on-replay", 2, "--session applies to a live run, not to --from-file"}, code, text)
	})
}

func TestWriterIntervalFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		args    []string
		message string
	}{
		{"from-without-until", []string{"--from", "2026-12-09T05:00:00Z"}, "writer requires --day YYYY-MM-DD, or --from and --until in RFC 3339"},
		{"until-without-from", []string{"--until", "2026-12-10T05:00:00Z"}, "writer requires --day YYYY-MM-DD, or --from and --until in RFC 3339"},
		{"day-and-interval", []string{"--day", "2026-12-09", "--from", "2026-12-09T05:00:00Z", "--until", "2026-12-10T05:00:00Z"}, "writer takes --day or --from and --until, not both"},
		{"until-before-from", []string{"--from", "2026-12-10T05:00:00Z", "--until", "2026-12-09T05:00:00Z"}, "--until must come after --from"},
		{"from-not-rfc3339", []string{"--from", "2026-12-09", "--until", "2026-12-10T05:00:00Z"}, "--from must be RFC 3339"},
		{"day-not-a-date", []string{"--day", "2026-12-09T05:00:00Z"}, "--day must be YYYY-MM-DD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{"writer", "--repo", "acme/widgets"}, tc.args...), &stdout, &stderr)
			if code != 2 || !strings.Contains(stderr.String(), tc.message) {
				t.Fatalf("exit=%d, want 2 with %q: %s%s", code, tc.message, &stdout, &stderr)
			}
		})
	}
}

func TestWriterReplayIntervalSelectors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, fixture, flag, supplied string
		recorded                      []string
	}{
		{"day", "interval-pass", "--day", "2026-12-22", []string{"2026-12-22T01:00:00Z", "2026-12-23T01:00:00Z"}},
		{"from", "interval-pass", "--from", "2026-12-22T02:00:00Z", []string{"2026-12-22T01:00:00Z"}},
		{"until", "interval-pass", "--until", "2026-12-23T02:00:00Z", []string{"2026-12-23T01:00:00Z"}},
		{"legacy day", "day-pass", "--day", "2026-12-21", []string{"2026-12-22"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := readFixture[writerRecord](t, "writer", tc.fixture)
			code, output := runWriter(t, record, tc.flag, tc.supplied)
			t.Logf("exit %d: %s", code, output)
			checkResult(t, fixtureCase{tc.name, 3, "UNKNOWN: " + tc.flag}, code, output)
			for _, want := range append(tc.recorded, tc.supplied) {
				if !strings.Contains(output, want) {
					t.Errorf("exit %d, output omits %q: %s", code, want, output)
				}
			}
		})
	}
	t.Run("recorded interval", func(t *testing.T) {
		record := readFixture[writerRecord](t, "writer", "interval-pass")
		code, output := runWriter(t, record, "--from", "2026-12-22T02:00:00+01:00", "--until", "2026-12-23T01:00:00Z")
		checkResult(t, fixtureCase{"recorded interval", 0, "PASS: writer"}, code, output)
	})
	t.Run("recorded day", func(t *testing.T) {
		record := readFixture[writerRecord](t, "writer", "day-pass")
		code, output := runWriter(t, record, "--day", "2026-12-22")
		checkResult(t, fixtureCase{"recorded day", 0, "PASS: writer"}, code, output)
		code, output = runWriter(t, record, "--from", "2026-12-22T00:00:00Z", "--until", "2026-12-23T00:00:00Z")
		checkResult(t, fixtureCase{"recorded day as interval", 0, "PASS: writer"}, code, output)
	})
}

func TestWriterReplayInvalidSelectors(t *testing.T) {
	t.Parallel()
	fixture := readFixture[writerRecord](t, "writer", "day-pass")
	for _, arg := range []string{
		"--day=", "--from=", "--until=", "--main-ref=", "--branch=", "--merge-bot-check=",
		"--ruleset-id=0", "--merge-bot-app-id=0",
	} {
		t.Run(arg, func(t *testing.T) {
			name, _, _ := strings.Cut(arg, "=")
			code, text := runWriter(t, fixture, arg)
			checkReplayUsage(t, name, code, text)
		})
	}
}

func TestWriterLiveIntervalReadsPhaseAndActors(t *testing.T) {
	dir, commits := writerRepo(t, "2026-12-08T10:00:00Z", "2026-12-09T06:00:00Z", "2026-12-09T23:30:00Z", "2026-12-10T01:00:00Z")
	base, push, agent, merge := commits[0], commits[1], commits[2], commits[3]
	t.Setenv("BUILD_WORKSPACE_DIRECTORY", dir)
	// The operator this live read is made for: its own repository, branch, ruleset and App, and the
	// GitHub user its merges show.
	widgets := writerTarget{
		Branch:    "release/stable",
		RulesetID: 7462,
		AppID:     903,
		Check:     "queue approval",
	}
	const widgetsBot = "widget-delivery[bot]"
	rulesetPath := fmt.Sprintf("/repos/acme/widgets/rulesets/%d", widgets.RulesetID)
	bot := map[string]any{"login": widgetsBot, "id": 90102}
	admin := map[string]any{"login": "acme-admin", "id": 7001}
	requiring := func(context string, app int) map[string]any {
		return map[string]any{
			"id": widgets.RulesetID, "target": "branch", "enforcement": "active",
			"conditions":    map[string]any{"ref_name": map[string]any{"include": []any{"refs/heads/" + widgets.Branch}, "exclude": []any{}}},
			"bypass_actors": []any{map[string]any{"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "always"}},
			"rules": []any{map[string]any{"type": "required_status_checks", "parameters": map[string]any{
				"required_status_checks": []any{map[string]any{"context": context, "integration_id": app}},
			}}},
		}
	}
	version := func(id int, updated string) map[string]any {
		return map[string]any{"version_id": id, "actor": map[string]any{"id": 5074378, "type": "User"}, "updated_at": updated}
	}
	states := map[string]map[string]any{"1": requiring("ci", 15368), "2": requiring(widgets.Check, int(widgets.AppID))}
	pull := func(number int, head, commit, mergedAt string) map[string]any {
		return map[string]any{"number": number, "head": map[string]any{"sha": head}, "merged_at": mergedAt, "merge_commit_sha": commit, "merged_by": bot}
	}
	pulls := map[string][]any{
		merge: {pull(13, sha("a013"), merge, "2026-12-10T01:00:00Z")},
		agent: {pull(12, sha("a012"), agent, "2026-12-09T23:30:00Z")},
		push:  {},
		base:  {},
	}
	success := func(id int64, head, at string) map[string]any {
		return map[string]any{"total_count": 1, "check_runs": []any{map[string]any{"id": id, "name": widgets.Check, "status": "completed", "conclusion": "success", "head_sha": head, "started_at": at, "completed_at": at, "app": map[string]any{"id": widgets.AppID}}}}
	}
	encode := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	const pullsPath = "/repos/acme/widgets/pulls"
	const timelinePath = "/repos/acme/widgets/issues/14/timeline"
	const commitsPath = "/repos/acme/widgets/commits/"
	endpointHead, laterHead := sha("a014"), sha("a114")
	endpointSuccess := fmt.Sprintf("a %s success from App %d (check run 140, posted 2026-12-10T03:00:00Z) stands at the interval's end on #14's head %s, which the bot is not merging", widgets.Check, widgets.AppID, endpointHead)
	timelineEvent := func(id int, event, created string) map[string]any {
		return map[string]any{"id": id, "event": event, "created_at": created}
	}
	refActivity := func(id int, before, after, timestamp, kind string) map[string]any {
		return map[string]any{"id": id, "ref": "refs/heads/topic", "before": before, "after": after, "timestamp": timestamp, "activity_type": kind}
	}
	serveEndpoint := func(head, created, updated, closed string, activity []any, events ...map[string]any) func(http.ResponseWriter, *http.Request) bool {
		state := "open"
		var closedAt any
		if closed != "" {
			state = "closed"
			closedAt = closed
		}
		pull := map[string]any{
			"number": 14, "state": state, "created_at": created, "updated_at": updated, "closed_at": closedAt, "merged_at": nil,
			"head": map[string]any{"sha": head, "ref": "topic", "repo": map[string]any{"full_name": "acme/widgets"}},
		}
		return func(w http.ResponseWriter, r *http.Request) bool {
			switch path, q := r.URL.Path, r.URL.Query(); {
			case path == pullsPath && q.Get("state") == state:
				list := []any{pull}
				if state == "closed" {
					if q.Get("sort") != "updated" || q.Get("direction") != "desc" {
						t.Errorf("closed pull requests read as %s, not newest update first", r.URL.RawQuery)
					}
					list = append(list, map[string]any{
						"number": 15, "state": "closed", "head": map[string]any{"sha": sha("a015")},
						"created_at": "2026-12-09T10:00:00Z", "closed_at": "2026-12-10T04:00:00Z", "updated_at": "2026-12-10T04:30:00Z", "merged_at": nil,
					})
				}
				encode(w, list)
			case path == pullsPath+"/14":
				encode(w, pull)
			case path == timelinePath:
				encode(w, append([]map[string]any{}, events...))
			case path == "/repos/acme/widgets/activity" && q.Get("ref") == "refs/heads/topic":
				encode(w, orEmpty(activity))
			case path == commitsPath+endpointHead+"/check-runs":
				encode(w, success(140, endpointHead, "2026-12-10T03:00:00Z"))
			case path == commitsPath+laterHead+"/check-runs":
				encode(w, map[string]any{"total_count": 0, "check_runs": []any{}})
			default:
				return false
			}
			return true
		}
	}
	const (
		opened      = "2026-12-10T02:00:00Z"
		beforeEnd   = "2026-12-10T04:45:00Z"
		afterEnd    = "2026-12-10T05:05:00Z"
		closedAtSix = "2026-12-10T06:00:00Z"
	)
	firstClose := timelineEvent(1401, "closed", beforeEnd)
	finalClose := timelineEvent(1403, "closed", closedAtSix)
	unmoved := []any{refActivity(1404, strings.Repeat("0", 40), endpointHead, opened, "branch_creation")}
	moved := append([]any{refActivity(1405, endpointHead, laterHead, afterEnd, "push")}, unmoved...)
	cutover := []any{version(3, "2026-12-10T05:00:00Z"), version(2, "2026-12-09T05:00:00Z"), version(1, "2026-11-01T00:00:00Z")}
	for _, tc := range []struct {
		name, broken, message string
		code                  int
		versions              []any
		serve                 func(http.ResponseWriter, *http.Request) bool
		stops                 bool
		stage                 bool
	}{
		{name: "pass", message: "admin's push, from the cutover's write: commit " + push, versions: cutover},
		{name: "before-write", message: fmt.Sprintf("commit %s on %s (#13, merged by %s at 2026-12-10T01:00:00Z) is a merge by the bot before the cutover's write", merge, widgets.Branch, widgetsBot), code: 1, versions: cutover[2:], stage: true},
		{name: "history-unreadable", broken: rulesetPath + "/history", message: "HTTP 403", code: 3, versions: cutover},
		{name: "version-unreadable", broken: rulesetPath + "/history/2", message: "HTTP 403", code: 3, versions: cutover},
		{name: "permission-unreadable", broken: "/repos/acme/widgets/collaborators/acme-admin/permission", message: "HTTP 403", code: 3, versions: cutover},
		{name: "cutover-version-without-rules", message: fmt.Sprintf("version 2 of ruleset %d: its state holds no rules", widgets.RulesetID), code: 3, versions: cutover, stops: true,
			serve: func(w http.ResponseWriter, r *http.Request) bool {
				switch r.URL.Path {
				case rulesetPath + "/history":
					if r.URL.Query().Get("page") == "1" {
						w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?page=2>; rel="next"`, r.Host, r.URL.Path))
						encode(w, cutover[:1])
						return true
					}
					encode(w, cutover[1:])
				case rulesetPath + "/history/2":
					state := maps.Clone(states["2"])
					delete(state, "rules")
					read := version(2, "2026-12-09T05:00:00Z")
					read["state"] = state
					encode(w, read)
				default:
					return false
				}
				return true
			}},
		{name: "check-run-count-above-list", message: fmt.Sprintf("GitHub counts 2 %s check runs of App %d at %s, but its list holds 1", widgets.Check, widgets.AppID, sha("a012")), code: 3, versions: cutover, stops: true,
			serve: func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/repos/acme/widgets/commits/"+sha("a012")+"/check-runs" {
					return false
				}
				runs := success(120, sha("a012"), "2026-12-09T23:29:58Z")
				runs["total_count"] = 2
				encode(w, runs)
				return true
			}},
		{name: "open-at-end-success-stands", message: endpointSuccess, code: 1, versions: cutover,
			serve: serveEndpoint(endpointHead, opened, beforeEnd, "", nil)},
		{name: "open-head-updated-after-end-without-head-history", message: "its head ref activity does not establish a head", code: 3, versions: cutover,
			serve: serveEndpoint(laterHead, opened, afterEnd, "", nil)},
		{name: "open-head-updated-after-end-with-proven-head-history", message: endpointSuccess, code: 1, versions: cutover,
			serve: serveEndpoint(laterHead, opened, afterEnd, "", moved)},
		{name: "open-created-after-end-reuses-successful-head", message: "PASS", versions: cutover,
			serve: serveEndpoint(endpointHead, afterEnd, afterEnd, "", nil)},
		{name: "closed-before-end-with-standing-success", message: "PASS", versions: cutover,
			serve: serveEndpoint(endpointHead, opened, beforeEnd, beforeEnd, nil, firstClose)},
		{name: "closed-after-end-success-stands", message: endpointSuccess, code: 1, versions: cutover,
			serve: serveEndpoint(endpointHead, opened, closedAtSix, closedAtSix, unmoved, finalClose)},
		{name: "closed-at-end-reopened-and-closed-after-end", message: "PASS", versions: cutover,
			serve: serveEndpoint(endpointHead, opened, closedAtSix, closedAtSix, nil,
				firstClose, timelineEvent(1402, "reopened", afterEnd), finalClose)},
		{name: "reopened-before-end-success-stands", message: endpointSuccess, code: 1, versions: cutover,
			serve: serveEndpoint(endpointHead, opened, closedAtSix, closedAtSix, unmoved,
				firstClose, timelineEvent(1402, "reopened", "2026-12-10T04:50:00Z"), finalClose)},
		{name: "stage-permission-unreadable", broken: "/repos/acme/widgets/collaborators/acme-admin/permission", message: "push that " + widgets.Branch + "'s rules allowed, before the cutover's write: commit " + push,
			versions: []any{version(3, "2026-12-10T05:00:00Z"), version(2, "2026-12-09T07:00:00Z"), version(1, "2026-11-01T00:00:00Z")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var reads []string
			days := map[string]bool{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				reads = append(reads, r.URL.Path)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
				path := r.URL.Path
				if strings.HasSuffix(path, "/check-runs") {
					if q := r.URL.Query(); q.Get("check_name") != widgets.Check || q.Get("app_id") != fmt.Sprint(widgets.AppID) || q.Get("filter") != "all" {
						t.Errorf("check-run query has wrong App, check, or filter: %s", r.URL.RawQuery)
					}
				}
				if path == tc.broken {
					http.Error(w, "forbidden", http.StatusForbidden)
					return
				}
				if tc.serve != nil && tc.serve(w, r) {
					return
				}
				commit, _ := strings.CutSuffix(strings.TrimPrefix(path, "/repos/acme/widgets/commits/"), "/pulls")
				switch {
				case path == "/api/v2/merge-bot/journal":
					day := r.URL.Query().Get("day")
					mu.Lock()
					days[day] = true
					mu.Unlock()
					entries := []any{}
					if day == "2026-12-10" {
						entries = append(entries, map[string]any{
							"id": 13, "staging": "019b4a00-0000-7000-8000-000000000013", "action": "success_posted", "main_before": agent,
							"layers":       []any{map[string]any{"number": 13, "head": sha("a013"), "commit": merge, "landed_at": "2026-12-10T01:00:00Z"}},
							"refused_kind": "", "refused_reason": "",
							"intended_at": "2026-12-10T00:59:59.5Z", "posted_at": "2026-12-10T00:59:59.8Z", "confirmed_at": "2026-12-10T01:00:03Z", "refused_at": nil, "failure_posted_at": nil,
						})
					} else if day != "2026-12-09" {
						t.Errorf("journal read for %s, outside the interval", day)
					}
					reply(map[string]any{"entries": entries})
				case path == "/repos/acme/widgets/git/ref/heads/"+widgets.Branch:
					reply(map[string]any{"object": map[string]any{"sha": merge}})
				case path == "/repos/acme/widgets/activity" && r.URL.Query().Get("ref") == "refs/heads/"+widgets.Branch:
					update := func(id int, before, after, at, kind string, actor map[string]any) map[string]any {
						return map[string]any{"id": id, "before": before, "after": after, "timestamp": at, "activity_type": kind, "actor": actor}
					}
					reply([]any{
						update(4, agent, merge, "2026-12-10T01:00:00Z", "pr_merge", bot),
						update(3, push, agent, "2026-12-09T23:30:00Z", "pr_merge", bot),
						update(2, base, push, "2026-12-09T06:00:00Z", "push", admin),
						update(1, strings.Repeat("0", 40), base, "2026-12-08T10:00:00Z", "branch_creation", admin),
					})
				case strings.HasSuffix(path, "/pulls") && pulls[commit] != nil:
					reply(pulls[commit])
				case path == "/repos/acme/widgets/pulls/13":
					reply(pulls[merge][0])
				case path == "/repos/acme/widgets/pulls/12":
					reply(pulls[agent][0])
				case path == "/repos/acme/widgets/pulls":
					reply([]any{})
				case path == "/repos/acme/widgets/commits/"+sha("a013")+"/check-runs":
					reply(success(130, sha("a013"), "2026-12-10T01:00:00Z"))
				case path == "/repos/acme/widgets/commits/"+sha("a012")+"/check-runs":
					reply(success(120, sha("a012"), "2026-12-09T23:29:58Z"))
				case path == rulesetPath+"/history":
					reply(tc.versions)
				case strings.HasPrefix(path, rulesetPath+"/history/") && states[strings.TrimPrefix(path, rulesetPath+"/history/")] != nil:
					id := strings.TrimPrefix(path, rulesetPath+"/history/")
					index := slices.IndexFunc(tc.versions, func(v any) bool {
						return fmt.Sprint(v.(map[string]any)["version_id"]) == id
					})
					if index < 0 {
						t.Errorf("unexpected detail request for ruleset version %s", id)
						http.NotFound(w, r)
						return
					}
					read := maps.Clone(tc.versions[index].(map[string]any))
					read["state"] = states[id]
					reply(read)
				case path == "/repos/acme/widgets/collaborators/acme-admin/permission":
					reply(map[string]any{"permission": "admin", "role_name": "admin", "user": admin})
				case path == rulesetPath:
					reply(states["2"])
				default:
					t.Errorf("unexpected read %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			t.Setenv("DISPATCH_URL", server.URL)
			record := filepath.Join(t.TempDir(), "writer.json")
			var stdout, stderr bytes.Buffer
			session := trainSession(t, map[string][]string{"2026-12-09": {}, "2026-12-10": {}})
			args := append([]string{"writer", "--repo", "acme/widgets", "--from", "2026-12-09T05:00:00Z", "--until", "2026-12-10T05:00:00Z", "--main-ref", "main", "--github-api", server.URL, "--record", record, "--session", session}, writerTargetFlags(widgets)...)
			code := run(t.Context(), args, &stdout, &stderr)
			output := stdout.String() + stderr.String()
			if code != tc.code || !strings.Contains(output, tc.message) {
				t.Fatalf("live writer exit=%d, want %d with %q: %s", code, tc.code, tc.message, output)
			}
			if n := findings(output); tc.code != 0 && n != 1 {
				t.Errorf("live writer names %d findings, want only %q: %s", n, tc.message, output)
			}
			stdout.Reset()
			stderr.Reset()
			if replay := run(t.Context(), []string{"writer", "--from-file", record}, &stdout, &stderr); replay != code {
				t.Fatalf("replay exit=%d, live %d: %s%s", replay, code, &stdout, &stderr)
			}
			if tc.broken != "" || tc.stops {
				return
			}
			if !days["2026-12-09"] || !days["2026-12-10"] {
				t.Errorf("journal days read %v, want both days of the interval", days)
			}
			if last := reads[len(reads)-1]; last != rulesetPath {
				t.Errorf("the last read is %s, not the ruleset: %v", last, reads)
			}
			data, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			var recorded writerRecord
			if err := json.Unmarshal(data, &recorded); err != nil {
				t.Fatal(err)
			}
			if recorded.Target == nil || *recorded.Target != widgets {
				t.Errorf("recorded target %+v, want %+v", recorded.Target, widgets)
			}
			if !recorded.From.Equal(at("2026-12-09T05:00:00Z")) || !recorded.Until.Equal(at("2026-12-10T05:00:00Z")) {
				t.Errorf("recorded interval %s until %s", recorded.From, recorded.Until)
			}
			if len(recorded.Journal) != 1 || !tc.stage && recorded.Checks[sha("a012")] == nil {
				t.Errorf("record lacks a read: journal %v, checks %v", recorded.Journal, recorded.Checks)
			}
			if tc.stage && recorded.Checks[sha("a012")] != nil {
				t.Errorf("record reads the check runs of #12's head %s, a merge before the cutover's write that the check does not judge", sha("a012"))
			}
			if want := map[bool]string{false: "admin"}[tc.stage]; recorded.Permissions["acme-admin"] != want {
				t.Errorf("recorded permission of acme-admin %q, want %q: a stage phase reads none", recorded.Permissions["acme-admin"], want)
			}
			for _, v := range recorded.RulesetHistory {
				if read := v.State != nil; read != v.UpdatedAt.Before(recorded.Until) {
					t.Errorf("version %d, written %s: state read %v, want a read of each version written before the interval's end and no other", v.VersionID, v.UpdatedAt, read)
				}
			}
			if tc.code == 0 && !strings.Contains(output, "within the known limit, from the cutover's write: commit "+agent) {
				t.Errorf("the agent's merge under a standing success is not listed: %s", output)
			}
		})
	}
}

// TestWriterLiveRunLineTakesTargetFromGitHub runs c-writer's line as v155 writes it, writer
// --repo R --day D, with no other flag. The branch comes from the repository's default branch,
// the ruleset from the rule that GitHub applies to that branch and that requires the bot check,
// the App from that check's integration_id in the ruleset's versions, and the check is
// Dispatch's own merge-bot. Where those records name no one value, the read is UNKNOWN and names
// the flag that gives it.
func TestWriterLiveRunLineTakesTargetFromGitHub(t *testing.T) {
	dir, commits := writerRepo(t, "2026-12-08T10:00:00Z", "2026-12-09T01:00:05Z")
	base, merge := commits[0], commits[1]
	for _, args := range [][]string{
		{"update-ref", "refs/remotes/origin/trunk", merge},
		{"symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	t.Setenv("BUILD_WORKSPACE_DIRECTORY", dir)
	bot := map[string]any{"login": "widget-delivery[bot]", "id": 90102}
	admin := map[string]any{"login": "acme-admin", "id": 7001}
	ci := map[string]any{"context": "ci", "integration_id": 15368}
	gate := map[string]any{"context": "merge-bot", "integration_id": 903}
	state := func(checks ...any) map[string]any {
		return map[string]any{
			"id": 7462, "target": "branch", "enforcement": "active",
			"conditions":    map[string]any{"ref_name": map[string]any{"include": []any{"~DEFAULT_BRANCH"}, "exclude": []any{}}},
			"bypass_actors": []any{map[string]any{"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "always"}},
			"rules":         []any{map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": checks}}},
		}
	}
	states := map[string]map[string]any{"1": state(ci), "2": state(ci, gate)}
	rule := func(ruleset int, kind string, checks ...any) map[string]any {
		applied := map[string]any{"type": kind, "ruleset_source_type": "Repository", "ruleset_source": "acme/widgets", "ruleset_id": ruleset}
		if checks != nil {
			applied["parameters"] = map[string]any{"required_status_checks": checks, "strict_required_status_checks_policy": false}
		}
		return applied
	}
	version := func(id int, updated string) map[string]any {
		return map[string]any{"version_id": id, "actor": map[string]any{"id": 5074378, "type": "User"}, "updated_at": updated}
	}
	cutover := []any{version(2, "2026-12-08T05:00:00Z"), version(1, "2026-11-01T00:00:00Z")}
	applied := []any{rule(7462, "required_status_checks", ci, gate), rule(7462, "required_linear_history"), rule(8811, "deletion")}
	pull := map[string]any{"number": 13, "head": map[string]any{"sha": sha("a013")}, "merged_at": "2026-12-09T01:00:05Z", "merge_commit_sha": merge, "merged_by": bot}
	row := map[string]any{
		"id": 13, "staging": "019b4a00-0000-7000-8000-000000000013", "action": "success_posted", "main_before": base,
		"layers":       []any{map[string]any{"number": 13, "head": sha("a013"), "commit": merge, "landed_at": "2026-12-09T01:00:05Z"}},
		"refused_kind": "", "refused_reason": "",
		"intended_at": "2026-12-09T01:00:00.5Z", "posted_at": "2026-12-09T01:00:00.8Z", "confirmed_at": "2026-12-09T01:00:06Z", "refused_at": nil, "failure_posted_at": nil,
	}
	update := func(id int, before, after, at, kind string, actor map[string]any) map[string]any {
		return map[string]any{"id": id, "before": before, "after": after, "timestamp": at, "activity_type": kind, "actor": actor}
	}
	for _, tc := range []struct {
		name, broken, message string
		code                  int
		rules, versions       []any
		session               bool
		artifact              string
	}{
		// The run line as v155 writes it reads the merge-bot session's record from Dispatch, artifact
		// merge-bot-record-json of INFRA-7964; --session FILE overrides it.
		{name: "run-line", message: "the train's merges on 2026-12-09, from the merge-bot session's record: none", rules: applied, versions: cutover, artifact: `{"train_merges":{"2026-12-09":[]}}`},
		{name: "run-line-artifact-lacks-the-day", message: "the merge-bot session's record gives no times of the train's merges on 2026-12-09, a day from the cutover's write", code: 3,
			rules: applied, versions: cutover, artifact: `{"train_merges":{}}`},
		{name: "run-line-no-artifact", message: "issue INFRA-7964 holds no artifact merge-bot-record-json, the merge-bot session's record", code: 3, rules: applied, versions: cutover},
		{name: "run-line-with-session", message: "trunk: 1 commits on 2026-12-09", rules: applied, versions: cutover, session: true},
		{name: "two-rulesets-require-the-check", message: "rulesets 7462 and 8811 require merge-bot on trunk: give --ruleset-id", code: 3,
			rules: append(slices.Clone(applied), rule(8811, "required_status_checks", gate)), versions: cutover},
		{name: "no-version-names-the-app", message: "ruleset 7462 requires merge-bot from no App in its versions before 2026-12-10T00:00:00Z: give --merge-bot-app-id", code: 3,
			rules: applied, versions: cutover[1:]},
		{name: "repository-unreadable", broken: "/repos/acme/widgets", message: "HTTP 403", code: 3, rules: applied, versions: cutover},
		{name: "branch-rules-unreadable", broken: "/repos/acme/widgets/rules/branches/trunk", message: "HTTP 403", code: 3, rules: applied, versions: cutover},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
				path, q := r.URL.Path, r.URL.Query()
				if path == tc.broken {
					http.Error(w, "forbidden", http.StatusForbidden)
					return
				}
				switch {
				case path == "/repos/acme/widgets":
					reply(map[string]any{"full_name": "acme/widgets", "default_branch": "trunk"})
				case path == "/repos/acme/widgets/rules/branches/trunk":
					reply(tc.rules)
				case path == "/api/v2/merge-bot/journal" && q.Get("day") == "2026-12-09":
					reply(map[string]any{"entries": []any{row}})
				case path == "/repos/acme/widgets/git/ref/heads/trunk":
					reply(map[string]any{"object": map[string]any{"sha": merge}})
				case path == "/repos/acme/widgets/activity" && q.Get("ref") == "refs/heads/trunk":
					reply([]any{update(2, base, merge, "2026-12-09T01:00:05Z", "pr_merge", bot), update(1, strings.Repeat("0", 40), base, "2026-12-08T10:00:00Z", "branch_creation", admin)})
				case path == "/repos/acme/widgets/commits/"+merge+"/pulls":
					reply([]any{pull})
				case path == "/repos/acme/widgets/commits/"+base+"/pulls", path == "/repos/acme/widgets/pulls":
					reply([]any{})
				case path == "/repos/acme/widgets/pulls/13":
					reply(pull)
				case path == "/repos/acme/widgets/commits/"+sha("a013")+"/check-runs":
					if q.Get("check_name") != "merge-bot" || q.Get("app_id") != "903" || q.Get("filter") != "all" {
						t.Errorf("check runs read as %s, not every merge-bot run of App 903", r.URL.RawQuery)
					}
					reply(map[string]any{"total_count": 1, "check_runs": []any{map[string]any{
						"id": 130, "name": "merge-bot", "status": "completed", "conclusion": "success", "head_sha": sha("a013"),
						"started_at": "2026-12-09T01:00:01Z", "completed_at": "2026-12-09T01:00:01Z", "app": map[string]any{"id": 903},
					}}})
				case path == "/repos/acme/widgets/rulesets/7462/history":
					reply(tc.versions)
				case strings.HasPrefix(path, "/repos/acme/widgets/rulesets/7462/history/"):
					id := strings.TrimPrefix(path, "/repos/acme/widgets/rulesets/7462/history/")
					i := slices.IndexFunc(tc.versions, func(v any) bool { return fmt.Sprint(v.(map[string]any)["version_id"]) == id })
					if i < 0 {
						t.Errorf("unexpected read of ruleset version %s", id)
						http.NotFound(w, r)
						return
					}
					read := maps.Clone(tc.versions[i].(map[string]any))
					read["state"] = states[id]
					reply(read)
				case path == "/repos/acme/widgets/rulesets/7462":
					reply(states["2"])
				case path == "/api/v2/issues/INFRA-7964" && !tc.session:
					artifacts := []any{}
					if tc.artifact != "" {
						artifacts = append(artifacts, map[string]any{"id": "rec-1", "slug": "merge-bot-record-json", "kind": "file", "latest_version": 1})
					}
					reply(map[string]any{"key": "INFRA-7964", "artifacts": artifacts})
				case path == "/api/v2/artifacts/rec-1" && tc.artifact != "":
					reply(map[string]any{"id": "rec-1", "selected_version": map[string]any{"number": 1, "sha256": sha256Hex(tc.artifact)}})
				case path == "/api/v2/artifacts/rec-1/versions/1" && tc.artifact != "":
					_, _ = w.Write([]byte(tc.artifact))
				default:
					t.Errorf("unexpected read %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			t.Setenv("DISPATCH_URL", server.URL)
			record := filepath.Join(t.TempDir(), "writer.json")
			var stdout, stderr bytes.Buffer
			args := []string{"writer", "--repo", "acme/widgets", "--day", "2026-12-09", "--github-api", server.URL, "--record", record}
			if tc.session {
				args = append(args, "--session", trainSession(t, map[string][]string{"2026-12-09": {}}))
			}
			code := run(t.Context(), args, &stdout, &stderr)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.message}, code, stdout.String()+stderr.String())
			stdout.Reset()
			stderr.Reset()
			if replay := run(t.Context(), []string{"writer", "--from-file", record}, &stdout, &stderr); replay != code {
				t.Fatalf("replay exit=%d, live %d: %s%s", replay, code, &stdout, &stderr)
			}
			if tc.code != 0 {
				return
			}
			data, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			var recorded writerRecord
			if err := json.Unmarshal(data, &recorded); err != nil {
				t.Fatal(err)
			}
			if want := (writerTarget{Branch: "trunk", RulesetID: 7462, AppID: 903, Check: "merge-bot"}); recorded.Target == nil || *recorded.Target != want {
				t.Errorf("recorded target %+v, want %+v", recorded.Target, want)
			}
			if want := (sessionRecordSource{Issue: "INFRA-7964", Artifact: "merge-bot-record-json", Version: 1, SHA256: sha256Hex(tc.artifact)}); !tc.session &&
				(recorded.Session == nil || recorded.Session.Source == nil || *recorded.Session.Source != want) {
				t.Errorf("recorded session %+v, want one read from %+v", recorded.Session, want)
			}
			if recorded.MainRef != "origin/HEAD" {
				t.Errorf("recorded main ref %q, want origin/HEAD, the checkout's record of GitHub's default branch", recorded.MainRef)
			}
		})
	}
}
