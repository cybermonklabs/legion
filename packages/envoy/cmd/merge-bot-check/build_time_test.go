package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
)

const buildWeekEnd = "2026-12-16T05:00:00Z"

func buildStagings(m map[string]any) []any { return m["stagings"].([]any) }

func buildStagingOf(m map[string]any, prefix string) map[string]any {
	for _, s := range buildStagings(m) {
		if s := s.(map[string]any); strings.HasPrefix(s["id"].(string), prefix) {
			return s
		}
	}
	panic("the week has no staging " + prefix)
}

func buildMinutes(at string, minutes float64) string {
	t, err := time.Parse(time.RFC3339, at)
	if err != nil {
		panic(err)
	}
	return t.Add(time.Duration(minutes * float64(time.Minute))).UTC().Format(time.RFC3339)
}

func buildLaunchOf(push any) map[string]any { return push.(map[string]any)["build"].(map[string]any) }

type buildRun struct {
	at, resultAt  float64
	pushed, jobs  bool
	outcome, stem string
	withoutResult bool
	reason        string
}

func buildPushOf(n int, group, start string, run buildRun) map[string]any {
	intended := buildMinutes(start, run.at-0.1)
	var sent any
	if run.pushed {
		sent = buildMinutes(start, run.at)
	}
	jobs := []any{}
	if run.jobs {
		jobs = []any{
			map[string]any{"name": run.stem + "-plan", "manager_uid": "uid-" + run.stem, "role": "plan", "part": float64(0), "end": "complete"},
			map[string]any{"name": run.stem + "-p1", "role": "part", "part": float64(1), "end": "complete"},
		}
	}
	var result any
	if !run.withoutResult {
		result = map[string]any{"outcome": run.outcome, "reason": "", "recorded_at": buildMinutes(start, run.resultAt)}
	}
	reason := run.reason
	if reason == "" {
		reason = "first"
	}
	return map[string]any{
		"n": float64(n), "ref": "checks/staged-build/" + group + "/" + string(rune('0'+n)), "reason": reason, "intended_at": intended, "sent_at": sent,
		"build": map[string]any{"jobs": jobs, "result": result},
	}
}

func withBuildStaging(id, start string, ended any, verdict string, runs ...buildRun) func(map[string]any) {
	return func(m map[string]any) {
		group := "c3" + id[2:]
		commit := strings.Repeat("c", 40)
		pushes := []any{}
		for i, run := range runs {
			push := buildPushOf(i+1, group, start, run)
			pushes = append(pushes, push)
			withBuildPushEvidence(m, commit, push)
		}
		m["stagings"] = append(buildStagings(m), map[string]any{"id": id, "tester": "build", "sha": commit, "started_at": buildMinutes(start, -0.5),
			"ended_at": ended, "verdict": verdict, "pushes": pushes, "main_runs": []any{}})
	}
}

func withEarlierPush(prefix string, before float64, run buildRun) func(map[string]any) {
	return func(m map[string]any) {
		s := buildStagingOf(m, prefix)
		pushes := s["pushes"].([]any)
		first := pushes[0].(map[string]any)
		pushedAt := first["sent_at"].(string)
		group := strings.Split(first["ref"].(string), "/")[2]
		run.pushed, run.at = true, 0
		earlier := buildPushOf(1, group, buildMinutes(pushedAt, -before), run)
		renumbered := map[string]string{}
		for i, push := range pushes {
			push := push.(map[string]any)
			ref := "checks/staged-build/" + group + "/" + string(rune('2'+i))
			renumbered["refs/heads/"+push["ref"].(string)] = "refs/heads/" + ref
			push["n"], push["ref"], push["reason"] = float64(i+2), ref, "runs_again"
		}
		s["pushes"] = append([]any{earlier}, pushes...)
		for _, a := range m["activity"].([]any) {
			if a := a.(map[string]any); renumbered[a["ref"].(string)] != "" {
				a["ref"] = renumbered[a["ref"].(string)]
			}
		}
		withBuildPushEvidence(m, s["sha"].(string), earlier)
	}
}

func withJournalLate(minutes float64) func(map[string]any) {
	return func(m map[string]any) {
		for _, s := range buildStagings(m) {
			s := s.(map[string]any)
			pushes := s["pushes"].([]any)
			first := pushes[0].(map[string]any)
			sent, ok := first["sent_at"].(string)
			if s["tester"] != "build" || !ok {
				continue
			}
			first["sent_at"] = buildMinutes(sent, minutes)
			if result, ok := buildLaunchOf(first)["result"].(map[string]any); ok && len(pushes) > 1 {
				result["recorded_at"] = buildMinutes(result["recorded_at"].(string), minutes)
			}
		}
	}
}

func withBuildActivity(ref, at string) func(map[string]any) {
	return func(m map[string]any) {
		m["activity"] = append(m["activity"].([]any), map[string]any{"id": float64(9999), "before": strings.Repeat("0", 40), "after": strings.Repeat("9", 40),
			"ref": "refs/heads/" + ref, "timestamp": at, "activity_type": "branch_creation"})
	}
}

func withBuildPushEvidence(m map[string]any, commit string, launch any) {
	push := launch.(map[string]any)
	sent, ok := push["sent_at"].(string)
	if !ok {
		return
	}
	activity := m["activity"].([]any)
	m["activity"] = append(activity, map[string]any{"id": float64(2000 + len(activity)), "before": strings.Repeat("0", 40), "after": commit,
		"ref": "refs/heads/" + push["ref"].(string), "timestamp": sent, "activity_type": "branch_creation"})
	for _, item := range buildLaunchOf(launch)["jobs"].([]any) {
		job := item.(map[string]any)
		if job["role"] == "plan" {
			withPlanJob(job["name"].(string), ownJobsDispatch, sent)(m)
		}
	}
}

