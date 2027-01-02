package mergewindow_test

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/deliveryrank"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func TestAChangedStackLendingWaitsForABusyProjectBeforeItChangesARow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	const repo = "cybermonklabs/legion"
	if _, err := pool.Exec(ctx, `insert into projects (key, name, default_assignee, default_repo) values ('ACME', 'Acme', 'alice', $1)`, repo); err != nil {
		t.Fatal(err)
	}
	lending := []deliveryrank.StackLending{{
		Issue: "ACME-1", PullRequest: deliveryrank.PullRequestRef{Repository: repo, Number: 30},
		Lender: "ACME-2", LenderPullRequest: deliveryrank.PullRequestRef{Repository: repo, Number: 31},
		Stack: deliveryrank.StackRef{Repository: repo, Number: 4, Trunk: "main"},
	}}
	writer := storetest.SingleConnection(t, database).Pool
	var pid uint32
	if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		told int
		err  error
	}
	pass := func() <-chan outcome {
		ended := make(chan outcome, 1)
		go func() {
			ended <- func() outcome {
				tx, err := writer.Begin(ctx)
				if err != nil {
					return outcome{err: err}
				}
				defer func() { _ = tx.Rollback(ctx) }()
				appended, err := mergewindow.StoreStackLending(ctx, tx, events.NewBroker(), repo, lending, time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC), true)
				if err != nil {
					return outcome{err: err}
				}
				return outcome{len(appended), tx.Commit(ctx)}
			}()
		}()
		return ended
	}
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := store.LockOwner(ctx, holder, store.ProjectOwner("ACME")); err != nil {
		t.Fatalf("hold the project: %v", err)
	}

	changed := pass()
	if early, answered := storetest.WaitForQueuedBehind(t, holder, pid, changed); answered {
		t.Fatalf("the pass told %d projects (%v) while the test held the project that it writes an event on", early.told, early.err)
	}
	if holds, err := storetest.HoldsTransactionID(ctx, database, pid); err != nil || holds {
		t.Fatalf("the pass holds a transaction id while it waits for a busy project = %t, %v; want false", holds, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the project: %v", err)
	}
	if got := testwait.Receive(t, "the pass that changes the lending", changed); got.err != nil || got.told != 1 {
		t.Fatalf("once the project was free the pass told %d projects (%v), want 1", got.told, got.err)
	}

	if holder, err = pool.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := store.LockOwner(ctx, holder, store.ProjectOwner("ACME")); err != nil {
		t.Fatalf("hold the project again: %v", err)
	}
	got, answered := storetest.WaitForQueuedBehind(t, holder, pid, pass())
	if !answered {
		t.Fatal("a pass that changes nothing waits for a busy project")
	}
	if got.err != nil || got.told != 0 {
		t.Fatalf("a pass that changes nothing told %d projects (%v), want none", got.told, got.err)
	}
}
