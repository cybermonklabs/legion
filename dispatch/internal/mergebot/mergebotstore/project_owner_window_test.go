package mergebotstore_test

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/mergebot/mergebotstore"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func TestAGroupThatWaitsForABusyProjectLeavesTheJudgementMarkFree(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	const repo = "cybermonklabs/legion"
	if _, err := pool.Exec(ctx, `insert into projects (key, name, default_assignee, default_repo) values ('ACME', 'Acme', 'alice', $1)`, repo); err != nil {
		t.Fatal(err)
	}
	record(t, mergebotstore.New(pool), group(t, pool, repo, day.Add(9*time.Hour)))
	next := group(t, pool, repo, day.Add(10*time.Hour))
	next.LeftOut = nil

	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := store.LockOwner(ctx, holder, store.ProjectOwner("ACME")); err != nil {
		t.Fatalf("hold the project: %v", err)
	}
	type outcome struct {
		recorded bool
		err      error
	}
	writer := storetest.SingleConnection(t, database).Pool
	var pid uint32
	if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	recorded := make(chan outcome, 1)
	go func() {
		wrote, err := mergebotstore.New(writer).RecordGroup(ctx, next)
		recorded <- outcome{wrote, err}
	}()
	if early, answered := storetest.WaitForQueuedBehind(t, holder, pid, recorded); answered {
		t.Fatalf("the group ended (%t, %v) while the test held the project that it writes an event on", early.recorded, early.err)
	}
	if holds, err := storetest.HoldsTransactionID(ctx, database, pid); err != nil || holds {
		t.Fatalf("the group holds a transaction id while it waits for a busy project = %t, %v; want false", holds, err)
	}

	staging, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = staging.Rollback(context.Background()) }()
	if _, err := staging.Exec(ctx, `select from merge_bot_marks where repo = $1 and kind = 'judgement' for share nowait`, repo); err != nil {
		t.Fatalf("the start of a staging cannot have the judgement mark, which a group holds while it waits for a busy project: %v", err)
	}
	if err := staging.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the project: %v", err)
	}
	if got := testwait.Receive(t, "the group", recorded); got.err != nil || !got.recorded {
		t.Fatalf("once the project was free RecordGroup = %t, %v; want it recorded", got.recorded, got.err)
	}
	var told int
	if err := pool.QueryRow(ctx, `select count(*) from events where project_key = 'ACME' and type = $1`,
		model.GroupRecordedEventType).Scan(&told); err != nil || told != 2 {
		t.Fatalf("the project was told of the two groups %d times (%v), want once for each", told, err)
	}
}
