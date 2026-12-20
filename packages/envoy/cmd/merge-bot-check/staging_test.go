package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// largeLegArchive serves a leg artifact whose ordinary/bep.json starts invocation "big", beside a
// compact execution log of logBytes zero bytes stored uncompressed, so the archive is larger than
// logBytes.
func largeLegArchive(t *testing.T, logBytes int64) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		z := zip.NewWriter(w)
		bep, err := z.Create("ordinary/bep.json")
		if err != nil {
			t.Error(err)
			return
		}
		enc := json.NewEncoder(bep)
		_ = enc.Encode(map[string]any{"started": map[string]any{"uuid": "big", "command": "test"}})
		_ = enc.Encode(map[string]any{"structuredCommandLine": map[string]any{"commandLineLabel": "canonical", "sections": []any{
			map[string]any{"sectionLabel": "command options", "optionList": map[string]any{"option": []any{}}}}}})
		log, err := z.CreateHeader(&zip.FileHeader{Name: "ordinary/execution-log.binpb.zst", Method: zip.Store})
		if err != nil {
			t.Error(err)
			return
		}
		// A checker that refuses the archive stops reading it, so a failed write here is no fault.
		if _, err := io.CopyN(log, zeroReader{}, logBytes); err == nil {
			_ = z.Close()
		}
	}))
}

// A leg artifact larger than inputLimit, as its compact execution logs can make one, is read from
// a temporary file within archiveLimit: its build events' invocation is checked, and the file is
// gone after.
func TestStagingCacheReadsAnArchiveAboveTheResponseLimit(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	server := largeLegArchive(t, inputLimit+(1<<20))
	defer server.Close()
	c := &apiClient{http: server.Client(), github: server.URL}
	got, err := c.cacheEvidence(t.Context(), "acme/widgets", artifact{ID: 601, Name: "bazel-bep-test-arm64-1"})
	if err != nil || len(got.Invocations) != 1 || got.Invocations[0].ID != "big" {
		t.Fatalf("an archive above inputLimit: %+v, %v; want invocation big read", got, err)
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
		t.Errorf("the temporary archive was left behind: %v, %v", left, err)
	}
}

// A leg archive past archiveLimit is evidence the checker does not read, so staging gives UNKNOWN,
// exit 3, naming the artifact and the bound, and neither PASS nor FAIL; the temporary archive is
// gone, and the recording of that read replays the same verdict. The same archive within the bound
// passes, so nothing else in the run decides the verdict.
func TestStagingGivesUnknownForAnArchiveAboveItsBound(t *testing.T) {
	archives, recordings := t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", archives)
	fixture := readFixture[stagingRecord](t, "staging", "synthetic-pass")
	legs := stagingLiveHandler(t, fixture)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/actions/artifacts/601/zip" {
			legs(w, r)
			return
		}
		z := zip.NewWriter(w)
		stagingCacheMembers(t, z, fixture.Caches["bazel-bep-test-arm64-1"])
		log, err := z.CreateHeader(&zip.FileHeader{Name: "ordinary/execution-log.binpb.zst", Method: zip.Store})
		if err != nil {
			t.Error(err)
			return
		}
		// A checker that refuses the archive stops reading it, so a failed write here is no fault.
		if _, err := io.CopyN(log, zeroReader{}, 2<<20); err == nil {
			_ = z.Close()
		}
	}))
	defer server.Close()
	staging := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), append([]string{"staging"}, args...), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	live := []string{"--repo", "acme/widgets", "--run", "101", "--sha", fixture.ExpectedSHA, "--github-api", server.URL}
	if code, stdout, stderr := staging(live...); code != 0 || !strings.Contains(stdout, "PASS: staging") {
		t.Fatalf("the archive within archiveLimit: exit %d: %s%s; want PASS", code, stdout, stderr)
	}
	defer func(limit int64) { archiveLimit = limit }(archiveLimit)
	archiveLimit = 1 << 20
	record := filepath.Join(recordings, "staging.json")
	want := "UNKNOWN: artifact bazel-bep-test-arm64-1: GitHub /repos/acme/widgets/actions/artifacts/601/zip: " +
		"the archive is larger than 1048576 bytes, the most the checker reads of one archive\n"
	if code, stdout, stderr := staging(append(live, "--record", record)...); code != 3 || stdout != "" || stderr != want {
		t.Fatalf("the archive past a bound of 1048576 bytes: exit %d, stdout %q, stderr %q; want exit 3, no stdout, stderr %q", code, stdout, stderr, want)
	}
	if left, err := os.ReadDir(archives); err != nil || len(left) != 0 {
		t.Errorf("a temporary archive was left behind: %v, %v", left, err)
	}
	if code, stdout, stderr := staging("--from-file", record); code != 3 || stdout != "" || stderr != want {
		t.Fatalf("the replay: exit %d, stdout %q, stderr %q; want exit 3, no stdout, stderr %q", code, stdout, stderr, want)
	}
}

// A leg's ordinary/bep.json past inputLimit is refused, naming the artifact, the member and the
// bound, though its archive is within archiveLimit.
func TestStagingCacheRefusesABEPAboveItsBound(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		z := zip.NewWriter(w)
		bep, err := z.Create("ordinary/bep.json")
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := io.CopyN(bep, zeroReader{}, inputLimit+1); err == nil {
			_ = z.Close()
		}
	}))
	defer server.Close()
	c := &apiClient{http: server.Client(), github: server.URL}
	_, err := c.cacheEvidence(t.Context(), "acme/widgets", artifact{ID: 601, Name: "bazel-bep-test-arm64-1"})
	want := "artifact bazel-bep-test-arm64-1 ordinary/bep.json is larger than 67108864 bytes, the most the checker reads of it"
	if err == nil || err.Error() != want {
		t.Fatalf("a BEP past inputLimit: %v; want %q", err, want)
	}
}

