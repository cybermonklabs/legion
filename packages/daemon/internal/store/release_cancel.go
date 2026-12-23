package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func (s *Store) CancelIssueRelease(ctx context.Context, project, issue string) (ReleaseCancelled, error) {
	return s.cancelIssueRelease(ctx, project, issue, nil)
}

func (s *Store) DeclineIssueRelease(ctx context.Context, project, issue string, decline IdleReleaseDecline) (ReleaseCancelled, error) {
	if err := decline.check(issue); err != nil {
		return ReleaseCancelled{}, err
	}
	var told bool
	cancelled, err := s.cancelIssueRelease(ctx, project, issue, func(ctx context.Context, tx pgx.Tx) (err error) {
		told, err = recordDecline(ctx, tx, project, issue, decline)
		return err
	})
	cancelled.Told = told && cancelled.Declined
	return cancelled, err
}

func (s *Store) cancelIssueRelease(ctx context.Context, project, issue string, declined func(ctx context.Context, tx pgx.Tx) error) (ReleaseCancelled, error) {
	if project == "" || issue == "" {
		return ReleaseCancelled{}, errors.New("cancelling a release needs its project and its issue")
	}
	var cancelled ReleaseCancelled
	err := TransactScoped(ctx, s.pool, "cancel issue release", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		cancelled = ReleaseCancelled{}
		var recorded int64
		var committed bool
		err := tx.QueryRow(ctx, `select committed,
			coalesce((select p.id from pod_releases p where p.issue_release_id = issue_releases.id), 0) from issue_releases
			where project = $1 and issue = $2 for update`, project, issue).Scan(&committed, &recorded)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if recorded != 0 {
			return fmt.Errorf("the release of %s took its pod and was recorded as release %d, so it cannot be cancelled: its teardown finishes it", issue, recorded)
		}
		if committed {
			return fmt.Errorf("the release of %s was authorized to take its pod, so it cannot be cancelled: its teardown finishes it", issue)
		}
		if declined != nil {
			if err := declined(ctx, tx); err != nil {
				return err
			}
			cancelled.Declined = true
		}
		cancelled.Cancelled = true
		return deleteIssueRelease(ctx, tx, project, issue)
	})
	if err != nil {
		return ReleaseCancelled{}, fmt.Errorf("cancel the release of %s: %w", issue, err)
	}
	return cancelled, nil
}

type ReleaseCancelled struct {
	Cancelled bool
	Declined  bool
	Told      bool
}
