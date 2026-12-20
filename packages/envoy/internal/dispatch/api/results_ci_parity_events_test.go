// results_ci_parity_events_test.go holds both results routes (GET /api/v1/issues/{key}/results and
// GET /api/v2/issues/{key}/checks) to two answers of Task R3 of the CI-from-events plan's W2-R2
// (INFRA-3663): a check CI proves, decided from Dispatch's CI record, answers what the base
// answered, which read the same runs from GitHub's listing of the head's check runs; and one check
// name that two workflow files run at one head reads ambiguous in both routes, while the
// listener's CI record, fed the same deliveries, keeps the newer pass under the name.
package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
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

// ciParityReadGolden decodes ciParityGoldenPath into golden, failing t when there is none: the
// comparison has nothing to compare without it.
func ciParityReadGolden(t *testing.T, golden *ciParityGolden) {
	t.Helper()
	raw, err := os.ReadFile(ciParityGoldenPath)
	if errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s is missing: add %s to a checkout of %s, run %s, put the JSON it prints between BEGIN-RESULTS-CI-PARITY and END-RESULTS-CI-PARITY in %s, and commit it",
			ciParityGoldenPath, ciParityRecorder, ciParityBase, ciParityRecordCommand(ciParityBase), ciParityGoldenPath)
	}
	if err != nil {
		t.Fatalf("read %s: %v", ciParityGoldenPath, err)
	}
	if err := json.Unmarshal(raw, golden); err != nil {
		t.Fatalf("decode %s: %v", ciParityGoldenPath, err)
	}
}

// TestAResultDerivedFromTheRecordEqualsTodaysAnswer: for each case of ciParityCases, both results
// routes answer c1 byte for byte as the base answered it (ciParityGoldenPath, recorded at
// ciParityBase by ciParityRecorder), when the same runs reach Dispatch's CI record as GitHub's
// deliveries (deliverCIRuns) in place of GitHub's listing: a pass, a fail with its output, an
// output past the 2,000 runes a result shows, neutral, skipped, cancelled, a run in progress, a name
// the head holds no run of, timed_out, a conclusion GitHub's list does not name, a run of another
// App that the CI checks map gives the name, and a result made of two mapped runs. Only the
// Verification document's id and each basis's learned_at.at are masked (ciParityCheckOf); actor.id
// is compared as answered, the App's slug. The golden's answer of each case must also mean what the
// case says by hand (requireMeaning), so a golden that recorded another answer fails by name, and
// its runs and CI checks map must be the ones this test writes, so the two tables cannot drift.
// GitHub is asked for no CI. Mutants: actor.id the numeric App id (each derived result differs;
// fails); the run's output left out of the record (the fail with its output differs; fails); the
// output cut by the record to another bound (the output past the bound differs; fails).
func TestAResultDerivedFromTheRecordEqualsTodaysAnswer(t *testing.T) {
	t.Parallel()
	var golden ciParityGolden
	ciParityReadGolden(t, &golden)
	t.Logf("comparing with %s, recorded at %s by %s", ciParityGoldenPath, golden.BaseCommit, golden.RecordedBy)
	if golden.BaseCommit != ciParityBase {
		t.Fatalf("%s was recorded at %s, want the base %s: record it there (%s)", ciParityGoldenPath, golden.BaseCommit, ciParityBase, ciParityRecordCommand(ciParityBase))
	}
	if want := ciParityMapText(t); golden.CIMap != want {
		t.Fatalf("%s was recorded with the CI checks map %s, and this test stores %s", ciParityGoldenPath, golden.CIMap, want)
	}
	cases := ciParityCases()
	tabled := map[string]bool{}
	for _, c := range cases {
		tabled[c.name] = true
	}
	for name := range golden.Cases {
		if !tabled[name] {
			t.Errorf("%s holds case %q, which ciParityCases does not: a row was dropped or renamed", ciParityGoldenPath, name)
		}
	}

	handler, database, rig, github := resultsGitHubCI(t)
	issueInRepository(t, handler, ciParityProject, "acme/widgets", "Today's CI answers")
	storeCIChecksMap(t, database, "acme/widgets", ciParityMapCommit, nil, ciParityApps, ciParityChecks)
	// The cases run one after another, as the recorder ran them, so each issue takes the key its
	// case's issue took at the base, and each case's issue is created whether the golden holds the
	// case or not.
	for _, c := range cases {
		key := issueOfProject(t, handler, ciParityProject, c.name, ciParityVerification(c.ciCheck))
		sha := ciParitySHA(c.number)
		writeHead(t, database, "acme/widgets", c.number, sha, "open", key)
		deliverCIRuns(t, rig, "acme/widgets", sha, c.runs)
		got := ciParityBodies(t, handler, key)
		recorded, held := golden.Cases[c.name]
		if !held {
			t.Errorf("%s holds no case %q: record it again at %s (%s)", ciParityGoldenPath, c.name, ciParityBase, ciParityRecordCommand(ciParityBase))
			continue
		}
		if runs := ciParityRunsText(t, c.runs); recorded.Number != c.number || recorded.CICheck != c.ciCheck || recorded.Runs != runs {
			t.Errorf("case %q was recorded at #%d with ci_check %q and the runs %s, and this test writes #%d with ci_check %q and the runs %s",
				c.name, recorded.Number, recorded.CICheck, recorded.Runs, c.number, c.ciCheck, runs)
			continue
		}
		for _, route := range []string{ciParityV1Route, ciParityV2Route} {
			want, answered := recorded.Bodies[route]
			if !answered {
				t.Errorf("%s holds no body of %s for case %q", ciParityGoldenPath, route, c.name)
				continue
			}
			c.requireMeaning(t, ciParityGoldenPath+"'s "+route, want)
			if got[route] != want {
				t.Errorf("case %q, %s: the answer from Dispatch's CI record differs from the base's at %s: %s",
					c.name, route, golden.BaseCommit, bodyDifference(got[route], want))
			}
		}
	}
	requireNoCIReadOfGitHub(t, github, "the reads of the parity cases")
}

