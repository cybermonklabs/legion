package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type listenerBridgeFixture struct {
	mu         sync.Mutex
	state      cistore.State
	held       bool
	err        error
	errNumber  string
	gapNumber  string
	gap        error
	byNumber   map[string]cistore.State
	repository string
	commit     string
	beforeRead func(context.Context)
}

func (f *listenerBridgeFixture) set(state cistore.State, held bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state, f.held, f.err = state, held, err
}

func (f *listenerBridgeFixture) setNumber(number string, state cistore.State) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.byNumber == nil {
		f.byNumber = map[string]cistore.State{}
	}
	f.byNumber[number] = state
}

func (f *listenerBridgeFixture) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	commit := f.commit
	if commit == "" {
		commit = headCommit
	}
	if owner == "acme" && repo == "gadgets" && number == "71" && sha == commit {
		return cistore.State{
			Owner: owner, Repo: repo, Number: number, SHA: sha, RunsWhole: true,
			Checks: map[string]cistore.Check{"runme": {
				Name: "runme", CheckRunID: 4, Status: "in_progress", AppID: contracts.GithubActionsAppID, SuiteID: "100",
			}},
			SuiteFacts: bridgeSuiteFacts(),
		}, true, nil
	}
	repository := f.repository
	if repository == "" {
		repository = "acme/widgets"
	}
	if owner+"/"+repo != repository || sha != commit {
		return cistore.State{}, false, nil
	}
	if f.beforeRead != nil && number == "70" {
		f.beforeRead(ctx)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if number == f.errNumber {
		return cistore.State{}, false, errors.New("listener read interrupted")
	}
	if number == f.gapNumber {
		return cistore.State{}, false, f.gap
	}
	if state, ok := f.byNumber[number]; ok {
		return state, true, nil
	}
	if number != "70" {
		return cistore.State{}, false, nil
	}
	return f.state, f.held, f.err
}

func readBridgeGateChecks(t *testing.T, served *server, repo string, pr mergewindow.PullRequest) (issueCheckResults, error) {
	t.Helper()
	var body issueCheckResults
	var readErr error
	called := false
	view := mergebot.View{Bot: &mergebot.Bot{
		Modes: mergebot.Modes{repo: mergebot.ModePrint},
		Results: func(ctx context.Context, issue, head, _, _ string, _ int) (mergebot.IssueResults, error) {
			called = true
			body, _, readErr = NewGateReader(served.deps, nil).s.readIssueChecks(ctx, issue, head, false, newCIGate(repo, pr.Number), nil)
			return mergebot.IssueResults{Read: true}, readErr
		},
	}}
	snapshot := mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", RequiredChecks: []string{mergebot.CIOKCheck}}
	if take, unread := view.WouldTake(t.Context(), snapshot, pr); !called {
		t.Fatalf("merge window did not read the issue checks: would take=%t, unread=%q", take, unread)
	}
	return body, readErr
}

func legacyBridgeRun(sha string, held ...map[string]any) gitHubRoute {
	return gitHubRoute{
		pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs",
		handler: func(w http.ResponseWriter, r *http.Request) {
			runs := []map[string]any{}
			if r.PathValue("sha") == sha {
				runs = append(runs, held...)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"check_runs": runs, "total_count": len(runs)})
		},
	}
}

