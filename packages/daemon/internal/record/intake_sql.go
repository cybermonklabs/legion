package record

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// RecordStreamPosition records a consumer's greatest applied sequence and time.
func RecordStreamPosition(ctx context.Context, tx pgx.Tx, consumer string, seq uint64, at time.Time) error {
	_, err := tx.Exec(ctx, `insert into consumer_positions (consumer, stream_seq, stream_time) values ($1, $2, $3)
		on conflict (consumer) do update set
			stream_seq = greatest(consumer_positions.stream_seq, excluded.stream_seq),
			stream_time = greatest(consumer_positions.stream_time, excluded.stream_time)`,
		consumer, int64(seq), at.Truncate(time.Microsecond))
	return err
}

// StoredStreamPosition reads the time of the last applied message of a consumer.
func StoredStreamPosition(ctx context.Context, tx pgx.Tx, consumer string) (time.Time, error) {
	var at time.Time
	err := tx.QueryRow(ctx, `select stream_time from consumer_positions where consumer = $1`, consumer).Scan(&at)
	return at, err
}

// StoredStreamSeq reads the stream sequence of the last applied message of a consumer, and
// pgx.ErrNoRows for a consumer that has applied none.
func StoredStreamSeq(ctx context.Context, tx pgx.Tx, consumer string) (int64, error) {
	var seq int64
	err := tx.QueryRow(ctx, `select stream_seq from consumer_positions where consumer = $1`, consumer).Scan(&seq)
	return seq, err
}
