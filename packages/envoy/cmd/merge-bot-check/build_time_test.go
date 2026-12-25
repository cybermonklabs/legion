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
	"sync"
	"testing"
	"time"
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
			map[string]any{"name": run.stem + "-plan", "role": "plan", "part": float64(0), "end": "complete"},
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
		"n": float64(n), "ref": "automation/merge-bot-build/" + group + "/" + string(rune('0'+n)), "reason": reason, "intended_at": intended, "sent_at": sent,
		"build": map[string]any{"jobs": jobs, "result": result},
	}
}

func withBuildStaging(id, start string, ended any, verdict string, runs ...buildRun) func(map[string]any) {
	return func(m map[string]any) {
		group := "c3" + id[2:]
		pushes := []any{}
		for i, run := range runs {
			pushes = append(pushes, buildPushOf(i+1, group, start, run))
		}
		m["stagings"] = append(buildStagings(m), map[string]any{"id": id, "tester": "build", "sha": strings.Repeat("c", 40), "started_at": buildMinutes(start, -0.5),
			"ended_at": ended, "verdict": verdict, "pushes": pushes})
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
			ref := "automation/merge-bot-build/" + group + "/" + string(rune('2'+i))
			renumbered["refs/heads/"+push["ref"].(string)] = "refs/heads/" + ref
			push["n"], push["ref"], push["reason"] = float64(i+2), ref, "runs_again"
		}
		s["pushes"] = append([]any{earlier}, pushes...)
		for _, a := range m["activity"].([]any) {
			if a := a.(map[string]any); renumbered[a["ref"].(string)] != "" {
				a["ref"] = renumbered[a["ref"].(string)]
			}
		}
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

func withPlanJob(job, principal, at string) func(map[string]any) {
	return func(m map[string]any) {
		m["plan_jobs"] = append(m["plan_jobs"].([]any), map[string]any{"timestamp": at, "method": "io.k8s.batch.v1.jobs.create",
			"resource": buildJobsPath + job, "principal": principal, "status_code": float64(0)})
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
		weeklyRef   = "automation/merge-bot-build/b2000003-0000-4000-8000-000000000003/1"
		weeklyPush  = "not as launch 1 of staging a1000003-0000-4000-8000-000000000003 pushed it: commit 00000000000000000000000000000000000003ec, between 2026-12-10T05:59:55Z and 2026-12-10T06:00:00Z"
	)
	for _, tc := range []struct {
		name  string
		edit  func(map[string]any)
		code  int
		fault string
	}{
		{"pass", nil, 0, "launch 1 of staging a100000b-0000-4000-8000-00000000000b never pushed"},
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
		{"ref-without-launch", withBuildActivity("automation/merge-bot-build/c3000099-0000-4000-8000-000000000099/1", "2026-12-12T10:00:00Z"), 1,
			"GitHub's activity shows automation/merge-bot-build/c3000099-0000-4000-8000-000000000099/1 pushed at 2026-12-12T10:00:00Z (activity 9999), and no launch in the journal pushed it"},
		{"ref-of-a-launch-that-never-pushed", withBuildActivity("automation/merge-bot-build/b200000b-0000-4000-8000-00000000000b/1", "2026-12-15T18:00:00Z"), 1,
			"no launch in the journal pushed it"},
		{"second-push-at-a-launchs-ref", withBuildActivity(weeklyRef, "2026-12-10T07:00:00Z"), 1,
			"GitHub's activity shows " + weeklyRef + " pushed with commit " + strings.Repeat("9", 40) + " at 2026-12-10T07:00:00Z (activity 9999), " + weeklyPush},
		{"push-at-a-launchs-ref-with-another-commit", editedActivity(1004, func(a map[string]any) { a["after"] = strings.Repeat("9", 40) }), 1,
			"GitHub's activity shows " + weeklyRef + " pushed with commit " + strings.Repeat("9", 40) + " at 2026-12-10T06:00:00Z (activity 1004), " + weeklyPush},
		{"push-at-a-launchs-ref-at-another-time", editedActivity(1004, func(a map[string]any) { a["timestamp"] = "2026-12-10T06:05:00Z" }), 1,
			"GitHub's activity shows " + weeklyRef + " pushed with commit 00000000000000000000000000000000000003ec at 2026-12-10T06:05:00Z (activity 1004), " + weeklyPush},
		{"staging-without-commit", func(m map[string]any) { delete(buildStagingOf(m, weekly), "sha") }, 3,
			"build-service staging a1000003-0000-4000-8000-000000000003 names no commit"},
		{"plan-job-without-launch", withPlanJob("mbb-a1000099-1-q99999-plan", ownJobsDispatch, "2026-12-12T10:00:10Z"), 1,
			"the audit log shows Dispatch's principal " + ownJobsDispatch + " creating plan Job mbb-a1000099-1-q99999-plan at 2026-12-12T10:00:10Z, and no launch in the journal sent it"},
		{"plan-job-without-launch-generated-name", withPlanJob("mbb-a1000099-1-q99999-plan-x7k2p", ownJobsDispatch, "2026-12-12T10:00:10Z"), 1,
			"the audit log shows Dispatch's principal " + ownJobsDispatch + " creating plan Job mbb-a1000099-1-q99999-plan-x7k2p at 2026-12-12T10:00:10Z, and no launch in the journal sent it"},
		{"generated-job-names", allEdits(renamedBuildJob("mbb-a1000003-1-q00031-plan", "mbb-a1000003-1-q00031-plan-x7k2p"), renamedBuildJob("mbb-a1000003-1-q00031-p1", "mbb-a1000003-1-q00031-p1-m4n8q")), 0,
			"the 90th percentile of the week's 10 group runs is 10m0s, at most 10 minutes"},
		{"truncated-plan-create-with-job-labels", truncatedCreate("plan_jobs", "mbb-a1000003-1-q00031-plan", true), 0,
			"the 90th percentile of the week's 10 group runs is 10m0s, at most 10 minutes"},
		{"truncated-plan-create-without-launch", allEdits(withPlanJob("mbb-a1000099-1-q99999-plan", ownJobsDispatch, "2026-12-12T10:00:10Z"),
			func(m map[string]any) {
				m["plan_jobs"].([]any)[len(m["plan_jobs"].([]any))-1].(map[string]any)["uid"] = "uid-mbb-a1000099"
			},
			truncatedCreate("plan_jobs", "mbb-a1000099-1-q99999-plan", true)), 1,
			"the audit log shows Dispatch's principal " + ownJobsDispatch + " creating plan Job mbb-a1000099-1-q99999-plan at 2026-12-12T10:00:10Z, and no launch in the journal sent it"},
		{"truncated-create-without-job-labels", truncatedCreate("plan_jobs", "mbb-a1000003-1-q00031-plan", false), 3,
			"the audit log's create at 2026-12-10T06:00:10Z by " + ownJobsDispatch + " is truncated (audit.k8s.io/truncated) and carries no build-jobs/job-name and build-jobs/job-uid labels, so it names no Job"},
		{"plan-job-named-outside-the-scheme-in-both-sources", renamedBuildJob("mbb-a1000003-1-q00031-plan", "remote-a1000003-plan"), 3,
			`push 1 of staging a1000003-0000-4000-8000-000000000003 names Job "remote-a1000003-plan", which is not named as the build service names its Jobs, mbb-<8 hex>-<push n>-<6 lowercase alphanumerics>-plan or -p<i>`},
		{"part-job-named-outside-the-scheme", renamedBuildJob("mbb-a1000003-1-q00031-p1", "mbb-a1000003-1-q00031-part1"), 3,
			`push 1 of staging a1000003-0000-4000-8000-000000000003 names Job "mbb-a1000003-1-q00031-part1", which is not named as the build service names its Jobs`},
		{"audit-log-empty-while-the-journal-records-plan-jobs", func(m map[string]any) { m["plan_jobs"] = []any{} }, 3,
			"the audit log shows no plan Job created in the week, and the journal records 11 plan Jobs of launches pushed in it"},
		{"result-before-its-retry", withResultAt("a1000004", 1, "2026-12-10T12:02:30Z"), 3,
			"push 2 of staging a1000004-0000-4000-8000-000000000004 has a passed result recorded at 2026-12-10T12:02:30Z, before its push at 2026-12-10T12:03:00Z"},
		{"earlier-result-before-its-push", withResultAt("a1000004", 0, "2026-12-10T11:59:30Z"), 3,
			"push 1 of staging a1000004-0000-4000-8000-000000000004 has a none result recorded at 2026-12-10T11:59:30Z, before its push at 2026-12-10T12:00:00Z"},
		{"no-full-run", func(m map[string]any) {
			m["stagings"] = slices.DeleteFunc(buildStagings(m), func(s any) bool {
				id := s.(map[string]any)["id"].(string)
				return !strings.HasPrefix(id, neverPushed) && !strings.HasPrefix(id, "a1000032")
			})
			m["activity"], m["plan_jobs"] = []any{}, []any{}
		}, 3, "the week holds no full run"},
		{"open-runs-could-cross", allEdits(
			withBuildStaging("a1000013-0000-4000-8000-000000000013", buildMinutes(buildWeekEnd, -5), nil, "", buildRun{pushed: true, jobs: true, stem: "mbb-a1000013-1-r00004", withoutResult: true}),
			withBuildStaging("a1000014-0000-4000-8000-000000000014", buildMinutes(buildWeekEnd, -3), nil, "", buildRun{pushed: true, withoutResult: true}),
		), 3, "runs open under 10 minutes at the week's end could move the 90th percentile across 10 minutes (runs 12, at most 10 minutes 9, open 2, needed 11)"},
		{"open-runs-past-ten-minutes", allEdits(
			withBuildStaging("a1000013-0000-4000-8000-000000000013", buildMinutes(buildWeekEnd, -15), nil, "", buildRun{pushed: true, jobs: true, stem: "mbb-a1000013-1-r00005", withoutResult: true}),
			withBuildStaging("a1000014-0000-4000-8000-000000000014", buildMinutes(buildWeekEnd, -10), nil, "", buildRun{pushed: true, withoutResult: true}),
		), 1, "the 90th percentile of the week's 12 group runs is a run that ended with no result or ran over 10 minutes open, over 10 minutes"},
		{"result-after-the-weeks-end", withBuildStaging("a1000013-0000-4000-8000-000000000013", buildMinutes(buildWeekEnd, -4), buildMinutes(buildWeekEnd, 3), "passed",
			buildRun{pushed: true, jobs: true, stem: "mbb-a1000013-1-r00006", outcome: "passed", resultAt: 7}), 3,
			"runs open under 10 minutes at the week's end could move the 90th percentile across 10 minutes (runs 11, at most 10 minutes 9, open 1, needed 10)"},
		{"stagings-not-recorded", func(m map[string]any) { delete(m, "stagings") }, 3, "no read of the bot's stagings"},
		{"activity-not-recorded", func(m map[string]any) { delete(m, "activity") }, 3, "no read of GitHub's repository activity"},
		{"audit-log-not-recorded", func(m map[string]any) { delete(m, "plan_jobs") }, 3, "no read of the manager's audit log"},
		{"read-error", func(m map[string]any) {
			m["read_error"] = "GitHub cybermonklabs/legion activity ends before 2026-12-09T05:00:00Z"
		}, 3, "activity ends before"},
		{"no-window", func(m map[string]any) { delete(m, "from") }, 3, "names no week and namespace"},
		{"no-namespace", func(m map[string]any) { delete(m, "namespace") }, 3, "names no week and namespace"},
		{"tester-unread", func(m map[string]any) { delete(buildStagingOf(m, weekly), "tester") }, 3, "staging a1000003-0000-4000-8000-000000000003 names no tester"},
		{"push-without-build-record", func(m map[string]any) {
			delete(buildStagingOf(m, weekly)["pushes"].([]any)[0].(map[string]any), "build")
		}, 3, "push 1 of build-service staging a1000003-0000-4000-8000-000000000003 carries no build record"},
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
			checkFindings(t, fixtureCase{tc.name, tc.code, tc.fault}, nil, code, text)
		})
	}
}

