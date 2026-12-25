package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/classify"
	legionclock "github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) followHead(ctx context.Context, github githubrest.Client, pr record.PullRequest, pull githubPullRequest) (record.PullRequest, error) {
	current, follow, err := w.prepareReadHead(ctx, github, pr, pull)
	if err != nil || follow == nil {
		return current, err
	}
	return follow(ctx)
}

func (w *workflowRuntime) prepareReadHead(ctx context.Context, github githubrest.Client, pr record.PullRequest, pull githubPullRequest) (record.PullRequest, func(context.Context) (record.PullRequest, error), error) {
	head := storetext.Text(pull.Head.SHA)
	if pull.State != "open" || head == "" || head == pr.HeadSHA {
		return pr, nil, nil
	}
	current, err := w.openRecord(ctx, pr)
	if err != nil || current.HeadSHA == head {
		return current, nil, err
	}
	if current.HeadSHA != pr.HeadSHA && !pull.UpdatedAt.After(current.HeadUpdatedAt) {
		return current, nil, nil
	}
	pr = current
	pushes, err := w.headPushes(ctx, github, pr, head, pull.baseRepository())
	if err != nil {
		return pr, nil, err
	}
	return pr, func(ctx context.Context) (record.PullRequest, error) {
		w.log.Warn("workflow: GitHub shows a pull request at a head the daemon has not recorded; applying the synchronize its webhook would",
			"repo", pr.Repo, "pullRequest", pr.Number, "issue", pr.Issue, "recorded", pr.HeadSHA, "head", head, "updated_at", pull.UpdatedAt, "pushes", len(pushes))
		for _, push := range pushes {
			if _, err := intake.ApplyFact(ctx, w.pool, "github", push.eventID, push.fact, w.handlers...); err != nil {
				return pr, fmt.Errorf("apply the push to %s: %w", push.fact.After, err)
			}
		}
		return w.applyReadHead(ctx, pr, head, pull.Body, pull.UpdatedAt)
	}, nil
}

func (w *workflowRuntime) applyReadHead(ctx context.Context, pr record.PullRequest, head, body string, updatedAt time.Time) (record.PullRequest, error) {
	eventID := fmt.Sprintf("head-read:%s:%s:%s#%d:%d", w.dispatchProject, w.bootID, pr.Repo, pr.Number, time.Now().UnixNano())
	fact := intake.PullRequestSynchronized{Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, HeadSHA: head, Body: body, UpdatedAt: updatedAt,
		ReadHeadSHA: pr.HeadSHA, ReadHeadUpdatedAt: pr.HeadUpdatedAt}
	if _, err := intake.ApplyFact(ctx, w.pool, "github", eventID, fact, w.handlers...); err != nil {
		return pr, fmt.Errorf("apply the synchronize to %s: %w", head, err)
	}
	return w.openRecord(ctx, pr)
}

const headRecheckDelay = 30 * time.Second

type headRecheck struct {
	clock time.Time
	due   time.Time
	timer legionclock.Timer
}

func (w *workflowRuntime) queueHeadRecheck(read pullRead, clock time.Time) {
	if w.mergeStates == nil || read.number == 0 {
		return
	}
	w.mergeStateMu.Lock()
	if old := w.headRechecks[read]; old != nil {
		if !clock.After(old.clock) {
			w.mergeStateMu.Unlock()
			return
		}
		if old.timer != nil {
			old.timer.Stop()
		}
	}
	if w.headRechecks == nil {
		w.headRechecks = make(map[pullRead]*headRecheck)
	}
	w.headRechecks[read] = &headRecheck{clock: clock, due: w.ladderClock().Now().Add(headRecheckDelay)}
	w.mergeStateMu.Unlock()
	w.mergeStates.add(read)
}

