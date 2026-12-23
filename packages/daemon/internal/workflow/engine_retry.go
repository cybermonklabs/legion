package workflow

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) releaseHeldRoot(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	ctx = withReadmission(ctx, record.Readmission{Issue: issue.Key, Seq: fact.Seq})
	released, err := e.observedIssue(ctx, tx, issue, fact)
	if err != nil {
		return err
	}
	stored, err := e.store.Plan(ctx, tx, released.Key, released.Generation)
	if err != nil {
		return err
	}
	if sinks, held := record.SinksHold(released, stored); held {
		if err := e.WriteIssue(ctx, tx, released); err != nil {
			return err
		}
		e.logOnCommit(ctx, planSinksTodoLine, "issue", released.Key, "generation", released.Generation,
			"version", stored.Version.Version, "sinks", sinks)
		return e.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite(issue.Status, fact.Status,
			record.PlanSinksWords(released.Key, stored, sinks)))
	}
	var holds []TaskScope
	for _, s := range scopesOn(released, stored) {
		if standsHeld(s) {
			holds = append(holds, s)
		}
	}
	if len(holds) == 0 {
		s := noPlanScope(released)
		if stored != nil {
			if s, err = standingScopeOn(released, stored); err != nil {
				return err
			}
		}
		holds = []TaskScope{s}
	}
	verifies := false
	if released.OwnState == record.IssueVerifying {
		if verifies, err = e.coreEvents.TaskVerifies(ctx, tx, released.Key); err != nil {
			return err
		}
	}
	var ended phase.Phase
	var kept []string
	retried := 0
	for i, s := range holds {
		if i > 0 {
			if s, err = e.scopeAgain(ctx, tx, s); err != nil {
				return err
			}
			if !standsHeld(s) {
				continue
			}
		}
		w := s.walk
		switch {
		case !planHold(s) && w.Stored && !w.Place.Started():
			if _, err := e.retryPhase(ctx, tx, s, releaseReason); err != nil {
				return err
			}
		case !planHold(s):
			if status := PhaseStatus(s.standsAt()); status != "" {
				s.issue.Status = status
			}
			if ended, err = e.retryPhase(ctx, tx, s, releaseReason); err != nil {
				return err
			}
			retried++
		case s.heldFor(record.HoldForChildren):
			wait, err := e.heldParentWaitOf(ctx, tx, s.issue, s.placedAt())
			if err != nil {
				return err
			}
			e.logOnCommit(ctx, "workflow: a todo leaves the hold of a root that waits before its retro; its retro starts once nothing holds it",
				"issue", issue.Key, "hold", wait.held.code, "holding", wait.held.names)
			if _, err := e.putScope(ctx, tx, &s); err != nil {
				return err
			}
			if err := e.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite(issue.Status, fact.Status, wait.reason())); err != nil {
				return err
			}
		default:
			lost, isLost := w.lostFrom(1, e.cfg.Deployment)
			switch {
			case verifies:
				err = e.keepStopWhileVerifying(ctx, tx, s)
				kept = append(kept, w.Task)
			case isLost:
				err = e.keepLostStop(ctx, tx, s, lost, fact)
			case !w.Place.Started():
				err = e.waitForFirstStep(ctx, tx, s, restartReason)
			default:
				err = e.startAtFirstStep(ctx, tx, s, restartReason)
			}
			if err != nil {
				return err
			}
		}
	}
	if len(kept) > 0 {
		if err := e.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite(issue.Status, fact.Status, stoppedWhileVerifying(issue.Key, kept))); err != nil {
			return err
		}
	}
	switch {
	case retried == 0:
		return nil
	case retried > 1:
		if ended, err = e.phaseNow(ctx, tx, released); err != nil {
			return err
		}
	}
	return e.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite(PhaseStatus(ended), fact.Status, ""))
}

func (e *Engine) keepStopWhileVerifying(ctx context.Context, tx pgx.Tx, s TaskScope) error {
	e.logOnCommit(ctx, "workflow: a todo leaves a task stopped while a task of its issue verifies", "issue", s.issue.Key, "tree", s.issue.Tree,
		"task", s.walk.Task)
	_, err := e.putScope(ctx, tx, &s)
	return err
}

