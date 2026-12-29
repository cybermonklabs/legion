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
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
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

// A read a close request takes again asks GitHub for no comparison of a commit with a branch the
// request already made, even where storing that answer failed: the read again and the pre-run's
// fill take the request's comparison, and the stored decision answers the branch from it, as the
// read does, so the close is taken after a stale window with one comparison in the request.
func TestARereadOfACloseComparesNoCommitWithABranchTheRequestCompared(t *testing.T) {
	t.Parallel()
	const (
		merge      = "4a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
		descendant = "4a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a"
	)
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			options, counter := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main",
				func(base, compared string) (int, string) {
					if base == "main" && compared == descendant || base == descendant && compared == merge {
						return http.StatusOK, "behind"
					}
					return http.StatusOK, "diverged"
				})
			handler, database, _, served := newRegisteredTestServer(t, options)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "An after-merge pass whose branch answer storage refuses").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k9", `when="after_merge"`))
			writeKnownMergeOnBase(t, database, closeCheckRepo, 12, merge, issue, "main", merge)
			recordAfterMerge(t, handler, issue, "k9", "tester", "pass", descendant)
			seedExec(t, database, "forget the branch answer the record learned", `
				delete from branch_commits where repo = $1 and branch = 'main' and sha = $2
			`, closeCheckRepo, descendant)
			closeCheckRefuseWrites(t, database, "branch_commits", "new.sha = '"+descendant+"'")
			if stands := checkOf(t, readResults(t, handler, issue), "k9").PassStands; stands.Answer != model.PassStandsYes {
				t.Fatalf("before the close k9 stands %+v, want yes", stands)
			}
			compare := "/repos/" + closeCheckRepo + "/compare/main..." + descendant
			before := closeRequestGets(counter, compare)
			confirmations := closeRequestStaleOnce(t, served, database, issue, 12)
			reads := closeRequestLiveReads(served)

			requireTaken(t, "the close on the "+path.name, closeRequestClose(t, handler, issue, path.statusChange), http.StatusOK)
			if got := reads.Load(); got < 2 || confirmations.Load() < 2 {
				t.Errorf("the close read %d times and confirmed %d times, want a read again after the stale confirmation", got, confirmations.Load())
			}
			if got := closeRequestGets(counter, compare) - before; got != 1 {
				t.Errorf("the close compared %s with main %d times in one request, want once", descendant, got)
			}
		})
	}
}

// A close request asks GitHub for the pull requests of a commit once, whichever spelling of its
// repository a closing issue's result names: the two issues of a status change whose results
// name one commit of acme/tools as Acme/Tools and as acme/tools read it once, though storing
// the answer fails and so releases each read's claim.
func TestACloseRequestAsksForACommitsPullRequestsOnceAcrossSpellingsOfItsRepository(t *testing.T) {
	t.Parallel()
	const shared = "4c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c"
	spellings := []string{"Acme/Tools", "acme/tools"}
	handler, database, served, fake := readThroughGitHub(t, closeCheckRepo, spellings[0], spellings[1])
	parent := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A group close whose results spell one repository two ways").Key
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "CLOSE", "title": "The child the group close closes first", "parent": parent}, "alice")
	requireTaken(t, "create the child", created, http.StatusCreated)
	child := decodeBody[model.Issue](t, created).Key
	other := createOutcomeIssue(t, handler, "CLOSE", "Another issue the pull request credits")
	members, checks := []string{parent, child}, []string{"k1", "k2"}
	for index, issue := range members {
		number := 12 + index
		writePullRequestHeads(t, database, pullRequestHead{repo: closeCheckRepo, number: number, state: "merged", issue: issue, mergedAt: &mergedHeadsAt})
		closeCheckDocument(t, handler, issue, ciCheckBlock(checks[index], ciCheckOrdinary+` ci_repo="`+closeCheckRepo+`"`))
		closeCheckResult(t, handler, issue, checks[index], "pass", fmt.Sprintf("%040d", number))
		closeCheckResult(t, handler, issue, checks[index], "pass", shared)
		seedExec(t, database, "the result at the shared commit names the repository in its own spelling", `
			update check_results set commit_repo = $1 where issue_key = $2 and commit_sha = $3
		`, spellings[index], issue, shared)
	}
	fake.answers(func(repo, sha string) string {
		if sha != shared {
			return "[]"
		}
		return openPullAt(91, other)(repo, sha)
	})
	refuseHeadWrites(t, database, 91)
	forgetCommitPullReads(t, served)
	for index, issue := range members {
		if stands := checkOf(t, readResults(t, handler, issue), checks[index]).PassStands; stands.Answer != model.PassStandsYes {
			t.Fatalf("before the close %s's %s stands %+v, want yes", issue, checks[index], stands)
		}
	}
	forgetCommitPullReads(t, served)
	asks := func() int { return fake.asks(spellings[0]) + fake.asks(spellings[1]) }
	before := asks()

	answer := dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(parent),
		map[string]any{"status": "done", "include_children": true}, "alice")
	requireTaken(t, "the group close", answer, http.StatusOK)
	if got := asks() - before; got != 1 {
		t.Errorf("the close asked GitHub for the pull requests of %s %d times across %v, want once", shared, got, spellings)
	}
	if got := countRows(t, database, `select count(*) from pull_request_heads where number = 91`); got != 0 {
		t.Errorf("storage holds %d rows of #91, want none: the test refuses each store", got)
	}
}

