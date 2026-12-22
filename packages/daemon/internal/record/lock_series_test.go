package record

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/metrics/metricstest"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const seriesLockDelay = 300 * time.Millisecond

var errSeriesRollback = errors.New("roll back the lock series transaction")

type seriesObserver struct {
	mu           sync.Mutex
	waits, holds map[string][]time.Duration
}

func (o *seriesObserver) LockWaited(label string, d time.Duration, took bool) {
	if took {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.waits[label] = append(o.waits[label], d)
	}
}

func (o *seriesObserver) LockHeld(label string, d time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.holds[label] = append(o.holds[label], d)
}
func (o *seriesObserver) values(label string) (int, int, time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var wait time.Duration
	if len(o.waits[label]) > 0 {
		wait = o.waits[label][0]
	}
	return len(o.waits[label]), len(o.holds[label]), wait
}

func openSeriesStore(t *testing.T) (*store.Store, *seriesObserver) {
	t.Helper()
	obs := &seriesObserver{waits: map[string][]time.Duration{}, holds: map[string][]time.Duration{}}
	return migratedStore(t, pg.WithLockObserver(obs)), obs
}

func backendPID(tx pgx.Tx) int32 { return int32(tx.Conn().PgConn().PID()) }

func waitForSeriesBlocker(t *testing.T, ctx context.Context, p *store.Pool, waiter, holder int32) {
	t.Helper()
	testwait.WithinPolling(t, 4*time.Second, testwait.Poll, "PostgreSQL waiter blocked by the record lock holder", func() bool {
		return seriesWaiterIsBlocked(t, ctx, p, waiter, holder)
	})
}

func seriesWaiterIsBlocked(t *testing.T, ctx context.Context, p *store.Pool, waiter, holder int32) bool {
	t.Helper()
	var blocked bool
	must(t, p.QueryRow(ctx, "select $1::int = any(pg_blocking_pids($2))", holder, waiter).Scan(&blocked))
	return blocked
}

func TestEachLockRecordsWaitAndHold(t *testing.T) {
	for _, row := range []struct {
		name, label, lock string
		call              func(context.Context, *Postgres, pgx.Tx, int64) error
		payload           OutboxPayload
	}{
		{"lifecycle claim", "outbox_lifecycle", "select pg_advisory_xact_lock(hashtext('legion.outbox.lifecycle:LEGION-208'))", func(ctx context.Context, s *Postgres, tx pgx.Tx, id int64) error {
			_, _, err := s.ClaimRow(ctx, tx, id, time.Now(), time.Minute)
			return err
		}, SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RolePlanner, Generation: 1}},
		{"catch-up claim", "catch_up", "select pg_advisory_xact_lock(hashtext('legion.outbox.catch-up:LEGION-208'))", func(ctx context.Context, s *Postgres, tx pgx.Tx, id int64) error {
			_, _, err := s.ClaimRow(ctx, tx, id, time.Now(), time.Minute)
			return err
		}, Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "tree", CatchUp: &CatchUp{Generation: 1, Launch: 1}}},
		{"catch-up drop", "catch_up", "select pg_advisory_xact_lock(hashtext('legion.outbox.catch-up:LEGION-208'))", func(ctx context.Context, _ *Postgres, tx pgx.Tx, _ int64) error {
			return LockCatchUps(ctx, tx, "LEGION-208")
		}, nil},
		{"hook prompts", "hook_prompts", "select pg_advisory_xact_lock(hashtextextended('hook-prompts-message:LEGION-208:planner', 0))", func(ctx context.Context, s *Postgres, tx pgx.Tx, _ int64) error {
			_, _, err := s.NameUndeliveredHookPrompt(ctx, tx, "LEGION-208", claim.RolePlanner, "prompt", time.Now(), time.Minute)
			return err
		}, nil},
		{"give-up notice", "give_up_notice", "select pg_advisory_xact_lock(hashtext('legion.intake_give_up_notice:LEGION'))", func(ctx context.Context, s *Postgres, tx pgx.Tx, _ int64) error {
			_, err := s.countIntakeGiveUp(ctx, tx, "LEGION", NoticeGiveUp{ID: 1, Consumer: "dispatch", Subject: "subject"}, time.Now())
			return err
		}, nil},
	} {
		for _, rollback := range []bool{false, true} {
			name := row.name + "/commit"
			if rollback {
				name = row.name + "/rollback"
			}
			t.Run(name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				obs := metricstest.NewLockObserver("TEST", row.label)
				st := migratedStore(t, pg.WithLockObserver(obs))
				records := NewStore()
				var id int64
				if row.payload != nil {
					inTx(t, st, func(tx pgx.Tx) {
						r, err := NewOutboxRow("LEGION-208", row.payload, time.Now())
						must(t, err)
						id, err = records.EnqueueID(ctx, tx, r)
						must(t, err)
					})
				}
				holder, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
				must(t, err)
				defer func() { _ = holder.Rollback(ctx) }()
				_, err = holder.Exec(ctx, row.lock)
				must(t, err)
				pid := make(chan int32, 1)
				entered := make(chan struct{})
				finish := make(chan struct{})
				done := make(chan error, 1)
				go func() {
					done <- store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
						pid <- backendPID(tx)
						if err := row.call(ctx, records, tx, id); err != nil {
							return err
						}
						close(entered)
						select {
						case <-finish:
						case <-ctx.Done():
							return ctx.Err()
						}
						if rollback {
							return errSeriesRollback
						}
						return nil
					})
				}()
				var backend int32
				select {
				case backend = <-pid:
				case err := <-done:
					t.Fatalf("begin: %v", err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				blocked := func() bool {
					return seriesWaiterIsBlocked(t, ctx, st.Pool(), backend, backendPID(holder))
				}
				testwait.WithinPolling(t, 4*time.Second, testwait.Poll, "PostgreSQL waiter blocked by the record lock holder", blocked)
				heldWait := obs.AssertBlockedGrowth(t, seriesLockDelay, blocked, 0, 0)
				must(t, holder.Commit(ctx))
				select {
				case <-entered:
				case err := <-done:
					t.Fatalf("lock call: %v", err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				if open := obs.AssertCounts(t, 1, 0); open.Wait < heldWait.Wait {
					t.Fatalf("wait shrank on acquisition: blocked=%g open=%g", heldWait.Wait, open.Wait)
				}
				close(finish)
				err = <-done
				if (!rollback && err != nil) || (rollback && !errors.Is(err, errSeriesRollback)) {
					t.Fatalf("ended: %v", err)
				}
				obs.AssertCounts(t, 1, 1)
			})
		}
	}
}

