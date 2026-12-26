package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type listenerBridgeFixture struct {
	mu         sync.Mutex
	state      cistore.State
	held       bool
	err        error
	repository string
	commit     string
	beforeRead func(context.Context)
}

func (f *listenerBridgeFixture) set(state cistore.State, held bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state, f.held, f.err = state, held, err
}

func (f *listenerBridgeFixture) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	commit := f.commit
	if commit == "" {
		commit = headCommit
	}
	if owner == "acme" && repo == "gadgets" && number == "71" && sha == commit {
		return cistore.State{Checks: map[string]cistore.Check{"runme": {
			Name: "runme", CheckRunID: 4, Status: "in_progress", AppID: contracts.GithubActionsAppID,
		}}}, true, nil
	}
	repository := f.repository
	if repository == "" {
		repository = "acme/widgets"
	}
	if owner+"/"+repo != repository || number != "70" || sha != commit {
		return cistore.State{}, false, nil
	}
	if f.beforeRead != nil {
		f.beforeRead(ctx)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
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
			body, _, readErr = served.readIssueChecks(ctx, issue, head, &ciGate{}, nil, nil)
			return mergebot.IssueResults{Read: true}, readErr
		},
	}}
	snapshot := mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", RequiredChecks: []string{mergebot.CIOKCheck}}
	if take, unread := view.WouldTake(t.Context(), snapshot, pr); !called {
		t.Fatalf("merge window did not read the issue checks: would take=%t, unread=%q", take, unread)
	}
	return body, readErr
}

func legacyBridgeRun(sha string, run map[string]any) gitHubRoute {
	return gitHubRoute{
		pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs",
		handler: func(w http.ResponseWriter, r *http.Request) {
			runs := []map[string]any{}
			if r.PathValue("sha") == sha {
				runs = append(runs, run)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"check_runs": runs, "total_count": len(runs)})
		},
	}
}

func TestDispatchTakesAResultOnlyAfterTheListenerSettlesAnAbsentJob(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	headCommit := runBridgeCheckoutTests(t)
	f := &listenerBridgeFixture{commit: headCommit}
	options := resultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		legacyBridgeRun(headCommit, completedRun(1, "other", "failure")))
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
		name  string
		state cistore.State
		held  bool
		err   error
	}{
		{"no record", cistore.State{}, false, nil},
		{"read failure", cistore.State{}, false, errors.New("listener read interrupted")},
		{"overflow", cistore.State{}, false, &cistore.OverflowError{}},
		{"not settled", record(nil, false), true, nil},
		{"another raw key not settled", cistore.State{HeadRecords: []cistore.State{record(nil, true), record(nil, false)}}, true, nil},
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
	settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, legacyCI: f, stagedCI: true}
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
	pr.FailedChecks = []string{"other", "runme"}
	if _, _, got := read(); got != model.PassStandsNo {
		t.Errorf("a same-head failed check in the merge snapshot must beat the tester's pass: %s", got)
	}
	pr.FailedChecks = []string{"other"}
	pr.RunningChecks = []string{"runme"}
	if _, _, got := read(); got == model.PassStandsYes {
		t.Errorf("a same-head running check in the merge snapshot must not count the tester's pass: %s", got)
	}
	pr.StatusContexts = []string{"runme"}
	pr.CheckRuns = []mergewindow.CheckRun{{Name: "runme"}}
	if _, _, got := read(); got == model.PassStandsYes {
		t.Errorf("a same-named status hid the running check in the merge snapshot: %s", got)
	}
	pr.RunningChecks = nil
	pr.FailedChecks = []string{"other", "runme"}
	pr.CheckRuns = []mergewindow.CheckRun{{Name: "runme", Conclusion: "failure", Failed: true}}
	if _, _, got := read(); got != model.PassStandsNo {
		t.Errorf("a same-named status hid the failed check in the merge snapshot: %s", got)
	}
	pr.CheckRuns = nil
	if _, _, got := read(); got != model.PassStandsYes {
		t.Errorf("a failed commit status without the job displaced the tester's pass: %s", got)
	}
	pr.StatusContexts = nil
	pr.FailedChecks = []string{"other"}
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
	writeHeadOf(t, database, repo, 70, issue.Key, pushOf(headCommit, newHeadCommit, 1))
	f.set(record(nil, true), true, nil)
	if response := post(); response.Code != http.StatusCreated {
		t.Errorf("verified former head refused the tester's result: %d", response.Code)
	}
	named, _, err := served.readIssueChecks(t.Context(), issue.Key, headCommit, nil, nil, nil)
	if err != nil || len(named.Checks) != 2 || named.Checks[0].PassStands.Answer != model.PassStandsYes {
		t.Errorf("current listener proof at the named former head: %+v, err=%v", named, err)
	}
	f.set(cistore.State{}, false, nil)
	named, _, err = served.readIssueChecks(t.Context(), issue.Key, headCommit, nil, nil, nil)
	if err != nil || len(named.Checks) != 2 || named.Checks[0].PassStands.Answer != model.PassStandsYes {
		t.Errorf("expiry alone must not erase proof at a previously verified former head: %+v, err=%v", named, err)
	}
}

