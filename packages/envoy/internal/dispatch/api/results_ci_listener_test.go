package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/testwait"
)

type listenerBridgeFixture struct {
	mu         sync.Mutex
	state      cistore.State
	held       bool
	err        error
	beforeRead func(context.Context)
}

func (f *listenerBridgeFixture) set(state cistore.State, held bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state, f.held, f.err = state, held, err
}

func (f *listenerBridgeFixture) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	if owner == "acme" && repo == "gadgets" && number == "71" && sha == headCommit {
		return cistore.State{Checks: map[string]cistore.Check{"runme": {
			Name: "runme", CheckRunID: 4, Status: "in_progress", AppID: contracts.GithubActionsAppID,
		}}}, true, nil
	}
	if owner != "acme" || repo != "widgets" || number != "70" || sha != headCommit {
		return cistore.State{}, false, nil
	}
	if f.beforeRead != nil {
		f.beforeRead(ctx)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state, f.held, f.err
}

func TestDispatchTakesAResultOnlyAfterTheListenerSettlesAnAbsentJob(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	f := &listenerBridgeFixture{}
	github := newCheckRunsFake()
	github.set(headCommit, completedRun(1, "other", "failure"))
	options := resultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
	options.ciRecords, options.writeCIAbsenceResults = f, true
	handler, database, deps, served := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "CIREC", repo, "Record tests when the named job did not run")
	writeHeadOf(t, database, repo, 70, issue.Key, prEventOf("opened", headCommit, 0))
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`)+
			ciCheckBlock("ci-failed", `negative_control="Make the integration test fail." ci_check="other"`))
	holdRole(t, handler, issue.Key, "tester", "ses-ci-tester")
	postNamed := func(name string) *httptest.ResponseRecorder {
		t.Helper()
		body := resultBody(name, "pass", headCommit, map[string]any{"actor": map[string]string{"kind": "session", "id": "ses-ci-tester"}})
		delete(body, "role")
		response := bearerRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results", body)
		t.Logf("record: %d %s", response.Code, response.Body.String())
		return response
	}
	post := func() *httptest.ResponseRecorder { return postNamed("fixture") }
	run := func(name, status, conclusion, app string) cistore.Check {
		check := cistore.Check{Name: name, Status: status, Conclusion: conclusion, AppID: app, ObservedAt: ciRunCompletedAt}
		check.CheckRunID = 3
		return check
	}
	record := func(check *cistore.Check, settled bool) cistore.State {
		state := cistore.State{Owner: "acme", Repo: "widgets", Number: "70", SHA: headCommit,
			Checks: map[string]cistore.Check{"other": run("other", "completed", "failure", contracts.GithubActionsAppID)}}
		if check != nil {
			state.Checks[check.Name] = *check
		}
		if settled {
			state.SettledHash = state.Hash()
		}
		return state
	}
	var (
		waiting = run("runme", "queued", "", contracts.GithubActionsAppID)
		failed  = run("runme", "completed", "failure", contracts.GithubActionsAppID)
		skipped = run("runme", "completed", "skipped", contracts.GithubActionsAppID)
		neutral = run("runme", "completed", "neutral", contracts.GithubActionsAppID)
		foreign = run("runme", "completed", "success", "42")
		unknown = run("runme", "completed", "success", "")
	)
	for _, tc := range []struct {
		name   string
		state  cistore.State
		held   bool
		err    error
		status int
	}{
		{"no record", cistore.State{}, false, nil, http.StatusServiceUnavailable},
		{"read failure", cistore.State{}, false, errors.New("listener read interrupted"), http.StatusServiceUnavailable},
		{"overflow", cistore.State{}, false, &cistore.OverflowError{}, http.StatusServiceUnavailable},
		{"not settled", record(nil, false), true, nil, http.StatusServiceUnavailable},
		{"another raw key not settled", cistore.State{HeadRecords: []cistore.State{record(nil, true), record(nil, false)}}, true, nil, http.StatusServiceUnavailable},
		{"pending", record(&waiting, false), true, nil, http.StatusServiceUnavailable},
		{"failed", record(&failed, true), true, nil, http.StatusConflict},
		{"neutral", record(&neutral, true), true, nil, http.StatusConflict},
		{"wrong app", record(&foreign, true), true, nil, http.StatusServiceUnavailable},
		{"unknown app", record(&unknown, true), true, nil, http.StatusServiceUnavailable},
	} {
		f.set(tc.state, tc.held, tc.err)
		response := post()
		if response.Code != tc.status {
			t.Errorf("%s: returned %d, want %d", tc.name, response.Code, tc.status)
		} else if tc.status == http.StatusServiceUnavailable {
			code, detail := refusalOf(t, response)
			if code != "CHECK_CI_UNDECIDED" || !strings.Contains(detail, "record the result again") {
				t.Errorf("%s: got %q %q; want an undecided refusal with retry advice", tc.name, code, detail)
			}
		}
	}
	f.set(record(nil, true), true, nil)
	older, err := processes.Register(t.Context(), database.Pool, processes.Instance{Commit: "older-fixture-build", SigningKeys: []string{"fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	if response := post(); response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "another Dispatch build still serves") {
		t.Errorf("fallback with an older build serving: %d %s", response.Code, response.Body.String())
	}
	if err := older.Deregister(t.Context()); err != nil {
		t.Fatal(err)
	}
	if response := post(); response.Code != http.StatusCreated {
		t.Fatalf("the verified absent job refused the tester: %d", response.Code)
	}
	if response := postNamed("ci-failed"); response.Code != http.StatusConflict {
		t.Errorf("the tester cannot replace the failed job at H: %d %s", response.Code, response.Body.String())
	}
	if check := checkOf(t, readResults(t, handler, issue.Key), "ci-failed"); check.CI == nil || check.CI.State != "fail" ||
		check.PassStands.Answer != model.PassStandsNo {
		t.Errorf("the other check must keep its CI failure at H: ci=%+v standing=%+v", check.CI, check.PassStands)
	}
	f.set(record(&skipped, true), true, nil)
	if response := post(); response.Code != http.StatusCreated {
		t.Fatalf("the settled skipped-only job refused the tester: %d", response.Code)
	}
	settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, ciRecords: f}
	read := func() (display string, settled string, gate string) {
		t.Helper()
		display = checkOf(t, readResults(t, handler, issue.Key), "fixture").PassStands.Answer
		computed, err := settler.compute(t.Context(), issue.Key)
		if err != nil || len(computed.heads) != 1 || len(computed.heads[0].states) != 2 {
			t.Fatalf("settler: %+v, err=%v", computed, err)
		}
		settled = computed.heads[0].states[0].state
		window := &ciSnapshotEvidence{repo: repo, checks: mergebot.SnapshotChecks{Head: headCommit, Failed: []string{"other"}}}
		body, _, _, err := served.readIssueChecks(t.Context(), issue.Key, headCommit, window, nil, nil)
		if err != nil || len(body.Checks) != 2 {
			t.Fatalf("gate: %+v, err=%v", body, err)
		}
		gate = body.Checks[0].PassStands.Answer
		return
	}
	if a, b, c := read(); a != model.PassStandsYes || b != model.PassStandsYes || c != model.PassStandsYes {
		t.Errorf("settled skipped run: results=%s settler=%s gate=%s; all must count the tester's pass", a, b, c)
	}
	check := checkOf(t, readResults(t, handler, issue.Key), "fixture")
	if _, err := database.Pool.Exec(t.Context(), `update document_blocks set text_sha256 = repeat('a', 64)
		where artifact_id = $1::uuid and block_id='fixture'`, check.ArtifactID); err != nil {
		t.Fatal(err)
	}
	if a, b, c := read(); a != model.PassStandsYes || b != model.PassStandsYes || c != model.PassStandsYes {
		t.Errorf("a new digest at the unchanged check version must retain the absence result: %s, %s, %s", a, b, c)
	}
	window := &ciSnapshotEvidence{repo: repo, checks: mergebot.SnapshotChecks{Head: headCommit, Running: []string{"runme"}}}
	if body, _, _, err := served.readIssueChecks(t.Context(), issue.Key, headCommit, window, nil, nil); err != nil || len(body.Checks) != 2 ||
		body.Checks[0].PassStands.Answer == model.PassStandsYes {
		t.Errorf("a positive snapshot run must veto the fallback: %+v, err=%v", body, err)
	}
	for _, tc := range []struct {
		name  string
		state cistore.State
		held  bool
		err   error
	}{
		{"no record", cistore.State{}, false, nil},
		{"read failure", cistore.State{}, false, errors.New("listener read interrupted")},
		{"overflow", cistore.State{}, false, &cistore.OverflowError{}},
		{"not settled", record(nil, false), true, nil},
		{"unsettled success", record(new(run("runme", "completed", "success", contracts.GithubActionsAppID)), false), true, nil},
		{"foreign app", record(&foreign, true), true, nil},
		{"missing app", record(&unknown, true), true, nil},
	} {
		f.set(tc.state, tc.held, tc.err)
		a, b, c := read()
		if a == "yes" || b == "yes" || c == "yes" {
			t.Errorf("%s: results=%s settler=%s gate=%s; agent result must not count", tc.name, a, b, c)
		}
	}
	f.set(record(nil, true), true, nil)
	writeHead(t, database, "acme/gadgets", 71, headCommit, "open", issue.Key)
	stands := checkOf(t, readResults(t, handler, issue.Key), "fixture").PassStands
	if len(stands.Subjects) != 2 || stands.Answer == model.PassStandsYes {
		t.Errorf("a fallback must not apply to the other repository's head: %+v", stands)
	}
	computed, err := settler.compute(t.Context(), issue.Key)
	if err != nil || len(computed.heads) != 2 {
		t.Fatalf("settle both repository heads: %+v, err=%v", computed, err)
	}
	for _, head := range computed.heads {
		if head.repo == "acme/gadgets" && (head.states[0].state == model.PassStandsYes || head.states[0].ciCase != ciCaseNotCompleted) {
			t.Errorf("other repo's pending job: %+v; the fallback must not count here", head.states[0])
		}
	}
	writeHead(t, database, "acme/gadgets", 71, headCommit, "closed", issue.Key)
	writeHeadOf(t, database, repo, 70, issue.Key, pushOf(headCommit, newHeadCommit, 1))
	f.set(record(nil, true), true, nil)
	if response := post(); response.Code != http.StatusCreated {
		t.Errorf("verified former head refused the tester's result: %d", response.Code)
	}
	named, _, _, err := served.readIssueChecks(t.Context(), issue.Key, headCommit, nil, nil, nil)
	if err != nil || len(named.Checks) != 2 || named.Checks[0].PassStands.Answer != model.PassStandsYes {
		t.Errorf("current listener proof at the named former head: %+v, err=%v", named, err)
	}
	f.set(cistore.State{}, false, nil)
	named, _, _, err = served.readIssueChecks(t.Context(), issue.Key, headCommit, nil, nil, nil)
	if err != nil || len(named.Checks) != 2 || named.Checks[0].PassStands.Answer != model.PassStandsYes {
		t.Errorf("expiry alone must not erase proof at a previously verified former head: %+v, err=%v", named, err)
	}
}

func TestCIAbsenceWritesWaitForARollbackCompatibleDeployment(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	f := &listenerBridgeFixture{}
	state := cistore.State{Owner: "acme", Repo: "widgets", Number: "70", SHA: headCommit}
	state.SettledHash = state.Hash()
	f.set(state, true, nil)
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{ciRecords: f})
	issue := issueInRepository(t, handler, "CIOFF", repo, "Fallback writes cannot precede compatible readers")
	writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
	response := recordResult(t, handler, issue.Key, resultBody("fixture", "pass", headCommit, nil))
	code, detail := refusalOf(t, response)
	if response.Code != http.StatusNotFound || code != "FEATURE_OFF" || !strings.Contains(detail, "rollback build") {
		t.Errorf("the rollout gate returned %d %s; want FEATURE_OFF naming the rollback build", response.Code, response.Body.String())
	}
	if count := resultEventsOn(t, database, issue.Key); count != 0 {
		t.Errorf("the deployment with writes disabled recorded %d results", count)
	}
}

func TestOrdinaryResultRetryDoesNotKeepTheAbandonedCICommitRepository(t *testing.T) {
	t.Parallel()
	const repo, block = "acme/widgets", "retry"
	entered, release := make(chan bool, 1), make(chan struct{})
	var first sync.Once
	f := &listenerBridgeFixture{beforeRead: func(ctx context.Context) {
		first.Do(func() {
			entered <- true
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
	}}
	state := cistore.State{Owner: "acme", Repo: "widgets", Number: "70", SHA: headCommit}
	state.SettledHash = state.Hash()
	f.set(state, true, nil)
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{ciRecords: f, writeCIAbsenceResults: true})
	issue := issueInRepository(t, handler, "CIREWORD", repo, "Reword a check while writing a result")
	writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
	const controls = `negative_control="Make the fixture fail."`
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "verification.md", ciCheckBlock(block, controls+` ci_check="runme"`))
	writes := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		writes <- recordResult(t, handler, issue.Key, resultBody(block, "pass", headCommit, nil))
	}()
	func() {
		defer close(release)
		testwait.Receive(t, "the original resolution to reach the listener", entered)
		uploadDocument(t, handler, owner, "verification.md", ciCheckBlock(block, controls))
	}()
	response := testwait.Receive(t, "the result write to retry with the new check", writes)
	if response.Code != http.StatusCreated {
		t.Fatalf("write after removing ci_check: %d %s", response.Code, response.Body.String())
	}
	id := decodeBody[recordedResult](t, response).Result.ID
	var commitRepo *string
	var fallback bool
	if err := database.Pool.QueryRow(t.Context(), `select commit_repo, ci_absent from check_results where id = $1::uuid`, id).Scan(&commitRepo, &fallback); err != nil || commitRepo != nil || fallback {
		t.Errorf("the ordinary retry must discard the old CI repository and marker: repo=%v marker=%t err=%v", commitRepo, fallback, err)
	}
}

func TestASettledCIRunSupersedesTheFallbackPastListenerEviction(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ source, conclusion, live, evicted string }{
		{"results", "failure", model.PassStandsNo, model.PassStandsNo},
		{"settler", "failure", model.PassStandsNo, model.PassStandsNo},
		{"gate", "failure", model.PassStandsNo, model.PassStandsNo},
		{"write", "failure", "", model.PassStandsNo},
		{"dry_run", "failure", "", model.PassStandsYes},
		{"results", "success", model.PassStandsYes, model.PassStandsUnknown},
		{"results", "neutral", model.PassStandsNo, model.PassStandsUnknown},
		{"results", "cancelled", model.PassStandsNo, model.PassStandsUnknown},
		{"none", "", "", model.PassStandsYes},
	} {
		t.Run(row.source+"_"+row.conclusion, func(t *testing.T) {
			t.Parallel()
			const repo = "acme/widgets"
			f := &listenerBridgeFixture{}
			absent := settledBridgeFixture("")
			f.set(absent, true, nil)
			handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{ciRecords: f, writeCIAbsenceResults: true})
			issue := issueInRepository(t, handler, "CIEVICT", repo, "Keep CI authority after an old head leaves the bucket")
			writeHeadOf(t, database, repo, 70, issue.Key, prEventOf("opened", headCommit, 0))
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			post := func() *httptest.ResponseRecorder {
				return recordResult(t, handler, issue.Key, resultBody("fixture", "pass", headCommit, nil))
			}
			if response := post(); response.Code != http.StatusCreated {
				t.Fatalf("record at an absent job: %d %s", response.Code, response.Body.String())
			}
			settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, ciRecords: f}
			settlerAt := func() string {
				t.Helper()
				computed, err := settler.compute(t.Context(), issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				for _, head := range computed.heads {
					if head.head == headCommit && len(head.states) == 1 {
						return head.states[0].state
					}
				}
				t.Fatal("settler did not compute the tested head")
				return ""
			}
			namedAt := func(snapshot *ciSnapshotEvidence) string {
				t.Helper()
				body, _, _, err := served.readIssueChecks(t.Context(), issue.Key, headCommit, snapshot, nil, nil)
				if err != nil || len(body.Checks) != 1 {
					t.Fatalf("named read of the tested head: %+v, err=%v", body, err)
				}
				return body.Checks[0].PassStands.Answer
			}
			if row.conclusion != "" {
				f.set(settledBridgeFixture(row.conclusion), true, nil)
				var got string
				switch row.source {
				case "results":
					got = checkOf(t, readResults(t, handler, issue.Key), "fixture").PassStands.Answer
				case "gate":
					view := mergebot.SnapshotChecksOf(mergewindow.PullRequest{ChecksHead: headCommit, FailedChecks: []string{"runme"}})
					got = namedAt(&ciSnapshotEvidence{repo: repo, checks: view})
				case "settler":
					got = settlerAt()
				case "write":
					if response := post(); response.Code != http.StatusConflict {
						t.Fatalf("write over a live Actions failure: %d %s", response.Code, response.Body.String())
					}
				case "dry_run":
					response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results/dry-run",
						resultBody("fixture", "pass", headCommit, nil), "alice")
					if response.Code != http.StatusConflict {
						t.Fatalf("dry run over a live Actions failure: %d %s", response.Code, response.Body.String())
					}
				}
				if got != row.live {
					t.Fatalf("before eviction, %s showed %q, want %q", row.source, got, row.live)
				}
			}
			writeHeadOf(t, database, repo, 70, issue.Key, pushOf(headCommit, newHeadCommit, 1))
			f.set(cistore.State{}, false, nil)
			if named, settled := namedAt(nil), settlerAt(); named != row.evicted || settled != row.evicted {
				t.Errorf("after eviction: named=%q settled=%q, want %q", named, settled, row.evicted)
			}
			if row.conclusion != "" && row.source != "dry_run" {
				f.set(absent, true, nil)
				if response := post(); response.Code != http.StatusConflict {
					t.Errorf("a new sparse settlement cannot replace the earlier CI failure: %d %s", response.Code, response.Body.String())
				}
			}
		})
	}
}

func TestTheGateWithholdsAnAgentPassForAnUnexplainedNonStrictPass(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	f := &listenerBridgeFixture{}
	f.set(settledBridgeFixture("skipped"), true, nil)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{ciRecords: f, writeCIAbsenceResults: true})
	issue := issueInRepository(t, handler, "CISNAP", repo, "Do not treat a neutral check run as absent")
	writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
	if response := recordResult(t, handler, issue.Key, resultBody("fixture", "pass", headCommit, nil)); response.Code != http.StatusCreated {
		t.Fatalf("record at a skipped-only job: %d %s", response.Code, response.Body.String())
	}
	pr := mergewindow.PullRequest{ChecksHead: headCommit, PassedChecks: []string{"runme"}}
	body, _, _, err := served.readIssueChecks(t.Context(), issue.Key, headCommit,
		&ciSnapshotEvidence{repo: repo, checks: mergebot.SnapshotChecksOf(pr)}, nil, nil)
	if err != nil || len(body.Checks) != 1 || body.Checks[0].PassStands.Answer == model.PassStandsYes {
		t.Errorf("a positive, non-strict snapshot without a verified skip is not absence: %+v, err=%v", body, err)
	}
	for _, id := range []uint64{24, 23} {
		pr.SkippedRunIDs = map[string]uint64{"runme": id}
		body, _, _, err = served.readIssueChecks(t.Context(), issue.Key, headCommit,
			&ciSnapshotEvidence{repo: repo, checks: mergebot.SnapshotChecksOf(pr)}, nil, nil)
		if err != nil || len(body.Checks) != 1 || (body.Checks[0].PassStands.Answer == model.PassStandsYes) != (id == 23) {
			t.Errorf("only the same verified skipped run may explain the snapshot pass: id=%d, %+v, err=%v", id, body, err)
		}
	}
}

func settledBridgeFixture(conclusion string) cistore.State {
	state := cistore.State{Owner: "acme", Repo: "widgets", Number: "70", SHA: headCommit}
	if conclusion != "" {
		state.Checks = map[string]cistore.Check{"runme": {
			Name: "runme", AppID: contracts.GithubActionsAppID, CheckRunID: 23, Status: "completed", Conclusion: conclusion,
			ObservedAt: ciRunCompletedAt,
		}}
	}
	state.SettledHash = state.Hash()
	return state
}

func TestSkippedCIStillReadsSkippedBeforeAnyFallbackIsRecorded(t *testing.T) {
	t.Parallel()
	for _, writes := range []bool{false, true} {
		t.Run(strconv.FormatBool(writes), func(t *testing.T) {
			t.Parallel()
			const repo = "acme/widgets"
			f := &listenerBridgeFixture{}
			f.set(settledBridgeFixture("skipped"), true, nil)
			github := newCheckRunsFake()
			github.set(headCommit, completedRun(23, "runme", "skipped"))
			options := resultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
			options.ciRecords, options.writeCIAbsenceResults = f, writes
			handler, database, deps, _ := newRegisteredTestServer(t, options)
			issue := issueInRepository(t, handler, "CISKIP", repo, "An ordinary check still has a skipped CI verdict")
			writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			check := checkOf(t, readResults(t, handler, issue.Key), "fixture")
			if check.CI == nil || check.CI.Case != "skipped" {
				t.Errorf("result reader's CI: %+v; want skipped", check.CI)
			}
			settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, ciRecords: f}
			computed, err := settler.compute(t.Context(), issue.Key)
			if err != nil || len(computed.heads) != 1 || len(computed.heads[0].states) != 1 {
				t.Fatalf("settler: %+v, err=%v", computed, err)
			}
			if got := computed.heads[0].states[0].ciCase; got != "skipped" {
				t.Errorf("settler classified the job %q with fallback writes=%t; result reader says skipped", got, writes)
			}
		})
	}
}
