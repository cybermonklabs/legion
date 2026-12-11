package store

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const testFactLockSQL = "select k, pg_advisory_xact_lock(k) from (select hashtext('legion.apply_fact')::bigint as k) key"

type lockEvent struct {
	label    string
	key      int64
	pair     bool
	duration time.Duration
	took     bool
}
type lockRecorder struct {
	mu           sync.Mutex
	waits, holds []lockEvent
}

func (r *lockRecorder) LockWaited(label string, key int64, pair bool, d time.Duration, took bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.waits = append(r.waits, lockEvent{label: label, key: key, pair: pair, duration: d, took: took})
}
func (r *lockRecorder) LockHeld(label string, d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holds = append(r.holds, lockEvent{label: label, duration: d, took: true})
}
func (r *lockRecorder) counts() (int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.waits), len(r.holds)
}

type startingLockRecorder struct {
	*lockRecorder
	starting chan struct{}
}

func (r *startingLockRecorder) LockWaitStarted(label string) func(int64, bool, bool) {
	start := time.Now()
	r.starting <- struct{}{}
	return func(key int64, pair, took bool) {
		if took {
			r.LockWaited(label, key, pair, time.Since(start), true)
		}
	}
}

type keyObservation struct {
	key  advisoryKey
	took bool
}

type keyRecorder struct {
	lockRecorder
	keys []keyObservation
}

func (r *keyRecorder) LockWaitStarted(label string) func(int64, bool, bool) {
	start := time.Now()
	return func(value int64, pair, took bool) {
		r.keys = append(r.keys, keyObservation{advisoryKey{value: value, pair: pair}, took})
		if took {
			r.LockWaited(label, value, pair, time.Since(start), true)
		}
	}
}