// A group close whose results spell one repository two ways closes on a server that has read
// neither spelling before: the member that reads first asks GitHub for the repository's default
// branch in its own spelling, the other takes that answer for its spelling, and each confirmation
// finds the answer the process holds for the repository, whichever member read first.
func TestAColdGroupCloseWhoseResultsSpellOneRepositoryTwoWaysCloses(t *testing.T) {
	t.Parallel()
	const shared = "4c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c"
	for _, row := range []struct {
		name          string
		parent, child string
	}{
		{"the parent's result capitalizes it", "Acme/Tools", "acme/tools"},
		{"the child's result capitalizes it", "acme/tools", "Acme/Tools"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _, _ := readThroughGitHub(t, closeCheckRepo, row.parent, row.child)
			parent := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A cold group close whose results spell one repository two ways").Key
			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": "CLOSE", "title": "The child the group close closes with its parent", "parent": parent}, "alice")
			requireTaken(t, "create the child", created, http.StatusCreated)
			child := decodeBody[model.Issue](t, created).Key
			members, checks, spellings := []string{parent, child}, []string{"k1", "k2"}, []string{row.parent, row.child}
			for index, issue := range members {
				number := 12 + index
				writePullRequestHeads(t, database, pullRequestHead{repo: closeCheckRepo, number: number, state: "merged", issue: issue, mergedAt: &mergedHeadsAt})
				closeCheckDocument(t, handler, issue, ciCheckBlock(checks[index], ciCheckOrdinary+` ci_repo="`+closeCheckRepo+`"`))
				closeCheckResult(t, handler, issue, checks[index], "pass", fmt.Sprintf("%040d", number))
				closeCheckResult(t, handler, issue, checks[index], "pass", shared)
				seedExec(t, database, "the result at the shared commit names the repository in its own spelling", `
					update check_results set commit_repo = $1 where issue_key = $2 and commit_sha = $3
				`, spellings[index], issue, shared)
			}

			answer := dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(parent),
				map[string]any{"status": "done", "include_children": true}, "alice")
			requireTaken(t, "the group close", answer, http.StatusOK)
			for _, issue := range members {
				closeCheckStatus(t, database, issue, "done", true)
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

// A close asks again for the whole read of a head whose request the CI reconcile cleared after the
// close stored it: #13 is open at H, where GitHub lists a suite #13's record holds no run of, so
// the close's first read stores the request at H; the reconcile clears it while the close confirms
// a read that went stale, and the close's next read, whose record at H still lacks that suite,
// stores the request again.
func TestACloseAsksAgainForAWholeReadTheReconcileClearedBetweenItsReads(t *testing.T) {
	t.Parallel()
	const head = "4b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b"
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			runs := newCheckRunsFake()
			runs.record = newListenerCIRig(t)
			handler, database, served := closeCheckRunsServed(t, runs.serve, runs.record)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "An open head whose record lacks a suite GitHub lists").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckKept))
			merged := closeCheckStoredMerge(t, database, issue)
			writeHead(t, database, closeCheckRepo, 13, head, "open", issue)
			runs.set(merged, completedRun(20, ciCheckRun, "success"))
			runs.deliver(t, 12, merged)
			runs.set(head, completedRun(21, ciCheckRun, "success"), completedRun(22, ciCheckRun, "success"))
			deliverListenerCIRuns(t, runs.record, closeCheckRepo, 13, head, []map[string]any{completedRun(21, ciCheckRun, "success")})
			confirmations := closeRequestStaleOnce(t, served, database, issue, 12)
			stale := served.closeConfirming
			var storedFirst string
			served.closeConfirming = func(ctx context.Context, key string) func() {
				if confirmations.Load() == 0 {
					storedFirst = ciReadWholeSHA(t, database, closeCheckRepo, 13)
					if err := delivery.ClearCIWholeRead(t.Context(), database.Pool, closeCheckRepo, 13, head); err != nil {
						t.Fatalf("the reconcile clears #13's request for a whole read: %v", err)
					}
				}
				return stale(ctx, key)
			}
			reads := closeRequestLiveReads(served)

			answer := closeRequestClose(t, handler, issue, path.statusChange)
			if got := reads.Load(); got < 2 || confirmations.Load() < 2 {
				t.Fatalf("the close read %d times and confirmed %d times (answer %d %s), want a read again after the stale confirmation",
					got, confirmations.Load(), answer.Code, answer.Body.String())
			}
			if storedFirst != head {
				t.Fatalf("when the close first confirmed, %s#13 asked a whole read at %q, want %s, which the close's first read stored", closeCheckRepo, storedFirst, head)
			}
			if asked := ciReadWholeSHA(t, database, closeCheckRepo, 13); asked != head {
				t.Errorf("after the close %s#13 asks a whole read at %q, want %s, which the close's read after the reconcile's clear asked for again", closeCheckRepo, asked, head)
			}
		})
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