func (w *workflowRuntime) armHeadRecheckLocked(ctx context.Context, read pullRead) {
	pending := w.headRechecks[read]
	if pending == nil || pending.timer != nil {
		return
	}
	clock := w.ladderClock()
	pending.timer = clock.AfterFunc(pending.due.Sub(clock.Now()), func() {
		w.mergeStateMu.Lock()
		current := w.headRechecks[read] == pending
		w.mergeStateMu.Unlock()
		if current && ctx.Err() == nil {
			err := w.recheckHead(pg.Worker(ctx, pg.ClassOutbox), read, pending.clock)
			if err != nil && ctx.Err() == nil {
				w.log.Warn("recheck an ambiguous pull request head", "repo", read.repo, "pullRequest", read.number, "error", err)
			}
		}
		w.mergeStateMu.Lock()
		if w.headRechecks[read] == pending {
			delete(w.headRechecks, read)
		}
		w.mergeStateMu.Unlock()
	})
}

func (w *workflowRuntime) stopHeadRechecks() {
	w.mergeStateMu.Lock()
	defer w.mergeStateMu.Unlock()
	for _, pending := range w.headRechecks {
		if pending.timer != nil {
			pending.timer.Stop()
		}
	}
	clear(w.headRechecks)
}

func (w *workflowRuntime) recheckHead(ctx context.Context, read pullRead, clock time.Time) error {
	pr, err := w.pullRequestRow(ctx, read)
	if err != nil || pr == nil || pr.State != record.PullRequestOpen || !pr.HeadUpdatedAt.Equal(clock) {
		return err
	}
	ctx = githubrate.WithCaller(ctx, callerMergeStateReads)
	bounded, cancel := context.WithTimeout(ctx, issueRead)
	_, pull, err := w.readPullRequestWithETags(bounded, *pr, nil)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			w.queueMergeState(read)
		}
		return err
	}
	head := storetext.Text(pull.Head.SHA)
	if pull.State != "open" || head == "" || head == pr.HeadSHA || classify.LateLifecycle(pull.UpdatedAt, pr.HeadUpdatedAt) {
		return nil
	}
	_, err = w.applyReadHead(ctx, *pr, head, pull.Body, pull.UpdatedAt)
	return err
}

func (w *workflowRuntime) openRecord(ctx context.Context, pr record.PullRequest) (record.PullRequest, error) {
	var current *record.PullRequest
	options, joining := pg.CommitOptions(ctx)
	if !joining {
		options.AccessMode = pgx.ReadOnly
	}
	if err := store.TransactWith(ctx, w.pool, options, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		current, err = w.records.PullRequestRowByNumber(ctx, tx, pr.Repo, pr.Number)
		return err
	}); err != nil {
		return pr, fmt.Errorf("read the pull request record of %s#%d: %w", pr.Repo, pr.Number, err)
	}
	if current == nil || current.State != record.PullRequestOpen || current.Issue != pr.Issue {
		return pr, fmt.Errorf("%s records pull request %s#%d open no longer", pr.Issue, pr.Repo, pr.Number)
	}
	return *current, nil
}

func (w *workflowRuntime) recordReadMerge(ctx context.Context, pr record.PullRequest, pull githubPullRequest, eventID string) error {
	_, err := intake.ApplyFact(ctx, w.pool, "github", eventID,
		intake.PullRequestMerged{Repo: pr.Repo, Number: pr.Number, MergeSHA: pull.MergeCommitSHA,
			HeadSHA: pull.Head.SHA, Base: pull.Base.Ref, MergedAt: pull.MergedAt}, w.handlers...)
	return err
}

func (w *workflowRuntime) confirmReportedMerge(ctx context.Context, pr record.PullRequest, head, mergeCommit string) (bool, error) {
	read, cancel := context.WithTimeout(githubrate.WithCaller(ctx, callerPullRequestReads), issueRead)
	defer cancel()
	_, pull, err := w.readPullRequest(read, pr)
	if err != nil {
		return false, err
	}
	if pull.Number != pr.Number || !pull.Merged || pull.Head.SHA != head || pull.MergeCommitSHA != mergeCommit ||
		pull.Base.Ref == "" || pull.MergedAt.IsZero() {
		return false, nil
	}
	return true, w.recordReadMerge(ctx, pr, pull, readEventID("merge-report", w.dispatchProject, pr.Repo, pr.Number, pull.MergeCommitSHA))
}

