package workflow

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// ObserveBacklog preserves the open work. Dispatch, not the local tree that owns the issue's
// running sessions, determines whether the issue or any ancestor is in backlog.
func (e *Engine) ObserveBacklog(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	ancestor := issue.AncestorInBacklog
	if fact.AncestorInBacklog != nil {
		ancestor = *fact.AncestorInBacklog
	}
	wanted := fact.Status == "backlog" || ancestor
	if !wanted && issue.BacklogAt == nil && !issue.AncestorInBacklog {
		return false, nil
	}
	if fact.Status != "backlog" && record.OutOfWorkflow(fact.Status) {
		// Done, icebox and triage keep their normal transition. A pending writer stop still
		// runs, but a completed one needs no return through the admission line.
		if issue.BacklogStopped {
			_, err := tx.Exec(ctx, `update issues set backlog_at = null, backlog_stopped = false where key = $1`, issue.Key)
			if err != nil {
				return false, err
			}
		}
		return false, nil
	}
	if ancestor != issue.AncestorInBacklog {
		if _, err := tx.Exec(ctx, `update issues set ancestor_in_backlog = $2 where key = $1`, issue.Key, ancestor); err != nil {
			return true, err
		}
	}
	if !record.InWorkflow(issue) {
		// A person's done, icebox or triage took the issue out of the workflow, or the workflow
		// closed it, so nothing of the workflow's runs in it for a backlog to stop, whatever Dispatch
		// now shows of it or of an ancestor, and the later person's action wins: dispatchIssue takes
		// this fact as it takes any fact on an issue out of the workflow, and a todo re-admits the
		// issue, under an ancestor in backlog too, whose bit, written above, keeps the new run from
		// its agents (record.WantsAgents) until Dispatch shows that ancestor out of backlog. Taken
		// here as a backlog, such a todo would leave the issue out of the workflow while Dispatch
		// showed it in todo, and once the ancestor came back the record would already hold the
		// todo, so dispatchIssue would take it as an edit and keep the issue out for good.
		//
		// A stop episode still open ends here: the person's move came while its stop was owed (the
		// branch above keeps that stop running). The stop's row then finds no episode and acts on
		// nothing; the leave's own rows end the run's writers. Kept, the episode would hold the
		// re-admission back and return the closed run through admission once the stop ended.
		if issue.BacklogAt != nil {
			if _, err := tx.Exec(ctx, `update issues set backlog_at = null, backlog_stopped = false where key = $1`, issue.Key); err != nil {
				return true, err
			}
		}
		return false, nil
	}
	observed, err := e.observedIssue(ctx, tx, issue, fact)
	if err != nil {
		return true, err
	}
	if err := e.WriteIssue(ctx, tx, observed); err != nil {
		return true, err
	}
	if !wanted || issue.BacklogAt != nil {
		return true, nil
	}
	return true, e.decideBacklogStop(ctx, tx, issue)
}

// decideBacklogStop queues the backlog stop of issue (stopForBacklog) that Dispatch's backlog of it,
// itself or through an ancestor, asks for, where the workflow runs something of it to stop. It is
// the one decision of that stop, and both places that decide one call it: ObserveBacklog, and
// observeAncestorInBacklog for a fact a handler consumes before ObserveBacklog sees it.
//
// An issue out of the workflow (record.InWorkflow) runs nothing of the workflow's, and a person's
// later todo re-admits it (ObserveBacklog). A root the operator's tree holds
// (record.OperatorHoldsTree) waits for its slot while the operator runs a tree of its own under
// its key (promotion waits on the operator's lifetime), and that tree's claims and pod carry the
// root's tokens and names: nothing of the workflow's runs there to stop, and a stop would end the
// operator's sessions and suspend its pod, as a leave of such a root does not (leaveUnderOperator).
// The backlog keeps such a root from its promotion (record.WantsAgents), and once Dispatch shows
// neither it nor an ancestor in backlog, it waits again.
func (e *Engine) decideBacklogStop(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if !record.InWorkflow(issue) {
		return nil
	}
	if held, err := record.OperatorHoldsTree(ctx, e.store, tx, issue); err != nil || held {
		return err
	}
	return e.stopForBacklog(ctx, tx, issue)
}

func (e *Engine) stopForBacklog(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	at := e.now().UTC().Truncate(time.Microsecond)
	if _, err := tx.Exec(ctx, `update issues set backlog_at = $2, backlog_stopped = false where key = $1`, issue.Key, at); err != nil {
		return err
	}
	if err := e.store.DropStatusWrites(ctx, tx, issue.Key); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, record.BacklogStop{Tree: issue.Tree, Generation: issue.Generation, At: at})
}

