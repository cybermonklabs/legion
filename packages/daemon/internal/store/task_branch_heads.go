package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

func CheckpointTaskBranch(ctx context.Context, tx pgx.Tx, id int64, lease string, heads map[string]string) (held, kept bool, err error) {
	describe := fmt.Sprintf("keep the heads on task branch row %d", id)
	encoded, err := json.Marshal(heads)
	if err != nil {
		return false, false, fmt.Errorf("%s: %w", describe, err)
	}
	var issue, task, generation string
	err = tx.QueryRow(ctx, `select issue, payload->>'task', payload->>'generation' from outbox
		where id = $1 and lease_token = $2 and kind = 'task_branch' for update`, id, lease).Scan(&issue, &task, &generation)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("%s: %w", describe, err)
	}
	tag, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{heads}', $2::jsonb)
		where id = $1 and not exists (select 1 from outbox newer where newer.kind = 'task_branch' and newer.issue = $3
			and newer.id > $1 and newer.payload->>'task' = $4 and newer.payload->>'generation' = $5)`,
		id, string(encoded), issue, task, generation)
	if err != nil {
		return false, false, fmt.Errorf("%s: %w", describe, err)
	}
	return true, tag.RowsAffected() == 1, nil
}