func (w *workflowRuntime) recordReadEnd(ctx context.Context, pr record.PullRequest, pull githubPullRequest, answeredAt time.Time) (bool, error) {
	switch {
	case pull.Merged:
		return true, w.recordReadMerge(ctx, pr, pull, "merged:"+w.mergeabilityEventID(pr, answeredAt))
	case pull.State == "closed":
		return true, w.recordReadClose(ctx, pr, pull, "closed:"+w.mergeabilityEventID(pr, answeredAt))
	}
	return false, nil
}

func (w *workflowRuntime) recordReadClose(ctx context.Context, pr record.PullRequest, pull githubPullRequest, eventID string) error {
	_, err := intake.ApplyFact(ctx, w.pool, "github", eventID,
		intake.PullRequestClosed{Repo: pr.Repo, Number: pr.Number, HeadSHA: pull.Head.SHA, UpdatedAt: pull.UpdatedAt, ClosedAt: pull.ClosedAt}, w.handlers...)
	return err
}

func (w *workflowRuntime) applyMergeability(ctx context.Context, github githubrest.Client, pr record.PullRequest, pull githubPullRequest, readAt time.Time, eventID string) (intake.PullRequestMergeability, error) {
	rest, restAt := pull, readAt
	pull, readAt = w.readMergeabilityAnswer(ctx, pr, pull, readAt)
	if pull.Head.SHA != rest.Head.SHA {
		w.log.Warn("github: GitHub's GraphQL answer names no answer of the head the REST read found; it is read again",
			"repo", pr.Repo, "pullRequest", pr.Number, "head", rest.Head.SHA, "answeredHead", pull.Head.SHA)
		pull, readAt = rest, restAt
		pull.RequestedReviewers, pull.RequestedTeams = nil, nil
	}
	return w.applyMergeabilityAnswer(ctx, github, pr, pull, readAt, eventID)
}

func (w *workflowRuntime) applyMergeabilityAnswer(ctx context.Context, github githubrest.Client, pr record.PullRequest, pull githubPullRequest, readAt time.Time, eventID string) (intake.PullRequestMergeability, error) {
	fact := w.prepareMergeabilityAnswer(ctx, github, pr, pull, readAt)
	_, err := intake.ApplyFact(ctx, w.pool, "github", eventID, fact, w.handlers...)
	return fact, err
}

func (w *workflowRuntime) prepareMergeabilityAnswer(ctx context.Context, github githubrest.Client, pr record.PullRequest, pull githubPullRequest, readAt time.Time) intake.PullRequestMergeability {
	base, mergeable, state := pull.Base.Ref, pull.mergeability(), pull.mergeState()
	fact := intake.PullRequestMergeability{Repo: pr.Repo, Number: pr.Number, Base: base, BaseSHA: pull.Base.SHA, HeadSHA: pull.Head.SHA,
		Mergeable: mergeable, MergeState: state, ReviewsRequested: pull.reviewsRequested(), ReadAt: readAt}
	if pull.batch != nil {
		fact.HeadChecks = pull.batch.checks
	}
	if mergeable == record.MergeabilityConflicting {
		if base == "" {
			base = pr.Base
		}
		rules := w.readBaseRules(ctx, github, pr, base)
		fact.Rules = &rules
	}
	return fact
}

func (w *workflowRuntime) readMergeabilityAnswer(ctx context.Context, pr record.PullRequest, pull githubPullRequest, readAt time.Time) (githubPullRequest, time.Time) {
	if pull.Merged || pull.batch != nil {
		return pull, readAt
	}
	whole := pull.mergeState() == record.MergeStateBlocked && pull.mergeability() == record.MergeabilityMergeable
	if pull.mergeability() == record.MergeabilityConflicting && pull.Head.SHA == pr.HeadSHA &&
		(pr.ConflictingHead == pr.HeadSHA || pr.ConflictRead != nil) {
		var err error
		whole, err = w.conflictReadsHeadChecks(ctx, pr)
		if err != nil {
			w.log.Warn("read where the issue stands before checking the conflicting head's rollup", "issue", pr.Issue, "error", err)
		}
	}
	if whole {
		return w.readWholeAnswer(ctx, pr, pull, readAt)
	}
	return pull, readAt
}

