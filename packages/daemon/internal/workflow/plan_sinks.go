package workflow

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const planSinksHeldLine = "workflow: this release holds an issue whose plan of two or more tasks records no needs, and the workflow core steps none of its work"

const planSinksRefusedLine = "workflow: a completion of an issue held for its plan's unrecorded needs is refused, and nothing of it is recorded"

const planSinksTodoLine = "workflow: a todo on a root held for its plan's unrecorded needs keeps the hold, and starts nothing"

const sinksDeferredStartLine = "workflow: a start of an issue held for its plan's unrecorded needs waits for the version that ends the hold"

const sinksLostWorkerLine = "workflow: a worker lost on an issue held for its plan's unrecorded needs waits for the version that ends the hold"

const sinksLostWorkerSource = "sinks-held-worker-lost"

const sinksCallRefusedLine = "workflow: a call of an agent on an issue held for its plan's unrecorded needs is refused, and nothing of it is recorded"

const sinksEndStartsLine = "workflow: the version that ends the hold of its issue starts a task that stood at a step with no run"

func (e *Engine) sinksHeldCall(ctx context.Context, tx pgx.Tx, fact intake.Fact) (*intake.Refusal, error) {
	key, _, _, ok := sinksCallOf(fact)
	if !ok {
		return nil, nil
	}
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return nil, err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	return e.sinksHeldCallOn(ctx, fact, *issue, stored), nil
}

func (e *Engine) sinksHeldCallOn(ctx context.Context, fact intake.Fact, issue record.Issue, stored *record.StoredPlan) *intake.Refusal {
	_, call, instruction, ok := sinksCallOf(fact)
	if !ok {
		return nil
	}
	sinks, held := record.SinksHold(issue, stored)
	if !held {
		return nil
	}
	e.logOnCommit(ctx, sinksCallRefusedLine, "call", call, "issue", issue.Key, "generation", issue.Generation, "version", stored.Version.Version)
	return &intake.Refusal{Status: 409, Code: record.PlanSinksHeldCode, Message: record.PlanSinksWords(issue.Key, stored, sinks) + " " +
		instruction}
}

func sinksCallOf(fact intake.Fact) (key, call, instruction string, ok bool) {
	instruction = record.PlanSinksArchitectCallInstruction
	switch fact := fact.(type) {
	case intake.BackwardMove:
		key, call = fact.Issue, "phase_backward"
		if fact.Requester != claim.RoleArchitect {
			instruction = record.PlanSinksWorkerCallInstruction
		}
	case intake.SignOff:
		key, call = fact.Issue, "signoff"
	case intake.RetroReport:
		key, call, instruction = fact.Issue, "retro_report", record.PlanSinksWorkerCallInstruction
	case intake.TaskStopped:
		key, call = fact.Issue, "stop_task"
	case intake.DefectReport:
		key, call = fact.Issue, "report_defect"
	case intake.DefectWithdrawal:
		key, call = fact.Issue, "withdraw_defect"
	case intake.CloseRoot:
		key, call = fact.Issue, "close_root"
	case intake.WaitDeclared:
		key, call, instruction = fact.Run.Issue(), "wait_for", record.PlanSinksWorkerCallInstruction
	case intake.RetryOrEscalate:
		key, call = fact.Issue, "retry_or_escalate"
	default:
		return "", "", "", false
	}
	return key, call, instruction, key != ""
}

// HoldForSinks holds issue, as the record holds it in tx, for the unrecorded needs of its plan in
// force at its generation (record.SinksHold, record.HoldPlanSinks), and answers the hold's
// words (record.PlanSinksWords) and whether issue is so held. The issue is written where its rows
// put it each time (writeIssue, whose one function derives the hold: derivedStanding), so rows that
// moved past the hold leave it, and the write that first puts it in the hold begins it
// (putStanding, sinksHoldBegan); an issue held already is answered as it stands. It is the hold's
// check at the workflow core's load, which refuses to step such an issue (workflowcore's Load), at
// the boot (holdSinksAtBoot) and at the first step (gateOpened). A version that leaves one such task
// ends it (endSinksHold).
func (e *Engine) HoldForSinks(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, bool, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return "", false, err
	}
	sinks, held := record.SinksHold(issue, stored)
	if !held {
		return "", false, nil
	}
	written, err := e.writeIssue(ctx, tx, issue)
	if err != nil {
		return "", false, err
	}
	if !record.HeldFor(written, record.HoldPlanSinks) {
		return "", false, nil
	}
	return record.PlanSinksWords(issue.Key, stored, sinks), true, nil
}

func (e *Engine) sinksHoldBegan(ctx context.Context, tx pgx.Tx, prior, written record.Issue) error {
	stored, err := e.store.Plan(ctx, tx, prior.Key, prior.Generation)
	if err != nil {
		return err
	}
	if stored == nil {
		return fmt.Errorf("begin the plan-sinks hold of %s at generation %d: it has no plan rows", prior.Key, prior.Generation)
	}
	sinks := stored.Sinks()
	e.logOnCommit(ctx, planSinksHeldLine, "issue", prior.Key, "generation", prior.Generation, "version", stored.Version.Version,
		"sinks", sinks, "from", written.Hold.From)
	if err := e.holdBegan(ctx, tx, prior.Key, prior.Phase); err != nil {
		return err
	}
	return e.notice(ctx, tx, prior.Key, record.Notice{Kind: "held", Phase: written.Hold.From,
		Reason: string(record.HoldPlanSinks), Summary: record.PlanSinksNoticeWords(record.PlanSinksWords(prior.Key, stored, sinks))})
}

