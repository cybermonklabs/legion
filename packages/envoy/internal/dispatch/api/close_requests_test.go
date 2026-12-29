package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

			closeCheckRefusal(t, closeRequestClose(t, handler, issue, path.statusChange), http.StatusServiceUnavailable, "ISSUE_CHECKS_CHANGED", "Retry the close")
			closeCheckStatus(t, database, issue, "triage", false)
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
		closeCheckDocument(t, handler, issue, ciCheckBlock(checks[index], ciCheckOrdinary))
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
				closeCheckDocument(t, handler, issue, ciCheckBlock(checks[index], ciCheckOrdinary))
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

type closeListenerReadMutation struct {
	records delivery.CIRecords
	after   func(repo, number, sha string)
}

func (m closeListenerReadMutation) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	state, held, err := m.records.Head(ctx, owner, repo, number, sha)
	m.after(owner+"/"+repo, number, sha)
	return state, held, err
}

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
	options, _ := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeRequestDiverged,
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", handler: runs.serve},
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", handler: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `[]`)
		}},
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", handler: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `[]`)
		}})
	options.stagedCI, options.ciRecords = true, runs.record.reader
	handler, database, _, served := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "The stored view reads CI at a head the live read did not").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k0", ciCheckOrdinary)+"\n"+ciCheckBlock("k1", ciCheckKept))
	closeCheckStoredMerge(t, database, issue)
	writeHead(t, database, closeCheckRepo, 13, headX, "open", issue)
	for _, commit := range []string{merged, headY, headX} {
		closeCheckResult(t, handler, issue, "k0", "pass", commit)
	}
	runs.deliver(t, 13, headX)
	foldListenerCIWorkflowRun(t, runs.record, closeCheckRepo, 13, headY, ciWorkflowRun{
		suite: 22, path: ciWorkflowPath, event: "pull_request", runID: 22, attempt: 1, startedAt: ciSuiteStartedAt,
	})
	for _, check := range readResults(t, handler, issue).Checks {
		if check.PassStands.Answer != model.PassStandsYes {
			t.Fatalf("before the close %s stands %+v, want yes", check.BlockID, check.PassStands)
		}
	}
	if asked := ciReadWholeSHA(t, database, closeCheckRepo, 13); asked != "" {
		t.Fatalf("before the close %s#13 asks a whole read at %q, want none", closeCheckRepo, asked)
	}
	readsAtY := runs.reads(headY)
	var moved sync.Once
	served.deps.CIRecords = closeListenerReadMutation{records: runs.record.reader, after: func(repo, number, sha string) {
		if repo == closeCheckRepo && number == "13" && sha == headX {
			moved.Do(func() {
				seedExec(t, database, "the head moves after the live CI read", `
					update pull_request_heads set head_sha = $2 where repo = $1 and number = 13
				`, closeCheckRepo, headY)
			})
		}
	}}
	var confirmations atomic.Int64
	served.closeConfirming = func(context.Context, string) func() {
		if confirmations.Add(1) == 1 {
			if got := runs.reads(headY) - readsAtY; got != 1 {
				t.Errorf("before the first confirmation the pre-run read %s %d times, want once", headY, got)
			}
			if asked := ciReadWholeSHA(t, database, closeCheckRepo, 13); asked != headY {
				t.Errorf("before the first confirmation the pre-run requested %q, want %s", asked, headY)
			}
		}
		return nil
	}

	answer := closeCheckPatch(t, handler, issue, "done")
	requireTaken(t, "the close", answer, http.StatusOK)
	if got := runs.reads(headY) - readsAtY; got != 1 {
		t.Errorf("the close fetched the check runs at %s %d times, want once, by the pre-run", headY, got)
	}
	if asked := ciReadWholeSHA(t, database, closeCheckRepo, 13); asked != headY {
		t.Errorf("after the close %s#13 asks a whole read at %q, want %s, the head only the stored view names", closeCheckRepo, asked, headY)
	}
}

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
					var asks int64
					if err := database.Pool.QueryRow(t.Context(), `select ci_read_whole_asks from pull_request_heads
						where repo = $1 and number = 13`, closeCheckRepo).Scan(&asks); err != nil {
						t.Fatal(err)
					}
					if err := delivery.ClearCIWholeRead(t.Context(), database.Pool, closeCheckRepo, 13, head, asks); err != nil {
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

func TestACloseRequestReadsStoredCIEvidenceAgainOnEachAttempt(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			options, _ := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeRequestDiverged)
			options.ciRecord = newCIRecordRig(t)
			handler, database, _, served := newRegisteredTestServer(t, options)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "CI evidence that fails before the close reads again").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckKept))
			merged := closeCheckStoredMerge(t, database, issue)
			deliverCIRuns(t, options.ciRecord, closeCheckRepo, merged, []map[string]any{completedRun(20, ciCheckRun, "success")})
			if stands := checkOf(t, readResults(t, handler, issue), "k1").PassStands; stands.Answer != model.PassStandsYes {
				t.Fatalf("before the close k1 stands %+v, want yes", stands)
			}
			confirmations := closeRequestStaleOnce(t, served, database, issue, 12)
			stale := served.closeConfirming
			var failed sync.Once
			served.closeConfirming = func(ctx context.Context, key string) func() {
				failed.Do(func() {
					seedExec(t, database, "storage holds a complete failure at the merged head", `
						update ci_check_runs set conclusion = 'failure' where repo = $1 and head_sha = $2
					`, closeCheckRepo, merged)
				})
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

func TestTheStoredRunMissesTheListingOfAHeadItHoldsNoneOf(t *testing.T) {
	t.Parallel()
	remote := &closeRemote{records: map[ciRecordKey]ciRecordAnswer{
		{repo: closeCheckRepo, sha: headCommit, number: "70"}: {state: settledBridgeFixture(""), held: true},
	}}
	repo, moved := closeCheckRepo, false
	absent := displaymodel.CheckBlock{IssueKey: "CLOSE-1", ArtifactID: "00000000-0000-4000-8000-0000000000a1", BlockID: "fixture",
		Results: []displaymodel.CheckResult{{ID: "absent", Verdict: "pass", CIAbsent: true, CommitRepo: &repo, CommitSHA: headCommit, CheckWordsMoved: &moved}}}
	var misses closeMisses
	source := &viewCISource{view: &closeCI{bucket: true, maps: []byte(`[]`),
		formers:  map[checkStateOpenPull][]checkStateFormer{{repo: closeCheckRepo, number: 70, rowRepo: closeCheckRepo}: nil},
		mapRepos: map[string]bool{closeCheckRepo: true},
		marks:    map[ciFallbackAsk][]ciFallbackMark{{key: ciSupersessionKey{absent.ArtifactID, absent.BlockID, closeCheckRepo, headCommit}}: nil},
	}, remote: remote, misses: &misses}
	ordinary := displaymodel.CheckBlock{IssueKey: "CLOSE-1", ArtifactID: "00000000-0000-4000-8000-0000000000a1", BlockID: "ordinary"}
	head := delivery.NewestHead{Repo: closeCheckRepo, Number: 70, HeadSHA: headCommit}
	proved := []provedCI{
		{check: &absent, name: "runme", heads: []delivery.NewestHead{head}},
		{check: &ordinary, name: "other", heads: []delivery.NewestHead{head}},
	}

	if _, err := answerCI(t.Context(), source, noCommitNamed, func(context.Context) ([]delivery.AttributedHead, error) {
		return []delivery.AttributedHead{{Repo: closeCheckRepo, Number: 70, HeadSHA: headCommit, Open: true}}, nil
	}, "CLOSE-1", proved, nil); err != nil {
		t.Fatalf("the stored run's CI: %v", err)
	}
	if !source.missed {
		t.Fatal("the stored run missed nothing, want the listing of the head it holds none of")
	}
}

type closeCIReadMutation struct {
	read cievents.Reader
	then func()
	once sync.Once
}

func (m *closeCIReadMutation) Read(ctx context.Context, repo, sha string) (cievents.Head, error) {
	head, err := m.read.Read(ctx, repo, sha)
	m.once.Do(m.then)
	return head, err
}

func TestARefusalFreezesItsLiveCIBeforeThePreRun(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			options, _ := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeRequestDiverged)
			options.ciRecord = newCIRecordRig(t)
			handler, database, _, served := newRegisteredTestServer(t, options)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A failed CI job passes before the pre-run").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckKept))
			merged := closeCheckStoredMerge(t, database, issue)
			deliverCIRuns(t, options.ciRecord, closeCheckRepo, merged, []map[string]any{completedRun(20, ciCheckRun, "failure")})
			if got := checkOf(t, readResults(t, handler, issue), "k1").PassStands.Answer; got != model.PassStandsNo {
				t.Fatalf("before the close k1 = %s, want no", got)
			}
			served.deps.CIEvidence = &closeCIReadMutation{read: served.deps.ciEvidence(), then: func() {
				seedExec(t, database, "the job passes after the live CI read", `
					update ci_check_runs set conclusion = 'success' where repo = $1 and head_sha = $2
				`, closeCheckRepo, merged)
			}}
			reads := closeRequestLiveReads(served)

			requireTaken(t, "the close after CI passes", closeRequestClose(t, handler, issue, path.statusChange), http.StatusOK)
			if reads.Load() < 2 {
				t.Fatalf("the close made %d live reads, want a fresh attempt after its failed live answer changed", reads.Load())
			}
			closeCheckStatus(t, database, issue, "done", true)
		})
	}
}

