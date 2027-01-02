package delivery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type MergeBotTeller struct {
	s        *core.Server
	comments PullRequestComments
}

var _ mergebot.Teller = (*MergeBotTeller)(nil)

// PullRequestComments reads and writes the comments of a pull request on GitHub, and names the App
// that writes them: its numeric id and its slug.
type PullRequestComments interface {
	Comments(ctx context.Context, repo string, number int) ([]githubapp.IssueComment, error)
	Comment(ctx context.Context, repo string, number int, body string) (githubapp.IssueComment, error)
	AppIdentity(ctx context.Context) (int64, string, error)
}

func NewMergeBotTeller(deps core.Deps) *MergeBotTeller {
	return &MergeBotTeller{s: (&Server{Server: &core.Server{Deps: deps}}).Server}
}

// WithPullRequestComments makes t write the comment of a member with no issue through comments.
func (t *MergeBotTeller) WithPullRequestComments(comments PullRequestComments) *MergeBotTeller {
	t.comments = comments
	return t
}

func (t *MergeBotTeller) Tell(ctx context.Context, left mergebot.StagingLeft) (bool, error) {
	var told bool
	var err error
	if left.IssueKey == "" && left.Reason != mergebot.LeftFromFork {
		told, err = t.tellPullRequest(ctx, left)
	} else {
		told, err = docs.UnderTransactionSchema(ctx, func(ctx context.Context) (bool, error) {
			return t.tellUnderSchema(ctx, left)
		})
	}
	switch {
	case err == nil:
		return told, nil
	case gitHubRefusedTell(err):
		return false, t.recordTellRefusal(ctx, left, err)
	default:
		return told, errors.Join(err, t.recordTellFailure(ctx, left, err))
	}
}

