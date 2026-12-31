package delivery

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type MergeBotTeller struct{ s *apiMoveCore.Server }

var _ mergebot.Teller = (*MergeBotTeller)(nil)

func NewMergeBotTeller(deps core.Deps) *MergeBotTeller {
	return &MergeBotTeller{s: (&Server{Server: &core.Server{Deps: deps}}).Server}
}

func (t *MergeBotTeller) Tell(ctx context.Context, left mergebot.StagingLeft) (bool, error) {
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (bool, error) {
		return t.tellUnderSchema(ctx, left)
	})
}

func (t *MergeBotTeller) tellUnderSchema(ctx context.Context, left mergebot.StagingLeft) (bool, error) {
	s := t.s
	tx, err := s.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if left.IssueKey != "" {
		if err := core.LockPatchOwners(ctx, tx, left.IssueKey); err != nil {
			return false, err
		}
	}
	quiet := left.IssueKey == ""
	if !quiet && mergeBotForkNotice(left) {
		if quiet, err = mergebotstore.ForkToldTx(ctx, tx, left); err != nil {
			return false, err
		}
	}
	inserted, err := mergebotstore.InsertTellTx(ctx, tx, left, "")
	if err != nil || !inserted {
		return false, err
	}
	if quiet {
		err := tx.Commit(ctx)
		return err == nil, err
	}
	var mode string
	if left.Reason != mergebot.LeftFromFork {
		if mode, err = mergebotstore.StagingModeTx(ctx, tx, left); err != nil {
			return false, err
		}
	}
	body, err := mergeBotTellBody(left, mode)
	if err != nil {
		return false, err
	}
	return t.comment(ctx, tx, left.IssueKey, body, func(b *store.WriteBatch, commentID string) {
		b.Queue("", `update merge_bot_tells set comment_id=$5 where repo=$1 and number=$2 and head=$3 and staging=$4`, left.Repo, left.Number, left.Head, left.Staging, commentID)
	})
}

// TellMerge tells the issue of n's pull request that GitHub refused the bot's merge, or that the
// merge gave the default branch a tree that no staging tested.
func (t *MergeBotTeller) TellMerge(ctx context.Context, n mergebot.MergeNotice) (bool, error) {
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (bool, error) {
		tx, err := t.s.Begin(ctx)
		if err != nil {
			return false, err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if n.IssueKey != "" {
			if err := core.LockPatchOwners(ctx, tx, n.IssueKey); err != nil {
				return false, err
			}
		}
		if owed, err := mergebotstore.TellMergeTx(ctx, tx, n); err != nil || !owed {
			return false, err
		}
		if n.IssueKey == "" {
			err := tx.Commit(ctx)
			return err == nil, err
		}
		return t.comment(ctx, tx, n.IssueKey, mergeNoticeBody(n), func(*store.WriteBatch, string) {})
	})
}

func mergeNoticeBody(n mergebot.MergeNotice) string {
	if n.TestedTree != "" && n.Tree != n.TestedTree {
		return fmt.Sprintf("#%d at %.12s merged on %s as %.12s, and the default branch then held a tree that merge bot staging %s did not test.\n"+
			"Tree: %s\nTested tree: %s\n"+
			"The merge stands, and the merge bot goes on. Compare the two trees, since no test read the difference before the merge.\n",
			n.Number, n.Head, n.Repo, n.Commit, n.Staging, n.Tree, n.TestedTree)
	}
	body := fmt.Sprintf("#%d at %.12s passed merge bot staging %s on %s, but GitHub refused its merge.\n"+
		"While that landing is open, the merge bot sends the merge again after 1 minute and then every 10 minutes.\n"+
		"GitHub's answer:\n", n.Number, n.Head, n.Staging, n.Repo)
	return body + mergeBotTellEvidence([]string{n.Refused}, contracts.DispatchBlockUnits-text.Units16(body))
}

