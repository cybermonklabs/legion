package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ClaimStopSeen takes the claim of one stop of issue, named by the issue byKey at seq, the sequence
// of byKey's own event in byKey's project, never this issue's own sequence. For HiddenAncestor it is
// the sequence of the notice in this issue's own log. It answers true where this transaction is the
// first to take this stop, and false where this stop, or a newer one of the same byKey, was already
// taken.
//
// The read and the write are one statement, so the row lock is held for the rest of the caller's
// transaction and the claim commits or rolls back with the effects the caller then runs. A stop
// whose transaction fails stays unclaimed and applies on its next delivery.
//
// What it holds is one pair of issue and byKey: two ancestors stopping one issue are two stops, each
// taken on its own, unless both are a HiddenAncestor. A stop taken while another already holds the
// issue keeps that first stop and still reaches what runs beneath it, and its claim keeps a replay of
// it from applying after the issue's own todo. The local walk of a stop and Dispatch's notice of it
// claim the same pair, byKey and the sequence of byKey's own event, so of the two, whichever comes
// second applies nothing, except that the workflow still takes a notice that a root's own log holds
// after the todo that started it. It is no fence for the mark, which is first-writer-wins already; it fences
// the effects that run before the mark.
//
// A seq of zero or less is refused rather than claimed. A stop whose producer left out the source
// sequence cannot be ordered against another of the same byKey, and a second zero would read as
// already seen, so the fence would swallow its producer's defect in silence.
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

// StopSeen is what a reader of the record sees of one claimed stop: the sequence of the source
// issue's own event, and when this daemon applied it.
type StopSeen struct {
	BySeq int64
	At    time.Time
}

// StopsSeen answers the claimed stops of issue, by the key of the issue whose stop each is. A test
// reads it to tell "the stop applied once" from "the stop never arrived": the two are one absence
// without it.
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