func TestACloseFencesTheAbsentJobAttestersInputs(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			records := &listenerBridgeFixture{}
			records.set(settledBridgeFixture(""), true, nil)
			options, _ := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeRequestDiverged)
			options.ciRecords, options.stagedCI = records, true
			handler, database, _, _ := newRegisteredTestServer(t, options)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A tester is assigned after the reviewer's result is read").Key
			closeCheckStoredMerge(t, database, issue)
			writeHead(t, database, closeCheckRepo, 70, headCommit, "open", issue)
			plan := defaultPlanBody(daemonSessionOf("CLOSE"), 1)
			plan["tasks"] = []map[string]any{{"id": "default", "steps": []string{"implementer", "reviewer", "acceptance:owner"}}}
			putPlanRecordOK(t, handler, issue, uuid.NewString(), plan)
			closeCheckDocument(t, handler, issue, ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			requireTaken(t, "the reviewer's absent-job pass", recordResult(t, handler, issue,
				resultBody("fixture", "pass", headCommit, map[string]any{"role": "reviewer"})), http.StatusCreated)
			if check := checkOf(t, readResults(t, handler, issue), "fixture"); check.PassStands.Answer != model.PassStandsYes {
				t.Fatalf("before assignment the reviewer's pass stands %+v, want yes", check.PassStands)
			}
			var assigned sync.Once
			records.beforeRead = func(context.Context) {
				assigned.Do(func() {
					next := defaultPlanBody(daemonSessionOf("CLOSE"), 2)
					putPlanRecordOK(t, handler, issue, uuid.NewString(), next)
				})
			}

			closeCheckRefusal(t, closeRequestClose(t, handler, issue, path.statusChange),
				http.StatusConflict, closeCheckNotPassing, "fixture (no")
			closeCheckStatus(t, database, issue, "triage", false)
			if check := checkOf(t, readResults(t, handler, issue), "fixture"); check.PassStands.Answer == model.PassStandsYes {
				t.Fatalf("after the tester assignment the reviewer's result still passes: %+v", check)
			}
		})
	}
}

