package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The fact transaction of a listener's report runs at read committed, whatever level the database
// gives a transaction that names none (intake.ApplyFact): the report's mark of its claim
// (store.MarkClaimMessageTx) that waits on another transaction's write of the claim reads the claim
// again once that write commits, and at repeatable read it fails to serialize instead. Here every
// transaction that names no level runs at repeatable read, and the report's mark waits on a write
// of its claim, which then commits: the report applies, and the claim holds the report's mark.
//
// The negative control is a fact transaction that names no level: the mark fails with SQLSTATE
// 40001, and the report does not apply.
func TestAListenerReportsMarkThatWaitsOnAWriteOfItsClaimAppliesWhateverTheDatabasesDefault(t *testing.T) {
	t.Parallel()
	r := newPriorityWakeRig(t)
	ctx := testwait.Context(t)
	c := r.seed(supervise.StateIdle)

	config := r.pool.Config()
	config.ConnConfig.RuntimeParams["default_transaction_isolation"] = "repeatable read"
	raw, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a pool whose transactions default to repeatable read: %v", err)
	}
	t.Cleanup(raw.Close)
	var level string
	if err := raw.QueryRow(ctx, `show transaction_isolation`).Scan(&level); err != nil || level != "repeatable read" {
		t.Fatalf("the pool's transactions run at %q, %v; want repeatable read, or this test proves nothing", level, err)
	}
	repeatable := testpg.ForProject(raw).(*store.Pool)
	podRecords, err := r.st.PodRecordsOf("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Pods: podRecords, Clock: r.clock.Now}, quietLogger(), workflowtest.Core)

	holding, release, ended := make(chan int32, 1), make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			var backend int32
			if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&backend); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `update claims set last_turn_start = $2 where token = $1`,
				string(c.Token), r.clock.Now().Add(-time.Hour)); err != nil {
				return err
			}
			holding <- backend
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	var holder int32
	select {
	case holder = <-holding:
	case err := <-ended:
		t.Fatalf("the held write of the claim ended before it held the claim's row: %v", err)
	}

	reported := r.clock.Now()
	applied := make(chan error, 1)
	go func() {
		_, err := intake.ApplyFact(ctx, repeatable, "listener", "report-at-repeatable-read", intake.ListenerWake{
			Kind: intake.ListenerWakeRole, Role: string(c.Token), At: reported, Report: "report-at-repeatable-read",
		}, engine)
		applied <- err
	}()
	// The report's own backend is the one whose mark of the claim waits on the held write.
	testwait.Eventually(t, "the report's mark to wait on the held write of its claim", func() bool {
		var waiting bool
		err := r.pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where $1::int = any(pg_blocking_pids(pid)) and query like 'update claims set message_mark_at%')`, holder).Scan(&waiting)
		return err == nil && waiting
	})
	close(release)
	if err := testwait.Receive(t, "the held write's commit", ended); err != nil {
		t.Fatalf("commit the held write of the claim: %v", err)
	}
	if err := testwait.Receive(t, "the report's apply", applied); err != nil {
		t.Fatalf("the report whose mark waited on a write of its claim answered %v; want it applied", err)
	}
	stored, found, err := r.st.ReadClaim(ctx, c.Token)
	if err != nil || !found {
		t.Fatalf("read claim %s = %t, %v", c.Token, found, err)
	}
	if !stored.MessageMarkAt.Equal(reported) || !stored.MessageMarked() {
		t.Fatalf("the claim holds message mark %s, standing %t; want the report's %s, standing",
			stored.MessageMarkAt, stored.MessageMarked(), reported)
	}
}
