package admit

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// factAttempt is the state of one fact attempt, not Admission's, which OpenFact opens on its
// context for the fact's operation to hand to its settlement (SettleFact). caughtUp says the
// attempt's release caught up: a rollback must leave later facts respecting the pending summaries
// until a release commits, while the independent catch-up hold remains. operated says an admission
// operation ran in the attempt, its Apply's or Reconcile's, and last is the last read and judgement
// of the attempt's latest operation, then its settlement's (operation.handOnLast); other operations
// run beside it in their own transactions, so neither is Admission's. An attempt in which no
// operation ran, such as the outbox's settlement of a dropped fence, has judged nothing of its own.
type factAttemptKey struct{ admission *Admission }
type factAttempt struct {
	caughtUp bool
	operated bool
	last     *passJudgement
}

// handOnLast hands the operation's last read and judgement to the fact attempt ctx carries
// (factAttempt), where OpenFact opened one.
func (a *operation) handOnLast(ctx context.Context) {
	if attempt, ok := ctx.Value(factAttemptKey{a.Admission}).(*factAttempt); ok {
		attempt.operated, attempt.last = true, a.last
	}
}

func (a *Admission) heldForPass(respectHolds bool) func(string) bool {
	if !respectHolds {
		return a.catchingUpFor
	}
	return func(key string) bool { return a.held(key) || a.catchingUpFor(key) }
}

// restoreContinuations accounts for every runnable permitted run before any new admission.
// Some legacy post-review runs have neither a row nor an owed start, so the waiting line alone
// cannot find them. This is a restoration of capacity, never a grant of new run permission.
// The same repair runs after workflow settlement can make a held parent runnable at commit.
// beforeGrant, where not nil, runs once, just before the first grant and after no write of the
// restore's own, so a caller reads there what stands before the restore writes (promoteHolds).
func (a *Admission) restoreContinuations(ctx context.Context, tx pgx.Tx, issues []record.Issue, slots []record.Slot,
	facts record.LineFacts, heldKeys func(string) bool, moves *passMoves, beforeGrant func() error,
) ([]record.Slot, error) {
	type runSlot struct {
		index int
		held  bool
	}
	byKey := make(map[string]runSlot, len(issues))
	for i := range issues {
		byKey[issues[i].Key] = runSlot{index: i}
	}
	count := 0
	for _, slot := range slots {
		if run, own := byKey[slot.Issue]; own {
			run.held = true
			byKey[slot.Issue] = run
			count++
		}
	}
	var live map[string]struct{}
	for i := range issues {
		issue := &issues[i]
		if byKey[issue.Key].held || !record.Continues(*issue) || !facts.KeepsSlot(*issue) ||
			heldKeys(issue.Key) || len(facts.Waits[issue.Key]) != 0 {
			continue
		}
		root, known := byKey[issue.Tree]
		if !known {
			continue
		}
		// LiveRoots includes queued trees so they can record children, but none of their work
		// starts before promotion opens them. Restoring a member's row early could fill the
		// ceiling and prevent the root promotion that must first queue that member's task.
		tree := issues[root.index]
		if record.AwaitsPromotion(tree, facts.Lifecycles[tree.Key], facts.Gates[tree.Key], root.held) {
			continue
		}
		if live == nil {
			live = record.LiveRoots(issues, facts)
		}
		_, running := live[issue.Tree]
		if !facts.NeedsSlot(*issue, issues[root.index], running) {
			continue
		}
		if beforeGrant != nil {
			if err := beforeGrant(); err != nil {
				return slots, err
			}
			beforeGrant = nil
		}
		slot, err := a.grantSlot(ctx, tx, *issue, slots, a.now())
		if err != nil {
			return slots, err
		}
		slots = append(slots, slot)
		count++
		moves.give(issue.Key, record.LineReturning, count)
		a.logSlot(ctx, "taken", issue.Key, count)
	}
	return slots, nil
}
