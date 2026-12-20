package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// planSinksHeldLine is the log line of each refusal to step an issue for the tasks of its plan that
// no task needs (HoldForSinks): the boot's, the workflow core's load's, a carry's and a first
// step's. The first boot of the release that holds such issues counts them by it.
const planSinksHeldLine = "workflow: a plan with other than one task that no task needs holds its issue, and the workflow core steps none of its work"

// HoldForSinks holds issue, as the record holds it in tx, for the tasks of its plan in force at its
// generation that no task needs, where that plan has other than one and issue's merge is still
// ahead (record.SinksHold, record.MergeAhead, record.HoldPlanSinks), and answers the hold's words
// (record.PlanSinksWords) and whether issue is so held. Each refusal it answers logs one line
// naming the issue and the plan's version (planSinksHeldLine). An issue whose copy is held for it
// already is held as it stands; any other is written where its rows put it (writeIssue, whose one
// function derives the hold: derivedStanding), the hold's beginning is marked (holdBegan) and its
// architect is told the words, once, with what the hold does to its agents' reports
// (record.PlanSinksNoticeWords). It is the one hold of such an issue: the workflow core's load
// refuses to step one (workflowcore's Load), and so do the boot (holdSinksAtBoot), the carry of a
// plan to a re-admitted orphan's generation (admit's readmit) and the first step (gateOpened). A
// version that leaves one such task ends it (endSinksHold).
func (e *Engine) HoldForSinks(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, bool, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return "", false, err
	}
	sinks, held := record.SinksHold(issue, stored)
	if !held {
		return "", false, nil
	}
	written := issue
	if !record.HeldFor(issue, record.HoldPlanSinks) {
		if written, err = e.writeIssue(ctx, tx, issue); err != nil {
			return "", false, err
		}
		// Its rows put it at its merge, in verifying or at done, past where the hold stands
		// (record.MergeAhead): it is left where they put it.
		if !record.HeldFor(written, record.HoldPlanSinks) {
			return "", false, nil
		}
	}
	words := record.PlanSinksWords(issue.Key, stored.Version, sinks)
	e.logOnCommit(ctx, planSinksHeldLine, "issue", issue.Key, "generation", issue.Generation, "version", stored.Version.Version,
		"sinks", sinks, "from", written.Hold.From)
	if record.HeldFor(issue, record.HoldPlanSinks) {
		return words, true, nil
	}
	if err := e.holdBegan(ctx, tx, issue.Key, issue.Phase); err != nil {
		return "", false, err
	}
	return words, true, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "held", Phase: written.Hold.From,
		Reason: string(record.HoldPlanSinks), Summary: record.PlanSinksNoticeWords(words)})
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

// holdSinksAtBoot holds, at the daemon's boot, each issue of the project whose merge is still ahead
// and whose plan in force at its generation has other than one task that no task needs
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
