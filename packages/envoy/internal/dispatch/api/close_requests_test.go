package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

var closeRequestPaths = []struct {
	name         string
	statusChange bool
}{{"patch", false}, {"status_change", true}}

func closeRequestClose(t *testing.T, handler http.Handler, issue string, statusChange bool) *httptest.ResponseRecorder {
	t.Helper()
	if statusChange {
		return dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(issue), map[string]any{"status": "done"}, "alice")
	}
	return closeCheckPatch(t, handler, issue, "done")
}

func closeRequestDiverged(string, string) (int, string) {
	return http.StatusOK, "diverged"
}

func closeRequestStaleOnce(t *testing.T, served *server, database *store.Store, issue string, number int) *atomic.Int64 {
	t.Helper()
	var confirmations atomic.Int64
	served.closeConfirming = func(context.Context, string) func() {
		if confirmations.Add(1) != 1 {
			return nil
		}
		seedExec(t, database, "another writer moves the merge time while the close confirms its read", `
			update pull_request_heads set merged_at = merged_at + interval '1 second' where repo = $1 and number = $2
		`, closeCheckRepo, number)
		return func() {
			seedExec(t, database, "the merge time moves back", `
				update pull_request_heads set merged_at = merged_at - interval '1 second' where repo = $1 and number = $2
			`, closeCheckRepo, number)
		}
	}
	return &confirmations
}

func closeRequestLiveReads(served *server) *atomic.Int64 {
	var reads atomic.Int64
	served.resultsPrefetched = func() { reads.Add(1) }
	return &reads
}

func closeRequestGets(counter *githubtest.Counter, path string) int {
	gets := 0
	for _, request := range counter.Requests() {
		if request.Method == http.MethodGet && request.Path == path {
			gets++
		}
	}
	return gets
}

// A close request reads the check runs of each head from GitHub once: the checks of two CI jobs
// select their runs from that one read, and the read the request takes again after a stale
// confirmation fetches no head again.
func TestACloseRequestReadsTheCheckRunsOfEachHeadOnce(t *testing.T) {
	t.Parallel()
	const (
		headX = "4c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c"
		headZ = "4c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c"
	)
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			runs := newCheckRunsFake()
			runs.record = newListenerCIRig(t)
			handler, database, served := closeCheckRunsServed(t, runs.serve, runs.record)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Two CI jobs at two open heads").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckKept)+"\n"+
				ciCheckBlock("k2", `negative_control="`+ciCheckNegativeControl+`" ci_check="lint"`))
			merged := closeCheckStoredMerge(t, database, issue)
			writeHead(t, database, closeCheckRepo, 13, headX, "open", issue)
			writeHead(t, database, closeCheckRepo, 14, headZ, "open", issue)
			runs.set(merged, completedRun(20, ciCheckRun, "success"), completedRun(21, "lint", "success"))
			runs.set(headX, completedRun(22, ciCheckRun, "success"), completedRun(23, "lint", "success"))
			runs.set(headZ, completedRun(24, ciCheckRun, "success"), completedRun(25, "lint", "success"))
			runs.deliver(t, 13, headX)
			runs.deliver(t, 14, headZ)
			for _, check := range readResults(t, handler, issue).Checks {
				if check.PassStands.Answer != model.PassStandsYes {
					t.Fatalf("before the close %s stands %+v, want yes", check.BlockID, check.PassStands)
				}
			}
			heads := []string{merged, headX, headZ}
			before := map[string]int{}
			for _, head := range heads {
				before[head] = runs.reads(head)
			}
			confirmations := closeRequestStaleOnce(t, served, database, issue, 12)
			reads := closeRequestLiveReads(served)

			requireTaken(t, "the close on the "+path.name, closeRequestClose(t, handler, issue, path.statusChange), http.StatusOK)
			if got := reads.Load(); got < 2 || confirmations.Load() < 2 {
				t.Fatalf("the close read %d times and confirmed %d times, want a read again after the stale confirmation", got, confirmations.Load())
			}
			fetched := 0
			for _, head := range heads {
				got := runs.reads(head) - before[head]
				fetched += got
				if got > 1 {
					t.Errorf("the close fetched the check runs of %s at %s %d times in one request, want once", closeCheckRepo, head, got)
				}
			}
			if fetched == 0 {
				t.Errorf("the close fetched no check runs, want each head it reads once")
			}
		})
	}
}

