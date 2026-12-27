package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
