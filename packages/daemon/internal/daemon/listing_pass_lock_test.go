package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAListingOfTheProjectAndAPassOfAdmissionDoNotWaitForEachOther(t *testing.T) {
	t.Parallel()
	rig := newReconcileRig(t)
	ended := make(chan error, 1)
	if err := store.TransactAdmission(t.Context(), rig.direct, func(ctx context.Context, tx pgx.Tx) error {
		go func() { ended <- rig.reconcile(context.Background()) }()
		testwait.Eventually(t, "the listing to wait for the pass", func() bool {
			var waiting int
			err := rig.direct.QueryRow(t.Context(), "select count(*) from pg_stat_activity where datname = current_database() and "+lockwaittest.Waiting).Scan(&waiting)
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
