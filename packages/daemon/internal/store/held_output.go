package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/pgdsn"
)

// HeldOutputStore keeps the output parent's undecided lines in the daemon's own database. It has
// no migration or logger: only the child's normal Store.Migrate, after its project hold, creates
// the table. Every operation returns database errors, an absent table included, so the output
// gate can retry without losing a line or treating an unreadable queue as an empty one.
//
// The parent appends sequentially and drains by sequence. First never consumes a row: the gate
// deletes it only after writing the form the next privacy read decides.
type HeldOutputStore struct {
	pool *pgxpool.Pool
}

// OpenHeldOutput parses dsn and creates a lazy, single-connection pool. It acquires no connection,
// pings nothing, runs no migration and logs nothing, so the child can take its project hold before
// any schema write even on the first boot. PoolConfig keeps the daemon's connection conventions;
// bytea is outside its text codec rule and retains the exact bytes of each line.
func OpenHeldOutput(dsn string) (*HeldOutputStore, error) {
	config, err := PoolConfig(dsn)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, dsn, err)
	}
	// Override warm-pool settings too: either minimum would dial in the background at creation.
	config.MaxConns = 1
	config.MinConns = 0
	config.MinIdleConns = 0
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, dsn, err)
	}
	return &HeldOutputStore{pool: pool}, nil
}

// Close releases the parent's pool and its connection.
func (s *HeldOutputStore) Close() {
	s.pool.Close()
}

// Stats returns the committed line count and their total byte length in one database snapshot.
func (s *HeldOutputStore) Stats(ctx context.Context) (int64, int64, error) {
	var lines, size int64
	err := s.pool.QueryRow(ctx, `select count(*), coalesce(sum(octet_length(line)), 0) from held_output_lines`).Scan(&lines, &size)
	if err != nil {
		return 0, 0, fmt.Errorf("count held output lines: %w", err)
	}
	return lines, size, nil
}

// Append commits line exactly as received, including its newline, if any. A nil slice is an empty
// line, not SQL NULL. The caller retains its slice and may reuse it once Append returns. A caller
// that retries a failed append uses AppendOnce instead, retaining its sequence across attempts.
func (s *HeldOutputStore) Append(ctx context.Context, line []byte) error {
	var sequence int64
	return s.AppendOnce(ctx, &sequence, line)
}

// AppendOnce reserves a sequence only when *sequence is zero, then commits line under that same
// sequence on every attempt. An INSERT whose reply is lost may already have committed; retrying
// its sequence inserts nothing twice. The caller keeps the non-nil sequence pointer and the same
// line across errors, and clears the sequence only once the line is committed or its output form
// has been decided. A failed reservation can leave a sequence gap, but writes no line.
func (s *HeldOutputStore) AppendOnce(ctx context.Context, sequence *int64, line []byte) error {
	if *sequence == 0 {
		var reserved int64
		if err := s.pool.QueryRow(ctx, `select nextval(pg_get_serial_sequence('held_output_lines', 'seq')::regclass)`).Scan(&reserved); err != nil {
			return fmt.Errorf("reserve held output sequence: %w", err)
		}
		*sequence = reserved
	}
	if line == nil {
		line = []byte{}
	}
	if _, err := s.pool.Exec(ctx, insertHeldOutputLine, *sequence, line); err != nil {
		return fmt.Errorf("append held output line %d: %w", *sequence, err)
	}
	return nil
}

// insertHeldOutputLine commits one line under a sequence the caller already reserved. A committed
// row of that sequence wins: the INSERT then changes nothing. An unfinished INSERT of it makes this
// one wait for that transaction's end before it decides.
const insertHeldOutputLine = `insert into held_output_lines (seq, held_at, line)
	values ($1, statement_timestamp(), $2) on conflict (seq) do nothing`

// nextHeldOutputLine retires two sequences and reads the oldest other line in one statement. The
// main query reads the snapshot taken before its own DELETE, so it excludes both sequences itself.
const nextHeldOutputLine = `with retired as (delete from held_output_lines where seq = $1 or seq = $2)
	select seq, line from held_output_lines where seq <> $1 and seq <> $2 order by seq limit 1`

// First reads the oldest committed line without changing it. Only an empty table returns ok
// false without an error; a table or connection the database refuses is an error for the gate to
// retry. The returned bytes belong to the caller.
func (s *HeldOutputStore) First(ctx context.Context) (seq int64, line []byte, ok bool, err error) {
	err = s.pool.QueryRow(ctx, `select seq, line from held_output_lines order by seq limit 1`).Scan(&seq, &line)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, false, nil
	}
	if err != nil {
		return 0, nil, false, fmt.Errorf("read the first held output line: %w", err)
	}
	return seq, line, true, nil
}

// Next retires the line the gate wrote last (written) and the sequence of an append the gate
// decided before it knew whether that append committed (decided), then reads the oldest line left.
// Zero names no sequence; with both zero, Next is First. Every call is safe to retry with the same
// arguments, and a sequence already retired changes nothing.
//
// A decided sequence is fenced first by AppendOnce: an INSERT of an empty receipt under that
// sequence, ON CONFLICT DO NOTHING, waits for an unfinished original INSERT of it to end. Only
// then does the DELETE take its snapshot, so it retires the committed original rather than
// missing it. The gate passes decided only after writing that line's deciding form, so a receipt
// is safe when no original row exists. If retirement fails, the gate keeps both IDs for retry.
func (s *HeldOutputStore) Next(ctx context.Context, written, decided int64) (seq int64, line []byte, ok bool, err error) {
	if written == 0 && decided == 0 {
		return s.First(ctx)
	}
	if decided != 0 {
		if err := s.AppendOnce(ctx, &decided, nil); err != nil {
			return 0, nil, false, fmt.Errorf("fence decided held output line %d: %w", decided, err)
		}
	}
	err = s.pool.QueryRow(ctx, nextHeldOutputLine, written, decided).Scan(&seq, &line)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, false, nil
	}
	if err != nil {
		return 0, nil, false, fmt.Errorf("retire held output lines %d and %d and read the next: %w", written, decided, err)
	}
	return seq, line, true, nil
}

// Delete removes the line already written by the gate. Retrying a committed delete is harmless:
// a missing sequence deletes nothing, and never deletes the next line in its place.
func (s *HeldOutputStore) Delete(ctx context.Context, seq int64) error {
	if _, err := s.pool.Exec(ctx, `delete from held_output_lines where seq = $1`, seq); err != nil {
		return fmt.Errorf("delete held output line %d: %w", seq, err)
	}
	return nil
}
