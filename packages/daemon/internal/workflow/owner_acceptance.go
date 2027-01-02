package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func ownersAcceptance(s TaskScope) (standing, bool) {
	if at, hold := s.standing(); at != phase.Accepting || hold != nil || !record.InWorkflow(s.issue) {
		return standing{}, false
	}
	step, ok := standingStep(s)
	if !ok || step.at != phase.Accepting {
		return standing{}, false
	}
	return step, true
}

func (e *Engine) tellOwnersAcceptance(ctx context.Context, tx pgx.Tx, s TaskScope, pull taskPull, movedBack bool, told func(Standing) string) error {
	issue := s.issue
	step, ok := ownersAcceptance(s)
	if !ok {
		return nil
	}
	latest, _, err := e.store.LatestRun(ctx, tx, issue.Key, step.place)
	if err != nil {
		return err
	}
	at, err := e.standingPart(ctx, tx, s, nil, pull)
	if err != nil {
		return err
	}
	if err := e.tellOwner(ctx, tx, issue, step, latest.Ref.Starts(), told(at)); err != nil {
		return err
	}
	if !movedBack {
		return nil
	}
	return record.BindOwnerSendBack(ctx, tx, issue, s.pullRequestTask(), claim.Role(step.role), step.place.Notice(latest.Ref.Starts()))
}

func (e *Engine) tellOwner(ctx context.Context, tx pgx.Tx, issue record.Issue, step standing, starts int64, task string) error {
	run := step.place.Notice(starts)
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.OwnerStepNotice, Role: claim.Role(step.role), Phase: step.at,
		Reason: task, OwnerStep: &run})
}

type owedStep struct {
	step standing
	run  record.Run
	task string
	head string
}

func (e *Engine) owedOwnersStep(ctx context.Context, tx pgx.Tx, issue record.Issue) (owedStep, bool, error) {
	if !record.InWorkflow(issue) {
		return owedStep{}, false, nil
	}
	if owned, err := record.HasTaskWorkflowImport(ctx, tx, e.store, issue.Project, issue.Key); err != nil || owned {
		return owedStep{}, false, err
	}
	s, err := e.standingScope(ctx, tx, issue)
	if err != nil {
		return owedStep{}, false, err
	}
	step, ok := ownersAcceptance(s)
	if !ok {
		return owedStep{}, false, nil
	}
	isOpen := func(run record.Run) bool {
		return run.Ref.Place() == step.place && run.Ref.Generation() == issue.Generation
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return owedStep{}, false, err
	}
	open := slices.IndexFunc(runs, isOpen)
	if open < 0 {
		return owedStep{}, false, nil
	}
	starts := runs[open].Ref.Starts()
	if pending, err := e.store.OwnerStepPending(ctx, tx, issue.Key, runs[open].Ref.Notice()); err != nil || pending {
		return owedStep{}, false, err
	}
	if holds, err := e.ownerHoldsAcceptanceTask(ctx, tx, issue, runs[open].Ref.Notice()); err != nil || holds {
		return owedStep{}, false, err
	}
	if runs, err = e.store.OpenRuns(ctx, tx, []string{issue.Key}); err != nil {
		return owedStep{}, false, err
	}
	open = slices.IndexFunc(runs, func(run record.Run) bool { return isOpen(run) && run.Ref.Starts() == starts })
	if open < 0 {
		return owedStep{}, false, nil
	}
	task, head, err := e.resumeTaskNaming(ctx, tx, s, nil, taskPull{})
	if err != nil {
		return owedStep{}, false, err
	}
	return owedStep{step: step, run: runs[open], task: task, head: head}, true, nil
}

func (e *Engine) ownerHoldsAcceptanceTask(ctx context.Context, tx pgx.Tx, issue record.Issue, step record.NoticeStep) (bool, error) {
	owner, err := record.OwnerClaim(issue)
	if err != nil {
		return false, nil
	}
	held, err := e.store.RoleClaims(ctx, tx, []claim.Token{owner})
	if err != nil || held[owner] == nil {
		return false, err
	}
	p := held[owner].Pending
	return p != nil && p.ConfirmedAt.IsZero() && p.OwnerStep != nil && record.NoticeStep(*p.OwnerStep) == step, nil
}

func (e *Engine) toldThisSession(ctx context.Context, tx pgx.Tx, issue record.Issue, owed owedStep, launch uint64) (bool, error) {
	told := owed.run.OwnerTold
	if told == (record.OwnerTold{}) {
		return false, nil
	}
	if told.Session == "" {
		return told.Launch == launch, nil
	}
	owner, err := record.OwnerClaim(issue)
	if err != nil {
		return false, nil
	}
	session, _, err := e.store.ClaimSession(ctx, tx, owner)
	if err != nil {
		return false, err
	}
	return told.Session == session, nil
}

