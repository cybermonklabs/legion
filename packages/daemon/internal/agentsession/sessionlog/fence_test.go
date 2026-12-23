package sessionlog

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A fenced write that waits on the session's row lock while its lease runs out is refused: the
// general append judges the fence by the database's clock after the lock, as the step append does.
// Postgres reads a waiting lock's row again only when another transaction changed it, so the lock
// here is held by a transaction that changes nothing. Control: a fence judged in the locking
// statement itself lets the waiting write commit under the lease that ran out.
func TestAWriteThatWaitedOnALockPastItsLeaseIsFenced(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Second)
	ctx := testwait.Context(t)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	locker, err := pgx.ConnectConfig(ctx, l.pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close(context.Background())
	tx, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `select 1 from sessions where id = $1 for no key update`, sid); err != nil {
		t.Fatal(err)
	}
	started := mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1})
	wrote := make(chan error, 1)
	go func() {
		_, err := l.Write(ctx, sid, epoch, started)
		wrote <- err
	}()
	testwait.Eventually(t, "the write to wait on the session's row lock", func() bool {
		var waiting int
		err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
			return tx.QueryRow(ctx, pg.Observe(`select count(*) from pg_stat_activity
				where datname = current_database() and wait_event_type = 'Lock' and state = 'active'`)).Scan(&waiting)
		})
		if err != nil {
			t.Fatal(err)
		}
		return waiting == 1
	})
	waitPastExpiry(t, l, sid)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-wrote:
		if !errors.Is(err, ErrFenced) {
			t.Fatalf("a write that waited on the lock past its lease answered %v, want ErrFenced", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the write has not returned 10 s after the lock was let go")
	}
	if snap, err := l.Load(ctx, sid); err != nil || snap.Head.HeadSeq != 0 {
		t.Fatalf("the log is at seq %d (%v) after the refused write, want 0", snap.Head.HeadSeq, err)
	}
}
