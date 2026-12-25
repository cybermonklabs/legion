package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestStagingNamedFixtures(t *testing.T) {
	for _, tc := range []fixtureCase{
		{"synthetic-pass", 0, ""},
		{"split-ci-ok-run", 3, "the run's jobs are not exactly one job ci"},
		{"bot-actor", 0, ""},
		{"wrong-actor", 1, "run 101 actor is octocat (583231)"},
		{"actor-missing", 3, "run 101 actor is missing or unreadable"},
		{"empty", 3, "jobs"},
		{"dispatch-verdict-name", 1, "not exactly one job ci"},
		{"dispatch-private-names", 1, "not exactly one job ci"},
		{"title-beside-verdict", 1, "not exactly one job ci"},
		{"verdict-missing", 1, "not exactly one job ci"},
		{"private-names-failed", 1, "not exactly one job ci"},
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
		{"no-cache-evidence", 3, "uploaded no bazel-bep artifact"},
		{"native-cache-unset", 1, "remote cache"},
		{"native-invocations-unreadable", 3, "invocation"},
		{"native-read-disabled", 1, "cache read"},
		{"native-writes-absent", 1, "native writes"},
		{"native-writes-disabled", 1, "native writes"},
		{"one-invocation-without-writes", 1, "artifact bazel-bep invocation"},
		{"bep-other-run", 3, "not this run's"},
		{"bep-other-head", 3, "not this run's"},
		{"re-run-replaces-artifacts", 3, "latest attempt is 2"},
		{"all-legs-empty", 3, "incomplete Bazel invocation evidence"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkFixture(t, "staging", tc) })
	}
}

func TestStagingDistinguishesThePushRunFromPullRequestCI(t *testing.T) {
	t.Parallel()
	r := readFixture[stagingRecord](t, "staging", "synthetic-pass")
	r.Repo = "cybermonklabs/legion"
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

// TestStagingTakesNoVerdictFromARecordedPushRunOfTheSplitCIYAML replays a recorded push run of the
// old split ci.yaml, whose verdict was its ci-ok job: no job of it is the one job ci, so it gives no
// verdict, and its leg artifacts are not read.
func TestStagingTakesNoVerdictFromARecordedPushRunOfTheSplitCIYAML(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"staging", "--from-file", filepath.Join("testdata", "staging", "push-recorded-jobs.json")}, &stdout, &stderr)
	want := []string{
		"FAIL: run 49673787694 completed with failure, not success",
		"FAIL: run 49673787694 actor is sjawhar-agent[bot] (329211056), not legion-implementer[bot] (343353655)",
		"FAIL: run 49673787694 triggering_actor is sjawhar-agent[bot] (329211056), not legion-implementer[bot] (343353655)",
		"FAIL: the run's jobs are not exactly one job ci, the one job whose verdict the merge bot takes",
		"UNKNOWN: run 49673787694 uploaded no bazel-bep artifact, so its native cache use is unread",
	}
	if got := strings.Split(strings.TrimSpace(stderr.String()), "\n"); code != 3 || stdout.Len() != 0 || !slices.Equal(got, want) {
		t.Fatalf("exit=%d stdout=%q stderr lines=%q, want exit 3 and exactly %q", code, &stdout, got, want)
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
	if err := collectStaging(t.Context(), c, options{repo: "acme/widgets", run: 101, sha: fixture.ExpectedSHA}, &collected); err != nil {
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
	code := run(t.Context(), []string{"staging", "--repo", "acme/widgets", "--run", "101", "--sha", fixture.ExpectedSHA, "--github-api", server.URL}, &stdout, &stderr)
	want := "UNKNOWN: run 101's latest attempt is 2, so its bazel-bep artifact may be a later attempt's"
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