// If this test fails because it is brittle, delete it.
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
			if r.URL.Query().Get("repo") != "cybermonklabs/legion" || r.URL.Query().Get("by") != "" {
				t.Errorf("stagings read as %s", r.URL.RawQuery)
			}
			day := r.URL.Query().Get("day")
			days = append(days, day)
			stagings := []any{}
			for _, s := range buildStagings(fixture) {
				if strings.HasPrefix(s.(map[string]any)["started_at"].(string), day) {
					stagings = append(stagings, s)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"stagings": stagings})
		case "/repos/cybermonklabs/legion/activity":
			activity := append([]any{
				map[string]any{"id": 1, "ref": "refs/heads/automation/merge-bot/c3000001/1", "timestamp": "2026-12-15T12:00:00Z", "activity_type": "branch_creation"},
				map[string]any{"id": 2, "ref": "refs/heads/automation/merge-bot-build/c3000001/1", "timestamp": "2026-12-16T05:00:00Z", "activity_type": "branch_creation"},
			}, fixture["activity"].([]any)...)
			activity = append(activity, map[string]any{"id": 3, "ref": "refs/heads/automation/merge-bot-build/c3000000/1", "timestamp": "2026-12-08T20:00:00Z", "activity_type": "branch_creation"})
			_ = json.NewEncoder(w).Encode(activity)
		default:
			t.Errorf("unexpected read %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("DISPATCH_URL", server.URL)
	t.Setenv("DISPATCH_TOKEN", "")
	args := fakeGcloud(t, gcloudLog(t, fixture["plan_jobs"].([]any)))
	record := filepath.Join(t.TempDir(), "build-time.json")
	var stdout, stderr bytes.Buffer
	setBuildManager(t, "")
	code := run(t.Context(), []string{"build-time", "--from", "2026-12-09T05:00:00Z", "--days", "7", "--github-api", server.URL, "--record", record}, &stdout, &stderr)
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
		`(protoPayload.resourceName=~"^batch/v1/namespaces/builds-ns/jobs/[^/]+-plan(-[a-z0-9]{5})?$" OR (protoPayload.resourceName="batch/v1/namespaces/builds-ns/jobs" AND labels."audit.k8s.io/truncated"="true"))`,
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
}

