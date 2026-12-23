package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// CancelIssueRelease ends a release that did not finish, in one transaction: the mark goes.
//
// The transaction takes the project barrier first, as every other writer of the issue's
// lifecycle does (ReleaseIdleIssue, IssueRelease, IssueSuspension). The cancel reads the mark
// `for update`, after the barrier.
func (s *Store) CancelIssueRelease(ctx context.Context, project, issue string) (ReleaseCancelled, error) {
	return s.cancelIssueRelease(ctx, project, issue, nil)
}

// DeclineIssueRelease cancels a release whose check declined it, as CancelIssueRelease does, and in
// the same transaction records the decline (recordDecline). The decline is written only where the
// cancel found the release's mark: a check of a release that is over records nothing and tells
// nobody, so a check its lane runs again after the decline committed writes no second row and no
// second message. ReleaseCancelled.Declined says whether it was written, and Told whether its
// message was queued, or, for a pod no path can read, whether the observation's two notices were
// (IdleReleaseDecline.NoReader, recordNoReader).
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

// cancelIssueRelease is CancelIssueRelease, and DeclineIssueRelease where declined is not nil:
// declined runs in the cancel's transaction once the mark is read, before the mark is deleted, and
// only where a mark stood that the cancel may end. It runs on the transaction's own context, so a
// hook its writes register (OnCommit), such as the line of a notice it queues, waits for the
// cancel's commit. Both refuse a paused whose moment is zero, or that carries a backstop without
// both of its rules (checkBackstopRules), before the transaction opens, so a refused cancel or
// decline writes nothing.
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
		// A release whose teardown recorded it has taken its pod (ReleaseDecision.PodTaken), and
		// one whose teardown the runtime was authorized to carry out may have taken it
		// (ReleaseDecision.Committed). Nothing undoes that: its teardown finishes it, and no cancel
		// may resume its roles in a pod that is gone.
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

// ReleaseCancelled is what one cancel of a release did (CancelIssueRelease). Declined is whether
// a decline found the release's mark and recorded the decline (DeclineIssueRelease), and Told
// whether it queued the decline's message, which a decline that found the work on record does not;
// a cancel answers false for both.
type ReleaseCancelled struct {
	Cancelled bool
	Declined  bool
	Told      bool
}
