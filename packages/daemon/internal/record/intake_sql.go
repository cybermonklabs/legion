package record

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// ProcessedOf reads the event IDs already marked for source.
func ProcessedOf(ctx context.Context, tx pgx.Tx, source string, eventIDs []string) ([]string, error) {
	rows, err := tx.Query(ctx, `select event_id from processed_events where source = $1 and event_id = any($2::text[])`, source, eventIDs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
