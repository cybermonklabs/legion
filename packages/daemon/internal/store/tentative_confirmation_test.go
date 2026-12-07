package store

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// tentativeConfirmationVersion is the version of 20261204100329_tentative_confirmation, so a test
// that runs the ways back across it names its step.
const tentativeConfirmationVersion = 20261204100329

// tentativeConfirmationRelease names the release whose way back the migration's header carries, as
// a failure to read that block names it.
const tentativeConfirmationRelease = "the release that marks a tentative confirmation"

// A delivery's mark of a tentative confirmation (supervise.Delivery.ConfirmedTentatively) is
// pending_task_deliveries.tentative_confirmed_at (20261204100329_tentative_confirmation), the
// confirmation it marks, and both reads of a claim a machine is built from read it as a mark only
// where it equals confirmed_at (claimSelect): the restart's (Claims) and the rebuild's after a
// refused claim write (ReadClaim). A delivery written with the mark reads back marked, and the
// same delivery written again without it reads back unmarked. A row whose confirmed_at a write of
// the release before moved reads back unmarked too: that write is an upsert of its own columns,
// which moves confirmed_at and leaves this column as it stood, so after a rollback and a
// roll-forward the column names a confirmation the row no longer holds.
//
// The control: a read that took the column as a mark wherever it is not null reads the last row
// marked, and a restart would take back a later confirmation that proved the task ran.
func TestATentativeConfirmationsMarkIsReadOnlyBesideTheConfirmationItMarks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	if err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	unmarked := supervise.Delivery{
		ID: "delivery-1", Task: "implement the plan", Phase: phase.Implementing, Generation: 4,
		QueuedAt: at(1), DeliveredAt: at(2), MarkedBy: "delivery-1", Prompted: true, ConfirmedAt: at(3),
	}
	marked := unmarked
	marked.ConfirmedTentatively = true
	put := func(d supervise.Delivery) {
		t.Helper()
		if err := store.PutDelivery(ctx, c.Token, d); err != nil {
			t.Fatalf("put the delivery marked %t: %v", d.ConfirmedTentatively, err)
		}
	}
	// wantRead fails unless both reads hold the delivery, its confirmation marked tentative as want.
	wantRead := func(when string, want bool) {
		t.Helper()
		restarted := onlyClaim(t, store).Pending
		rebuilt, found, err := store.ReadClaim(ctx, c.Token)
		if err != nil || !found {
			t.Fatalf("%s the rebuild's read = %t, %v; want the claim", when, found, err)
		}
		for _, read := range []struct {
			name string
			got  *supervise.Delivery
		}{{"the restart's read (Claims)", restarted}, {"the rebuild's read (ReadClaim)", rebuilt.Pending}} {
			if read.got == nil || read.got.ID != unmarked.ID {
				t.Fatalf("%s %s holds %+v, want %s", when, read.name, read.got, unmarked.ID)
			}
			if read.got.ConfirmedTentatively != want {
				t.Fatalf("%s %s reads the confirmation at %v marked tentative %t, want %t",
					when, read.name, read.got.ConfirmedAt, read.got.ConfirmedTentatively, want)
			}
		}
	}

	put(marked)
	wantRead("after a write with the mark,", true)

	put(unmarked)
	wantRead("after the write without it,", false)
	var column *string
	if err := store.Pool().QueryRow(ctx, `select tentative_confirmed_at::text from pending_task_deliveries where claim_token = $1`,
		string(c.Token)).Scan(&column); err != nil {
		t.Fatalf("read the column after the write without the mark: %v", err)
	}
	if column != nil {
		t.Fatalf("after the write without the mark tentative_confirmed_at holds %s, want null", *column)
	}

	put(marked)
	// The release before's write of the next confirmation moves confirmed_at alone.
	if _, err := store.Pool().Exec(ctx, `update pending_task_deliveries set confirmed_at = $2 where claim_token = $1`,
		string(c.Token), at(4)); err != nil {
		t.Fatalf("move confirmed_at as the release before writes it: %v", err)
	}
	var left bool
	if err := store.Pool().QueryRow(ctx, `select tentative_confirmed_at = $2 from pending_task_deliveries where claim_token = $1`,
		string(c.Token), at(3)).Scan(&left); err != nil || !left {
		t.Fatalf("after the release before's write tentative_confirmed_at is the earlier confirmation %t (%v), want it left so: this test proves nothing", left, err)
	}
	wantRead("after the release before moved confirmed_at,", false)
}
