package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// LastReturn is the head of a plan task's last head_failed return and the failing checks that return
// has carried so far (design row 1 of INFRA-3570, the repeated settlement; workflow.Task.LastReturn):
// plan_tasks.last_return_head and last_return_failing. Head "" is no return.
type LastReturn struct {
	Head    string
	Failing []string
}

// LastReturnsOf is the last return of each task of issue's plan at generation that holds one, by task
// id.
func LastReturnsOf(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (map[string]LastReturn, error) {
	rows, err := tx.Query(ctx, `select task, last_return_head, last_return_failing from plan_tasks
		where issue = $1 and generation = $2 and last_return_head <> '' order by task`, issue, int64(generation))
	if err != nil {
		return nil, fmt.Errorf("read the last head_failed returns of %s at generation %d: %w", issue, generation, err)
	}
	returns := map[string]LastReturn{}
	var (
		task string
		last LastReturn
	)
	if _, err := pgx.ForEachRow(rows, []any{&task, &last.Head, &last.Failing}, func() error {
		returns[task] = LastReturn{Head: last.Head, Failing: append([]string(nil), last.Failing...)}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the last head_failed returns of %s at generation %d: %w", issue, generation, err)
	}
	return returns, nil
}

// SetLastReturn writes last as the last return of task of issue's plan at generation; the zero
// LastReturn clears it.
func SetLastReturn(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, last LastReturn) error {
	failing := last.Failing
	if failing == nil {
		failing = []string{}
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set last_return_head = $4, last_return_failing = $5
		where issue = $1 and generation = $2 and task = $3`, issue, int64(generation), task, last.Head, failing)
	if err != nil {
		return fmt.Errorf("write the last head_failed return of task %s of %s at generation %d: %w", task, issue, generation, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("write the last head_failed return of task %s of %s at generation %d: the plan holds no such task", task, issue, generation)
	}
	noteRecordWrite(ctx)
	return nil
}