func (t *MergeBotTeller) recordTellRefusal(ctx context.Context, left mergebot.StagingLeft, refusal error) error {
	tx, err := t.s.Begin(ctx)
	if err != nil {
		return errors.Join(refusal, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := mergebotstore.InsertTellTx(ctx, tx, left, ""); err != nil {
		return errors.Join(refusal, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return errors.Join(refusal, err)
	}
	t.s.Log().WarnContext(ctx, "dispatch: merge bot: GitHub refused the departure comment for good; the bot records the departure as told with no comment",
		"repo", left.Repo, "number", left.Number, "head", left.Head, "staging", left.Staging, "error", refusal)
	return nil
}

func (t *MergeBotTeller) recordTellFailure(ctx context.Context, left mergebot.StagingLeft, failure error) error {
	tx, err := t.s.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := mergebotstore.RecordTellFailureTx(ctx, tx, left, t.s.Clock().Now(), failure.Error()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func gitHubRefusedTell(err error) bool {
	if errors.Is(err, githubapp.ErrNoPullRequestsWrite) {
		return true
	}
	var status *githubapp.StatusError
	if !errors.As(err, &status) || status.ProxyNotForwarded || status.ProxyOutcomeUnknown {
		return false
	}
	switch status.Status {
	case http.StatusForbidden, http.StatusNotFound, http.StatusGone:
		return true
	}
	return false
}

func (t *MergeBotTeller) tellUnderSchema(ctx context.Context, left mergebot.StagingLeft) (told bool, err error) {
	s := t.s
	defer s.Detached.Wait()
	pool, err := s.ReadyPool()
	if err != nil {
		return false, err
	}
	var created *model.Event
	var commentID, stored string
	err = pool.InBackground(ctx, store.BackgroundStep{
		Name: "merge-bot-tell", Subject: left.IssueKey,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			if left.IssueKey == "" {
				return nil
			}
			return issuekit.LockPatchOwners(ctx, tx, left.IssueKey)
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			tx = docs.FenceTransactionSchema(ctx, tx)
			quiet := left.IssueKey == ""
			if !quiet && mergeBotForkNotice(left) {
				if quiet, err = mergebotstore.ForkToldTx(ctx, tx, left); err != nil {
					return err
				}
			}
			inserted, err := mergebotstore.InsertTellTx(ctx, tx, left, "")
			if err != nil {
				return err
			}
			if !inserted {
				_ = tx.Rollback(ctx)
				return nil
			}
			told = true
			if quiet {
				return tx.Commit(ctx)
			}
			var mode string
			if left.Reason != mergebot.LeftFromFork {
				if mode, err = mergebotstore.StagingModeTx(ctx, tx, left); err != nil {
					return err
				}
			}
			body, err := mergeBotTellBody(left, mode)
			if err != nil {
				return err
			}
			writes := writequeue.New(tx, writequeue.Hooks{})
			created, stored, err = conversationkit.Of(s).QueueIssueComment(ctx, tx, writes, core.IssueOwner(left.IssueKey), model.Actor{Kind: "system", ID: "merge-bot"}, body)
			if err != nil {
				return err
			}
			if err := writes.AfterWrites(func(b *store.WriteBatch) error {
				payload, ok := created.Payload.(model.CommentEventPayload)
				if !ok {
					return fmt.Errorf("queued issue comment carries a %T payload, not a comment", created.Payload)
				}
				commentID = payload.ID
				b.Queue("", `update merge_bot_tells set comment_id=$5 where repo=$1 and number=$2 and head=$3 and staging=$4`, left.Repo, left.Number, left.Head, left.Staging, commentID)
				return nil
			}); err != nil {
				return err
			}
			return writes.Commit(ctx)
		},
	})
	if err != nil {
		return false, err
	}
	if created != nil {
		s.Publish(ctx, core.AppendedEvents(created)...)
		conversationkit.Of(s).StoreBodyDisplayTrees(ctx, commentID, stored)
	}
	return told, nil
}

func (t *MergeBotTeller) tellPullRequest(ctx context.Context, left mergebot.StagingLeft) (bool, error) {
	if t.comments == nil {
		return false, errors.New("the merge bot has no GitHub writer for the comment on a pull request with no issue")
	}
	mode, err := t.stagingMode(ctx, left)
	if err != nil {
		return false, err
	}
	body, err := mergeBotTellBody(left, mode)
	if err != nil {
		return false, err
	}
	appID, slug, err := t.comments.AppIdentity(ctx)
	if err != nil {
		return false, err
	}
	comments, err := t.comments.Comments(ctx, left.Repo, left.Number)
	if err != nil {
		return false, err
	}
	first, _, _ := strings.Cut(body, "\n")
	if i := slices.IndexFunc(comments, func(c githubapp.IssueComment) bool {
		own := c.AppID == appID || c.AppID == 0 && c.UserLogin == slug+"[bot]"
		return own && strings.HasPrefix(c.Body, first+"\n")
	}); i >= 0 {
		return t.recordPullRequestComment(ctx, left, comments[i])
	}
	if claimed, err := t.claimPullRequestComment(ctx, left); err != nil || !claimed {
		return false, err
	}
	comment, err := t.comments.Comment(ctx, left.Repo, left.Number, body)
	if err != nil {
		return false, err
	}
	return t.recordPullRequestComment(ctx, left, comment)
}

func (t *MergeBotTeller) stagingMode(ctx context.Context, left mergebot.StagingLeft) (string, error) {
	tx, err := t.s.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return mergebotstore.StagingModeTx(ctx, tx, left)
}

func (t *MergeBotTeller) claimPullRequestComment(ctx context.Context, left mergebot.StagingLeft) (bool, error) {
	tx, err := t.s.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	claimed, retryAt, err := mergebotstore.ClaimTellPostTx(ctx, tx, left, t.s.Clock().Now(), mergewindow.CheckCreateSettledAfter)
	if err != nil || !claimed {
		if !retryAt.IsZero() {
			t.s.Log().InfoContext(ctx, "dispatch: merge bot: waiting for the departure comment of an earlier write to appear on GitHub",
				"repo", left.Repo, "number", left.Number, "head", left.Head, "staging", left.Staging, "retry_at", retryAt)
		}
		return false, err
	}
	err = tx.Commit(ctx)
	return err == nil, err
}

func (t *MergeBotTeller) recordPullRequestComment(ctx context.Context, left mergebot.StagingLeft, comment githubapp.IssueComment) (bool, error) {
	tx, err := t.s.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	recorded, err := mergebotstore.RecordTellPostTx(ctx, tx, left, "github:"+strconv.FormatInt(comment.ID, 10))
	if err != nil || !recorded {
		return false, err
	}
	err = tx.Commit(ctx)
	return err == nil, err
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
		reason = "this unit failed, and no run proved its cause. It runs once more alone on main: it merges if that run passes, and leaves if it fails"
	case mergebot.LeftStalled:
		reason = "this staging ended without a result that lets it merge"
	case mergebot.LeftStaleStack:
		reason = "this stacked pull request does not include its current lower layer"
	case mergebot.LeftNotReady:
		reason = "it was not ready when the merge bot read it again"
	case mergebot.LeftFailedAlone:
		reason = "its staging held only it, or only its stack's layers, and its failure names no other cause"
	case mergebot.LeftLayerBelow:
		reason = "the layer it stands on left this staging, and a layer cannot stay in a group without it"
	case mergebot.LeftCheckNotProven:
		reason = "the staging run did not prove a check that this pull request's issue lists: the check did not run, or it did not pass"
	case mergebot.LeftRefused:
		reason = "GitHub refused or failed the merge of its stack"
	default:
		return "", fmt.Errorf("unknown staging departure reason %q", left.Reason)
	}
	firstLine := "left merge bot staging"
	if left.Reason == mergebot.LeftUnknown {
		firstLine = "stays with the merge bot after staging"
	}
	body := fmt.Sprintf("#%d at %.12s %s %s on %s.\nReason: %s.\n", left.Number, left.Head, firstLine, left.Staging, left.Repo, reason)
	evidence := left.Test
	switch left.Reason {
	case mergebot.LeftConflict:
		if left.Run > 0 || left.BuildPush > 0 {
			body += mergeBotTellRunLine(left)
		} else {
			body += "Run: none (no commit was built)\n"
		}
		body += "Files:\n"
	case mergebot.LeftUnknown, mergebot.LeftStalled:
		body += mergeBotTellRunLine(left)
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
	case mergebot.LeftCheckNotProven:
		if left.Run > 0 || left.BuildPush > 0 {
			body += mergeBotTellRunLine(left)
		}
		body += "The merge bot holds this head until it changes.\nCheck:\n"
	case mergebot.LeftRefused:
		if left.Run > 0 || left.BuildPush > 0 {
			body += mergeBotTellRunLine(left)
		}
		body += "GitHub's reason:\n"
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
