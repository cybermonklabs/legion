package daemon

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// openingTold says whether issue, a member of the tree whose root is tree, was told an opening of
// the standing gate since written, the count of role messages the daemon had written for issue
// before the act that opened it (outboxWrites, which needs recordOutboxWrites). The opening
// reaches each holder once (workflow's tellGateMoved and openingDelivery): as a role message
// written for issue, or, where the holder of issue's phase is owed news of the approved design, as
// the opening its told row owes (record.DesignTold.OpeningOwed), which the task that carries that
// news leads with. The words of both are written from the root's gate rows (gateOpenedMessage,
// RenderNews), which the caller reads.
func (r *personHandoverRig) openingTold(tree, issue string, written int) bool {
	r.t.Helper()
	if outboxWrites(r.t, r.pool, issue, record.OutboxKindRoleMessage) > written {
		return true
	}
	var owed bool
	if err := store.TransactWith(r.t.Context(), r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		told, err := record.NewStore().TreeTold(ctx, tx, tree)
		owed = slices.ContainsFunc(told, func(row record.DesignTold) bool { return row.Issue == issue && row.OpeningOwed })
		return err
	}); err != nil {
		r.t.Fatalf("read the told rows of %s's tree: %v", tree, err)
	}
	return owed
}