// A read a close request takes again asks GitHub for no comparison of two commits the request
// already compared, even where storing that answer failed.
func TestARereadOfACloseComparesNoCommitsTheRequestCompared(t *testing.T) {
	t.Parallel()
	const (
		head   = "4d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d"
		merge  = "4d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d"
		passed = "4d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d"
	)
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			options, counter := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main",
				func(base, compared string) (int, string) {
					if base == passed && compared == merge {
						return http.StatusOK, "behind"
					}
					return http.StatusOK, "diverged"
				})
			handler, database, _, served := newRegisteredTestServer(t, options)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "An after-merge pass held by the merge").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary+` when="after_merge"`))
			writeKnownMergeOnBase(t, database, closeCheckRepo, 12, head, issue, "main", merge)
			writeBranchAnswer(t, database, closeCheckRepo, "main", passed, true)
			closeCheckResult(t, handler, issue, "k1", "pass", passed)
			closeCheckRefuseWrites(t, database, "commit_holds", "true")
			if stands := checkOf(t, readResults(t, handler, issue), "k1").PassStands; stands.Answer != model.PassStandsYes {
				t.Fatalf("before the close k1 stands %+v, want yes", stands)
			}
			compare := "/repos/" + closeCheckRepo + "/compare/" + passed + "..." + merge
			before := closeRequestGets(counter, compare)
			confirmations := closeRequestStaleOnce(t, served, database, issue, 12)
			reads := closeRequestLiveReads(served)

			requireTaken(t, "the close on the "+path.name, closeRequestClose(t, handler, issue, path.statusChange), http.StatusOK)
			if got := reads.Load(); got < 2 || confirmations.Load() < 2 {
				t.Fatalf("the close read %d times and confirmed %d times, want a read again after the stale confirmation", got, confirmations.Load())
			}
			if got := closeRequestGets(counter, compare) - before; got != 1 {
				t.Errorf("the close compared %s with %s %d times in one request, want once", passed, merge, got)
			}
		})
	}
}

// A read a close request takes again asks GitHub for the pull requests of no commit the request
// already asked about, even where storing that answer failed.
func TestARereadOfACloseAsksForNoCommitsPullRequestsTheRequestAsked(t *testing.T) {
	t.Parallel()
	const oldPass = "4f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f"
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			handler, database, served, fake := readThroughGitHub(t, closeCheckRepo)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "An answer the close cannot store").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
			other := createOutcomeIssue(t, handler, "CLOSE", "Another issue the answer credits")
			merged := closeCheckStoredMerge(t, database, issue)
			closeCheckResult(t, handler, issue, "k1", "pass", merged)
			writeHead(t, database, closeCheckRepo, 91, headCommit, "open", issue)
			seedExec(t, database, "allow the fetched pull request answer to overlay the stored head", `
				update pull_request_heads set event_at = null where repo = $1 and number = 91
			`, closeCheckRepo)
			closeCheckResult(t, handler, issue, "k1", "fail", headCommit)
			closeCheckResult(t, handler, issue, "k1", "pass", oldPass)
			fake.answers(func(repo, sha string) string {
				if sha != oldPass {
					return "[]"
				}
				return openPullAt(91, other)(repo, headCommit)
			})
			forgetCommitPullReads(t, served)
			refuseHeadWrites(t, database, 91)
			if stands := checkOf(t, readResults(t, handler, issue), "k1").PassStands; stands.Answer != model.PassStandsYes {
				t.Fatalf("before the close k1 stands %+v, want yes", stands)
			}
			forgetCommitPullReads(t, served)
			before := fake.asks(closeCheckRepo)
			reads := closeRequestLiveReads(served)

			answer := closeRequestClose(t, handler, issue, path.statusChange)
			if got := reads.Load(); got < 2 {
				t.Fatalf("the close read %d times (answer %d %s), want a read again after a stale confirmation", got, answer.Code, answer.Body.String())
			}
			if got := fake.asks(closeCheckRepo) - before; got != 1 {
				t.Errorf("the close asked GitHub for the pull requests of %s's commits %d times in one request, want once", closeCheckRepo, got)
			}
		})
	}
}