type closeRequestEvidence struct {
	read     cievents.Reader
	replaced atomic.Pointer[[2]string]
}

func (e *closeRequestEvidence) Read(ctx context.Context, repo, sha string) (cievents.Head, error) {
	if replaced := e.replaced.Load(); replaced != nil && sha == replaced[0] {
		sha = replaced[1]
	}
	return e.read.Read(ctx, repo, sha)
}

// A close request reads the CI evidence storage holds again on each attempt, as a read of its own
// does: where Dispatch's CI record passes go-test at the merged head when the close first reads
// it, and holds a complete failure there once a stale confirmation sends the close to read again,
// that read sees the failure and the close refuses.
func TestACloseRequestReadsStoredCIEvidenceAgainOnEachAttempt(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			options, _ := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeRequestDiverged)
			options.ciRecord = newCIRecordRig(t)
			handler, database, _, served := newRegisteredTestServer(t, options)
			evidence := &closeRequestEvidence{read: served.deps.ciEvidence()}
			served.deps.CIEvidence = evidence
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "CI evidence that fails before the close reads again").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckKept))
			merged := closeCheckStoredMerge(t, database, issue)
			failed := ciRecordSHA(99)
			deliverCIRuns(t, options.ciRecord, closeCheckRepo, merged, []map[string]any{completedRun(20, ciCheckRun, "success")})
			deliverCIRuns(t, options.ciRecord, closeCheckRepo, failed, []map[string]any{completedRun(21, ciCheckRun, "failure")})
			if stands := checkOf(t, readResults(t, handler, issue), "k1").PassStands; stands.Answer != model.PassStandsYes {
				t.Fatalf("before the close k1 stands %+v, want yes", stands)
			}
			confirmations := closeRequestStaleOnce(t, served, database, issue, 12)
			stale := served.closeConfirming
			served.closeConfirming = func(ctx context.Context, key string) func() {
				evidence.replaced.Store(&[2]string{merged, failed})
				return stale(ctx, key)
			}
			reads := closeRequestLiveReads(served)

			closeCheckRefusal(t, closeRequestClose(t, handler, issue, path.statusChange), http.StatusConflict, closeCheckNotPassing, "k1 (no, fail)")
			if got := reads.Load(); got < 2 || confirmations.Load() < 2 {
				t.Errorf("the close read %d times and confirmed %d times, want a read again after the stale confirmation", got, confirmations.Load())
			}
		})
	}
}