func stoppedWhileVerifying(key string, tasks []string) string {
	subject := "task " + tasks[0] + " of " + key + " stays"
	if len(tasks) > 1 {
		subject = "tasks " + strings.Join(tasks, ", ") + " of " + key + " stay"
	}
	return fmt.Sprintf("%s stopped: the merged work of %s verifies, and no task of it starts at the generation whose work merged", subject, key)
}

const releaseReason = "the issue was set to todo while its phase was held"

const operatorRetryReason = "the operator retried this phase's worker"

const restartReason = "the issue was set to todo while its task was stopped"

func (e *Engine) retryOrEscalate(ctx context.Context, tx pgx.Tx, fact intake.RetryOrEscalate) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	s, refusal, err := e.heldScope(ctx, tx, *issue, fact.Task)
	if err != nil || refusal != nil || !standsHeld(s) {
		return intake.Result{Refusal: refusal}, err
	}
	if refusal, err := e.planHoldRefusal(ctx, tx, s); err != nil || refusal != nil {
		return intake.Result{Refusal: refusal}, err
	}
	switch fact.Decision {
	case intake.EscalateDecision:
		return intake.Result{}, e.escalateHold(ctx, tx, s, fact.Reason)
	case intake.RetryDecision:
		if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
			return intake.Result{}, err
		}
		role, err := heldStepRole(ctx, e.store, tx, s)
		if err != nil {
			return intake.Result{}, err
		}
		if refusal, err := e.stepMovedRefusal(ctx, tx, s, role, fact.Claim); err != nil || refusal != nil {
			return intake.Result{Refusal: refusal}, err
		}
		return intake.Result{}, e.retryHold(ctx, tx, s, role, fact)
	default:
		return intake.Result{}, nil
	}
}

func (e *Engine) escalateHold(ctx context.Context, tx pgx.Tx, s TaskScope, why string) error {
	from := s.placedAt()
	if s.walk.State == record.TaskHeld {
		if err := e.holdTask(ctx, tx, &s, record.HoldEscalated); err != nil {
			return err
		}
	}
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return err
	}
	held, err := heldNoticeOf(ctx, e.store, tx, s)
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, phaseHeldLine, "issue", s.issue.Key, "tree", s.issue.Tree, "from", held.Phase,
		"role", held.Role, "reason", held.Reason)
	return e.noticeWithController(ctx, tx, s.issue.Key, record.Notice{Kind: "held", Phase: from,
		Reason: string(record.HoldEscalated), Escalation: why, Summary: heldSummary(s)})
}

func (e *Engine) retryHold(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, fact intake.RetryOrEscalate) error {
	_, err := e.retryPhaseAs(ctx, tx, s, role, cmp.Or(fact.Reason, "retry held phase"))
	return err
}

func (e *Engine) stepMovedRefusal(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, asked claim.Token) (*intake.Refusal, error) {
	if asked == "" || !recordsSteps(s.issue) {
		return nil, nil
	}
	entry, err := e.entryRunOn(ctx, tx, s.issue, s.walk, role)
	if err != nil {
		return nil, err
	}
	now, err := entryWorker(s, role, entry)
	if err != nil || now == asked {
		return nil, err
	}
	return refused("PHASE_NOT_RESTARTED", fmt.Sprintf("the %s's step of %s is the claim %s's now, not %s's, so nothing restarted it",
		role, s.issue.Key, now, asked)).Refusal, nil
}

func (e *Engine) restartPhase(ctx context.Context, tx pgx.Tx, fact intake.RestartPhase) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	if sinks, held := record.SinksHold(*issue, stored); held {
		e.logOnCommit(ctx, sinksCallRefusedLine, "call", "restart", "issue", issue.Key, "generation", issue.Generation, "version", stored.Version.Version)
		return intake.Result{Refusal: intake.RetryOfPlanSinksHold(record.PlanSinksHeldCode, record.PlanSinksWords(issue.Key, stored, sinks))}, nil
	}
	return e.coreEvents.Request(ctx, tx, issue.Key, "", coreworkflow.NewRetry(0, coreworkflow.Retry{Role: string(fact.Role),
		Claim: string(fact.Claim), Fresh: fact.FreshSession, Reason: operatorRetryReason}))
}