func (t *MergeBotTeller) comment(ctx context.Context, tx pgx.Tx, issueKey, body string, record func(b *store.WriteBatch, commentID string)) (bool, error) {
	s := t.s
	writes := writequeue.New(tx, writequeue.Hooks{})
	created, stored, err := s.QueueIssueComment(ctx, tx, writes, core.IssueOwner(issueKey), model.Actor{Kind: "system", ID: "merge-bot"}, body)
	if err != nil {
		return false, err
	}
	var commentID string
	if err := writes.AfterWrites(func(b *store.WriteBatch) error {
		payload, ok := created.Payload.(model.CommentEventPayload)
		if !ok {
			return fmt.Errorf("queued issue comment carries a %T payload, not a comment", created.Payload)
		}
		commentID = payload.ID
		record(b, commentID)
		return nil
	}); err != nil {
		return false, err
	}
	if err := writes.Commit(ctx); err != nil {
		return false, err
	}
	s.Publish(ctx, core.AppendedEvents(created)...)
	s.StoreBodyDisplayTrees(ctx, commentID, stored)
	return true, nil
}

func mergeBotForkNotice(left mergebot.StagingLeft) bool {
	return left.Reason == mergebot.LeftFromFork || left.Reason == mergebot.LeftNotReady && left.Test == string(mergebot.LeftOutFromFork)
}

func mergeBotTellBody(left mergebot.StagingLeft, mode string) (string, error) {
	if left.Reason == mergebot.LeftFromFork {
		return fmt.Sprintf("#%d at %.12s was left out of merge bot group %s on %s.\n"+
			"Reason: its head branch is in a fork, and the merge bot takes only pull requests from branches of %s.\n"+
			"Run: none (the merge bot does not stage code from a fork)\n", left.Number, left.Head, left.Staging, left.Repo, left.Repo), nil
	}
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
		reason = "this staging ended without a result that lets it merge"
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
		body += "Run: none (no commit was built)\nFiles:\n"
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
		if left.Run > 0 || left.BuildPush > 0 {
			body += mergeBotTellRunLine(left)
		}
		body += "Not ready:\n"
	case mergebot.LeftFailedAlone:
		body += mergeBotTellRunLine(left) + "The merge bot holds these heads until a head of this unit changes.\nFailed tests:\n"
	case mergebot.LeftLayerBelow:
		body += mergeBotTellRunLine(left) + "Layer below:\n"
	case mergebot.LeftOwnFailure:
		if left.Run > 0 || left.BuildPush > 0 {
			body += mergeBotTellRunLine(left)
		}
		body += "Failed test:\n"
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
	room := contracts.DispatchBlockUnits - text.Units16(body) - text.Units16(suffix)
	logLine := ""
	if left.Reason == mergebot.LeftOwnFailure && left.Log != "" {
		logLine = "\nLog line:\n" + mergeBotTellEvidence([]string{left.Log}, room/2)
		room -= text.Units16(logLine)
	}
	return body + mergeBotTellEvidence(strings.Split(evidence, ", "), room) + logLine + suffix, nil
}

func mergeBotTellRunLine(left mergebot.StagingLeft) string {
	if left.BuildPush > 0 {
		run := mergebot.BuildTargetRun(mergebot.Staging{ID: left.Staging}, left.BuildPush)
		return "Run: build:" + run + "\n"
	}
	if left.Run > 0 {
		return fmt.Sprintf("Run: https://github.com/%s/actions/runs/%d\n", left.Repo, left.Run)
	}
	return "Run: none (no staging run was selected)\n"
}

func mergeBotTellRetryLine(left mergebot.StagingLeft) string {
	if left.RetryAfter.IsZero() {
		return ""
	}
	return fmt.Sprintf("The merge bot may test this pull request at this head again at %s.\n", left.RetryAfter.UTC().Format(time.RFC3339))
}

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
			itemUnits += text.RuneUnits16(r)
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
