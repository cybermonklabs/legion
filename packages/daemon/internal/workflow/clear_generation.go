package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// ClearGeneration empties the facts one generation of issue owns (record.Store.ClearGeneration):
// a merged or closed pull request, the last generation's reading of a still-open one, and each
// role's handoff, review rounds, verdict and summary. issue is the record as tx holds it. The
// record's cache of Dispatch's approval (record.DesignApproval) outlives the clear, so a decision
// kept on the issue, or a changes request queued on it, is asked of the same approvals after the
// clear as before it.
//
// It and ClearTreeGeneration are the only callers that clear a generation: one issue's, for an
// adopted member and a re-entered child, or a whole tree's, for a re-admitted root.
func (e *Engine) ClearGeneration(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if err := e.store.ClearGeneration(ctx, tx, issue); err != nil {
		return err
	}
	if err := e.rereadLinks(ctx, tx, issue.Key); err != nil {
		return fmt.Errorf("clear the generation of %s: %w", issue.Key, err)
	}
	return nil
}

// ClearTreeGeneration empties them for every issue of tree. A root set back to todo starts a new
// generation of the whole tree, and its children carried the old one's pull request and handoffs
// into it — a child re-entered at the new generation read a handoff of the last. generation is the
// generation the root, tree, leaves (record.Store.ClearTreeGeneration).
func (e *Engine) ClearTreeGeneration(ctx context.Context, tx pgx.Tx, tree string, generation uint64) error {
	if err := e.store.ClearTreeGeneration(ctx, tx, tree, generation); err != nil {
		return err
	}
	members, err := e.store.TreeIssues(ctx, tx, tree)
	if err != nil {
		return fmt.Errorf("clear the generation of tree %s: %w", tree, err)
	}
	for _, member := range members {
		if err := e.rereadLinks(ctx, tx, member.Key); err != nil {
			return fmt.Errorf("clear the generation of tree %s: %w", tree, err)
		}
	}
	return nil
}

// rereadLinks queues, in the transaction of the clear of issue's generation (ClearGeneration,
// ClearTreeGeneration, and the start of a next change: StartNextChange), the read of each pull
// request issue links (record.PullRequestLinkRead), in its own repository, marked as the clear's
// read (record.PullRequestLinkRead.Cleared): the clear deletes the row of each linked pull request
// that merged or closed in the old run and keeps its link (dispatch://INFRA-5910 decision 23), and
// a link whose pull request the record holds no row of is a read still owed, which holds the close
// (setHolds). The read records the pull request only where GitHub shows it open, for the new run
// (pullRequestLinkRead, D3): one reopened since the clear joins the new run's set, and a merge or a
// close the clear deleted is the earlier run's and does not come back, so no leave of the new run
// opens the check of a merge of the old one. Such a read records nothing of its pull request and
// marks the link read (record.PullRequestLink.ClearedRead), so a link whose pull request merged or
// closed in an earlier run holds nothing of the next run's close. A link refused as a fork's or
// another issue's is read again by nothing, since its read records nothing (it stays refused); one
// held refused as unserved or unreadable is read again, as at each change of the issue's links.
func (e *Engine) rereadLinks(ctx context.Context, tx pgx.Tx, issue string) error {
	links, err := e.store.PullRequestLinksOf(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, link := range links {
		if link.Refused.OutOfSet() {
			continue
		}
		if err := e.enqueue(ctx, tx, issue, record.PullRequestLinkRead{Repo: link.Repo, Number: link.Number, Cleared: true}); err != nil {
			return err
		}
	}
	return nil
}
