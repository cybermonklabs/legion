package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// TestLockReadableBesideTheCatchUpLockTakesNoDeadlock runs a lane's claims of an issue's queued
// catch-ups beside the drop of that issue's catch-ups, 200 times. ClaimRow and DropCatchUps each
// take the issue's catch-up lock before outboxread.LockReadable locks a row, so the two wait on
// each other in one order and PostgreSQL aborts neither as a deadlock (SQLSTATE 40P01). The
// claims run newest first, against the order LockReadable locks rows in, and each transaction
// runs on the pool alone, so no retry hides an abort.
func TestLockReadableBesideTheCatchUpLockTakesNoDeadlock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testpg.CloneStore(t, "legion_outbox_lock_deadlock")
	records := record.NewStore()
	catchUp, err := record.NewOutboxRow("LEGION-1", record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "the tree",
		CatchUp: &record.CatchUp{Generation: 1, Launch: 1}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	inOneTx := func(write func(tx pgx.Tx) error) error {
		tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			return err
		}
		if err := write(tx); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		return tx.Commit(ctx)
	}
	for round := range 200 {
		now := time.Now().UTC()
		var ids []int64
		for range 3 {
			var id int64
			if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ('notice', 'LEGION-1', $1, 0, $2, '') returning id`, string(catchUp.Payload), now.Add(-time.Minute)).Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		start := make(chan struct{})
		claimed, dropped := make(chan error, 1), make(chan error, 1)
		go func() {
			<-start
			for _, id := range slices.Backward(ids) {
				if err := inOneTx(func(tx pgx.Tx) error {
					_, _, err := records.ClaimRow(ctx, tx, id, now, 30*time.Second)
					return err
				}); err != nil {
					claimed <- err
					return
				}
			}
			claimed <- nil
		}()
		go func() {
			<-start
			dropped <- inOneTx(func(tx pgx.Tx) error {
				_, err := records.DropCatchUps(ctx, tx, "LEGION-1")
				return err
			})
		}()
		close(start)
		for name, err := range map[string]error{"the claims": <-claimed, "the drop": <-dropped} {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
				t.Fatalf("round %d: PostgreSQL aborted %s as a deadlock: %v", round, name, err)
			}
			if err != nil {
				t.Fatalf("round %d: %s: %v", round, name, err)
			}
		}
		if _, err := st.Pool().Exec(ctx, `delete from outbox where issue = 'LEGION-1'`); err != nil {
			t.Fatal(err)
		}
	}
}
