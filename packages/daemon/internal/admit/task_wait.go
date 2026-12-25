package admit

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type TaskWaitFacts struct {
	Issue     string
	WaitingOn string
	Runnable  bool
}

type taskWaitFactsKey struct{}

func (a *Admission) ReconcileTaskWait(ctx context.Context, tx pgx.Tx, facts TaskWaitFacts) error {
	ctx = context.WithValue(ctx, taskWaitFactsKey{}, facts)
	op := &operation{Admission: a, fact: factRun{name: "task wait", began: a.now()}}
	_, released, err := op.promote(ctx, tx)
	if err != nil {
		return err
	}
	if err := op.endPass(ctx, tx, released, false, true); err != nil {
		return err
	}
	op.endFact(ctx)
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

func (a *Admission) taskWaitHoldsReturn(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	if facts, ok := currentTaskWaitFacts(ctx, issue); ok {
		return !facts.Runnable, nil
	}
	if value, ok := a.taskWaitFacts.Load(issue); ok {
		return !value.(TaskWaitFacts).Runnable, nil
	}
	var standing bool
	err := tx.QueryRow(ctx, `select exists (
		select 1 from outbox o join processed_events e on e.source = 'task-wait-deadline' and e.event_id = o.payload->>'id'
		where o.issue = $1 and o.kind = $2)`, issue, record.OutboxKindWaitDue).Scan(&standing)
	return standing, err
}

func taskWaitReleaseAllowed(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	var active bool
	err := tx.QueryRow(ctx, `select exists (
		select 1 from task_take_requests where issue = $1 and attempt is null and not refused
		union all
		select 1 from task_agent_launches l join claims c on c.token = l.claim_token and c.issue = l.issue
		where l.issue = $1 and l.ended_at is null and (l.process_generation = 0 or (
			c.generation = l.process_generation and c.process_ended_generation is distinct from c.generation
			and c.state in ('queued', 'launch_uncertain', 'launching', 'shim_connected', 'registered', 'ready', 'working')))
	)`, issue).Scan(&active)
	return !active, err
}

func hasTaskCustody(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	var held bool
	err := tx.QueryRow(ctx, `select exists (select 1 from task_issue_custody where issue = $1)`, issue).Scan(&held)
	return held, err
}