// A close request reads the listener's records again on each attempt and lists the check runs of
// each head once, whatever jobs its checks ask there: GitHub lists go-test's pass and go / race's
// failure at the merged head, and #12's record there holds no facts of go-test's suite when the
// close first reads it, so go-test passes k1. Before the read the close takes again after a stale
// confirmation, #12's record learns that the suite ran on workflow_dispatch, which no pull request
// counts, and the CI checks map names go / race in go-test's place: that read counts no go-test
// run, takes go / race's failure from the close's one listing of the head, and refuses.
func TestACloseRequestReadsListenerRecordsAgainAndListsEachHeadOnceAsItsJobsChange(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			runs := newCheckRunsFake()
			runs.record = newListenerCIRig(t)
			handler, database, served := closeCheckRunsServed(t, runs.serve, runs.record)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A head whose jobs and suite facts change between attempts").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckKept))
			merged := closeCheckStoredMerge(t, database, issue)
			listed := []map[string]any{completedRun(20, ciCheckRun, "success"), completedRun(21, ciMapRace, "failure")}
			runs.set(merged, listed...)
			recordListenerCIRuns(t, runs.record, closeCheckRepo, 12, merged, listed)
			if stands := checkOf(t, readResults(t, handler, issue), "k1").PassStands; stands.Answer != model.PassStandsYes {
				t.Fatalf("before the close k1 stands %+v, want yes from go-test's pass", stands)
			}
			before := runs.reads(merged)
			confirmations := closeRequestStaleOnce(t, served, database, issue, 12)
			stale := served.closeConfirming
			var changed atomic.Bool
			served.closeConfirming = func(ctx context.Context, key string) func() {
				if changed.CompareAndSwap(false, true) {
					foldListenerCIWorkflowRun(t, runs.record, closeCheckRepo, 12, merged, ciWorkflowRun{
						suite: 20, path: ciWorkflowPath, event: "workflow_dispatch", runID: 20, attempt: 1, startedAt: ciSuiteStartedAt,
					})
					storeCIChecksMap(t, database, closeCheckRepo, ciMapCommit, nil, nil, map[string][]string{ciCheckRun: {ciMapRace}})
				}
				return stale(ctx, key)
			}
			reads := closeRequestLiveReads(served)

			closeCheckRefusal(t, closeRequestClose(t, handler, issue, path.statusChange), http.StatusConflict, closeCheckNotPassing, "k1 (no, fail)")
			if got := reads.Load(); got < 2 || confirmations.Load() < 2 {
				t.Errorf("the close read %d times and confirmed %d times, want a read again after the stale confirmation", got, confirmations.Load())
			}
			if got := runs.reads(merged) - before; got != 1 {
				t.Errorf("the close listed the check runs of %s at %s %d times in one request, want once", closeCheckRepo, merged, got)
			}
		})
	}
}

type closeRequestDocs struct {
	docs.API
	read func(artifact string)
}

func (d closeRequestDocs) Text(ctx context.Context, artifact string) (string, error) {
	d.read(artifact)
	return d.API.Text(ctx, artifact)
}