// ciParitySecret is the secret the listener of these tests checks each delivery's signature with.
const ciParitySecret = "ci-parity-secret"

// ciParityEpoch is the stream epoch each copy applied to Dispatch's record names, in microseconds as
// the intake reads it.
const ciParityEpoch = int64(1766100000000000)

// ciParitySeq numbers the deliveries and the copies of the tests of this file: each delivery's
// GitHub id, and each copy's stream sequence.
var ciParitySeq atomic.Uint64

// ciParityListener is the listener's GitHub webhook route (webhook.GitHubHandler) with its CI copies
// on (webhook.WithCICopies), over the listener's own CI store (cistore.Store) on a NATS server of
// its own, as the listener runs it: each signed delivery is folded into the listener's CI record of
// the pull request it names, and its copy, which GitHub's lane carries to Dispatch's CI-lane intake,
// is kept here in place of the hub. reader reads the listener's record of one head.
type ciParityListener struct {
	handler http.HandlerFunc
	reader  *cistore.Reader
	mu      sync.Mutex
	copies  []contracts.Envelope
}

func newCIParityListener(t *testing.T) *ciParityListener {
	t.Helper()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	testcleanup.Add(t, conn.Close)
	ciStore, err := cistore.Open(t.Context(), bustest.Fixture(conn), logging.New("listener"), cistore.WithReplicas(1), cistore.WithTTL(time.Hour))
	if err != nil {
		t.Fatalf("open the listener's CI store: %v", err)
	}
	testcleanup.Add(t, ciStore.StopWatch)
	if err := ciStore.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the listener's CI cache is not ready: %v", err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	reader, err := cistore.OpenReader(conn, js)
	if err != nil {
		t.Fatalf("open a reader of the listener's CI record: %v", err)
	}
	listener := &ciParityListener{reader: reader}
	listener.handler = webhook.GitHubHandler(ciParitySecret, "@legion", "", listener, ciStore,
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), webhook.WithCICopies(true))
	return listener
}

// PublishEachWithin keeps each envelope the route publishes, as the hub would store it.
func (l *ciParityListener) PublishEachWithin(_ context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	l.mu.Lock()
	l.copies = append(l.copies, item)
	l.mu.Unlock()
	if published != nil {
		published(item.Topic, false, false)
	}
	return nil
}

