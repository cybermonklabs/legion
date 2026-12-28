package api

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type MergeBotTeller struct{ s *server }

var _ mergebot.Teller = (*MergeBotTeller)(nil)

func NewMergeBotTeller(deps Deps) *MergeBotTeller {
	return &MergeBotTeller{s: &server{deps: deps.systemWork()}}
}

func (t *MergeBotTeller) Tell(ctx context.Context, left mergebot.StagingLeft) (bool, error) {
<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
	ctx = withHeldViewer(ctx, *model.ServerViewer)
=======
	ctx = asServer(ctx)
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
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
	left, withheld, err := s.speakableCause(ctx, tx, left)
	if err != nil {
		return false, err
	}
	body, err := mergeBotTellBody(left, mode, withheld)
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

func mergeBotForkNotice(left mergebot.StagingLeft) bool {
	return left.Reason == mergebot.LeftFromFork || left.Reason == mergebot.LeftNotReady && left.Test == string(mergebot.LeftOutFromFork)
}

// speakableCause gives left as its comment may print it, and whether the comment leaves the cause out. The comment is
// stored once for every reader of the issue. So while a project is private or a member is limited, it names another
// pull request only where a limited member who sees the issue's project alone may know it: every issue of it is of that
// project, and its words are read. A cause that waits for a layer stands without the layer's number. Any other cause is
// left out completely, with its failed tests and details, since they can also hold the rank and the files of the pull
// request that it names, and so is one that names an issue of another project. A rank inherited from such an issue stands
// without the issue and its place. A log line is raw text of a test run, so nobody knows what it names, and it always goes.
func (s *server) speakableCause(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft) (mergebot.StagingLeft, bool, error) {
	names := mergebot.NamesOthers(left.Reason)
	if !names && left.Log == "" {
		return left, false, nil
	}
	limited, err := access.RecipientAccessRequired(ctx, tx)
	if err != nil || !limited {
		return left, false, err
	}
	left.Log = ""
	if !names {
		return left, false, nil
	}
	project, _, _, err := issueProject(ctx, tx, left.IssueKey)
	if err != nil {
		return left, false, err
	}
	left.Test = mergewindow.WithoutHiddenLenders(left.Test, func(lender string) bool { return lender == project })
	readers := model.Viewer{Sees: []string{project}, Restricted: true, AnyPrivate: true}
	// A notice can be told long after its text was stored. A pull request in it can have another issue by then, while the
	// text still gives the key and the board rank of the one before.
	shown := left.Test
	if err := s.withholdRelationshipText(withHeldViewer(ctx, readers), tx, &shown); err != nil {
		return left, false, err
	}
	hidden := left.Named == nil || shown != left.Test
	if !hidden && len(left.Named) > 0 {
		others := make([]delivery.PullRequestKey, len(left.Named))
		for i, number := range left.Named {
			others[i] = delivery.PullRequestKey{Repo: left.Repo, Number: number}
		}
		uses, err := s.readPullRequestItemUses(ctx, tx, readers, others)
		if err != nil {
			return left, false, err
		}
		hidden = slices.ContainsFunc(uses, func(use delivery.PullRequestItemUse) bool {
			return !slices.Equal(use.TargetProjectKeys, []string{project})
		})
	}
	if !hidden {
		return left, false, nil
	}
	if left.Reason == mergebot.LeftNotReady && strings.HasPrefix(left.Test, string(mergebot.LeftOutWaitsForLayer)+": ") {
		left.Test = string(mergebot.LeftOutWaitsForLayer)
		return left, false, nil
	}
	return left, true, nil
}

func mergeBotTellBody(left mergebot.StagingLeft, mode string, withheld bool) (string, error) {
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
	heading, evidence := "", left.Test
	switch left.Reason {
	case mergebot.LeftConflict:
		body += "Run: none (no commit was built)\n"
		heading = "Files:\n"
	case mergebot.LeftUnknown, mergebot.LeftStalled:
		body += mergeBotTellRunLine(left)
		if left.Reason == mergebot.LeftUnknown && left.UnknownCount >= 3 {
			body += "This unit is held until a new head.\n"
		}
		if left.Reason == mergebot.LeftStalled {
			body += mergeBotTellRetryLine(left)
		}
		heading, evidence = "Cause details:\n", left.Detail
	case mergebot.LeftStaleStack:
		body += "Run: none (the worker refused the stack before a staging run started)\nThe merge bot holds this head until it changes.\n"
	case mergebot.LeftCancelledThrice:
		body += mergeBotTellRunLine(left) + mergeBotTellRetryLine(left)
		heading = "Cancelled work:\n"
	case mergebot.LeftNotReady:
		body += mergeBotTellRunLine(left)
		heading = "Not ready:\n"
	case mergebot.LeftFailedAlone:
		body += mergeBotTellRunLine(left) + "The merge bot holds these heads until a head of this unit changes.\n"
		heading = "Failed tests:\n"
	case mergebot.LeftLayerBelow:
		body += mergeBotTellRunLine(left)
		heading = "Layer below:\n"
	default:
		body += fmt.Sprintf("Run: https://github.com/%s/actions/runs/%d\n", left.Repo, left.Run)
		heading = "Failed test:\n"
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
	if withheld {
		return strings.TrimSuffix(body, "\n") + suffix, nil
	}
	body += heading
	room := contracts.DispatchBlockUnits - text.Units16(body) - text.Units16(suffix)
	logLine := ""
	if left.Reason == mergebot.LeftOwnFailure && left.Log != "" {
		logLine = "\nLog line:\n" + mergeBotTellEvidence([]string{left.Log}, room/2)
		room -= text.Units16(logLine)
	}
	return body + mergeBotTellEvidence(strings.Split(evidence, ", "), room) + logLine + suffix, nil
}

func mergeBotTellRunLine(left mergebot.StagingLeft) string {
	if left.Run > 0 {
		return fmt.Sprintf("Run: https://github.com/%s/actions/runs/%d\n", left.Repo, left.Run)
	}
	return "Run: none (no staging run was selected)\n"
}

func mergeBotTellRetryLine(left mergebot.StagingLeft) string {
	if left.RetryAfter.IsZero() {
		return ""
	}
	return fmt.Sprintf("The merge bot may test these exact heads again at %s.\n", left.RetryAfter.UTC().Format(time.RFC3339))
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
