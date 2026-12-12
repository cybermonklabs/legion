package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// StateSnapshotParts is the body parts of one answer to a Dispatch snapshot request, as the
// daemon's stream budget counts them (state_snapshot_parts): Project is the Dispatch project key,
// Request the request's id, and Stored the most each part takes on the notification stream, part 1
// first. At is the moment on the daemon's clock it counts them, just before it publishes the first.
// ForgetAtOrBefore is the moment at or before which a part counted then has surely left the stream,
// and Budget is the most the project's counted parts may take, these among them.
type StateSnapshotParts struct {
	Project          string
	Request          string
	Stored           []int64
	At               time.Time
	ForgetAtOrBefore time.Time
	Budget           int64
}

// StateSnapshotReservation is what ReserveStateSnapshotParts found: Spent, what the project's parts
// counted before this answer take, and Reserved, whether this answer's parts fit the budget beside
// them and are counted now.
type StateSnapshotReservation struct {
	Spent    int64
	Reserved bool
}

// ReserveStateSnapshotParts counts parts against the project's budget, in one transaction under an
// advisory lock of the project's own (the two-key form, as LockIssueForPause's): it deletes the
// project's parts counted at or before ForgetAtOrBefore, sums the rest, and where the sum and
// parts' together stay at or under Budget it writes one row for each part, at At. Where they do
// not, it writes none, and the caller publishes no part of the answer. The daemon calls it before
// it publishes the answer's first body part, so a daemon that stops mid-answer has counted every
// part it may have published: a count that is high is the one way it can be wrong. A part of a
// request already counted, which only an answer begun again after a restart writes, keeps the
// larger size and the later moment.
func (s *Store) ReserveStateSnapshotParts(ctx context.Context, parts StateSnapshotParts) (StateSnapshotReservation, error) {
	var reservation StateSnapshotReservation
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('legion.state_snapshot_parts'), hashtext($1::text))`, parts.Project); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from state_snapshot_parts where project = $1 and published_at <= $2`, parts.Project, parts.ForgetAtOrBefore); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select coalesce(sum(bytes), 0)::bigint from state_snapshot_parts where project = $1`, parts.Project).Scan(&reservation.Spent); err != nil {
			return err
		}
		var asked int64
		for _, stored := range parts.Stored {
			asked += stored
		}
		if reservation.Spent+asked > parts.Budget {
			return nil
		}
		if _, err := tx.Exec(ctx, `insert into state_snapshot_parts (project, request_id, part, bytes, published_at)
			select $1, $2, stored.part, stored.bytes, $3 from unnest($4::bigint[]) with ordinality as stored (bytes, part)
			on conflict (project, request_id, part) do update
			set bytes = greatest(state_snapshot_parts.bytes, excluded.bytes), published_at = greatest(state_snapshot_parts.published_at, excluded.published_at)`,
			parts.Project, parts.Request, parts.At, parts.Stored); err != nil {
			return err
		}
		reservation.Reserved = true
		return nil
	})
	if err != nil {
		return StateSnapshotReservation{}, fmt.Errorf("count the snapshot parts of request %s of %s against the stream budget: %w", parts.Request, parts.Project, err)
	}
	return reservation, nil
}

// ForgetStateSnapshotParts takes off the count the parts of project's request numbered above
// after: the parts of an answer whose publish stopped at part after, which never went out. The part
// whose publish failed stays counted, since the stream may have stored it. Deleting rows the table
// does not hold is success.
func (s *Store) ForgetStateSnapshotParts(ctx context.Context, project, request string, after int) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from state_snapshot_parts where project = $1 and request_id = $2 and part > $3`, project, request, after)
		return err
	})
	if err != nil {
		return fmt.Errorf("take the snapshot parts of request %s of %s above part %d off the stream budget: %w", request, project, after, err)
	}
	return nil
}

// StateSnapshotSpent is what project's counted parts take that were counted after
// forgetAtOrBefore: the count ReserveStateSnapshotParts would find, read alone.
func (s *Store) StateSnapshotSpent(ctx context.Context, project string, forgetAtOrBefore time.Time) (int64, error) {
	return ReadOnly(ctx, s.pool, "read the stream budget spent by the snapshots of "+project, func(ctx context.Context, tx pgx.Tx) (int64, error) {
		var spent int64
		if err := tx.QueryRow(ctx, `select coalesce(sum(bytes), 0)::bigint from state_snapshot_parts where project = $1 and published_at > $2`,
			project, forgetAtOrBefore).Scan(&spent); err != nil {
			return 0, fmt.Errorf("read the stream budget spent by the snapshots of %s: %w", project, err)
		}
		return spent, nil
	})
}
