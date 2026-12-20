// results_ci_parity_recorder_test.go records testdata/results_ci_parity.json, the golden that
// TestAResultDerivedFromTheRecordEqualsTodaysAnswer (results_ci_parity_events_test.go, W2-R2 of
// INFRA-3663) compares with. It belongs in packages/envoy/internal/dispatch/api of a checkout of
// the base, 0cb51caa9c835e36e984a9a15346735c097a3951, on a scratch commit, and in no other tree:
// run at a later head, it would record that head's own answers under a base that did not answer
// them. Its declarations but the test itself are those of results_ci_parity_events_test.go, word
// for word, so the two files are never compiled together.
package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ciParityBase is the commit whose server answered the golden (ciParityGoldenPath): the merge of
// W2-E4 (INFRA-3663/ci-events-repair) this change starts from, where both results routes read the
// check runs of each head from GitHub's listing and the facts of each GitHub Actions suite from the
// listener's CI record.
const ciParityBase = "0cb51caa9c835e36e984a9a15346735c097a3951"

// ciParityGoldenPath is the golden of the base's answers: for each case of ciParityCases, the JSON
// of check c1 as each results route answered it at ciParityBase (ciParityCheckOf).
const ciParityGoldenPath = "testdata/results_ci_parity.json"

// ciParityRecorder is the test that records the golden. It runs in a checkout of ciParityBase with
// its file added, and is not committed with this change: run at a later head, it would record that
// head's own answers under a base that did not answer them. It prints the golden between a line
// BEGIN-RESULTS-CI-PARITY and a line END-RESULTS-CI-PARITY.
const ciParityRecorder = "TestRecordTheResultsCIParityGolden"

// ciParityRecordCommand is the command, run from the repository's root in that checkout, that
// prints the golden recorded at base.
func ciParityRecordCommand(base string) string {
	return "cd packages/envoy && DISPATCH_RECORD_GOLDENS=1 DISPATCH_RECORD_BASE=" + base +
		" go test -count=1 -v -run '^" + ciParityRecorder + "$' ./internal/dispatch/api/"
}

// The two results routes, as the golden names the body of each.
const ciParityV1Route = "GET /api/v1/issues/{key}/results"

const ciParityV2Route = "GET /api/v2/issues/{key}/checks"

// ciParityProject is the project of every issue of the cases.
const ciParityProject = "RESPA"

// ciParityMapCommit is the commit of the CI checks map of acme/widgets the cases read.
const ciParityMapCommit = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"

// ciParityApps is the map's apps: codeql is proved by a run of App 57789 (CodeQL's,
// github-advanced-security), so another App's run decides a check and names its actor.
var ciParityApps = map[string]int64{"codeql": 57789}

// ciParityChecks is the map's checks: test / test is proved by the runs go / unit and go / race,
// so a result is made of two mapped runs.
var ciParityChecks = map[string][]string{"test / test": {"go / unit", "go / race"}}

// ciParityStartedAt is when each run of the cases started.
const ciParityStartedAt = "2026-12-18T09:55:00Z"

// ciParityCompletedAt is when each run of the cases that concluded concluded.
const ciParityCompletedAt = "2026-12-18T10:00:00Z"

// ciParityCase is one case of the golden: the pull request of acme/widgets its issue's head is the
// head of (at ciParitySHA of it), the ci_check of its check c1, and the check runs GitHub lists at
// that head, as its listing and its check_run deliveries carry them.
type ciParityCase struct {
	name    string
	number  int
	ciCheck string
	runs    []map[string]any

	// state, ciCase, result and actor are what the answer means, written by hand: the `ci`
	// member's state and case, the id of the one result derived there ("" for none), and the id
	// of that result's actor, the slug of the App that made the run.
	state, ciCase, result, actor string
}

