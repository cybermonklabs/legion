package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// openingMark is what openingTold compares with, read before the act that opens the standing
// gate: the role messages the daemon had written for issue (outboxWrites, which needs
// recordOutboxWrites) and the number of the last settlement of the gate's opening on issue's told
// row for audience, in the tree whose root is tree.
type openingMark struct {
	tree, issue string
	audience    record.DesignAudience
	messages    int
	opening     int
}

// markOpening is issue's openingMark now.
func (r *personHandoverRig) markOpening(tree, issue string, audience record.DesignAudience) openingMark {
	r.t.Helper()
	return openingMark{tree: tree, issue: issue, audience: audience,
		messages: outboxWrites(r.t, r.pool, issue, record.OutboxKindRoleMessage), opening: r.toldRow(tree, issue, audience).Opening}
}

// toldRow is issue's told row for audience in the tree whose root is tree, the zero row where there
// is none. Each agent of an issue holds a record of its own (record.DesignTold.Agent), so it is the
// one of them whose opening was settled last, the record of whichever agent the opening reached.
func (r *personHandoverRig) toldRow(tree, issue string, audience record.DesignAudience) record.DesignTold {
	r.t.Helper()
	row := record.DesignTold{Issue: issue, Audience: audience}
	if err := store.TransactWith(r.t.Context(), r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		told, err := record.NewStore().TreeTold(ctx, tx, tree)
		for _, candidate := range told {
			if candidate.Issue == issue && candidate.Audience == audience && candidate.Opening >= row.Opening {
				row = candidate
			}
		}
		return err
	}); err != nil {
		r.t.Fatalf("read the told rows of %s's tree: %v", tree, err)
	}
	return row
}

// openingTold says whether mark's holder was told an opening of the standing gate since mark. Each
// opening settles the opening on the told row of every holder it addresses, and so does each close
// (workflow's tellGateMoved, record.Store.SettleOpening and CloseOpenings), so the row's number
// rises past the mark; the caller's own check that the step stands open rules out a close. The
// opening reaches the holder once (workflow's openingDelivery): as a role message written for its
// issue since mark, or, where the holder is owed news of the approved design, as the opening its
// told row owes (record.DesignTold.OpeningOwed), which the task that carries that news leads with.
// The words of both are written from the root's gate rows (gateOpenedMessage, RenderNews), which
// the caller reads.
func (r *personHandoverRig) openingTold(mark openingMark) bool {
	r.t.Helper()
	row := r.toldRow(mark.tree, mark.issue, mark.audience)
	if row.Opening <= mark.opening {
		return false
	}
	return row.OpeningOwed || outboxWrites(r.t, r.pool, mark.issue, record.OutboxKindRoleMessage) > mark.messages
}
