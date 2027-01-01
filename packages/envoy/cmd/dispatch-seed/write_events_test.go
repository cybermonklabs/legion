package main

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestTheEventCountersOnTheSeedsPoolWaitOutALockPastTheRolesDefault holds the seed's pool
// (openSeedStore) to starting every connection with no statement_timeout. The role gets a
// default of storetest.LockWaitRoleDefault in the test's database before the pool opens, a
// transaction of the test's own holds the row of the project whose counter the step writes, and
// it lets the row go storetest.LockWaitPastTheDefault after the step queued behind it: the step
// must then finish, with the project's next number written.
//
//nolint:paralleltest // it gives the role a 200 ms default (storetest.SetRoleDefault), a wall-clock bound parallel tests' load could push the holder's statements past.
func TestTheEventCountersOnTheSeedsPoolWaitOutALockPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx,
		`insert into projects (key, name, default_assignee) values ('WAIT', 'Wait', $1)`, seedAuthor.ID); err != nil {
		t.Fatalf("create the project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('WAIT-1', 'WAIT', 1, 'Counted', $1::jsonb, 'n')
	`, seedActor); err != nil {
		t.Fatalf("create the issue: %v", err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the project's row: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select 1 from projects where key = 'WAIT' for update`); err != nil {
		t.Fatalf("hold the project's row: %v", err)
	}
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	seeding, err := openSeedStore(ctx, databaseURLOf(t, database), nil)
	if err != nil {
		t.Fatalf("open the seed's pool: %v", err)
	}
	testcleanup.Add(t, seeding.Pool.Close)
	run := &seedRun{database: seeding}
	stepCtx, cancelStep := context.WithCancel(ctx)
	testcleanup.Add(t, cancelStep)
	settled := make(chan error, 1)
	go func() { settled <- run.settleEventCounters(stepCtx) }()
	testwait.UntilBeforeAnswer(t, "it queued behind the project's held row", "the event counters' step", settled, func() (int, bool) {
		waiting, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
	storetest.HoldPastTheDefault(t)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let the project's row go: %v", err)
	}
	if err := testwait.Receive(t, "the event counters' step to answer once the row was let go", settled); err != nil {
		t.Fatalf("the event counters' step answered %v after waiting %s past the role's default of %s, want nil",
			err, storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault)
	}
	var next int
	if err := database.Pool.QueryRow(ctx, `select next_number from projects where key = 'WAIT'`).Scan(&next); err != nil {
		t.Fatalf("read the project's next number: %v", err)
	}
	if next != 2 {
		t.Errorf("the project's next number is %d after the step, want 2", next)
	}
}
