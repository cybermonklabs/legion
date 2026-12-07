package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// ownNextChangeWrite takes the event of a next change's own todo write (record.NextChangeStatusRow)
// and answers whether it consumed it, so dispatchIssue does nothing more with it. The outbox
// commits the write's UUID before it sends the write (record.StatusWriteID), and Dispatch stores
// it on the write's own event and on no other (intake.DispatchIssue.WriteID), so the event is
// known by the write that made it, never by its fields: a route's todo, a hand-over's todo and a
// person's todo carry no UUID, and take dispatchIssue's path as they always did. By the time the
// event comes back, the record may have moved on from the todo the change started at: admission
// promoted the issue, a read of its checks ended the change, a stop held the root, or a later
// change started. Read as a new todo then, the event re-entered a child at a new generation and
// stranded its change, and wrote todo over a root's own status. Matched, it moves nothing.
//
// It runs after the repository's follow and the telling of a reparented root, which act on any
// event of the issue whatever wrote it, and before rejectStaleHandover and the sequence fence, so
// a delivery of the event the record has already applied deletes no hand-over fence and queues
// no re-assert. Its table, by the fact's write id, the identity that UUID names and the record:
//
//  1. no write id: not matched, the event takes dispatchIssue's path;
//  2. the identity of this issue, not yet matched, and an event the record has not applied: the
//     ancestors in verifying are asked to read their checks, as for any event that moves what
//     Dispatch shows (dispatchIssue's own condition); the observation is recorded with the
//     record's status kept (keepStatus), which records the todo Dispatch shows, so admission stops
//     at its sequence fence and a later edit that still shows todo is an edit; the identity is
//     matched at the event's sequence; consumed;
//  3. the identity of this issue, and an event the record has applied, or one already matched (a
//     redelivery, a replay, or the event of a write the boot listing matched): the identity is
//     matched where it is not yet; consumed, with nothing recorded;
//  4. no identity of this issue (the sweep retired it, which it does only once the record passed
//     its write) and an event the record has applied: consumed, with nothing recorded;
//  5. no identity of this issue and an event the record has not applied: a store that lost its
//     identities, so not matched, and the event takes dispatchIssue's path, as it did before the
//     write carried a UUID, with a Warn line for an event (a listing names no event).
//
// It deletes no identity: a match is kept on it (record.Store.MatchStatusWrite), so the outbox's
// retry of a request whose reply was lost still finds its write landed.
func (e *Engine) ownNextChangeWrite(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if fact.WriteID == "" {
		return false, nil
	}
	id, err := e.store.StatusWriteByID(ctx, tx, fact.WriteID)
	if err != nil {
		return false, err
	}
	applied := issue.Outdates(record.EventSeq, fact.Seq)
	if id == nil || id.Issue != issue.Key {
		if applied {
			store.OnCommit(ctx, func() {
				e.log.Debug("workflow: an applied event of a next change's own todo write whose identity the daemon no longer keeps moves nothing",
					"issue", issue.Key, "write", fact.WriteID, "seq", fact.Seq, "recorded", issue.LastDispatchSeq)
			})
			return true, nil
		}
		if fact.Type != "" {
			e.warnOnCommit(ctx, "workflow: the event of a next change's own todo write names a write the daemon keeps no identity of; it acts as any todo",
				"issue", issue.Key, "write", fact.WriteID, "seq", fact.Seq, "status", issue.Status)
		}
		return false, nil
	}
	if id.MatchedSeq != 0 {
		return true, nil
	}
	if applied {
		return true, e.store.MatchStatusWrite(ctx, tx, id.WriteID, fact.Seq)
	}
	recordedParent := ""
	if issue.Parent != nil {
		recordedParent = *issue.Parent
	}
	if fact.Status != issue.DispatchStatus || fact.Parent != recordedParent {
		if err := e.askAncestorsRead(ctx, tx, issue); err != nil {
			return false, err
		}
	}
	if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
		return false, err
	}
	if err := e.store.MatchStatusWrite(ctx, tx, id.WriteID, fact.Seq); err != nil {
		return false, err
	}
	e.logOnCommit(ctx, "workflow: the event of a next change's own todo write moves nothing", "issue", issue.Key, "write", id.WriteID,
		"seq", fact.Seq, "generation", issue.Generation, "phase", issue.Phase, "status", issue.Status)
	return true, nil
}
