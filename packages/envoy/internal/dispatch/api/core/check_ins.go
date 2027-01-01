package core

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/checkins"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// RemoveCheckInSQL removes the check-in $1 at the time $2.
const RemoveCheckInSQL = `update check_ins set state = 'removed', updated_at = $2 where id = $1`

// LiveCheckInOf reads the check-in of issueKey that is not removed, and locks its row until tx ends.
func LiveCheckInOf(ctx context.Context, tx pgx.Tx, issueKey string) (checkins.Row, bool, error) {
	row, err := checkins.ScanRow(tx.QueryRow(ctx, `select `+checkins.RowColumns+` `+checkins.RowFrom+
		` where ci.issue_key = $1 and ci.state <> 'removed' for update of ci`, issueKey))
	if errors.Is(err, pgx.ErrNoRows) {
		return checkins.Row{}, false, nil
	}
	if err != nil {
		return checkins.Row{}, false, fmt.Errorf("read the check-in of %s: %w", issueKey, err)
	}
	return row, true, nil
}

// RemoveDeletedThreadCheckIn removes the check-in of the thread whose first comment is comment, in
// the write that deletes that comment.
func (s *Server) RemoveDeletedThreadCheckIn(ctx context.Context, tx pgx.Tx, queue WriteQueue, comment model.Comment, actor model.Actor) (*model.Event, error) {
	if comment.IssueKey == nil {
		return nil, nil
	}
	row, found, err := LiveCheckInOf(ctx, tx, *comment.IssueKey)
	if err != nil || !found || row.ThreadID != comment.ID {
		return nil, err
	}
	if err := QueueExec(queue, RemoveCheckInSQL, row.ID, s.CheckInClock().Now()); err != nil {
		return nil, err
	}
	row.State = model.CheckInStateRemoved
	return s.QueueEvent(queue, model.CheckInChangedEvent.New(IssueOwner(row.IssueKey).Event(actor), actor,
		CheckInChange(row, model.CheckInChangeRemoved, "")))
}

// CheckInChange is the payload of a check_in.changed event for row.
func CheckInChange(row checkins.Row, change, previous string) model.CheckInChangedPayload {
	return model.CheckInChangedPayload{
		CheckInID: row.ID, ThreadID: row.ThreadID, SessionID: row.SessionID, PreviousSessionID: previous, State: row.State, Change: change,
	}
}

// AppendCheckInChanges appends one check_in.changed event of issueKey for each change.
func (s *Server) AppendCheckInChanges(ctx context.Context, tx pgx.Tx, actor model.Actor, issueKey string, changes ...model.CheckInChangedPayload) ([]model.Event, error) {
	written := make([]model.Event, 0, len(changes))
	for _, change := range changes {
		event, err := s.AppendEvent(ctx, tx, model.CheckInChangedEvent.New(IssueOwner(issueKey).Event(actor), actor, change))
		if err != nil {
			return nil, err
		}
		written = append(written, event)
	}
	return written, nil
}