func TestVerifiedCIAbsenceRecordsWithoutARolloutSetting(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	f := &listenerBridgeFixture{}
	state := cistore.State{Owner: "acme", Repo: "widgets", Number: "70", SHA: headCommit}
	state.SettledHash = state.Hash()
	f.set(state, true, nil)
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{ciRecords: f, stagedCI: true})
	issue := issueInRepository(t, handler, "CIREADY", repo, "Record a result once the listener verifies job absence")
	writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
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
		{"readers", "failure", model.PassStandsNo, model.PassStandsNo, "tester"},
		{"settler", "failure", model.PassStandsNo, model.PassStandsNo, "tester"},
		{"dry_run", "failure", "", model.PassStandsYes, "tester"},
		{"settler", "success", model.PassStandsYes, model.PassStandsYes, "tester"},
		{"rerun", "success", model.PassStandsYes, model.PassStandsNo, "tester"},
		{"rerun", "failure", model.PassStandsNo, model.PassStandsYes, "tester"},
		{"readers", "neutral", model.PassStandsNo, model.PassStandsUnknown, "tester"},
		{"readers", "cancelled", model.PassStandsNo, model.PassStandsUnknown, "tester"},
		{"none", "", model.PassStandsYes, model.PassStandsYes, "tester"},
		{"implementer", "", model.PassStandsNo, model.PassStandsNo, "implementer"},
		{"reviewer", "", model.PassStandsYes, model.PassStandsYes, "reviewer"},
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
			settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, legacyCI: f, stagedCI: true}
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
				body, _, err := served.readIssueChecks(t.Context(), issue.Key, headCommit, nil, nil, nil)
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
	settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, legacyCI: f, stagedCI: true}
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
		AppID: contracts.GithubActionsAppID, ObservedAt: ciRunCompletedAt}
	stateFor := func(run cistore.Check) cistore.State {
		return cistore.State{Owner: owner, Repo: name, Number: "70", SHA: headCommit,
			Checks: map[string]cistore.Check{run.Name: run}}
	}
	post := func() *httptest.ResponseRecorder {
		body := resultBody("fixture", "pass", headCommit, map[string]any{
			"actor": map[string]string{"kind": "session", "id": "ses-ci-rollup-tester"},
		})
		delete(body, "role")
		return bearerRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results", body)
	}
	settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, legacyCI: f, stagedCI: true}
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

func openCIRecords(t *testing.T) (context.Context, nats.KeyValue, *cistore.Reader, *cistore.Writer) {
	t.Helper()
	_, uri := testnats.Start(t)
	conn := bustest.Fixture(testnats.Connect(t, uri))
	t.Cleanup(conn.Close)
	ctx := testnats.Context(t)
	store, err := cistore.Open(ctx, conn, logging.New("listener"), cistore.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.StopWatch)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	bucket, err := js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := cistore.OpenReader(conn, js)
	if err != nil {
		t.Fatal(err)
	}
	requests := cistore.NewVerifyWatch(logging.New("writer"))
	t.Cleanup(func() { requests.End(testnats.Context(t)) })
	writer, err := cistore.OpenWriter(conn, js, logging.New("writer"), requests)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, bucket, reader, writer
}

