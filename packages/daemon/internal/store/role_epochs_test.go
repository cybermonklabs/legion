package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

func TestAClearAtALowerEpochLeavesTheClaimAsItWas(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	held := tmuxClaim("legion-LEGION-209-implementer")
	held.Session = "ses_old"
	role := string(held.Token)
	if _, err := st.PutClaim(ctx, held); err != nil {
		t.Fatalf("seed the claim: %v", err)
	}
	cleared := func(epoch uint64) supervise.Claim {
		c := held
		c.Session, c.SessionFile, c.ClearedAtEpoch = "", "", epoch
		return c
	}
	want := func(when, session string, epoch uint64) {
		t.Helper()
		c, found, err := st.ReadClaim(ctx, held.Token)
		if err != nil || !found || c.Session != session {
			t.Fatalf("%s the claim records %q (found %t, %v), want %q", when, c.Session, found, err, session)
		}
		if highest, err := st.HighestRoleEpoch(ctx, role); err != nil || highest != epoch {
			t.Fatalf("%s the highest epoch of the role is %d (%v), want %d", when, highest, err, epoch)
		}
	}

	want("before any epoch", "ses_old", 0)
	if _, err := st.PutClaim(ctx, cleared(6)); err != nil {
		t.Fatalf("the clear at epoch 6: %v", err)
	}
	want("after the clear at epoch 6", "", 6)
	if _, err := st.PutClaim(ctx, held); err != nil {
		t.Fatalf("a write with no epoch: %v", err)
	}
	want("after a write with no epoch", "ses_old", 6)

	for name, write := range map[string]func(supervise.Claim) error{
		"PutClaim": func(c supervise.Claim) error { return claimWritten(st.PutClaim(ctx, c)) },
		"PutClaimAndDelivery": func(c supervise.Claim) error {
			return claimWritten(st.PutClaimAndDelivery(ctx, c, supervise.Delivery{ID: "delivery-1", Task: "test it", QueuedAt: at(1)}))
		},
		"ReleaseHolds": func(c supervise.Claim) error {
			_, _, err := st.ReleaseHolds(ctx, c, nil)
			return err
		},
	} {
		err := write(cleared(5))
		wantRefusedRow(t, err, supervise.RuleSuperseded)
		var superseded *supervise.SupersededError
		if !errors.As(err, &superseded) || *superseded != (supervise.SupersededError{Role: role, Epoch: 5, Highest: 6}) {
			t.Fatalf("%s at epoch 5 = %v, want the refusal to name the role and both epochs", name, err)
		}
		want("after "+name+" at epoch 5", "ses_old", 6)
	}
	if _, err := st.PutClaim(ctx, cleared(6)); err != nil {
		t.Fatalf("the clear at epoch 6 again: %v", err)
	}
	want("after the same clear again", "", 6)
}

func blockedBy(t *testing.T, st *Store, what string, waiter, holder int32) {
	t.Helper()
	if overtakes(t, st, what, waiter, holder, nil) {
		t.Fatalf("%s: it did not wait", what)
	}
}

// overtakes waits until the waiter is blocked by the holder, and reports whether it ended instead, as one that waits for nothing does.
func overtakes(t *testing.T, st *Store, what string, waiter, holder int32, ended chan error) (past bool) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		select {
		case err := <-ended:
			ended <- err
			past = true
			return true
		default:
		}
		var blocked bool
		if err := st.Pool().QueryRow(context.Background(), `select $2 = any(pg_blocking_pids($1))`, waiter, holder).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked
	})
	return past
}

func begun(t *testing.T, st *Store, what string, effect func(context.Context, pgx.Tx) error) (backend int32, ended chan error) {
	t.Helper()
	pids, ended := make(chan int32, 1), make(chan error, 1)
	go func() {
		ended <- Transact(context.Background(), st.pool, func(ctx context.Context, tx pgx.Tx) error {
			var pid int32
			if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				return err
			}
			pids <- pid
			return effect(ctx, tx)
		})
	}()
	return testwait.Receive(t, what+" to begin", pids), ended
}