func TestDispatchTakesAResultOnlyAfterTheListenerSettlesAnAbsentJob(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	f := &listenerBridgeFixture{commit: headCommit}
	options := resultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		legacyBridgeRun(headCommit, withFields(completedRun(2, "other", "failure"), map[string]any{
			"check_suite": map[string]any{"id": 100}, "started_at": ciRunStartedAt,
		})))
	options.ciRecords = f
	options.stagedCI = true
	handler, database, deps, served := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "CIREC", repo, "Record tests when the named job did not run")
	writeHeadOf(t, database, repo, 70, issue.Key, prEventOf("opened", headCommit, 0))
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock("fixture", `negative_control="Break the published version." ci_check="runme"`)+
			ciCheckBlock("ci-failed", `negative_control="Break the readiness response." ci_check="other"`))
	holdRole(t, handler, issue.Key, "tester", "ses-ci-tester")
	postNamed := func(name string) *httptest.ResponseRecorder {
		t.Helper()
		body := resultBody(name, "pass", headCommit, map[string]any{
			"actor":            map[string]string{"kind": "session", "id": "ses-ci-tester"},
			"surface":          "cli",
			"run":              "sh test-" + name + ".sh",
			"observed":         "The test passed on the checked-out commit.",
			"negative_control": "Changed the program's version and readiness output; the test failed on that commit.",
		})
		delete(body, "role")
		response := bearerRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results", body)
		t.Logf("record: %d %s", response.Code, response.Body.String())
		return response
	}
	post := func() *httptest.ResponseRecorder { return postNamed("fixture") }
	run := func(name, status, conclusion, app string) cistore.Check {
		check := cistore.Check{Name: name, Status: status, Conclusion: conclusion, AppID: app,
			StartedAt: ciRunStartedAt, ObservedAt: ciRunCompletedAt, CheckRunID: 3}
		if name == "other" {
			check.CheckRunID = 2
		}
		if status == ciRunCompleted {
			check.CompletedAt = ciRunCompletedAt
		}
		if app == contracts.GithubActionsAppID {
			check.SuiteID = "100"
		}
		return check
	}
	record := func(check *cistore.Check, settled bool) cistore.State {
		state := cistore.State{Owner: "acme", Repo: "widgets", Number: "70", SHA: headCommit, RunsWhole: true,
			Checks:     map[string]cistore.Check{"other": run("other", "completed", "failure", contracts.GithubActionsAppID)},
			SuiteFacts: bridgeSuiteFacts()}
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
	rawKeys := record(nil, true)
	rawKeys.HeadRecords = []cistore.State{record(nil, true), record(nil, false)}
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
		{"another raw key not settled", rawKeys, true, nil},
		{"pending", record(&waiting, false), true, nil},
		{"failed", record(&failed, true), true, nil},
		{"neutral", record(&neutral, true), true, nil},
		{"wrong app", record(&foreign, true), true, nil},
		{"unknown app", record(&unknown, true), true, nil},
	} {
		f.set(tc.state, tc.held, tc.err)
		response := post()
		if code, detail := refusalOf(t, response); response.Code != http.StatusConflict || code != "CHECK_PROVED_BY_CI" || detail == "" {
			t.Errorf("%s: %d %s; want 409 CHECK_PROVED_BY_CI with a reason", tc.name, response.Code, response.Body.String())
		} else if tc.name == "another raw key not settled" && !strings.Contains(detail, "verified settlement") {
			t.Errorf("an unsettled raw key was refused for %q, want its settlement to be unverified", detail)
		}
	}
	f.set(record(nil, true), true, nil)
	if response := post(); response.Code != http.StatusCreated {
		t.Fatalf("the verified absent job refused the tester: %d", response.Code)
	}
	if response := postNamed("ci-failed"); response.Code != http.StatusConflict {
		t.Errorf("the tester cannot replace the failed job at H: %d %s", response.Code, response.Body.String())
	}
	resultsAtHead := readResults(t, handler, issue.Key)
	if check := checkOf(t, resultsAtHead, "fixture"); check.PassStands.Answer != model.PassStandsYes ||
		len(check.Results) != 1 || check.Results[0].CommitSHA != headCommit || check.Results[0].Role != "tester" {
		t.Errorf("the absent job must count the tester's pass at %s: standing=%+v results=%+v",
			headCommit, check.PassStands, check.Results)
	}
	if check := checkOf(t, resultsAtHead, "ci-failed"); check.CI == nil || check.CI.State != "fail" ||
		check.PassStands.Answer != model.PassStandsNo {
		t.Errorf("the other check must keep its CI failure at H: ci=%+v standing=%+v", check.CI, check.PassStands)
	}
	f.set(record(&skipped, true), true, nil)
	if response := post(); response.Code != http.StatusCreated {
		t.Fatalf("the settled skipped-only job refused the tester: %d", response.Code)
	}
	settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, ciRecords: f, stagedCI: true}
	pr := gatePullRequest(issue.Key, headCommit, 70)
	pr.FailedChecks = []string{"other"}
	read := func() (display string, settled string, gate string) {
		t.Helper()
		display = checkOf(t, readResults(t, handler, issue.Key), "fixture").PassStands.Answer
		computed, err := settler.compute(t.Context(), issue.Key)
		if err != nil || len(computed.heads) != 1 || len(computed.heads[0].states) != 2 {
			t.Fatalf("settler: %+v, err=%v", computed, err)
		}
		settled = computed.heads[0].states[0].state
		body, err := readBridgeGateChecks(t, served, repo, pr)
		if err != nil || len(body.Checks) != 2 {
			t.Fatalf("gate: %+v, err=%v", body, err)
		}
		gate = body.Checks[0].PassStands.Answer
		return
	}
	if a, b, c := read(); a != model.PassStandsYes || b != model.PassStandsYes || c != model.PassStandsYes {
		t.Errorf("settled skipped run: results=%s settler=%s gate=%s; all must count the tester's pass", a, b, c)
	}
	withStatus := func(check *cistore.Check, settled bool) cistore.State {
		state := record(check, false)
		state.Statuses = map[string]cistore.Status{"runme": {Context: "runme", State: "failure", CreatedAt: ciRunCompletedAt}}
		if settled {
			state.SettledHash = state.Hash()
		}
		return state
	}
	f.set(withStatus(&waiting, false), true, nil)
	if _, _, got := read(); got == model.PassStandsYes {
		t.Errorf("a same-named status hid the running check in the listener record: %s", got)
	}
	f.set(withStatus(&skipped, true), true, nil)
	if _, _, got := read(); got != model.PassStandsYes {
		t.Errorf("a failed commit status without the job displaced the tester's pass: %s", got)
	}
	f.set(record(&skipped, true), true, nil)
	check := checkOf(t, readResults(t, handler, issue.Key), "fixture")
	if _, err := database.Pool.Exec(t.Context(), `update document_blocks set text_sha256 = repeat('a', 64)
		where artifact_id = $1::uuid and block_id='fixture'`, check.ArtifactID); err != nil {
		t.Fatal(err)
	}
	if a, b, c := read(); a != model.PassStandsYes || b != model.PassStandsYes || c != model.PassStandsYes {
		t.Errorf("a new digest at the unchanged check version must retain the absence result: %s, %s, %s", a, b, c)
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
	f.set(record(&failed, true), true, nil)
	if _, _, got := read(); got != model.PassStandsNo {
		t.Errorf("a same-head failed check in the listener record must beat the tester's pass: %s", got)
	}
	f.set(record(&waiting, false), true, nil)
	if _, _, got := read(); got == model.PassStandsYes {
		t.Errorf("a same-head running check in the listener record must not count the tester's pass: %s", got)
	}
	f.set(withStatus(&failed, true), true, nil)
	if _, _, got := read(); got != model.PassStandsNo {
		t.Errorf("a same-named status hid the failed check in the listener record: %s", got)
	}
	writeHeadOf(t, database, repo, 70, issue.Key, pushOf(headCommit, newHeadCommit, 1))
	f.set(record(nil, true), true, nil)
	if response := post(); response.Code != http.StatusConflict {
		t.Errorf("a verified absent former head revived a superseded fallback: %d", response.Code)
	}
	readCtx := withRequestViewer(served.requestContext(t.Context()), model.BrowserActor("alice"))
	named, _, err := served.readIssueChecks(readCtx, issue.Key, headCommit, false, nil, nil)
	if err != nil || len(named.Checks) != 2 || named.Checks[0].CI == nil || named.Checks[0].CI.State != model.CIStateUnread || named.Checks[0].PassStands.Answer == model.PassStandsYes {
		t.Errorf("an absent former head must not recover a superseded verdict: %+v, err=%v", named, err)
	}
	f.set(cistore.State{}, false, nil)
	named, _, err = served.readIssueChecks(readCtx, issue.Key, headCommit, false, nil, nil)
	if err != nil || len(named.Checks) != 2 || named.Checks[0].CI == nil || named.Checks[0].CI.State != model.CIStateUnread || named.Checks[0].PassStands.Answer == model.PassStandsYes {
		t.Errorf("expiry must not recover a verdict or revive the old fallback: %+v, err=%v", named, err)
	}
}

