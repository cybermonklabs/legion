package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const closeCommentSettle = 3 * time.Minute

const closeCommentSkew = time.Minute

func (r *outbox) closeComment(ctx context.Context, row record.OutboxRow, issue string, github githubrest.Client, repo, recorded ghrepo.Repository, number int, body string) error {
	if err := ghbranch.CheckComment(ctx, body, r.privateNameRules); err != nil {
		return err
	}
	comment := record.NewCloseComment(issue, recorded.String(), number, body)
	key := comment.Key
	now := r.now().UTC()
	var admitted record.CloseCommentAdmission
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		admitted, err = r.records.AdmitCloseComment(ctx, tx, comment, now)
		return err
	}); err != nil {
		return err
	}
	id, attempted := admitted.Marker, admitted.Attempted
	switch admitted.State {
	case record.CloseCommentPosted:
		return nil
	case record.CloseCommentUnresolved:
		readAt := attempted.Add(closeCommentSettle)
		if now.Before(readAt) {
			r.log.Info("outbox close comment waits for the read of its earlier send", "row", row.ID, "issue", issue, "pullRequest", number,
				"marker", id, "attempted_at", attempted, "read_at", readAt)
			return wait.Until(readAt, fmt.Sprintf("the comment on %s#%d was sent at %s with no answer known: its read waits until %s",
				repo, number, attempted.Format(time.RFC3339), readAt.Format(time.RFC3339)))
		}
		commentID, found, err := ghbranch.FindComment(ctx, github, repo, number, id, attempted.Add(-closeCommentSkew))
		if err != nil {
			return err
		}
		if found {
			if err := r.recordCloseComment(ctx, key, commentID, now); err != nil {
				return err
			}
			r.log.Info("outbox close comment found from an earlier send", "row", row.ID, "issue", issue, "pullRequest", number,
				"marker", id, "comment_id", commentID, "attempted_at", attempted)
			return nil
		}
		earlier := attempted
		var moved bool
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			attempted, moved, err = r.records.ReattemptCloseComment(ctx, tx, key, earlier, now)
			return err
		}); err != nil {
			return err
		}
		if !moved {
			return fmt.Errorf("send the comment on %s#%d again: another run sent it since", repo, number)
		}
		r.log.Info("outbox close comment sent again: no comment holds its key", "row", row.ID, "issue", issue, "pullRequest", number,
			"marker", id, "attempted_at", attempted, "earlier_attempted_at", earlier)
	}
	commentID, err := ghbranch.PostComment(ctx, github, repo, number, body, id, r.privateNameRules)
	if err == nil {
		if err := r.recordCloseComment(ctx, key, commentID, r.now().UTC()); err != nil {
			return err
		}
		r.log.Info("outbox close comment written", "row", row.ID, "issue", issue, "pullRequest", number, "marker", id, "comment_id", commentID)
		return nil
	}
	if writeOutcomeUnknown(err) {
		return err
	}
	if clearErr := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.ClearCloseCommentAttempt(ctx, tx, key, attempted)
	}); clearErr != nil {
		return errors.Join(err, clearErr)
	}
	return err
}

func (r *outbox) recordCloseComment(ctx context.Context, key string, commentID int64, now time.Time) error {
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.RecordCloseComment(ctx, tx, key, commentID, now)
	})
}

func writeOutcomeUnknown(err error) bool {
	var refusal *leakguard.Refusal
	var setup *leakguard.SetupFailure
	if errors.As(err, &refusal) || errors.As(err, &setup) {
		return false
	}
	var answer *githubrest.Answer
	if errors.As(err, &answer) {
		return answer.Status >= http.StatusInternalServerError || answer.Status == http.StatusRequestTimeout
	}
	return !githubrest.Answered(err)
}