func (w *workflowRuntime) conflictReadsHeadChecks(ctx context.Context, pr record.PullRequest) (bool, error) {
	var reads bool
	err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		at, hold, reviewerRuns, line, ok, err := workflow.StandingOfPullRequest(ctx, w.records, tx, pr)
		if err != nil || !ok {
			return err
		}
		var reviewer *record.PhaseRow
		if at == phase.Reviewing || hold == nil && reviewerRuns {
			row, reviewing, err := workflow.ConflictReviewer(ctx, w.records, tx, pr)
			if err != nil {
				return err
			}
			if reviewing {
				reviewer = &row
			}
		}
		reads = classify.ConflictReadsHeadChecks(at, hold, reviewerRuns, line, reviewer, pr)
		return nil
	})
	return reads, err
}

func (w *workflowRuntime) readWholeAnswer(ctx context.Context, pr record.PullRequest, rest githubPullRequest, readAt time.Time) (githubPullRequest, time.Time) {
	unread := rest
	unread.RequestedReviewers, unread.RequestedTeams = nil, nil
	recorded, err := ghrepo.Parse("the pull request's repository", pr.Repo)
	if err != nil {
		w.log.Warn("github: could not read the head's whole answer", "repo", pr.Repo, "pullRequest", pr.Number, "error", err)
		return unread, readAt
	}
	got, err := w.queryChunk(ctx, w.repositories.serving(recorded), []int{pr.Number}, rest.Head.SHA)
	answer, answered := got.answers[pr.Number]
	switch {
	case err != nil:
		w.log.Warn("github: could not read the head's whole answer", "repo", pr.Repo, "pullRequest", pr.Number, "head", rest.Head.SHA, "error", err)
		return unread, readAt
	case !answered || (answer.Head.SHA != rest.Head.SHA && !answer.Merged):
		w.log.Warn("github: GitHub's GraphQL answer names no answer of the head the REST read found; it is read again",
			"repo", pr.Repo, "pullRequest", pr.Number, "head", rest.Head.SHA, "answeredHead", answer.Head.SHA, "unanswered", got.unanswered[pr.Number])
		return unread, readAt
	}
	return answer, got.readAt
}

func answerIncomplete(fact intake.PullRequestMergeability) bool {
	return classify.MergeAnswerIncomplete(record.PullRequest{MergeState: fact.MergeState, Mergeability: fact.Mergeable,
		ReviewsRequested: fact.ReviewsRequested, HeadChecks: fact.HeadChecks})
}

func (w *workflowRuntime) readFailed(ctx context.Context, pr record.PullRequest) {
	if err := w.recordUnreadMergeState(ctx, pr); err != nil && ctx.Err() == nil {
		w.log.Warn("github: ask the review round again after a failed merge-state read; the next failed read asks again",
			"issue", pr.Issue, "repo", pr.Repo, "pullRequest", pr.Number, "head", pr.HeadSHA, "error", err)
	}
}

func (w *workflowRuntime) recordUnreadMergeState(ctx context.Context, pr record.PullRequest) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !classify.NullMergeableStanding(pr) {
		return nil
	}
	at := time.Now().UTC()
	eventID := fmt.Sprintf("merge-state-unread:%s:%s:%s#%d:%d", w.dispatchProject, w.bootID, pr.Repo, pr.Number, at.UnixNano())
	_, err := intake.ApplyFact(ctx, w.pool, "github", eventID,
		intake.PullRequestMergeStateUnread{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA}, w.handlers...)
	return err
}

func (w *workflowRuntime) mergeabilityEventID(pr record.PullRequest, readAt time.Time) string {
	return fmt.Sprintf("mergeability:%s:%s:%s#%d:%d", w.dispatchProject, w.bootID, pr.Repo, pr.Number, readAt.UnixNano())
}

type readPush struct {
	eventID string
	fact    intake.Push
}

func (w *workflowRuntime) headPushes(ctx context.Context, github githubrest.Client, pr record.PullRequest, head, answered string) ([]readPush, error) {
	if classify.HeadPushKnown(pr, head) {
		return nil, nil
	}
	pushes, unfollowed, err := w.lostPushes(ctx, github, pr, head, answered)
	if err != nil || unfollowed == "" {
		return pushes, err
	}
	w.log.Warn("workflow: the read cannot rebuild from GitHub's activity the pushes that moved a pull request's head; it applies none of them, and the synchronize",
		"repo", pr.Repo, "pullRequest", pr.Number, "issue", pr.Issue, "branch", pr.Branch, "recorded", pr.HeadSHA, "head", head, "reason", unfollowed)
	return nil, nil
}

