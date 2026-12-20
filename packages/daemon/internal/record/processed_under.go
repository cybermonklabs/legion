package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ProcessedUnder is the event id of each mark of source (processed_events) whose id starts with
// prefix, in id order: the marks one issue's generation keeps under a source whose ids open with
// the issue's key and its generation.
func ProcessedUnder(ctx context.Context, tx pgx.Tx, source, prefix string) ([]string, error) {
	rows, err := tx.Query(ctx, `select event_id from processed_events where source = $1 and starts_with(event_id, $2) order by event_id`,
		source, prefix)
	if err != nil {
		return nil, fmt.Errorf("read the marks of %s under %q: %w", source, prefix, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the marks of %s under %q: %w", source, prefix, err)
	}
	return ids, nil
}