func TestLegacyVerifiedSnapshotRemainsReadableWithoutRunCensus(t *testing.T) {
	t.Parallel()
	const snapshot = `{
		"owner":"acme","repo":"widgets","number":"70","sha":"0123456789abcdef0123456789abcdef01234567",
		"checks":{
			"build":{"name":"build","check_run_id":11,"app_id":"15368","url":"https://github.com/acme/widgets/runs/11","status":"completed","conclusion":"success","observed_at":"2026-11-17T06:00:00Z"},
			"go-tests":{"name":"go-tests","check_run_id":300,"app_id":"15368","url":"https://github.com/acme/widgets/runs/300","status":"completed","conclusion":"skipped","observed_at":"2026-11-17T06:02:00Z"},
			"lint":{"name":"lint","check_run_id":12,"url":"https://github.com/acme/widgets/runs/12","status":"in_progress","observed_at":"2026-11-17T06:01:00Z"}
		},
		"suites":{"900":{"id":"900","app_id":"15368","status":"completed","conclusion":"failure","observed_at":"2026-11-17T06:00:00Z"}},
		"statuses":{"ci/x":{"context":"ci/x","state":"failure","created_at":"2026-11-17T06:00:00Z"}},
		"generation":3,"settled_hash":"cad568f917434a8b622f4ceb0d1717189c656f10a9d5fc42bec834e394b6a625"
	}`
	ctx, bucket, reader, writer := openCIRecords(t)
	for _, raw := range []string{snapshot, strings.Replace(snapshot, `"generation":3`, `"runs_whole":false,"generation":3`, 1)} {
		var state cistore.State
		if err := json.Unmarshal([]byte(raw), &state); err != nil {
			t.Fatal(err)
		}
		key := cistore.Key(state.Owner, state.Repo, state.Number, state.SHA)
		if _, err := bucket.Put(key, []byte(raw)); err != nil {
			t.Fatal(err)
		}
		head := checkStateHead{repo: "acme/widgets", sha: state.SHA, pullRequests: []checkStatePullRequest{{number: 70}}}
		assertLegacy := func() {
			t.Helper()
			read := readHeadCIRecords(ctx, reader, head)
			if read.err != nil || !read.settled || read.problem != "" {
				t.Fatalf("frozen legacy verified snapshot lost its standing: %+v", read)
			}
			build := read.job("build", false)
			skipped := read.job("go-tests", false)
			absent := read.job("not-listed", false)
			if build.problem != "" || build.run == nil || build.run.id != 11 || build.run.conclusion != "success" ||
				skipped.problem != "" || skipped.run != nil || absent.problem != "" || absent.run != nil {
				t.Fatalf("legacy decisions changed: build %+v, skipped %+v, absent %+v", build, skipped, absent)
			}
		}
		assertLegacy()
		if state.RunsWhole {
			t.Fatal("the frozen record unexpectedly has a complete census")
		}
		identity := contracts.CIHead{Owner: state.Owner, Repo: state.Repo, Number: state.Number, SHA: state.SHA}
		if changed, err := writer.RecordHeadRuns(ctx, identity, cistore.HeadListing{}); err != nil || !changed {
			t.Fatalf("recover frozen legacy census: changed=%t err=%v", changed, err)
		}
		recovered, held, err := reader.Head(ctx, state.Owner, state.Repo, state.Number, state.SHA)
		if err != nil || !held || !recovered.RunsWhole || recovered.Generation <= state.Generation || recovered.SettledEmitted ||
			recovered.SettledHash != state.SettledHash || recovered.Hash() != state.SettledHash || recovered.LastEventAt <= state.LastEventAt {
			t.Fatalf("completeness-only recovery invalidated frozen verification or failed to rearm: before %+v after %+v held=%t err=%v", state, recovered, held, err)
		}
		assertLegacy()
		before, err := bucket.Get(key)
		if err != nil {
			t.Fatal(err)
		}
		if changed, err := writer.RecordHeadRuns(ctx, identity, cistore.HeadListing{}); err != nil || changed {
			t.Fatalf("unchanged recovered listing: changed=%t err=%v", changed, err)
		}
		after, err := bucket.Get(key)
		if err != nil {
			t.Fatal(err)
		}
		if before.Revision() != after.Revision() {
			t.Fatalf("unchanged recovered evidence was written again: before %d after %d", before.Revision(), after.Revision())
		}
		run := recovered.Checks["build"]
		run.Conclusion = "failure"
		recovered.Checks["build"] = run
		changedRaw, err := json.Marshal(recovered)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bucket.Put(key, changedRaw); err != nil {
			t.Fatal(err)
		}
		changed := readHeadCIRecords(ctx, reader, head)
		if changed.settled || changed.job("build", false).problem == "" {
			t.Fatal("an outcome change retained the earlier verified settlement")
		}
	}
}

