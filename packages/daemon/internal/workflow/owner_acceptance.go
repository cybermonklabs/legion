package workflow

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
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
	ownerCannotClear
	ownerRestarted
	ownerStartQueued
)

func (e *Engine) restartFailedOwner(ctx context.Context, tx pgx.Tx, issue record.Issue, cause supervise.FailureCause) (ownerRestart, error) {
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
	if stoppedAtAcceptance(s) {
		return ownerStopped, nil
	}
	if _, ok := ownersAcceptance(s); !ok {
		return ownerElsewhere, nil
	}
	owner, err := record.OwnerClaim(issue)
	if err != nil {
		return ownerElsewhere, nil
	}
	run, err := e.store.RoleRun(ctx, tx, owner, issue, claim.RoleArchitect)
	if err != nil {
		return ownerLeft, err
	}
	if architectStartQueued(run, phase.Accepting) {
		return ownerStartQueued, nil
	}
	if cause == supervise.CauseProviderError {
		return ownerCannotClear, nil
	}
	start, err := e.childArchitectStart(ctx, tx, issue)
	if err != nil {
		return ownerLeft, err
	}
	if err := e.enqueue(ctx, tx, issue.Key, start); err != nil {
		return ownerLeft, err
	}
	e.logOnCommit(ctx, "workflow: the owner of an acceptance whose claim failed starts again", "issue", issue.Key, "tree", issue.Tree)
	return ownerRestarted, nil
}

func childRestartReason(issue record.Issue, restart ownerRestart) string {
	start := "the daemon starts it again now"
	switch restart {
	case ownerRestarted:
	case ownerStartQueued:
		start = "a start of it is queued already"
	case ownerCannotClear:
		return fmt.Sprintf("%s's own architect failed at its acceptance, which only it is told, at an error that no new try clears. "+
			"The daemon does not start it again, and its notices come to you until it runs again.", issue.Key)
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
	default:
		return ""
	}
	return fmt.Sprintf(" It is the owner of %[1]s's acceptance, which only it is told, %[2]s. Where it fails at each start for a cause that stays, ask whether to park %[1]s.", issue.Key, start)
}

func (e *Engine) tellOfFailedRoot(ctx context.Context, tx pgx.Tx, root record.Issue, restart ownerRestart, fact intake.ClaimFailed) error {
	if restart != ownerElsewhere && restart != ownerCannotClear {
		return nil
	}
	architect, err := record.OwnerClaim(root)
	if err != nil {
		return err
	}
	run, err := e.store.RoleRun(ctx, tx, architect, root, claim.RoleArchitect)
	if err != nil || architectStartQueued(run, root.Phase) {
		return err
	}
	return record.TellController(ctx, tx, e.store, record.ControllerWord{Issue: root.Key, Key: root.Key, At: e.now(), Since: &fact.LastReady,
		Role: claim.RoleArchitect, Text: FailedRootArchitect(fact, architect)}, e.now())
}

// FailedRootArchitect is the notice to the project's controller that the claim of a root issue's architect failed
// and that the daemon does not start it again.
func FailedRootArchitect(fact intake.ClaimFailed, architect claim.Token) string {
	return fmt.Sprintf("The architect of %s failed, and the daemon does not start it again. No other architect hears of it. The error: %s\n\n"+
		"%s You need no order for it. Then tell the people of the issue. "+
		"The daemon sends no second notice for this issue until its architect was ready again.",
		fact.Issue, cmp.Or(fact.Reason, "none"), orderOfFailedArchitect(fact, architect))
}

// SilentArchitect is the notice to the project's controller that the architect of an issue leaves the launch of its own
// acceptance or retro open and says nothing about it, although the launcher asked it.
func SilentArchitect(issue string, launch claim.TaskLaunch, architect claim.Token) string {
	return fmt.Sprintf("The architect of %s leaves its own task %s open and says nothing about it (%s, attempt %s, launch %d): there is no report, "+
		"and no wait that it declared is open. Legion asked it once, and it ended that turn without an answer too. "+
		"The architect still runs, but Legion does not ask it again, and no other architect hears of this. The issue does not go on before the task has a report.\n\n"+
		"First run `dispatch api --path /api/v2/issues/%s/workflow`. If this attempt has a `report` by now, or `people.waits` has a wait of it that is `current`, do nothing. "+
		"Else start the architect in a new conversation with %s. It gets the task again there, and the old conversation stays saved. "+
		"You need no order for it. Then tell the people of the issue. The daemon sends no second notice for this launch.",
		issue, launch.Task, launch.Issue, launch.Attempt, launch.Launch, launch.Issue, record.ControllerOrder("new-conversation", architect))
}

func orderOfFailedArchitect(fact intake.ClaimFailed, architect claim.Token) string {
	if fact.TooLong {
		return "Its conversation is longer than the model takes, so a start in that conversation fails again. Start it in a new conversation with " +
			record.ControllerOrder("new-conversation", architect) + ". The old conversation stays saved."
	}
	return "Find the cause and end it. When the cause is gone, start the architect again in its conversation with " +
		record.ControllerOrder("retry", architect) + "."
}

func stoppedAtAcceptance(s TaskScope) bool {
	at, hold := s.standing()
	return record.HeldForOf(at, hold, record.HoldTaskStopped) && record.StandsAtOf(at, hold) == phase.Accepting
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
		if restart, err := e.restartFailedOwner(ctx, tx, issue, run.Claim.FailureCause); err != nil || restart != ownerRestarted {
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