// If this test fails because it is brittle, delete it.
func TestBuildTimeActivityPagesStayOnTheGitHubOrigin(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "build-time", "week.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture map[string]any
	if err := json.Unmarshal(b, &fixture); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var elsewhere []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		elsewhere = append(elsewhere, r.URL.Path+" Authorization="+r.Header.Get("Authorization"))
		mu.Unlock()
		_ = json.NewEncoder(w).Encode([]any{map[string]any{"id": 1, "ref": "refs/heads/main", "timestamp": "2026-12-01T00:00:00Z", "activity_type": "push"}})
	}))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/merge-bot/staging":
			stagings := []any{}
			for _, s := range buildStagings(fixture) {
				if strings.HasPrefix(s.(map[string]any)["started_at"].(string), r.URL.Query().Get("day")) {
					stagings = append(stagings, s)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"stagings": stagings})
		case "/repos/cybermonklabs/legion/activity":
			w.Header().Set("Link", "<"+other.URL+`/repositories/1/activity?after=two&per_page=100>; rel="next"`)
			_ = json.NewEncoder(w).Encode(fixture["activity"])
		default:
			t.Errorf("unexpected read %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("DISPATCH_URL", server.URL)
	t.Setenv("DISPATCH_TOKEN", "")
	t.Setenv("GH_TOKEN", "dummy-github-token")
	fakeGcloud(t, gcloudLog(t, fixture["plan_jobs"].([]any)))
	var stdout, stderr bytes.Buffer
	setBuildManager(t, "")
	code := run(t.Context(), []string{"build-time", "--from", "2026-12-09T05:00:00Z", "--github-api", server.URL}, &stdout, &stderr)
	mu.Lock()
	defer mu.Unlock()
	if len(elsewhere) != 0 {
		t.Errorf("the second origin %s was read: %q", other.URL, elsewhere)
	}
	if want := "leaves " + server.URL; code != 3 || !strings.Contains(stderr.String(), want) || strings.Contains(stdout.String(), "PASS") {
		t.Fatalf("exit %d, want 3 naming %q: %s%s", code, want, &stdout, &stderr)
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
			code := run(t.Context(), append([]string{"build-time"}, tc.args...), &stdout, &stderr)
			if code != 2 || !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("exit = %d, want 2 naming %q: %s%s", code, tc.want, &stdout, &stderr)
			}
		})
	}
}