func (e *Engine) tellOwedAfterCatchUp(ctx context.Context, tx pgx.Tx, issue record.Issue, launch uint64, path string) error {
	owed, ok, err := e.owedOwnersStep(ctx, tx, issue)
	if err != nil || !ok {
		return err
	}
	if told, err := e.toldThisSession(ctx, tx, issue, owed, launch); err != nil || told {
		return err
	}
	return e.tellOwedStep(ctx, tx, issue, owed, path)
}

const ownerToldAgainLine = "workflow: the owner of an acceptance that no turn heard is told it again"

func (e *Engine) tellOwedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, owed owedStep, path string) error {
	if err := e.tellOwner(ctx, tx, issue, owed.step, owed.run.Ref.Starts(), owed.task); err != nil {
		return err
	}
	e.logOnCommit(ctx, ownerToldAgainLine, "issue", issue.Key, "task", owed.step.place.Task, "kind", owed.step.place.Kind,
		"place", owed.step.place.Place, "starts", owed.run.Ref.Starts(), "started", owed.run.StartedAt, "path", path)
	return nil
}

const (
	toldByCatchUp     = "the owner's catch-up at its launch"
	toldByTreeCatchUp = "a catch-up that no launch wrote: a hand-over, an adoption or a release of decisions"
	toldByRepair      = "the boot's repair of an owner a release before left failed"
)

type ownerRestart int

const (
	ownerLeft ownerRestart = iota
	ownerStopped
	ownerElsewhere
	ownerRestarted
	ownerStartQueued
	rootRestarted
	rootStartQueued
	ownerRanOut
)

// restartFailedOwner starts again the failed architect that owns issue's acceptance while issue waits in its
// acceptance with no hold. With anywhere, the architect is issue's root architect: nothing else starts it again, so
// after a failure no failure budget counts it starts again wherever the root stands, unless its task was stopped.
// With fresh, it starts in a fresh session, as a claim whose recorded session is not its own must. Each such start
// counts toward the claim's launch failure limit (supervise.RestartCounts), so with ranOut, where the failure ran out
// one of the claim's failure budgets, the owner does not start again (ownerRanOut, wherever a root stands): a start
// would hand out a new budget, and a failure that stays would spend it and start the owner again for as long as the
// issue is open.
func (e *Engine) restartFailedOwner(ctx context.Context, tx pgx.Tx, issue record.Issue, anywhere, ranOut, fresh bool) (ownerRestart, error) {
	if !record.InWorkflow(issue) {
		return ownerLeft, nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return ownerLeft, err
	}
	s, err := e.standingScope(ctx, tx, issue)
	if err != nil {
		return ownerLeft, err
	}
	if stoppedAtAcceptance(s) || anywhere && taskStopped(s) {
		return ownerStopped, nil
	}
	at, restarted, queued := phase.Accepting, ownerRestarted, ownerStartQueued
	if _, ok := ownersAcceptance(s); !ok {
		if !anywhere {
			return ownerElsewhere, nil
		}
		at, restarted, queued = s.standsAt(), rootRestarted, rootStartQueued
	}
	if ranOut {
		return ownerRanOut, nil
	}
	owner, err := record.OwnerClaim(issue)
	if err != nil {
		return ownerElsewhere, nil
	}
	run, err := e.store.RoleRun(ctx, tx, owner, issue, claim.RoleArchitect)
	if err != nil {
		return ownerLeft, err
	}
	if architectStartQueued(run, at) {
		return queued, nil
	}
	start, err := e.childArchitectStart(ctx, tx, issue)
	if err != nil {
		return ownerLeft, err
	}
	start.FreshSession, start.AfterFailure = fresh, true
	if err := e.enqueue(ctx, tx, issue.Key, start); err != nil {
		return ownerLeft, err
	}
	if restarted == rootRestarted {
		e.logOnCommit(ctx, "workflow: a root architect whose claim failed for a cause no failure budget counts starts again",
			"issue", issue.Key, "phase", at)
		return restarted, nil
	}
	e.logOnCommit(ctx, "workflow: the owner of an acceptance whose claim failed starts again", "issue", issue.Key, "tree", issue.Tree)
	return restarted, nil
}

func childRestartReason(issue record.Issue, restart ownerRestart) string {
	start := "the daemon starts it again now"
	switch restart {
	case ownerRestarted:
	case ownerStartQueued:
		start = "a start of it is queued already"
	case ownerRanOut:
		return fmt.Sprintf("%[1]s's own architect failed at its acceptance, which only it is told, and the failure ran out its failure budget, "+
			"so the daemon does not start it again; its notices come to you. Ask a person whether to retry it or to move %[1]s to the backlog or the icebox", issue.Key)
	default:
		return fmt.Sprintf("%[1]s's own architect failed; its notices come to you until it runs again, and the daemon starts it again at %[1]s's next phase start", issue.Key)
	}
	return fmt.Sprintf("%[1]s's own architect failed at its acceptance, which only it is told: %[2]s, and its notices come to you until it runs again. "+
		"If the failure persists across starts, use your managing architect session to move %[1]s to Backlog in Dispatch and stop its local team.", issue.Key, start)
}