func TestStagingRecordedDrill(t *testing.T) {
	for _, tc := range []fixtureCase{
		{"drill-pass", 0, ""},
		{"bep-replaced-by-attempt-2", 3, "attempt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join("testdata", "staging", tc.name+".json")
			if _, err := os.Stat(path); os.IsNotExist(err) {
				t.Skip("waiting for task 7's real staging drill record")
			} else if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var origin struct {
				Synthetic bool `json:"synthetic"`
			}
			if err := json.Unmarshal(data, &origin); err != nil {
				t.Fatal(err)
			}
			if origin.Synthetic {
				t.Fatal("recorded drill fixture is synthetic")
			}
			checkFixture(t, "staging", tc)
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

// The merge bot's staging push starts ci.yaml's push run on the bot's branch. This fixture is
// merge-bot-check's own --record of a real such run, 49673787694: a push of this pull request's
// head bcc5aa37 to a bot branch, with its attempt-1 jobs and every test leg's bazel-bep artifact,
// unchanged. That run failed on tests later commits of this pull request fix, so the checker must
// fail it on the run's and ci-ok's conclusions, and on who pushed it: sjawhar-agent[bot]
// (329211056), not the bot, is its actor and attempt 1's triggering actor, as GitHub's
// attempts/1 answers for that run. Every job name, ref, event and cache artifact the checker
// requires is one ci.yaml makes on that push. A check that required a job or artifact ci.yaml does
// not make there would add a failure or an UNKNOWN line.
func TestStagingJudgesARecordedPushRunOfCIYAMLByItsConclusionsAlone(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"staging", "--from-file", filepath.Join("testdata", "staging", "push-recorded-jobs.json")}, &stdout, &stderr)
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

// GitHub users as a run names them. The staging tests spell the bot out rather than read it from
// staging.go, so a wrong constant there fails them.
var (
	standInBot     = map[string]any{"login": "legion-implementer[bot]", "id": 343353655, "type": "Bot"}
	standInAgent   = map[string]any{"login": "sjawhar-agent[bot]", "id": 329211056, "type": "Bot"}
	standInActions = map[string]any{"login": "github-actions[bot]", "id": 41898282, "type": "Bot"}
	standInPerson  = map[string]any{"login": "octocat", "id": 583231, "type": "User"}
)

// stagingRunJSON is synthetic-pass's run as GitHub's raw JSON, at the given attempt, with the
// given actor and triggering actor.
func stagingRunJSON(t *testing.T, attempt int, actor, triggering map[string]any) map[string]any {
	t.Helper()
	run := readFixture[map[string]any](t, "staging", "synthetic-pass")["run"].(map[string]any)
	run["run_attempt"], run["actor"], run["triggering_actor"] = attempt, actor, triggering
	return run
}

// stagingRunStandIn serves fixture's staging push run as stagingLiveHandler does, but answers the
// run's attempt 1 and its run object, which GitHub gives at the latest attempt, with the raw JSON
// given, so a field workflowRun drops is still on the wire.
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

// The record keeps who started the run and who triggered its first attempt, each as GitHub's
// login and id, so a --from-file replay judges the identities the live read saw. The run object
// names attempt 2's triggering actor, as GitHub answers for a re-run (agent-infra run 50374203422:
// attempts/1 names sjawhar-agent[bot], the run object github-actions[bot]); the record holds
// attempt 1's. Attempt 1's actor and triggering actor differ, so a swap or a copy shows.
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
	// --record writes the collected record with json.MarshalIndent.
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

// A re-run of the bot's staging run by another actor is refused, not passed: attempt 1 is the
// bot's, but GitHub's run object answers attempt 2, started by octocat. The checker reads the
// latest attempt and gives UNKNOWN, since a re-run replaces the legs' artifacts.
func TestStagingReRunByAnotherActorIsRefused(t *testing.T) {
	fixture := readFixture[stagingRecord](t, "staging", "synthetic-pass")
	server := stagingRunStandIn(t, fixture, stagingRunJSON(t, 1, standInBot, standInBot), stagingRunJSON(t, 2, standInBot, standInPerson))
	defer server.Close()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"staging", "--repo", "acme/widgets", "--run", "101", "--sha", fixture.ExpectedSHA, "--github-api", server.URL}, &stdout, &stderr)
	want := "UNKNOWN: run 101's latest attempt is 2, so its bazel-bep- artifacts may be a later attempt's"
	if code != 3 || strings.Contains(stdout.String(), "PASS") || strings.TrimSpace(stderr.String()) != want {
		t.Fatalf("exit=%d stdout=%q stderr=%q, want exit 3 and exactly %q", code, &stdout, &stderr, want)
	}
}

// checkStaging holds the run's actor and attempt 1's triggering actor each to App 5341240's bot
// user by GitHub's login and id: another identity fails and names it, and one it cannot read is
// UNKNOWN.
func TestStagingActorIdentity(t *testing.T) {
	bot := &runActor{Login: "legion-implementer[bot]", ID: 343353655}
	person := &runActor{Login: "octocat", ID: 583231}
	// The older App's bot user held the login legion-implementer[bot] before its rename to
	// trajectory-s-legion-implementer[bot]; its id is 271566630.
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
		// A person whose id the record lacks may still be the bot under a new login: UNKNOWN.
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
