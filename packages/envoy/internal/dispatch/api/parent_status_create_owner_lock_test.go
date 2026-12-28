package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
		queued, err := storetest.QueuedBehind(ctx, hold, pid)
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