func TestAnEpochIsRaisedPastAClearOnlyOnceTheClearIsCommitted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	held := tmuxClaim("legion-LEGION-209-implementer")
	held.Session = "ses_old"
	if _, err := st.PutClaim(ctx, held); err != nil {
		t.Fatalf("seed the claim: %v", err)
	}
	locked, release := make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	defer free()
	blocker, blocked := begun(t, st, "the transaction that holds the claim's row", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select 1 from claims where token = $1 for update`, string(held.Token)); err != nil {
			return err
		}
		close(locked)
		<-release
		return nil
	})
	testwait.Receive(t, "the claim's row to be held", locked)

	clear, cleared := begun(t, st, "the clear at epoch 6", func(ctx context.Context, tx pgx.Tx) error {
		c := held
		c.Session, c.SessionFile, c.ClearedAtEpoch = "", "", 6
		_, err := st.putClaim(ctx, tx, c)
		return err
	})
	blockedBy(t, st, "the clear to wait for the claim's row, after its comparison", clear, blocker)
	newer, raised := begun(t, st, "the raise to epoch 7", func(ctx context.Context, tx pgx.Tx) error {
		return RaiseRoleEpoch(ctx, tx, string(held.Token), 7)
	})
	overtaken := overtakes(t, st, "the raise to epoch 7 to wait for the clear that was compared with a lower one, or to go past it", newer, clear, raised)
	free()
	for what, ended := range map[string]chan error{"the row's holder": blocked, "the clear": cleared, "the raise": raised} {
		if err := testwait.Receive(t, what+" to end", ended); err != nil {
			t.Fatalf("%s = %v", what, err)
		}
	}
	c, found, err := st.ReadClaim(ctx, held.Token)
	if err != nil || !found {
		t.Fatalf("read the claim: found %t, %v", found, err)
	}
	highest, err := st.HighestRoleEpoch(ctx, string(held.Token))
	if err != nil {
		t.Fatal(err)
	}
	if overtaken || c.Session != "" || highest != 7 {
		t.Fatalf("epoch 7 was seen before the clear at epoch 6 ended: %t, and after both the claim records the session %q at the highest epoch %d; want the clear to end first, then no session and 7",
			overtaken, c.Session, highest)
	}
}

func TestAnEpochIsRaisedPastAForwardOnlyOnceItsRecordIsCommitted(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	q, _, err := st.ReceiveQuestion(t.Context(), testerQuestion("q-forward", "dispatch:m1", "ses_tester", time.Now().UTC()))
	if err != nil {
		t.Fatalf("receive the question: %v", err)
	}
	var raised chan error
	var overtaken bool
	st.PublishWorkerEvents(func(ctx context.Context, tx pgx.Tx, _ workerevent.Event) error {
		var writing, newer int32
		if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writing); err != nil {
			return err
		}
		newer, raised = begun(t, st, "the raise to epoch 7", func(ctx context.Context, tx pgx.Tx) error {
			return RaiseRoleEpoch(ctx, tx, string(q.Token), 7)
		})
		overtaken = overtakes(t, st, "the raise to epoch 7 to wait for the forward that was compared with a lower one, or to go past it", newer, writing, raised)
		return nil
	})
	q.State, q.ForwardDelivered = QuestionForwarded, true
	if err := st.DeliverForward(t.Context(), q, workerevent.Event{Kind: workerevent.Notice, Issue: q.Issue, Session: q.Session}, 6,
		func(superseded *supervise.SupersededError) { t.Errorf("the record was left out: %v", superseded) }, QuestionReceived); err != nil {
		t.Fatalf("deliver the forward at epoch 6: %v", err)
	}
	if raised == nil {
		t.Fatal("UNKNOWN: the forward queued no record, so this case tests nothing")
	}
	if err := testwait.Receive(t, "the raise to epoch 7 to commit", raised); err != nil {
		t.Fatal(err)
	}
	if overtaken {
		t.Fatal("epoch 7 was seen before the forward that was compared with epoch 6 ended, and its record was written all the same")
	}
	if highest, err := st.HighestRoleEpoch(t.Context(), string(q.Token)); err != nil || highest != 7 {
		t.Fatalf("the highest epoch of the role is %d, %v; want 7", highest, err)
	}
}

func TestAnEpochCommittedBeforeTheEffectsCommitRefusesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	const role = "legion-legion-legion-209-architect"
	raised, commit, first := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		first <- Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := RaiseRoleEpoch(ctx, tx, role, 7); err != nil {
				return err
			}
			close(raised)
			<-commit
			return nil
		})
	}()
	testwait.Receive(t, "the first transaction to raise the epoch to 7", raised)

	backend, effect := make(chan int32, 1), make(chan error, 1)
	go func() {
		effect <- Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
			var pid int32
			if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				return err
			}
			backend <- pid
			return RaiseRoleEpoch(ctx, tx, role, 6)
		})
	}()
	pid := testwait.Receive(t, "the effect's transaction to begin", backend)
	testwait.Eventually(t, "the effect at epoch 6 to wait for the transaction that raises the role to 7", func() bool {
		var waits bool
		if err := st.Pool().QueryRow(ctx, `select cardinality(pg_blocking_pids($1)) > 0`, pid).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits
	})
	close(commit)
	if err := testwait.Receive(t, "the first transaction to commit", first); err != nil {
		t.Fatalf("raise the epoch to 7: %v", err)
	}
	var superseded *supervise.SupersededError
	if err := testwait.Receive(t, "the effect at epoch 6 to end", effect); !errors.As(err, &superseded) || superseded.Highest != 7 {
		t.Fatalf("the effect at epoch 6 = %v, want it superseded by 7", err)
	}
}

func TestAnEpochIsKeptOnlyWhereItIsHigher(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	const role = "legion-legion-legion-209-architect"
	written := func() (version string, epoch int64) {
		t.Helper()
		if err := st.Pool().QueryRow(t.Context(), `select xmin::text, epoch from role_epochs where role = $1`, role).Scan(&version, &epoch); err != nil {
			t.Fatal(err)
		}
		return version, epoch
	}
	if err := KeepRoleEpoch(t.Context(), st.Pool(), role, 6); err != nil {
		t.Fatal(err)
	}
	first, _ := written()
	for _, epoch := range []uint64{6, 5} {
		if err := KeepRoleEpoch(t.Context(), st.Pool(), role, epoch); err != nil {
			t.Fatal(err)
		}
		if version, kept := written(); version != first || kept != 6 {
			t.Fatalf("epoch %d after 6 left %d in a row that was written again: %t; want 6 in the same row", epoch, kept, version != first)
		}
	}
	if err := KeepRoleEpoch(t.Context(), st.Pool(), role, 7); err != nil {
		t.Fatal(err)
	}
	if _, kept := written(); kept != 7 {
		t.Fatalf("epoch 7 after 6 left %d, want 7", kept)
	}
	if err := KeepRoleEpoch(t.Context(), st.Pool(), role, 1<<63); err == nil {
		t.Fatal("an epoch that fits no bigint was kept")
	}
}