// ciParityCases are the cases of the golden, in the order both the recorder and the comparison
// create their issues, so each issue takes the same key in both.
func ciParityCases() []ciParityCase {
	const actions, actionsSlug = int64(15368), "github-actions"
	pass, fail, none := model.CIStatePass, model.CIStateFail, model.CIStateNoResult
	run := func(id int64, name, status, conclusion string) map[string]any {
		return ciParityRun(id, name, status, conclusion, actions, actionsSlug, "", "")
	}
	return []ciParityCase{
		{"a pass", 301, "go-test", []map[string]any{run(3011, "go-test", "completed", "success")}, pass, "success", "ci-run:3011", actionsSlug},
		{"a fail with its output", 302, "go-test", []map[string]any{
			ciParityRun(3021, "go-test", "completed", "failure", actions, actionsSlug, "2 tests failed", "TestRead and TestWrite failed."),
		}, fail, "failure", "ci-run:3021", actionsSlug},
		{"an output past the bound", 303, "go-test", []map[string]any{
			ciParityRun(3031, "go-test", "completed", "failure", actions, actionsSlug, "Lint failed", strings.Repeat("é", 2500)),
		}, fail, "failure", "ci-run:3031", actionsSlug},
		{"neutral", 304, "go-test", []map[string]any{run(3041, "go-test", "completed", "neutral")}, none, "neutral", "", ""},
		{"skipped", 305, "go-test", []map[string]any{run(3051, "go-test", "completed", "skipped")}, none, "skipped", "", ""},
		{"cancelled", 306, "go-test", []map[string]any{run(3061, "go-test", "completed", "cancelled")}, none, "cancelled", "", ""},
		{"in progress", 307, "go-test", []map[string]any{run(3071, "go-test", "in_progress", "")}, none, "not_completed", "", ""},
		{"absent", 308, "go-test", []map[string]any{run(3081, "lint", "completed", "success")}, none, "absent", "", ""},
		{"timed out", 309, "go-test", []map[string]any{run(3091, "go-test", "completed", "timed_out")}, fail, "timed_out", "ci-run:3091", actionsSlug},
		{"an unnamed conclusion", 310, "go-test", []map[string]any{run(3101, "go-test", "completed", "frobnicated")}, fail, "frobnicated", "ci-run:3101", actionsSlug},
		{"another App's run", 311, "codeql", []map[string]any{
			ciParityRun(3111, "codeql", "completed", "success", 57789, "github-advanced-security", "No new alerts", ""),
		}, pass, "success", "ci-run:3111", "github-advanced-security"},
		{"two mapped runs", 312, "test / test", []map[string]any{
			run(3121, "go / unit", "completed", "success"), run(3122, "go / race", "completed", "success"),
		}, pass, "success", "ci-run:3121+3122", actionsSlug},
	}
}

// ciParityRun is a check run as GitHub's listing and its check_run delivery both carry it, in a
// check suite of its own whose id is its own: completed with conclusion, or of a status that has
// not concluded, with no conclusion and no completion; made by App app, whose slug is slug; with
// its output's title and summary, each null where it is "".
func ciParityRun(id int64, name, status, conclusion string, app int64, slug, title, summary string) map[string]any {
	run := map[string]any{
		"id": id, "name": name, "status": status, "conclusion": nil, "started_at": ciParityStartedAt,
		"completed_at": nil, "html_url": fmt.Sprintf("https://github.com/acme/widgets/runs/%d", id),
		"app": map[string]any{"id": app, "slug": slug}, "check_suite": map[string]any{"id": id},
		"output": map[string]any{"title": ciParityText(title), "summary": ciParityText(summary)},
	}
	if status == "completed" {
		run["conclusion"], run["completed_at"] = conclusion, ciParityCompletedAt
	}
	return run
}

// ciParityText is text as GitHub sends a run's output member: null where it is "".
func ciParityText(text string) any {
	if text == "" {
		return nil
	}
	return text
}

// ciParitySHA is the head of pull request number of the cases.
func ciParitySHA(number int) string {
	return fmt.Sprintf("%040d", number)
}

// ciParityVerification is the Verification document of a case: check c1, proved by the CI run
// named ciCheck.
func ciParityVerification(ciCheck string) string {
	return ":::check{#c1 negative_control=\"Break the build and watch the run fail.\" ci_check=\"" + ciCheck + "\"}\n" +
		"The server builds at the head.\n:::\n"
}

// ciParityMapText is the CI checks map the cases read, as JSON, as the golden names it.
func ciParityMapText(t *testing.T) string {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{"apps": ciParityApps, "checks": ciParityChecks})
	if err != nil {
		t.Fatalf("encode the CI checks map of the cases: %v", err)
	}
	return string(encoded)
}

