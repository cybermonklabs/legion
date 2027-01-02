package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MergeBotPullRequestComments reads and writes the comments of a pull request on GitHub, for the
// merge bot's tell of a departure whose pull request has no Dispatch issue. ListPullRequestComments
// answers the comments of the pull request number in repo (owner/name) that the merge bot wrote,
// and CreatePullRequestComment posts body as a new comment there and answers the comment GitHub
// stored. The tell takes a listed comment that holds its marker as its own, so a list that holds a
// comment of anyone else lets that person stop the tell.
type MergeBotPullRequestComments interface {
	ListPullRequestComments(ctx context.Context, repo string, number int) ([]githubapp.IssueComment, error)
	CreatePullRequestComment(ctx context.Context, repo string, number int, body string) (githubapp.IssueComment, error)
}

var errNoPullRequestComments = errors.New("the merge bot's teller has no way to comment on a pull request")

// WithPullRequestComments is t telling a departure whose pull request has no Dispatch issue with a
// comment on the pull request through comments. A teller without it answers such a departure with
// an error and leaves it untold, so that the bot tells it again once a teller can comment.
func (t *MergeBotTeller) WithPullRequestComments(comments MergeBotPullRequestComments) *MergeBotTeller {
	t.comments = comments
	return t
}

// MergeBotTellMarker is the hidden line that ends the comment which tells left on its pull request.
// It names the staging, the pull request and the head, so that a tell which cannot know whether
// GitHub stored its comment finds the comment before it posts another one.
func MergeBotTellMarker(left mergebot.StagingLeft) string {
	return fmt.Sprintf("<!-- merge-bot-tell %s #%d %s -->", left.Staging, left.Number, left.Head)
}

const mergeBotTellPullRequestLimit = time.Minute

func (t *MergeBotTeller) tellPullRequest(ctx context.Context, left mergebot.StagingLeft) (bool, error) {
	pool, err := t.s.ReadyPool()
	if err != nil {
		return false, err
	}
	subject := fmt.Sprintf("%s#%d", left.Repo, left.Number)
	var told bool
	err = pool.InBackground(ctx, store.BackgroundStep{
		Name: "merge-bot-tell", Subject: subject, Hold: mergeBotTellPullRequestLimit + 10*time.Second,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			return mergebotstore.LockTellTx(ctx, tx, left, mergeBotForkNotice(left))
		},
		Work: func(ctx context.Context, tx pgx.Tx) error {
			told = false
			if err := store.AllowIdle(ctx, tx, mergeBotTellPullRequestLimit); err != nil {
				return err
			}
			var recorded bool
			if err := tx.QueryRow(ctx, `select exists(select from merge_bot_tells where repo=$1 and number=$2 and head=$3 and staging=$4)`,
				left.Repo, left.Number, left.Head, left.Staging).Scan(&recorded); err != nil || recorded {
				return err
			}
			if mergeBotForkNotice(left) {
				forkTold, err := mergebotstore.ForkToldTx(ctx, tx, left)
				if err != nil {
					return err
				}
				if forkTold {
					told, err = mergebotstore.InsertTellTx(ctx, tx, left, "")
					return err
				}
			}
			var mode string
			if left.Reason != mergebot.LeftFromFork {
				var err error
				if mode, err = mergebotstore.StagingModeTx(ctx, tx, left); err != nil {
					return err
				}
			}
			shown, err := mergeBotTellShowsEvidence(ctx, tx, left)
			if err != nil {
				return err
			}
			audience := mergeBotTellNobody
			if shown {
				audience = mergeBotTellEveryone
			}
			text, err := mergeBotTellBody(left, mode, audience)
			if err != nil {
				return err
			}
			var url string
			if err := store.Within(ctx, t.s.Log(), mergeBotTellPullRequestLimit, "the comment that tells a pull request of its departure", func(ctx context.Context) error {
				var err error
				url, err = t.postPullRequestTell(ctx, left, text+"\n\n"+MergeBotTellMarker(left))
				return err
			}); err != nil {
				return fmt.Errorf("tell %s of its departure from merge bot staging %s: %w", subject, left.Staging, err)
			}
			told, err = mergebotstore.InsertTellTx(ctx, tx, left, url)
			return err
		},
	})
	if err != nil {
		return false, err
	}
	return told, nil
}

func mergeBotTellShowsEvidence(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft) (bool, error) {
	if mergeBotForkNotice(left) {
		return true, nil
	}
	members, err := mergebotstore.StagedMembersTx(ctx, tx, left)
	if err != nil || !slices.ContainsFunc(members, func(m mergebot.Member) bool { return m.Number == left.Number && m.Head == left.Head }) {
		return false, err
	}
	sight, err := readMergeBotBatchSight(ctx, tx, model.Viewer{}, left.Repo, members, []int{left.Number})
	if err != nil {
		return false, err
	}
	batchHidden := slices.ContainsFunc(members, func(m mergebot.Member) bool { return sight.hidden[m.Number] || m.Number <= 0 && sight.missesProject })
	return !sight.hidden[left.Number] && !sight.hidesDeparture(left.Reason, batchHidden), nil
}

func (t *MergeBotTeller) postPullRequestTell(ctx context.Context, left mergebot.StagingLeft, body string) (string, error) {
	if t.comments == nil {
		return "", errNoPullRequestComments
	}
	marker := MergeBotTellMarker(left)
	comments, err := t.comments.ListPullRequestComments(ctx, left.Repo, left.Number)
	if err != nil {
		return "", fmt.Errorf("read the comments of the pull request: %w", err)
	}
	for _, comment := range comments {
		if strings.Contains(comment.Body, marker) {
			return mergeBotTellCommentURL(comment)
		}
	}
	comment, err := t.comments.CreatePullRequestComment(ctx, left.Repo, left.Number, body)
	if err != nil {
		return "", fmt.Errorf("comment on the pull request: %w", err)
	}
	return mergeBotTellCommentURL(comment)
}

func mergeBotTellCommentURL(comment githubapp.IssueComment) (string, error) {
	if !strings.HasPrefix(comment.HTMLURL, "https://") {
		return "", fmt.Errorf("GitHub answered the comment %d with the address %q, not an https URL", comment.ID, comment.HTMLURL)
	}
	return comment.HTMLURL, nil
}