func withPlanJob(job, principal, at string) func(map[string]any) {
	return func(m map[string]any) {
		row := recordedAuditRow(at, "create", job, principal, 0)
		row["uid"] = "uid-" + strings.TrimSuffix(job, "-plan")
		m["plan_jobs"] = append(m["plan_jobs"].([]any), row)
	}
}

// withMainRun adds the build service's run of main after the staging's landing, as
// advanceMainBuild launches it under Dispatch's principal, with its plan Job's create.
func withMainRun(prefix, stem, at string) func(map[string]any) {
	return func(m map[string]any) {
		s := buildStagingOf(m, prefix)
		runs, _ := s["main_runs"].([]any)
		s["main_runs"] = append(runs, map[string]any{"commit": strings.Repeat("d", 40), "intended_at": at, "build": map[string]any{
			"jobs": []any{
				map[string]any{"name": stem + "-plan", "manager_uid": "uid-" + stem, "role": "plan", "part": float64(0), "end": "complete"},
				map[string]any{"name": stem + "-p1", "role": "part", "part": float64(1), "end": "complete"},
			},
			"result": map[string]any{"outcome": "passed", "reason": "", "recorded_at": buildMinutes(at, 8)},
		}})
		withPlanJob(stem+"-plan", ownJobsDispatch, buildMinutes(at, 0.1))(m)
	}
}

func mainRunJob(prefix, name string, edit func(map[string]any)) func(map[string]any) {
	return func(m map[string]any) {
		for _, run := range buildStagingOf(m, prefix)["main_runs"].([]any) {
			for _, job := range run.(map[string]any)["build"].(map[string]any)["jobs"].([]any) {
				if job := job.(map[string]any); job["name"] == name {
					edit(job)
				}
			}
		}
	}
}

func withInventoryJobs(m map[string]any) {
	add := func(launch map[string]any) {
		jobs := []any{}
		for _, j := range launch["jobs"].([]any) {
			jobs = append(jobs, j)
			if job := j.(map[string]any); job["role"] == "plan" {
				name := strings.TrimSuffix(job["name"].(string), "-plan") + "-inventory"
				jobs = append(jobs, map[string]any{"name": name, "manager_uid": "uid-" + name, "role": "inventory", "part": float64(0), "end": "complete"})
			}
		}
		launch["jobs"] = jobs
	}
	for _, s := range buildStagings(m) {
		for _, p := range s.(map[string]any)["pushes"].([]any) {
			if launch, ok := p.(map[string]any)["build"].(map[string]any); ok {
				add(launch)
			}
		}
		runs, _ := s.(map[string]any)["main_runs"].([]any)
		for _, run := range runs {
			add(run.(map[string]any)["build"].(map[string]any))
		}
	}
}

func renamedBuildJob(from, to string) func(map[string]any) {
	return func(m map[string]any) {
		for _, s := range buildStagings(m) {
			for _, push := range s.(map[string]any)["pushes"].([]any) {
				if build, ok := push.(map[string]any)["build"].(map[string]any); ok {
					for _, job := range build["jobs"].([]any) {
						if job := job.(map[string]any); job["name"] == from {
							job["name"] = to
						}
					}
				}
			}
		}
		for _, row := range m["plan_jobs"].([]any) {
			if row := row.(map[string]any); row["resource"] == buildJobsPath+from {
				row["resource"] = buildJobsPath + to
			}
		}
	}
}

func withResultAt(prefix string, push int, at string) func(map[string]any) {
	return func(m map[string]any) {
		buildLaunchOf(buildStagingOf(m, prefix)["pushes"].([]any)[push])["result"].(map[string]any)["recorded_at"] = at
	}
}

func editedActivity(id float64, edit func(map[string]any)) func(map[string]any) {
	return func(m map[string]any) {
		for _, a := range m["activity"].([]any) {
			if a := a.(map[string]any); a["id"] == id {
				edit(a)
			}
		}
	}
}

func eachResultAfter(minutes float64) func(map[string]any) {
	return func(m map[string]any) {
		for _, s := range buildStagings(m) {
			s := s.(map[string]any)
			if s["tester"] != "build" {
				continue
			}
			first, last := "", map[string]any(nil)
			for _, push := range s["pushes"].([]any) {
				if pushed, ok := push.(map[string]any)["sent_at"].(string); ok {
					if first == "" || pushed < first {
						first = pushed
					}
					last = buildLaunchOf(push)
				}
			}
			if result, ok := last["result"].(map[string]any); ok && first != "" {
				result["recorded_at"] = buildMinutes(first, minutes)
			}
		}
	}
}