// RefusedForSinks logs, once its transaction commits, the one line of a completion of issue refused
// PLAN_SINKS_HELD (planSinksRefusedLine), naming the issue and the version of the plan that holds
// it: the workflow core's load of a completion's report calls it, and no other event, so the lines
// count the refused calls.
func (e *Engine) RefusedForSinks(ctx context.Context, issue record.Issue, version record.PlanVersion) {
	e.logOnCommit(ctx, planSinksRefusedLine, "issue", issue.Key, "generation", issue.Generation, "version", version.Version)
}

func (e *Engine) takeHeldTaskMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest) error {
	runs, err := e.store.OpenRuns(ctx, tx, []string{s.issue.Key})
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.Ref.Generation() == s.issue.Generation && run.Ref.Task() == s.walk.ID {
			if _, _, err := e.store.EndRun(ctx, tx, run.Ref, pr.HeadSHA); err != nil {
				return err
			}
		}
	}
	if err := e.store.MoveTask(ctx, tx, s.walk.ID, record.TaskPlace{Kind: record.PlaceMerge}, record.TaskDone); err != nil {
		return err
	}
	issue, err := e.store.Issue(ctx, tx, s.issue.Key)
	if err != nil || issue == nil {
		return err
	}
	written, err := e.writeIssue(ctx, tx, *issue)
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a merged pull request of a task at its merge, in an issue held for its plan's unrecorded needs, moves that task alone on",
		"issue", s.issue.Key, "task", s.Task(), "pullRequest", prName(pr.Repo, pr.Number), "phase", written.Phase)
	return nil
}

func (e *Engine) endSinksHold(ctx context.Context, tx pgx.Tx, held record.Issue, version int) error {
	if !record.HeldFor(held, record.HoldPlanSinks) {
		return nil
	}
	issue, err := e.store.Issue(ctx, tx, held.Key)
	if err != nil || issue == nil {
		return err
	}
	written, err := e.writeIssue(ctx, tx, *issue)
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a version of the plan that records its tasks' needs ends the hold of its issue",
		"issue", held.Key, "generation", held.Generation, "version", version, "phase", written.Phase)
	if err := e.startDeferredSteps(ctx, tx, written); err != nil {
		return err
	}
	return e.giveHeldLostWorkers(ctx, tx, written)
}

func (e *Engine) startDeferredSteps(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return err
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	for _, s := range scopesOn(issue, stored) {
		if s.walk.State != record.TaskRunning || s.walk.Wait != record.StepWaitNone {
			continue
		}
		step, ok := standingStep(s)
		if !ok {
			continue
		}
		if slices.ContainsFunc(runs, func(run record.Run) bool {
			return run.Ref.Generation() == issue.Generation && run.Ref.Place() == step.place
		}) {
			continue
		}
		role := s.walk.endingRole(s.placedAt())
		e.logOnCommit(ctx, sinksEndStartsLine, "issue", issue.Key, "task", s.walk.Task, "place", placeWords(s.walk.Place), "role", role)
		if err := e.start(ctx, tx, s, role, record.WaitedStart{StepWaitFrom: s.placedAt()}, taskPull{}); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) holdLostWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, worker claim.Token,
	startRow int64,
) (held, fresh bool, err error) {
	if _, held, err = e.HoldForSinks(ctx, tx, issue); err != nil || !held {
		return false, false, err
	}
	key := workerLostKey(issue.Key, worker, startRow)
	if key == "" {
		key = fmt.Sprintf("worker_lost:%s:%s:held:%s", issue.Key, worker, rand.Text())
	}
	if fresh, err = e.store.MarkProcessed(ctx, tx, sinksLostWorkerSource, heldLostWorkerMark(issue, role, worker, key)); err != nil || !fresh {
		return true, false, err
	}
	e.logOnCommit(ctx, sinksLostWorkerLine, "issue", issue.Key, "generation", issue.Generation, "role", role, "claim", worker,
		"startRow", startRow)
	return true, true, nil
}

func heldLostWorkerMark(issue record.Issue, role claim.Role, worker claim.Token, key string) string {
	return fmt.Sprintf("%s:%d:%s:%s:%s", issue.Key, issue.Generation, role, worker, key)
}

func (e *Engine) giveHeldLostWorkers(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	prefix := fmt.Sprintf("%s:%d:", issue.Key, issue.Generation)
	marks, err := record.ProcessedUnder(ctx, tx, sinksLostWorkerSource, prefix)
	if err != nil {
		return err
	}
	for _, mark := range marks {
		kept := strings.SplitN(strings.TrimPrefix(mark, prefix), ":", 3)
		if len(kept) != 3 {
			return fmt.Errorf("give the workflow core the failure %q the hold of %s kept: want its role, claim and key", mark, issue.Key)
		}
		lost := coreworkflow.WorkerLost{Claim: kept[1], Role: kept[0], Limit: int64(e.launchFailureLimit())}
		if _, err := e.coreEvents.Request(ctx, tx, issue.Key, kept[2], coreworkflow.NewWorkerLost(0, lost)); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) holdSinksAtBoot(ctx context.Context, tx pgx.Tx) error {
	issues, err := e.store.Issues(ctx, tx)
	if err != nil {
		return err
	}
	for _, issue := range issues {
		if issue.Project != e.cfg.Project || issue.Phase == phase.Done {
			continue
		}
		if _, _, err := e.HoldForSinks(ctx, tx, issue); err != nil {
			return err
		}
	}
	return nil
}