func TestACloseKeepsMalformedCIMapsScopedToItsCIReads(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		for _, ci := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/ci=%t", path.name, ci), func(t *testing.T) {
				t.Parallel()
				options, _ := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeRequestDiverged)
				options.ciRecord = newCIRecordRig(t)
				handler, database, _, _ := newRegisteredTestServer(t, options)
				issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A malformed CI map applies only to a CI check").Key
				attributes := ciCheckOrdinary
				if ci {
					attributes = ciCheckKept
				}
				closeCheckDocument(t, handler, issue, ciCheckBlock("k1", attributes))
				merged := closeCheckStoredMerge(t, database, issue)
				if ci {
					deliverCIRuns(t, options.ciRecord, closeCheckRepo, merged, []map[string]any{completedRun(20, ciCheckRun, "success")})
				} else {
					closeCheckResult(t, handler, issue, "k1", "pass", merged)
				}
				storeCIChecksMap(t, database, closeCheckRepo, ciMapCommit, nil, nil, nil)
				seedExec(t, database, "an imported map has an invalid job list", `
					update ci_check_maps set entries = '{"go-test": 1}'::jsonb where repo = $1
				`, closeCheckRepo)

				answer := closeRequestClose(t, handler, issue, path.statusChange)
				if ci {
					closeCheckRefusal(t, answer, http.StatusServiceUnavailable, "ISSUE_CHECKS_UNREADABLE", "k1 (unknown, read_failed)")
					closeCheckStatus(t, database, issue, "triage", false)
				} else {
					requireTaken(t, "the non-CI close", answer, http.StatusOK)
					closeCheckStatus(t, database, issue, "done", true)
				}
			})
		}
	}
}