// ciParityDelivery is one GitHub delivery: its event and its body.
type ciParityDelivery struct {
	event string
	body  map[string]any
}

// deliver sends each of deliveries to the listener's route signed, each under a GitHub id of its
// own, failing t unless the route answers 200, and answers the copy the route published of each,
// in the order of deliveries.
func (l *ciParityListener) deliver(t *testing.T, deliveries []ciParityDelivery) []contracts.Envelope {
	t.Helper()
	l.mu.Lock()
	l.copies = nil
	l.mu.Unlock()
	ids := make([]string, len(deliveries))
	for index, delivery := range deliveries {
		body, err := json.Marshal(delivery.body)
		if err != nil {
			t.Fatalf("encode the %s delivery: %v", delivery.event, err)
		}
		ids[index] = fmt.Sprintf("ci-parity-delivery-%d", ciParitySeq.Add(1))
		mac := hmac.New(sha256.New, []byte(ciParitySecret))
		mac.Write(body)
		request := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
		request.Header.Set("X-GitHub-Delivery", ids[index])
		request.Header.Set("X-GitHub-Event", delivery.event)
		request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		response := httptest.NewRecorder()
		l.handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("the listener answered the %s delivery %s %d: %s", delivery.event, ids[index], response.Code, response.Body.String())
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	copies := make([]contracts.Envelope, len(ids))
	for index, id := range ids {
		found := 0
		for _, item := range l.copies {
			if item.DedupeKey == contracts.GithubCICopyDedupeKey(id) {
				copies[index] = item
				found++
			}
		}
		if found != 1 {
			t.Fatalf("the listener published %d copies of the %s delivery %s, want 1", found, deliveries[index].event, id)
		}
	}
	return copies
}

// applyCIParityCopies applies copies, the listener's copies of GitHub's deliveries, to Dispatch's CI
// record in pool as Dispatch's CI-lane intake applies a batch it takes off the stream: in stream
// order by the build's handlers (cievents.Default, cievents.ApplyBatch), each at the next stream
// sequence, and marks the check states owed at each head they changed (cievents.MarkOwed), in one
// transaction. A copy the handlers park or refuse fails t.
func applyCIParityCopies(t *testing.T, pool *store.Pool, copies []contracts.Envelope) {
	t.Helper()
	ctx := t.Context()
	published := time.Now().UTC().Truncate(time.Second)
	raws := make([]cievents.Raw, len(copies))
	for index, item := range copies {
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatalf("encode the copy on %s: %v", item.Topic, err)
		}
		raws[index] = cievents.Raw{Subject: item.Topic, Data: data, StreamEpoch: ciParityEpoch, StreamSeq: ciParitySeq.Add(1),
			PublishedAt: published.Add(time.Duration(index) * time.Second)}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	results, err := cievents.ApplyBatch(ctx, tx, cievents.Default(), raws)
	if err != nil {
		t.Fatalf("apply the listener's copies: %v", err)
	}
	var applied []cievents.Applied
	for index, result := range results {
		if result.Err != nil || result.Parked != "" || result.Refused != "" {
			t.Fatalf("the copy on %s was not applied: %+v", raws[index].Subject, result)
		}
		applied = append(applied, result.Applied...)
	}
	if err := cievents.MarkOwed(ctx, tx, applied); err != nil {
		t.Fatalf("mark the check states owed: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the listener's copies: %v", err)
	}
}

// ciParitySuite is one GitHub Actions check suite of a head: its id, its workflow run's id, the id
// of its one check run named test, its workflow file, the conclusion of the run, the suite and the
// workflow run, and when the workflow run started.
type ciParitySuite struct {
	suite, workflowRun, checkRun int64
	path, conclusion             string
	startedAt                    time.Time
}

// ciTwoWorkflowDeliveries are the deliveries GitHub sends for suites at sha, the head of pull
// request number of acme/widgets, each suite's in turn: its check run's completed check_run, its
// workflow run's completed workflow_run (attempt 1, event pull_request) and its completed
// check_suite counting the one run, each listing the pull request.
func ciTwoWorkflowDeliveries(number int, sha string, suites ...ciParitySuite) []ciParityDelivery {
	repository := map[string]any{"id": 1296269, "name": "widgets", "full_name": "acme/widgets",
		"owner": map[string]any{"login": "acme"}, "default_branch": "main"}
	pullRequests := []any{map[string]any{"number": number, "head": map[string]any{"ref": "feature", "sha": sha},
		"base": map[string]any{"ref": "main"}}}
	app := map[string]any{"id": 15368, "slug": "github-actions"}
	stamp := func(at time.Time) string { return at.UTC().Format(time.RFC3339) }
	var deliveries []ciParityDelivery
	for _, s := range suites {
		checkRun := map[string]any{
			"id": s.checkRun, "name": "test", "head_sha": sha, "status": "completed", "conclusion": s.conclusion,
			"started_at": stamp(s.startedAt.Add(time.Minute)), "completed_at": stamp(s.startedAt.Add(3 * time.Minute)),
			"html_url": ciRunURL(s.checkRun), "app": app, "check_suite": map[string]any{"id": s.suite, "head_branch": "feature"},
			"output": map[string]any{"title": nil, "summary": nil}, "pull_requests": pullRequests,
		}
		workflowRun := map[string]any{
			"id": s.workflowRun, "run_attempt": 1, "check_suite_id": s.suite, "head_sha": sha, "head_branch": "feature",
			"path": s.path, "event": "pull_request", "status": "completed", "conclusion": s.conclusion,
			"run_started_at": stamp(s.startedAt), "updated_at": stamp(s.startedAt.Add(5 * time.Minute)), "pull_requests": pullRequests,
		}
		checkSuite := map[string]any{
			"id": s.suite, "head_sha": sha, "head_branch": "feature", "status": "completed", "conclusion": s.conclusion,
			"latest_check_runs_count": 1, "app": app, "updated_at": stamp(s.startedAt.Add(6 * time.Minute)), "pull_requests": pullRequests,
		}
		deliveries = append(deliveries,
			ciParityDelivery{"check_run", map[string]any{"action": "completed", "check_run": checkRun, "repository": repository}},
			ciParityDelivery{"workflow_run", map[string]any{"action": "completed", "workflow_run": workflowRun, "repository": repository}},
			ciParityDelivery{"check_suite", map[string]any{"action": "completed", "check_suite": checkSuite, "repository": repository}},
		)
	}
	return deliveries
}

// TestOneCheckNameInTwoWorkflowsReadsAmbiguousNeverTheNewerPass: at the head of #7 of
// acme/widgets, workflow .github/workflows/ci.yaml (suite 9101, workflow run 9201, event
// pull_request) runs test and fails (check run 100), and .github/workflows/extra.yaml (suite 9102,
// workflow run 9202, event pull_request) runs test ten minutes later and passes (check run 200).
// GitHub's deliveries of both reach the listener's webhook route signed, and the copies it
// publishes reach Dispatch's CI record as its CI-lane intake applies them. Both results routes read
// c1 (ci_check test) no_result for the case ambiguous, naming both runs with their workflow files,
// with no result and no pass: counting runs of one name from two workflow files are ambiguous
// (INFRA-7388's rule 5; TestResultsRulesReadTwoRunsOfOneNameAsAmbiguous). Control, from the same
// deliveries: the listener's record, which keys a run by its name, holds check run 200's success
// under test, with run 100 kept aside, and its settlement passes test, so the test shows the
// difference rather than a record that never got the pass. Control two: the same two suites both of
// ci.yaml (#8, runs 300 and 400) read pass from run 400 in both routes, as the listener's record
// does, so the ambiguity is the two workflow files' and not a read that passes nothing. Mutant: the
// newest run of the name across workflows (c1 passes from run 200 at #7; fails).
func TestOneCheckNameInTwoWorkflowsReadsAmbiguousNeverTheNewerPass(t *testing.T) {
	t.Parallel()
	listener := newCIParityListener(t)
	options, github := resultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	handler, database, _, served := newRegisteredTestServer(t, options)
	probeGitHubOf(t, served, "acme/widgets")
	issueInRepository(t, handler, "RESTW", "acme/widgets", "One check name in two workflows")
	verification := ciCheckBlock("c1", `negative_control="`+ciCheckNegativeControl+`" ci_check="test"`)
	start := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name      string
		number    int
		first     ciParitySuite
		second    ciParitySuite
		ambiguous bool
	}{
		{"two workflow files", 7,
			ciParitySuite{9101, 9201, 100, ".github/workflows/ci.yaml", "failure", start},
			ciParitySuite{9102, 9202, 200, ".github/workflows/extra.yaml", "success", start.Add(10 * time.Minute)}, true},
		{"control: one workflow file run twice", 8,
			ciParitySuite{9103, 9203, 300, ".github/workflows/ci.yaml", "failure", start},
			ciParitySuite{9104, 9204, 400, ".github/workflows/ci.yaml", "success", start.Add(10 * time.Minute)}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			key := issueOfProject(t, handler, "RESTW", row.name, verification)
			sha := ciRecordSHA(row.number)
			writeHead(t, database, "acme/widgets", row.number, sha, "open", key)
			applyCIParityCopies(t, database.Pool, listener.deliver(t, ciTwoWorkflowDeliveries(row.number, sha, row.first, row.second)))

			for _, route := range ciReadsRoutes {
				c1 := route.checks(t, handler, key)["c1"]
				if !row.ambiguous {
					assertCI(t, c1, "test", model.CIStatePass, "success", ciVerdictLineOf("c1", "test", model.CIStatePass, sha))
					if want := fmt.Sprintf("ci-run:%d", row.second.checkRun); len(c1.Results) != 1 || c1.Results[0].ID != want || c1.Results[0].Actor.ID != "github-actions" {
						t.Fatalf("%s: c1 holds %+v, want the one result %s by github-actions", route.name, c1.Results, want)
					}
					continue
				}
				assertCI(t, c1, "test", model.CIStateNoResult, "ambiguous", ciUnconcludedLineOf("c1", "test", "ambiguous"))
				for _, suite := range []ciParitySuite{row.first, row.second} {
					named := fmt.Sprintf("check run %d of %s (workflow run %d, %s, %s)", suite.checkRun, suite.path, suite.workflowRun, suite.conclusion, ciRunURL(suite.checkRun))
					if !strings.Contains(c1.CI.Detail, named) {
						t.Errorf("%s: c1's detail %q does not name %s", route.name, c1.CI.Detail, named)
					}
				}
				if c1.CI.Result != "" || len(c1.Results) != 0 || c1.PassStands.Answer == model.PassStandsYes {
					t.Errorf("%s: c1 names the result %q, holds %+v and pass_stands %+v, want no result and no pass",
						route.name, c1.CI.Result, c1.Results, c1.PassStands)
				}
			}

			record, held, err := listener.reader.Head(t.Context(), "acme", "widgets", strconv.Itoa(row.number), sha)
			if err != nil || !held {
				t.Fatalf("read the listener's record of #%d at %s: held %t, %v", row.number, sha, held, err)
			}
			named := record.Checks["test"]
			if uint64(named.CheckRunID) != uint64(row.second.checkRun) || named.Status != "completed" || named.Conclusion != "success" {
				t.Fatalf("the listener's record holds test as %+v, want check run %d's success", named, row.second.checkRun)
			}
			if aside := record.Runs["test"]; len(aside) != 1 || uint64(aside[0].CheckRunID) != uint64(row.first.checkRun) || aside[0].Conclusion != "failure" {
				t.Fatalf("the listener's record keeps %+v aside under test, want check run %d's failure: it did not get both runs", aside, row.first.checkRun)
			}
			for _, suite := range []ciParitySuite{row.first, row.second} {
				if facts := record.SuiteFacts[strconv.FormatInt(suite.suite, 10)]; facts.Path != suite.path {
					t.Fatalf("the listener's record holds suite %d of %q, want %s", suite.suite, facts.Path, suite.path)
				}
			}
			if summary := cistore.SummaryOf(record); !slices.Contains(summary.Passed.Checks, "test") || slices.Contains(summary.FailedChecks(), "test") {
				t.Fatalf("the listener's settlement of #%d passes %v and fails %v, want test passed", row.number, summary.Passed.Checks, summary.FailedChecks())
			}
		})
	}
	requireNoCIReadOfGitHub(t, github, "the reads of one check name in two workflows")
}