func TestBuildTimeFromFile(t *testing.T) {
	t.Parallel()
	const (
		neverPushed = "a100000b"
		weekly      = "a1000003"
		weeklyRef   = "checks/staged-build/b2000003-0000-4000-8000-000000000003/1"
		weeklyPush  = "not as launch 1 of staging a1000003-0000-4000-8000-000000000003 pushed it: commit 00000000000000000000000000000000000003ec, between 2026-12-10T05:59:55Z and 2026-12-10T06:00:00Z"
		weeklyPlan  = "mbb-a1000003-1-q00031-plan"
		weeklyMain  = "mbb-a1000003-2-q00032"
	)
	earlyGitHubPush := editedActivity(1007, setField("timestamp", "2026-12-11T05:59:59Z"))
	twoSlowRuns := allEdits(
		withResultAt("a1000005", 0, "2026-12-11T06:12:00Z"),
		func(m map[string]any) { buildStagingOf(m, "a1000005")["ended_at"] = "2026-12-11T06:12:30Z" },
	)
	for _, tc := range []struct {
		name  string
		edit  func(map[string]any)
		code  int
		fault string
	}{
		{"pass", nil, 0, "launch 1 of staging a100000b-0000-4000-8000-00000000000b never pushed"},
		// A read that began before the week's end may miss runs of its last minutes.
		{"read-before-the-weeks-end", setField("read_at", "2026-12-16T04:59:59Z"), 3,
			"the reading began at 2026-12-16T04:59:59Z, before the window's end 2026-12-16T05:00:00Z"},
		{"read-time-not-recorded", setField("read_at", nil), 3, "the record holds no time at which its reading began"},
		// advanceMainBuild's run of main is a launch of the journal, and no group run.
		{"landed-groups-main-run", withMainRun(weekly, weeklyMain, "2026-12-10T06:12:00Z"), 0,
			"the 90th percentile of the week's 10 group runs is 10m0s, at most 10 minutes"},
		{"main-run-plan-job-of-another-uid", allEdits(withMainRun(weekly, weeklyMain, "2026-12-10T06:12:00Z"),
			mainRunJob(weekly, weeklyMain+"-plan", setField("manager_uid", "uid-other"))), 1,
			"creating plan Job " + weeklyMain + "-plan with Job UID uid-" + weeklyMain + ", and no launch in the journal sent it with that UID"},
		{"main-run-job-named-outside-the-scheme", allEdits(withMainRun(weekly, weeklyMain, "2026-12-10T06:12:00Z"),
			mainRunJob(weekly, weeklyMain+"-plan", setField("name", "remote-a1000003-plan"))), 3,
			`the run of main at ` + strings.Repeat("d", 40) + ` of staging a1000003-0000-4000-8000-000000000003 names Job "remote-a1000003-plan", which is not named as the build service names its Jobs`},
		{"main-runs-not-recorded", func(m map[string]any) { delete(buildStagingOf(m, weekly), "main_runs") }, 3, "main_runs"},
		{"legacy-recording-without-manager-uids", func(m map[string]any) {
			for _, s := range buildStagings(m) {
				if s.(map[string]any)["tester"] != "build" {
					continue
				}
				for _, p := range s.(map[string]any)["pushes"].([]any) {
					for _, j := range buildLaunchOf(p)["jobs"].([]any) {
						delete(j.(map[string]any), "manager_uid")
					}
				}
			}
		}, 3, "names no manager UID, so no create can be bound to it"},
		{"eleven-minutes", eachResultAfter(11), 1, "the 90th percentile of the week's 10 group runs is 11m0s, over 10 minutes"},
		{"journal-push-time-late", allEdits(eachResultAfter(11), withJournalLate(2)), 1, "the 90th percentile of the week's 10 group runs is 11m0s, over 10 minutes"},
		{"pushed-launch-without-job-left-out", withEarlierPush("a1000001", 5, buildRun{outcome: "none", resultAt: 1}), 1,
			"the 90th percentile of the week's 10 group runs is 11m0s"},
		{"retry-left-out", withEarlierPush("a1000002", 6, buildRun{jobs: true, stem: "mbb-a1000002-1-r00001", outcome: "none", resultAt: 4}), 1,
			"the 90th percentile of the week's 10 group runs is 12m0s"},
		{"run-without-result-left-out", withBuildStaging("a1000012-0000-4000-8000-000000000012", "2026-12-11T12:00:00Z", "2026-12-11T12:30:00Z", "unknown",
			buildRun{pushed: true, jobs: true, stem: "mbb-a1000012-1-r00002", outcome: "none", resultAt: 30}), 1,
			"the 90th percentile of the week's 11 group runs is 12m0s"},
		{"no-result-counted-fast", withBuildStaging("a1000012-0000-4000-8000-000000000012", "2026-12-11T12:00:00Z", "2026-12-11T12:02:00Z", "stalled",
			buildRun{pushed: true, jobs: true, stem: "mbb-a1000012-1-r00003", outcome: "none", resultAt: 2}), 1,
			"the 90th percentile of the week's 11 group runs is 12m0s"},
		{"ref-without-launch", withBuildActivity("checks/staged-build/c3000099-0000-4000-8000-000000000099/1", "2026-12-12T10:00:00Z"), 1,
			"GitHub's activity shows checks/staged-build/c3000099-0000-4000-8000-000000000099/1 pushed at 2026-12-12T10:00:00Z (activity 9999), and no launch in the journal pushed it"},
		{"ref-of-a-launch-that-never-pushed", withBuildActivity("checks/staged-build/b200000b-0000-4000-8000-00000000000b/1", "2026-12-15T18:00:00Z"), 1,
			"no launch in the journal pushed it"},
		{"second-push-at-a-launchs-ref", withBuildActivity(weeklyRef, "2026-12-10T07:00:00Z"), 1,
			"GitHub's activity shows " + weeklyRef + " pushed with commit " + strings.Repeat("9", 40) + " at 2026-12-10T07:00:00Z (activity 9999), " + weeklyPush},
		{"push-at-a-launchs-ref-with-another-commit", editedActivity(1004, func(a map[string]any) { a["after"] = strings.Repeat("9", 40) }), 1,
			"GitHub's activity shows " + weeklyRef + " pushed with commit " + strings.Repeat("9", 40) + " at 2026-12-10T06:00:00Z (activity 1004), " + weeklyPush},
		{"push-at-a-launchs-ref-at-another-time", editedActivity(1004, func(a map[string]any) { a["timestamp"] = "2026-12-10T06:05:00Z" }), 1,
			"GitHub's activity shows " + weeklyRef + " pushed with commit 00000000000000000000000000000000000003ec at 2026-12-10T06:05:00Z (activity 1004), " + weeklyPush},
		{"github-push-makes-the-week-too-slow", earlyGitHubPush, 1, "the 90th percentile of the week's 10 group runs is 10m1s, over 10 minutes"},
		{"missing-github-push-hides-a-slow-run", allEdits(earlyGitHubPush, func(m map[string]any) {
			m["activity"] = slices.DeleteFunc(m["activity"].([]any), func(a any) bool { return a.(map[string]any)["id"] == float64(1007) })
		}), 3, "checks/staged-build/b2000005-0000-4000-8000-000000000005/1"},
		{"two-github-creations-match-one-launch", func(m map[string]any) {
			editedActivity(1004, func(a map[string]any) {
				m["activity"] = append(m["activity"].([]any), map[string]any{
					"id": float64(9999), "ref": a["ref"], "before": a["before"], "after": a["after"],
					"timestamp": "2026-12-10T05:59:59Z", "activity_type": "branch_creation",
				})
			})(m)
		}, 1, weeklyRef},
		{"staging-without-commit", func(m map[string]any) { delete(buildStagingOf(m, weekly), "sha") }, 3,
			"build-service staging a1000003-0000-4000-8000-000000000003 names no commit"},
		{"plan-job-without-launch", withPlanJob("mbb-a1000099-1-q99999-plan", ownJobsDispatch, "2026-12-12T10:00:10Z"), 1,
			"the audit log shows Dispatch's principal " + ownJobsDispatch + " creating plan Job mbb-a1000099-1-q99999-plan at 2026-12-12T10:00:10Z, and no launch in the journal sent it"},
		{"plan-job-without-launch-generated-name", withPlanJob("mbb-a1000099-1-q99999-plan-x7k2p", ownJobsDispatch, "2026-12-12T10:00:10Z"), 1,
			"the audit log shows Dispatch's principal " + ownJobsDispatch + " creating plan Job mbb-a1000099-1-q99999-plan-x7k2p at 2026-12-12T10:00:10Z, and no launch in the journal sent it"},
		{"generated-job-names", allEdits(renamedBuildJob("mbb-a1000003-1-q00031-plan", "mbb-a1000003-1-q00031-plan-x7k2p"), renamedBuildJob("mbb-a1000003-1-q00031-p1", "mbb-a1000003-1-q00031-p1-m4n8q")), 0,
			"the 90th percentile of the week's 10 group runs is 10m0s, at most 10 minutes"},
		{"inventory-job-beside-each-plan-job", allEdits(withMainRun(weekly, weeklyMain, "2026-12-10T06:12:00Z"), withInventoryJobs), 0,
			"the 90th percentile of the week's 10 group runs is 10m0s, at most 10 minutes"},
		{"job-of-an-unknown-role", allEdits(withInventoryJobs, func(m map[string]any) {
			for _, job := range buildLaunchOf(buildStagingOf(m, weekly)["pushes"].([]any)[0])["jobs"].([]any) {
				if job := job.(map[string]any); job["role"] == "inventory" {
					job["role"] = "survey"
				}
			}
		}), 3, "is not one of plan, inventory, part"},
		{"part-job-named-as-an-inventory-job", allEdits(withInventoryJobs, renamedBuildJob("mbb-a1000003-1-q00031-p1", "mbb-a1000003-1-q00031-inventory-m4n8q")), 3,
			`push 1 of staging a1000003-0000-4000-8000-000000000003 names Job "mbb-a1000003-1-q00031-inventory-m4n8q", which is not named as the build service names its Jobs`},
		{"truncated-plan-create-with-job-labels", truncatedCreate("plan_jobs", "mbb-a1000003-1-q00031-plan", true), 0,
			"the 90th percentile of the week's 10 group runs is 10m0s, at most 10 minutes"},
		{"truncated-plan-create-without-launch", allEdits(withPlanJob("mbb-a1000099-1-q99999-plan", ownJobsDispatch, "2026-12-12T10:00:10Z"),
			truncatedCreate("plan_jobs", "mbb-a1000099-1-q99999-plan", true)), 1,
			"the audit log shows Dispatch's principal " + ownJobsDispatch + " creating plan Job mbb-a1000099-1-q99999-plan at 2026-12-12T10:00:10Z, and no launch in the journal sent it"},
		{"truncated-create-without-job-labels", truncatedCreate("plan_jobs", "mbb-a1000003-1-q00031-plan", false), 3,
			"the audit log's create at 2026-12-10T06:00:10Z by " + ownJobsDispatch + " is truncated (audit.k8s.io/truncated) and carries no build-jobs/job-name and build-jobs/job-uid labels, so it names no Job"},
		{"plan-job-named-outside-the-scheme-in-both-sources", renamedBuildJob("mbb-a1000003-1-q00031-plan", "remote-a1000003-plan"), 3,
			`push 1 of staging a1000003-0000-4000-8000-000000000003 names Job "remote-a1000003-plan", which is not named as the build service names its Jobs, mbb-<8 hex>-<push n>-<6 lowercase alphanumerics>-plan, -inventory or -p<i>`},
		{"part-job-named-outside-the-scheme", renamedBuildJob("mbb-a1000003-1-q00031-p1", "mbb-a1000003-1-q00031-part1"), 3,
			`push 1 of staging a1000003-0000-4000-8000-000000000003 names Job "mbb-a1000003-1-q00031-part1", which is not named as the build service names its Jobs`},
		{"audit-log-empty-while-the-journal-records-plan-jobs", func(m map[string]any) { m["plan_jobs"] = []any{} }, 3,
			"the audit log shows no plan Job created in the week, and the journal records 11 plan Jobs of launches pushed in it"},
		{"audit-log-missing-one-of-the-journals-plan-jobs", func(m map[string]any) {
			m["plan_jobs"] = slices.DeleteFunc(m["plan_jobs"].([]any), func(a any) bool {
				return a.(map[string]any)["resource"] == buildJobsPath+weeklyPlan
			})
		}, 3, weeklyPlan},
		{"audited-plan-job-has-a-different-uid-from-the-journal", func(m map[string]any) {
			push := buildStagingOf(m, weekly)["pushes"].([]any)[0]
			jobs := buildLaunchOf(push)["jobs"].([]any)
			for _, j := range jobs {
				if job := j.(map[string]any); job["name"] == weeklyPlan {
					job["manager_uid"] = "uid-different-manager-job"
				}
			}
		}, 1, "uid-mbb-a1000003-1-q00031"},
		{"two-slow-runs", twoSlowRuns, 1, "the 90th percentile of the week's 10 group runs is 12m0s, over 10 minutes"},
		{"duplicate-fast-staging-hides-slow-runs", allEdits(twoSlowRuns, func(m map[string]any) {
			fast := buildStagingOf(m, "a1000001")
			for range 10 {
				m["stagings"] = append(buildStagings(m), fast)
			}
		}), 3, "a1000001-0000-4000-8000-000000000001"},
		{"result-before-its-retry", withResultAt("a1000004", 1, "2026-12-10T12:02:30Z"), 3,
			"push 2 of staging a1000004-0000-4000-8000-000000000004 has a passed result recorded at 2026-12-10T12:02:30Z, before its push at 2026-12-10T12:03:00Z"},
		{"earlier-result-before-its-push", withResultAt("a1000004", 0, "2026-12-10T11:59:30Z"), 3,
			"push 1 of staging a1000004-0000-4000-8000-000000000004 has a none result recorded at 2026-12-10T11:59:30Z, before its push at 2026-12-10T12:00:00Z"},
		{"earlier-result-without-time", func(m map[string]any) {
			push := buildStagingOf(m, "a1000004")["pushes"].([]any)[0]
			delete(buildLaunchOf(push)["result"].(map[string]any), "recorded_at")
		}, 3, "push 1 of staging a1000004-0000-4000-8000-000000000004 has a none result with no time"},
		{"no-full-run", func(m map[string]any) {
			m["stagings"] = slices.DeleteFunc(buildStagings(m), func(s any) bool {
				id := s.(map[string]any)["id"].(string)
				return !strings.HasPrefix(id, neverPushed) && !strings.HasPrefix(id, "a1000032")
			})
			m["activity"], m["plan_jobs"] = []any{}, []any{}
		}, 3, "the week holds no full run"},
		{"open-runs-could-cross", allEdits(
			withBuildStaging("a1000013-0000-4000-8000-000000000013", buildMinutes(buildWeekEnd, -5), nil, "", buildRun{pushed: true, jobs: true, stem: "mbb-a1000013-1-r00004", withoutResult: true}),
			withBuildStaging("a1000014-0000-4000-8000-000000000014", buildMinutes(buildWeekEnd, -3), nil, "", buildRun{pushed: true, jobs: true, stem: "mbb-a1000014-1-r00007", withoutResult: true}),
		), 3, "runs open under 10 minutes at the week's end could move the 90th percentile across 10 minutes (runs 12, at most 10 minutes 9, open 2, needed 11)"},
		{"open-runs-past-ten-minutes", allEdits(
			withBuildStaging("a1000013-0000-4000-8000-000000000013", buildMinutes(buildWeekEnd, -15), nil, "", buildRun{pushed: true, jobs: true, stem: "mbb-a1000013-1-r00005", withoutResult: true}),
			withBuildStaging("a1000014-0000-4000-8000-000000000014", buildMinutes(buildWeekEnd, -10), nil, "", buildRun{pushed: true, jobs: true, stem: "mbb-a1000014-1-r00008", withoutResult: true}),
		), 1, "the 90th percentile of the week's 12 group runs is a run that ended with no result or ran over 10 minutes open, over 10 minutes"},
		{"result-after-the-weeks-end", withBuildStaging("a1000013-0000-4000-8000-000000000013", buildMinutes(buildWeekEnd, -4), buildMinutes(buildWeekEnd, 3), "passed",
			buildRun{pushed: true, jobs: true, stem: "mbb-a1000013-1-r00006", outcome: "passed", resultAt: 7}), 3,
			"runs open under 10 minutes at the week's end could move the 90th percentile across 10 minutes (runs 11, at most 10 minutes 9, open 1, needed 10)"},
		{"stagings-not-recorded", func(m map[string]any) { delete(m, "stagings") }, 3, "no read of the bot's stagings"},
		{"activity-not-recorded", func(m map[string]any) { delete(m, "activity") }, 3, "no read of GitHub's repository activity"},
		{"audit-log-not-recorded", func(m map[string]any) { delete(m, "plan_jobs") }, 3, "no read of the manager's audit log"},
		{"read-error", func(m map[string]any) {
			m["read_error"] = "GitHub acme/widgets activity ends before 2026-12-09T05:00:00Z"
		}, 3, "activity ends before"},
		{"no-window", func(m map[string]any) { delete(m, "from") }, 3, "names no week, repository, ref prefix or namespace"},
		{"no-namespace", func(m map[string]any) { delete(m, "namespace") }, 3, "names no week, repository, ref prefix or namespace"},
		{"tester-unread", func(m map[string]any) { delete(buildStagingOf(m, weekly), "tester") }, 3, "staging a1000003-0000-4000-8000-000000000003 names no tester"},
		{"push-without-build-record", func(m map[string]any) {
			delete(buildStagingOf(m, weekly)["pushes"].([]any)[0].(map[string]any), "build")
		}, 3, "push 1 of build-service staging a1000003-0000-4000-8000-000000000003 carries no build record"},
		// A run the journal binds to no plan Job must not sit in the percentile, whether one
		// staging lost its Job and audit row or every launch did.
		{"one-staging-names-no-job", func(m map[string]any) {
			staging := buildStagingOf(m, weekly)
			var names []string
			for _, p := range staging["pushes"].([]any) {
				launch, ok := p.(map[string]any)["build"].(map[string]any)
				if !ok {
					continue
				}
				for _, j := range launch["jobs"].([]any) {
					names = append(names, j.(map[string]any)["name"].(string))
				}
				launch["jobs"] = []any{}
			}
			m["plan_jobs"] = slices.DeleteFunc(m["plan_jobs"].([]any), func(row any) bool {
				resource, _ := row.(map[string]any)["resource"].(string)
				for _, name := range names {
					if strings.Contains(resource, name) {
						return true
					}
				}
				return false
			})
		}, 3, "names no plan Job of a launch pushed in the week"},
		{"result-without-time", func(m map[string]any) {
			delete(buildLaunchOf(buildStagingOf(m, weekly)["pushes"].([]any)[0])["result"].(map[string]any), "recorded_at")
		}, 3, "push 1 of staging a1000003-0000-4000-8000-000000000003 has a passed result with no time"},
		{"plan-job-creator-unread", func(m map[string]any) {
			for _, row := range m["plan_jobs"].([]any) {
				if row := row.(map[string]any); row["principal"] == ownJobsDispatch {
					row["resource"] = row["resource"].(string) + "x-plan"
				}
			}
		}, 3, "Dispatch's principal is unread"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, text := runEditedFixture(t, "build-time", "week", tc.edit)
			expected := fixtureCase{tc.name, tc.code, tc.fault}
			if tc.name == "legacy-recording-without-manager-uids" {
				checkResult(t, expected, code, text)
				if n := strings.Count(text, "UNKNOWN: "); n != 11 {
					t.Fatalf("got %d unknown findings, want one for each of the eleven plan Jobs: %s", n, text)
				}
				return
			}
			checkFindings(t, expected, nil, code, text)
		})
	}
	t.Run("github-push-600ms-after-journal", func(t *testing.T) {
		t.Parallel()
		code, text := runEditedFixture(t, "build-time", "week", func(m map[string]any) {
			buildStagingOf(m, weekly)["pushes"].([]any)[0].(map[string]any)["sent_at"] = "2026-12-10T05:59:59.4Z"
		})
		switch code {
		case 0:
			checkResult(t, fixtureCase{code: 0, fault: "the 90th percentile of the week's 10 group runs is 10m0s"}, code, text)
		case 3:
			if !strings.Contains(text, "UNKNOWN: ") || !strings.Contains(text, weeklyRef) || strings.Contains(text, "FAIL: ") {
				t.Fatalf("exit = %d, want UNKNOWN about the launch's push time: %s", code, text)
			}
		default:
			t.Fatalf("exit = %d, want PASS or UNKNOWN for 600ms clock skew: %s", code, text)
		}
	})
}

