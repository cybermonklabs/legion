package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
			pg.OnCommit(ctx, func() {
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
	if id.ExactBasis != "" {
		if fact.Status != record.DoneStatus || fact.WriteSeq <= id.ReadSeq {
			return false, nil
		}
		if fact.Type == "issue.closed" && fact.WriteSeq == fact.Seq && (id.MatchedSeq == 0 || id.MatchedSeq == fact.Seq) {
			if !applied {
				if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
					return false, err
				}
			}
			e.logOnCommit(ctx, "workflow: the marked close causes no status reaction", "issue", issue.Key, "write", id.WriteID, "seq", fact.Seq)
			return true, e.store.MatchStatusWrite(ctx, tx, id.WriteID, fact.WriteSeq)
		}
		if fact.Type != "" || id.MatchedSeq != fact.WriteSeq {
			return false, nil
		}
	}
	switch {
	case id.MatchedSeq == 0 && !applied:
		if err := e.recordOwnWrite(ctx, tx, issue, fact); err != nil {
			return false, err
		}
		if err := e.store.MatchStatusWrite(ctx, tx, id.WriteID, fact.WriteSeq); err != nil {
			return false, err
		}
		e.logOnCommit(ctx, "workflow: the status of a next change's own todo write causes no status reaction", "issue", issue.Key, "write", id.WriteID,
			"seq", fact.Seq, "write_seq", fact.WriteSeq)
		return true, nil
	case id.MatchedSeq != 0 && fact.WriteSeq == id.MatchedSeq:
		if applied {
			return true, nil
		}
		if err := e.recordOwnWrite(ctx, tx, issue, fact); err != nil {
			return false, err
		}
		e.logOnCommit(ctx, "workflow: the status of a listing of a next change's own todo write past its matched event causes no status reaction",
			"issue", issue.Key, "write", id.WriteID, "seq", fact.Seq, "matched_seq", id.MatchedSeq)
		return true, nil
	}
	e.warnOnCommit(ctx, "workflow: a fact carries the UUID of a next change's own todo write and is not that write's matched event; it acts as a fact with no write id",
		"issue", issue.Key, "write", id.WriteID, "matched_seq", id.MatchedSeq, "write_seq", fact.WriteSeq, "seq", fact.Seq, "status", issue.Status)
	return false, nil
}

func (e *Engine) recordOwnWrite(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	if err := e.askAncestorsReadOnShownChange(ctx, tx, issue, fact); err != nil {
		return err
	}
	if err := e.pendingRequestEvent(ctx, tx, issue, fact); err != nil {
		return err
	}
	if fact.LinksKnown {
		if _, err := e.takeLinks(ctx, tx, issue, fact.Links, true); err != nil {
			return err
		}
		taken, err := e.store.Issue(ctx, tx, issue.Key)
		if err != nil || taken == nil {
			return err
		}
		issue = *taken
	}
	return e.keepStatus(ctx, tx, issue, fact)
}
