package api

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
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
//
// Its transaction holds, from before it begins, the issue's owner lock where the departure names an
// issue, and then the repository's staging key with the departure's row and the staging's, which
// the tell's insert runs a trigger to mark told (mergebotstore.TellHold): every staging writer of
// this build holds that key, and a writer of an earlier build that holds one of those rows is waited
// for before BEGIN, the rows then taken NOWAIT as it begins (store.Pool.RunHolding). The comment is
// the owner's write. No holder of the staging key waits for an owner, so the order adds no cycle. A
// busy legacy owner row an earlier build holds is waited for outside the transaction
// (store.RetryHeld), as the bot's context is no request's and the call tracks its transactions
// itself.
func (t *MergeBotTeller) Tell(ctx context.Context, left mergebot.StagingLeft) (bool, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	pool, err := t.s.readyPool()
	if err != nil {
		return false, err
	}
	hold := []store.HoldStep{mergebotstore.TellHold(left)}
	if left.IssueKey != "" {
		hold = append([]store.HoldStep{issueOwner(left.IssueKey).hold()}, hold...)
	}
	return store.RetryHeld(ctx, pool, func() (bool, error) {
		var told toldDeparture
		err := pool.RunHolding(ctx, pgx.TxOptions{}, hold, func(tx pgx.Tx) error {
			var err error
			told, err = t.tellIn(ctx, tx, left)
			return err
		})
		if err != nil || !told.inserted {
			return false, err
		}
		if told.comment != nil {
			t.s.publish(ctx, appendedEvents(told.comment)...)
			t.s.storeBodyDisplayTrees(ctx, told.commentID, told.body)
		}
		return true, nil
	})
}

// toldDeparture is what tellIn wrote: whether it recorded the tell, and the comment it committed
// with it, which Tell publishes once its hold has ended.
type toldDeparture struct {
	inserted  bool
	comment   *model.Event
	commentID string
	body      string
}

// tellIn writes left's tell in tx, the transaction of one attempt of Tell: its record, and where
// left names an issue its comment, which it commits with the record. A tell recorded already
// writes nothing.
func (t *MergeBotTeller) tellIn(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft) (toldDeparture, error) {
	s := t.s
	if left.IssueKey != "" {
		if err := lockPatchOwners(ctx, tx, left.IssueKey); err != nil {
			return toldDeparture{}, err
		}
	}
	inserted, err := mergebotstore.InsertTellTx(ctx, tx, left, "")
	if err != nil || !inserted || left.IssueKey == "" {
		return toldDeparture{inserted: inserted}, err
	}
	mode, err := mergebotstore.StagingModeTx(ctx, tx, left)
	if err != nil {
		return toldDeparture{}, err
	}
	body, err := mergeBotTellBody(left, mode)
	if err != nil {
		return toldDeparture{}, err
	}
	_, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	created, stored, err := s.queueIssueComment(ctx, tx, ledger, left.IssueKey, model.Actor{Kind: "system", ID: "merge-bot"}, body)
	if err != nil {
		return toldDeparture{}, err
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
		return toldDeparture{}, err
	}
	if err := ledger.Commit(ctx); err != nil {
		return toldDeparture{}, err
	}
	return toldDeparture{inserted: true, comment: created, commentID: commentID, body: stored}, nil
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
	case mergebot.LeftFailedAlone:
		reason = "its staging held only it, or only its stack's layers, and failed on failed-target evidence that is not complete, which names no other cause"
	case mergebot.LeftLayerBelow:
		reason = "the layer it stands on left this staging, and a layer cannot stay in a group without it"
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
	case mergebot.LeftCancelledThrice:
		body += mergeBotTellRunLine(left) + mergeBotTellRetryLine(left) + "Cancelled work:\n"
	case mergebot.LeftNotReady:
		body += mergeBotTellRunLine(left) + "Not ready:\n"
	case mergebot.LeftFailedAlone:
		body += mergeBotTellRunLine(left) + "The merge bot holds these heads until a head of this unit changes.\nFailed tests:\n"
	case mergebot.LeftLayerBelow:
		body += mergeBotTellRunLine(left) + "Layer below:\n"
	default:
		body += fmt.Sprintf("Run: https://github.com/%s/actions/runs/%d\nFailed test:\n", left.Repo, left.Run)
	}
	suffix := ""
	if mode == mergebot.ModeStage {
		suffix = "\nThe merge bot is in stage mode: GitHub's merge queue still lands pull requests, and this staging tested the bot."
		if left.Reason == mergebot.LeftStalled || left.Reason == mergebot.LeftStaleStack {
			suffix = "\nThe merge bot is in stage mode: GitHub's merge queue still lands pull requests."
		}
	}
	if left.Reason == mergebot.LeftStaleStack {
		return body + suffix, nil
	}
	room := contracts.DispatchBlockUnits - itemblocks.Units16(body) - itemblocks.Units16(suffix)
	logLine := ""
	if left.Reason == mergebot.LeftOwnFailure && left.Log != "" {
		// The failed build's log line is one item, whole on its line, though its text may hold ", ".
		logLine = "\nLog line:\n" + mergeBotTellEvidence([]string{left.Log}, room/2)
		room -= itemblocks.Units16(logLine)
	}
	return body + mergeBotTellEvidence(strings.Split(evidence, ", "), room) + logLine + suffix, nil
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

// mergeBotTellEvidence fences the paths, labels, work names or log line the
// staging recorded. Its fence is longer than every retained backtick run.
// Keep only whole, single-line items, reserving room for the omission count.
func mergeBotTellEvidence(items []string, limit int) string {
	var content bytes.Buffer
	units, width, kept, omitted := 0, 3, 0, 0
	markerRoom := len(fmt.Sprintf("\n... %d items omitted", len(items)))
	for _, item := range items {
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