func serveBuildTimeStagings(w http.ResponseWriter, fixture map[string]any, day string) {
	stagings := []any{}
	for _, item := range buildStagings(fixture) {
		s := item.(map[string]any)
		if !strings.HasPrefix(s["started_at"].(string), day) {
			continue
		}
		row := map[string]any{
			"id": s["id"], "tester": s["tester"], "sha": s["sha"], "started_at": s["started_at"],
			"ended_at": s["ended_at"], "verdict": s["verdict"], "group_id": s["id"], "half_of": nil,
			"base_sha": strings.Repeat("a", 40), "tree": strings.Repeat("b", 40),
			"members": []any{}, "cancels": []any{}, "retried": []any{}, "left": []any{},
		}
		if row["sha"] == nil {
			row["sha"] = strings.Repeat("c", 40)
		}
		pushes := []any{}
		for _, item := range s["pushes"].([]any) {
			p := item.(map[string]any)
			push := map[string]any{
				"n": p["n"], "ref": p["ref"], "reason": p["reason"], "intended_at": p["intended_at"], "sent_at": p["sent_at"],
				"run": 0, "run_url": "", "retry": []any{}, "base_runs": []any{},
			}
			if launch, ok := p["build"].(map[string]any); ok {
				push["build"] = servedBuildRun(launch)
			}
			pushes = append(pushes, push)
		}
		row["pushes"] = pushes
		if runs, ok := s["main_runs"].([]any); ok {
			served := []any{}
			for _, item := range runs {
				run := item.(map[string]any)
				served = append(served, map[string]any{"commit": run["commit"], "intended_at": run["intended_at"], "build": servedBuildRun(run["build"].(map[string]any))})
			}
			row["main_runs"] = served
		}
		stagings = append(stagings, row)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"stagings": stagings})
}

