package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/blockers"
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
