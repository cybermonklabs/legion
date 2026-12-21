package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// closeTaskPullRequests handles explicit plan-removal cleanup and ancestry-checked sibling
// cleanup. A legacy merge-comment row with no candidate identities must do nothing.
func (r *outbox) closeTaskPullRequests(ctx context.Context, row record.OutboxRow, payload record.TaskPullRequestsClose) error {
	if payload.SiblingDone || payload.BlindSiblingClose() {
		return nil
	}
	if len(payload.SiblingHeads) != 0 {
		return r.closeSiblingPullRequests(ctx, row, payload)
	}
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if payload.Generation != issue.Generation {
		r.log.Info("outbox close of task pull requests serves an earlier generation; finished without acting", "row", row.ID, "issue", issue.Key,
			"generation", payload.Generation, "current", issue.Generation)
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err := r.branchClient(ctx, issue)
	if err != nil {
		return err
	}
	for _, number := range payload.Numbers {
		closed, err := ghbranch.ClosePullRequest(ctx, github, repo, number, payload.Comment, r.privateNameRules)
		if err != nil {
			return fmt.Errorf("close the pull request #%d of a task of %s: %w", number, issue.Key, err)
		}
		if closed {
			r.log.Info("outbox closed the pull request of a task of the issue", "row", row.ID, "issue", issue.Key, "pullRequest", number,
				"comment", payload.Comment)
		}
	}
	return nil
}

func (r *outbox) closeSiblingPullRequests(ctx context.Context, row record.OutboxRow, payload record.TaskPullRequestsClose) error {
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	var renames ghrepo.Renames
	if r.repositories != nil {
		renames = r.repositories.renames
	}
	for _, head := range payload.SiblingHeads {
		if err := r.closeSiblingHead(ctx, row, payload, head, renames); err != nil {
			return err
		}
	}
	return nil
}

func (r *outbox) closeSiblingHead(ctx context.Context, row record.OutboxRow, payload record.TaskPullRequestsClose,
	head record.CloseTaskHead, renames ghrepo.Renames) error {
	recovering := payload.ClosingHead != nil && *payload.ClosingHead == head
	if !recovering {
		payload.ClosedAt, payload.ClosedHead, payload.ConfirmedClosed = nil, "", false
	}
	var before record.SiblingCloseBaseline
	var revision int64
	var unconfirmedOpen, missing bool
	var commentFailure string
	settle := func(pull *githubrest.PullRequest) error {
		_, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("sibling-close:%d:%s:%d", row.ID, row.LeaseToken, head.Number),
			intake.SiblingCloseSettled{Issue: row.Issue, Generation: payload.Generation, RowID: row.ID,
				Lease: row.LeaseToken, Candidate: head, Before: before, Pull: pull,
				CloseRevision: revision, UnconfirmedOpen: unconfirmedOpen, Missing: missing, CommentFailure: commentFailure}, r.handlers...)
		return err
	}
	settleMissing := func() error {
		missing = true
		return settle(nil)
	}
	if !head.Complete() {
		return settle(nil)
	}
	recorded, err := ghrepo.Parse("the sibling pull request repository", head.Repo)
	if err != nil {
		return err
	}
	issue, err := r.recordedIssue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if !recovering && (issue == nil || issue.Generation != payload.Generation || issue.DefaultBranch != head.DefaultBranch) {
		return settle(nil)
	}
	if issue != nil && renames.Same(issue.Repo, head.Repo) {
		if spell, err := ghrepo.Parse("the recorded issue repository", cmp.Or(issue.GitHubRepo, issue.Repo)); err == nil && renames.Same(spell.String(), head.Repo) {
			recorded = spell
		}
	}
	repo := r.repositories.serving(recorded)
	if r.tokens == nil {
		return errors.New("sibling pull request cleanup has no GitHub App token manager")
	}
	github, err := implementClient(ctx, r.tokens, r.githubAPI, repo)
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/pulls/%d", head.Number)
	read := func(inFlight bool) (githubrest.PullRequest, error) {
		err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			if inFlight {
				at, err := record.SiblingCloseRevision(ctx, tx, row.ID)
				if err != nil {
					return err
				}
				revision = at
			}
			pr, err := ghrepo.Under(renames, head.Repo, func(repo string) (*record.PullRequest, error) {
				return r.records.PullRequestRowByNumber(ctx, tx, repo, head.Number)
			})
			before = record.SiblingCloseBaselineOf(pr)
			return err
		})
		if err != nil {
			return githubrest.PullRequest{}, err
		}
		var pull githubrest.PullRequest
		if err := github.Get(ctx, path, &pull); err != nil {
			return pull, err
		}
		if pull.Number != head.Number || !renames.Same(pull.BaseRepository(), head.Repo) ||
			pull.Head.SHA == "" || (pull.State != "open" && pull.State != "closed") {
			return pull, fmt.Errorf("GitHub did not return the state and head of %s#%d", head.Repo, head.Number)
		}
		return pull, nil
	}
	if !recovering {
		tip, err := ghbranch.Head(ctx, github, repo, head.DefaultBranch)
		if err == nil {
			var holds bool
			holds, err = ghbranch.Holds(ctx, github, repo, tip, head.Head)
			if err == nil && !holds {
				return settle(nil)
			}
		}
		if err != nil {
			r.log.Warn("outbox could not prove the sibling head before cleanup", "repo", head.Repo, "pullRequest", head.Number, "error", err)
			return settle(nil)
		}
	}
	live, err := read(recovering)
	if githubAnswered(err, http.StatusNotFound) {
		return settleMissing()
	}
	if err != nil {
		return err
	}
	if live.IsMerged() {
		return settle(&live)
	}
	if live.State == "open" {
		if recovering || live.Head.SHA != head.Head {
			unconfirmedOpen = recovering && payload.ClosedAt == nil && !payload.ConfirmedClosed
			return settle(&live)
		}
		saved, err := r.checkpointSiblingClose(ctx, row, payload.Generation, head, renames, nil, "")
		if err != nil {
			return err
		}
		if !saved {
			return settle(nil)
		}
		prior, updatedAt := before, live.UpdatedAt
		var closed githubrest.PullRequest
		writeErr := github.Patch(ctx, path, map[string]string{"state": "closed"}, &closed)
		var refusal *githubrest.Answer
		if errors.As(writeErr, &refusal) && refusal.Status >= 400 && refusal.Status < 500 && refusal.Status != http.StatusRequestTimeout {
			if refusal.Status == http.StatusNotFound {
				return settleMissing()
			}
			return errors.Join(writeErr, r.clearSiblingCloseCheckpoint(ctx, row, head))
		}
		if writeErr == nil {
			if closed.Number != head.Number || !renames.Same(closed.BaseRepository(), head.Repo) ||
				closed.State != "closed" || closed.Head.SHA == "" || closed.ClosedAt == nil || closed.ClosedAt.IsZero() {
				writeErr = fmt.Errorf("GitHub did not return the close identity of %s#%d", head.Repo, head.Number)
			} else {
				saved, err := r.checkpointSiblingClose(ctx, row, payload.Generation, head, renames, closed.ClosedAt, closed.Head.SHA)
				if err != nil || !saved {
					return err
				}
				payload.ClosedAt, payload.ClosedHead = closed.ClosedAt, closed.Head.SHA
			}
		}
		live, err = read(true)
		if githubAnswered(err, http.StatusNotFound) {
			return settleMissing()
		}
		if err != nil {
			return errors.Join(writeErr, err)
		}
		if live.IsMerged() {
			return settle(&live)
		}
		if live.State == "open" {
			// An HTTP server error can be retried only if the fresh read and the record
			// still show the same head and no close or reopen during the attempt.
			if refusal != nil && refusal.Status >= 500 && refusal.Status < 600 &&
				live.Head.SHA == head.Head && revision == 0 && before == prior &&
				!updatedAt.IsZero() && live.UpdatedAt.Equal(updatedAt) {
				return errors.Join(writeErr, r.clearSiblingCloseCheckpoint(ctx, row, head))
			}
			unconfirmedOpen = payload.ClosedAt == nil
			return settle(&live)
		}
	} else if !recovering {
		// A close before our first write is an explicit close, not sibling integration.
		return settle(&live)
	}
	if laterSiblingClose(live, payload.ClosedAt) {
		// The first close is no longer the live close. Leave this explicit close alone.
		return settle(&live)
	}
	if payload.ClosedAt == nil {
		closed := live.UpdatedAt
		if live.ClosedAt != nil {
			closed = *live.ClosedAt
		}
		if closed.IsZero() {
			return fmt.Errorf("the close of %s#%d names no GitHub clock", head.Repo, head.Number)
		}
		saved, err := r.checkpointSiblingClose(ctx, row, payload.Generation, head, renames, &closed, live.Head.SHA)
		if err != nil || !saved {
			return err
		}
		payload.ClosedAt, payload.ClosedHead = &closed, live.Head.SHA
	}
	if live.Head.SHA != head.Head || payload.ClosedHead != head.Head {
		closed := cmp.Or(live.ClosedAt, &live.UpdatedAt)
		if !payload.ClosedAt.Equal(*closed) {
			return fmt.Errorf("GitHub has not confirmed the original close of %s#%d or a later explicit close", head.Repo, head.Number)
		}
		writeErr := github.Patch(ctx, path, map[string]string{"state": "open"}, nil)
		if githubAnswered(writeErr, http.StatusNotFound) {
			return settleMissing()
		}
		reopened, err := read(true)
		if githubAnswered(err, http.StatusNotFound) {
			return settleMissing()
		}
		if err != nil {
			return errors.Join(writeErr, err)
		}
		if !reopened.IsMerged() && reopened.State != "open" && !laterSiblingClose(reopened, closed) {
			return errors.Join(writeErr, fmt.Errorf("the compensation did not reopen %s#%d", head.Repo, head.Number))
		}
		return settle(&reopened)
	}
	if !payload.ConfirmedClosed {
		saved, err := r.editSiblingCloseCheckpoint(ctx, row, head, func(current *record.TaskPullRequestsClose) {
			current.ConfirmedClosed = true
		})
		if err != nil || !saved {
			return err
		}
	}
	if err := r.trySiblingCloseComment(ctx, github, head.Number, payload.Comment); err != nil {
		commentFailure = err.Error()
	}
	return settle(&live)
}

