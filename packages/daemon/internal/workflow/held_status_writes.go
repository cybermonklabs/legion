package workflow

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// holdSessionWrite holds write, the status write fact of a session on issue, behind the writes the
// record already holds (record.Issue.HeldSessionWrites), in Dispatch's order: the record takes
// the event's observation with its own status kept (observedIssue), so admission, running after
// this handler, stops at the event's sequence, and nothing is taken or set back yet. While issue's
// Dispatch chain is unknown that is all, and the admission pass that follows in this fact notes
// the key for the daemon to read Dispatch again (admit's judgeHeldStatusWrites). On a known chain,
// a list held while it was unknown whose chain the copy came to know before any pass judged it,
// the whole list is judged in order at once (judgeHeld), this write last (decision 24 of
// dispatch://INFRA-4730).
func (e *Engine) holdSessionWrite(ctx context.Context, tx pgx.Tx, chains *record.Chains, issue record.Issue, fact intake.DispatchIssue, write record.HeldSessionWrite) error {
	held := observedIssue(issue, fact)
	held.HeldSessionWrites = append(slices.Clone(issue.HeldSessionWrites), write)
	if chains.Chain(issue.Key).Known() {
		return e.judgeHeld(ctx, tx, held)
	}
	e.logOnCommit(ctx, "workflow: a session wrote the status of an issue whose Dispatch chain is unknown; the daemon holds the write until the chain is known",
		"issue", issue.Key, "session", write.Session, "wrote", write.Status, "held", len(held.HeldSessionWrites))
	return e.store.PutIssue(ctx, tx, held)
}

// JudgeHeldStatusWrites judges the session writes the repair holds on issue
// (record.Issue.HeldSessionWrites) once the copy of Dispatch knows issue's chain, one by one in
// Dispatch's order (judgeHeld), and clears them in tx, the transaction it judges them in, so no
// later pass of the same transaction judges them again. Admission's decision pass calls it for
// each issue that holds any, the pass that follows an event and the boot's Reconcile alike
// (decision 24 of dispatch://INFRA-4730), with chains, its one reading of the held issues' own
// chains: whether a chain is known is the copy's to say, which no judgement here writes. While the
// chain is still unknown it judges nothing and answers false, and the caller notes the key for
// the daemon to read Dispatch again.
func (e *Engine) JudgeHeldStatusWrites(ctx context.Context, tx pgx.Tx, chains *record.Chains, issue record.Issue) (bool, error) {
	if len(issue.HeldSessionWrites) == 0 {
		return true, nil
	}
	if !chains.Chain(issue.Key).Known() {
		return false, nil
	}
	return true, e.judgeHeld(ctx, tx, issue)
}

// heldWriteFact is write, a held session write of issue, as the event the workflow takes it as:
// the issue as its record observes it (RecordedFact), at the record's own sequence, so taking the
// write moves no mark of what the record has read, and write's status by write's session.
func heldWriteFact(issue record.Issue, write record.HeldSessionWrite) intake.DispatchIssue {
	fact := RecordedFact(issue, write.Status)
	fact.Type, fact.ActorSession = "issue.updated", write.Session
	return fact
}
