package workflow

import (
	"context"
	"fmt"
	"slices"
	"time"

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
}

func (e *Engine) owedOwnersStep(ctx context.Context, tx pgx.Tx, issue record.Issue) (owedStep, bool, error) {
	if !record.InWorkflow(issue) {
		return owedStep{}, false, nil
	}
	s, err := e.standingScope(ctx, tx, issue)
	if err != nil {
		return owedStep{}, false, err
	}
	return e.owedOwnersStepOn(ctx, tx, issue, s)
}

func (e *Engine) owedOwnersSteps(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]owedStep, error) {
	if !record.InWorkflow(issue) {
		return nil, nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, err
	}
	var owed []owedStep
	for _, s := range scopesOn(issue, stored) {
		if s.taskID.String() != "" {
			s.attachRun(runs)
		}
		step, ok, err := e.owedOwnersStepOn(ctx, tx, issue, s)
		if err != nil {
			return nil, err
		}
		if ok {
			owed = append(owed, step)
		}
	}
	return owed, nil
}

func (e *Engine) owedOwnersStepOn(ctx context.Context, tx pgx.Tx, issue record.Issue, s TaskScope) (owedStep, bool, error) {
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
	if runs, err = e.store.OpenRuns(ctx, tx, []string{issue.Key}); err != nil {
		return owedStep{}, false, err
	}
	open = slices.IndexFunc(runs, func(run record.Run) bool { return isOpen(run) && run.Ref.Starts() == starts })
	if open < 0 {
		return owedStep{}, false, nil
	}
	task, err := e.resumeTaskOn(ctx, tx, s, nil, taskPull{})
	if err != nil {
		return owedStep{}, false, err
	}
	return owedStep{step: step, run: runs[open], task: task}, true, nil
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
	toldByPass        = "the periodic pass over a silent owner"
	toldByRepair      = "the boot's repair of an owner a release before left failed"
)

// OwnerSilentSince is the moment the owner of run's acceptance has been silent since: the latest
// of lastStep, the owner's last step, the start of the run, and the end of the run's last
// owner-step, told or not (record.Run.NoticeEndedAt). So the owner had the bound to answer
// the run's own notice, and a notice that reached no turn opens a silence of its own. It is the
// one rule of the two readers of an owner's silence: the daemon's sweep, which keys the
// silence's fact on this moment (ownersSilent), and the periodic pass's handler (ownerSilent),
// each of which judges it with OwnerSilentPast.
func OwnerSilentSince(lastStep time.Time, run record.Run) time.Time {
	since := lastStep
	for _, at := range []time.Time{run.StartedAt, run.NoticeEndedAt} {
		if at.After(since) {
			since = at
		}
	}
	return since
}

// OwnerSilentPast says whether an owner silent since since is past bound at now: the one predicate
// of the three readers of OwnerSilentSince. A moment that is zero, or a bound that is none, holds
// no telling back, where PastBound answers false for both.
func OwnerSilentPast(since time.Time, bound time.Duration, now time.Time) bool {
	return since.IsZero() || bound <= 0 || PastBound(since, bound, now)
}

func (e *Engine) ownerSilent(ctx context.Context, tx pgx.Tx, fact intake.WorkerSilent) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	owner, err := record.OwnerClaim(*issue)
	if err != nil {
		return intake.Result{}, nil
	}
	run, err := e.store.RoleRun(ctx, tx, owner, *issue, claim.RoleArchitect)
	if err != nil {
		return intake.Result{}, err
	}
	c := run.Claim
	if c == nil || (c.State != supervise.StateReady && c.State != supervise.StateIdle) || c.UpdateRound != "" ||
		c.Step.LastStep().After(fact.LastStep) {
		return intake.Result{}, nil
	}
	if c.ActivityBackground {
		return intake.Result{Unspent: true}, nil
	}
	owed, err := e.owedOwnersSteps(ctx, tx, *issue)
	if err != nil {
		return intake.Result{}, err
	}
	now := e.now()
	var result intake.Result
	for _, step := range owed {
		if !OwnerSilentPast(OwnerSilentSince(fact.LastStep, step.run), SilenceBound(*issue, fact.Bound), now) {
			result.Unspent = true
			continue
		}
		if err := e.tellOwedStep(ctx, tx, *issue, step, toldByPass); err != nil {
			return intake.Result{}, err
		}
	}
	return result, nil
}

type ownerRestart int

const (
	ownerLeft ownerRestart = iota
	ownerStopped
	ownerElsewhere
	ownerRestarted
	ownerStartQueued
)

func (e *Engine) restartFailedOwner(ctx context.Context, tx pgx.Tx, issue record.Issue) (ownerRestart, error) {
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
	default:
		return fmt.Sprintf("%[1]s's own architect failed; its notices come to you until it runs again, and the daemon starts it again at %[1]s's next phase start", issue.Key)
	}
	return fmt.Sprintf("%[1]s's own architect failed at its acceptance, which only it is told: %[2]s, and its notices come to you until it runs again. "+
		"Where it fails at each start for a cause that stays, stop its task with stop_task, or, where stop_task answers PLAN_NOT_TAKEN, ask a person whether to park %[1]s", issue.Key, start)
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

func stoppedAtAcceptance(s TaskScope) bool {
	at, hold := s.standing()
	return record.HeldForOf(at, hold, record.HoldTaskStopped) && record.PlacedAtOf(at, hold) == phase.Accepting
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
		if latest.Mark == record.RunOpen && latest.Claim != owner {
			if err := e.restartOwnersRun(ctx, tx, s, step, latest.Claim); err != nil {
				return err
			}
		}
		run, err := e.store.RoleRun(ctx, tx, owner, issue, claim.RoleArchitect)
		if err != nil {
			return err
		}
		if run.Claim == nil || run.Claim.State != supervise.StateFailed {
			continue
		}
		if restart, err := e.restartFailedOwner(ctx, tx, issue); err != nil || restart != ownerRestarted {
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
