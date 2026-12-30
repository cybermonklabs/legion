package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func fixtureActions(t *testing.T) *mergebot.StagingConfig {
	t.Helper()
	actions := readFixture[mergebot.StagingConfig](t, "staging", "actions")
	return &actions
}

func writeAuditActions(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "actions.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func stagingPackageJobs(ci job, head string) []job {
	ci.HeadSHA = head
	return []job{
		{ID: ci.ID + 1, Name: "package-part", Status: "completed", Conclusion: "skipped", HeadSHA: head},
		ci,
		{ID: ci.ID + 2, Name: "prepare-packages", Status: "completed", Conclusion: "skipped", HeadSHA: head},
	}
}

func TestStagingPackageJobsInRunAndWindow(t *testing.T) {
	t.Parallel()
	ciOK := job{ID: 80000, Name: "ci-ok", Status: "completed", Conclusion: "success", HeadSHA: windowSHA}
	for _, tc := range []struct {
		name string
		edit func(*windowRun)
	}{
		{"both-skipped", nil},
		{"only-prepare", func(run *windowRun) { run.Jobs = run.Jobs[1:] }},
		{"only-part", func(run *windowRun) { run.Jobs = run.Jobs[:2] }},
		{"no-ci", func(run *windowRun) { run.Jobs = slices.Delete(run.Jobs, 1, 2) }},
		{"duplicate-ci", func(run *windowRun) { run.Jobs = append(run.Jobs, run.Jobs[1]) }},
		{"duplicate-helper", func(run *windowRun) { run.Jobs[0].Name = run.Jobs[2].Name }},
		{"extra-job", func(run *windowRun) {
			run.Jobs = append(run.Jobs, job{Name: "other", Status: "completed", Conclusion: "skipped", HeadSHA: windowSHA})
		}},
		{"wrong-name", func(run *windowRun) { run.Jobs[0].Name = "package-part (1)" }},
		{"ci-ok-mixed", func(run *windowRun) { run.Jobs = append(run.Jobs, ciOK) }},
		{"ci-ok-not-ci", func(run *windowRun) { run.Jobs[1] = ciOK }},
		{"ci-ok-with-ci", func(run *windowRun) { run.Jobs = []job{ciOK, run.Jobs[1]} }},
		{"ci-ok-with-one-helper", func(run *windowRun) { run.Jobs = []job{ciOK, run.Jobs[0]} }},
		{"helper-ran", func(run *windowRun) { run.Jobs[0].Conclusion = "success" }},
		{"helper-running", func(run *windowRun) { run.Jobs[2].Status = "in_progress" }},
		{"helper-cancelled", func(run *windowRun) { run.Jobs[2].Conclusion = "cancelled" }},
		{"helper-no-conclusion", func(run *windowRun) { run.Jobs[0].Conclusion = "" }},
		{"helper-has-steps", func(run *windowRun) { run.Jobs[2].Steps = run.Jobs[1].Steps[:1] }},
		{"helper-no-head", func(run *windowRun) { run.Jobs[0].HeadSHA = "" }},
		{"helper-other-head", func(run *windowRun) { run.Jobs[2].HeadSHA = otherSHA }},
		{"ci-other-head", func(run *windowRun) { run.Jobs[1].HeadSHA = otherSHA }},
		{"all-no-head", func(run *windowRun) { run.Jobs = stagingPackageJobs(run.Jobs[1], "") }},
		{"all-other-head", func(run *windowRun) { run.Jobs = stagingPackageJobs(run.Jobs[1], otherSHA) }},
		{"ci-skipped", func(run *windowRun) { run.Jobs[1].Conclusion = "skipped" }},
		{"ci-cancelled", func(run *windowRun) { run.Jobs[1].Conclusion = "cancelled" }},
		{"ci-failed", func(run *windowRun) { run.Jobs[1].Conclusion = "failure" }},
		{"ci-running", func(run *windowRun) { run.Jobs[1].Status = "in_progress" }},
		{"ci-no-conclusion", func(run *windowRun) { run.Jobs[1].Conclusion = "" }},
		{"stopped-run", func(run *windowRun) { run.Run.Conclusion = "cancelled" }},
		{"extra-invocation", func(run *windowRun) {
			run.BazelBEP.Invocations = append(run.BazelBEP.Invocations, run.BazelBEP.Invocations[1])
		}},
		{"empty-part", func(run *windowRun) { run.BazelBEP.EmptyPart = true }},
		{"build-writes-disabled", func(run *windowRun) {
			run.BazelBEP.Invocations[0].Options["remote_upload_local_results"] = "false"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := readFixture[stagingWindowRecord](t, "staging", "window-pass")
			entry := windowRunOf(t, &window, 9001)
			addWindowPackageJobs(entry)
			if tc.edit != nil {
				tc.edit(entry)
			}
			entry.JobsTotal = new(len(entry.Jobs))
			cache := *entry.BazelBEP
			record := stagingRecord{
				Run: entry.Run, ExpectedSHA: windowSHA, LatestAttempt: 1,
				Caches: map[string]stagingCache{"bazel-bep": cache, "bazel-bep-test-1": cache},
				Jobs:   entry.Jobs,
			}
			for path, out := range map[string]result{"run": checkStaging(&record, options{actions: fixtureActions(t)}), "window": checkStagingWindow(&window, options{actions: fixtureActions(t)})} {
				if passed := len(out.failures)+len(out.unknown) == 0; passed != (tc.edit == nil) {
					t.Errorf("%s: passed=%v, failures=%q, unknown=%q", path, passed, out.failures, out.unknown)
				}
			}
		})
	}
}