func rootRestartSentence(issue record.Issue, restart ownerRestart) string {
	start := "so the daemon starts it again now"
	switch restart {
	case ownerRestarted:
	case ownerStartQueued:
		start = "and a start of it is queued already"
	case rootRestarted:
		return fmt.Sprintf(" The daemon starts it again now. Where it fails at each start for a cause that stays, ask whether to move %s to the backlog or the icebox.", issue.Key)
	case rootStartQueued:
		return fmt.Sprintf(" A start of it is queued already. Where it fails at each start for a cause that stays, ask whether to move %s to the backlog or the icebox.", issue.Key)
	default:
		return ""
	}
	return fmt.Sprintf(" It is the owner of %[1]s's acceptance, which only it is told, %[2]s. Where it fails at each start for a cause that stays, ask whether to move %[1]s to the backlog or the icebox.", issue.Key, start)
}

// taskStopped answers whether s's issue is held because its task was stopped, wherever it stands.
func taskStopped(s TaskScope) bool {
	at, hold := s.standing()
	return record.HeldForOf(at, hold, record.HoldTaskStopped)
}

func stoppedAtAcceptance(s TaskScope) bool {
	at, hold := s.standing()
	return taskStopped(s) && record.StandsAtOf(at, hold) == phase.Accepting
}

const (
	repairedAgentLine  = "workflow: the boot ends an acceptance run a release before started under the architect above, and starts it again under its owner"
	repairedFailedLine = "workflow: the boot starts again the owner a release before left failed at its acceptance"
)

func (e *Engine) ownersAcceptanceRepair(ctx context.Context, tx pgx.Tx) error {
	issues, err := e.store.LiveIssues(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	for _, issue := range issues {
		if !record.InWorkflow(issue) {
			continue
		}
		s, err := e.standingScope(ctx, tx, issue)
		if err != nil {
			return err
		}
		step, ok := ownersAcceptance(s)
		if !ok {
			continue
		}
		owned, err := record.HasTaskWorkflowImport(ctx, tx, e.store, issue.Project, issue.Key)
		if err != nil {
			return err
		}
		if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
			if err != nil {
				return err
			}
			continue
		}
		owner, err := record.OwnerClaim(issue)
		if err != nil {
			continue
		}
		latest, _, err := e.store.LatestRun(ctx, tx, issue.Key, step.place)
		if err != nil {
			return err
		}
		if !owned && latest.Mark == record.RunOpen && latest.Claim != owner {
			if err := e.restartOwnersRun(ctx, tx, s, step, latest.Claim); err != nil {
				return err
			}
		}
		run, err := e.store.RoleRun(ctx, tx, owner, issue, claim.RoleArchitect)
		if err != nil {
			return err
		}
		if run.Claim == nil || !supervise.IsGone(run.Claim.State) {
			continue
		}
		if restart, err := e.restartFailedOwner(ctx, tx, issue, false, supervise.BudgetRanOut(run.Claim.Failure), false); err != nil || restart != ownerRestarted {
			if err != nil {
				return err
			}
			continue
		}
		if owed, ok, err := e.owedOwnersStep(ctx, tx, issue); err != nil {
			return err
		} else if ok {
			if err := e.tellOwedStep(ctx, tx, issue, owed, toldByRepair); err != nil {
				return err
			}
		}
		e.logOnCommit(ctx, repairedFailedLine, "issue", issue.Key, "tree", issue.Tree)
	}
	return nil
}

func (e *Engine) restartOwnersRun(ctx context.Context, tx pgx.Tx, s TaskScope, step standing, agent claim.Token) error {
	issue := s.issue
	pull, err := e.startPull(ctx, tx, s, taskPull{})
	if err != nil {
		return err
	}
	if err := e.startStandingStep(ctx, tx, s, pull); err != nil {
		return err
	}
	latest, _, err := e.store.LatestRun(ctx, tx, issue.Key, step.place)
	if err != nil {
		return err
	}
	task, err := e.resumeTaskOn(ctx, tx, s, nil, pull)
	if err != nil {
		return err
	}
	if err := e.tellOwner(ctx, tx, issue, step, latest.Ref.Starts(), task); err != nil {
		return err
	}
	e.logOnCommit(ctx, repairedAgentLine, "issue", issue.Key, "tree", issue.Tree, "agent", agent, "starts", latest.Ref.Starts())
	return nil
}

func (e *Engine) forgetOwnerTold(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if issue.Phase != phase.Accepting {
		return nil
	}
	s, err := e.standingScope(ctx, tx, issue)
	if err != nil {
		return err
	}
	step, ok := ownersAcceptance(s)
	if !ok {
		return nil
	}
	latest, ran, err := e.store.LatestRun(ctx, tx, issue.Key, step.place)
	if err != nil || !ran {
		return err
	}
	return e.store.ForgetOwnerStepTold(ctx, tx, latest.Ref)
}
