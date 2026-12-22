package store

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/outboxread"
)

// CheckpointTaskBranch writes heads, the commit each need's branch stood at when a task_branch row
// first read it, and the commit its join branch stood at once the needs were merged into it (the
// record's TaskBranch.Heads), over the heads of the task_branch outbox row id. held says whether
// lease still holds the row, and kept whether the heads were written: they are not where a newer
// task_branch row of the same issue, task and generation is queued, since that row joins the needs
// as they stand when it runs, and this row must not join them again at heads read before it
// (record's supersedeTaskBranchHeads). Only the heads field is written, so the generation and the
// task the row serves stay as they were queued.
//
// The row is locked in a statement of its own (outboxread.LockReadable), before the statement that
// looks for the newer row and writes the heads. A queue of a newer row updates this row in its
// transaction before it inserts, so the lock waits for that transaction, and the write, which
// takes its snapshot after the wait, sees the newer row. A look in the statement that takes the
// lock would not: once the lock is granted, Postgres checks the locked row's new version against
// that statement's where clause, but reads every other row, the newer one among them, as the
// statement's first snapshot held it. A queue that waits on this lock instead takes these heads
// off once this transaction commits. A row this build cannot read is not written, and held is
// false, as for a lease lost.
func CheckpointTaskBranch(ctx context.Context, tx pgx.Tx, id int64, lease string, heads map[string]string) (held, kept bool, err error) {
	describe := fmt.Sprintf("keep the heads on task branch row %d", id)
	encoded, err := json.Marshal(heads)
	if err != nil {
		return false, false, fmt.Errorf("%s: %w", describe, err)
	}
	locked, err := outboxread.LockReadable(ctx, tx, `id = $1 and lease_token = $2 and kind = 'task_branch'`, id, lease)
	if err != nil {
		return false, false, fmt.Errorf("%s: %w", describe, err)
	}
	if len(locked.IDs) == 0 {
		return false, false, nil
	}
	var issue, task, generation string
	if err := tx.QueryRow(ctx, `select issue, payload->>'task', payload->>'generation' from outbox where id = $1 and `+outboxReadable,
		id).Scan(&issue, &task, &generation); err != nil {
		return false, false, fmt.Errorf("%s: %w", describe, err)
	}
	tag, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{heads}', $2::jsonb)
		where id = $1 and outbox.id = any($6) and `+outboxReadable+` and not exists (select 1 from outbox newer
			where newer.kind = 'task_branch' and newer.issue = $3
			and newer.id > $1 and newer.payload->>'task' = $4 and newer.payload->>'generation' = $5)`,
		id, string(encoded), issue, task, generation, locked.IDs)
	if err != nil {
		return false, false, fmt.Errorf("%s: %w", describe, err)
	}
	return true, tag.RowsAffected() == 1, nil
}