func TestStagingPackageJobArtifactsAndReplay(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"complete", 0, "PASS: staging"},
		{"suffixed-only", 3, "uploaded no bazel-bep artifact"},
		{"duplicate", 3, "multiple bazel-bep artifacts"},
		{"wrong-head", 3, "not this run's"},
		{"missing-build", 3, "no build invocation in build.json"},
		{"build-only", 3, "no test invocation in bep.json"},
		{"swapped-files", 3, "no build invocation in build.json"},
		{"incomplete-build", 3, "incomplete Bazel invocation evidence"},
		{"incomplete-test", 3, "incomplete Bazel invocation evidence"},
		{"build-without-cache", 1, "invocation build-invocation has no remote cache"},
		{"partial-jobs", 3, "total_count"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := readFixture[stagingRecord](t, "staging", "synthetic-pass")
			jobs := stagingPackageJobs(job{ID: 1, Name: "ci", Status: "completed", Conclusion: "success"}, fixture.Run.HeadSHA)
			total := len(jobs)
			if tc.name == "partial-jobs" {
				total++
			}
			cache := fixture.Caches["bazel-bep-test-arm64-1"]
			test := cache.Invocations[0]
			test.BEPComplete = tc.name != "incomplete-test"
			build := cacheInvocation{ID: "build-invocation", Command: "build", Options: test.Options, BEPComplete: tc.name != "incomplete-build"}
			cache.Invocations = []cacheInvocation{build, test}
			switch tc.name {
			case "missing-build":
				cache.Invocations = []cacheInvocation{test}
			case "build-only":
				cache.Invocations = []cacheInvocation{build}
			case "swapped-files":
				cache.Invocations = []cacheInvocation{test, build}
			}
			bep := artifact{ID: 600, Name: "bazel-bep"}
			bep.WorkflowRun.ID, bep.WorkflowRun.HeadSHA = fixture.Run.ID, fixture.Run.HeadSHA
			if tc.name == "wrong-head" {
				bep.WorkflowRun.HeadSHA = otherSHA
			}
			leg := bep
			leg.ID, leg.Name = 601, "bazel-bep-test-1"
			artifacts := []artifact{leg, bep}
			switch tc.name {
			case "suffixed-only":
				artifacts = artifacts[:1]
			case "duplicate":
				artifacts[0].Name = bep.Name
			}
			live := stagingLiveHandler(t, fixture)
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				switch request.URL.Path {
				case "/repos/acme/widgets/actions/runs/101/attempts/1/jobs":
					_ = json.NewEncoder(writer).Encode(map[string]any{"total_count": total, "jobs": jobs})
				case "/repos/acme/widgets/actions/runs/101/artifacts":
					_ = json.NewEncoder(writer).Encode(map[string]any{"total_count": len(artifacts), "artifacts": artifacts})
				case "/repos/acme/widgets/actions/artifacts/600/zip", "/repos/acme/widgets/actions/artifacts/601/zip":
					windowBEPArchive(t, writer, cache, tc.name == "build-without-cache")
				default:
					live(writer, request)
				}
			}))
			defer server.Close()
			path := filepath.Join(t.TempDir(), "staging.json")
			for _, args := range [][]string{
				{"staging", "--actions-config", "testdata/staging/actions.json", "--repo", fixture.Repo, "--run", "101", "--sha", fixture.ExpectedSHA, "--github-api", server.URL, "--record", path},
				{"staging", "--actions-config", "testdata/staging/actions.json", "--from-file", path},
			} {
				var output bytes.Buffer
				code := run(t.Context(), args, &output, &output)
				checkResult(t, tc, code, output.String())
			}
			if tc.code == 0 {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var recorded stagingRecord
				if err := json.Unmarshal(data, &recorded); err != nil || len(recorded.Jobs) != 3 || recorded.Jobs[0].HeadSHA != fixture.Run.HeadSHA || len(recorded.Caches) != 1 {
					t.Fatalf("recorded jobs or artifact changed: %s, %v", data, err)
				}
				invocations := recorded.Caches["bazel-bep"].Invocations
				if len(invocations) != 2 || invocations[0].ID != build.ID || invocations[1].ID != test.ID {
					t.Fatalf("expected the build and test in the recording, got %+v", invocations)
				}
			}
		})
	}
}

