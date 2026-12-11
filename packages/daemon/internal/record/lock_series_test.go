package record

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/lockobserve"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type seriesObserver struct {
	mu           sync.Mutex
	waits, holds map[string][]time.Duration
}

func (o *seriesObserver) LockWaited(label string, _ int64, _ bool, d time.Duration, took bool) {
	if took {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.waits[label] = append(o.waits[label], d)
	}
}

func (o *seriesObserver) LockWaitStarted(label string) func(int64, bool, lockobserve.Outcome) {
	start := time.Now()
	return func(key int64, pair bool, outcome lockobserve.Outcome) {
		if outcome == lockobserve.Taken {
			o.LockWaited(label, key, pair, time.Since(start), true)
		}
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
				st := migratedStore(t)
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
				obs := &seriesObserver{waits: map[string][]time.Duration{}, holds: map[string][]time.Duration{}}
				st.Pool().SetLockObserver(obs)
				pid := make(chan int32, 1)
				entered := make(chan struct{})
				finish := make(chan struct{})
				done := make(chan error, 1)
				go func() {
					done <- store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
						pid <- int32(tx.Conn().PgConn().PID())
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
							return errors.New("rollback")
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
				for {
					var waiting bool
					err := st.Pool().QueryRow(ctx, "select exists(select 1 from pg_stat_activity where pid=$1 and "+lockwaittest.WaitingOn("advisory")+")", backend).Scan(&waiting)
					must(t, err)
					if waiting {
						break
					}
					if ctx.Err() != nil {
						t.Fatal(ctx.Err())
					}
					time.Sleep(10 * time.Millisecond)
				}
				time.Sleep(300 * time.Millisecond)
				must(t, holder.Commit(ctx))
				select {
				case <-entered:
				case err := <-done:
					t.Fatalf("lock call: %v", err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				if takes, holds, wait := obs.values(row.label); takes != 1 || holds != 0 || wait < 300*time.Millisecond {
					t.Fatalf("open: takes=%d holds=%d wait=%s", takes, holds, wait)
				}
				close(finish)
				err = <-done
				if (err != nil) != rollback {
					t.Fatalf("ended: %v", err)
				}
				if takes, holds, _ := obs.values(row.label); takes != 1 || holds != 1 {
					t.Fatalf("ended: takes=%d holds=%d", takes, holds)
				}
			})
		}
	}
}

func TestCatchUpLocksCountDistinctIssuesAndNotReentrantTakes(t *testing.T) {
	st := migratedStore(t)
	obs := &seriesObserver{waits: map[string][]time.Duration{}, holds: map[string][]time.Duration{}}
	st.Pool().SetLockObserver(obs)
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
	st := migratedStore(t)
	records := NewStore()
	ctx := context.Background()
	var id int64
	inTx(t, st, func(tx pgx.Tx) {
		row, err := NewOutboxRow("LEGION-208", Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "tree", CatchUp: &CatchUp{Generation: 1, Launch: 1}}, time.Now())
		must(t, err)
		id, err = records.EnqueueID(ctx, tx, row)
		must(t, err)
	})
	obs := &seriesObserver{waits: map[string][]time.Duration{}, holds: map[string][]time.Duration{}}
	st.Pool().SetLockObserver(obs)
	err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := LockCatchUps(ctx, tx, "LEGION-208"); err != nil {
			return err
		}
		if _, _, err := records.ClaimRow(ctx, tx, id, time.Now(), time.Minute); err != nil {
			return err
		}
		if err := LockCatchUps(ctx, tx, "LEGION-209"); err != nil {
			return err
		}
		if takes, holds, _ := obs.values("catch_up"); takes != 2 || holds != 0 {
			return fmt.Errorf("open: takes=%d holds=%d, want two keys and no ended holds", takes, holds)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if takes, holds, _ := obs.values("catch_up"); takes != 2 || holds != 2 {
		t.Fatalf("ended: takes=%d holds=%d, want two each", takes, holds)
	}
}

func TestDeletedCatchUpRowRecordsNoLock(t *testing.T) {
	st := migratedStore(t)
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
	obs := &seriesObserver{waits: map[string][]time.Duration{}, holds: map[string][]time.Duration{}}
	st.Pool().SetLockObserver(obs)
	err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, claimed, err := records.ClaimRow(ctx, tx, id, time.Now(), time.Minute)
		if err != nil {
			return err
		}
		if claimed {
			return errors.New("deleted row was claimed")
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
	st := migratedStore(t)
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
	obs := &seriesObserver{waits: map[string][]time.Duration{}, holds: map[string][]time.Duration{}}
	st.Pool().SetLockObserver(obs)
	pid := make(chan int32, 1)
	done := make(chan error, 1)
	go func() {
		done <- store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			pid <- int32(tx.Conn().PgConn().PID())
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
	for {
		var waiting bool
		err := st.Pool().QueryRow(ctx, "select exists(select 1 from pg_stat_activity where pid=$1 and "+lockwaittest.WaitingOn("advisory")+")", backend).Scan(&waiting)
		must(t, err)
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("claim returned before waiting: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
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
	st := migratedStore(t)
	obs := &seriesObserver{waits: map[string][]time.Duration{}, holds: map[string][]time.Duration{}}
	st.Pool().SetLockObserver(obs)
	err := store.Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := LockCatchUps(ctx, tx, "LEGION-1"); err != nil {
			return err
		}
		err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if err := LockCatchUps(ctx, tx, "LEGION-2"); err != nil {
				return err
			}
			return errors.New("rollback savepoint")
		})
		if err == nil {
			return errors.New("joined rollback succeeded")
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