// ciParityRunsText is runs as JSON, as the golden names a case's runs.
func ciParityRunsText(t *testing.T, runs []map[string]any) string {
	t.Helper()
	encoded, err := json.Marshal(runs)
	if err != nil {
		t.Fatalf("encode the runs of a case: %v", err)
	}
	return string(encoded)
}

// ciParityGolden is ciParityGoldenPath: the base commit whose server answered it, the command that
// printed it, the CI checks map it was recorded with, and each case by name.
type ciParityGolden struct {
	BaseCommit string                       `json:"base_commit"`
	RecordedBy string                       `json:"recorded_by"`
	CIMap      string                       `json:"ci_checks_map"`
	Cases      map[string]ciParityRecording `json:"cases"`
}

// ciParityRecording is one case of the golden: its pull request, its ci_check and its runs, as
// the recorder's table wrote them, and the JSON of c1 that each route answered, by route.
type ciParityRecording struct {
	Number  int               `json:"number"`
	CICheck string            `json:"ci_check"`
	Runs    string            `json:"runs"`
	Bodies  map[string]string `json:"bodies"`
}

// ciParityBodies reads key's checks through both results routes as alice, failing t unless each
// answers 200, and answers the JSON of c1 in each body (ciParityCheckOf), by route.
func ciParityBodies(t *testing.T, handler http.Handler, key string) map[string]string {
	t.Helper()
	bodies := map[string]string{}
	for route, target := range map[string]string{
		ciParityV1Route: "/api/v1/issues/" + key + "/results",
		ciParityV2Route: "/api/v2/issues/" + key + "/checks",
	} {
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		bodies[route] = ciParityCheckOf(t, route, response.Body.Bytes())
	}
	return bodies
}

// ciParityCheckOf is check c1 of body, route's answer, as JSON with its members sorted and its
// numbers as written, with the two values no CI fact makes written as placeholders: the Verification
// document's id, a uuid each server mints, as {artifact}, and each basis's learned_at.at, the time
// Dispatch last learned a pull request's head, which the test's own write of the head stamps, as
// {learned_at} (ciParityMasked). Nothing else is masked: actor.id is compared as answered.
func ciParityCheckOf(t *testing.T, route string, body []byte) string {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var read map[string]any
	if err := decoder.Decode(&read); err != nil {
		t.Fatalf("%s: decode the body %s: %v", route, body, err)
	}
	list, _ := read["checks"].([]any)
	if route == ciParityV2Route {
		list, _ = read["items"].([]any)
	}
	for _, item := range list {
		check, _ := item.(map[string]any)
		if check["block_id"] != "c1" {
			continue
		}
		artifact, _ := check["artifact_id"].(string)
		if artifact == "" {
			t.Fatalf("%s: c1 names no artifact_id: %s", route, body)
		}
		encoded, err := json.Marshal(ciParityMasked(check))
		if err != nil {
			t.Fatalf("%s: encode c1: %v", route, err)
		}
		return strings.ReplaceAll(string(encoded), artifact, "{artifact}")
	}
	t.Fatalf("%s answered no check c1: %s", route, body)
	return ""
}

// ciParityMasked is value, decoded JSON, with the at member of each learned_at object written as
// {learned_at}.
func ciParityMasked(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, member := range typed {
			if learned, ok := member.(map[string]any); ok && key == "learned_at" {
				if _, stamped := learned["at"]; stamped {
					learned["at"] = "{learned_at}"
				}
				continue
			}
			typed[key] = ciParityMasked(member)
		}
	case []any:
		for index, member := range typed {
			typed[index] = ciParityMasked(member)
		}
	}
	return value
}

