package delivery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	s     *core.Server
	pulls PullRequestComments
	app   *appIdentity
}

// PullRequestComments reads and writes the comments on a pull request on GitHub, as Dispatch's App.
type PullRequestComments interface {
	RepositoryPullRequestsToken(ctx context.Context, owner, repo string) (string, time.Time, error)
	ListIssueCommentsSince(ctx context.Context, token, owner, repo string, number int, since time.Time) ([]githubapp.IssueComment, error)
	CreateIssueComment(ctx context.Context, token, owner, repo string, number int, body string) (githubapp.IssueComment, error)
	AppIdentity(ctx context.Context) (int64, string, error)
}

// appIdentity is the App's id and slug, kept once GitHub gave them: the teller knows its own
// comments by them.
type appIdentity struct {
	mu   sync.Mutex
	read bool
	id   int64
	slug string
}

func (a *appIdentity) of(ctx context.Context, pulls PullRequestComments) (int64, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.read {
		id, slug, err := pulls.AppIdentity(ctx)
		if err != nil {
			return 0, "", err
		}
		a.read, a.id, a.slug = true, id, slug
	}
	return a.id, a.slug, nil
}

var _ mergebot.Teller = (*MergeBotTeller)(nil)

func NewMergeBotTeller(deps core.Deps) *MergeBotTeller {
	return &MergeBotTeller{s: (&Server{Server: &core.Server{Deps: deps}}).Server}
}

// OnPullRequests makes the teller write on the pull request itself what a pull request with no
// Dispatch issue is told where the group that it left lands (land or drain mode). Without it such a
// pull request is told nothing. In stage mode the merge bot merges nothing and writes no comment on
// a pull request: such a notice is told with no GitHub call.
func (t *MergeBotTeller) OnPullRequests(pulls PullRequestComments) *MergeBotTeller {
	return &MergeBotTeller{s: t.s, pulls: pulls, app: &appIdentity{}}
}

// Tell tells the issue of left's pull request why the pull request left, or the pull request itself
// where it has no issue (OnPullRequests): in stage mode such a notice is told with no GitHub call.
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
			if mode, err = mergebotstore.DepartureModeTx(ctx, tx, left); err != nil {
				return false, "", err
			}
		}
		cause, err := layerCause(ctx, tx, left)
		if err != nil {
			return false, "", err
		}
		body, err := mergeBotTellCausedBody(left, mode, cause)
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

// layerCause is the departure below left, a stack layer that left because the layer below it left,
// that made the lowest of those layers leave, and nil for any other departure.
func layerCause(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft) (*mergebot.StagingLeft, error) {
	if left.Reason != mergebot.LeftLayerBelow {
		return nil, nil
	}
	cause, found, err := mergebotstore.LayerCauseTx(ctx, tx, left)
	if err != nil || !found {
		return nil, err
	}
	return &cause, nil
}

// pullRequestNotice is what a notice owes a pull request with no issue: the comment's body, the
// marker that ends the comment, and the earliest time that the comment can have been written at.
type pullRequestNotice struct {
	body, marker string
	since        time.Time
}

// pullRequestNoticeMarker ends each comment of a notice on a pull request, so that a later try finds a
// comment whose answer GitHub lost.
func pullRequestNoticeMarker(kind, key string) string {
	return "<!-- dispatch-merge-bot-" + kind + ": " + key + " -->"
}

func (t *MergeBotTeller) tellPullRequest(ctx context.Context, left mergebot.StagingLeft) (bool, error) {
	return t.commentThenRecord(ctx, left.Repo, left.Number, func(ctx context.Context, tx pgx.Tx, refused string) (bool, pullRequestNotice, error) {
		if refused != "" {
			owed, err := mergebotstore.RefuseTellTx(ctx, tx, left, refused)
			return owed, pullRequestNotice{}, err
		}
		told := false
		var err error
		if mergeBotForkNotice(left) {
			if told, err = mergebotstore.ForkToldTx(ctx, tx, left); err != nil {
				return false, pullRequestNotice{}, err
			}
		}
		owed, err := mergebotstore.InsertTellTx(ctx, tx, left, "")
		if err != nil || !owed || told {
			return owed, pullRequestNotice{}, err
		}
		mode, err := mergebotstore.DepartureModeTx(ctx, tx, left)
		if err != nil {
			return false, pullRequestNotice{}, err
		}
		if mode != mergebot.ModeLand && mode != mergebot.ModeDrain {
			// In stage mode the merge bot merges nothing and only tests the pull request: the notice
			// is told with no comment on GitHub, as before the bot could land.
			return true, pullRequestNotice{}, nil
		}
		cause, err := layerCause(ctx, tx, left)
		if err != nil {
			return false, pullRequestNotice{}, err
		}
		shown := left
		shown.Log = ""
		if shown.Detail != "" {
			shown.Detail = "Dispatch holds them with this staging"
		}
		if cause != nil && cause.Reason == mergebot.LeftCheckNotProven {
			// The check is one of the lower layer's issue, which can be private, and the pull request
			// can be public.
			cause.Test = "Dispatch holds it with this staging"
		}
		body, err := mergeBotTellCausedBody(shown, mode, cause)
		if err != nil {
			return false, pullRequestNotice{}, err
		}
		started, err := mergebotstore.StagingStartedTx(ctx, tx, left.Repo, left.Staging)
		return true, pullRequestNotice{body: body, marker: pullRequestNoticeMarker("left", left.Staging.String()+" "+left.Head), since: started}, err
	})
}

