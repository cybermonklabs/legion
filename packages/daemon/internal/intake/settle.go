package intake

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Settler is a handler that holds a rule over a whole fact, decided once every handler has
// applied it: the end of each step's run the fact took an issue out of is the workflow's
// (workflow.Engine). OpenFact answers ctx carrying what the settler keeps of the fact while the
// handlers apply it, and SettleFact decides the rule over the record they left, in the fact's
// own transaction, before it commits. Each runs once per fact for each settler: a settler that
// shares its keeping with another (admission's engine) answers the same ctx, and settles once.
type Settler interface {
	OpenFact(ctx context.Context) context.Context
	SettleFact(ctx context.Context, tx pgx.Tx) error
}

// OpenSettlers opens what each of handlers that is a Settler keeps of one fact, and answers ctx
// carrying it with the settle that runs every one of them, which the caller runs after the last
// handler in the fact's transaction: ApplyFact for each fact, and the daemon's boot reconcile for
// the pass it applies in a transaction of its own.
func OpenSettlers(ctx context.Context, handlers ...Handler) (context.Context, func(context.Context, pgx.Tx) error) {
	var settlers []Settler
	for _, handler := range handlers {
		if settler, ok := handler.(Settler); ok {
			ctx = settler.OpenFact(ctx)
			settlers = append(settlers, settler)
		}
	}
	return ctx, func(ctx context.Context, tx pgx.Tx) error {
		for _, settler := range settlers {
			if err := settler.SettleFact(ctx, tx); err != nil {
				return err
			}
		}
		return nil
	}
}

// CleanupResumer applies work made possible by a confirmed cleanup in the same transaction.
type CleanupResumer interface {
	Settler
	ResumeRequestsAfterCleanup(context.Context, pgx.Tx, string) error
}

func ResumeAfterCleanup(ctx context.Context, tx pgx.Tx, tree string, handlers ...Handler) error {
	for _, handler := range handlers {
		if resumer, ok := handler.(CleanupResumer); ok {
			work := resumer.OpenFact(ctx)
			if err := resumer.ResumeRequestsAfterCleanup(work, tx, tree); err != nil {
				return err
			}
			if err := resumer.SettleFact(work, tx); err != nil {
				return err
			}
		}
	}
	return nil
}

// CleanupWaiter is a handler something waits in for a tree's cleanup to confirm: admission
// (admit.Admission), which passes a root over while its tree's cleanup is reserved
// (record.PassedTreeCleanup) or while the operator holds a tree it opened under the root's key
// (record.PassedOperatorTree). A cleanup confirms outside any fact, at a workflow tree's close row
// or an operator's close, so no fact's pass rule hears of it; TreeCleanupConfirmed is how the
// waiter hears, and admission owes the pass that admits the root.
type CleanupWaiter interface {
	TreeCleanupConfirmed()
}

// TellCleanupConfirmed tells each of handlers that is a CleanupWaiter that a tree's cleanup has
// confirmed, as OpenSettlers opens each settler among them. Each place a cleanup confirms calls it
// with the handlers it applies facts with: the outbox's tree close and the operator's.
func TellCleanupConfirmed(handlers ...Handler) {
	for _, handler := range handlers {
		if waiter, ok := handler.(CleanupWaiter); ok {
			waiter.TreeCleanupConfirmed()
		}
	}
}
