package api

import (
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A status change's dry run reads each issue it would close as a read of its own, its group's
// members too: where a parent and its child each hold a merged pull request at one head, and GitHub
// answers that head's check runs with a success to the dry run's first read and a failure after,
// the second member the dry run reads, the parent, sees the failure, and the preview refuses it.
func TestAStatusChangeDryRunReadsTheCIOfEachMemberOfItsGroup(t *testing.T) {
	t.Parallel()
	const head = "5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c"
	runs := newCheckRunsFake()
	runs.set(head, completedRun(20, ciCheckRun, "success"))
	var armed atomic.Bool
	var fails sync.Once
	handler, database, _ := closeCheckRunsServed(t, func(w http.ResponseWriter, r *http.Request) {
		runs.serve(w, r)
		if armed.Load() {
			fails.Do(func() { runs.set(head, completedRun(20, ciCheckRun, "failure")) })
		}
	}, nil)
	parent := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A parent whose merge has its child's head").Key
	child := createChildIssue(t, handler, "CLOSE", parent, "A child whose merge has its parent's head\n").Key
	for number, issue := range map[int]string{12: parent, 13: child} {
		closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckKept))
		writeHead(t, database, closeCheckRepo, number, head, "merged", issue)
	}
	for _, issue := range []string{parent, child} {
		if stands := checkOf(t, readResults(t, handler, issue), "k1").PassStands; stands.Answer != model.PassStandsYes {
			t.Fatalf("before the dry run %s's k1 stands %+v, want yes", issue, stands)
		}
	}
	before := runs.reads(head)
	armed.Store(true)

	answer := dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(parent),
		map[string]any{"status": "done", "include_children": true, "dry_run": true}, "alice")
	closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, "k1 (no, fail)", "dispatch results --issue "+parent)
	if got := runs.reads(head) - before; got != 2 {
		t.Errorf("the dry run read the check runs at %s %d times, want once for each of its two members", head, got)
	}
}