// servedBuildRun is a recorded launch as Dispatch's staging route serves it.
func servedBuildRun(launch map[string]any) map[string]any {
	jobs := []any{}
	for _, item := range launch["jobs"].([]any) {
		j := item.(map[string]any)
		uid := j["manager_uid"]
		if uid == nil {
			uid = "uid-" + j["name"].(string)
		}
		jobs = append(jobs, map[string]any{
			"name": j["name"], "role": j["role"], "part": j["part"], "end": j["end"], "run": j["name"],
			"manager_uid": uid, "arch": "", "token": "run-token", "worker": "", "worker_uid": "", "lost_reason": "",
			"pods": []any{}, "manifest_digest": "", "group_exit": "", "objects": []any{},
		})
	}
	return map[string]any{"jobs": jobs, "result": launch["result"]}
}

func TestBuildTimeLiveReadsTheJournalActivityAndAuditLog(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "build-time", "week.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture map[string]any
	if err := json.Unmarshal(b, &fixture); err != nil {
		t.Fatal(err)
	}
	var days []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/merge-bot/staging":
			if r.URL.Query().Get("repo") != "acme/widgets" || r.URL.Query().Get("by") != "" {
				t.Errorf("stagings read as %s", r.URL.RawQuery)
			}
			day := r.URL.Query().Get("day")
			days = append(days, day)
			serveBuildTimeStagings(w, fixture, day)
		case "/repos/acme/widgets/activity":
			activity := append([]any{
				map[string]any{"id": 1, "ref": "refs/heads/automation/merge-bot/c3000001/1", "timestamp": "2026-12-15T12:00:00Z", "activity_type": "branch_creation"},
				map[string]any{"id": 2, "ref": "refs/heads/checks/staged-build/c3000001/1", "timestamp": "2026-12-16T05:00:00Z", "activity_type": "branch_creation"},
			}, fixture["activity"].([]any)...)
			activity = append(activity, map[string]any{"id": 3, "ref": "refs/heads/checks/staged-build/c3000000/1", "timestamp": "2026-12-08T20:00:00Z", "activity_type": "branch_creation"})
			_ = json.NewEncoder(w).Encode(activity)
		default:
			t.Errorf("unexpected read %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("DISPATCH_URL", server.URL)
	t.Setenv("DISPATCH_TOKEN", "")
	truncatedCreate("plan_jobs", "mbb-a1000003-1-q00031-plan", true)(fixture)
	withMainRun("a1000003", "mbb-a1000003-2-q00032", "2026-12-10T06:12:00Z")(fixture)
	args := fakeGcloudWithUnlabeledCreate(t, fixture["plan_jobs"].([]any), ownJobsPerson, "2026-12-10T06:01:00Z")
	record := filepath.Join(t.TempDir(), "build-time.json")
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), timeProbeArgs("--from", "2026-12-09T05:00:00Z", "--days", "7", "--github-api", server.URL, "--record", record), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("live exit = %d: %s%s", code, &stdout, &stderr)
	}
	if want := []string{"2026-12-08", "2026-12-09", "2026-12-10", "2026-12-11", "2026-12-12", "2026-12-13", "2026-12-14", "2026-12-15", "2026-12-16"}; !slices.Equal(days, want) {
		t.Errorf("read the stagings of %v, want %v", days, want)
	}
	call := strings.Join(args(t), "\n")
	for _, want := range []string{
		"logging\nread\n", "--project=build-project", "--format=json", `resource.labels.cluster_name="build-cluster"`,
		`protoPayload.methodName="io.k8s.batch.v1.jobs.create"`,
		`protoPayload.resourceName=~"^batch/v1/namespaces/builds-ns/jobs/[^/]+-plan(-[a-z0-9]{5})?$"`,
		`timestamp>="2026-12-09T05:00:00Z"`, `timestamp<"2026-12-16T05:00:00Z"`,
	} {
		if !strings.Contains(call, want) {
			t.Errorf("gcloud's call lacks %s:\n%s", want, call)
		}
	}
	if code, text := replay(t, "build-time", record); code != 0 {
		t.Fatalf("replay exit = %d: %s", code, text)
	}
	b, err = os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var recorded map[string]any
	if err := json.Unmarshal(b, &recorded); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"stagings", "activity", "plan_jobs"} {
		got, _ := recorded[key].([]any)
		if len(got) != len(fixture[key].([]any)) {
			t.Errorf("recorded %d %s, want %d", len(got), key, len(fixture[key].([]any)))
		}
	}
	if runs, _ := buildStagingOf(recorded, "a1000003")["main_runs"].([]any); len(runs) != 1 {
		t.Errorf("recorded the main runs %v of staging a1000003, want its one run of main", runs)
	}
	if at, _ := recorded["read_at"].(string); at == "" {
		t.Errorf("the record holds no read_at: %s", b)
	}
}