func TestVerifiedCIAbsenceRecordsWithoutARolloutSetting(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	f := &listenerBridgeFixture{}
	state := cistore.State{Owner: "acme", Repo: "widgets", Number: "70", SHA: headCommit, RunsWhole: true}
	state.SettledHash = state.Hash()
	f.set(state, true, nil)
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{ciRecords: f, stagedCI: true})
	issue := issueInRepository(t, handler, "CIREADY", repo, "Record a result once the listener verifies job absence")
	writeHeadOf(t, database, repo, 70, issue.Key, prEventOf("opened", headCommit, 0))
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
	holdRole(t, handler, issue.Key, "tester", "ses-tester")
	response := recordResult(t, handler, issue.Key, resultBody("fixture", "pass", headCommit, map[string]any{"role": "tester"}))
	if response.Code != http.StatusCreated {
		t.Fatalf("settled absent job: %d %s; want 201 without an absence-specific rollout setting", response.Code, response.Body.String())
	}
	var rows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from check_results
		where issue_key = $1 and ci_absent and commit_repo = $2 and commit_sha = $3`,
		issue.Key, repo, headCommit).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("stored %d fallback rows at the tested repository and commit, err=%v; want one", rows, err)
	}
	writeHeadOf(t, database, repo, 70, issue.Key, pushOf(headCommit, newHeadCommit, 1))
	for _, state := range []string{"former", "merged"} {
		if state == "merged" {
			writeHeadOf(t, database, repo, 70, issue.Key, prEventOf("merged", headCommit, 2))
		}
		if state == "former" {
			response := recordResult(t, handler, issue.Key, resultBody("fixture", "pass", headCommit, map[string]any{"role": "tester"}))
			if response.Code != http.StatusCreated {
				t.Fatalf("verified absence at a %s head refused the tester: %d %s", state, response.Code, response.Body.String())
			}
		}
		check := checkOf(t, readResultsAt(t, handler, issue.Key, headCommit), "fixture")
		if check.CI != nil || check.PassStands.Answer != model.PassStandsYes {
			t.Fatalf("verified absence at a %s head lost the fallback: CI=%+v standing=%+v", state, check.CI, check.PassStands)
		}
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
	state := cistore.State{Owner: "acme", Repo: "widgets", Number: "70", SHA: headCommit, RunsWhole: true}
	state.SettledHash = state.Hash()
	f.set(state, true, nil)
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{ciRecords: f, stagedCI: true})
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
	for _, row := range []struct{ source, conclusion, live, evicted, role string }{
		{"readers", "failure", model.PassStandsNo, model.PassStandsUnknown, "tester"},
		{"settler", "failure", model.PassStandsNo, model.PassStandsUnknown, "tester"},
		{"dry_run", "failure", "", model.PassStandsUnknown, "tester"},
		{"settler", "success", model.PassStandsYes, model.PassStandsUnknown, "tester"},
		{"rerun", "success", model.PassStandsYes, model.PassStandsUnknown, "tester"},
		{"rerun", "failure", model.PassStandsNo, model.PassStandsUnknown, "tester"},
		{"readers", "neutral", model.PassStandsNo, model.PassStandsUnknown, "tester"},
		{"readers", "cancelled", model.PassStandsNo, model.PassStandsUnknown, "tester"},
		{"none", "", model.PassStandsYes, model.PassStandsUnknown, "tester"},
		{"implementer", "", model.PassStandsNo, model.PassStandsUnknown, "implementer"},
		{"reviewer", "", model.PassStandsYes, model.PassStandsUnknown, "reviewer"},
	} {
		t.Run(row.source+"_"+row.conclusion, func(t *testing.T) {
			t.Parallel()
			const repo = "acme/widgets"
			f := &listenerBridgeFixture{}
			absent := settledBridgeFixture("")
			f.set(absent, true, nil)
			handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{ciRecords: f, stagedCI: true})
			issue := issueInRepository(t, handler, "CIEVICT", repo, "Keep CI authority after an old head leaves the bucket")
			writeHeadOf(t, database, repo, 70, issue.Key, prEventOf("opened", headCommit, 0))
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			post := func() *httptest.ResponseRecorder {
				return recordResult(t, handler, issue.Key, resultBody("fixture", "pass", headCommit, map[string]any{"role": row.role}))
			}
			if response := post(); response.Code != http.StatusCreated {
				t.Fatalf("record at an absent job: %d %s", response.Code, response.Body.String())
			}
			settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, ciRecords: f, stagedCI: true}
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
			namedAt := func() string {
				t.Helper()
				ctx := withRequestViewer(served.requestContext(t.Context()), model.BrowserActor("alice"))
				body, _, err := served.readIssueChecks(ctx, issue.Key, headCommit, false, nil, nil)
				if err != nil || len(body.Checks) != 1 {
					t.Fatalf("named read of the tested head: %+v, err=%v", body, err)
				}
				return body.Checks[0].PassStands.Answer
			}
			gateAt := func(pr mergewindow.PullRequest) string {
				t.Helper()
				body, err := readBridgeGateChecks(t, served, repo, pr)
				if err != nil || len(body.Checks) != 1 {
					t.Fatalf("gate read of the tested head: %+v, err=%v", body, err)
				}
				return body.Checks[0].PassStands.Answer
			}
			if row.conclusion == "" {
				live := checkOf(t, readResults(t, handler, issue.Key), "fixture").PassStands.Answer
				gate := gateAt(gatePullRequest(issue.Key, headCommit, 70))
				if live != row.live || gate != row.live {
					t.Errorf("%s at the live absent job: results=%q gate=%q, want %q", row.role, live, gate, row.live)
				}
			}
			if row.conclusion != "" {
				first := settledBridgeFixture(row.conclusion)
				f.set(first, true, nil)
				var got string
				switch row.source {
				case "readers":
					live := checkOf(t, readResults(t, handler, issue.Key), "fixture").PassStands.Answer
					gate := gateAt(gatePullRequest(issue.Key, headCommit, 70))
					if live != row.live || gate != row.live {
						t.Errorf("live %s: results=%q gate=%q, want %q", row.conclusion, live, gate, row.live)
					}
					got = settlerAt()
				case "settler", "rerun":
					got = settlerAt()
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
				if row.source == "rerun" {
					conclusion, want := "failure", model.PassStandsNo
					if row.conclusion == "failure" {
						conclusion, want = "success", model.PassStandsYes
					}
					state := settledBridgeFixture(conclusion)
					run := state.Checks["runme"]
					run.CheckRunID++
					state.Checks["runme"] = run
					state.SettledHash = state.Hash()
					f.set(state, true, nil)
					if got := settlerAt(); got != want {
						t.Fatalf("the %s rerun before eviction reads %q, want %q", conclusion, got, want)
					}
					f.set(first, true, nil)
					if response := post(); response.Code != http.StatusConflict {
						t.Fatalf("a stale result write must still refuse the fallback: %d %s", response.Code, response.Body.String())
					}
					settlerAt()
				}
			}
			writeHeadOf(t, database, repo, 70, issue.Key, pushOf(headCommit, newHeadCommit, 1))
			f.set(cistore.State{}, false, nil)
			if named, settled := namedAt(), settlerAt(); named != row.evicted || settled != row.evicted {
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

func TestBranchOnlyEditPreservesFallbackAndItsCISupersession(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const attrs = `negative_control="Make the fixture fail." ci_check="runme"`
	f := &listenerBridgeFixture{}
	absent := settledBridgeFixture("")
	f.set(absent, true, nil)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{ciRecords: f, stagedCI: true})
	issue := issueInRepository(t, handler, "CIWORDS", repo, "Keep CI authority through a branch-only edit")
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
		Repo: repo, Number: 70, HeadRef: partRef, HeadSHA: headCommit, BaseRef: "main",
		IssueKey: &issue.Key, AttributionSource: "title", AttributionComplete: true, State: "open",
		URL: "https://github.com/acme/widgets/pull/70",
	}); err != nil {
		t.Fatal(err)
	}
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "verification.md", ciCheckBlock("fixture", attrs))
	post := func() *httptest.ResponseRecorder {
		return recordResult(t, handler, issue.Key, resultBody("fixture", "pass", headCommit, map[string]any{"role": "tester"}))
	}
	response := post()
	if response.Code != http.StatusCreated {
		t.Fatalf("record before the branch edit: %d %s", response.Code, response.Body.String())
	}
	result := decodeBody[recordedResult](t, response).Result
	uploadDocument(t, handler, owner, "verification.md", ciCheckBlock("fixture", attrs+wordsMovedBranch))
	check := checkOf(t, readResults(t, handler, issue.Key), "fixture")
	if check.Version == result.CheckVersion || check.SHA256 == result.CheckSHA256 || check.PassStands.Answer != model.PassStandsYes {
		t.Errorf("the fallback did not stand across the branch-only edit: %+v", check)
	}
	f.set(settledBridgeFixture("failure"), true, nil)
	settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, ciRecords: f, stagedCI: true}
	if _, err := settler.compute(t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	var outcome int16
	var run int64
	if err := database.Pool.QueryRow(t.Context(), `select ci_superseded, ci_superseding_run_id from check_results where id = $1::uuid`,
		result.ID).Scan(&outcome, &run); err != nil || outcome != int16(ciSupersededFailure) || run != 23 {
		t.Errorf("the settler did not preserve the newer CI result across the branch edit: outcome=%d run=%d err=%v", outcome, run, err)
	}
	f.set(absent, true, nil)
	if response := post(); response.Code != http.StatusConflict {
		t.Errorf("a sparse listener record must not hide the older wording-equivalent marker: %d %s", response.Code, response.Body.String())
	}
	uploadDocument(t, handler, owner, "verification.md",
		strings.Replace(ciCheckBlock("fixture", attrs+wordsMovedBranch), "builds", "starts", 1))
	if response := post(); response.Code != http.StatusCreated {
		t.Errorf("CI authority pinned to the previous wording must not refuse a result for new words: %d %s", response.Code, response.Body.String())
	}
}

func TestAFreshFallbackReadFindsUnloadedHistoricalCIMarkers(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const attrs = `negative_control="Make the fixture fail." ci_check="runme"`
	for _, row := range []struct {
		name               string
		changed, unindexed bool
		afterLoad          bool
	}{
		{name: "indexed equivalent"},
		{name: "unindexed equivalent", unindexed: true},
		{name: "different words", changed: true},
		{name: "historical version committed after result load", afterLoad: true},
		{name: "unindexed historical version committed after result load", afterLoad: true, unindexed: true},
		{name: "different historical words committed after result load", afterLoad: true, changed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := &listenerBridgeFixture{}
			f.set(settledBridgeFixture(""), true, nil)
			handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{ciRecords: f, stagedCI: true})
			issue := issueInRepository(t, handler, "CIFRESH", repo, "Fresh CI authority includes unseen historical versions")
			writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
			if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set head_ref = $3 where repo = $1 and number = $2`, repo, 70, partRef); err != nil {
				t.Fatal(err)
			}
			owner := "/api/v1/issues/" + issue.Key
			uploadDocument(t, handler, owner, "verification.md", ciCheckBlock("fixture", attrs))
			response := recordResult(t, handler, issue.Key, resultBody("fixture", "pass", headCommit, map[string]any{"role": "tester"}))
			if response.Code != http.StatusCreated {
				t.Fatalf("record initial fallback: %d %s", response.Code, response.Body.String())
			}
			original := decodeBody[recordedResult](t, response).Result
			uploadDocument(t, handler, owner, "verification.md", ciCheckBlock("fixture", attrs+wordsMovedBranch))
			current := checkOf(t, readResults(t, handler, issue.Key), "fixture")
			markedText := ":::check{#fixture when=\"before_merge\" " + attrs + " branches=\"older\"}\nThe server builds at the head.\n:::"
			if row.changed {
				markedText = strings.Replace(markedText, "builds", "starts", 1)
			}
			var once sync.Once
			insert := func(ctx context.Context) {
				once.Do(func() {
					if _, err := database.Pool.Exec(ctx, `with version as (
						insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 3, $2) returning id
					) insert into artifact_version_forms (version_id, schema_version) select id, $3 from version`,
						current.ArtifactID, markedText, pmdoc.SchemaVersion()); err != nil {
						t.Fatal(err)
					}
					if !row.unindexed {
						if _, err := database.Pool.Exec(ctx, `insert into document_block_texts (artifact_id, block_id, version, text)
							values ($1::uuid, 'fixture', 3, $2)`, current.ArtifactID, markedText); err != nil {
							t.Fatal(err)
						}
					}
					if _, err := database.Pool.Exec(ctx, `insert into check_results
						(issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
						 role, commit_sha, commit_repo, verdict, negative_control, actor, ci_absent, ci_superseded, ci_superseding_run_id)
						select issue_key, check_issue_key, check_artifact_id, check_block_id, 3, $2, role, commit_sha,
						       commit_repo, verdict, negative_control, actor, true, 2, 99
						from check_results where id = $1::uuid`, original.ID, refs.BlockTextSum(markedText)); err != nil {
						t.Fatal(err)
					}
				})
			}
			if row.afterLoad {
				f.beforeRead = insert
			} else {
				insert(t.Context())
				f.beforeRead = func(context.Context) {}
			}
			check := checkOf(t, readResults(t, handler, issue.Key), "fixture")
			if row.changed {
				if check.CI != nil || check.PassStands.Answer != model.PassStandsYes {
					t.Errorf("different historical words vetoed the current fallback: CI=%+v standing=%+v", check.CI, check.PassStands)
				}
			} else if check.CI == nil || check.CI.State != model.CIStateUnread ||
				!strings.Contains(check.CI.Detail, "superseded the agent's result") || check.PassStands.Answer != model.PassStandsUnknown {
				t.Errorf("fresh historical marker did not veto the fallback: CI=%+v standing=%+v", check.CI, check.PassStands)
			}
			f.beforeRead = func(context.Context) {}
			response = recordResult(t, handler, issue.Key, resultBody("fixture", "pass", headCommit, map[string]any{"role": "tester"}))
			if row.changed {
				if response.Code != http.StatusCreated {
					t.Errorf("different historical words refused a fresh fallback: %d %s", response.Code, response.Body.String())
				}
			} else if response.Code != http.StatusConflict {
				t.Errorf("equivalent historical marker allowed a fresh fallback: %d %s", response.Code, response.Body.String())
			}
		})
	}
}