func TestStagingNamedFixtures(t *testing.T) {
	for _, tc := range []fixtureCase{
		{"synthetic-pass", 0, ""},
		{"bot-actor", 0, ""},
		{"wrong-actor", 1, "run 101 actor is octocat (583231)"},
		{"actor-missing", 3, "run 101 actor is missing or unreadable"},
		{"empty", 3, "jobs"},
		{"dispatch-verdict-name", 1, "ci-ok (dispatch)"},
		{"dispatch-private-names", 1, "private-names (dispatch)"},
		{"title-beside-verdict", 1, "pr-title"},
		{"verdict-missing", 1, "missing job ci-ok"},
		{"private-names-failed", 1, "completed with failure"},
		{"required-job-cancelled", 1, "cancelled"},
		{"required-job-failed", 1, "failure"},
		{"required-job-no-conclusion", 3, "completed"},
		{"required-job-queued", 3, "completed"},
		{"run-no-conclusion", 3, "run"},
		{"run-not-completed", 3, "run"},
		{"run-attempt-2", 3, "attempt"},
		{"staging-no-job-has-run", 3, "completed"},
		{"other-sha", 1, "head_sha"},
		{"one-level-ref", 1, "head_branch"},
		{"other-branch", 1, "head_branch"},
		{"wrong-event", 1, "workflow_dispatch"},
		{"other-workflow", 1, ".github/workflows/ci.yaml"},
		{"merge-ci-workflow", 1, `workflow ".github/workflows/merge-ci.yaml"`},
		{"no-cache-evidence", 3, "bazel-bep-"},
		{"native-cache-unset", 1, "remote cache"},
		{"native-invocations-unreadable", 3, "invocation"},
		{"native-read-disabled", 1, "cache read"},
		{"native-writes-absent", 1, "native writes"},
		{"native-writes-disabled", 1, "native writes"},
		{"one-invocation-without-writes", 1, "bazel-bep-test-x86_64-1"},
		{"bep-other-run", 3, "not this run's"},
		{"bep-other-head", 3, "not this run's"},
		{"re-run-replaces-artifacts", 3, "latest attempt is 2"},
		{"all-legs-empty", 3, "all empty legs"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkFixture(t, "staging", tc) })
	}
}

