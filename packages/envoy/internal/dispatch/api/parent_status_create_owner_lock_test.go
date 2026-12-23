package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockassert"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestACreateUnderAnIssueTakesNoOwnerLockOfIt: a create under X takes no owner lock of X or of an
// issue above it, so it can form no cycle with a write that takes X's owner lock beside another
// lock, such as a rank move of X (the rank lock, then X's owner lock) or a mark of a thread on X
// read (X's owner lock, then the project's). A close of an issue of a listed project is ordered
// against the create by the deployment dependency lock instead (writeIssue's dependency write,
// TestACreateRacingItsParentsCloseIsRefusedEitherWay).
//
// A transaction of the test's own holds the owner locks of X and of the issue above it, and the
// create under X must answer 201 while that hold stands. A create that took either owner lock in
// any mode would queue behind the hold, which fails the test at once (lockassert.QueuedBehind).
//
// The test holds those owner locks alone, and starts no other write beside the create: a write
// queued behind the hold would hold its own earlier locks, the rank lock among them, and the
// create waits on that rank lock in every build, so the hold would read it as queued behind
// itself, since waiting behind an earlier waiter counts too.
func TestACreateUnderAnIssueTakesNoOwnerLockOfIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newListedRuleRig(t)
	top := rig.fileIn(t, ruleProject, "Top", "in_progress", "")
	x := rig.fileIn(t, ruleProject, "X", "in_progress", top)
	hold, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold: %v", err)
	}
	defer hold.Rollback(ctx)
	if err := store.LockOwners(ctx, hold, store.IssueOwner(x), store.IssueOwner(top)); err != nil {
		t.Fatalf("hold the owner locks of X and the issue above it: %v", err)
	}
	handler, pid := oneConnectionHandler(t, rig.deps)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": ruleProject, "title": "Child of X", "parent": x, "force": true,
		}, "alice")
	}()
	var created *httptest.ResponseRecorder
	testwait.Eventually(t, "the create under X to answer while the test holds the owner locks of X and the issue above it", func() bool {
		select {
		case created = <-answered:
			return true
		default:
		}
		queued, err := lockassert.QueuedBehind(ctx, hold, pid)
		if err != nil {
			t.Fatal(err)
		}
		if queued {
			t.Fatalf("the create under %s queued behind the test's hold of the owner locks of %s and %s: it takes an owner lock of its chain", x, x, top)
		}
		return false
	})
	if created.Code != http.StatusCreated {
		t.Errorf("the create under %s answered %d: %.400s, want 201", x, created.Code, created.Body.String())
	}
	if err := hold.Commit(ctx); err != nil {
		t.Fatalf("commit the hold: %v", err)
	}
}