// TestAHiddenResultDecidesForEverybodyWhetherCIProvesACheck: a hidden issue holds the result that says whether an agent may
// record the check at this commit. A person outside its project is answered as a member is, and the answer does not name the issue.
func TestAHiddenResultDecidesForEverybodyWhetherCIProvesACheck(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for _, row := range []struct {
		name, ciRun string
		absent      bool
		superseded  ciSupersession
		refusal     string
	}{
		{name: "CI's own run replaced it", absent: true, superseded: ciSupersededFailure, refusal: "CHECK_PROVED_BY_CI"},
		{name: "it was recorded before the check named a CI job", ciRun: "success"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := &listenerBridgeFixture{}
			f.set(settledBridgeFixture(row.ciRun), true, nil)
			rig := newPrivateProjectRig(t, testServerOptions{ciRecords: f, stagedCI: true})
			seedMember(t, rig.database, rig.deps, "bob", "full", "")
			setDefaultRepository(t, rig.handler, brokerTestProject, repo)
			owner := rig.issue(t, brokerTestProject, "Owns the check", nil)
			recorder := rig.issue(t, privateTestProject, "Records a result of it", nil)
			writeHead(t, rig.database, repo, 70, headCommit, "open", owner)
			uploadDocument(t, rig.handler, "/api/v1/issues/"+owner, "verification.md",
				ciCheckBlock("k1", `negative_control="Make the fixture fail." ci_check="runme"`))
			awaitSettledDocuments(t, rig.database)
			check := checkOf(t, readResults(t, rig.handler, owner), "k1")
			seedExec(t, rig.database, "the result of the hidden issue", `
				insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
					role, commit_sha, commit_repo, verdict, negative_control, actor, ci_absent, ci_superseded)
				values ($1, $2, $3, 'k1', $4, $5, 'tester', $6, $7, 'pass', 'The broken build failed.', '{"kind":"user","id":"alice"}', $8, $9)
			`, recorder, owner, check.ArtifactID, check.Version, check.SHA256, headCommit, repo, row.absent, int16(row.superseded))
			rig.makePrivate(t)
			for _, version := range []string{"v1", "v2"} {
				for _, write := range []struct {
					suffix string
					taken  int
				}{{"/dry-run", http.StatusOK}, {"", http.StatusCreated}} {
					want := write.taken
					if row.refusal != "" {
						want = http.StatusConflict
					}
					path := "/api/" + version + "/issues/" + owner + "/results" + write.suffix
					for _, login := range []string{"bob", brokerTestPerson} {
						response := dispatchRequest(t, rig.handler, http.MethodPost, path, resultBody("k1", "pass", headCommit, map[string]any{"role": ""}), login)
						if response.Code != want || responseCode(t, response) != row.refusal || strings.Contains(response.Body.String(), recorder) {
							t.Fatalf("POST %s as %s = %d %s, want %d %s without %s", path, login, response.Code, response.Body, want, row.refusal, recorder)
						}
					}
				}
			}
		})
	}
}

