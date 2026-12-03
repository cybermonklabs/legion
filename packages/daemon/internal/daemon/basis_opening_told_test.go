package daemon

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/texts"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// namesBasis says whether bases, the steps a text names as standing open on an ancestor's approval
// (texts.BasisStep), holds a row that states every field want sets: want's zero fields are
// not asked.
func namesBasis(bases []texts.BasisStep, want texts.BasisStep) bool {
	return slices.ContainsFunc(bases, func(have texts.BasisStep) bool {
		return (want.Step == "" || have.Step == want.Step) && (want.Version == 0 || have.Version == want.Version) &&
			(want.BasisIssue == "" || have.BasisIssue == want.BasisIssue) &&
			(want.BasisDocument == "" || have.BasisDocument == want.BasisDocument) &&
			(want.BasisVersion == 0 || have.BasisVersion == want.BasisVersion)
	})
}

// openingMark is what openingTold compares with, read before the act that opens the standing
// gate: the role messages the daemon had written for issue (outboxWrites, which needs
// recordOutboxWrites) and the number of the last settlement of the gate's opening on the told row
// of agent, of issue's audience, in the tree whose root is tree.
type openingMark struct {
	tree, issue string
	audience    record.DesignAudience
	agent       claim.Agent
	messages    int
	opening     int
}

// markOpening is issue's openingMark now, for agent's record.
func (r *personHandoverRig) markOpening(tree, issue string, audience record.DesignAudience, agent claim.Agent) openingMark {
	r.t.Helper()
	return openingMark{tree: tree, issue: issue, audience: audience, agent: agent,
		messages: outboxWrites(r.t, r.pool, issue, record.OutboxKindRoleMessage), opening: r.toldRow(tree, issue, audience, agent).Opening}
}

// toldRow is the told row of agent for issue's audience in the tree whose root is tree, as the
// daemon reads it for that agent (record.ToldRow): the agent the act settles the opening for, the
// agent of the step that holds the issue, whose record its credits and openings reach.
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

// openingNamesBasis says whether issue, a member of the tree whose root is tree, was told the
// standing gate's opening with a basis row that states every field want sets (namesBasis): the
// step, the root's version registered, which no person approved, and the ancestor, its document
// and the version a person approved. The opening reaches each holder once (workflow's
// openingDelivery): as a gate-moved role message queued on issue, or, where the holder of issue's
// phase is owed news of the approved design, as the opening the told row of agent, the agent of
// the step that holds issue, owes, which the task that carries that news leads with. This rig
// sends no such task, so its gate fields are the record the send renders: workflow.NewsRecord over
// the root's gate rows, for the deployment of spec alone this rig runs.
func (r *personHandoverRig) openingNamesBasis(tree, issue string, agent claim.Agent, want texts.BasisStep) bool {
	r.t.Helper()
	for _, moved := range r.gateMoves(issue) {
		if moved.Gate == texts.GateOpened && namesBasis(moved.Bases, want) {
			return true
		}
	}
	if !r.toldRow(tree, issue, record.AudienceHolder, agent).OpeningOwed {
		return false
	}
	news := workflow.NewsRecord(workflow.News{Audience: record.AudienceHolder, Tree: tree, Issue: issue, Gates: r.gates(tree), OpeningOwed: true})
	return namesBasis(news.Bases, want)
}

// openingTold says whether mark's holder was told an opening of the standing gate since mark. Each
// opening settles the opening on the told row of every holder it addresses, and so does each close
// (workflow's tellGateMoved, record.Store.SettleOpening and CloseOpenings), so the row's number
// rises past the mark; the caller's own check that the step stands open rules out a close. The
// opening reaches the holder once (workflow's openingDelivery): as a role message written for its
// issue since mark, or, where the holder is owed news of the approved design, as the opening its
// told row owes (record.DesignTold.OpeningOwed), which the task that carries that news leads with.
// The fields of both are written from the root's gate rows (workflow's tellGateMoved, NewsRecord),
// which the caller reads (openOnBasisRow, openingNamesBasis).
func (r *personHandoverRig) openingTold(mark openingMark) bool {
	r.t.Helper()
	row := r.toldRow(mark.tree, mark.issue, mark.audience, mark.agent)
	if row.Opening <= mark.opening {
		return false
	}
	return row.OpeningOwed || outboxWrites(r.t, r.pool, mark.issue, record.OutboxKindRoleMessage) > mark.messages
}