func TestAnEarlierBuildsVerifiedSettlementStandsBesideAHiddenRun(t *testing.T) {
	t.Parallel()
	const record = `{
		"owner":"acme","repo":"widgets","number":"70","sha":"0123456789abcdef0123456789abcdef01234567","runs_whole":true,"webhook":true,
		"checks":{"test":{"name":"test","check_run_id":102,"app_id":"15368","suite_id":"502","status":"completed","conclusion":"success","started_at":"2026-12-18T22:00:00Z"}},
		"runs":{"test":[{"name":"test","check_run_id":101,"app_id":"15368","suite_id":"501","status":"completed","conclusion":"failure","started_at":"2026-12-18T21:00:00Z"}]},
		"suites":{"501":{"id":"501","app_id":"15368","status":"completed","conclusion":"failure"},"502":{"id":"502","app_id":"15368","status":"completed","conclusion":"success"}},
		"generation":3,"settled_emitted":true,"settled_hash":"a677e1c5d245c118c7f2838c0c682792d5088f4e1700933ce8d8863c3dd75d1f"
	}`
	ctx, bucket, reader, writer := openCIRecords(t)
	var state cistore.State
	if err := json.Unmarshal([]byte(record), &state); err != nil {
		t.Fatal(err)
	}
	if state.Hash() == state.SettledHash {
		t.Fatal("the record hashes as the earlier build hashed it, so the read below does not depend on the earlier snapshot")
	}
	if _, err := bucket.Put(cistore.Key(state.Owner, state.Repo, state.Number, state.SHA), []byte(record)); err != nil {
		t.Fatal(err)
	}
	head := checkStateHead{repo: "acme/widgets", sha: state.SHA, pullRequests: []checkStatePullRequest{{number: 70}}}
	read := readHeadCIRecords(ctx, reader, head)
	if job := read.job("test", false); read.err != nil || !read.settled || read.problem != "" || job.problem != "" || job.run == nil || job.run.id != 102 {
		t.Fatalf("the settlement the earlier build verified lost its standing: %+v", read)
	}
	identity := contracts.CIHead{Owner: state.Owner, Repo: state.Repo, Number: state.Number, SHA: state.SHA}
	if changed, err := writer.RecordHeadRuns(ctx, identity, cistore.HeadListing{Runs: []contracts.CIObservation{{
		Owner: state.Owner, Repo: state.Repo, Number: state.Number, SHA: state.SHA, CheckName: "test", CheckRunID: 102, AppID: "15368", SuiteID: "502",
		Status: "completed", Conclusion: "failure", StartedAt: "2026-12-18T22:00:00Z", ObservedAt: "2026-12-18T22:10:00Z",
	}}}); err != nil || !changed {
		t.Fatalf("record run 102's new conclusion: changed=%t err=%v", changed, err)
	}
	if read := readHeadCIRecords(ctx, reader, head); read.settled || read.job("test", false).problem == "" {
		t.Fatalf("a changed name-level result kept the earlier verification: %+v", read)
	}
}