// EndBacklogEpisode ends the backlog episode of an issue that had no run when Dispatch stopped it
// (record.Issue.OutOfLineForBacklog): its stop has ended, and ordinary admission takes it, whose
// promotion or first phase is its return (admit's promoteHolds). Nothing of a run is restarted:
// the issue had none.
func (e *Engine) EndBacklogEpisode(ctx context.Context, tx pgx.Tx, key string) error {
	_, err := tx.Exec(ctx, `update issues set backlog_at = null, backlog_stopped = false where key = $1`, key)
	return err
}

// HandOverFromClosedTree hands member to Legion as a tree of its own: member is a member of root's
// closed tree (done, its linger ended) that Dispatch stopped in backlog, which the linger's end left
// in that tree (unfinishedHandOvers), and a person's move out of backlog has ended that stop
// (record.Issue.ReturnsFromBacklog). The move asks for the member's work, and its closed tree runs
// nothing (R14 of dispatch://INFRA-3570/spec), so the member's backlog episode ends and it takes the
// linger end's own hand-over (handOver): the fenced todo and label, whose consumption admits it as a
// root of its own at a new generation, carrying its run where it had one. The closed root is not
// touched. Admission's pass calls it (admit's handOverClosedTreesReturns).
func (e *Engine) HandOverFromClosedTree(ctx context.Context, tx pgx.Tx, root, member record.Issue) error {
	if err := e.EndBacklogEpisode(ctx, tx, member.Key); err != nil {
		return err
	}
	return e.handOver(ctx, tx, root, member)
}

// ReturnFromBacklog is reached only from admission, after the previous processes have ended. It
// ends the backlog episode and sends Dispatch what the stop left unsaid: the stop dropped the
// issue's queued status writes (stopForBacklog), so where Dispatch shows another status of the
// workflow than the issue's own, the return writes the issue's own over it; and a version of the
// plan taken during backlog published no plan node (afterVersion), so the return queues the plan
// node of the run before it starts anything of the plan. Dispatch takes a plan node of a version at
// or below the one it holds as no change, so a return after no version writes nothing new there.
// It then starts the issue's architect, each ready task, each start the engine refused for a lost
// role or model that a version taken during backlog now lets start (CoreEvents.HandBack: afterVersion
// hands back nothing during backlog), and the owner of each open step again, each once.
func (e *Engine) ReturnFromBacklog(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if _, err := tx.Exec(ctx, `update issues set backlog_at = null, backlog_stopped = false where key = $1`, issue.Key); err != nil {
		return err
	}
	if issue.Status != issue.DispatchStatus && !record.OutOfWorkflow(issue.Status) && !record.OutOfWorkflow(issue.DispatchStatus) {
		if err := e.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite(issue.Status, issue.DispatchStatus, "")); err != nil {
			return err
		}
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	claims, err := e.store.IssueClaims(ctx, tx, project, issue.Key)
	if err != nil {
		return err
	}
	for _, current := range claims {
		if current.Role != claim.RoleArchitect {
			continue // The open steps' owners come back through startQueuedOwners.
		}
		run, err := e.store.RoleRun(ctx, tx, current.Token, issue, current.Role)
		if err != nil {
			return err
		}
		if run.StartQueued() {
			continue
		}
		token, err := record.SuperviseClaimNamed(project, issue.Key, current.Role, current.Token)
		if err != nil {
			return err
		}
		if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: current.Role,
			Claim: token, Generation: issue.GenerationOf("start", current.Role)}); err != nil {
			return err
		}
	}
	issue.BacklogAt, issue.BacklogStopped = nil, false
	// No judge read the issue's checks while it was stopped (checksJudged): the close of an issue in
	// verifying, or the next change it works, is judged again on a read the return asks for.
	if checksJudged(issue) {
		if err := e.askCloseRead(ctx, tx, issue); err != nil {
			return err
		}
	}
	if !beforeItsWork(issue) {
		stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		if err := e.writePlanOn(ctx, tx, issue, stored); err != nil {
			return err
		}
		if err := e.startReady(ctx, tx, issue, stored, "", "the issue returned from Dispatch backlog"); err != nil {
			return err
		}
		if err := e.coreEvents.HandBack(ctx, tx, issue.Key); err != nil {
			return err
		}
	}
	issues := []record.Issue{issue}
	if issue.Tree != issue.Key {
		root, err := e.store.Issue(ctx, tx, issue.Tree)
		if err != nil {
			return err
		}
		if root != nil {
			issues = append(issues, *root)
		}
	}
	owners, err := e.queuedPhaseOwnersOf(ctx, tx, issues, issue.Key)
	if err != nil {
		return err
	}
	return e.startQueuedOwners(ctx, tx, owners, "backlog return")
}