func (w *workflowRuntime) lostPushes(ctx context.Context, github githubrest.Client, pr record.PullRequest, head, answered string) ([]readPush, string, error) {
	read, cancel := context.WithTimeout(ctx, issueRead)
	activity, err := github.BranchActivity(read, pr.Branch)
	cancel()
	if err != nil {
		if endsRead(ctx, err) {
			return nil, "", fmt.Errorf("read the activity of %s: %w", pr.Branch, err)
		}
		return nil, fmt.Sprintf("the read of the branch's activity failed: %v", err), nil
	}
	chain, unfollowed := followActivity(storetext.Strings(activity), pr.HeadSHA, head)
	if unfollowed != "" {
		return nil, unfollowed, nil
	}
	recorded := map[[2]string]bool{}
	for _, p := range pr.Pushes {
		recorded[[2]string{p.Before, p.SHA}] = true
	}
	for _, m := range pr.Moves {
		recorded[[2]string{m.Before, m.SHA}] = true
	}
	baseRepo := ""
	if answered != "" && !w.repositories.same(answered, pr.Repo) {
		baseRepo = answered
	}
	var pushes []readPush
	for _, entry := range chain {
		if recorded[[2]string{entry.Before, entry.After}] {
			continue
		}
		pushes = append(pushes, readPush{
			eventID: w.pushReadEventID(pr, entry.Before, entry.After),
			fact:    intake.Push{Repo: pr.Repo, Branch: pr.Branch, BaseRepo: baseRepo, Before: entry.Before, After: entry.After, Pusher: entry.Actor.Login},
		})
	}
	return pushes, "", nil
}

func endsRead(ctx context.Context, err error) bool {
	var answer *githubrest.Answer
	return ctx.Err() != nil || (errors.As(err, &answer) && answer.RateLimited)
}

var pushActivity = map[string]bool{"push": true, "force_push": true, "branch_creation": true}

func followActivity(activity []githubrest.Activity, from, to string) ([]githubrest.Activity, string) {
	start := slices.IndexFunc(activity, func(entry githubrest.Activity) bool { return entry.After == to })
	if start < 0 {
		return nil, fmt.Sprintf("none of the %d newest entries of the branch's activity left it at %s", len(activity), to)
	}
	var chain []githubrest.Activity
	at := to
	for _, entry := range activity[start:] {
		switch {
		case entry.After != at:
			return nil, fmt.Sprintf("the branch's activity before it reached %s left it at %s", at, entry.After)
		case !pushActivity[entry.Type]:
			return nil, fmt.Sprintf("the branch's activity reached %s by a %s, not a push", at, entry.Type)
		}
		chain = append(chain, entry)
		if entry.Before == from {
			slices.Reverse(chain)
			return chain, ""
		}
		at = entry.Before
	}
	return nil, fmt.Sprintf("the %d newest entries of the branch's activity do not lead back from %s to the recorded head %s", len(activity), to, from)
}

func (w *workflowRuntime) pushReadEventID(pr record.PullRequest, before, after string) string {
	return readEventID("push-read", w.dispatchProject, pr.Repo, pr.Number, before+"..."+after)
}

func (w *workflowRuntime) heardSpelling(repo string) string {
	if held := w.heard.Load(); held != nil {
		for _, heard := range *held {
			if strings.EqualFold(heard.String(), repo) {
				return heard.String()
			}
		}
	}
	return repo
}

func (w *workflowRuntime) openPullRequestsOn(ctx context.Context, repo, branch string) ([]githubrest.PullRequest, error) {
	recorded, err := ghrepo.Parse("the issue's repository", repo)
	if err != nil {
		return nil, err
	}
	github, repository, err := w.servedClient(ctx, recorded)
	if err != nil {
		return nil, err
	}
	return github.OpenPullRequestsOn(ctx, repository.Owner(), branch)
}