// A live read of a window that has not ended is UNKNOWN, as a read on 1 January of the 60 days
// from 9 December is.
func TestBuildTimeLiveReadOfAnOpenWindowIsUnknown(t *testing.T) {
	fixture := readFixture[map[string]any](t, "build-time", "week")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/merge-bot/staging":
			serveBuildTimeStagings(w, fixture, r.URL.Query().Get("day"))
		case "/repos/acme/widgets/activity":
			activity := append(slices.Clone(fixture["activity"].([]any)),
				map[string]any{"id": 3, "ref": "refs/heads/main", "timestamp": "2026-12-08T20:00:00Z", "activity_type": "push"})
			_ = json.NewEncoder(w).Encode(activity)
		default:
			t.Errorf("unexpected read %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("DISPATCH_URL", server.URL)
	t.Setenv("DISPATCH_TOKEN", "")
	fakeGcloud(t, gcloudLog(t, fixture["plan_jobs"].([]any)))
	fake := clocktest.New(time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC))
	fake.MoveAtEachArm(t)
	previous := requestClock
	requestClock = fake
	defer func() { requestClock = previous }()
	record := filepath.Join(t.TempDir(), "build-time.json")
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), timeProbeArgs("--from", "2026-12-09T05:00:00Z", "--days", "60", "--github-api", server.URL, "--record", record), &stdout, &stderr)
	const want = "UNKNOWN: the reading began at 2027-01-01T12:00:00Z, before the window's end 2027-02-07T05:00:00Z"
	if text := stdout.String() + stderr.String(); code != 3 || !strings.Contains(text, want) || strings.Contains(text, "PASS") {
		t.Fatalf("live exit = %d, want 3 naming %q: %s", code, want, text)
	}
	if code, text := replay(t, "build-time", record); code != 3 || !strings.Contains(text, want) {
		t.Fatalf("replay exit = %d, want 3 naming %q: %s", code, want, text)
	}
}

