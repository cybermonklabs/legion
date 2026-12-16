package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// SilenceDue is one claim's silence deadline (silence_deadlines): the claim, its issue, the moment
// the daemon judges its silence next, and the count of the writes that set the row due at once,
// which a move of the row is conditioned on (MoveSilenceDue).
type SilenceDue struct {
	Token claim.Token
	Issue string
	Due   time.Time
	Pulls int64
}

// keepSilenceDeadline writes c's silence row inside the transaction of a write of the claim
// (putClaim): a claim of an issue and a role between turns (ready or idle) is due at once, so the
// daemon's next wake judges it (internal/daemon's wakeDueSilences), and any other claim has no row.
func keepSilenceDeadline(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	if c.Issue == "" || c.Role == "" || (c.State != supervise.StateReady && c.State != supervise.StateIdle) {
		_, err := tx.Exec(ctx, `delete from silence_deadlines where token = $1`, string(c.Token))
		return err
	}
	_, err := tx.Exec(ctx, `insert into silence_deadlines (token, project, issue, due) values ($1, $2, $3, 'epoch')
		on conflict (token) do update set issue = excluded.issue, due = 'epoch', pulls = silence_deadlines.pulls + 1`,
		string(c.Token), c.Project, c.Issue)
	return err
}

// TrackClaimEvents hands each committed write of a claim of an issue, and each committed report of
// a claim's session, to event, with the claim's issue, on the committing goroutine: the daemon's
// wake of its silence deadlines and of its quiet replacements (internal/daemon's claimEvent). nil
// hands none.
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
		OnCommit(ctx, func() { (*event)(issue) })
	}
}

// NextSilenceDue is the earliest silence deadline of project's claims, and false where none stands.
func (s *Store) NextSilenceDue(ctx context.Context, project string) (time.Time, bool, error) {
	var next *time.Time
	if err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select min(due) from silence_deadlines where project = $1`, project).Scan(&next)
	}); err != nil {
		return time.Time{}, false, fmt.Errorf("read the next silence deadline of %s: %w", project, err)
	}
	if next == nil {
		return time.Time{}, false, nil
	}
	return next.UTC(), true, nil
}

// DueSilences is each silence deadline of project's claims due at or before at, in due order.
func (s *Store) DueSilences(ctx context.Context, project string, at time.Time) ([]SilenceDue, error) {
	var due []SilenceDue
	if err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select token, issue, due, pulls from silence_deadlines
			where project = $1 and due <= $2 order by due, token`, project, at.UTC())
		if err != nil {
			return err
		}
		due, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (SilenceDue, error) {
			var d SilenceDue
			var token string
			err := row.Scan(&token, &d.Issue, &d.Due, &d.Pulls)
			d.Token, d.Due = claim.Token(token), d.Due.UTC()
			return d, err
		})
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the due silence deadlines of %s: %w", project, err)
	}
	return due, nil
}

// MoveSilenceDue moves d's row to at, where no write set it due at once since d was read (its
// pulls are d's): such a write asks for a judgment the move would put off.
func (s *Store) MoveSilenceDue(ctx context.Context, d SilenceDue, at time.Time) error {
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update silence_deadlines set due = $3 where token = $1 and pulls = $2`, string(d.Token), d.Pulls, at.UTC())
		return err
	}); err != nil {
		return fmt.Errorf("move the silence deadline of %s: %w", d.Token, err)
	}
	return nil
}

// CloseSilenceDue deletes d's row, where no write set it due at once since d was read.
func (s *Store) CloseSilenceDue(ctx context.Context, d SilenceDue) error {
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from silence_deadlines where token = $1 and pulls = $2`, string(d.Token), d.Pulls)
		return err
	}); err != nil {
		return fmt.Errorf("close the silence deadline of %s: %w", d.Token, err)
	}
	return nil
}
