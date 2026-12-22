package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// checkpointed is what CheckpointTaskBranch answered.
type checkpointed struct {
	held, kept bool
	err        error
}

// A checkpoint of an older task_branch row's heads and the queue of a newer row of its task, run
// at once, leave the older row keeping no head, whichever of the two holds the older row first: a
// checkpoint that waits for the queue's commit keeps nothing, and a queue that waits for the
// checkpoint's commit takes off the heads it kept. Either other end lets the older row run after
// the newer one at heads read before the newer one was queued (record's supersedeTaskBranchHeads).
// The first transaction commits once the second waits on its lock of the older row, or once the
// second has ended without waiting, which leaves the older row keeping the heads. A checkpoint
// under a lease that does not hold the row is neither held nor kept.
func TestACheckpointBesideANewerRowsQueueLeavesNoHeadKept(t *testing.T) {
	t.Parallel()
	const lease = "older-row-lease"
	heads := map[string]string{"legion/LEGION-208.a": "0123456789abcdef0123456789abcdef01234567"}
	for _, tc := range []struct {
		name            string
		checkpointFirst bool
	}{
		{name: "the queue holds the older row first"},
		{name: "the checkpoint holds the older row first", checkpointFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := migratedStore(t)
			records := record.NewStore()
			row, err := record.NewOutboxRow("LEGION-208", record.TaskBranch{Generation: 1, Task: "d"}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			var older int64
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				older, err = records.EnqueueID(ctx, tx, row)
				return err
			}); err != nil {
				t.Fatalf("queue the older row: %v", err)
			}
			if _, err := st.Pool().Exec(ctx, `update outbox set lease_token = $2, lease_until = now() + interval '1 hour' where id = $1`, older, lease); err != nil {
				t.Fatalf("lease the older row: %v", err)
			}
			queue := func(ctx context.Context, tx pgx.Tx) error { return records.Enqueue(ctx, tx, row) }
			checkpointUnder := func(ctx context.Context, tx pgx.Tx, lease string) checkpointed {
				held, kept, err := CheckpointTaskBranch(ctx, tx, older, lease, heads)
				return checkpointed{held, kept, err}
			}
			checkpoint := func(ctx context.Context, tx pgx.Tx) checkpointed { return checkpointUnder(ctx, tx, lease) }
			var lost checkpointed
			_ = Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				lost = checkpointUnder(ctx, tx, "a-lapsed-lease")
				return lost.err
			})
			if lost != (checkpointed{}) {
				t.Fatalf("a checkpoint under a lease that does not hold the row = %+v, want neither held nor kept", lost)
			}

			first, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = first.Rollback(ctx) }()
			var pid int
			if err := first.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			second := make(chan checkpointed, 1)
			if tc.checkpointFirst {
				if got := checkpoint(ctx, first); got != (checkpointed{held: true, kept: true}) {
					t.Fatalf("the checkpoint with no newer row = %+v, want held and kept", got)
				}
				go func() {
					second <- checkpointed{err: Transact(ctx, st.Pool(), queue)}
				}()
			} else {
				if err := queue(ctx, first); err != nil {
					t.Fatalf("queue the newer row: %v", err)
				}
				go func() {
					var got checkpointed
					got.err = Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
						got = checkpoint(ctx, tx)
						return got.err
					})
					second <- got
				}()
			}
			var ended *checkpointed
			testwait.Eventually(t, "the second transaction to wait on the first's lock of the older row, or to end", func() bool {
				select {
				case got := <-second:
					ended = &got
					return true
				default:
				}
				var waiting bool
				if err := st.Pool().QueryRow(ctx, `select exists (select 1 from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
					t.Fatalf("read the blocked transaction: %v", err)
				}
				return waiting
			})
			if err := first.Commit(ctx); err != nil {
				t.Fatal(err)
			}

			if ended == nil {
				got := testwait.Receive(t, "the second transaction", second)
				ended = &got
			}
			got := *ended

			if got.err != nil {
				t.Fatalf("the second transaction: %v", got.err)
			}
			if !tc.checkpointFirst && got != (checkpointed{held: true}) {
				t.Errorf("the checkpoint beside the newer row's queue = %+v, want held and not kept", got)
			}
			var keeps bool
			if err := st.Pool().QueryRow(ctx, `select payload ? 'heads' from outbox where id = $1`, older).Scan(&keeps); err != nil {
				t.Fatalf("read the older row: %v", err)
			}
			if keeps {
				t.Fatal("the older row keeps heads beside a newer row of its task, want none")
			}
		})
	}
}
