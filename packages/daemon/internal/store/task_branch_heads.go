package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// CheckpointTaskBranch writes heads, the commit each need's branch stood at when a task_branch row
// first read it (the record's TaskBranch.Heads), over the heads of the task_branch outbox row id.
// held says whether lease still holds the row, and kept whether the heads were written: they are
// not where a newer task_branch row of the same issue, task, generation and allocation is queued,
// since that row joins the needs as they stand when it runs, and this row must not join them again at heads
// read before it (record's supersedeTaskBranchHeads). Only the heads field is written, so the
// generation and the task the row serves stay as they were queued.
//
// The row is locked in a statement of its own, before the statement that looks for the newer row
// and writes the heads. A queue of a newer row updates this row in its transaction before it
// inserts, so the lock waits for that transaction, and the write, which takes its snapshot after
// the wait, sees the newer row. A look in the statement that takes the lock would not: once the
// lock is granted, Postgres checks the locked row's new version against that statement's where
// clause, but reads every other row, the newer one among them, as the statement's first snapshot
// held it. A queue that waits on this lock instead takes these heads off once this transaction
// commits.
func CheckpointTaskBranch(ctx context.Context, tx pgx.Tx, id int64, lease string, heads map[string]string) (held, kept bool, err error) {
	describe := fmt.Sprintf("keep the needs' heads on task branch row %d", id)
	encoded, err := json.Marshal(heads)
	if err != nil {
		return false, false, fmt.Errorf("%s: %w", describe, err)
	}
	var issue, task, generation, allocation string
	err = tx.QueryRow(ctx, `select issue, payload->>'task', payload->>'generation', coalesce(payload->>'allocation', '0') from outbox
		where id = $1 and lease_token = $2 and kind = 'task_branch' for update`, id, lease).Scan(&issue, &task, &generation, &allocation)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("%s: %w", describe, err)
	}
	tag, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{heads}', $2::jsonb)
		where id = $1 and not exists (select 1 from outbox newer where newer.kind = 'task_branch' and newer.issue = $3
			and newer.id > $1 and newer.payload->>'task' = $4 and newer.payload->>'generation' = $5
			and coalesce(newer.payload->>'allocation', '0') = $6)`,
		id, string(encoded), issue, task, generation, allocation)
	if err != nil {
		return false, false, fmt.Errorf("%s: %w", describe, err)
	}
	return true, tag.RowsAffected() == 1, nil
}
