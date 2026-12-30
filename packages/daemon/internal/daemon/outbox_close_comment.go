package daemon

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const closeCommentSettle = 3 * time.Minute

const closeCommentSkew = time.Minute

const int4Overflow = "greater than maximum value for int4"

var closeCommentParkedAt = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

type unrecordedCloseComment struct {
	repo      ghrepo.Repository
	number    int
	commentID int64
	marker    string
	err       error
}

func (e *unrecordedCloseComment) Error() string {
	return fmt.Sprintf("the comment %d on %s#%d (marker %s) is on GitHub, and this release cannot record its id: %v",
		e.commentID, e.repo, e.number, e.marker, e.err)
}

func (e *unrecordedCloseComment) Unwrap() error { return e.err }

func unrecorded(err error, repo ghrepo.Repository, number int, commentID int64, marker string) error {
	if commentID <= math.MaxInt32 || !strings.Contains(err.Error(), int4Overflow) {
		return err
	}
	return &unrecordedCloseComment{repo: repo, number: number, commentID: commentID, marker: marker, err: err}
}

func (r *outbox) parkUnrecordedCloseComment(ctx context.Context, row record.OutboxRow, comment *unrecordedCloseComment, cause error) {
	if err := r.retryAt(ctx, row, closeCommentParkedAt, cause); err != nil {
		r.log.Error("outbox close row park not recorded; it runs again when its lease expires", "row", row.ID, "error", err)
		return
	}
	r.log.Error("outbox close row parked: GitHub holds its comment, whose id this release cannot record, so the row stays queued and does not run again",
		"row", row.ID, "kind", row.Kind, "issue", row.Issue, "repo", comment.repo.String(), "pullRequest", comment.number,
		"comment_id", comment.commentID, "marker", comment.marker, "attempts", row.Attempts+1, "next_at", closeCommentParkedAt,
		"error", storetext.FarSideError(cause.Error()))
}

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
				return unrecorded(err, repo, number, commentID, id)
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
			return unrecorded(err, repo, number, commentID, id)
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