// A read a close request takes again refreshes from GitHub no merged pull request the request
// already refreshed: it reads the pull request from storage as it stands.
func TestARereadOfACloseRefreshesNoMergedPullRequestTheRequestRefreshed(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			pulls := &mergedOrderPulls{pulls: map[string]map[string]any{}}
			options, counter := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeRequestDiverged,
				gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}", handler: pulls.serve},
				gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", handler: func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprint(w, `[]`)
				}})
			handler, database, _, served := newRegisteredTestServer(t, options)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Two merges whose times only GitHub holds").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
			pulls.set(70, mergedPull(issue, 70, mergedOrderF70, mergedOrderM70, mergedOrderT2))
			pulls.set(71, mergedPull(issue, 71, mergedOrderF71, mergedOrderM71, mergedOrderT1))
			writeMergeWithNoTime(t, database, 70, mergedOrderF70, issue)
			writeMergeWithNoTime(t, database, 71, mergedOrderF71, issue)
			closeCheckResult(t, handler, issue, "k1", "pass", mergedOrderF70)
			paths := []string{"/repos/" + closeCheckRepo + "/pulls/70", "/repos/" + closeCheckRepo + "/pulls/71"}
			before := map[string]int{}
			for _, pull := range paths {
				before[pull] = closeRequestGets(counter, pull)
			}
			var confirmations atomic.Int64
			served.closeConfirming = func(context.Context, string) func() {
				if confirmations.Add(1) == 1 {
					seedExec(t, database, "another writer stores both merges without their times again", `
						update pull_request_heads set merged_at = null, attribution_rule = $2 where repo = $1 and number in (70, 71)
					`, closeCheckRepo, delivery.AttributionRuleVersion-1)
				}
				return nil
			}
			reads := closeRequestLiveReads(served)

			answer := closeRequestClose(t, handler, issue, path.statusChange)
			if got := reads.Load(); got < 2 {
				t.Fatalf("the close read %d times (answer %d %s), want a read again after the stale confirmation", got, answer.Code, answer.Body.String())
			}
			for _, pull := range paths {
				if got := closeRequestGets(counter, pull) - before[pull]; got != 1 {
					t.Errorf("the close asked GitHub for %s %d times in one request, want once", pull, got)
				}
			}
		})
	}
}

// A close whose pre-run reads CI at a head only its stored view names asks the listener for the
// whole read of that head where the head's check runs list a suite the record holds no run of,
// and stores that request before it answers, as it stores the live read's.
func TestACloseStoresTheWholeReadRequestOfAHeadOnlyItsStoredViewNames(t *testing.T) {
	t.Parallel()
	const (
		headY = "4e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e"
		headX = "4e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e"
	)
	merged := fmt.Sprintf("%040d", 12)
	runs := newCheckRunsFake()
	runs.record = newListenerCIRig(t)
	runs.set(merged, completedRun(20, ciCheckRun, "success"))
	runs.set(headX, completedRun(21, ciCheckRun, "success"))
	runs.set(headY, completedRun(22, ciCheckRun, "success"))
	var armed atomic.Bool
	var issue string
	options, _ := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeRequestDiverged,
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", handler: runs.serve},
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", handler: func(w http.ResponseWriter, r *http.Request) {
			if armed.Load() && r.PathValue("sha") == headX {
				fmt.Fprint(w, openPullAt(13, issue)(closeCheckRepo, headX))
				return
			}
			fmt.Fprint(w, `[]`)
		}},
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", handler: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `[]`)
		}})
	options.stagedCI, options.ciRecords = true, runs.record.reader
	handler, database, _, served := newRegisteredTestServer(t, options)
	issue = issueInRepository(t, handler, "CLOSE", closeCheckRepo, "The stored view reads CI at a head the live read did not").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k0", ciCheckOrdinary)+"\n"+ciCheckBlock("k1", ciCheckKept))
	closeCheckStoredMerge(t, database, issue)
	writeHead(t, database, closeCheckRepo, 13, headY, "open", issue)
	seedExec(t, database, "the read may lay its answer on the open pull request", `
		update pull_request_heads set event_at = null where repo = $1 and number = 13
	`, closeCheckRepo)
	for _, commit := range []string{merged, headY, headX} {
		closeCheckResult(t, handler, issue, "k0", "pass", commit)
	}
	runs.deliver(t, 13, headX)
	foldListenerCIWorkflowRun(t, runs.record, closeCheckRepo, 13, headY, ciWorkflowRun{
		suite: 22, path: ciWorkflowPath, event: "pull_request", runID: 22, attempt: 1, startedAt: ciSuiteStartedAt,
	})
	armed.Store(true)
	finish := closeCheckArmOverlay(t, handler, database, served, false, issue, closeCheckRepo, headX, 13)
	defer finish()
	for _, check := range readResults(t, handler, issue).Checks {
		if check.PassStands.Answer != model.PassStandsYes {
			t.Fatalf("before the close %s stands %+v, want yes", check.BlockID, check.PassStands)
		}
	}
	if asked := ciReadWholeSHA(t, database, closeCheckRepo, 13); asked != "" {
		t.Fatalf("before the close %s#13 asks a whole read at %q, want none", closeCheckRepo, asked)
	}
	readsAtY := runs.reads(headY)

	answer := closeCheckPatch(t, handler, issue, "done")
	requireTaken(t, "the close", answer, http.StatusOK)
	if got := runs.reads(headY) - readsAtY; got != 1 {
		t.Errorf("the close fetched the check runs at %s %d times, want once, by the pre-run", headY, got)
	}
	if asked := ciReadWholeSHA(t, database, closeCheckRepo, 13); asked != headY {
		t.Errorf("after the close %s#13 asks a whole read at %q, want %s, the head only the stored view names", closeCheckRepo, asked, headY)
	}
}