func TestCatchUpLocksCountDistinctIssuesAndNotReentrantTakes(t *testing.T) {
	st, obs := openSeriesStore(t)
	err := store.Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range []string{"LEGION-1", "LEGION-2", "LEGION-1"} {
			if err := LockCatchUps(ctx, tx, issue); err != nil {
				return err
			}
		}
		if takes, holds, _ := obs.values("catch_up"); takes != 2 || holds != 0 {
			return fmt.Errorf("open: takes=%d holds=%d, want 2 and 0", takes, holds)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if takes, holds, _ := obs.values("catch_up"); takes != 2 || holds != 2 {
		t.Fatalf("ended: takes=%d holds=%d, want 2 each", takes, holds)
	}
}

func TestCatchUpRowAndIssueUseTheSameLockKey(t *testing.T) {
	for _, rowFirst := range []bool{false, true} {
		name := "issue_then_row"
		if rowFirst {
			name = "row_then_issue"
		}
		t.Run(name, func(t *testing.T) {
			st, obs := openSeriesStore(t)
			records := NewStore()
			ctx := context.Background()
			var id int64
			inTx(t, st, func(tx pgx.Tx) {
				row, err := NewOutboxRow("LEGION-208", Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "tree", CatchUp: &CatchUp{Generation: 1, Launch: 1}}, time.Now())
				must(t, err)
				id, err = records.EnqueueID(ctx, tx, row)
				must(t, err)
			})
			err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				direct := func() error { return LockCatchUps(ctx, tx, "LEGION-208") }
				byRow := func() error {
					_, claimed, err := records.ClaimRow(ctx, tx, id, time.Now(), time.Minute)
					if err == nil && !claimed {
						return errors.New("due catch-up row was not claimed")
					}
					return err
				}
				first, second := direct, byRow
				if rowFirst {
					first, second = byRow, direct
				}
				if err := first(); err != nil {
					return err
				}
				// Check the actual key before the other path can take it and
				// make an incorrect first take appear correct.
				if held, err := catchUpKeyHeld(ctx, tx, "LEGION-208"); err != nil || !held {
					return fmt.Errorf("first take held the issue's PostgreSQL key=%t: %v", held, err)
				}
				if err := second(); err != nil {
					return err
				}
				if takes, holds, _ := obs.values("catch_up"); takes != 1 || holds != 0 {
					return fmt.Errorf("same key: takes=%d holds=%d, want one take and no ended hold", takes, holds)
				}
				if err := LockCatchUps(ctx, tx, "LEGION-209"); err != nil {
					return err
				}
				if held, err := catchUpKeyHeld(ctx, tx, "LEGION-209"); err != nil || !held {
					return fmt.Errorf("distinct issue's PostgreSQL key held=%t: %v", held, err)
				}
				if takes, holds, _ := obs.values("catch_up"); takes != 2 || holds != 0 {
					return fmt.Errorf("distinct key: takes=%d holds=%d, want two takes and no ended hold", takes, holds)
				}
				return nil
			})
			must(t, err)
			if takes, holds, _ := obs.values("catch_up"); takes != 2 || holds != 2 {
				t.Fatalf("ended: takes=%d holds=%d, want two each", takes, holds)
			}
		})
	}
}