// The note is not part of settling the pull request. Leave time for the settlement even
// when GitHub does not answer the comment. Keep the lifecycle fence across the write.
func (r *outbox) trySiblingCloseComment(ctx context.Context, github githubrest.Client, number int, comment string) error {
	budget := branchRowTimeout / 6
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline)/2)
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if r.privateNameRules != nil {
		if err := r.privateNameRules.Check(ctx, "the write", leakguard.Record{Label: "the pull request's comment", Text: comment}); err != nil {
			return err
		}
	}
	return github.Post(ctx, fmt.Sprintf("/issues/%d/comments", number), map[string]string{"body": comment}, nil)
}

func laterSiblingClose(pull githubrest.PullRequest, first *time.Time) bool {
	return first != nil && pull.State == "closed" && pull.ClosedAt != nil && pull.ClosedAt.After(*first)
}

func (r *outbox) clearSiblingCloseCheckpoint(ctx context.Context, row record.OutboxRow, head record.CloseTaskHead) error {
	_, err := r.editSiblingCloseCheckpoint(ctx, row, head, func(current *record.TaskPullRequestsClose) {
		current.ClosingHead, current.ClosedAt, current.ClosedHead = nil, nil, ""
		current.ConfirmedClosed, current.CloseRevision = false, 0
	})
	return err
}