func (e *Engine) retryPhase(ctx context.Context, tx pgx.Tx, s TaskScope, reason string) (phase.Phase, error) {
	role, err := heldStepRole(ctx, e.store, tx, s)
	if err != nil {
		return "", err
	}
	return e.retryPhaseAs(ctx, tx, s, role, reason)
}

func (e *Engine) retryPhaseAs(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, reason string) (phase.Phase, error) {
	held := s.at() == phase.Held
	from := s.standsAt()
	if held && s.walk.Stored && !s.walk.Place.Started() {
		written, err := e.waitAtNoAct(ctx, tx, &s, reason)
		if err != nil {
			return "", err
		}
		e.logOnCommit(ctx, "workflow: a task held before its first act waits for that act again", "issue", written.Key, "tree", written.Tree,
			"task", s.walk.Task, "act", "task_released", "from", from, "reason", reason)
		return written.Phase, nil
	}
	var err error
	if held {
		if err := e.releaseTask(ctx, tx, &s); err != nil {
			return "", err
		}
	}
	if s.issue.Running, err = e.running(ctx, tx, s); err != nil {
		return "", err
	}
	issue := s.issue
	if held {
		e.logOnCommit(ctx, "workflow: a held phase is released", "issue", issue.Key, "phase", from, "reason", reason)
	} else {
		e.logOnCommit(ctx, "workflow: a phase its issue stands in is restarted", "issue", issue.Key, "phase", from, "reason", reason)
	}
	open, pr, err := e.childrenHoldingSamePhaseStart(ctx, tx, s)
	if err != nil {
		return "", err
	}
	if len(open) > 0 {
		pull, err := e.startPull(ctx, tx, s, startPullFrom(s, pr))
		if err != nil {
			return "", err
		}
		at, err := e.standingPart(ctx, tx, s, nil, pull)
		if err != nil {
			return "", err
		}
		return phase.AwaitingChildren, e.awaitChildren(ctx, tx, s, from, childrenHold{Start: from,
			Task: task(issue, at, record.PhaseRow{}, reason), TaskPull: pull.snapshot(), Cause: reason, Open: open, Readmission: readmissionIn(ctx, issue.Key)})
	}
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return "", err
	}
	issue = s.issue
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return "", err
	}
	stuck := ""
	if s.reviewOpen() {
		reviewer, err := e.phaseRowOn(ctx, tx, issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return "", err
		}
		pulls, err := e.roundPullsOn(ctx, tx, s, pr)
		if err != nil {
			return "", err
		}
		r := e.reviewRound(s.roundAt(), reviewer, pulls)
		settled, err := e.settleRound(ctx, tx, s, reviewer, pulls, r, "")
		if err != nil {
			return "", err
		}
		if settled {
			if !s.walk.joins() {
				return e.phaseNow(ctx, tx, issue)
			}
			if s, err = e.scopeAgain(ctx, tx, s); err != nil {
				return "", err
			}
			if s.at() != from || !s.walk.joins() {
				return e.phaseNow(ctx, tx, issue)
			}
		}
		if r.outcome == roundStuck {
			stuck = ": " + r.reason
		}
	}
	for _, step := range s.stepsToStart() {
		stepRole := role
		if s.walk.joins() {
			stepRole = step.walk.endingRole(step.walk.placePhase())
		}
		why := reason
		if stepRole == claim.RoleReviewer {
			why += stuck
		}
		if err := e.restart(ctx, tx, step, stepRole, readPull(pr), func(at Standing) string {
			return task(step.issue, at, record.PhaseRow{}, why)
		}, false); err != nil {
			return "", err
		}
	}
	if err := e.holdStartedWorker(ctx, tx, s, pr, nil); err != nil {
		return "", err
	}
	return from, e.queueMovedNews(ctx, tx, issue)
}