// The stored run answers the CI of every check of a head in one read, as the live read does: a
// check whose agent result says its job is absent reads the jobs GitHub lists at the head because
// another check's job is listed there, so the close takes what the live read decided.
func TestTheStoredRunAnswersTheCIOfEveryCheckOfAHeadTogether(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			records := &listenerBridgeFixture{}
			settled := settledBridgeFixture("")
			settled.Checks = map[string]cistore.Check{"other": {
				Name: "other", AppID: contracts.GithubActionsAppID, SuiteID: "100", CheckRunID: 2,
				Status: "completed", Conclusion: "success", StartedAt: ciRunStartedAt, CompletedAt: ciRunCompletedAt,
			}}
			settled.SuiteFacts = bridgeSuiteFacts()
			settled.SettledHash = settled.Hash()
			records.set(settled, true, nil)
			run := func(id int64, name string) map[string]any {
				return withFields(completedRun(id, name, "success"), map[string]any{
					"check_suite": map[string]any{"id": 100}, "started_at": ciRunStartedAt,
				})
			}
			options, _ := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeRequestDiverged,
				legacyBridgeRun(headCommit, run(2, "other"), run(3, "runme")))
			options.ciRecords, options.stagedCI = records, true
			handler, database, _, _ := newRegisteredTestServer(t, options)
			storeCIChecksMapWith(t, database, closeCheckRepo, ciMapCommit, nil, nil, map[string][]string{}, map[string]string{})
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "An absent job's result beside a listed job").Key
			closeCheckStoredMerge(t, database, issue)
			writeHead(t, database, closeCheckRepo, 70, headCommit, "open", issue)
			closeCheckDocument(t, handler, issue,
				ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`)+"\n"+
					ciCheckBlock("ordinary", `negative_control="Make the other fail." ci_check="other"`))
			if response := recordResult(t, handler, issue, resultBody("fixture", "pass", headCommit, map[string]any{"role": "tester"})); response.Code != http.StatusCreated {
				t.Fatalf("record against the verified listener absence: %d %s", response.Code, response.Body.String())
			}
			unsettled := settled
			unsettled.SettledHash = ""
			records.set(unsettled, true, nil)
			for _, check := range readResults(t, handler, issue).Checks {
				if check.PassStands.Answer != model.PassStandsYes {
					t.Fatalf("before the close %s stands %+v (CI %+v), want yes", check.BlockID, check.PassStands, check.CI)
				}
			}

			requireTaken(t, "the close on the "+path.name, closeRequestClose(t, handler, issue, path.statusChange), http.StatusOK)
		})
	}
}