func TestBuildTimeActivityPagesStayOnTheGitHubOrigin(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "build-time", "week.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture map[string]any
	if err := json.Unmarshal(b, &fixture); err != nil {
		t.Fatal(err)
	}
	const (
		token   = "dummy-github-token"
		nextURL = "/repositories/1/activity?after=two&per_page=100"
	)
	oldActivity := []any{map[string]any{"id": 1, "ref": "refs/heads/main", "timestamp": "2026-12-01T00:00:00Z", "activity_type": "push"}}
	for _, tc := range []struct {
		name      string
		localPage bool
		code      int
	}{
		{"same-origin-link", true, 0},
		{"off-origin-link", false, 3},
		{"off-origin-redirect", true, 3},
		{"cyclic-link", true, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var elsewhere, pageReads atomic.Int32
			var forwardedToken atomic.Bool
			other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				elsewhere.Add(1)
				if r.Header.Get("Authorization") == "Bearer "+token {
					forwardedToken.Store(true)
				}
				_ = json.NewEncoder(w).Encode(oldActivity)
			}))
			defer other.Close()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/merge-bot/staging":
					serveBuildTimeStagings(w, fixture, r.URL.Query().Get("day"))
				case "/repos/acme/widgets/activity":
					if r.Header.Get("Authorization") != "Bearer "+token {
						t.Error("the GitHub origin did not receive the placeholder credential")
					}
					target := other.URL + nextURL
					if tc.localPage {
						target = "http://" + r.Host + nextURL
					}
					w.Header().Set("Link", "<"+target+`>; rel="next"`)
					_ = json.NewEncoder(w).Encode(fixture["activity"])
				case "/repositories/1/activity":
					reads := pageReads.Add(1)
					if tc.name == "off-origin-redirect" {
						http.Redirect(w, r, other.URL+nextURL, http.StatusFound)
						return
					}
					if tc.name == "cyclic-link" && reads == 1 {
						w.Header().Set("Link", "<http://"+r.Host+nextURL+`>; rel="next"`)
						_ = json.NewEncoder(w).Encode([]any{map[string]any{"id": 2, "ref": "refs/heads/main", "timestamp": "2026-12-09T06:00:00Z", "activity_type": "push"}})
						return
					}
					_ = json.NewEncoder(w).Encode(oldActivity)
				default:
					t.Errorf("unexpected read %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			t.Setenv("DISPATCH_URL", server.URL)
			t.Setenv("DISPATCH_TOKEN", "")
			t.Setenv("GH_TOKEN", token)
			fakeGcloud(t, gcloudLog(t, fixture["plan_jobs"].([]any)))
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), timeProbeArgs("--from", "2026-12-09T05:00:00Z", "--github-api", server.URL), &stdout, &stderr)
			if hits := elsewhere.Load(); hits != 0 {
				t.Errorf("the second origin %s received %d requests, placeholder credential received = %t", other.URL, hits, forwardedToken.Load())
			}
			reads := int32(0)
			if tc.localPage {
				reads = 1
			}
			if got := pageReads.Load(); got != reads {
				t.Errorf("read the GitHub origin's second page %d times, want %d", got, reads)
			}
			fault := "UNKNOWN: "
			switch tc.name {
			case "same-origin-link":
				fault = "the 90th percentile of the week's 10 group runs is 10m0s"
			case "off-origin-link":
				fault = "leaves " + server.URL
			}
			checkResult(t, fixtureCase{tc.name, tc.code, fault}, code, stdout.String()+stderr.String())
		})
	}
}

func TestBuildTimeReplayInvalidSelectors(t *testing.T) {
	t.Parallel()
	for _, arg := range []string{
		"--cluster=", "--project=", "--namespace=", "--principal=", "--ref-prefix=", "--from=", "--days=0",
	} {
		t.Run(arg, func(t *testing.T) {
			name, _, _ := strings.Cut(arg, "=")
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"build-time", "--from-file", "testdata/build-time/week.json", arg}, &stdout, &stderr)
			checkReplayUsage(t, name, code, stdout.String()+stderr.String())
		})
	}
}

func TestBuildTimeLiveArguments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no-from", nil, "--from must be the cutover's time"},
		{"from-not-rfc3339", []string{"--from", "2026-12-09"}, "--from must be the cutover's time"},
		{"no-days", []string{"--from", "2026-12-09T05:00:00Z", "--days", "0"}, "--days must be positive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{"build-time", "--repo", "acme/widgets"}, tc.args...), &stdout, &stderr)
			if code != 2 || !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("exit = %d, want 2 naming %q: %s%s", code, tc.want, &stdout, &stderr)
			}
		})
	}
}
