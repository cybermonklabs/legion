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
	"strconv"
	"strings"
	"testing"
)

func fixtureActions(t *testing.T) *stagingConfig {
	t.Helper()
	actions := readFixture[stagingConfig](t, "staging", "actions")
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

// The merge bot the recorded fixtures were taken with. A live run of those fixtures names it in
// its flags; their replays take it from the record.
var stagingBot = runActor{Login: "legion-implementer[bot]", ID: 343353655}

func legionBotFlags() []string {
	return []string{"--bot-login", stagingBot.Login, "--bot-user-id", strconv.FormatInt(stagingBot.ID, 10)}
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
				Run: entry.Run, ExpectedSHA: windowSHA, LatestAttempt: 1, Bot: &stagingBot,
				Caches: map[string]stagingCache{"bazel-bep": cache, "bazel-bep-test-1": cache},
				Jobs:   entry.Jobs,
			}
			o := options{actions: fixtureActions(t)}
			for path, out := range map[string]result{"run": checkStaging(&record, o), "window": checkStagingWindow(&window, o)} {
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
					windowBEPArchive(t, writer, cache, tc.name == "build-without-cache", false)
				default:
					live(writer, request)
				}
			}))
			defer server.Close()
			path := filepath.Join(t.TempDir(), "staging.json")
			for _, args := range [][]string{
				append([]string{"staging", "--actions-config", "testdata/staging/actions.json", "--repo", fixture.Repo, "--run", "101", "--sha", fixture.ExpectedSHA, "--shared-cache", "required", "--github-api", server.URL, "--record", path}, legionBotFlags()...),
				{"staging", "--from-file", path},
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
		{"title-beside-verdict", 1, "pr-title"},
		{"verdict-missing", 1, "missing job ci-ok"},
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

func TestStagingRejectsExtraJobsWhenOnlyTheSingleJobIsConfigured(t *testing.T) {
	r := readFixture[stagingRecord](t, "staging", "synthetic-pass")
	for i := range r.Jobs {
		if r.Jobs[i].Name == r.Actions.VerdictJob {
			r.Jobs[i].Name = r.Actions.SingleJob
		}
	}
	r.Actions.VerdictJob, r.Actions.SkippedJobs = "", nil

	out := checkStaging(&r, options{})
	want := "run 101 must contain only the configured job ci"
	if !slices.Equal(out.failures, []string{want}) || len(out.unknown) != 0 {
		t.Fatalf("failures %q, unknown %q; want %q and no unknowns", out.failures, out.unknown, want)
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
	args := []string{"staging", "--actions-config", "testdata/staging/actions.json", "--shared-cache", "required", "--repo", "acme/widgets", "--run", "101", "--sha", fixture.ExpectedSHA, "--github-api", server.URL}
	code := run(t.Context(), append(args, legionBotFlags()...), &stdout, &stderr)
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

func recordInvocations(t *testing.T, record map[string]any) []map[string]any {
	t.Helper()
	var caches []any
	if pushes, ok := record["pushes"].([]any); ok {
		for _, p := range pushes {
			runs, _ := p.(map[string]any)["runs"].([]any)
			for _, r := range runs {
				if bep, ok := r.(map[string]any)["bazel_bep"].(map[string]any); ok {
					caches = append(caches, bep)
				}
			}
		}
	} else {
		for _, cache := range record["caches"].(map[string]any) {
			caches = append(caches, cache)
		}
	}
	var out []map[string]any
	for _, cache := range caches {
		invocations, _ := cache.(map[string]any)["invocations"].([]any)
		for _, invocation := range invocations {
			out = append(out, invocation.(map[string]any))
		}
	}
	if len(out) == 0 {
		t.Fatal("the record holds no invocation")
	}
	return out
}

// TestStagingJudgesCacheUseByTheSharedCacheSetting: a staging record names the shared cache
// setting its live read was given (--shared-cache). Under none, a build or test invocation with no
// remote cache and no native writes passes, and one that names a remote cache fails. Under
// required, and in a record that names no setting, one with no remote cache fails as before. A
// setting the check does not know leaves the record unread. Under none the rules that do not
// concern the shared cache still hold. A run read and a window read are judged alike.
func TestStagingJudgesCacheUseByTheSharedCacheSetting(t *testing.T) {
	t.Parallel()
	uncached := func(invocation map[string]any) {
		options := invocation["options"].(map[string]any)
		delete(options, "remote_cache")
		delete(options, "remote_upload_local_results")
	}
	uncachedAnd := func(edit func(invocation, options map[string]any)) func(map[string]any) {
		return func(invocation map[string]any) {
			uncached(invocation)
			edit(invocation, invocation["options"].(map[string]any))
		}
	}
	for _, tc := range []struct {
		name, setting string
		edit          func(map[string]any)
		code          int
		fault         string
	}{
		{"none-without-a-cache", "none", uncached, 0, "PASS: staging"},
		{"none-with-a-cache", "none", nil, 1, "names the remote cache grpc://"},
		{"required-without-a-cache", "required", uncached, 1, "has no remote cache"},
		{"unset-without-a-cache", "", uncached, 1, "has no remote cache"},
		{"required-with-the-cache", "required", nil, 0, "PASS: staging"},
		{"unknown-setting", "maybe", nil, 3, `shared_cache "maybe"`},
		{"none-cache-read-disabled", "none", uncachedAnd(func(_, o map[string]any) { o["remote_accept_cached"] = "false" }), 1, "disables the cache read"},
		{"none-cached-test-results-disabled", "none", uncachedAnd(func(_, o map[string]any) { o["cache_test_results"] = "no" }), 1, "disables cached test results"},
		{"none-invocation-facts-unreadable", "none", uncachedAnd(func(i, _ map[string]any) { i["id"] = "" }), 3, "invocation facts are unreadable"},
		{"none-no-build-test-or-run", "none", uncachedAnd(func(i, _ map[string]any) { i["command"] = "query" }), 3, "enumerated no build, test or run invocation evidence"},
	} {
		for _, fixture := range []string{"synthetic-pass", "window-pass"} {
			t.Run(fixture+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				record := readFixture[map[string]any](t, "staging", fixture)
				if tc.setting != "" {
					record["shared_cache"] = tc.setting
				}
				if tc.edit != nil {
					for _, invocation := range recordInvocations(t, record) {
						tc.edit(invocation)
					}
				}
				data, err := json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(t.TempDir(), "record.json")
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
				var stdout, stderr bytes.Buffer
				code := run(t.Context(), []string{"staging", "--from-file", path, "--actions-config", "testdata/staging/actions.json"}, &stdout, &stderr)
				if text := stdout.String() + stderr.String(); code != tc.code || !strings.Contains(text, tc.fault) {
					t.Fatalf("exit=%d output=%q, want exit %d with %q", code, text, tc.code, tc.fault)
				}
			})
		}
	}
}

func TestStagingSharedCacheArgument(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		args  []string
		fault string
	}{
		{"an unknown setting", []string{"--run", "101", "--shared-cache", "maybe"}, "--shared-cache"},
		{"an empty setting", []string{"--run", "101", "--shared-cache="}, "--shared-cache"},
		{"an empty setting on a recorded read", []string{"--from-file", filepath.Join("testdata", "staging", "synthetic-pass.json"), "--shared-cache="}, "--shared-cache"},
		{"a recorded read", []string{"--from-file", filepath.Join("testdata", "staging", "synthetic-pass.json"), "--shared-cache", "none"}, "--shared-cache"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{"staging", "--github-api", "http://127.0.0.1:1"}, tc.args...), &stdout, &stderr)
			if code != 2 || !strings.Contains(stderr.String(), tc.fault) {
				t.Fatalf("exit=%d stdout=%q stderr=%q, want exit 2 naming %q", code, &stdout, &stderr, tc.fault)
			}
		})
	}
}

func recordedJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// recordWithout writes the record again without the given top-level keys, as a record taken
// before the checker recorded them.
func recordWithout(t *testing.T, path string, keys ...string) string {
	t.Helper()
	m := recordedJSON(t, path)
	for _, key := range keys {
		delete(m, key)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	older := filepath.Join(t.TempDir(), "older.json")
	if err := os.WriteFile(older, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return older
}

// A second operator's merge bot. Every expected identity here comes from this test's own flags,
// so the check cannot pass by naming a bot the code declares.
func TestStagingJudgesTheActorAgainstTheConfiguredBot(t *testing.T) {
	const botLogin, botUserID = "widget-delivery[bot]", "90102"
	const otherLogin, otherUserID = "acme-release[bot]", "90103"
	fixture := readFixture[stagingRecord](t, "staging", "synthetic-pass")
	deliverer := runActor{Login: botLogin, ID: 90102}
	fixture.Run.Actor, fixture.Run.TriggeringActor = &deliverer, &deliverer
	server := httptest.NewServer(stagingLiveHandler(t, fixture))
	defer server.Close()
	live := func(t *testing.T, extra ...string) (int, string) {
		t.Helper()
		args := []string{"staging", "--actions-config", "testdata/staging/actions.json", "--shared-cache", "required", "--repo", "acme/widgets",
			"--run", "101", "--sha", fixture.ExpectedSHA, "--github-api", server.URL}
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), append(args, extra...), &stdout, &stderr)
		return code, stdout.String() + stderr.String()
	}
	replay := func(t *testing.T, path string, extra ...string) (int, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), append([]string{"staging", "--from-file", path}, extra...), &stdout, &stderr)
		return code, stdout.String() + stderr.String()
	}
	record := filepath.Join(t.TempDir(), "staging.json")
	t.Run("live-records-the-configured-bot", func(t *testing.T) {
		code, text := live(t, "--bot-login", botLogin, "--bot-user-id", botUserID, "--record", record)
		if code != 0 || !strings.Contains(text, "PASS") {
			t.Fatalf("exit %d: %s; want the push of %s (%s) to pass", code, text, botLogin, botUserID)
		}
		got, err := json.Marshal(recordedJSON(t, record)["bot"])
		want := `{"id":` + botUserID + `,"login":"` + botLogin + `"}` // the record read back as a map, its keys sorted
		if err != nil || string(got) != want {
			t.Fatalf("the record's bot is %s (%v); want %s, the identity its flags named", got, err, want)
		}
	})
	t.Run("live-without-the-bot", func(t *testing.T) {
		for _, tc := range []struct {
			name, want string
			extra      []string
		}{
			{name: "neither flag", want: "--bot-login"},
			{name: "login alone", want: "--bot-user-id", extra: []string{"--bot-login", botLogin}},
			{name: "user id alone", want: "--bot-login", extra: []string{"--bot-user-id", botUserID}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if code, text := live(t, tc.extra...); code != 2 || !strings.Contains(text, tc.want) {
					t.Fatalf("exit %d: %s; want exit 2 naming %s", code, text, tc.want)
				}
			})
		}
	})
	t.Run("live-run-of-another-identity-fails", func(t *testing.T) {
		code, text := live(t, "--bot-login", otherLogin, "--bot-user-id", otherUserID)
		want := "FAIL: run 101 actor is " + botLogin + " (90102), not " + otherLogin + " (" + otherUserID + ")"
		if code != 1 || !strings.Contains(text, want) {
			t.Fatalf("exit %d: %s; want exit 1 and %q", code, text, want)
		}
	})
	t.Run("replay-takes-the-recorded-bot", func(t *testing.T) {
		if code, text := replay(t, record); code != 0 || !strings.Contains(text, "PASS") {
			t.Fatalf("exit %d: %s; want the recorded %s to pass with no flag", code, text, botLogin)
		}
	})
	t.Run("replay-flag-differs-from-the-record", func(t *testing.T) {
		for _, tc := range []struct {
			name, want string
			extra      []string
		}{
			{name: "other login", want: "--bot-login", extra: []string{"--bot-login", otherLogin}},
			{name: "other user id", want: "--bot-user-id", extra: []string{"--bot-user-id", otherUserID}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				code, text := replay(t, record, tc.extra...)
				if code != 3 || !strings.Contains(text, tc.want) || strings.Contains(text, "PASS") {
					t.Fatalf("exit %d: %s; want exit 3 naming %s", code, text, tc.want)
				}
			})
		}
	})
	t.Run("record-without-the-bot", func(t *testing.T) {
		older := recordWithout(t, record, "bot")
		t.Run("takes the flags", func(t *testing.T) {
			if code, text := replay(t, older, "--bot-login", botLogin, "--bot-user-id", botUserID); code != 0 || !strings.Contains(text, "PASS") {
				t.Fatalf("exit %d: %s; want the flags to judge the record", code, text)
			}
		})
		t.Run("the flags judge it", func(t *testing.T) {
			code, text := replay(t, older, "--bot-login", otherLogin, "--bot-user-id", otherUserID)
			want := "FAIL: run 101 actor is " + botLogin + " (90102), not " + otherLogin + " (" + otherUserID + ")"
			if code != 1 || !strings.Contains(text, want) {
				t.Fatalf("exit %d: %s; want exit 1 and %q", code, text, want)
			}
		})
		t.Run("with no flag it is unknown", func(t *testing.T) {
			code, text := replay(t, older)
			if code != 3 || !strings.Contains(text, "--bot-login") || strings.Contains(text, "PASS") {
				t.Fatalf("exit %d: %s; want exit 3 naming --bot-login", code, text)
			}
		})
	})
}
