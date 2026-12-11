package treelifecycle_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/lockobserve"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

type observedLocks struct {
	mu           sync.Mutex
	waits, holds []time.Duration
	labels       []string
}

func (o *observedLocks) LockWaited(label string, _ int64, _ bool, d time.Duration, took bool) {
	if took {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.labels = append(o.labels, label)
		o.waits = append(o.waits, d)
	}
}

func (o *observedLocks) LockWaitStarted(label string) func(int64, bool, lockobserve.Outcome) {
	start := time.Now()
	return func(key int64, pair bool, outcome lockobserve.Outcome) {
		if outcome == lockobserve.Taken {
			o.LockWaited(label, key, pair, time.Since(start), true)
		}
	}
}
func (o *observedLocks) LockHeld(label string, d time.Duration) {
	if label == "apply_fact" {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.holds = append(o.holds, d)
	}
}
func (o *observedLocks) snapshot() (int, int, time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var d time.Duration
	if len(o.waits) > 0 {
		d = o.waits[0]
	}
	return len(o.waits), len(o.holds), d
}

func TestEachLockRecordsWaitAndHold(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		name := "commit"
		if rollback {
			name = "rollback"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			dsn := testdb.Database(t, "lifecycle_lock_series")
			st, err := store.Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { cancel(); st.Close() }()
			raw, err := pgxpool.New(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			holder, err := raw.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock(hashtext('legion.apply_fact'))"); err != nil {
				t.Fatal(err)
			}
			obs := &observedLocks{}
			st.Pool().SetLockObserver(obs)
			pid := make(chan int32, 1)
			entered := make(chan struct{})
			finish := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				done <- store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					pid <- int32(tx.Conn().PgConn().PID())
					if err := treelifecycle.Serialize(ctx, tx); err != nil {
						return err
					}
					if err := intake.SerializeFacts(ctx, tx); err != nil {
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
				err := raw.QueryRow(ctx, "select exists(select 1 from pg_stat_activity where pid=$1 and "+lockwaittest.WaitingOn("advisory")+")", backend).Scan(&waiting)
				if err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				if ctx.Err() != nil {
					t.Fatal(ctx.Err())
				}
				time.Sleep(10 * time.Millisecond)
			}
			time.Sleep(300 * time.Millisecond)
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case <-entered:
			case err := <-done:
				t.Fatalf("serialize: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if takes, holds, waited := obs.snapshot(); takes != 1 || holds != 0 || waited < 300*time.Millisecond {
				t.Fatalf("open: takes=%d holds=%d wait=%s", takes, holds, waited)
			}
			close(finish)
			err = <-done
			if (err != nil) != rollback {
				t.Fatalf("transaction error = %v, rollback=%v", err, rollback)
			}
			if takes, holds, _ := obs.snapshot(); takes != 1 || holds != 1 {
				t.Fatalf("ended: takes=%d holds=%d, want 1 each", takes, holds)
			}
			obs.mu.Lock()
			labels := slices.Clone(obs.labels)
			obs.mu.Unlock()
			if !slices.Equal(labels, []string{"apply_fact"}) {
				t.Fatalf("take labels = %v, want [apply_fact]", labels)
			}
		})
	}
}
