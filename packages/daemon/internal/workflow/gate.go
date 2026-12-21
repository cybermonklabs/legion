package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A wait started at a sequence can only be answered by an act with a sequence.
func placedAfter(root record.Issue, mark record.EventMark) bool {
	return (root.Awaiting.Since.Seq == 0 || mark.Seq > 0) && mark.After(root.Awaiting.Since)
}

func (e *Engine) dispatchArtifact(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact) (intake.Result, error) {
	if fact.Kind == intake.DispatchArtifactApproved && !fact.OpensGate() {
		e.logOnCommit(ctx, intake.NotAPersonsApprovalLine, fact.NotAPersonsAttrs()...)
		return intake.Result{}, nil
	}
	if err := e.recordDesignApproval(ctx, tx, fact); err != nil {
		return intake.Result{}, err
	}
	if err := e.verificationChanged(ctx, tx, fact); err != nil {
		return intake.Result{}, err
	}
	if !fact.MayQueueHandover() {
		return intake.Result{}, nil
	}
	root, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil {
		return intake.Result{}, err
	}
	if root != nil {
		if live, err := record.TreeLive(ctx, e.store, tx, *root); err != nil || live {
			return intake.Result{}, err
		}
	}
	if fact.StatusChangedSeq > 0 {
		return intake.Result{}, e.refuseHandover(ctx, tx, fact, root)
	}
	pending, err := e.store.PersonHandoverPending(ctx, tx, fact.Key)
	if err != nil || pending {
		return intake.Result{}, err
	}
	if err := e.enqueue(ctx, tx, fact.Key, record.PersonHandoverStatusWrite("todo", fact.Issue.Status)); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "admission: queued a person's handover", "issue", fact.Key, "source", "approval")
	return intake.Result{}, nil
}

func (e *Engine) refuseHandover(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact, root *record.Issue) error {
	outcome := record.RelayNone
	if root != nil {
		reason := fmt.Sprintf("the approval, at Dispatch event %d, came before a change of %s's status: its status changed after the approval, by event %d, "+
			"so Legion did not queue %s as the person's handover; set %s to todo to bring it back", fact.Mark.Seq, fact.Key, fact.StatusChangedSeq, fact.Key, fact.Key)
		var err error
		outcome, err = record.RelayParkedDecision(ctx, tx, e.store, fact.Key, *root, true,
			record.ParkedDecision{Ref: stepRef(fact.Key, record.DesignStepSpec), Decision: record.DecisionDesignApproved, Actor: fact.Actor.Name(),
				At: e.decidedAt(fact.Mark), Seq: fact.Mark.Seq, Artifact: fact.ArtifactID, Version: fact.Version},
			record.Notice{Version: fact.Version, Reason: reason}, e.cfg.Steps)
		if err != nil {
			return err
		}
	}
	e.warnOnCommit(ctx, "workflow: a person's approval of a parked root is older than a change of the root's status; the root is not queued as their handover",
		"issue", fact.Key, "artifact", fact.ArtifactID, "version", fact.Version, "actor", fact.Actor.Name(),
		"approval_seq", fact.Mark.Seq, "status_change_seq", fact.StatusChangedSeq, "controller_told", outcome == record.RelaySent)
	return nil
}

func nothingChangedSince(took int) string {
	return fmt.Sprintf("Nothing your issue holds changed since version %d, which your phase took.", took)
}
