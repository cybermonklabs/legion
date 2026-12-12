package record

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// ProcessedOf reads the event IDs already marked for source.
func ProcessedOf(ctx context.Context, tx pg.Tx, source string, eventIDs []string) ([]string, error) {
	rows, err := tx.Query(ctx, pg.Read(`select event_id from processed_events where source = $1 and event_id = any($2::text[])`, source, eventIDs))
	if err != nil {
		return nil, err
	}
	return pg.CollectRows(rows, pg.RowTo[string])
}