func (r *outbox) editSiblingCloseCheckpoint(ctx context.Context, row record.OutboxRow, head record.CloseTaskHead,
	edit func(*record.TaskPullRequestsClose)) (bool, error) {
	var saved bool
	err := serializedTx(ctx, r.pool, "serialize sibling close recovery", func(ctx context.Context, tx pgx.Tx) error {
		current, held, err := record.ReadSiblingClose(ctx, tx, row.Issue, row.ID, row.LeaseToken)
		if err != nil || !held || current.ClosingHead == nil || *current.ClosingHead != head {
			return err
		}
		edit(&current)
		saved = true
		return record.WriteSiblingClose(ctx, tx, row.ID, current)
	})
	return saved, err
}

// checkpointSiblingClose serializes with facts. Before closing it requires the selected head
// in the current generation. After closing it keeps the identity of the write, even if the
// issue changed generation while GitHub answered.
func (r *outbox) checkpointSiblingClose(ctx context.Context, row record.OutboxRow, generation uint64, head record.CloseTaskHead,
	renames ghrepo.Renames, closedAt *time.Time, closedHead string) (bool, error) {
	var saved bool
	err := serializedTx(ctx, r.pool, "serialize the sibling close checkpoint", func(ctx context.Context, tx pgx.Tx) error {
		current, held, err := record.ReadSiblingClose(ctx, tx, row.Issue, row.ID, row.LeaseToken)
		if err != nil || !held || current.Generation != generation || !slices.Contains(current.SiblingHeads, head) {
			return err
		}
		if closedAt != nil {
			if current.ClosingHead == nil || *current.ClosingHead != head {
				return nil
			}
			if first := current.ClosedAt; first != nil {
				if !first.Equal(*closedAt) || current.ClosedHead != closedHead {
					return errors.New("sibling cleanup cannot replace the identity of its original close")
				}
				saved = true
				return nil
			}
			current.ClosedAt, current.ClosedHead = closedAt, closedHead
		} else {
			issue, err := r.records.Issue(ctx, tx, row.Issue)
			if err != nil || issue == nil || issue.Generation != generation || issue.DefaultBranch != head.DefaultBranch {
				return err
			}
			open, err := record.OpenOwnTaskPullRequests(ctx, r.records, tx, issue.Key)
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(open, func(pr record.PullRequest) bool { return record.CloseHeadOf(*issue, pr, renames) == head }) {
				return nil
			}
			current.ClosingHead = &head
		}
		if err := record.WriteSiblingClose(ctx, tx, row.ID, current); err != nil {
			return err
		}
		saved = true
		return nil
	})
	return saved, err
}
