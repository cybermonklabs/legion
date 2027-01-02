package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/blockers"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

func TestAListingOfTheProjectAndAPassOfAdmissionDoNotWaitForEachOther(t *testing.T) {
	t.Parallel()
	rig := newReconcileRig(t)
	ended := make(chan error, 1)
	if err := store.TransactAdmission(t.Context(), rig.direct, func(ctx context.Context, tx pgx.Tx) error {
		go func() { ended <- rig.reconcile(context.Background()) }()
		testwait.Eventually(t, "the listing to wait for the pass", func() bool {
			var waiting int
			err := rig.direct.QueryRow(t.Context(), lockwaittest.CountWaiting).Scan(&waiting)
			return err == nil && waiting == 1
		})
		return blockers.Reconcile(ctx, tx, record.NewStore(), "CAPTURE", rig.listing)
	}); err != nil {
		t.Errorf("the pass that copies the same issue ended with %v", err)
	}
	if err := testwait.Receive(t, "the listing to end", ended); err != nil {
		t.Errorf("the listing ended with %v", err)
	}
}

func TestTwoListingsThatEndTheSameStopDoNotWaitForEachOther(t *testing.T) {
	t.Parallel()
	sessionA, sessionB := dispatch.Actor{Kind: "session", ID: "ses_a"}, dispatch.Actor{Kind: "session", ID: "ses_b"}
	w, _, _ := writeBoard(t, "backlog", 2, []json.RawMessage{listedSessionMove(2, sessionA, "backlog", "")}, nil)
	if err := w.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.handlers = admit.Handlers(w.records, w.dispatchProject, w.engine, w.admission)
	replay := func(upTo int64) <-chan error {
		stopped, ended := readIssue(t, w.pool, writeChild), make(chan error, 1)
		events := []json.RawMessage{
			listedSessionMove(3, sessionA, "todo", ""),
			listedSessionMove(4, sessionB, "backlog", ""),
			listedSessionMove(5, listedProofPerson, "in_progress", ""),
		}
		go func() { ended <- w.applyStoppedTodo(context.Background(), stopped, events, upTo) }()
		return ended
	}
	waiting := func(want int) func() bool {
		return func() bool {
			var locks int
			err := w.pool.QueryRow(t.Context(), lockwaittest.CountWaiting).Scan(&locks)
			return err == nil && locks+w.pool.FactGateWaiting() == want
		}
	}
	var newer, older <-chan error
	if err := store.TransactAdmission(t.Context(), w.pool, func(context.Context, pgx.Tx) error {
		newer = replay(5)
		testwait.Eventually(t, "the listing that read a later park to wait for the pass", waiting(1))
		older = replay(3)
		testwait.Eventually(t, "the listing that read the todo alone to wait too", waiting(2))
		return nil
	}); err != nil {
		t.Fatalf("run the pass: %v", err)
	}
	if err := testwait.Receive(t, "the listing that read a later park to end", newer); err != nil {
		t.Errorf("the listing that read a later park ended with %v", err)
	}
	if err := testwait.Receive(t, "the listing that read the todo alone to end", older); err != nil {
		t.Errorf("the listing that read the todo alone ended with %v", err)
	}
	if got := backlogStopHoldOf(t, w.pool, writeChild); got.by != writeChild || got.actor != "session:ses_b" || got.seq != 4 {
		t.Errorf("%s is held %+v, want by itself as session:ses_b at 4", writeChild, got)
	}
}
