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

// closeCommentSettle is how long after a send whose outcome is not known a close comment's row waits
// before it reads the pull request's comments for the send: the longest this deployment allows
// GitHub's comment list to lag a write it took, as `legion gh` allows its keyed looks.
const closeCommentSettle = 3 * time.Minute

// closeCommentSkew is how far the read of the comments reaches before the send, for a daemon clock
// ahead of GitHub's, which stamps the comment.
const closeCommentSkew = time.Minute

// closeComment writes body once on pull request number of repo, for close row row of issue, as
// github. GitHub's comment API takes no idempotency key, so the comment's key (record.CloseCommentKey)
// is admitted in the store before the comment is sent, and the comment ends with the key's marker
// (ghbranch.CommentMarker). The key names recorded, the repository as the issue's record names it,
// which the rename pass rewrites together with the key (record.RenameIssueRepository), not repo,
// the name the daemon writes to, which a configured rename moves before the pass writes the issue.
// A comment recorded as written is not sent again. A send whose outcome is not known
// (writeOutcomeUnknown) leaves the key unresolved: a run before closeCommentSettle after it waits
// until then, and a run after reads the pull request's comments for the marker, recording one it
// finds and sending again where none holds it. A send GitHub refused clears the attempt, so the
// row's next run sends again. A body the private-name rules refuse is refused before the key is
// admitted, so it keeps no row and reads nothing.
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
	// The marker is the row's, kept from when it was made: a rename makes the key again of the new
	// name, and a read for the new key's first digits would miss a comment sent before the rename.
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

// recordCloseComment records the comment of key written, with GitHub's commentID.
func (r *outbox) recordCloseComment(ctx context.Context, key string, commentID int64, now time.Time) error {
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.RecordCloseComment(ctx, tx, key, commentID, now)
	})
}

// writeOutcomeUnknown says whether err, the failure of a write to GitHub, leaves its outcome unknown:
// a 5xx or a 408 answer, or no answer to a request that may have been sent. Any other answer is
// GitHub's refusal, and a refusal or a setup failure of the private-name rules sent nothing.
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
