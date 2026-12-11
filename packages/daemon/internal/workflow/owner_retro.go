package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// ownersRetroReport is how the task of a retro whose agent is the owner says it is reported
// (retroTask, where its standing is the owner's): with complete_step at step 0, naming the task and
// the run its owner-step names, with a rating of the plan and no verdict. A retro of any other agent
// is reported with handoff_complete.
const ownersRetroReport = " Report the retro with the legion tool's complete_step, step 0, with the task and run its owner-step names, plan_rating and plan_reason, and no verdict."

// ownersOpenRetro is the retro the record holds open on issue (record.Store.OpenRetroOfIssue) when
// its agent is issue's owner (record.OwnerClaim), and nil when none is open, another agent's is,
// or the issue names no owner.
func (e *Engine) ownersOpenRetro(ctx context.Context, tx pgx.Tx, issue record.Issue) (*record.RunRetro, error) {
	open, err := e.store.OpenRetroOfIssue(ctx, tx, issue.Key)
	if err != nil || open == nil {
		return nil, err
	}
	if owner, err := record.OwnerClaim(issue); err != nil || open.Agent != owner {
		return nil, nil
	}
	return open, nil
}

// ownedWork is the owner's work an issue owes now (ownerWork): the scope that owes it, the step,
// the open retro (nil for a step) and whether the owner owes any work. A caller that hands it to
// more than one reader in one fact reads it once (claimFailed, claimReady).
type ownedWork struct {
	scope TaskScope
	step  standing
	retro *record.RunRetro
	owes  bool
}

// ownerWork is the owner's work issue owes now, read by one rule for every path that tells it
// again or restarts its claim (owedOwnersStep, restartFailedOwner, forgetOwnerTold): the retro after
// a close the record holds open with the owner as its agent (ownersOpenRetro), on the scope of the
// run that owes it, at that run's generation, whatever later generation or close came since
// (retroScope, retroStood), with its retro the step (retroStep); else, for an issue in the
// workflow, the owner's step its task stands at (ownersStep).
func (e *Engine) ownerWork(ctx context.Context, tx pgx.Tx, issue record.Issue) (ownedWork, error) {
	retro, err := e.ownersOpenRetro(ctx, tx, issue)
	if err != nil {
		return ownedWork{}, err
	}
	return e.ownerWorkOn(ctx, tx, issue, retro)
}

// ownerWorkOn is ownerWork with retro, the owner's open retro of issue as the caller read it in
// this transaction (ownersOpenRetro), nil for none.
func (e *Engine) ownerWorkOn(ctx context.Context, tx pgx.Tx, issue record.Issue, retro *record.RunRetro) (ownedWork, error) {
	if retro != nil {
		s, err := e.retroScope(ctx, tx, retroStood(issue, retro.Generation))
		if err != nil {
			return ownedWork{scope: s, retro: retro}, err
		}
		s.walk = retroWalk(s.walk)
		s.walk.State, s.walk.HoldReason = record.TaskRunning, ""
		step, found := retroStep(s.walk, s.issue)
		return ownedWork{scope: s, step: step, retro: retro, owes: found}, nil
	}
	if !record.InWorkflow(issue) {
		return ownedWork{}, nil
	}
	s, err := e.standingScope(ctx, tx, issue)
	if err != nil {
		return ownedWork{scope: s}, err
	}
	step, found := ownersStep(s)
	return ownedWork{scope: s, step: step, owes: found}, nil
}

// ownerRetroTask composes the owner's retro when its run keeps no first telling (owedTask):
// after the close, beside a stacked merge, waiting in verifying after its own merge, or beside
// the merger. It uses the common retro builders and marks the standing as the owner's, so each
// says how the owner reports it. Only a closed issue or a stacked merge sends findings to the
// root architect's topic; an open issue whose own work merged reports a defect for its next change.
func (e *Engine) ownerRetroTask(ctx context.Context, tx pgx.Tx, s TaskScope, retro *record.RunRetro) (string, error) {
	at, err := e.standingPart(ctx, tx, s, nil)
	if err != nil {
		return "", err
	}
	at.owner = true
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return "", err
	}
	if !record.InWorkflow(s.issue) {
		topic, err := rootArchitectTopic(s.issue)
		if err != nil {
			return "", err
		}
		return retroAfterCloseTask(s.issue, at, pr, topic), nil
	}
	if record.MergedIntoIssueBranch(pr) {
		topic, err := rootArchitectTopic(s.issue)
		if err != nil {
			return "", err
		}
		return retroStackedMergeTask(s.issue, at, pr, topic), nil
	}
	if record.IssueMerged(pr) && s.issue.OwnState == record.IssueVerifying {
		return retroMergedTask(s.issue, at, pr), nil
	}
	return retroBesideMergeTask(s.issue, at, pr), nil
}

// restartOwnersRetro queues the start of the owner's failed claim for retro, at the issue's
// generation and naming the run that owes it (SuperviseRequest.RetroRun). restartFailedOwner
// uses it while that retro is still open; initially handing the owner its retro only tells its
// owner-step (handRetroTask), without starting a substitute worker.
func (e *Engine) restartOwnersRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, retro *record.RunRetro) error {
	return e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect,
		Generation: issue.Generation, RetroRun: retro.Generation})
}