func TestLegionCIRunLeavesTheAgentResultInCharge(t *testing.T) {
	t.Parallel()
	for _, repo := range []string{"cybermonklabs/legion", "acme/widgets"} {
		t.Run(repo, func(t *testing.T) {
			t.Parallel()
			testCIRunLeavesTheAgentResultInCharge(t, repo)
		})
	}
}

func testCIRunLeavesTheAgentResultInCharge(t *testing.T, repo string) {
	t.Helper()
	owner, name, _ := strings.Cut(repo, "/")
	f := &listenerBridgeFixture{repository: repo}
	options := resultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		legacyBridgeRun(headCommit, completedRun(23, "ci", "success")))
	options.ciRecords = f
	options.stagedCI = true
	handler, database, deps, served := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "CIROLLUP", repo, "Record the check's own result when the whole-suite job ran")
	writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="ci"`))
	holdRole(t, handler, issue.Key, "tester", "ses-ci-rollup-tester")
	run := cistore.Check{Name: "ci", CheckRunID: 23, Status: "completed", Conclusion: "success",
		AppID: contracts.GithubActionsAppID, SuiteID: "100", ObservedAt: ciRunCompletedAt}
	stateFor := func(run cistore.Check) cistore.State {
		return cistore.State{Owner: owner, Repo: name, Number: "70", SHA: headCommit, RunsWhole: true,
			Checks: map[string]cistore.Check{run.Name: run}, SuiteFacts: bridgeSuiteFacts()}
	}
	post := func() *httptest.ResponseRecorder {
		body := resultBody("fixture", "pass", headCommit, map[string]any{
			"actor": map[string]string{"kind": "session", "id": "ses-ci-rollup-tester"},
		})
		delete(body, "role")
		return bearerRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results", body)
	}
	settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, ciRecords: f, stagedCI: true}
	assertStanding := func(want string, pr mergewindow.PullRequest) {
		t.Helper()
		check := checkOf(t, readResults(t, handler, issue.Key), "fixture")
		if check.PassStands.Answer != want {
			t.Errorf("results: standing=%+v, want %q", check.PassStands, want)
		}
		if want == model.PassStandsYes && (len(check.Results) != 1 || check.Results[0].Role != "tester" || check.Results[0].CommitSHA != headCommit) {
			t.Errorf("results: %+v, want the tester's result at %s", check.Results, headCommit)
		}
		computed, err := settler.compute(t.Context(), issue.Key)
		if err != nil || len(computed.heads) != 1 || len(computed.heads[0].states) != 1 {
			t.Fatalf("settler: %+v, err=%v", computed, err)
		}
		if got := computed.heads[0].states[0].state; got != want {
			t.Errorf("settler: got %q, want %q", got, want)
		}
		body, err := readBridgeGateChecks(t, served, repo, pr)
		if err != nil || len(body.Checks) != 1 {
			t.Fatalf("gate: %+v, err=%v", body, err)
		}
		if got := body.Checks[0].PassStands.Answer; got != want {
			t.Errorf("gate: got %q, want %q", got, want)
		}
	}
	state := stateFor(run)
	f.set(state, true, nil)
	if response := post(); response.Code != http.StatusConflict {
		t.Fatalf("record before listener settlement: %d %s", response.Code, response.Body.String())
	}
	state.SettledHash = state.Hash()
	f.set(state, true, nil)
	success := gatePullRequest(issue.Key, headCommit, 70)
	success.SuccessfulChecks = append(success.SuccessfulChecks, "ci")
	success.PassedChecks = append(success.PassedChecks, "ci")
	assertStanding(model.PassStandsNo, success)
	if response := post(); response.Code != http.StatusCreated {
		t.Fatalf("record while the whole-suite job has a verified successful run: %d %s", response.Code, response.Body.String())
	}
	assertStanding(model.PassStandsYes, success)
	run.CheckRunID++
	run.Conclusion = "failure"
	state = stateFor(run)
	state.SettledHash = state.Hash()
	f.set(state, true, nil)
	failed := gatePullRequest(issue.Key, headCommit, 70)
	failed.FailedChecks = []string{"ci"}
	assertStanding(model.PassStandsYes, failed)
}

func bridgeSuiteFacts() map[string]cistore.SuiteFacts {
	return map[string]cistore.SuiteFacts{
		"100": {
			Path: ".github/workflows/ci.yaml", Event: "pull_request", RunID: "100",
			Attempts: []cistore.Attempt{{Number: 1, StartedAt: ciSuiteStartedAt}},
		},
	}
}

func settledBridgeFixture(conclusion string) cistore.State {
	state := cistore.State{Owner: "acme", Repo: "widgets", Number: "70", SHA: headCommit, RunsWhole: true}
	if conclusion != "" {
		state.Checks = map[string]cistore.Check{"runme": {
			Name: "runme", AppID: contracts.GithubActionsAppID, SuiteID: "100", CheckRunID: 23, Status: "completed", Conclusion: conclusion,
			StartedAt: ciRunStartedAt, CompletedAt: ciRunCompletedAt, ObservedAt: ciRunCompletedAt,
		}}
		state.SuiteFacts = bridgeSuiteFacts()
	}
	state.SettledHash = state.Hash()
	return state
}

func TestSkippedCIStillReadsSkippedBeforeAnyFallbackIsRecorded(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	f := &listenerBridgeFixture{}
	f.set(settledBridgeFixture("skipped"), true, nil)
	options := resultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		legacyBridgeRun(headCommit, withFields(completedRun(23, "runme", "skipped"), map[string]any{
			"check_suite": map[string]any{"id": 100}, "started_at": ciRunStartedAt,
		})))
	options.ciRecords = f
	options.stagedCI = true
	handler, database, deps, _ := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "CISKIP", repo, "An ordinary check still has a skipped CI verdict")
	writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
	check := checkOf(t, readResults(t, handler, issue.Key), "fixture")
	if check.CI == nil || check.CI.Case != "skipped" {
		t.Errorf("result reader's CI: %+v; want skipped", check.CI)
	}
	settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, ciRecords: f, stagedCI: true}
	computed, err := settler.compute(t.Context(), issue.Key)
	if err != nil || len(computed.heads) != 1 || len(computed.heads[0].states) != 1 {
		t.Fatalf("settler: %+v, err=%v", computed, err)
	}
	if got := computed.heads[0].states[0].ciCase; got != "skipped" {
		t.Errorf("settler classified the job %q; result reader says skipped", got)
	}
}

func TestReadOnlyResultsReportAFailureWithoutStoringSupersession(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			const repo = "acme/widgets"
			listener := &listenerBridgeFixture{}
			listener.set(settledBridgeFixture(""), true, nil)
			handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{ciRecords: listener, stagedCI: true})
			issue := issueInRepository(t, handler, "CIRO", repo, "Read-only access must not supersede a stored result")
			writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			response := recordResult(t, handler, issue.Key, resultBody("fixture", "pass", headCommit, map[string]any{"role": "tester"}))
			if response.Code != http.StatusCreated {
				t.Fatalf("record agent result: %d %s", response.Code, response.Body.String())
			}
			resultID := decodeBody[recordedResult](t, response).Result.ID
			token := mintPersonalToken(t, handler, "alice", "reader", []string{model.ScopeRead, model.ScopePerson}).Token
			pool := database.Pool
			if _, err := pool.Exec(t.Context(), `delete from check_states_owed where issue_key = $1`, issue.Key); err != nil {
				t.Fatal(err)
			}
			stored := func(want int16, wantRun int64, wantOwed bool) {
				t.Helper()
				var marked int16
				var run int64
				var owed bool
				if err := pool.QueryRow(t.Context(), `select ci_superseded, ci_superseding_run_id,
					exists(select 1 from check_states_owed where issue_key = $2)
					from check_results where id = $1::uuid`, resultID, issue.Key).Scan(&marked, &run, &owed); err != nil || marked != want || run != wantRun || owed != wantOwed {
					t.Errorf("stored supersession=%d, run=%d, owed=%t, err=%v; want %d, %d, %t", marked, run, owed, err, want, wantRun, wantOwed)
				}
			}
			stored(0, 0, false)
			listener.set(settledBridgeFixture("failure"), true, nil)
			path := "/api/v1/issues/" + issue.Key + "/results"
			if version == "v2" {
				path = "/api/v2/issues/" + issue.Key + "/checks"
			}
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, brokerRequest(t, http.MethodGet, path, nil, "Bearer "+token, ""))
			if out.Code != http.StatusOK {
				t.Fatalf("read-only %s: %d %s", version, out.Code, out.Body.String())
			}
			var ci *model.CheckCI
			var answer string
			if version == "v1" {
				check := checkOf(t, decodeBody[issueResults](t, out), "fixture")
				ci, answer = check.CI, check.PassStands.Answer
			} else {
				body := decodeBody[issueChecksV2](t, out)
				if len(body.Items) != 1 || body.Items[0].BlockID != "fixture" {
					t.Fatalf("read-only checks: %+v", body.Items)
				}
				ci, answer = body.Items[0].CI, body.Items[0].PassStands.Answer
			}
			if ci == nil || ci.State != model.CIStateFail || answer != model.PassStandsNo {
				t.Errorf("read-only check: %+v, standing=%q; want the live CI failure", ci, answer)
			}
			stored(0, 0, false)
			writerCheck := checkOf(t, readResults(t, handler, issue.Key), "fixture")
			if writerCheck.CI == nil || writerCheck.CI.State != model.CIStateFail || writerCheck.PassStands.Answer != model.PassStandsNo {
				t.Errorf("writer GET did not show the live CI failure: %+v", writerCheck)
			}
			stored(0, 0, false)
			pr := gatePullRequest(issue.Key, headCommit, 70)
			pr.FailedChecks = []string{"runme"}
			body, err := readBridgeGateChecks(t, served, repo, pr)
			if err != nil || len(body.Checks) != 1 || body.Checks[0].PassStands.Answer != model.PassStandsNo {
				t.Fatalf("the gate did not show the live CI failure: %+v, err=%v", body.Checks, err)
			}
			stored(0, 0, false)

			settler := checkStatesSettler{pool: pool, docs: deps.Docs, heads: deps.Attributor, ciRecords: listener, stagedCI: true}
			computed, err := settler.compute(t.Context(), issue.Key)
			if err != nil || len(computed.heads) != 1 || len(computed.heads[0].states) != 1 ||
				computed.heads[0].states[0].ciCase != ciCaseFailure {
				t.Fatalf("trusted settler did not see the CI failure: %+v, err=%v", computed, err)
			}
			stored(int16(ciSupersededFailure), 23, true)
		})
	}
}

func TestSparseRetainedCIAtAMergedHeadReadsUnreadAfterEviction(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, conclusion string
		mark             bool
	}{
		{"failure_sparse_only", "failure", false},
		{"success_sparse_only", "success", false},
		{"failure_with_marker", "failure", true},
		{"success_with_marker", "success", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const repo = "acme/widgets"
			f := &listenerBridgeFixture{}
			f.set(settledBridgeFixture(""), true, nil)
			handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{ciRecords: f, stagedCI: true})
			issue := issueInRepository(t, handler, "CIMERGE", repo, "Judge a final merged head after CI retention expires")
			writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			if response := recordResult(t, handler, issue.Key, resultBody("fixture", "pass", headCommit, map[string]any{"role": "tester"})); response.Code != http.StatusCreated {
				t.Fatalf("record at an absent job: %d %s", response.Code, response.Body.String())
			}
			if row.mark {
				f.set(settledBridgeFixture(row.conclusion), true, nil)
				settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, ciRecords: f, stagedCI: true}
				if _, err := settler.compute(t.Context(), issue.Key); err != nil {
					t.Fatal(err)
				}
			}
			writeHead(t, database, repo, 70, headCommit, "merged", issue.Key)
			if err := delivery.RecordMergedHeadCI(t.Context(), database.Pool, repo, 70, headCommit, settledBridgeFixture("failure"), "settlement"); err != nil {
				t.Fatal(err)
			}
			if row.conclusion == "success" {
				rerun := settledBridgeFixture("success")
				run := rerun.Checks["runme"]
				run.CheckRunID++
				rerun.Checks["runme"] = run
				if err := delivery.RecordMergedHeadCI(t.Context(), database.Pool, repo, 70, headCommit, rerun, "settlement"); err != nil {
					t.Fatal(err)
				}
			}
			if _, held, err := delivery.MergedHeadCI(t.Context(), database.Pool, repo, headCommit); err != nil || !held {
				t.Fatalf("the fixture did not retain the final-head runs: held=%t err=%v", held, err)
			}
			f.set(cistore.State{}, false, nil)
			check := checkOf(t, readResults(t, handler, issue.Key), "fixture")
			if check.CI == nil || check.CI.State != model.CIStateUnread || check.PassStands.Answer != model.PassStandsUnknown {
				t.Errorf("after expiry at the merged head: CI=%+v, standing=%+v; sparse %s history must prove no verdict", check.CI, check.PassStands, row.conclusion)
			}
		})
	}
}

func TestFallbackReadsEveryPullRequestSharingTheCommit(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	f := &listenerBridgeFixture{}
	absent70 := settledBridgeFixture("")
	absent70.Checks = map[string]cistore.Check{"other": {
		Name: "other", AppID: contracts.GithubActionsAppID, SuiteID: "100", CheckRunID: 2,
		Status: "completed", Conclusion: "failure", StartedAt: ciRunStartedAt, CompletedAt: ciRunCompletedAt,
	}}
	absent70.SuiteFacts = bridgeSuiteFacts()
	absent70.SettledHash = absent70.Hash()
	absent71 := settledBridgeFixture("")
	absent71.Number = "71"
	absent71.SettledHash = absent71.Hash()
	f.set(absent70, true, nil)
	f.setNumber("71", absent71)
	options := resultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		legacyBridgeRun(headCommit, withFields(completedRun(2, "other", "failure"), map[string]any{
			"check_suite": map[string]any{"id": 100}, "started_at": ciRunStartedAt,
		})))
	options.ciRecords = f
	options.stagedCI = true
	handler, database, deps, served := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "CISHARE", repo, "Read every pull request that held the commit")
	writeHeadOf(t, database, repo, 70, issue.Key, prEventOf("opened", headCommit, 0))
	writeHeadOf(t, database, repo, 71, issue.Key, prEventOf("opened", headCommit, 0))
	writeHeadOf(t, database, repo, 71, issue.Key, pushOf(headCommit, newHeadCommit, 1))
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`)+
			ciCheckBlock("ci-failed", `negative_control="Make the other fail." ci_check="other"`))
	if response := recordResult(t, handler, issue.Key, resultBody("fixture", "pass", headCommit, map[string]any{"role": "tester"})); response.Code != http.StatusCreated {
		t.Fatalf("record with both pull requests verified absent: %d %s", response.Code, response.Body.String())
	}
	before := checkOf(t, readResultsAt(t, handler, issue.Key, headCommit), "fixture")
	if before.CI != nil || before.PassStands.Answer != model.PassStandsYes {
		t.Fatalf("both verified absent records did not count the fallback at H: CI=%+v standing=%+v", before.CI, before.PassStands)
	}
	body, err := readBridgeGateChecks(t, served, repo, gatePullRequest(issue.Key, headCommit, 70))
	if err != nil || len(body.Checks) != 2 || body.Checks[0].PassStands.Answer != model.PassStandsYes {
		t.Fatalf("gate did not count the verified absent fallback: %+v, err=%v", body.Checks, err)
	}
	settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, ciRecords: f, stagedCI: true}
	computed, err := settler.compute(t.Context(), issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, head := range computed.heads {
		if head.head == headCommit {
			found = true
			if head.states[0].state != model.PassStandsYes {
				t.Fatalf("settler did not count the verified absent fallback: %+v", head.states[0])
			}
		}
	}
	if !found {
		t.Fatal("settler did not judge the shared commit H")
	}
	failed71 := settledBridgeFixture("failure")
	failed71.Number = "71"
	failed71.SettledHash = failed71.Hash()
	f.setNumber("71", failed71)
	check := checkOf(t, readResultsAt(t, handler, issue.Key, headCommit), "fixture")
	if check.CI == nil || check.CI.State != model.CIStateFail || check.PassStands.Answer != model.PassStandsNo {
		t.Errorf("results read ignored former-head pull request #71's failure: CI=%+v standing=%+v", check.CI, check.PassStands)
	}
	gate, err := readBridgeGateChecks(t, served, repo, gatePullRequest(issue.Key, headCommit, 70))
	if err != nil || len(gate.Checks) != 2 || gate.Checks[0].CI == nil || gate.Checks[0].CI.State != model.CIStateFail || gate.Checks[0].PassStands.Answer != model.PassStandsNo {
		t.Errorf("gate ignored former-head pull request #71's failure: %+v, err=%v", gate.Checks, err)
	}
	computed, err = settler.compute(t.Context(), issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	found = false
	for _, head := range computed.heads {
		if head.head == headCommit {
			found = true
			if head.states[0].state != model.PassStandsNo || head.states[0].ciCase != ciCaseFailure {
				t.Errorf("settler ignored former-head pull request #71's failure: %+v", head.states[0])
			}
		}
	}
	if !found {
		t.Fatal("settler did not judge the shared commit H")
	}
	ambiguous := settledBridgeFixture("success")
	first := ambiguous.Checks["runme"]
	first.CheckRunID, first.SuiteID, first.Conclusion = 31, "200", "failure"
	second := first
	second.CheckRunID, second.Conclusion = 32, "success"
	ambiguous.Checks = nil
	ambiguous.Runs = map[string][]cistore.Check{"runme": {first, second}}
	ambiguous.SuiteFacts = map[string]cistore.SuiteFacts{"200": {
		Path: ".github/workflows/ci.yaml", Event: "pull_request", RunID: "200",
		Attempts: []cistore.Attempt{{Number: 2, StartedAt: ciSuiteStartedAt}},
	}}
	ambiguous.SettledHash = ambiguous.Hash()
	missingSuite := settledBridgeFixture("success")
	missingSuite.Number = "71"
	run := missingSuite.Checks["runme"]
	run.SuiteID = "300"
	missingSuite.Checks["runme"] = run
	missingSuite.SuiteFacts = nil
	missingSuite.SettledHash = missingSuite.Hash()
	unsettledMissingSuite := missingSuite
	unsettledMissingSuite.SettledHash = ""
	for _, row := range []struct {
		name, fact string
		err        error
		current    cistore.State
		former     cistore.State
		missing    []any
		ambiguous  bool
	}{
		{name: "overflow", fact: "record overflowed", err: &cistore.OverflowError{}},
		{name: "missing", fact: "no record"},
		{name: "unsettled", fact: "settlement not verified"},
		{name: "current ambiguity and former overflow", fact: "record overflowed", current: ambiguous, err: &cistore.OverflowError{}},
		{name: "former-only attempts unrecorded", fact: "earlier attempts not recorded", former: ambiguous, ambiguous: true},
		{name: "former-only suite facts missing", fact: "suite facts missing", former: missingSuite, missing: []any{float64(300)}},
		{name: "former-only suite facts missing and unsettled", fact: "settlement not verified", former: unsettledMissingSuite, missing: []any{float64(300)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f.mu.Lock()
			f.state = absent70
			if row.current.SHA != "" {
				f.state = row.current
			}
			f.gapNumber, f.gap = "71", row.err
			switch {
			case row.name == "unsettled":
				f.gapNumber = ""
				unsettled := absent71
				unsettled.SettledHash = ""
				f.byNumber["71"] = unsettled
			case row.former.SHA != "":
				f.gapNumber = ""
				f.byNumber["71"] = row.former
			}
			f.mu.Unlock()
			logs := &logtest.Buffer{}
			gateDeps := served.deps
			gateDeps.Logger = slog.New(slog.NewJSONHandler(logs, nil))
			got, err := NewGateReader(gateDeps, nil).ResultsAt(t.Context(), issue.Key, headCommit, repo, "main", 70)
			if err != nil || !got.Read || !slices.Contains(got.Failing, "fixture") ||
				slices.Contains(got.RecordUndecided, "fixture") == row.ambiguous {
				t.Fatalf("former-only %s gap: %+v (%v); want read, failing fixture and record_undecided=%t", row.name, got, err, !row.ambiguous)
			}
			var diagnostics []map[string]any
			for _, logged := range logtest.JSONLines(t, logs.String()) {
				if logged["msg"] == "dispatch: merge gate: the listener's CI record cannot decide a check" && logged["check_run"] == "runme" {
					diagnostics = append(diagnostics, logged)
				}
			}
			if len(diagnostics) != 1 {
				t.Fatalf("former-only gap diagnostic must occur once: %v", diagnostics)
			}
			line := diagnostics[0]
			pulls, _ := line["pull_requests"].([]any)
			missing, _ := line["missing_suites"].([]any)
			if line["level"] != "INFO" || line["head"] != headCommit || line["repo"] != repo || line["fact"] != row.fact ||
				!slices.Equal(pulls, []any{float64(70), float64(71)}) || !slices.Equal(missing, row.missing) {
				t.Errorf("former-only gap diagnostic has the wrong final provenance: %v; want PRs [70,71], fact %q, missing %v", line, row.fact, row.missing)
			}
		})
	}
	f.mu.Lock()
	f.gapNumber, f.gap = "", nil
	f.state = absent70
	f.mu.Unlock()
	f.mu.Lock()
	f.errNumber = "71"
	f.mu.Unlock()
	check = checkOf(t, readResultsAt(t, handler, issue.Key, headCommit), "ci-failed")
	if check.CI == nil || check.CI.State != model.CIStateFail || check.PassStands.Answer != model.PassStandsNo {
		t.Errorf("a former pull request's read error discarded the ordinary current-head decision: CI=%+v standing=%+v", check.CI, check.PassStands)
	}
	gate, err = readBridgeGateChecks(t, served, repo, gatePullRequest(issue.Key, headCommit, 70))
	if err != nil || len(gate.Checks) != 2 || gate.Checks[1].CI == nil || gate.Checks[1].CI.State != model.CIStateFail ||
		gate.Checks[1].PassStands.Answer != model.PassStandsNo {
		t.Errorf("a former pull request's read error discarded the ordinary gate decision: %+v, err=%v", gate.Checks, err)
	}
	if err != nil || len(gate.Checks) != 2 || gate.Checks[0].CI == nil || gate.Checks[0].CI.State != model.CIStateUnread ||
		gate.Checks[0].CI.Case != ciCaseReadFailed || gate.Checks[0].PassStands.Answer != model.PassStandsUnknown {
		t.Errorf("a former pull request's read error did not fail the fallback read: %+v, err=%v", gate.Checks, err)
	}
}

func TestLegacyListedRunSupersedesAnAbsentJobResult(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for _, row := range []struct {
		name, job, mapped, app, workflow, event string
		want                                    string
	}{
		{name: "counted failure", job: "runme", want: model.CIStateFail},
		{name: "wrong App", job: "runme", app: "57789", want: model.CIStateUnread},
		{name: "mapped wrong App", job: "old", mapped: "runme", app: "57789", want: model.CIStateUnread},
		{name: "excluded workflow", job: "runme", workflow: ".github/workflows/other.yaml", want: model.CIStateUnread},
		{name: "mapped excluded workflow", job: "old", mapped: "runme", workflow: ".github/workflows/other.yaml", want: model.CIStateUnread},
		{name: "excluded event", job: "runme", event: "workflow_dispatch", want: model.CIStateUnread},
		{name: "mapped excluded event", job: "old", mapped: "runme", event: "workflow_dispatch", want: model.CIStateUnread},
		{name: "whole-suite ci", job: "ci"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := &listenerBridgeFixture{}
			record := settledBridgeFixture("")
			record.Checks = map[string]cistore.Check{"other": {
				Name: "other", AppID: contracts.GithubActionsAppID, SuiteID: "100", CheckRunID: 2,
				Status: "completed", Conclusion: "success", StartedAt: ciRunStartedAt, CompletedAt: ciRunCompletedAt,
			}}
			record.SuiteFacts = bridgeSuiteFacts()
			facts := record.SuiteFacts["100"]
			if row.workflow != "" {
				facts.Path = row.workflow
			}
			if row.event != "" {
				facts.Event = row.event
			}
			record.SuiteFacts["100"] = facts
			record.SettledHash = record.Hash()
			f.set(record, true, nil)
			run := func(id int64, name, conclusion string) map[string]any {
				return withFields(completedRun(id, name, conclusion), map[string]any{
					"check_suite": map[string]any{"id": 100}, "started_at": ciRunStartedAt,
				})
			}
			listedName := row.job
			if row.mapped != "" {
				listedName = row.mapped
			}
			conclusion := "success"
			if row.want == model.CIStateFail {
				conclusion = "failure"
			}
			listed := run(3, listedName, conclusion)
			if row.app != "" {
				listed["app"] = map[string]any{"id": 57789, "slug": ciCodeQLAppSlug}
			}
			options, github := resultsGitHubCountedOptions(t, map[string]bool{repo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" },
				legacyBridgeRun(headCommit, run(2, "other", "success"), listed))
			options.ciRecords, options.stagedCI = f, true
			handler, database, deps, served := newRegisteredTestServer(t, options)
			workflows := map[string]string{}
			if row.workflow != "" {
				workflows[listedName] = ciWorkflowPath
			}
			mapping := map[string][]string{}
			if row.mapped != "" {
				mapping[row.job] = []string{row.mapped}
			}
			storeCIChecksMapWith(t, database, repo, ciMapCommit, nil, nil, mapping, workflows)
			issue := issueInRepository(t, handler, "CILIST", repo, "Preserve the listed evidence at a fallback head")
			writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="`+row.job+`"`)+
					ciCheckBlock("ordinary", `negative_control="Make the other fail." ci_check="other"`))
			if response := recordResult(t, handler, issue.Key, resultBody("fixture", "pass", headCommit, map[string]any{"role": "tester"})); response.Code != http.StatusCreated {
				t.Fatalf("record against the verified listener absence: %d %s", response.Code, response.Body.String())
			}
			readResults(t, handler, issue.Key)
			before := len(github.Requests())
			answer := readResults(t, handler, issue.Key)
			check := checkOf(t, answer, "fixture")
			switch row.want {
			case model.CIStateFail:
				if check.CI == nil || check.CI.State != model.CIStateFail || check.CI.Result != "ci-run:3" || check.PassStands.Answer != model.PassStandsNo {
					t.Errorf("the already-listed failure lost to the stale absent record: CI=%+v standing=%+v", check.CI, check.PassStands)
				}
			case model.CIStateUnread:
				if check.CI == nil || check.CI.State != model.CIStateUnread || check.CI.Result != "" || check.PassStands.Answer != model.PassStandsUnknown {
					t.Errorf("the listing's absence veto lost to the stale bucket: CI=%+v standing=%+v", check.CI, check.PassStands)
				}
			default:
				if check.CI != nil || check.PassStands.Answer != model.PassStandsYes {
					t.Errorf("the whole-suite listing displaced the verified fallback: CI=%+v standing=%+v", check.CI, check.PassStands)
				}
				settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, ciRecords: f, stagedCI: true}
				computed, err := settler.compute(t.Context(), issue.Key)
				if err != nil || len(computed.heads) != 1 || computed.heads[0].states[0].state != model.PassStandsYes {
					t.Errorf("whole-suite fallback at settlement: %+v (%v)", computed, err)
				}
				gate, err := NewGateReader(served.deps, nil).ResultsAt(t.Context(), issue.Key, headCommit, repo, "main", 70)
				if err != nil || !gate.Read || len(gate.Failing) != 0 {
					t.Errorf("whole-suite fallback at real gate: %+v (%v)", gate, err)
				}
			}
			ordinary := checkOf(t, answer, "ordinary")
			if row.event == "" && (ordinary.CI == nil || ordinary.CI.State != model.CIStatePass || ordinary.PassStands.Answer != model.PassStandsYes) {
				t.Errorf("the other listed job did not keep its pass: CI=%+v standing=%+v", ordinary.CI, ordinary.PassStands)
			}
			listings := 0
			for _, request := range github.Requests()[before:] {
				if request.Method == http.MethodGet && strings.HasSuffix(request.Path, "/commits/"+headCommit+"/check-runs") {
					listings++
				}
			}
			if listings != 1 {
				t.Errorf("both checks listed their shared head %d times, want one", listings)
			}
			if asked := ciReadWholeSHA(t, database, repo, 70); asked != "" {
				t.Errorf("a run in an already-known suite asked for a whole read of %s", asked)
			}
		})
	}
}
