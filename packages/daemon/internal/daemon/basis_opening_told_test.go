package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

type openingMark struct {
	tree, issue string
	audience    record.DesignAudience
	agent       claim.Agent
	messages    int
	opening     int
}

func (r *personHandoverRig) markOpening(tree, issue string, audience record.DesignAudience, agent claim.Agent) openingMark {
	r.t.Helper()
	return openingMark{tree: tree, issue: issue, audience: audience, agent: agent,
		messages: outboxWrites(r.t, r.pool, issue, record.OutboxKindRoleMessage), opening: r.toldRow(tree, issue, audience, agent).Opening}
}

func (r *personHandoverRig) toldRow(tree, issue string, audience record.DesignAudience, agent claim.Agent) record.DesignTold {
	r.t.Helper()
	var row record.DesignTold
	if err := store.TransactWith(r.t.Context(), r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		told, err := record.NewStore().TreeTold(ctx, tx, tree)
		row = record.ToldRow(told, issue, audience, agent)
		return err
	}); err != nil {
		r.t.Fatalf("read the told rows of %s's tree: %v", tree, err)
	}
	return row
}

func (r *personHandoverRig) openingTold(mark openingMark) bool {
	r.t.Helper()
	row := r.toldRow(mark.tree, mark.issue, mark.audience, mark.agent)
	if row.Opening <= mark.opening {
		return false
	}
	return row.OpeningOwed || outboxWrites(r.t, r.pool, mark.issue, record.OutboxKindRoleMessage) > mark.messages
}
