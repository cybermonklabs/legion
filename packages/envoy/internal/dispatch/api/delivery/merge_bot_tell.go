package delivery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type MergeBotTeller struct {
	s     *apiMoveCore.Server
	pulls PullRequestComments
}

// PullRequestComments writes a comment on a pull request on GitHub, as Dispatch's App.
type PullRequestComments interface {
	RepositoryPullRequestsToken(ctx context.Context, owner, repo string) (string, time.Time, error)
	CreateIssueComment(ctx context.Context, token, owner, repo string, number int, body string) (githubapp.IssueComment, error)
}

var _ mergebot.Teller = (*MergeBotTeller)(nil)

func NewMergeBotTeller(deps core.Deps) *MergeBotTeller {
	return &MergeBotTeller{s: (&Server{Server: &core.Server{Deps: deps}}).Server}
}

// OnPullRequests makes the teller write on the pull request itself what a pull request with no
// Dispatch issue is told. Without it such a pull request is told nothing.
func (t *MergeBotTeller) OnPullRequests(pulls PullRequestComments) *MergeBotTeller {
	return &MergeBotTeller{s: t.s, pulls: pulls}
}

func (t *MergeBotTeller) Tell(ctx context.Context, left mergebot.StagingLeft) (bool, error) {
	if left.IssueKey == "" {
		return t.tellPullRequest(ctx, left)
	}
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (bool, error) {
		return t.tellUnderSchema(ctx, left)
	})
}

func (t *MergeBotTeller) tellUnderSchema(ctx context.Context, left mergebot.StagingLeft) (bool, error) {
	return t.commentOnIssue(ctx, left.IssueKey, func(ctx context.Context, tx pgx.Tx) (bool, string, error) {
		quiet := false
		var err error
		if mergeBotForkNotice(left) {
			if quiet, err = mergebotstore.ForkToldTx(ctx, tx, left); err != nil {
				return false, "", err
			}
		}
		inserted, err := mergebotstore.InsertTellTx(ctx, tx, left, "")
		if err != nil || !inserted || quiet {
			return inserted, "", err
		}
		var mode string
		if left.Reason != mergebot.LeftFromFork {
			if mode, err = mergebotstore.StagingModeTx(ctx, tx, left); err != nil {
				return false, "", err
			}
		}
		body, err := mergeBotTellBody(left, mode)
		return true, body, err
	}, func(b *store.WriteBatch, commentID string) {
		b.Queue("", `update merge_bot_tells set comment_id=$5 where repo=$1 and number=$2 and head=$3 and staging=$4`, left.Repo, left.Number, left.Head, left.Staging, commentID)
	})
}