// TestStagingReadsTheSingleJobBesideOtherJobs: a push run of the one-job workflow can list other jobs
// beside its configured single job. The check reads the single job by name, so a job beside it that
// passed or was skipped leaves a clean run, and a failed one fails the run's conclusion. A run that
// does not list the single job exactly once has no single job to read.
func TestStagingReadsTheSingleJobBesideOtherJobs(t *testing.T) {
	t.Parallel()
	base := readFixture[stagingRecord](t, "staging", "synthetic-pass")
	single := base.Jobs[slices.IndexFunc(base.Jobs, func(j job) bool { return j.Name == "ci-ok" })]
	single.Name = "ci"
	cache := base.Caches["bazel-bep-test-arm64-1"]
	cache.Invocations[0].BEPComplete = true
	base.Caches = map[string]stagingCache{"bazel-bep": cache}
	beside := func(conclusion string) job {
		return job{ID: single.ID + 1, Name: "report", Status: "completed", Conclusion: conclusion}
	}
	for _, tc := range []struct {
		name              string
		jobs              []job
		run               string
		onlySingle        bool
		failures, unknown []string
	}{
		{name: "beside a passed job", jobs: []job{single, beside("success")}, run: "success"},
		{name: "beside a skipped job", jobs: []job{beside("skipped"), single}, run: "success"},
		// The report job publishes the run's results and tests nothing of the group, so a run that
		// failed in it alone lands the staging, as the bot judges it.
		{name: "beside a failed report job", jobs: []job{single, beside("failure")}, run: "failure"},
		{name: "beside a failed report job and a failed other job", run: "failure",
			jobs:     []job{single, beside("failure"), {ID: single.ID + 2, Name: "lint", Status: "completed", Conclusion: "failure"}},
			failures: []string{"run 101 completed with failure, not success", "run 101 lists the jobs [lint] beside ci; a staging run lists ci, and may list report and the two package jobs where it skipped both, and no other job"}},
		{name: "the single job itself failed beside a passed report job", run: "failure",
			jobs:     []job{{ID: 4, Name: "ci", Status: "completed", Conclusion: "failure"}, beside("success")},
			failures: []string{"run 101 completed with failure, not success", "required job ci (4) completed with failure, not success"}},
		{name: "only the single job configured, beside a passed job", jobs: []job{single, beside("success")}, run: "success", onlySingle: true},
		{name: "only the single job configured, and it is missing", jobs: []job{beside("success")}, run: "success", onlySingle: true,
			failures: []string{"run 101 does not list the configured job ci exactly once"}},
		{name: "only the single job configured, and it is listed twice", jobs: []job{single, single}, run: "success", onlySingle: true,
			failures: []string{"run 101 does not list the configured job ci exactly once"}, unknown: []string{"run has duplicate job ci"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := base
			r.Jobs, r.Run.Conclusion = tc.jobs, tc.run
			actions := *base.Actions
			if tc.onlySingle {
				actions.VerdictJob = ""
			}
			r.Actions = &actions
			out := checkStaging(&r, options{})
			if !slices.Equal(out.failures, tc.failures) || !slices.Equal(out.unknown, tc.unknown) {
				t.Fatalf("failures %q, unknown %q; want failures %q and unknowns %q", out.failures, out.unknown, tc.failures, tc.unknown)
			}
		})
	}
}

func TestStagingDistinguishesThePushRunFromPullRequestCI(t *testing.T) {
	t.Parallel()
	r := readFixture[stagingRecord](t, "staging", "synthetic-pass")
	r.Repo = "cybermonklabs/legion"
	verdict := r.Jobs[slices.IndexFunc(r.Jobs, func(j job) bool { return j.Name == "ci-ok" })]
	verdict.Name = "ci"
	r.Jobs = []job{verdict}
	cache := r.Caches["bazel-bep-test-arm64-1"]
	cache.Invocations[0].BEPComplete = true
	r.Caches = map[string]stagingCache{"bazel-bep": cache}
	for _, event := range []string{"push", "pull_request"} {
		t.Run(event, func(t *testing.T) {
			r.Run.Event = event
			out := checkStaging(&r, options{})
			var want []string
			if event == "pull_request" {
				want = []string{`run 101 event is "pull_request", not push`}
			}
			if !slices.Equal(out.failures, want) || len(out.unknown) != 0 {
				t.Fatalf("failures %q, unknown %q; want failures %q and no unknowns", out.failures, out.unknown, want)
			}
		})
	}
}

