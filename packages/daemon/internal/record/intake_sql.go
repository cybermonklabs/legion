package record

import (
	"context"
	"time"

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

// RecordStreamPosition records a consumer's greatest applied sequence and time.
func RecordStreamPosition(ctx context.Context, tx pg.Tx, consumer string, seq uint64, at time.Time) error {
	_, err := tx.Exec(ctx, pg.Write(`insert into consumer_positions (consumer, stream_seq, stream_time) values ($1, $2, $3)
		on conflict (consumer) do update set
			stream_seq = greatest(consumer_positions.stream_seq, excluded.stream_seq),
			stream_time = greatest(consumer_positions.stream_time, excluded.stream_time)`,
		consumer, int64(seq), at.Truncate(time.Microsecond)))
	return err
}

// StoredStreamPosition reads the time of the last applied message of a consumer.
func StoredStreamPosition(ctx context.Context, tx pg.Tx, consumer string) (time.Time, error) {
	var at time.Time
	err := tx.QueryRow(ctx, pg.Read(`select stream_time from consumer_positions where consumer = $1`, consumer)).Scan(&at)
	return at, err
}
