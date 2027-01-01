package admit

import (
	"context"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/jackc/pgx/v5"
)

type TaskWaitFacts struct {
	Issue           string
	WaitingOn       string
	Runnable        bool
	ReleasedForWait bool
}

type taskWaitFactsKey struct{}

func (a *Admission) ReconcileTaskWait(ctx context.Context, tx pgx.Tx, facts TaskWaitFacts) error {
	if facts.ReleasedForWait && facts.Runnable {
		ctx = context.WithValue(ctx, taskWaitFactsKey{}, facts)
		op := &operation{Admission: a, fact: factRun{name: "task wait", began: a.now()}}
		if _, _, err := op.promote(ctx, tx); err != nil {
			return err
		}
		if err := op.endPass(ctx, tx, false, true); err != nil {
			return err
		}
		op.endFact(ctx)
	}
	afterCommit(ctx, func() { a.taskWaitFacts.Store(facts.Issue, facts) })
	return nil
}

func (a *Admission) ForgetTaskWait(issue string) {
	a.taskWaitFacts.Delete(issue)
}

func currentTaskWaitFacts(ctx context.Context, issue string) (TaskWaitFacts, bool) {
	facts, ok := ctx.Value(taskWaitFactsKey{}).(TaskWaitFacts)
	return facts, ok && facts.Issue == issue
}

func (a *Admission) hasStandingTaskWait(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	if read, known := knownTaskAdmission(ctx, issue); known && read.waitKnown {
		return read.ownsStandingWait, nil
	}
	if facts, ok := currentTaskWaitFacts(ctx, issue.Key); ok {
		return facts.WaitingOn != "", nil
	}
	if value, ok := a.taskWaitFacts.Load(issue.Key); ok && value.(TaskWaitFacts).WaitingOn != "" {
		return true, nil
	}
	if a.taskWaitOwned == nil {
		return false, nil
	}
	if read, known := knownTaskAdmission(ctx, issue); known &&
		(dispatch.NoRouteAtV2(read.err) || dispatch.Missing(read.err)) {
		return false, nil
	}
	native, err := hasTaskCustody(ctx, tx, issue.Key)
	if native && err == nil {
		a.readTaskAfterCommit(ctx, issue.Key)
	}
	return native, err
}

func (a *Admission) taskWaitHoldsReturn(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	if facts, ok := currentTaskWaitFacts(ctx, issue.Key); ok {
		return !facts.Runnable, nil
	}
	if read, known := knownTaskAdmission(ctx, issue); known && read.waitKnown {
		return read.ownsStandingWait && !read.readyTaskWork, nil
	}
	if value, ok := a.taskWaitFacts.Load(issue.Key); ok {
		return !value.(TaskWaitFacts).Runnable, nil
	}
	var standing bool
	err := tx.QueryRow(ctx, `select exists (
		select 1 from outbox o join processed_events e on e.source = 'task-wait-deadline' and e.event_id = o.payload->>'id'
		where o.issue = $1 and o.kind = $2)`, issue.Key, record.OutboxKindWaitDue).Scan(&standing)
	return standing, err
}

type releasedOutsideTakesKey struct{}

// WithReleasedOutsideTakes carries exact take requests cleared by Dispatch before admission locks.
func WithReleasedOutsideTakes(ctx context.Context, issue string, requests []string) context.Context {
	return context.WithValue(ctx, releasedOutsideTakesKey{}, map[string][]string{issue: requests})
}

func taskWaitReleaseAllowed(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	released, _ := ctx.Value(releasedOutsideTakesKey{}).(map[string][]string)
	return store.TaskWaitReleaseAllowed(ctx, tx, issue, released[issue])
}

func hasTaskCustody(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	var held bool
	err := tx.QueryRow(ctx, `select exists (select 1 from task_issue_custody where issue = $1)`, issue).Scan(&held)
	return held, err
}
