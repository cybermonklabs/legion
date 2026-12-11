package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type lockEvent struct { label string; duration time.Duration; took bool }
type lockRecorder struct { mu sync.Mutex; waits, holds []lockEvent }
func (r *lockRecorder) LockWaited(label string, d time.Duration, took bool) { r.mu.Lock(); defer r.mu.Unlock(); r.waits = append(r.waits, lockEvent{label, d, took}) }
func (r *lockRecorder) LockHeld(label string, d time.Duration) { r.mu.Lock(); defer r.mu.Unlock(); r.holds = append(r.holds, lockEvent{label, d, true}) }
func (r *lockRecorder) counts() (int, int) { r.mu.Lock(); defer r.mu.Unlock(); return len(r.waits), len(r.holds) }

type startingLockRecorder struct { *lockRecorder; starting chan struct{} }
func (r *startingLockRecorder) LockWaitStarted(label string) func(bool) {
	start := time.Now()
	r.starting <- struct{}{}
	return func(took bool) { if took { r.LockWaited(label, time.Since(start), true) } }
}

func TestTryLockCountsARefusal(t *testing.T) {
	ctx := context.Background()
	st := emptyStore(t)
	obs := &lockRecorder{}; st.Pool().SetLockObserver(obs)
	first, ok, err := st.Pool().TakeMergeReadSlot(ctx); if err != nil || !ok { t.Fatalf("first take: %v, %v", ok, err) }; defer first.Release(ctx)
	_, ok, err = st.Pool().TakeMergeReadSlot(ctx); if err != nil || ok { t.Fatalf("second take: %v, %v", ok, err) }
	obs.mu.Lock(); defer obs.mu.Unlock()
	if len(obs.waits) != 2 || obs.waits[1].label != "merge_read" || obs.waits[1].took { t.Fatalf("waits = %+v", obs.waits) }
}

func TestEachLockRecordsWaitAndHold(t *testing.T) {
	ctx := context.Background()
	st := emptyStore(t); obs := &lockRecorder{}
	started := &startingLockRecorder{lockRecorder: obs, starting: make(chan struct{}, 2)}
	st.Pool().SetLockObserver(started)
	release, err := st.Pool().FactTurn(ctx); if err != nil { t.Fatal(err) }
	<-started.starting
	taken := make(chan func(), 1)
	go func() { next, err := st.Pool().FactTurn(ctx); if err != nil { taken <- nil; return }; taken <- next }()
	<-started.starting
	time.Sleep(300*time.Millisecond); release()
	next := <-taken; if next == nil { t.Fatal("second turn failed") }
	waits, holds := obs.counts(); if waits != 2 || holds != 1 { t.Fatalf("before release: waits=%d holds=%d", waits, holds) }
	next(); next()
	waits, holds = obs.counts(); if waits != 2 || holds != 2 { t.Fatalf("after release: waits=%d holds=%d", waits, holds) }
	obs.mu.Lock(); defer obs.mu.Unlock(); if obs.waits[1].duration < 300*time.Millisecond { t.Fatalf("wait=%s", obs.waits[1].duration) }
}

func TestAReentrantTakeCountsOneHold(t *testing.T) {
	st := emptyStore(t); obs := &lockRecorder{}; st.Pool().SetLockObserver(obs)
	for _, rollback := range []bool{false, true} {
		beforeW, beforeH := obs.counts()
		err := Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			const sql = "select pg_advisory_xact_lock(hashtext('legion.apply_fact'))"
			if err := TakeXactLock(ctx, tx, "apply_fact", sql); err != nil { return err }
			if err := TakeXactLock(ctx, tx, "apply_fact", sql); err != nil { return err }
			w, h := obs.counts(); if w != beforeW+1 || h != beforeH { return errors.New("wrong counts before transaction ends") }
			if rollback { return errors.New("rollback") }; return nil
		})
		if (err != nil) != rollback { t.Fatalf("transaction = %v, rollback=%v", err, rollback) }
		w, h := obs.counts(); if w != beforeW+1 || h != beforeH+1 { t.Fatalf("ended: waits=%d holds=%d", w, h) }
	}
}

func TestProjectLockCountsARefusal(t *testing.T) {
	ctx := context.Background()
	st := emptyStore(t)
	obs := &lockRecorder{}
	st.Pool().SetLockObserver(obs)
	first, err := st.TakeProject(ctx, "LEGION", ProjectLockOptions{IdleBound: time.Minute})
	if err != nil { t.Fatal(err) }
	defer first.Release(ctx)
	if _, err := st.TakeProject(ctx, "LEGION", ProjectLockOptions{IdleBound: time.Minute}); !errors.Is(err, ErrProjectHeld) { t.Fatalf("second take: %v", err) }
	obs.mu.Lock()
	defer obs.mu.Unlock()
	if len(obs.waits) != 2 || obs.waits[0].label != "project" || !obs.waits[0].took || obs.waits[1].label != "project" || obs.waits[1].took { t.Fatalf("waits = %+v", obs.waits) }
}

func TestJoinedRollbackReleasesItsLockObservation(t *testing.T) {
	st := emptyStore(t)
	obs := &lockRecorder{}
	st.Pool().SetLockObserver(obs)
	err := Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if err := TakeXactLock(ctx, tx, "apply_fact", "select pg_advisory_xact_lock(hashtext('legion.apply_fact'))"); err != nil { return err }
			return errors.New("rollback savepoint")
		})
		if err == nil { return errors.New("joined rollback succeeded") }
		if w, h := obs.counts(); w != 1 || h != 1 { return errors.New("savepoint hold did not end") }
		return TakeXactLock(ctx, tx, "apply_fact", "select pg_advisory_xact_lock(hashtext('legion.apply_fact'))")
	})
	if err != nil { t.Fatal(err) }
	if w, h := obs.counts(); w != 2 || h != 2 { t.Fatalf("waits=%d holds=%d, want two of each", w, h) }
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
			}); err != nil { return err }
			if len(order) != 0 { return errors.New("end hook ran at savepoint release") }
			OnCommit(ctx, func() { order = append(order, "commit") })
			if rollback { return errors.New("rollback") }
			return nil
		})
		if (err != nil) != rollback { t.Fatalf("rollback=%v: %v", rollback, err) }
		want := 3
		if rollback { want = 2 }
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
	if err != nil { t.Fatal(err) }
	if got := st.Pool().Stat().AcquiredConns(); got != before+1 { t.Fatalf("open transaction: acquired=%d, before=%d", got, before) }
	if err := tx.Rollback(ctx); err != nil { t.Fatal(err) }
	if got := st.Pool().Stat().AcquiredConns(); got != before { t.Fatalf("after rollback: acquired=%d, before=%d", got, before) }
}