func TestSkippedCIStillReadsSkippedBeforeAnyFallbackIsRecorded(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	f := &listenerBridgeFixture{}
	f.set(settledBridgeFixture("skipped"), true, nil)
	options := resultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		legacyBridgeRun(headCommit, completedRun(23, "runme", "skipped")))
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
	settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, legacyCI: f, stagedCI: true}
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

			settler := checkStatesSettler{pool: pool, docs: deps.Docs, heads: deps.Attributor, legacyCI: listener, stagedCI: true}
			computed, err := settler.compute(t.Context(), issue.Key)
			if err != nil || len(computed.heads) != 1 || len(computed.heads[0].states) != 1 ||
				computed.heads[0].states[0].ciCase != ciCaseFailure {
				t.Fatalf("trusted settler did not see the CI failure: %+v, err=%v", computed, err)
			}
			stored(int16(ciSupersededFailure), 23, true)
		})
	}
}

func TestRetainedCIAtAMergedHeadDecidesAnEarlierFallbackAfterEviction(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ conclusion, state, answer string }{
		{"failure", model.CIStateFail, model.PassStandsNo},
		{"success", model.CIStatePass, model.PassStandsYes},
	} {
		t.Run(row.conclusion, func(t *testing.T) {
			t.Parallel()
			const repo = "acme/widgets"
			f := &listenerBridgeFixture{}
			f.set(settledBridgeFixture(""), true, nil)
			handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{ciRecords: f, stagedCI: true})
			issue := issueInRepository(t, handler, "CIMERGE", repo, "Judge a final merged head after CI retention expires")
			writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			if response := recordResult(t, handler, issue.Key, resultBody("fixture", "pass", headCommit, map[string]any{"role": "tester"})); response.Code != http.StatusCreated {
				t.Fatalf("record at an absent job: %d %s", response.Code, response.Body.String())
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
			if check.CI == nil || check.CI.State != row.state || check.PassStands.Answer != row.answer {
				t.Errorf("after expiry at the merged head: CI=%+v, standing=%+v; want %s from the retained run", check.CI, check.PassStands, row.conclusion)
			}
		})
	}
}

func runBridgeCheckoutTests(t *testing.T) string {
	t.Helper()
	checkout, git := resultGitFixture(t)
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(checkout, path), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("test-fixture.sh", `test "$(sh program.sh version)" = "1.0"`+"\n")
	write("test-ci-failed.sh", `test "$(sh program.sh readiness)" = "ready"`+"\n")
	program := func(version, readiness string) string {
		t.Helper()
		write("program.sh", "case \"$1\" in\nversion) echo "+version+";;\nreadiness) echo "+readiness+";;\n*) exit 2;;\nesac\n")
		git("add", "program.sh", "test-fixture.sh", "test-ci-failed.sh")
		git("commit", "-qm", "Fixture "+version+" "+readiness)
		return git("rev-parse", "HEAD")
	}
	check := func(commit string, want int) {
		t.Helper()
		for _, path := range []string{"test-fixture.sh", "test-ci-failed.sh"} {
			cmd := exec.CommandContext(t.Context(), "sh", path)
			cmd.Dir = checkout
			code := 0
			if err := cmd.Run(); err != nil {
				status, ok := err.(*exec.ExitError)
				if !ok {
					t.Fatalf("run %s on %s: %v", path, commit, err)
				}
				code = status.ExitCode()
			}
			if code != want {
				t.Fatalf("%s on %s exited %d, want %d", path, commit, code, want)
			}
			t.Logf("%s on %s exited %d", path, commit, code)
		}
	}
	healthy := program("1.0", "ready")
	broken := program("0.0", "not-ready")
	check(broken, 1)
	git("checkout", "-q", "--detach", healthy)
	check(healthy, 0)
	return healthy
}