type closeCaptureFailure struct {
	armed atomic.Bool
	fired atomic.Bool
}

func (f *closeCaptureFailure) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "ci.formers, ci.records") && f.armed.CompareAndSwap(true, false) {
		f.fired.Store(true)
		failed, cancel := context.WithCancel(ctx)
		cancel()
		return failed
	}
	return ctx
}

func (*closeCaptureFailure) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAFailedClosePrepareStillFlushesItsPendingWholeRead(t *testing.T) {
	t.Parallel()
	hook := &closeCaptureFailure{}
	runs := newCheckRunsFake()
	runs.record = newListenerCIRig(t)
	options, _ := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeRequestDiverged,
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", handler: runs.serve})
	options.store, options.tracer = storetest.Open(t), hook
	options.stagedCI, options.ciRecords = true, runs.record.reader
	handler, database, _, served := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A pending CI request outlives a failed capture").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
	merged := closeCheckStoredMerge(t, database, issue)
	closeCheckResult(t, handler, issue, "k1", "pass", merged)
	writeHead(t, database, closeCheckRepo, 13, headCommit, "open", issue)
	runs.set(headCommit, completedRun(21, ciCheckRun, "success"), completedRun(22, ciCheckRun, "success"))
	deliverListenerCIRuns(t, runs.record, closeCheckRepo, 13, headCommit, []map[string]any{completedRun(21, ciCheckRun, "success")})
	ctx := store.WithoutBeforeCommit(withCloseRequest(t.Context()))
	checks, reader, err := served.discoverIssueChecksView(ctx, issue, noCommitNamed, false, nil, nil, resultsView{closeChecks: true})
	if err != nil {
		t.Fatal(err)
	}
	check := displaymodel.CheckBlock{IssueKey: issue, BlockID: "k1", CICheck: ciCheckRun}
	reader.live().readMissedCI(ctx, issue, []missedCI{{
		proved:     []provedCI{{check: &check, name: ciCheckRun, heads: []delivery.NewestHead{{Repo: closeCheckRepo, Number: 13, HeadSHA: headCommit}}}},
		attributed: []delivery.AttributedHead{{Repo: closeCheckRepo, Number: 13, HeadSHA: headCommit, Open: true}},
	}})
	if len(reader.live().requestOf(ctx).pendingWholeReads()) != 1 {
		t.Fatal("the pre-run's CI fill queued no whole-read request")
	}
	var authorityChecks int
	read := &closeCheckRead{authorize: func(context.Context) error {
		authorityChecks++
		return nil
	}}
	hook.armed.Store(true)

	_, err = served.runCloseChecks(ctx, database.Pool, issue, read, reader, checks.Checks)
	if err == nil || !errors.Is(err, context.Canceled) || !hook.fired.Load() {
		t.Fatalf("the failed capture returned %v (hook fired=%t), want its original cancellation", err, hook.fired.Load())
	}
	if authorityChecks != 1 {
		t.Fatalf("the failed pre-run rechecked authority %d times before its CI flush, want once", authorityChecks)
	}
	if asked := ciReadWholeSHA(t, database, closeCheckRepo, 13); asked != headCommit {
		t.Fatalf("the failed prepare left a whole-read request at %q, want %s", asked, headCommit)
	}
	closeCheckStatus(t, database, issue, "triage", false)
}

