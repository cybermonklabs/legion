package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// planSinksHeldLine is the log line of the beginning of the hold of an issue for the tasks of its
// plan that no task needs (sinksHoldBegan), one for each issue each time its hold begins, whichever
// write first derives it: at the boot, at the workflow core's load, at a carry, at a first step or
// at the move of a task. The first boot of the release that holds such issues counts them by it.
const planSinksHeldLine = "workflow: a plan with other than one task that no task needs holds its issue, and the workflow core steps none of its work"

// planSinksRefusedLine is the log line of each completion refused PLAN_SINKS_HELD
// (RefusedForSinks): one for each refused call, so the release counts the calls the hold refused.
const planSinksRefusedLine = "workflow: a completion of an issue held for its plan's tasks that no task needs is refused, and nothing of it is recorded"

// planSinksTodoLine is the log line of a person's todo on a root held for the tasks of its plan
// that no task needs (releaseHeldRoot): the todo is taken, the hold stands, nothing of the root
// starts, and the version its architect registers is what ends it. One line for each such todo.
const planSinksTodoLine = "workflow: a todo on a root held for its plan's tasks that no task needs keeps the hold, and starts nothing"

// HoldForSinks holds issue, as the record holds it in tx, for the tasks of its plan in force at its
// generation that no task needs (record.SinksHold, record.HoldPlanSinks), and answers the hold's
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
	// Its rows put it in verifying or at done, or give one task the merge, past where the hold
	// stands (record.SinksHold): it is left where they put it.
	if !record.HeldFor(written, record.HoldPlanSinks) {
		return "", false, nil
	}
	return record.PlanSinksWords(issue.Key, stored, sinks), true, nil
}

// sinksHoldBegan begins the hold of written for the tasks of its plan that no task needs, which
// the write of prior, its copy before, has just put it in (putStanding): it logs the hold's line
// once (planSinksHeldLine), naming the issue and the plan's version, dates the hold (holdBegan, out
// of prior's phase), and tells the architect, once, the hold's words with what the hold does to the
// agents' reports (record.PlanSinksNoticeWords). The architect of the tree the issue is in when the
// hold begins is the one told, as for any held notice.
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

// takeHeldTaskMerge takes the merge of pr, the own pull request of s's task, which stands at its
// merge in an issue held for its plan's tasks that no task needs (record.SinksHold: two such tasks
// at their merges, or one there while another has work). The hold starts no merger, but a person
// may merge the pull request on GitHub anyway: the merge is that task's alone, so its open runs end
// and it is done at its merge, and the issue is written where its rows then put it (writeIssue),
// held still where no one task merges, its held notice standing, until the version its architect
// registers (LEGION's ruling of 2026-12-20). The issue's merge, its snapshot and its close are no
// part of it: no one task's merge is the issue's while the plan holds no one task that merges.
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
	e.logOnCommit(ctx, "workflow: a merged pull request of a task at its merge, in an issue held for its plan's tasks that no task needs, moves that task alone on",
		"issue", s.issue.Key, "task", s.Task(), "pullRequest", prName(pr.Repo, pr.Number), "phase", written.Phase)
	return nil
}

// endSinksHold writes key where its rows put it once a version of its plan is written over the
// version that held it for its tasks that no task needs (held, the issue as the version's
// judgement read it): intake holds every version to one such task, so the version ends the hold
// (derivedStanding), and the line says so. An issue the version found held for no such plan is
// written by what the version starts (afterVersion), as before.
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
	e.logOnCommit(ctx, "workflow: a version of the plan with one task that no task needs ends the hold of its issue",
		"issue", held.Key, "generation", held.Generation, "version", version, "phase", written.Phase)
	return nil
}

// holdSinksAtBoot holds, at the daemon's boot, each issue of the project whose change has not
// merged and whose plan in force at its generation has no one task that merges
// (HoldForSinks), a parked one among them: a plan stored before intake recorded needs gives every
// task of it none, and no load of such an issue may come first. Each issue so held logs its line,
// so the boot counts them all.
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
