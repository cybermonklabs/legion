package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type outboxReader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func queuedSince(ctx context.Context, q outboxReader, mark int64) ([]heldRow, error) {
	rows, err := q.Query(ctx, `select id, kind, issue, payload from outbox where id > $1 order by id`, mark)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var queued []heldRow
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			return nil, err
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		queued = append(queued, heldRow{issue: row.Issue, payload: payload})
	}
	return queued, rows.Err()
}