// requireMeaning fails t unless check, c1 as ciParityCheckOf writes it, means what c says by hand:
// the `ci` member's state and case, the one result derived there or none, and that result's actor,
// a GitHub App named by its slug. It decodes those members alone, since the masked text holds
// {learned_at} where a time was.
func (c ciParityCase) requireMeaning(t *testing.T, what, check string) {
	t.Helper()
	var block struct {
		CI *struct {
			State  string `json:"state"`
			Case   string `json:"case"`
			Result string `json:"result"`
		} `json:"ci"`
		Results []struct {
			ID    string `json:"id"`
			Actor struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"actor"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(check), &block); err != nil {
		t.Fatalf("%s: decode c1 of case %q: %v", what, c.name, err)
	}
	if block.CI == nil || block.CI.State != c.state || block.CI.Case != c.ciCase || block.CI.Result != c.result {
		t.Fatalf("%s: case %q reads ci %+v, want state %s, case %s and the result %q", what, c.name, block.CI, c.state, c.ciCase, c.result)
	}
	if c.result == "" {
		if len(block.Results) != 0 {
			t.Fatalf("%s: case %q holds the results %+v, want none", what, c.name, block.Results)
		}
		return
	}
	if len(block.Results) != 1 || block.Results[0].ID != c.result || block.Results[0].Actor.Kind != "github_app" || block.Results[0].Actor.ID != c.actor {
		t.Fatalf("%s: case %q holds the results %+v, want the one result %s by the github_app %s", what, c.name, block.Results, c.result, c.actor)
	}
}

// TestRecordTheResultsCIParityGolden prints the golden (ciParityGoldenPath) between a line
// BEGIN-RESULTS-CI-PARITY and a line END-RESULTS-CI-PARITY, on stdout with no indent: for each case
// of ciParityCases, in order, c1 as both results routes answer it in this checkout, which
// DISPATCH_RECORD_BASE names (ciParityBase). Each case's runs are GitHub's listing of the check runs
// at its head (checkRunsFake), and the listener's CI record of each GitHub Actions suite of them
// holds its facts (checkRunsFake.deliver), as this base reads them. It fails, and prints nothing,
// unless the base read GitHub's listing at each case's head and each answer means what its case
// says (requireMeaning). It runs only with DISPATCH_RECORD_GOLDENS=1.
func TestRecordTheResultsCIParityGolden(t *testing.T) {
	if os.Getenv("DISPATCH_RECORD_GOLDENS") != "1" {
		t.Skip("records the golden only with DISPATCH_RECORD_GOLDENS=1")
	}
	base := os.Getenv("DISPATCH_RECORD_BASE")
	if base == "" {
		t.Fatalf("DISPATCH_RECORD_BASE names no commit: name the commit of this checkout, %s", ciParityBase)
	}
	handler, database, fake, _ := resultsGitHubCheckRunsOf(t, map[string]bool{"acme/widgets": true})
	issueInRepository(t, handler, ciParityProject, "acme/widgets", "Today's CI answers")
	storeCIChecksMap(t, database, "acme/widgets", ciParityMapCommit, nil, ciParityApps, ciParityChecks)
	golden := ciParityGolden{BaseCommit: base, RecordedBy: ciParityRecordCommand(base), CIMap: ciParityMapText(t),
		Cases: map[string]ciParityRecording{}}
	for _, c := range ciParityCases() {
		key := issueOfProject(t, handler, ciParityProject, c.name, ciParityVerification(c.ciCheck))
		sha := ciParitySHA(c.number)
		writeHead(t, database, "acme/widgets", c.number, sha, "open", key)
		fake.set(sha, c.runs...)
		fake.deliver(t, c.number, sha)
		bodies := ciParityBodies(t, handler, key)
		if fake.reads(sha) == 0 {
			t.Fatalf("case %q: the base answered without reading GitHub's listing of the check runs at %s", c.name, sha)
		}
		for _, route := range []string{ciParityV1Route, ciParityV2Route} {
			c.requireMeaning(t, "the base's "+route, bodies[route])
		}
		golden.Cases[c.name] = ciParityRecording{Number: c.number, CICheck: c.ciCheck, Runs: ciParityRunsText(t, c.runs), Bodies: bodies}
	}
	encoded, err := json.MarshalIndent(golden, "", "  ")
	if err != nil {
		t.Fatalf("encode the golden: %v", err)
	}
	fmt.Println("BEGIN-RESULTS-CI-PARITY")
	fmt.Println(string(encoded))
	fmt.Println("END-RESULTS-CI-PARITY")
}
