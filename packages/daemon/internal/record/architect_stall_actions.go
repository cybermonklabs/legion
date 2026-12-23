package record

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func ArchitectStallReports(ctx context.Context, tx pgx.Tx, source string, keys []string) (map[string]bool, error) {
	if !slices.ContainsFunc(keys, func(key string) bool { return key != "" }) {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select event_id from processed_events where source = $1 and event_id = any($2)`, source, keys)
	if err != nil {
		return nil, fmt.Errorf("read architect stall reports: %w", err)
	}
	defer rows.Close()
	acted := make(map[string]bool, len(keys))
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		acted[key] = true
	}
	return acted, rows.Err()
}

func ArchitectStallReceipt(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string) (*time.Time, *string, *string, error) {
	var at *time.Time
	var request, sendError *string
	err := tx.QueryRow(ctx, `select d.delivered_at, d.marked_by, d.last_send_error
		from (select 1) s left join pending_task_deliveries d on d.claim_token = $1 and d.delivery_id = $2`, token, delivery).
		Scan(&at, &request, &sendError)
	return at, request, sendError, err
}

func ArchitectStallFailure(ctx context.Context, tx pgx.Tx, token claim.Token, launch uint64, startRow int64) (cause, failure, startError *string, err error) {
	err = tx.QueryRow(ctx, `select c.failure_cause, c.failure, o.last_error
		from (select 1) s left join claims c on c.token = $1 and c.generation = $2
		left join outbox o on o.id = $3`, token, launch, startRow).Scan(&cause, &failure, &startError)
	return cause, failure, startError, err
}