func TestStagingJudgesARecordedPushRunOfCIYAMLByItsConclusionsAlone(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"staging", "--actions-config", "testdata/staging/actions.json", "--from-file", filepath.Join("testdata", "staging", "push-recorded-jobs.json")}, &stdout, &stderr)
	want := []string{
		"FAIL: run 49673787694 completed with failure, not success",
		"FAIL: run 49673787694 actor is sjawhar-agent[bot] (329211056), not legion-implementer[bot] (343353655)",
		"FAIL: run 49673787694 triggering_actor is sjawhar-agent[bot] (329211056), not legion-implementer[bot] (343353655)",
		"FAIL: required job ci-ok (153051277099) completed with failure, not success",
	}
	if got := strings.Split(strings.TrimSpace(stderr.String()), "\n"); code != 1 || stdout.Len() != 0 || !slices.Equal(got, want) {
		t.Fatalf("exit=%d stdout=%q stderr lines=%q, want exit 1 and exactly %q", code, &stdout, got, want)
	}
}

var (
	standInBot     = map[string]any{"login": "legion-implementer[bot]", "id": 343353655, "type": "Bot"}
	standInAgent   = map[string]any{"login": "sjawhar-agent[bot]", "id": 329211056, "type": "Bot"}
	standInActions = map[string]any{"login": "github-actions[bot]", "id": 41898282, "type": "Bot"}
	standInPerson  = map[string]any{"login": "octocat", "id": 583231, "type": "User"}
)

func stagingRunJSON(t *testing.T, attempt int, actor, triggering map[string]any) map[string]any {
	t.Helper()
	run := readFixture[map[string]any](t, "staging", "synthetic-pass")["run"].(map[string]any)
	run["run_attempt"], run["actor"], run["triggering_actor"] = attempt, actor, triggering
	return run
}

func stagingRunStandIn(t *testing.T, fixture stagingRecord, attemptOne, latest map[string]any) *httptest.Server {
	t.Helper()
	live := stagingLiveHandler(t, fixture)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var answer map[string]any
		switch r.URL.Path {
		case "/repos/acme/widgets/actions/runs/101/attempts/1":
			answer = attemptOne
		case "/repos/acme/widgets/actions/runs/101":
			answer = latest
		default:
			live(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Error(err)
		}
	}))
}

