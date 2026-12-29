package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ClaimStopSeen takes the claim of one stop of issue at seq in the event log of byKey.
// For a visible source, byKey is the stopped issue and seq is its stopping event's sequence.
// For a notice whose source is hidden, byKey is issue and seq is the notice's own sequence.
// It answers true where this transaction is the first to take this stop, and false where this stop,
// or a newer one under the same byKey, was already taken.
//
// The read and the write are one statement, so the row lock is held for the rest of the caller's
// transaction and the claim commits or rolls back with the effects the caller then runs. A stop
// whose transaction fails stays unclaimed and applies on its next delivery.
//
// What it holds is one pair of issue and byKey. Visible ancestors have separate pairs; notices
// whose sources are hidden share issue's own pair with its status moves, at distinct sequences
// from that same event log. A stop taken while another already holds the issue keeps that first
// stop, and its claim keeps a replay from applying after issue's own todo. Where Dispatch shows
// the source, the local walk and the notice of that stop claim the same pair and sequence, so
// whichever comes second applies nothing. This fences the effects that run before the mark,
// which is first-writer-wins already.
//
// A seq of zero or less is refused rather than claimed. A stop with no usable sequence cannot be
// ordered against another of the same byKey, and a second zero would read as already seen.
// A notice without both source fields instead uses its recipient and its own sequence.
func (s *Postgres) ClaimStopSeen(ctx context.Context, tx pgx.Tx, issue, byKey string, seq int64, at time.Time) (bool, error) {
	if seq <= 0 {
		return false, fmt.Errorf("claim the stop of %s by %s: the fact carries no Dispatch sequence of %s's own event", issue, byKey, byKey)
	}
	var kept int64
	err := tx.QueryRow(ctx, `insert into issue_stops_seen (issue, by_key, by_seq, seen_at)
		values ($1, $2, $3, $4)
		on conflict (issue, by_key) do update set by_seq = excluded.by_seq, seen_at = excluded.seen_at
		  where issue_stops_seen.by_seq < excluded.by_seq
		returning by_seq`, issue, byKey, seq, at).Scan(&kept)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim the stop of %s by %s at %d: %w", issue, byKey, seq, err)
	}
	return true, nil
}

// StopSeen is what a reader of the record sees of one claimed stop: its sequence in the log named
// by the fence's key, and when this daemon applied it.
type StopSeen struct {
	BySeq int64
	At    time.Time
}

// StopsSeen answers the claimed stops of issue, by the key whose event log orders each stop.
// A hidden-source notice uses issue's own key. A test reads it to tell "the stop applied once"
// from "the stop never arrived": the two are one absence without it.
func (s *Postgres) StopsSeen(ctx context.Context, tx pgx.Tx, issue string) (map[string]StopSeen, error) {
	rows, err := tx.Query(ctx, "select by_key, by_seq, seen_at from issue_stops_seen where issue = $1", issue)
	if err != nil {
		return nil, fmt.Errorf("read the stops seen of %s: %w", issue, err)
	}
	defer rows.Close()
	seen := map[string]StopSeen{}
	for rows.Next() {
		var by string
		var one StopSeen
		if err := rows.Scan(&by, &one.BySeq, &one.At); err != nil {
			return nil, fmt.Errorf("read a stop seen of %s: %w", issue, err)
		}
		seen[by] = one
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the stops seen of %s: %w", issue, err)
	}
	return seen, nil
}
