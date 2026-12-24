package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestACreateUnderAnA2IssueRefreshesItsNewWorkRecord(t *testing.T) {
	t.Parallel()
	rig, _, parent, _ := newWorkLedgerRigOn(t, testServerOptions{parentStatusRuleProjects: []string{"WORK"}})
	ctx := t.Context()
	hold, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(ctx)
	if err := store.LockOwner(ctx, hold, store.IssueOwner(parent)); err != nil {
		t.Fatal(err)
	}
	if _, err := hold.Exec(ctx, `insert into work_records (issue_key, record_revision) values ($1, 1)`, parent); err != nil {
		t.Fatal(err)
	}
	handler, pid := oneConnectionHandler(t, rig.deps)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- createIssueUnder(t, handler, "WORK", "A new open child", parent, nil)
	}()
	if response, finished := storetest.WaitForQueuedBehind(t, hold, pid, answered); finished {
		t.Fatalf("the create answered before the parent's work record committed: HTTP %d %s", response.Code, response.Body)
	}
	if err := boardrank.TryRankKeys(ctx, hold, []string{"WORK"}); err == nil {
		t.Fatal("the create waited for the parent's owner lock before taking the board rank lock")
	} else if _, contended := err.(*boardrank.Contended); !contended {
		t.Fatal(err)
	}
	if err := hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	child := createdIssue(t, "file the child", awaitResponse(t, answered)).Key
	var updated bool
	if err := rig.database.Pool.QueryRow(ctx, `select work_record_revision = 1 and not holds
		and unmet @> jsonb_build_array(jsonb_build_object('condition', 'open_child', 'ref', $2::text))
		from issue_close_basis where issue_key = $1`, parent, child).Scan(&updated); err != nil || !updated {
		t.Fatalf("the basis for %s did not record the new work record and open child %s: %t (%v)", parent, child, updated, err)
	}
}