const (
	pullRequestCommentLimit = 10 * time.Second
	// pullRequestCommentSlack reads the comments of a pull request from this long before the staging
	// started, since GitHub's clock and the database's can differ.
	pullRequestCommentSlack = time.Minute
)

// commentThenRecord runs record in a transaction that it rolls back, comments on the pull request where
// record owes a notice with a body, and then runs record again in a transaction that it commits. The
// second run gets the words of a refusal where the comment can never be sent; the notice is then
// owed no more, and not told.
func (t *MergeBotTeller) commentThenRecord(ctx context.Context, repo string, number int, record func(context.Context, pgx.Tx, string) (bool, pullRequestNotice, error)) (bool, error) {
	owed, notice, err := t.recordTell(ctx, record, "", pgx.Tx.Rollback)
	if err != nil || !owed {
		return false, err
	}
	refused := ""
	if notice.body != "" {
		if refused, err = t.commentOnPullRequest(ctx, repo, number, notice); err != nil {
			return false, err
		}
	}
	recording, cancel := context.WithTimeout(context.WithoutCancel(ctx), pullRequestCommentLimit)
	defer cancel()
	owed, _, err = t.recordTell(recording, record, refused, pgx.Tx.Commit)
	return owed && refused == "" && err == nil, err
}

func (t *MergeBotTeller) recordTell(ctx context.Context, record func(context.Context, pgx.Tx, string) (bool, pullRequestNotice, error), refused string, end func(pgx.Tx, context.Context) error) (bool, pullRequestNotice, error) {
	tx, err := t.s.Begin(ctx)
	if err != nil {
		return false, pullRequestNotice{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	owed, notice, err := record(ctx, tx, refused)
	if err != nil {
		return false, pullRequestNotice{}, err
	}
	return owed, notice, end(tx, ctx)
}

// commentOnPullRequest writes notice on the pull request, unless the App's comment that ends with the
// notice's marker is there already: GitHub can take a comment and lose its answer. It returns the
// words of a refusal that each further try would get again, and an error where a further try can
// succeed.
func (t *MergeBotTeller) commentOnPullRequest(ctx context.Context, repo string, number int, notice pullRequestNotice) (string, error) {
	owner, name, found := strings.Cut(repo, "/")
	var refused string
	switch {
	case t.pulls == nil:
		refused = "the merge bot has no GitHub client to comment with"
	case !found:
		refused = fmt.Sprintf("the repository name %q names no owner", repo)
	default:
		err := t.commentOnce(ctx, owner, name, number, notice)
		if err == nil || !commentRefusedForGood(err) {
			return "", err
		}
		refused = "GitHub refused the comment: " + err.Error()
	}
	slog.WarnContext(ctx, "dispatch: merge bot: a comment on a pull request with no issue cannot be sent, and the bot does not try it again", "repo", repo, "number", number, "refused", refused)
	return refused, nil
}

// commentOnce writes notice on the pull request where the App's comment with its marker is not there.
func (t *MergeBotTeller) commentOnce(ctx context.Context, owner, name string, number int, notice pullRequestNotice) error {
	ctx = githubrate.WithCaller(ctx, mergebot.GitHubCaller)
	reading, cancel := context.WithTimeout(ctx, pullRequestCommentLimit)
	defer cancel()
	token, _, err := t.pulls.RepositoryPullRequestsToken(reading, owner, name)
	if err != nil {
		return err
	}
	id, slug, err := t.app.of(reading, t.pulls)
	if err != nil {
		return err
	}
	comments, err := t.pulls.ListIssueCommentsSince(reading, token, owner, name, number, notice.since.Add(-pullRequestCommentSlack))
	if err != nil {
		return err
	}
	for _, c := range comments {
		own := c.AppID == id || c.AppID == 0 && c.UserLogin == slug+"[bot]"
		if own && strings.HasSuffix(strings.TrimSpace(c.Body), notice.marker) {
			return nil
		}
	}
	sending, cancelSend := context.WithTimeout(ctx, pullRequestCommentLimit)
	defer cancelSend()
	_, err = t.pulls.CreateIssueComment(sending, token, owner, name, number, notice.body+"\n\n"+notice.marker)
	return err
}

// commentRefusedForGood reports whether GitHub refused a comment, or the read before it, in a way
// that each further try gets again: a status from 400 on that is neither 401 nor an outage, and no
// rate limit, or an installation that may not write pull requests.
func commentRefusedForGood(err error) bool {
	if _, limited := githubapp.AsRateLimit(err); limited {
		return false
	}
	var status *githubapp.StatusError
	refused := errors.As(err, &status) && status.Status >= http.StatusBadRequest && status.Status != http.StatusUnauthorized && !httpoutage.Is(status.Status)
	return refused || errors.Is(err, githubapp.ErrNoPullRequestsWrite)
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
	return t.commentThenRecord(ctx, n.Repo, n.Number, func(ctx context.Context, tx pgx.Tx, refused string) (bool, pullRequestNotice, error) {
		if refused != "" {
			owed, err := mergebotstore.RefuseMergeNoticeTx(ctx, tx, n, refused)
			return owed, pullRequestNotice{}, err
		}
		owed, err := mergebotstore.TellMergeTx(ctx, tx, n)
		if err != nil || !owed {
			return owed, pullRequestNotice{}, err
		}
		started, err := mergebotstore.StagingStartedTx(ctx, tx, n.Repo, n.Staging)
		return true, pullRequestNotice{body: mergeNoticeBody(n), marker: pullRequestNoticeMarker("merge", fmt.Sprintf("%d %d", n.Merge, n.Number)), since: started}, err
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

// mergeBotTellCausedBody words left's notice. cause is the departure that made the lowest layer of
// left's stack leave, where left is a layer that left with it, and nil for any other departure.
func mergeBotTellCausedBody(left mergebot.StagingLeft, mode string, cause *mergebot.StagingLeft) (string, error) {
	if left.Reason == mergebot.LeftFromFork {
		return fmt.Sprintf("#%d at %.12s was left out of merge bot group %s on %s.\n"+
			"Reason: its head branch is in a fork, and the merge bot takes only pull requests from branches of %s.\n"+
			"Run: none (the merge bot does not stage code from a fork)\n", left.Number, left.Head, left.Staging, left.Repo, left.Repo), nil
	}
	var reason string
	ran := left.Run > 0 || left.BuildPush > 0
	switch left.Reason {
	case mergebot.LeftOwnFailure:
		reason = "the failed test reads a file that this pull request changes"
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
	case mergebot.LeftCheckNotProven:
		reason = "the staging run did not prove a check that this pull request's issue lists: the check did not run, or it did not pass"
	case mergebot.LeftRefused:
		reason = "GitHub failed the merge of its stack"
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
	case mergebot.LeftCheckNotProven:
		if left.Run > 0 || left.BuildPush > 0 {
			body += mergeBotTellRunLine(left)
		}
		body += "The merge bot holds this head until it changes.\nCheck:\n"
	case mergebot.LeftRefused:
		if ran {
			body += mergeBotTellRunLine(left)
		}
		body += "GitHub's reason:\n"
	case mergebot.LeftOwnFailure:
		if ran {
			body += mergeBotTellRunLine(left)
		}
		body += "Failed test:\n"
	}
	suffix := ""
	if mode == mergebot.ModeStage {
		suffix = "\nThe merge bot is in stage mode: it merges nothing, and this staging tested the bot."
		if left.Reason == mergebot.LeftStalled || left.Reason == mergebot.LeftStaleStack {
			suffix = "\nThe merge bot is in stage mode: it merges nothing."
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
	if heading := mergeBotTellCauseHeading(cause); left.Reason == mergebot.LeftLayerBelow && heading != "" {
		logLine = "\n" + heading + mergeBotTellEvidence(mergeBotTellItems(cause.Reason, cause.Test), room/2)
		room -= text.Units16(logLine)
	}
	return body + mergeBotTellEvidence(mergeBotTellItems(left.Reason, evidence), room) + logLine + suffix, nil
}

func mergeBotTellItems(reason, evidence string) []string {
	if reason == mergebot.LeftRefused {
		return []string{evidence}
	}
	return strings.Split(evidence, ", ")
}

// mergeBotTellCauseHeading heads the evidence of cause, the departure below a stack layer that made
// the lowest layer leave: its failed test, its unproven check, its failed tests or GitHub's reason,
// and "" where cause names none.
func mergeBotTellCauseHeading(cause *mergebot.StagingLeft) string {
	if cause == nil || cause.Test == "" {
		return ""
	}
	switch {
	case cause.Reason == mergebot.LeftCheckNotProven:
		return fmt.Sprintf("Unproven check of #%d:\n", cause.Number)
	case cause.Reason == mergebot.LeftOwnFailure:
		return fmt.Sprintf("Failed test of #%d:\n", cause.Number)
	case cause.Reason == mergebot.LeftFailedAlone:
		return fmt.Sprintf("Failed tests of #%d:\n", cause.Number)
	case cause.Reason == mergebot.LeftRefused:
		return fmt.Sprintf("GitHub's reason for #%d:\n", cause.Number)
	}
	return ""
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
