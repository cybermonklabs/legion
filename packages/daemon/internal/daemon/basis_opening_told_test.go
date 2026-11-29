package daemon

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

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

// openingTold says whether issue, a member of the tree whose root is tree, was told the standing
// gate's opening with a basis row that states every field want sets (namesBasis): the step, the
// root's version registered, which no person approved, and the ancestor, its document and the
// version a person approved. The opening reaches each holder once (workflow's openingDelivery): as
// a gate-moved role message queued on issue, or, where the holder of issue's phase is owed news of
// the approved design, as the opening its told row owes, which the task that carries that news
// leads with. This rig sends no such task, so its gate fields are the record the send renders:
// workflow.NewsRecord over the root's gate rows, for the deployment of spec alone this rig runs.
func (r *personHandoverRig) openingTold(tree, issue string, want texts.BasisStep) bool {
	r.t.Helper()
	for _, moved := range r.gateMoves(issue) {
		if moved.Gate == texts.GateOpened && namesBasis(moved.Bases, want) {
			return true
		}
	}
	var owed bool
	if err := store.TransactWith(r.t.Context(), r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		told, err := record.NewStore().TreeTold(ctx, tx, tree)
		owed = slices.ContainsFunc(told, func(row record.DesignTold) bool { return row.Issue == issue && row.OpeningOwed })
		return err
	}); err != nil {
		r.t.Fatalf("read the told rows of %s's tree: %v", tree, err)
	}
	news := workflow.NewsRecord(workflow.News{Audience: record.AudienceHolder, Tree: tree, Issue: issue, Gates: r.gates(tree), OpeningOwed: true})
	return owed && namesBasis(news.Bases, want)
}
