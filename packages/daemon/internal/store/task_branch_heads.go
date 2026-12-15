package store

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// CheckpointTaskBranch writes heads, the commit each need's branch stood at when a task_branch row
// first read it (the record's TaskBranch.Heads), over the heads of the task_branch outbox row id,
// only while lease still holds the row, and answers whether it did. It writes that one field, so
// the generation and the task the row serves stay as they were queued.
func CheckpointTaskBranch(ctx context.Context, tx pgx.Tx, id int64, lease string, heads map[string]string) (bool, error) {
	encoded, err := json.Marshal(heads)
	if err != nil {
		return false, fmt.Errorf("keep the needs' heads on task branch row %d: %w", id, err)
	}
	tag, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{heads}', $3::jsonb)
		where id = $1 and lease_token = $2 and kind = 'task_branch'`, id, lease, string(encoded))
	if err != nil {
		return false, fmt.Errorf("keep the needs' heads on task branch row %d: %w", id, err)
	}
	return tag.RowsAffected() == 1, nil
}
