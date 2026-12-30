package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type MergeBotTeller struct {
	s        *server
	comments PullRequestComments
}

var _ mergebot.Teller = (*MergeBotTeller)(nil)

// PullRequestComments reads and writes the comments of a pull request on GitHub.
type PullRequestComments interface {
	Comments(ctx context.Context, repo string, number int) ([]githubapp.IssueComment, error)
	Comment(ctx context.Context, repo string, number int, body string) (githubapp.IssueComment, error)
}

func NewMergeBotTeller(deps core.Deps) *MergeBotTeller {
	t := &MergeBotTeller{s: &server{Server: &core.Server{Deps: deps}}}
	if deps.GitHub != nil {
		t.comments = appPullRequestComments{deps.GitHub}
	}
	return t
}

// WithPullRequestComments makes t write the comment of a member with no issue through comments.
func (t *MergeBotTeller) WithPullRequestComments(comments PullRequestComments) *MergeBotTeller {
	t.comments = comments
	return t
}

type appPullRequestComments struct{ c *githubapp.Client }

func (a appPullRequestComments) Comments(ctx context.Context, repo string, number int) ([]githubapp.IssueComment, error) {
	owner, name, _ := strings.Cut(repo, "/")
	token, err := a.c.RepositoryToken(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	return a.c.ListIssueCommentsSince(ctx, token, owner, name, number, time.Time{})
}

func (a appPullRequestComments) Comment(ctx context.Context, repo string, number int, body string) (githubapp.IssueComment, error) {
	owner, name, _ := strings.Cut(repo, "/")
	token, _, err := a.c.RepositoryPullRequestsToken(ctx, owner, name)
	if err != nil {
		return githubapp.IssueComment{}, err
	}
	return a.c.CreateIssueComment(ctx, token, owner, name, number, body)
}

func (t *MergeBotTeller) Tell(ctx context.Context, left mergebot.StagingLeft) (bool, error) {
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
		if left.IssueKey == "" && left.Reason != mergebot.LeftFromFork {
			if err := t.tellPullRequest(ctx, tx, left); err != nil {
				return false, err
			}
		}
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
	writes := writequeue.New(tx, writequeue.Hooks{})
	created, stored, err := s.QueueIssueComment(ctx, tx, writes, core.IssueOwner(left.IssueKey), model.Actor{Kind: "system", ID: "merge-bot"}, body)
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
		b.Queue("", `update merge_bot_tells set comment_id=$5 where repo=$1 and number=$2 and head=$3 and staging=$4`, left.Repo, left.Number, left.Head, left.Staging, commentID)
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

// tellPullRequest writes left's comment on its pull request, the place of a member with no issue,
// and records it on left's tell row. A comment that GitHub took in an earlier try, whose answer
// or row was lost, starts with the same first line; it is recorded and not written again.
func (t *MergeBotTeller) tellPullRequest(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft) error {
	if t.comments == nil {
		return errors.New("the merge bot has no GitHub writer for the comment on a pull request with no issue")
	}
	mode, err := mergebotstore.StagingModeTx(ctx, tx, left)
	if err != nil {
		return err
	}
	body, err := mergeBotTellBody(left, mode)
	if err != nil {
		return err
	}
	first, _, _ := strings.Cut(body, "\n")
	comments, err := t.comments.Comments(ctx, left.Repo, left.Number)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(comments, func(c githubapp.IssueComment) bool { return strings.HasPrefix(c.Body, first+"\n") })
	var comment githubapp.IssueComment
	if i >= 0 {
		comment = comments[i]
	} else if comment, err = t.comments.Comment(ctx, left.Repo, left.Number, body); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `update merge_bot_tells set comment_id=$5 where repo=$1 and number=$2 and head=$3 and staging=$4`,
		left.Repo, left.Number, left.Head, left.Staging, "github:"+strconv.FormatInt(comment.ID, 10))
	return err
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
		reason = "this staging did not finish within its time limit"
	case mergebot.LeftStaleStack:
		reason = "this stacked pull request does not include its current lower layer"
	case mergebot.LeftNotReady:
		reason = "it was not ready when the merge bot read it again"
	case mergebot.LeftFailedAlone:
		reason = "its staging held only it, or only its stack's layers, and failed on failed-target evidence that is not complete, which names no other cause"
	case mergebot.LeftLayerBelow:
		reason = "the layer it stands on left this staging, and a layer cannot stay in a group without it"
	case mergebot.LeftRefused:
		reason = "GitHub refused its merge"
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
	case mergebot.LeftRefused:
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
