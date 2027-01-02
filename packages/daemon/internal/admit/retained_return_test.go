package admit

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestTheRetainedTreesTakeBackAParentWhoseLastChildWasUnlinkedOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	settle := func() {
		t.Helper()
		if err := store.TransactScoped(context.Background(), testpg.ForProject(pool), "settle the retained trees", treelock.Exclusive(),
			admission.ReconcileRetainedTrees); err != nil {
			t.Fatalf("settle the retained trees: %v", err)
		}
	}
	task, waited := cvHeldParent(t, pool, admission, phase.Implementing, record.PullRequestOpen)
	inTx(t, pool, func(tx pgx.Tx) {
		reading := record.DispatchReading{Key: cvChild, Project: testProject, Seq: 2, Status: record.Carry("in_progress"), Parent: record.Carry(""),
			Blockers: record.Carry([]string{})}
		if err := record.NewStore().PutDispatchIssue(context.Background(), tx, reading); err != nil {
			t.Fatalf("unlink %s in the mirror: %v", cvChild, err)
		}
	})
	settle()
	starts := cvAssertReturned(t, pool, phase.Implementing, task, waited)
	returned := issue(t, pool, cvParent)
	settle()
	if again, more := issue(t, pool, cvParent), startsOf(t, pool, cvParent); !reflect.DeepEqual(again, returned) || !reflect.DeepEqual(more, starts) {
		t.Fatalf("a settle with no parent to take back left\n%+v, starts %+v\nwant\n%+v, starts %+v", again, more, returned, starts)
	}
}
