package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// QuietDue is one issue's quiet replacement row (quiet_replacements): the issue, the pod a wake
// judged on an older image ("" until one does) and that drift's reasons, the moment the daemon
// judges the row next, and the pulls a move or a delete of the row is conditioned on.
type QuietDue struct {
	Issue   string
	Pod     string
	Reasons string
	Due     time.Time
	Pulls   int64
}

// pullQuietReplacement makes the quiet replacement row of issue, of project, due at once, inside
// the transaction of a write of one of its claims or of a report of one of its sessions: the end
// of a turn and a report that a session's own work stopped are the moments a pod grows quiet. It
// matches the row's primary key.
func pullQuietReplacement(ctx context.Context, tx pgx.Tx, project, issue string) error {
	if issue == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `update quiet_replacements set due = 'epoch', pulls = nextval('deadline_pulls')
		where project = $1 and issue = $2`, project, issue)
	return err
}

// TrackClaimEvents hands each committed write of a claim of an issue, and each committed report of
// a claim's session, to event, with the claim's issue, on the committing goroutine: the daemon's
// wake of its quiet replacements (internal/daemon's claimEvent). nil hands none.
func (s *Store) TrackClaimEvents(event func(issue string)) {
	if event == nil {
		s.claimEvents.Store(nil)
		return
	}
	s.claimEvents.Store(&event)
}

// claimEventOnCommit queues issue's claim event for the commit of ctx's transaction.
func (s *Store) claimEventOnCommit(ctx context.Context, issue string) {
	if issue == "" {
		return
	}
	if event := s.claimEvents.Load(); event != nil {
		pg.OnCommit(ctx, func() { (*event)(issue) })
	}
}

// StartQuietReplacements writes, at the daemon's start, one quiet replacement row due at once for
// each of issues, and makes every row an earlier daemon life left due at once too. No row keeps the
// pod it was judged on: that judgment read the drift of the daemon that made it, and this start can
// run another image.
func (s *Store) StartQuietReplacements(ctx context.Context, project string, issues []string) error {
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update quiet_replacements set pod = '', reasons = '', due = 'epoch', pulls = nextval('deadline_pulls')
			where project = $1`, project); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into quiet_replacements (project, issue, due)
			select $1, issue, 'epoch' from unnest($2::text[]) as issue
			on conflict (project, issue) do nothing`, project, issues)
		return err
	}); err != nil {
		return fmt.Errorf("write the quiet replacements of %s: %w", project, err)
	}
	return nil
}

// NextQuietDue is the earliest quiet replacement row of project, and false where none stands.
func (s *Store) NextQuietDue(ctx context.Context, project string) (time.Time, bool, error) {
	var next *time.Time
	if err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelock.ProjectRead(ctx); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select min(due) from quiet_replacements where project = $1`, project).Scan(&next)
	}); err != nil {
		return time.Time{}, false, fmt.Errorf("read the next quiet replacement of %s: %w", project, err)
	}
	if next == nil {
		return time.Time{}, false, nil
	}
	return next.UTC(), true, nil
}

// DueQuietReplacements is each quiet replacement row of project due at or before at, in issue order.
func (s *Store) DueQuietReplacements(ctx context.Context, project string, at time.Time) ([]QuietDue, error) {
	var due []QuietDue
	if err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelock.ProjectRead(ctx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select issue, pod, reasons, due, pulls from quiet_replacements
			where project = $1 and due <= $2 order by issue`, project, at.UTC())
		if err != nil {
			return err
		}
		due, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (QuietDue, error) {
			var d QuietDue
			err := row.Scan(&d.Issue, &d.Pod, &d.Reasons, &d.Due, &d.Pulls)
			d.Due = d.Due.UTC()
			return d, err
		})
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the due quiet replacements of %s: %w", project, err)
	}
	return due, nil
}

// MoveQuietDue moves d's row to at, with the pod and reasons d carries, where no write set it due at
// once since d was read.
func (s *Store) MoveQuietDue(ctx context.Context, project string, d QuietDue, at time.Time) error {
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update quiet_replacements set due = $4, pod = $5, reasons = $6
			where project = $1 and issue = $2 and pulls = $3`, project, d.Issue, d.Pulls, at.UTC(), d.Pod, d.Reasons)
		return err
	}); err != nil {
		return fmt.Errorf("move the quiet replacement of %s: %w", d.Issue, err)
	}
	return nil
}

// CloseQuietDue deletes d's row, where no write set it due at once since d was read.
func (s *Store) CloseQuietDue(ctx context.Context, project string, d QuietDue) error {
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from quiet_replacements where project = $1 and issue = $2 and pulls = $3`, project, d.Issue, d.Pulls)
		return err
	}); err != nil {
		return fmt.Errorf("close the quiet replacement of %s: %w", d.Issue, err)
	}
	return nil
}