func TestObserverReceivesActualKeyAndDistinguishesLockSpaces(t *testing.T) {
	st := emptyStore(t)
	observer := &keyRecorder{}
	st.Pool().SetLockObserver(observer)
	err := Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, step := range []struct {
			label string
			pair  bool
			sql   string
		}{
			{"apply_fact", false, "select k, pg_advisory_xact_lock(k) from (select 4::bigint as k) keys"},
			{"catch_up", false, "select k, pg_advisory_xact_lock(k) from (select (2 + 2)::bigint as k) keys"},
			{"pause_issue", true, "select 4::bigint, pg_advisory_xact_lock(0::int, 4::int)"},
		} {
			if err := TakeXactLock(ctx, tx, step.label, step.pair, step.sql); err != nil {
				return err
			}
		}
		var locks int
		if err := tx.QueryRow(ctx, "select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and classid = 0 and objid = 4 and objsubid in (1, 2)").Scan(&locks); err != nil {
			return err
		}
		if locks != 2 {
			t.Errorf("PostgreSQL holds %d matching keys, want one in each space", locks)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []keyObservation{{advisoryKey{value: 4}, true}, {advisoryKey{value: 4}, false}, {advisoryKey{value: 4, pair: true}, true}}
	if !slices.Equal(observer.keys, want) {
		t.Fatalf("observed keys = %+v, want %+v", observer.keys, want)
	}
	if takes, holds := observer.counts(); takes != 2 || holds != 2 {
		t.Fatalf("takes=%d holds=%d, want two each", takes, holds)
	}
}

func TestPauseLockReportsPostgresPairKey(t *testing.T) {
	st := emptyStore(t)
	ctx := context.Background()
	var first, second int32
	if err := st.Pool().QueryRow(ctx, "select hashtext('legion.pause.issue'), hashtext('LEGION-1')").Scan(&first, &second); err != nil {
		t.Fatal(err)
	}
	want := int64(uint64(uint32(first))<<32 | uint64(uint32(second)))
	observer := &keyRecorder{}
	st.Pool().SetLockObserver(observer)
	err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := LockIssueForPause(ctx, tx, "LEGION-1"); err != nil {
			return err
		}
		var held bool
		if err := tx.QueryRow(ctx, "select exists(select 1 from pg_locks where pid=pg_backend_pid() and locktype='advisory' and classid=$1 and objid=$2 and objsubid=2)", int64(uint32(first)), int64(uint32(second))).Scan(&held); err != nil {
			return err
		}
		if !held {
			return errors.New("PostgreSQL did not hold the expected two-key lock")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(observer.keys) != 1 || observer.keys[0] != (keyObservation{advisoryKey{value: want, pair: true}, true}) {
		t.Fatalf("observed keys = %+v, want pair %d", observer.keys, want)
	}
}

func TestTryLockCountsARefusal(t *testing.T) {
	t.Run("merge_read", testMergeReadLockCountsARefusal)
	t.Run("project", testProjectLockCountsARefusal)
}

func testMergeReadLockCountsARefusal(t *testing.T) {
	ctx := context.Background()
	st := emptyStore(t)
	var key int64
	if err := st.Pool().QueryRow(ctx, "select hashtext('legion.merge_read')::bigint").Scan(&key); err != nil {
		t.Fatal(err)
	}
	obs := &lockRecorder{}
	st.Pool().SetLockObserver(obs)
	first, ok, err := st.Pool().TakeMergeReadSlot(ctx)
	if err != nil || !ok {
		t.Fatalf("first take: %v, %v", ok, err)
	}
	defer first.Release(ctx)
	_, ok, err = st.Pool().TakeMergeReadSlot(ctx)
	if err != nil || ok {
		t.Fatalf("second take: %v, %v", ok, err)
	}
	obs.mu.Lock()
	defer obs.mu.Unlock()
	if len(obs.waits) != 2 || obs.waits[0].key != key || obs.waits[1].key != key || obs.waits[0].pair || obs.waits[1].pair || obs.waits[0].duration != 0 || obs.waits[1].duration != 0 || obs.waits[1].label != "merge_read" || obs.waits[1].took {
		t.Fatalf("waits = %+v", obs.waits)
	}
}

func TestEachLockRecordsWaitAndHold(t *testing.T) {
	t.Run("fact_turn", testFactTurnRecordsWaitAndHold)
	t.Run("pause_issue", testPauseLockRecordsWaitAndHold)
	t.Run("migrate_commit", testMigrationLockRecordsWaitAndHold)
	t.Run("migrate_rollback", testMigrationLockRecordsRollback)
}

func testFactTurnRecordsWaitAndHold(t *testing.T) {
	ctx := context.Background()
	st := emptyStore(t)
	obs := &lockRecorder{}
	started := &startingLockRecorder{lockRecorder: obs, starting: make(chan struct{}, 2)}
	st.Pool().SetLockObserver(started)
	release, err := st.Pool().FactTurn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	<-started.starting
	taken := make(chan func(), 1)
	go func() {
		next, err := st.Pool().FactTurn(ctx)
		if err != nil {
			taken <- nil
			return
		}
		taken <- next
	}()
	<-started.starting
	time.Sleep(300 * time.Millisecond)
	release()
	next := <-taken
	if next == nil {
		t.Fatal("second turn failed")
	}
	waits, holds := obs.counts()
	if waits != 2 || holds != 1 {
		t.Fatalf("before release: waits=%d holds=%d", waits, holds)
	}
	next()
	next()
	waits, holds = obs.counts()
	if waits != 2 || holds != 2 {
		t.Fatalf("after release: waits=%d holds=%d", waits, holds)
	}
	obs.mu.Lock()
	defer obs.mu.Unlock()
	if obs.waits[1].duration < 300*time.Millisecond {
		t.Fatalf("wait=%s", obs.waits[1].duration)
	}
}

func TestAReentrantTakeCountsOneHold(t *testing.T) {
	st := emptyStore(t)
	obs := &lockRecorder{}
	st.Pool().SetLockObserver(obs)
	for _, rollback := range []bool{false, true} {
		beforeW, beforeH := obs.counts()
		err := Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if err := TakeXactLock(ctx, tx, "apply_fact", false, testFactLockSQL); err != nil {
				return err
			}
			if err := TakeXactLock(ctx, tx, "apply_fact", false, testFactLockSQL); err != nil {
				return err
			}
			w, h := obs.counts()
			if w != beforeW+1 || h != beforeH {
				return errors.New("wrong counts before transaction ends")
			}
			if rollback {
				return errors.New("rollback")
			}
			return nil
		})
		if (err != nil) != rollback {
			t.Fatalf("transaction = %v, rollback=%v", err, rollback)
		}
		w, h := obs.counts()
		if w != beforeW+1 || h != beforeH+1 {
			t.Fatalf("ended: waits=%d holds=%d", w, h)
		}
	}
}