// The stored run misses the listener record of a pull request at the check's head rather than
// select GitHub's runs there with no facts of their suites: #11 and #12 share the merged head H,
// where GitHub lists go-test's pass, and only #12's record holds the facts of its suite, a
// workflow_dispatch run no pull request counts. The close reads while #12 belongs to another issue,
// and #12 is back before the close confirms, so the stored run asks for #12's record, which the
// close never read. With that record missing, the close reads again, sees the run excluded, and
// refuses.
func TestTheStoredRunMissesAListenerRecordAtItsHead(t *testing.T) {
	t.Parallel()
	const head = "4a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			runs := newCheckRunsFake()
			runs.record = newListenerCIRig(t)
			handler, database, served := closeCheckRunsServed(t, runs.serve, runs.record)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Two merges at one head whose records differ").Key
			other := createOutcomeIssue(t, handler, "CLOSE", "The issue #12 belongs to while the close reads")
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckKept))
			writeHead(t, database, closeCheckRepo, 11, head, "merged", issue)
			writeHead(t, database, closeCheckRepo, 12, head, "merged", issue)
			runs.set(head, completedRun(20, ciCheckRun, "success"))
			foldListenerCIWorkflowRun(t, runs.record, closeCheckRepo, 12, head, ciWorkflowRun{
				suite: 20, path: ciWorkflowPath, event: "workflow_dispatch", runID: 20, attempt: 1, startedAt: ciSuiteStartedAt,
			})
			read := readResults(t, handler, issue)
			if stands := checkOf(t, read, "k1").PassStands; stands.Answer == model.PassStandsYes {
				t.Fatalf("before the close k1 stands %+v, want no pass from a workflow_dispatch run", stands)
			}
			move := func(to string) {
				seedExec(t, database, "credit #12 to "+to, `update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`,
					closeCheckRepo, 12, to)
			}
			var reads, confirmations atomic.Int64
			served.deps.Docs = closeRequestDocs{API: served.deps.Docs, read: func(artifact string) {
				if artifact == read.VerificationArtifactID && reads.Add(1) == 1 {
					move(other)
				}
			}}
			served.closeConfirming = func(context.Context, string) func() {
				if confirmations.Add(1) == 1 {
					move(issue)
				}
				return nil
			}

			closeCheckRefusal(t, closeRequestClose(t, handler, issue, path.statusChange), http.StatusConflict, closeCheckNotPassing, "k1 (no")
			if got := reads.Load(); got < 2 || confirmations.Load() < 2 {
				t.Errorf("the close read %d times and confirmed %d times, want a read again after the stored run missed #12's record", got, confirmations.Load())
			}
		})
	}
}

// The stored run misses the listing of a head it holds none of, where another check's job makes
// it list that head, though the listener's record there proves a check's job absent: the close
// fills the listing and decides again rather than confirm a decision that GitHub's listing, which
// may show the job, could change.
func TestTheStoredRunMissesTheListingOfAHeadItHoldsNoneOf(t *testing.T) {
	t.Parallel()
	options, _ := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeRequestDiverged)
	options.ciRecords, options.stagedCI = &listenerBridgeFixture{}, true
	_, _, _, served := newRegisteredTestServer(t, options)
	request := closeRequestOf(t.Context())
	request.records = map[ciRecordKey]ciRecordAnswer{
		{repo: closeCheckRepo, sha: headCommit, number: "70"}: {state: settledBridgeFixture(""), held: true},
	}
	source := served.ciSourceOf(served.deps.Store.Pool, request)
	source.stored = true
	repo, moved := closeCheckRepo, false
	absent := displaymodel.CheckBlock{IssueKey: "CLOSE-1", ArtifactID: "00000000-0000-4000-8000-0000000000a1", BlockID: "fixture",
		Results: []displaymodel.CheckResult{{ID: "absent", Verdict: "pass", CIAbsent: true, CommitRepo: &repo, CommitSHA: headCommit, CheckWordsMoved: &moved}}}
	ordinary := displaymodel.CheckBlock{IssueKey: "CLOSE-1", ArtifactID: "00000000-0000-4000-8000-0000000000a1", BlockID: "ordinary"}
	head := delivery.NewestHead{Repo: closeCheckRepo, Number: 70, HeadSHA: headCommit}
	proved := []provedCI{
		{check: &absent, name: "runme", heads: []delivery.NewestHead{head}},
		{check: &ordinary, name: "other", heads: []delivery.NewestHead{head}},
	}

	if _, err := served.answerCI(t.Context(), source, noCommitNamed, func(context.Context) ([]delivery.AttributedHead, error) {
		return []delivery.AttributedHead{{Repo: closeCheckRepo, Number: 70, HeadSHA: headCommit, Open: true}}, nil
	}, "CLOSE-1", proved, nil); err != nil {
		t.Fatalf("the stored run's CI: %v", err)
	}
	if !source.missed {
		t.Fatal("the stored run missed nothing, want the listing of the head it holds none of")
	}
}
