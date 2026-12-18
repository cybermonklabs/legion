package api

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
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
	defer func() { _ = tx.Rollback(ctx) }()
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
		payload, ok := created.Payload.(model.CommentEventPayload)
		if !ok {
			return fmt.Errorf("queued issue comment carries a %T payload, not a comment", created.Payload)
		}
		commentID = payload.ID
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

var _ mergebot.ForeignTeller = (*MergeBotTeller)(nil)

// TellForeignDequeue writes on the issue of a pull request whose queue entry the bot removed why it
// did, once for each removal; the claim and the comment commit together, so a failed comment leaves
// the removal untold for the next step. An entry with no issue is claimed with no comment.
func (t *MergeBotTeller) TellForeignDequeue(ctx context.Context, d mergebot.ForeignDequeue) (bool, error) {
	s := t.s
	tx, err := s.begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if d.IssueKey != "" {
		if err := lockPatchOwners(ctx, tx, d.IssueKey); err != nil {
			return false, err
		}
	}
	claimed, err := mergebotstore.ClaimForeignDequeueTellTx(ctx, tx, d.ID)
	if err != nil || !claimed {
		return false, err
	}
	if d.IssueKey == "" {
		err := tx.Commit(ctx)
		return err == nil, err
	}
	_, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	created, stored, err := s.queueIssueComment(ctx, tx, ledger, d.IssueKey, model.Actor{Kind: "system", ID: "merge-bot"}, mergeBotForeignTellBody(d))
	if err != nil {
		return false, err
	}
	var commentID string
	if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
		payload, ok := created.Payload.(model.CommentEventPayload)
		if !ok {
			return fmt.Errorf("queued issue comment carries a %T payload, not a comment", created.Payload)
		}
		commentID = payload.ID
		b.Queue("", `update merge_bot_foreign_dequeues set comment_id=$2 where id=$1`, d.ID, commentID)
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

func mergeBotForeignTellBody(d mergebot.ForeignDequeue) string {
	return fmt.Sprintf("#%d at %.12s was removed from GitHub's merge queue of %s by the merge bot.\n"+
		"Reason: the merge bot is the only writer of this repository's merge queue, and its journal holds no entry of this pull request at this head.\n"+
		"The merge bot enters this pull request itself once it is ready and a group that holds it passed; nothing is to be entered by hand.\n",
		d.Number, d.Head, d.Repo)
}

func mergeBotTellBody(left mergebot.StagingLeft, mode string) (string, error) {
	var reason string
	switch left.Reason {
	case mergebot.LeftOwnFailure:
		reason = "the failed test reads a file that this pull request changes"
	case mergebot.LeftCancelledThrice:
		reason = "the staging work was cancelled 3 times"
	case mergebot.LeftConflict:
		reason = "it conflicts with main and the pull requests before it in the staging"
	case mergebot.LeftUnknown:
		reason = "this unit failed when tested alone on main. The cause is unknown"
	case mergebot.LeftStalled:
		reason = "this staging did not finish within its time limit"
	case mergebot.LeftStaleStack:
		reason = "this stacked pull request does not include its current lower layer"
	case mergebot.LeftNotReady:
		reason = "it was not ready when the merge bot read it again"
	case mergebot.LeftDiscarded:
		reason = "its group ahead can no longer merge as this staging tested it. This pull request is not at fault and goes into the next group"
	default:
		return "", fmt.Errorf("unknown staging departure reason %q", left.Reason)
	}
	body := fmt.Sprintf("#%d at %.12s left merge bot staging %s on %s.\nReason: %s.\n", left.Number, left.Head, left.Staging, left.Repo, reason)
	evidence := left.Test
	switch left.Reason {
	case mergebot.LeftConflict:
		body += "Run: none (no commit was built)\n"
		if left.Detail != "" {
			body += fmt.Sprintf("A person's order put %s first; this pull request conflicts with it and rejoins once it merges main.\n", left.Detail)
		}
		body += "Files:\n"
	case mergebot.LeftUnknown, mergebot.LeftStalled:
		body += mergeBotTellRunLine(left)
		if left.Reason == mergebot.LeftUnknown && left.UnknownCount >= 3 {
			body += "This unit is held until a new head.\n"
		}
		if left.Reason == mergebot.LeftStalled {
			body += mergeBotTellRetryLine(left)
		}
		body += "Cause details:\n"
		evidence = left.Detail
	case mergebot.LeftStaleStack:
		body += "Run: none (the worker refused the stack before a staging run started)\nThe merge bot holds this head until it changes.\n"
	case mergebot.LeftDiscarded:
		// The bot wrote the reason: it names the group ahead's staging, its ending and its run.
		if left.Run > 0 {
			body += fmt.Sprintf("Run of the group ahead: https://github.com/%s/actions/runs/%d\n", left.Repo, left.Run)
		} else {
			body += "Run of the group ahead: none (it started no run)\n"
		}
		body += fmt.Sprintf("Discard: %s.\n", left.Test)
	case mergebot.LeftCancelledThrice:
		body += mergeBotTellRunLine(left) + mergeBotTellRetryLine(left) + "Cancelled work:\n"
	case mergebot.LeftNotReady:
		body += mergeBotTellRunLine(left) + "Not ready:\n"
	default:
		body += fmt.Sprintf("Run: https://github.com/%s/actions/runs/%d\nFailed test:\n", left.Repo, left.Run)
	}
	suffix := ""
	if mode == mergebot.ModeStage {
		suffix = "\nThe merge bot is in stage mode: GitHub's merge queue still lands pull requests, and this staging tested the bot."
		if left.Reason == mergebot.LeftStalled || left.Reason == mergebot.LeftStaleStack || left.Reason == mergebot.LeftDiscarded {
			suffix = "\nThe merge bot is in stage mode: GitHub's merge queue still lands pull requests."
		}
	}
	if left.Reason == mergebot.LeftStaleStack || left.Reason == mergebot.LeftDiscarded {
		return body + suffix, nil
	}
	room := contracts.DispatchBlockUnits - itemblocks.Units16(body) - itemblocks.Units16(suffix)
	return body + mergeBotTellEvidence(evidence, room) + suffix, nil
}

// mergeBotTellRunLine names the staging run a departure came from, or that none was selected.
func mergeBotTellRunLine(left mergebot.StagingLeft) string {
	if left.Run > 0 {
		return fmt.Sprintf("Run: https://github.com/%s/actions/runs/%d\n", left.Repo, left.Run)
	}
	return "Run: none (no staging run was selected)\n"
}

// mergeBotTellRetryLine says when the bot may test the same heads again, if a cooldown is known.
func mergeBotTellRetryLine(left mergebot.StagingLeft) string {
	if left.RetryAfter.IsZero() {
		return ""
	}
	return fmt.Sprintf("The merge bot may test these exact heads again at %s.\n", left.RetryAfter.UTC().Format(time.RFC3339))
}

// mergeBotTellEvidence fences the comma-joined paths, labels or work names the
// staging recorded. Its fence is longer than every retained backtick run.
// Keep only whole, single-line items, reserving room for the omission count.
func mergeBotTellEvidence(text string, limit int) string {
	var content bytes.Buffer
	units, width, kept, omitted := 0, 3, 0, 0
	markerRoom := len(fmt.Sprintf("\n... %d items omitted", len(text)+1))
	for item := range strings.SplitSeq(text, ", ") {
		if omitted > 0 {
			omitted++
			continue
		}
		start, itemUnits, itemWidth, run := content.Len(), 0, width, 0
		if kept > 0 {
			itemUnits++
		}
		if units+itemUnits+2*itemWidth+2+markerRoom > limit {
			omitted++
			continue
		}
		if kept > 0 {
			content.WriteByte('\n')
		}
		for _, r := range item {
			if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
				continue
			}
			itemUnits += utf16.RuneLen(r)
			if r == '`' {
				run++
				itemWidth = max(itemWidth, run+1)
			} else {
				run = 0
			}
			if units+itemUnits+2*itemWidth+2+markerRoom > limit {
				omitted++
				break
			}
			content.WriteRune(r)
		}
		if omitted > 0 {
			content.Truncate(start)
			continue
		}
		units += itemUnits
		width = itemWidth
		kept++
	}
	fence := strings.Repeat("`", width)
	var out strings.Builder
	out.Grow(content.Len() + 2*width + 2 + markerRoom)
	out.WriteString(fence)
	out.WriteByte('\n')
	out.Write(content.Bytes())
	out.WriteByte('\n')
	out.WriteString(fence)
	if omitted > 0 {
		fmt.Fprintf(&out, "\n... %d items omitted", omitted)
	}
	return out.String()
}