func catchUpKeyHeld(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	var held bool
	err := tx.QueryRow(ctx, `select exists(select 1 from pg_locks
		where pid = pg_backend_pid() and locktype = 'advisory' and objsubid = 1 and granted
		and (classid::bigint << 32 | objid::bigint) = hashtext('legion.outbox.catch-up:' || $1)::bigint)`, issue).Scan(&held)
	return held, err
}

func TestDeletedCatchUpRowRecordsNoLock(t *testing.T) {
	st, obs := openSeriesStore(t)
	records := NewStore()
	ctx := context.Background()
	var id int64
	inTx(t, st, func(tx pgx.Tx) {
		row, err := NewOutboxRow("LEGION-208", Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "tree", CatchUp: &CatchUp{Generation: 1, Launch: 1}}, time.Now())
		must(t, err)
		id, err = records.EnqueueID(ctx, tx, row)
		must(t, err)
		_, err = tx.Exec(ctx, "delete from outbox where id = $1", id)
		must(t, err)
	})
	err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, claimed, err := records.ClaimRow(ctx, tx, id, time.Now(), time.Minute)
		if err != nil {
			return err
		}
		if claimed {
			return errors.New("deleted row was claimed")
		}
		var locks int
		if err := tx.QueryRow(ctx, "select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted").Scan(&locks); err != nil {
			return err
		}
		if locks != 0 {
			return fmt.Errorf("deleted row took %d advisory locks in PostgreSQL, want none", locks)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"catch_up", "outbox_lifecycle"} {
		if takes, holds, _ := obs.values(label); takes != 0 || holds != 0 {
			t.Errorf("%s: deleted row recorded %d takes and %d holds", label, takes, holds)
		}
	}
}

func TestCatchUpRowDeletedWhileItsClaimWaits(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	st, obs := openSeriesStore(t)
	records := NewStore()
	var id int64
	inTx(t, st, func(tx pgx.Tx) {
		row, err := NewOutboxRow("LEGION-208", Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "tree", CatchUp: &CatchUp{Generation: 1, Launch: 1}}, time.Now())
		must(t, err)
		id, err = records.EnqueueID(ctx, tx, row)
		must(t, err)
	})
	holder, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer func() { _ = holder.Rollback(ctx) }()
	_, err = holder.Exec(ctx, "select pg_advisory_xact_lock(hashtext('legion.outbox.catch-up:LEGION-208'))")
	must(t, err)
	pid := make(chan int32, 1)
	done := make(chan error, 1)
	go func() {
		done <- store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			pid <- backendPID(tx)
			_, claimed, err := records.ClaimRow(ctx, tx, id, time.Now(), time.Minute)
			if err != nil {
				return err
			}
			if claimed {
				return errors.New("deleted row was claimed")
			}
			return nil
		})
	}()
	var backend int32
	select {
	case backend = <-pid:
	case err := <-done:
		t.Fatalf("claim returned before waiting: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	waitForSeriesBlocker(t, ctx, st.Pool(), backend, backendPID(holder))
	_, err = holder.Exec(ctx, "delete from outbox where id = $1", id)
	must(t, err)
	must(t, holder.Commit(ctx))
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if takes, holds, _ := obs.values("catch_up"); takes != 1 || holds != 1 {
		t.Fatalf("selected lock recorded %d takes and %d holds, want one each", takes, holds)
	}
}

func TestCatchUpLocksRollbackOnlyTheJoinedKeys(t *testing.T) {
	st, obs := openSeriesStore(t)
	err := store.Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := LockCatchUps(ctx, tx, "LEGION-1"); err != nil {
			return err
		}
		err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if err := LockCatchUps(ctx, tx, "LEGION-2"); err != nil {
				return err
			}
			return errSeriesRollback
		})
		if !errors.Is(err, errSeriesRollback) {
			return fmt.Errorf("joined rollback: %w", err)
		}
		for _, row := range []struct {
			issue string
			held  bool
		}{{"LEGION-1", true}, {"LEGION-2", false}} {
			if held, err := catchUpKeyHeld(ctx, tx, row.issue); err != nil || held != row.held {
				return fmt.Errorf("after savepoint rollback PostgreSQL holds %s=%t, want %t: %v", row.issue, held, row.held, err)
			}
		}
		if takes, holds, _ := obs.values("catch_up"); takes != 2 || holds != 1 {
			return fmt.Errorf("after savepoint rollback: takes=%d holds=%d", takes, holds)
		}
		if err := LockCatchUps(ctx, tx, "LEGION-1"); err != nil {
			return err
		}
		return LockCatchUps(ctx, tx, "LEGION-2")
	})
	if err != nil {
		t.Fatal(err)
	}
	if takes, holds, _ := obs.values("catch_up"); takes != 3 || holds != 3 {
		t.Fatalf("ended: takes=%d holds=%d, want 3 each", takes, holds)
	}
}