func TestACapturedCICloseKeepsItsPolicyAndRecords(t *testing.T) {
	t.Parallel()
	options, _ := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeRequestDiverged)
	options.ciRecord = newCIRecordRig(t)
	handler, database, _, served := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Captured CI needs no live source").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckKept))
	merged := closeCheckStoredMerge(t, database, issue)
	deliverCIRuns(t, options.ciRecord, closeCheckRepo, merged, []map[string]any{completedRun(20, ciCheckRun, "success")})
	ctx := store.WithoutBeforeCommit(withCloseRequest(t.Context()))
	_, reader, err := closeDifferentialLive(ctx, served, issue)
	if err != nil {
		t.Fatal(err)
	}
	read := &closeCheckRead{copies: closeCopiesOf(reader)}
	read.run, err = served.closeRunOf(ctx, reader)
	if err != nil {
		t.Fatal(err)
	}
	view, err := served.captureCloseView(ctx, database.Pool, issue, read, read.run.queries(nil, read.copies))
	if err != nil {
		t.Fatal(err)
	}
	remote := read.remote(ctx)
	seedExec(t, database, "the stored CI verdict changes after capture", `
		update ci_check_runs set conclusion = 'failure' where repo = $1 and head_sha = $2
	`, closeCheckRepo, merged)
	served.deps.DispatchChecks.Approval.Name = ciCheckRun
	served.deps.DispatchChecks.Approval.AppID = cichecks.GitHubActionsAppID
	served.deps.CIEvidence = failingCIEvidence{}
	read.run.live = nil
	captured, err := served.decideFromStorage(ctx, issue, read, view, false, remote, nil)
	if err != nil {
		t.Fatal(err)
	}
	if captured.misses.any() || captured.answers["k1"] != model.PassStandsYes {
		t.Fatalf("captured CI after later writes = %+v, want its captured pass", captured)
	}
	bad := *view
	badCI := *view.stored
	badCI.records = cievents.HeadRecords{}
	bad.stored = &badCI
	missing, err := served.decideFromStorage(ctx, issue, read, &bad, false, remote, nil)
	if err != nil && !errors.Is(err, errCloseFactMissing) {
		t.Fatal(err)
	}
	if !missing.misses.any() {
		t.Fatal("a captured CI view without its record reported no miss")
	}
}