func TestStagingCollectsTheActor(t *testing.T) {
	fixture := readFixture[stagingRecord](t, "staging", "synthetic-pass")
	server := stagingRunStandIn(t, fixture, stagingRunJSON(t, 1, standInBot, standInAgent), stagingRunJSON(t, 2, standInBot, standInActions))
	defer server.Close()
	var collected stagingRecord
	c := &apiClient{http: server.Client(), github: server.URL}
	if err := collectStaging(t.Context(), c, options{repo: "acme/widgets", run: 101, sha: fixture.ExpectedSHA, actions: fixtureActions(t)}, &collected); err != nil {
		t.Fatal(err)
	}
	if collected.LatestAttempt != 2 {
		t.Errorf("the record's latest attempt is %d, want the run object's 2", collected.LatestAttempt)
	}
	b, err := json.MarshalIndent(&collected, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	var written struct {
		Run map[string]json.RawMessage `json:"run"`
	}
	if err := json.Unmarshal(b, &written); err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]string{
		"actor":            `{"login":"legion-implementer[bot]","id":343353655}`,
		"triggering_actor": `{"login":"sjawhar-agent[bot]","id":329211056}`,
	} {
		var got bytes.Buffer
		if raw, ok := written.Run[field]; !ok {
			t.Errorf("the record's run drops its %s; it holds %v", field, slices.Sorted(maps.Keys(written.Run)))
		} else if err := json.Compact(&got, raw); err != nil || got.String() != want {
			t.Errorf("the record writes the run's %s as %s, want attempt 1's %s", field, raw, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestStagingReRunByAnotherActorIsRefused(t *testing.T) {
	fixture := readFixture[stagingRecord](t, "staging", "synthetic-pass")
	server := stagingRunStandIn(t, fixture, stagingRunJSON(t, 1, standInBot, standInBot), stagingRunJSON(t, 2, standInBot, standInPerson))
	defer server.Close()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"staging", "--actions-config", "testdata/staging/actions.json", "--repo", "acme/widgets", "--run", "101", "--sha", fixture.ExpectedSHA, "--github-api", server.URL}, &stdout, &stderr)
	want := "UNKNOWN: run 101's latest attempt is 2, so its bazel-bep- artifacts may be a later attempt's"
	if code != 3 || strings.Contains(stdout.String(), "PASS") || strings.TrimSpace(stderr.String()) != want {
		t.Fatalf("exit=%d stdout=%q stderr=%q, want exit 3 and exactly %q", code, &stdout, &stderr, want)
	}
}

func TestStagingActorIdentity(t *testing.T) {
	bot := &runActor{Login: "legion-implementer[bot]", ID: 343353655}
	person := &runActor{Login: "octocat", ID: 583231}
	oldBot := &runActor{Login: "legion-implementer[bot]", ID: 271566630}
	renamed := &runActor{Login: "legion-implementer-2[bot]", ID: 343353655}
	for _, tc := range []struct {
		name              string
		actor, triggering *runActor
		failures, unknown []string
	}{
		{name: "bot", actor: bot, triggering: bot},
		{name: "person-actor", actor: person, triggering: bot,
			failures: []string{"run 101 actor is octocat (583231), not legion-implementer[bot] (343353655)"}},
		{name: "person-triggering-actor", actor: bot, triggering: person,
			failures: []string{"run 101 triggering_actor is octocat (583231), not legion-implementer[bot] (343353655)"}},
		{name: "old-app-bot-actor", actor: oldBot, triggering: bot,
			failures: []string{"run 101 actor is legion-implementer[bot] (271566630), not legion-implementer[bot] (343353655)"}},
		{name: "old-app-bot-triggering-actor", actor: bot, triggering: oldBot,
			failures: []string{"run 101 triggering_actor is legion-implementer[bot] (271566630), not legion-implementer[bot] (343353655)"}},
		{name: "bot-id-other-login-actor", actor: renamed, triggering: bot,
			failures: []string{"run 101 actor is legion-implementer-2[bot] (343353655), not legion-implementer[bot] (343353655)"}},
		{name: "bot-id-other-login-triggering-actor", actor: bot, triggering: renamed,
			failures: []string{"run 101 triggering_actor is legion-implementer-2[bot] (343353655), not legion-implementer[bot] (343353655)"}},
		{name: "actor-absent", triggering: bot, unknown: []string{"run 101 actor is missing or unreadable"}},
		{name: "triggering-actor-absent", actor: bot, unknown: []string{"run 101 triggering_actor is missing or unreadable"}},
		{name: "both-absent", unknown: []string{"run 101 actor is missing or unreadable", "run 101 triggering_actor is missing or unreadable"}},
		{name: "actor-without-login", actor: &runActor{ID: 343353655}, triggering: bot,
			unknown: []string{"run 101 actor is missing or unreadable"}},
		{name: "actor-without-id", actor: &runActor{Login: "legion-implementer[bot]"}, triggering: bot,
			unknown: []string{"run 101 actor is missing or unreadable"}},
		{name: "actor-negative-id", actor: &runActor{Login: "legion-implementer[bot]", ID: -343353655}, triggering: bot,
			unknown: []string{"run 101 actor is missing or unreadable"}},
		{name: "triggering-actor-without-login", actor: bot, triggering: &runActor{ID: 343353655},
			unknown: []string{"run 101 triggering_actor is missing or unreadable"}},
		{name: "triggering-actor-without-id", actor: bot, triggering: &runActor{Login: "legion-implementer[bot]"},
			unknown: []string{"run 101 triggering_actor is missing or unreadable"}},
		{name: "person-actor-without-id", actor: &runActor{Login: "octocat"}, triggering: bot,
			unknown: []string{"run 101 actor is missing or unreadable"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := readFixture[stagingRecord](t, "staging", "synthetic-pass")
			r.Run.Actor, r.Run.TriggeringActor = tc.actor, tc.triggering
			out := checkStaging(&r, options{})
			if !slices.Equal(out.failures, tc.failures) || !slices.Equal(out.unknown, tc.unknown) {
				t.Fatalf("failures %q, unknown %q; want failures %q, unknown %q", out.failures, out.unknown, tc.failures, tc.unknown)
			}
		})
	}
}