func testProjectLockCountsARefusal(t *testing.T) {
	ctx := context.Background()
	st := emptyStore(t)
	var key int64
	if err := st.Pool().QueryRow(ctx, "select hashtextextended('legion.daemon:LEGION', 0)").Scan(&key); err != nil {
		t.Fatal(err)
	}
	obs := &lockRecorder{}
	st.Pool().SetLockObserver(obs)
	first, err := st.TakeProject(ctx, "LEGION", ProjectLockOptions{IdleBound: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Release(ctx) }()
	if _, err := st.TakeProject(ctx, "LEGION", ProjectLockOptions{IdleBound: time.Minute}); !errors.Is(err, ErrProjectHeld) {
		t.Fatalf("second take: %v", err)
	}
	obs.mu.Lock()
	defer obs.mu.Unlock()
	if len(obs.waits) != 2 || obs.waits[0].key != key || obs.waits[1].key != key || obs.waits[0].pair || obs.waits[1].pair || obs.waits[0].duration != 0 || obs.waits[1].duration != 0 || obs.waits[0].label != "project" || !obs.waits[0].took || obs.waits[1].label != "project" || obs.waits[1].took {
		t.Fatalf("waits = %+v", obs.waits)
	}
}

func TestJoinedRollbackReleasesItsLockObservation(t *testing.T) {
	st := emptyStore(t)
	obs := &lockRecorder{}
	st.Pool().SetLockObserver(obs)
	err := Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if err := TakeXactLock(ctx, tx, "apply_fact", false, testFactLockSQL); err != nil {
				return err
			}
			return errors.New("rollback savepoint")
		})
		if err == nil {
			return errors.New("joined rollback succeeded")
		}
		if w, h := obs.counts(); w != 1 || h != 1 {
			return errors.New("savepoint hold did not end")
		}
		return TakeXactLock(ctx, tx, "apply_fact", false, testFactLockSQL)
	})
	if err != nil {
		t.Fatal(err)
	}
	if w, h := obs.counts(); w != 2 || h != 2 {
		t.Fatalf("waits=%d holds=%d, want two of each", w, h)
	}
}

func TestOnEndRunsOnceAtTheOuterTransactionEnd(t *testing.T) {
	st := emptyStore(t)
	for _, rollback := range []bool{false, true} {
		var order []string
		err := Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			OnEnd(ctx, func() { order = append(order, "outer end") })
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				OnEnd(ctx, func() { order = append(order, "joined end") })
				return nil
			}); err != nil {
				return err
			}
			if len(order) != 0 {
				return errors.New("end hook ran at savepoint release")
			}
			OnCommit(ctx, func() { order = append(order, "commit") })
			if rollback {
				return errors.New("rollback")
			}
			return nil
		})
		if (err != nil) != rollback {
			t.Fatalf("rollback=%v: %v", rollback, err)
		}
		want := 3
		if rollback {
			want = 2
		}
		if len(order) != want || order[0] != "outer end" || order[1] != "joined end" || (!rollback && order[2] != "commit") {
			t.Fatalf("rollback=%v: hooks ran %v", rollback, order)
		}
	}
}

func TestPoolStatTracksAnOpenTransaction(t *testing.T) {
	ctx := context.Background()
	st := emptyStore(t)
	before := st.Pool().Stat().AcquiredConns()
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Pool().Stat().AcquiredConns(); got != before+1 {
		t.Fatalf("open transaction: acquired=%d, before=%d", got, before)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := st.Pool().Stat().AcquiredConns(); got != before {
		t.Fatalf("after rollback: acquired=%d, before=%d", got, before)
	}
}