func TestAVerifiedCloseLeavesAnUnneededLinkedMergeUnstored(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		mode    string
		results closeLinkedResults
		needed  bool
	}{
		{name: "stored_alternative", mode: "store_fails", results: closeOwnPassNewest},
		{name: "only_linked_pass", mode: "store_fails", results: closeLinkedPassAlone, needed: true},
		{name: "needed_stored", mode: "stored", results: closeLinkedPassAlone, needed: true},
		{name: "needed_rejected", mode: "rejected", results: closeLinkedPassAlone, needed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := closeUnreadLinkedMergeRig(row.mode, row.results)(t, closeByPatch)
			publishGatedSteps(t, rig.handler, "CLOSE", []string{model.GatedStepCriteria})
			_, artifact, err := rig.served.readCloseCheckInputs(t.Context(), rig.database.Pool, rig.issue, true)
			if err != nil {
				t.Fatal(err)
			}
			approveVersion(t, rig.handler, artifact.ID, "alice", 1)
			verifyFixturePullRepository(t, rig.database, closeCheckRepo, 12)
			writeBranchAnswer(t, rig.database, closeCheckRepo, "main", closeLinkedOwnMerge, true)
			seedExec(t, rig.database, "the stored default branch of the delivered repository", `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing
			`, closeCheckRepo)
			for _, statement := range []string{
				`create sequence close_merge_writes`,
				`create function count_close_merge_write() returns trigger language plpgsql as $$
				begin
					perform nextval('close_merge_writes');
					return new;
				end $$`,
				`create trigger count_close_merge_write before insert or update on pull_request_heads
					for each row when (new.number = 70) execute function count_close_merge_write()`,
			} {
				seedExec(t, rig.database, "count attempts to persist the linked merge", statement)
			}
			var confirmations, asked atomic.Int64
			rig.served.closeConfirming = func(context.Context, string) func() {
				confirmations.Add(1)
				before := rig.sent()
				return func() { asked.Add(int64(rig.sent() - before)) }
			}
			status := closeMatrixStatus(t, rig.database, rig.issue)
			expected := issueLastSeq(t, rig.database, rig.issue)
			answer := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/close", map[string]any{
				"request_id": uuid.NewString(), "expected_revision": expected,
			}, "alice")
			wantConfirmations := int64(1)
			if row.needed && row.mode != "stored" {
				closeCheckRefusal(t, answer, closeChanged.status, closeChanged.code, closeChanged.names...)
				closeCheckStatus(t, rig.database, rig.issue, status, false)
				wantConfirmations = closeCheckAttempts
			} else {
				record := wantClosed(t, answer, closeOutcomeClosed)
				if record.ExpectedRevision != int64(expected) {
					t.Errorf("the verified close used revision %d, want %d", record.ExpectedRevision, expected)
				}
				closeCheckStatus(t, rig.database, rig.issue, "done", true)
			}
			if got := confirmations.Load(); got != wantConfirmations {
				t.Errorf("the verified close confirmed %d reads, want %d", got, wantConfirmations)
			}
			if got := asked.Load(); got != 0 {
				t.Errorf("the verified close's confirmations asked GitHub %d times, want none", got)
			}
			var writes int
			if err := rig.database.Pool.QueryRow(t.Context(), `select case when is_called then last_value else 0 end
				from close_merge_writes`).Scan(&writes); err != nil {
				t.Fatal(err)
			}
			if row.needed && row.mode != "rejected" && writes == 0 || !row.needed && writes != 0 {
				t.Errorf("the verified close attempted %d linked merge writes with needed=%t mode=%s, want writes only when needed and accepted", writes, row.needed, row.mode)
			}
			if row.mode == "stored" {
				if got := countRows(t, rig.database, `select count(*) from pull_request_heads
					where repo = $1 and number = 70 and merge_commit_sha = $2`, closeTools, closeLinkedToolsMerge); got != 1 {
					t.Errorf("the verified close stored the linked merge commit in %d rows, want one", got)
				}
			}
			if got := countRows(t, rig.database, `select count(*) from events where issue_key = $1
				and type in ($2, $3)`, rig.issue, delivery.AttributionEventType, delivery.FinalizedEventType); got != 0 {
				t.Errorf("the verified close appended %d merge attribution or finalization events, want none", got)
			}
			rig.check(t, closePath("verified_post"), answer)
		})
	}
}
