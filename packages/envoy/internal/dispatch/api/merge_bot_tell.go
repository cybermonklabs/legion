package api

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MergeBotTeller leaves one system comment per pull request, staging and head.
// The comment and its deduplication record commit together in their own transaction.
type MergeBotTeller struct{ s *server }

var _ mergebot.Teller = (*MergeBotTeller)(nil)

// NewMergeBotTeller uses the same dependencies and comment write path as the API.
func NewMergeBotTeller(deps Deps) *MergeBotTeller {
	return &MergeBotTeller{s: &server{deps: deps}}
}

// Tell records a departure even when it has no issue. A failed comment leaves
// neither the record nor the comment, so the next staging step can try again.
func (t *MergeBotTeller) Tell(ctx context.Context, left mergebot.StagingLeft) (bool, error) {
	s := t.s
	tx, err := s.begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if left.IssueKey != "" {
		if err := lockPatchOwners(ctx, tx, left.IssueKey); err != nil {
			return false, err
		}
	}
	inserted, err := mergebotstore.InsertTellTx(ctx, tx, left, "")
	if err != nil || !inserted {
		return false, err
	}
	if left.IssueKey == "" {
		err := tx.Commit(ctx)
		return err == nil, err
	}
	mode, err := mergebotstore.StagingModeTx(ctx, tx, left)
	if err != nil {
		return false, err
	}
	body, err := mergeBotTellBody(left, mode)
	if err != nil {
		return false, err
	}
	_, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	created, stored, err := s.queueIssueComment(ctx, tx, ledger, left.IssueKey, model.Actor{Kind: "system", ID: "merge-bot"}, body)
	if err != nil {
		return false, err
	}
	var commentID string
	// The queued event is populated only after the comment batch has run.
	if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
		commentID = created.Payload.(model.CommentEventPayload).ID
		b.Queue("", `update merge_bot_tells set comment_id=$5 where repo=$1 and number=$2 and head=$3 and staging=$4`, left.Repo, left.Number, left.Head, left.Staging, commentID)
		return nil
	}); err != nil {
		return false, err
	}
	if err := ledger.Commit(ctx); err != nil {
		return false, err
	}
	s.publish(ctx, appendedEvents(created)...)
	s.storeBodyDisplayTrees(ctx, commentID, stored)
	return true, nil
}

func mergeBotTellBody(left mergebot.StagingLeft, mode string) (string, error) {
	var reason string
	switch left.Reason {
	case mergebot.LeftOwnFailure:
		reason = "the failed test reads a file that this pull request changes"
	case mergebot.LeftCancelledThrice:
		reason = "the work named under Failed test was cancelled 3 times"
	case mergebot.LeftConflict:
		reason = "it conflicts with main and the pull requests before it in the staging"
	default:
		return "", fmt.Errorf("unknown staging departure reason %q", left.Reason)
	}
	body := fmt.Sprintf("#%d at %.12s left merge bot staging %s on %s.\nReason: %s.\n", left.Number, left.Head, left.Staging, left.Repo, reason)
	if left.Reason == mergebot.LeftConflict {
		body += "Run: none (no commit was built)\nFiles: " + left.Test
	} else {
		body += fmt.Sprintf("Run: https://github.com/%s/actions/runs/%d\nFailed test: %s", left.Repo, left.Run, left.Test)
	}
	if mode == mergebot.ModeStage {
		body += "\nThe merge bot is in stage mode: GitHub's merge queue still lands pull requests, and this staging tested the bot."
	}
	return body, nil
}