// commentOnIssue runs record in the merge-bot-tell background step, which holds the owner lock of
// the issue: store.BackgroundStepNames names no other step for the merge bot. Where record owes a
// notice with a body, the merge bot's comment on the issue holds the body, and afterComment writes
// beside the comment.
func (t *MergeBotTeller) commentOnIssue(ctx context.Context, issueKey string, record func(context.Context, pgx.Tx) (bool, string, error), afterComment func(b *store.WriteBatch, commentID string)) (told bool, err error) {
	s := t.s
	defer s.Detached.Wait()
	pool, err := s.ReadyPool()
	if err != nil {
		return false, err
	}
	var created *model.Event
	var commentID, stored string
	err = pool.InBackground(ctx, store.BackgroundStep{
		Name: "merge-bot-tell", Subject: issueKey,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			return issuekit.LockPatchOwners(ctx, tx, issueKey)
		},
		Work: func(ctx context.Context, tx pgx.Tx) error {
			tx = docs.FenceTransactionSchema(ctx, tx)
			owed, body, err := record(ctx, tx)
			if err != nil {
				return err
			}
			if !owed {
				_ = tx.Rollback(ctx)
				return nil
			}
			told = true
			if body == "" {
				return tx.Commit(ctx)
			}
			writes := writequeue.New(tx, writequeue.Hooks{})
			created, stored, err = conversationkit.Of(s).QueueIssueComment(ctx, tx, writes, core.IssueOwner(issueKey), model.Actor{Kind: "system", ID: "merge-bot"}, body)
			if err != nil {
				return err
			}
			if err := writes.AfterWrites(func(b *store.WriteBatch) error {
				payload, ok := created.Payload.(model.CommentEventPayload)
				if !ok {
					return fmt.Errorf("queued issue comment carries a %T payload, not a comment", created.Payload)
				}
				commentID = payload.ID
				afterComment(b, commentID)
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
	return t.commentThenRecord(ctx, left.Repo, left.Number, func(ctx context.Context, tx pgx.Tx) (bool, string, error) {
		mode, told := "", false
		var err error
		if mergeBotForkNotice(left) {
			if told, err = mergebotstore.ForkToldTx(ctx, tx, left); err != nil {
				return false, "", err
			}
		}
		owed, err := mergebotstore.InsertTellTx(ctx, tx, left, "")
		if err != nil || !owed || told {
			return owed, "", err
		}
		if left.Reason != mergebot.LeftFromFork {
			if mode, err = mergebotstore.StagingModeTx(ctx, tx, left); err != nil {
				return false, "", err
			}
		}
		shown := left
		shown.Log = ""
		if shown.Detail != "" {
			shown.Detail = "Dispatch holds them with this staging"
		}
		body, err := mergeBotTellBody(shown, mode)
		return true, body, err
	})
}

const pullRequestCommentLimit = 10 * time.Second

func (t *MergeBotTeller) commentThenRecord(ctx context.Context, repo string, number int, record func(context.Context, pgx.Tx) (bool, string, error)) (bool, error) {
	owed, body, err := t.recordTell(ctx, record, pgx.Tx.Rollback)
	if err != nil || !owed {
		return false, err
	}
	if body != "" {
		sending, cancel := context.WithTimeout(ctx, pullRequestCommentLimit)
		defer cancel()
		if err := t.commentOnPullRequest(sending, repo, number, body); err != nil {
			return false, err
		}
	}
	recording, cancel := context.WithTimeout(context.WithoutCancel(ctx), pullRequestCommentLimit)
	defer cancel()
	owed, _, err = t.recordTell(recording, record, pgx.Tx.Commit)
	return owed && err == nil, err
}

func (t *MergeBotTeller) recordTell(ctx context.Context, record func(context.Context, pgx.Tx) (bool, string, error), end func(pgx.Tx, context.Context) error) (bool, string, error) {
	tx, err := t.s.Begin(ctx)
	if err != nil {
		return false, "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	owed, body, err := record(ctx, tx)
	if err != nil {
		return false, "", err
	}
	return owed, body, end(tx, ctx)
}

func (t *MergeBotTeller) commentOnPullRequest(ctx context.Context, repo string, number int, body string) error {
	owner, name, found := strings.Cut(repo, "/")
	if t.pulls == nil || !found {
		return nil
	}
	ctx = githubrate.WithCaller(ctx, mergebot.GitHubCaller)
	token, _, err := t.pulls.RepositoryPullRequestsToken(ctx, owner, name)
	if err == nil {
		_, err = t.pulls.CreateIssueComment(ctx, token, owner, name, number, body)
	}
	var status *githubapp.StatusError
	refused := errors.As(err, &status) && status.Status >= http.StatusBadRequest && status.Status != http.StatusUnauthorized && !httpoutage.Is(status.Status)
	if _, limited := githubapp.AsRateLimit(err); !limited && (refused || errors.Is(err, githubapp.ErrNoPullRequestsWrite)) {
		slog.WarnContext(ctx, "dispatch: merge bot: GitHub refused a comment on a pull request with no issue, and the bot does not send it again", "repo", repo, "number", number, "error", err)
		return nil
	}
	return err
}

// TellMerge tells the issue of n's pull request, or the pull request where it has none, that its
// merge did not give the default branch the tested change.
func (t *MergeBotTeller) TellMerge(ctx context.Context, n mergebot.MergeNotice) (bool, error) {
	if n.IssueKey == "" {
		return t.tellMergeOnPullRequest(ctx, n)
	}
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (bool, error) {
		return t.commentOnIssue(ctx, n.IssueKey, func(ctx context.Context, tx pgx.Tx) (bool, string, error) {
			owed, err := mergebotstore.TellMergeTx(ctx, tx, n)
			return owed, mergeNoticeBody(n), err
		}, func(*store.WriteBatch, string) {})
	})
}

func (t *MergeBotTeller) tellMergeOnPullRequest(ctx context.Context, n mergebot.MergeNotice) (bool, error) {
	return t.commentThenRecord(ctx, n.Repo, n.Number, func(ctx context.Context, tx pgx.Tx) (bool, string, error) {
		owed, err := mergebotstore.TellMergeTx(ctx, tx, n)
		return owed, mergeNoticeBody(n), err
	})
}

func mergeNoticeBody(n mergebot.MergeNotice) string {
	return fmt.Sprintf("#%d at %.12s merged on %s as %.12s, and that merge did not give the change that merge bot staging %s tested.\n"+
		"Tree: %s\nExpected tree: %s\n"+
		"The merge stands, and the merge bot goes on. Compare the two trees, since no test read the difference before the merge.\n",
		n.Number, n.Head, n.Repo, n.Commit, n.Staging, n.Tree, n.TestedTree)
}

func mergeBotForkNotice(left mergebot.StagingLeft) bool {
	return left.Reason == mergebot.LeftFromFork || left.Reason == mergebot.LeftNotReady && left.Test == string(mergebot.LeftOutFromFork)
}

var checkID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

func mergeBotTellBody(left mergebot.StagingLeft, mode string) (string, error) {
	if left.Reason == mergebot.LeftFromFork {
		return fmt.Sprintf("#%d at %.12s was left out of merge bot group %s on %s.\n"+
			"Reason: its head branch is in a fork, and the merge bot takes only pull requests from branches of %s.\n"+
			"Run: none (the merge bot does not stage code from a fork)\n", left.Number, left.Head, left.Staging, left.Repo, left.Repo), nil
	}
	var reason string
	unproven := left.Reason == mergebot.LeftOwnFailure && checkID.MatchString(left.Test)
	ran := left.Run > 0 || left.BuildPush > 0
	switch left.Reason {
	case mergebot.LeftOwnFailure:
		reason = "the failed test reads a file that this pull request changes"
		if unproven {
			reason = "the test of its group did not prove a check of its issue"
		}
	case mergebot.LeftCancelledThrice:
		reason = "the staging work was cancelled 3 times"
	case mergebot.LeftConflict:
		reason = "it conflicts with main and the pull requests before it in the staging"
		if ran {
			reason = "it conflicts with main, as git found just before its merge"
		}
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
		if ran {
			body += mergeBotTellRunLine(left)
		} else {
			body += "Run: none (no commit was built)\n"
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
		if ran {
			body += mergeBotTellRunLine(left)
		}
		body += "Not ready:\n"
	case mergebot.LeftFailedAlone:
		body += mergeBotTellRunLine(left) + "The merge bot holds these heads until a head of this unit changes.\nFailed tests:\n"
	case mergebot.LeftLayerBelow:
		body += mergeBotTellRunLine(left) + "Layer below:\n"
	case mergebot.LeftOwnFailure:
		if ran {
			body += mergeBotTellRunLine(left)
		}
		if unproven {
			body += "Unproven check:\n"
		} else {
			body += "Failed test:\n"
		}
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
