package workflow

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) putPullRequest(ctx context.Context, tx pgx.Tx, pr record.PullRequest) error {
	to, err := e.issueSpelling(ctx, tx, pr)
	if err != nil {
		return err
	}
	if to != "" {
		if err := e.store.MovePullRequest(ctx, tx, pr.Repo, pr.Number, to); err != nil {
			return err
		}
		pr.Repo = to
	}
	recorded, err := e.store.PullRequestRowByNumber(ctx, tx, pr.Repo, pr.Number)
	if err != nil {
		return err
	}
	if notice := pr.ConflictNotice; notice != nil && (notice.Head != pr.HeadSHA || (recorded != nil && recorded.HeadSHA != pr.HeadSHA)) {
		pr.ConflictNotice = nil
	}
	recording := false
	if recorded == nil {
		other, err := linkedRow(ctx, e.store, e.cfg.RepositoryRenames, tx, pr.Repo, pr.Number)
		if err != nil {
			return err
		}
		recording = other == nil
		issue, err := e.store.Issue(ctx, tx, pr.Issue)
		if err != nil {
			return err
		}
		if issue != nil && issue.SlotBinding != nil {
			ends, err := e.endsSlotBinding(ctx, tx, *issue, pr)
			if err != nil {
				return err
			}
			if ends {
				stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
				if err != nil {
					return err
				}
				if stored != nil {
					task, held := stored.TaskOfBranch(*issue, pr.Repo, pr.Branch)
					if !held {
						task, _ = stored.MergingTask()
					}
					ends = task == issue.SlotBinding.Task
				}
			}
			if ends {
				if err := e.endSlotBinding(ctx, tx, issue); err != nil {
					return err
				}
			}
		}
	}
	if err := e.store.PutPullRequest(ctx, tx, pr); err != nil {
		return err
	}
	if recording {
		if err := e.noteRecorded(ctx, tx, pr); err != nil {
			return err
		}
	}
	if recorded != nil && !pullRequestNews(*recorded, pr) {
		return nil
	}
	return e.store.MarkIssueMoved(ctx, tx, pr.Issue, e.now())
}

func (e *Engine) noteRecorded(ctx context.Context, tx pgx.Tx, pr record.PullRequest) error {
	return intake.NoteRecorded(ctx, tx, e.PullRequestNames(pr.Repo), pr.Number)
}

func (e *Engine) PullRequestNames(repo string) []string {
	return intake.PullRequestNamesOf(e.cfg.RepositoryRenames, repo)
}

func (e *Engine) Logger() *slog.Logger { return e.log }

func (e *Engine) Project() string { return e.cfg.Project }

func (e *Engine) GiveUpGoneReview(ctx context.Context, tx pgx.Tx, id int64, lastError string) (record.IntakeFailure, bool, error) {
	return e.store.GiveUpGoneKeptReview(ctx, tx, id, lastError, e.now())
}

func (e *Engine) ResolveKeptReview(ctx context.Context, review intake.PullRequestReview) (intake.PullRequestReview, error) {
	if e.cfg.ResolveReview == nil {
		return review, nil
	}
	return e.cfg.ResolveReview(ctx, review)
}

func (e *Engine) KeptFact(ctx context.Context, tx pgx.Tx, fact intake.Fact) error {
	switch f := fact.(type) {
	case intake.PullRequestClosed:
		return e.readUnrecordedLink(ctx, tx, f.Repo, f.Number, "closed")
	case intake.PullRequestMerged:
		return e.readUnrecordedLink(ctx, tx, f.Repo, f.Number, "merged")
	}
	return nil
}

func (e *Engine) endsSlotBinding(ctx context.Context, tx pgx.Tx, issue record.Issue, pr record.PullRequest) (bool, error) {
	bound := issue.SlotBinding.PullRequest
	if pr.Number != bound {
		return true, nil
	}
	repositories, err := e.store.PullRequestRepositoriesOfNumber(ctx, tx, issue.Key, bound)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(repositories, func(repo string) bool {
		return !e.sameRepository(repo, pr.Repo)
	}), nil
}

func (e *Engine) issueSpelling(ctx context.Context, tx pgx.Tx, pr record.PullRequest) (string, error) {
	if _, paired := e.cfg.RepositoryRenames.Partner(pr.Repo); !paired {
		return "", nil
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return "", err
	}
	return e.issueNameOf(*issue, pr.Repo), nil
}

func (e *Engine) issueNameOf(issue record.Issue, repo string) string {
	if strings.EqualFold(issue.GitHubRepo, repo) || !e.sameRepository(issue.GitHubRepo, repo) {
		return ""
	}
	return issue.GitHubRepo
}

func (e *Engine) replacedPullRequest(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.PullRequest, error) {
	return ghrepo.Under(e.cfg.RepositoryRenames, repo, func(name string) (*record.PullRequest, error) {
		return e.store.PullRequestByNumber(ctx, tx, name, number)
	})
}

func pullRequestNews(before, after record.PullRequest) bool {
	return classify.JudgementChanged(before, after) ||
		(before.Run == nil) != (after.Run == nil) ||
		!slices.Equal(before.Pushes, after.Pushes) ||
		before.State != after.State ||
		before.Base != after.Base ||
		before.ReviewSeen != after.ReviewSeen ||
		before.Mergeability != after.Mergeability ||
		before.MergeState != after.MergeState ||
		!classify.SameCount(before.ReviewsRequested, after.ReviewsRequested) ||
		before.HeadChecks != after.HeadChecks ||
		before.ConflictingHead != after.ConflictingHead ||
		before.MergeSHA != after.MergeSHA
}

func (e *Engine) pullRequestOpened(ctx context.Context, tx pgx.Tx, fact intake.PullRequestOpened) (intake.Result, error) {
	issue, err := e.issueForBranch(ctx, tx, fact.Repo, fact.Branch)
	if err != nil {
		return intake.Result{}, err
	}
	linked := false
	if issue == nil {
		if issue, err = e.linkingIssue(ctx, tx, fact.Repo, fact.Number); err != nil {
			return intake.Result{}, err
		}
		if issue == nil {
			if !fact.Reopened {
				return intake.Result{}, nil
			}
			return intake.Result{}, e.reopenLeftRow(ctx, tx, fact)
		}
		linked = true
	}
	recorded, err := e.replacedPullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	if recorded != nil && recorded.Issue != issue.Key {
		e.logOnCommit(ctx, "workflow: a pull request the record holds for another issue stays with it, and its open records nothing",
			"issue", issue.Key, "recordedFor", recorded.Issue, "repo", fact.Repo, "pullRequest", fact.Number, "branch", fact.Branch)
		return intake.Result{}, nil
	}
	pr := record.PullRequest{Issue: issue.Key, Repo: fact.Repo, Number: fact.Number, Branch: fact.Branch, Base: fact.Base, HeadSHA: fact.HeadSHA,
		HeadUpdatedAt: fact.UpdatedAt, Failing: []string{}, State: record.PullRequestOpen, Linked: linked || recorded != nil && recorded.Linked}
	s, err := pullRequestScope(ctx, e.store, tx, *issue, pr)
	if err != nil {
		return intake.Result{}, err
	}
	if recorded != nil && classify.LateLifecycle(fact.UpdatedAt, recorded.HeadUpdatedAt) {
		return intake.Result{}, nil
	}
	if recorded == nil {
		cleared, err := ghrepo.Under(e.cfg.RepositoryRenames, fact.Repo, func(name string) (time.Time, error) {
			return e.store.ClearedPullRequestClock(ctx, tx, name, fact.Number)
		})
		if err != nil {
			return intake.Result{}, err
		}
		if !fact.UpdatedAt.IsZero() && !cleared.IsZero() && !fact.UpdatedAt.After(cleared) {
			e.logOnCommit(ctx, "workflow: a late opened of a pull request a new generation cleared records nothing",
				"issue", issue.Key, "repo", fact.Repo, "pull_request", fact.Number, "updated_at", fact.UpdatedAt, "cleared_clock", cleared)
			return intake.Result{}, nil
		}
	}
	reopened := false
	if recorded != nil {
		if !fact.Reopened || recorded.State == record.PullRequestMerged ||
			(recorded.State == record.PullRequestOpen && !fact.UpdatedAt.After(recorded.HeadUpdatedAt)) {
			return intake.Result{}, nil
		}
		carried := classify.Reopen(*recorded, fact.HeadSHA)
		pr.Repo, pr.HeadSHA, pr.ReviewSeen = recorded.Repo, carried.HeadSHA, recorded.ReviewSeen
		pr.DismissedReviewIDs = carried.DismissedReviewIDs
		pr.ReviewApplied, pr.ReviewAppliedHead, pr.ReviewFences, pr.DirectReview = carried.ReviewApplied, carried.ReviewAppliedHead, carried.ReviewFences, carried.DirectReview
		pr.Pushes, pr.Moves, pr.Run, pr.SettledHeads = carried.Pushes, carried.Moves, carried.Run, carried.SettledHeads
		if notice := recorded.ConflictNotice; notice != nil && notice.Delivered && notice.Head == pr.HeadSHA {
			pr.ConflictNotice = notice
		}
		pr.BaseMoved = recorded.BaseMoved
		if pr.Base == "" {
			pr.Base = recorded.Base
		}
		pr.HeadUpdatedAt = classify.LatestClock(recorded.HeadUpdatedAt, fact.UpdatedAt)
		pr.ForwardRead = recorded.ForwardRead
		reopened = true
	}
	if s.plan != nil {
		pr.Task, _ = s.plan.TaskOfBranch(*issue, pr.Repo, pr.Branch)
	}
	renewedRead := false
	if reopened && recorded.State == record.PullRequestClosed && pr.ForwardRead != nil && pr.ForwardRead.Generation == issue.Generation {
		clean, pending := pr.ReviewForward()
		if d := recorded.ReviewDecision; pr.Linked && d != nil && d.State == "approved" && d.Head != "" && (d.Head == clean || d.Head == pending) {
			pr.ReviewDecision = d
		}
		if pending != "" {
			read := pr.ForwardRead.ForwardMergeRead
			read.ID = uuid.NewString()
			pr.ForwardRead = &record.ForwardRead{ForwardMergeRead: read}
			renewedRead = true
		}
	}
	if recorded != nil {
		e.holdPrior(ctx, *recorded)
	}
	if err := e.logOpenedBeside(ctx, tx, pr); err != nil {
		return intake.Result{}, err
	}
	if err := e.putPullRequest(ctx, tx, pr); err != nil {
		return intake.Result{}, err
	}
	if fact.Draft != nil {
		var member *record.PullRequest
		if recorded != nil && recorded.State == record.PullRequestOpen {
			member = recorded
		}
		observed, err := e.recordDraft(ctx, tx, pr.Repo, pr.Number, *fact.Draft, fact.UpdatedAt, member)
		if err != nil {
			return intake.Result{}, err
		}
		pr.Draft, pr.DraftAt, pr.MergeState = observed.Draft, observed.DraftAt, observed.MergeState
	}
	if recorded == nil {
		if err := e.refuseLinkOfAnotherIssue(ctx, tx, pr); err != nil {
			return intake.Result{}, err
		}
	}
	if reopened {
		if renewedRead {
			if err := e.enqueue(ctx, tx, issue.Key, pr.ForwardRead.ForwardMergeRead); err != nil {
				return intake.Result{}, err
			}
		} else if recorded.HeadSHA != pr.HeadSHA {
			if err := e.readForwardMerge(ctx, tx, s, &pr); err != nil {
				return intake.Result{}, err
			}
		}
		if keptReviewAt(pr) {
			if err := e.reaskRound(ctx, tx, s, &pr, *recorded, byReopen); err != nil {
				return intake.Result{}, err
			}
		}
	}
	kind := "opened"
	if reopened {
		kind = "reopened"
	}
	return intake.Result{}, e.raisePullRequest(ctx, tx, s, kind, pr, !fact.ForCompletion, fact.UpdatedAt)
}

func (e *Engine) logOpenedBeside(ctx context.Context, tx pgx.Tx, pr record.PullRequest) error {
	rows, err := e.pullRequestRowsOnBranch(ctx, tx, pr.Repo, pr.Branch)
	if err != nil {
		return err
	}
	var beside []string
	for _, row := range rows {
		if row.Issue == pr.Issue && (row.Number != pr.Number || !strings.EqualFold(row.Repo, pr.Repo)) {
			beside = append(beside, prName(row.Repo, row.Number))
		}
	}
	if len(beside) > 0 {
		e.logOnCommit(ctx, "workflow: a pull request opens on a branch where another open pull request of its issue stands, and replaces none",
			"issue", pr.Issue, "branch", pr.Branch, "pullRequest", prName(pr.Repo, pr.Number), "alsoOpen", strings.Join(beside, ", "))
	}
	return nil
}

func (e *Engine) raisePullRequest(ctx context.Context, tx pgx.Tx, s TaskScope, kind string, pr record.PullRequest, tells bool, at time.Time) error {
	return e.coreEvents.PullRequest(ctx, tx, s.issue.Key, pullRequestEventKey(kind, pr, at), s.taskID.String(), pr, tells, at)
}

func (e *Engine) ownOfTask(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest) (bool, error) {
	own, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil || own == nil {
		return false, err
	}
	return e.samePullRequest(*own, pr), nil
}

func (e *Engine) pullRequestSynchronized(ctx context.Context, tx pgx.Tx, fact intake.PullRequestSynchronized, askMergeState bool) (result intake.Result, err error) {
	if askMergeState {
		defer func() {
			if askMergeState && err == nil && result.Refusal == nil {
				err = e.askMergeState(ctx, tx, fact)
			}
		}()
	}
	if fact.BaseOnly {
		return intake.Result{}, e.pullRequestBaseObserved(ctx, tx, fact)
	}
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil || pr.State == record.PullRequestMerged {
		return intake.Result{}, err
	}
	if fact.ReadHeadSHA != "" && (pr.HeadSHA != fact.ReadHeadSHA || !pr.HeadUpdatedAt.Equal(fact.ReadHeadUpdatedAt)) {
		e.logOnCommit(ctx, "workflow: the record changed after a head read looked it up; the synchronize is dropped",
			"issue", pr.Issue, "pullRequest", pr.Number, "readHead", fact.ReadHeadSHA, "readClock", fact.ReadHeadUpdatedAt,
			"head", pr.HeadSHA, "clock", pr.HeadUpdatedAt)
		return intake.Result{}, nil
	}
	prior := *pr
	named := record.Named{Before: fact.Before, SHA: fact.HeadSHA, Sender: fact.Sender, At: fact.UpdatedAt}
	if classify.LateLifecycle(fact.UpdatedAt, pr.HeadUpdatedAt) {
		if *pr = classify.NameMove(*pr, named); pr.Run == prior.Run {
			return intake.Result{}, nil
		}
		return intake.Result{}, e.putPullRequest(ctx, tx, *pr)
	}
	if classify.SynchronizeNeedsHeadRead(*pr, named) {
		if askMergeState && e.cfg.ReadMergeState != nil {
			read := keyOf(*pr)
			read.RecheckClock = fact.UpdatedAt
			pg.OnCommit(ctx, func() { e.cfg.ReadMergeState(read) })
		}
		if fact.UpdatedAt.Equal(pr.HeadUpdatedAt) {
			askMergeState = false
			return intake.Result{}, nil
		}
	}
	if fact.Base != "" {
		pr.Base = fact.Base
	}
	arrival := classify.Arrival{Before: fact.Before, Sender: fact.Sender, At: fact.UpdatedAt}
	moved := classify.MovesBy(*pr, fact.HeadSHA)
	if moved {
		*pr = classify.AdvancePullRequestHead(*pr, arrival, fact.HeadSHA)
		pr.ConflictingHead, pr.ConflictRead = "", nil
	} else {
		*pr = classify.NameMove(*pr, named)
	}
	pr.HeadUpdatedAt = classify.LatestClock(pr.HeadUpdatedAt, fact.UpdatedAt)
	e.holdPrior(ctx, prior)
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	draftMoves := false
	if fact.Draft != nil {
		observed, _, moves, err := e.writeDraft(ctx, tx, pr.Repo, pr.Number, *fact.Draft, fact.UpdatedAt)
		if err != nil {
			return intake.Result{}, err
		}
		pr.Draft, pr.DraftAt, pr.MergeState = observed.Draft, observed.DraftAt, observed.MergeState
		draftMoves = moves
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return intake.Result{}, err
	}
	if moved {
		if err := e.readForwardMerge(ctx, tx, s, pr); err != nil {
			return intake.Result{}, err
		}
		if takeBackPushedDecision(pr) {
			if err := e.putPullRequest(ctx, tx, *pr); err != nil {
				return intake.Result{}, err
			}
		}
	}
	switch {
	case moved:
		if err := e.reaskRound(ctx, tx, s, pr, prior, byPush); err != nil {
			return intake.Result{}, err
		}
	case draftMoves:
		if err := e.reaskRound(ctx, tx, s, pr, prior, byDraft); err != nil {
			return intake.Result{}, err
		}
	}
	return intake.Result{}, e.raisePullRequest(ctx, tx, s, "synchronize", *pr, moved, fact.UpdatedAt)
}

func (e *Engine) pullRequestBaseObserved(ctx context.Context, tx pgx.Tx, fact intake.PullRequestSynchronized) error {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil || pr.State != record.PullRequestOpen || classify.LateLifecycle(fact.UpdatedAt, pr.HeadUpdatedAt) {
		return err
	}
	changed := fact.Base != pr.Base
	if pr.HeadSHA == fact.HeadSHA {
		if !changed && !fact.UpdatedAt.After(pr.HeadUpdatedAt) {
			return nil
		}
		e.holdPrior(ctx, *pr)
		pr.HeadUpdatedAt = classify.LatestClock(pr.HeadUpdatedAt, fact.UpdatedAt)
		if changed {
			pr.Base, pr.BaseMoved = fact.Base, ""
			pr.ConflictingHead, pr.ConflictRead, pr.ConflictNotice = "", nil, nil
		}
		if err := e.putPullRequest(ctx, tx, *pr); err != nil {
			return err
		}
	}
	if !changed {
		return nil
	}
	if err := e.store.MarkPullRequestMergeStateUnread(ctx, tx, pr.Repo, pr.Number); err != nil {
		return err
	}
	e.ReadMergeStateOnCommit(ctx, pr.Repo, pr.Number)
	return nil
}

func (e *Engine) push(ctx context.Context, tx pgx.Tx, fact intake.Push) (intake.Result, error) {
	if commitid.Zero(fact.After) {
		return intake.Result{}, nil
	}
	prs, err := e.pullRequestsOnBranch(ctx, tx, fact.Repo, fact.Branch)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.settleRoundsAfter(ctx, tx, func(ctx context.Context) error {
		for at := range prs {
			if err := e.pushedTo(ctx, tx, fact, &prs[at]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return intake.Result{}, err
	}
	if _, isIssueBranch := claim.BranchIssue(fact.Branch); !isIssueBranch {
		return e.basePush(ctx, tx, intake.BasePush{Repo: fact.BaseRepository(), Branch: fact.Branch, Before: fact.Before, After: fact.After})
	}
	return intake.Result{}, nil
}

func (e *Engine) pushedTo(ctx context.Context, tx pgx.Tx, fact intake.Push, pr *record.PullRequest) error {
	prior := *pr
	var dropped classify.Dropped
	*pr, dropped = classify.ApplyPushDropping(*pr, record.ClassifiedPush{SHA: fact.After, Before: fact.Before,
		ByReviewApp: e.byReviewApp(fact.Pusher), Sender: fact.Sender})
	takeBackPushedDecision(pr)
	e.holdPrior(ctx, prior)
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return err
	}
	for _, gone := range dropped.Waiting {
		e.warnOnCommit(ctx, "workflow: a pull request holds the most pushes waiting for a link; the oldest is let go",
			"issue", pr.Issue, "pullRequest", pr.Number, "before", gone.Before, "after", gone.SHA)
	}
	if gone := dropped.Repeat; gone != nil {
		e.warnOnCommit(ctx, "workflow: a move holds the most pushes of its two heads made again; the oldest is let go",
			"issue", pr.Issue, "pullRequest", pr.Number, "before", gone.Before, "after", gone.SHA)
	}
	if gone := dropped.Copy; gone != nil {
		e.warnOnCommit(ctx, "workflow: a pull request holds the most pushes of the same two heads on their way; the oldest after the first is let go",
			"issue", pr.Issue, "pullRequest", pr.Number, "before", gone.Before, "after", gone.SHA)
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return err
	}
	return e.reaskRound(ctx, tx, s, pr, prior, byPush)
}

func (e *Engine) pullRequestDraft(ctx context.Context, tx pgx.Tx, fact intake.PullRequestDraft) (intake.Result, error) {
	member, err := e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	_, err = e.recordDraft(ctx, tx, fact.Repo, fact.Number, fact.Draft, fact.UpdatedAt, member)
	return intake.Result{}, err
}

func (e *Engine) recordDraft(ctx context.Context, tx pgx.Tx, repo string, number int, draft bool, at time.Time, member *record.PullRequest) (*record.PullRequest, error) {
	pr, s, moves, err := e.writeDraft(ctx, tx, repo, number, draft, at)
	if err != nil || !moves {
		return pr, err
	}
	before := *pr
	before.Draft = true
	if member != nil {
		before = *member
	}
	return pr, e.reaskRound(ctx, tx, s, pr, before, byDraft)
}

func (e *Engine) writeDraft(ctx context.Context, tx pgx.Tx, repo string, number int, draft bool, at time.Time) (*record.PullRequest, TaskScope, bool, error) {
	prior, err := e.pullRequestRow(ctx, tx, repo, number)
	if err != nil || prior == nil {
		return prior, TaskScope{}, false, err
	}
	changed, err := e.store.SetPullRequestDraft(ctx, tx, prior.Repo, prior.Number, draft, at, e.now())
	if err != nil {
		return nil, TaskScope{}, false, err
	}
	pr, err := e.pullRequestRow(ctx, tx, prior.Repo, prior.Number)
	if err != nil || !changed {
		return pr, TaskScope{}, false, err
	}
	if !pr.Draft && pr.MergeState == record.MergeStateDraft {
		full, err := e.pullRequest(ctx, tx, pr.Repo, pr.Number)
		if err != nil || full == nil {
			return nil, TaskScope{}, false, err
		}
		full.MergeState = record.MergeStateUnread
		if err := e.putPullRequest(ctx, tx, *full); err != nil {
			return nil, TaskScope{}, false, err
		}
		pr.MergeState = record.MergeStateUnread
	}
	if !pr.Linked {
		return pr, TaskScope{}, false, nil
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return pr, TaskScope{}, false, err
	}
	own, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil || e.roundsOwn(own, *pr) {
		return pr, TaskScope{}, false, err
	}
	return pr, s, true, nil
}

func (e *Engine) reaskRound(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, prior record.PullRequest, by string) error {
	if !s.reviewRoundOpen() {
		if by == byPush || by == byReopen {
			_, err := e.applyDirectReview(ctx, tx, s, pr)
			return err
		}
		return nil
	}
	batch, _ := ctx.Value(heldRoundsKey{}).(*heldBatch)
	pending := batch != nil && slices.ContainsFunc(batch.rounds, func(pending heldRound) bool {
		return pending.scope.issue.Key == s.issue.Key && pending.scope.walk.Task == s.walk.Task
	})
	var reviewer record.PhaseRow
	var pulls roundPulls
	var before round
	if !pending {
		var err error
		if reviewer, err = e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer); err != nil {
			return err
		}
		if pulls, err = e.roundPullsAt(ctx, tx, s, pr); err != nil {
			return err
		}
		found := e.withPull(pulls, prior)
		if batch != nil {
			for _, held := range batch.priors {
				found = e.withPull(found, held)
			}
		}
		before = e.reviewRound(s.roundAt(), reviewer, found)
	}
	applied := false
	if by == byPush || by == byReopen {
		var err error
		if applied, err = e.applyDirectReview(ctx, tx, s, pr); err != nil {
			return err
		}
	}
	switch {
	case pending:
		return nil
	case batch != nil:
		batch.rounds = append(batch.rounds, heldRound{scope: s, before: before, by: by})
		return nil
	case applied:
		var err error
		if reviewer, err = e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer); err != nil {
			return err
		}
		if pulls, err = e.roundPullsAt(ctx, tx, s, pr); err != nil {
			return err
		}
	}
	_, err := e.settleRound(ctx, tx, s, reviewer, pulls, before, by)
	return err
}

func (e *Engine) holdPrior(ctx context.Context, prior record.PullRequest) {
	batch, _ := ctx.Value(heldRoundsKey{}).(*heldBatch)
	if batch == nil {
		return
	}
	key := keyOf(prior)
	if _, held := batch.priors[key]; held {
		return
	}
	if batch.priors == nil {
		batch.priors = map[PullRequestKey]record.PullRequest{}
	}
	batch.priors[key] = prior
}

type heldRound struct {
	scope  TaskScope
	before round
	by     string
}

type heldBatch struct {
	rounds []heldRound
	priors map[PullRequestKey]record.PullRequest
}

type heldRoundsKey struct{}

func (e *Engine) settleRoundsAfter(ctx context.Context, tx pgx.Tx, apply func(context.Context) error) error {
	if _, outer := ctx.Value(heldRoundsKey{}).(*heldBatch); outer {
		return apply(ctx)
	}
	batch := &heldBatch{}
	if err := apply(context.WithValue(ctx, heldRoundsKey{}, batch)); err != nil {
		return err
	}
	for _, pending := range batch.rounds {
		s, err := e.scopeAgain(ctx, tx, pending.scope)
		if err != nil {
			return err
		}
		if !s.reviewRoundOpen() {
			continue
		}
		reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		own, err := e.scopePullRequestRow(ctx, tx, s)
		if err != nil {
			return err
		}
		pulls, err := e.roundPullsOn(ctx, tx, s, own)
		if err != nil {
			return err
		}
		if _, err := e.settleRound(ctx, tx, s, reviewer, pulls, pending.before, pending.by); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) merged(ctx context.Context, tx pgx.Tx, fact intake.PullRequestMerged) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	if pr == nil {
		left, err := e.writeLeftRow(ctx, tx, fact.Repo, fact.Number, func(left *record.PullRequest) bool {
			if left.State == record.PullRequestMerged {
				return false
			}
			markMerged(left, fact)
			return true
		})
		if err != nil || left {
			return intake.Result{}, err
		}
		return intake.Result{}, e.readUnrecordedLink(ctx, tx, fact.Repo, fact.Number, "merged")
	}
	if pr.State == record.PullRequestMerged {
		return intake.Result{}, e.completeObservedTaskMerge(ctx, tx, *pr, fact)
	}
	if earlier, err := e.earlierRunChange(ctx, tx, *pr, "merged", fact.MergedAt); err != nil || earlier {
		return intake.Result{}, err
	}
	prior := *pr
	if fact.HeadSHA != "" {
		if fact.HeadSHA != pr.HeadSHA {
			*pr = classify.AdvancePullRequestHead(*pr, classify.Arrival{}, fact.HeadSHA)
		}
		pr.Pushes = nil
	}
	markMerged(pr, fact)
	if fact.Base != "" || pr.Task != "" {
		pr.Base = fact.Base
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	if err := e.store.ObserveFlowMerge(ctx, tx, issue.Project, *pr, e.now()); err != nil {
		return intake.Result{}, err
	}
	s, err := pullRequestScope(ctx, e.store, tx, *issue, *pr)
	if err != nil {
		return intake.Result{}, err
	}
	issue = &s.issue
	own, err := e.ownOfTask(ctx, tx, s, *pr)
	if err != nil {
		return intake.Result{}, err
	}
	if own {
		pr.Linked = false
		pr.MergedAsOwn = true
		if err := e.putPullRequest(ctx, tx, *pr); err != nil {
			return intake.Result{}, err
		}
		if s.walk.Merges && e.mergeFinishesTask(s, pr) {
			if _, err := e.keepMergeOfRun(ctx, tx, &s.issue, *pr, false); err != nil {
				return intake.Result{}, err
			}
		}
	}
	if err := e.raisePullRequest(ctx, tx, s, "merged", *pr, false, fact.MergedAt); err != nil {
		return intake.Result{}, err
	}
	if !own {
		return intake.Result{}, e.mergedNotOwn(ctx, tx, s, pr, prior)
	}
	if s.awaitsMerge() {
		return intake.Result{}, nil
	}
	if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "pr-merged", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("pull request %s of %s merged while its task %q was in %s, not merging", prName(pr.Repo, pr.Number), issue.Key, s.Task(), s.at())}); err != nil {
		return intake.Result{}, err
	}
	if err := e.reaskRound(ctx, tx, s, pr, prior, byMerge); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, nil
}

func (e *Engine) completeObservedTaskMerge(ctx context.Context, tx pgx.Tx, pr record.PullRequest, fact intake.PullRequestMerged) error {
	if pr.Task == "" || pr.Base != "" && pr.MergeSHA != "" ||
		fact.Base == "" || fact.MergeSHA == "" || fact.MergedAt.IsZero() {
		return nil
	}
	if pr.Base != "" && pr.Base != fact.Base ||
		pr.MergeSHA != "" && !strings.EqualFold(pr.MergeSHA, fact.MergeSHA) ||
		pr.HeadSHA != "" && fact.HeadSHA != "" && !strings.EqualFold(pr.HeadSHA, fact.HeadSHA) ||
		!pr.MergedAt.IsZero() && !pr.MergedAt.Equal(fact.MergedAt) {
		return nil
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return err
	}
	s, err := pullRequestScope(ctx, e.store, tx, *issue, pr)
	if err != nil || !s.walk.Stored || !s.walk.Merges || s.Task() != pr.Task {
		return err
	}
	own, err := e.ownOfTask(ctx, tx, s, pr)
	if err != nil || !own {
		return err
	}
	run, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
	if err != nil || !changedInRun(fact.MergedAt, own, *issue, run) {
		return err
	}
	pr.Base, pr.MergeSHA = cmp.Or(pr.Base, fact.Base), cmp.Or(pr.MergeSHA, fact.MergeSHA)
	if pr.MergedAt.IsZero() {
		pr.MergedAt = fact.MergedAt
	}
	if validMergeHead(fact.HeadSHA) {
		pr.HeadSHA, pr.HeadConfirmed = cmp.Or(pr.HeadSHA, fact.HeadSHA), true
	}
	if err := e.putPullRequest(ctx, tx, pr); err != nil || !pr.MergedIntoDefaultBranch(*issue, e.sameRepository) {
		return err
	}
	if _, err := e.keepMergeOfRun(ctx, tx, &s.issue, pr, false); err != nil {
		return err
	}
	return e.raisePullRequest(ctx, tx, s, "merge-evidence-completed", pr, false, pr.MergedAt)
}

func markMerged(pr *record.PullRequest, fact intake.PullRequestMerged) {
	pr.State, pr.MergeSHA, pr.MergedAt = record.PullRequestMerged, fact.MergeSHA, fact.MergedAt
	pr.HeadSHA = fact.HeadSHA
	pr.HeadConfirmed = validMergeHead(fact.HeadSHA)
	if pr.HeadSHA == "" {
		pr.Run = nil
	}
	pr.ConflictingHead, pr.ConflictRead, pr.ConflictNotice = "", nil, nil
}

func (e *Engine) taskDeliveryRecorded(issue record.Issue, pr *record.PullRequest) bool {
	if pr == nil {
		return false
	}
	if pr.Task != "" {
		return pr.MergedIntoDefaultBranch(issue, e.sameRepository)
	}
	return record.IssueMerged(pr)
}

func (e *Engine) mergeFinishesTask(s TaskScope, pr *record.PullRequest) bool {
	return record.IssueMerged(pr) && (!s.walk.Stored || !s.walk.Merges || pr.MergedIntoDefaultBranch(s.issue, e.sameRepository))
}

func (e *Engine) closeMerged(ctx context.Context, tx pgx.Tx, s TaskScope, pr, applied *record.PullRequest) ([]heldLink, error) {
	if !s.awaitsMerge() || !e.mergeFinishesTask(s, pr) {
		return nil, nil
	}
	if pr.Linked && pr.Task == "" {
		return e.takeMerge(ctx, tx, s, pr, applied)
	}
	if err := e.raisePullRequest(ctx, tx, s, "reconsider-merge", *pr, false, e.now()); err != nil {
		return nil, err
	}
	return setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, s.issue.Key)
}

func (e *Engine) takeMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr, applied *record.PullRequest) ([]heldLink, error) {
	s.walk.State, s.walk.HoldReason, s.walk.HoldOriginUnknown = record.TaskRunning, "", false
	if err := e.completeSnapshotFromRow(ctx, tx, &s.issue, pr); err != nil {
		return nil, err
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, s.issue.Tree)
	if err != nil {
		return nil, err
	}
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, s.issue.Key)
	if err != nil {
		return nil, err
	}
	if len(holds) > 0 {
		e.logOnCommit(ctx, "workflow: a merged issue's close waits for the pull requests of its set that hold it", "issue", s.issue.Key,
			"tree", s.issue.Tree, "pullRequest", prName(pr.Repo, pr.Number), "holds", len(holds), "lingers", lingers)
		return holds, e.tellHolds(ctx, tx, s.issue, holds)
	}
	waits, err := e.awaitsBoot(ctx, tx)
	if err != nil {
		return nil, err
	}
	if waits {
		e.logOnCommit(ctx, "workflow: a merged issue waits in merging until the boot has taken the links of the running issues", "issue", s.issue.Key,
			"tree", s.issue.Tree, "pullRequest", prName(pr.Repo, pr.Number), "lingers", lingers)
		return nil, nil
	}
	merge, err := e.newestMergeOfRun(ctx, tx, s.issue, applied)
	if err != nil {
		return nil, err
	}
	if merge == nil {
		e.logOnCommit(ctx, "workflow: no merge of the issue's run counts and its snapshot names none the record holds merged, so the merge applied moves the issue as main does (D10)",
			"issue", s.issue.Key, "tree", s.issue.Tree, "pullRequest", prName(pr.Repo, pr.Number), "mergedAt", pr.MergedAt)
		merge = pr
	}
	if _, err := e.keepMergeOfRun(ctx, tx, &s.issue, *merge, pr.Linked && pr.Task == ""); err != nil {
		return nil, err
	}
	if !lingers {
		return nil, e.transition(ctx, tx, s, TriggerPullRequestMerged, record.TaskPlace{}, record.PhaseRow{}, pr, "")
	}
	w := s.walk
	now := e.now()
	ended, err := e.mergedEntry(ctx, tx, &s, pr, now)
	if err != nil {
		return nil, err
	}
	row, ok := w.row(phase.Merging, TriggerPullRequestMerged, record.TaskPlace{}, Snapshot{Phase: phase.Merging})
	if !ok {
		return nil, nil
	}
	if err := e.endSlotBinding(ctx, tx, &s.issue); err != nil {
		return nil, err
	}
	status := PhaseStatus(row.To)
	if err := e.status(ctx, tx, s.issue, status, ""); err != nil {
		return nil, err
	}
	if err := e.nameMoveEnd(ctx, s, TriggerPullRequestMerged, placeNamed(row.ToPlace, row.To), record.PhaseRow{}); err != nil {
		return nil, err
	}
	if err := e.moveTask(ctx, tx, &s, row.To, row.ToPlace, record.TaskDone); err != nil {
		return nil, err
	}
	if status != "" {
		s.issue.Status = status
	}
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return nil, err
	}
	issue, view, err := e.storeEnteredWait(ctx, tx, &s, ended, now)
	if err != nil {
		return nil, err
	}
	e.logOnCommit(ctx, "workflow: a lingering tree's member waits in verifying at its merge", "issue", issue.Key, "tree", issue.Tree, "pullRequest", pr.Number, "status", issue.Status)
	return nil, e.waitEntered(ctx, tx, issue, view, pr)
}

func (e *Engine) closed(ctx context.Context, tx pgx.Tx, fact intake.PullRequestClosed) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	if pr == nil {
		left, err := e.writeLeftRow(ctx, tx, fact.Repo, fact.Number, func(left *record.PullRequest) bool {
			if left.State != record.PullRequestOpen || classify.LateLifecycle(fact.UpdatedAt, left.HeadUpdatedAt) {
				return false
			}
			left.State, left.HeadUpdatedAt = record.PullRequestClosed, classify.LatestClock(left.HeadUpdatedAt, fact.UpdatedAt)
			return true
		})
		if err != nil || left {
			return intake.Result{}, err
		}
		return intake.Result{}, e.readUnrecordedLink(ctx, tx, fact.Repo, fact.Number, "closed")
	}
	if pr.State == record.PullRequestMerged || classify.LateLifecycle(fact.UpdatedAt, pr.HeadUpdatedAt) {
		return intake.Result{}, nil
	}
	if pr.State == record.PullRequestOpen {
		if earlier, err := e.earlierRunChange(ctx, tx, *pr, "closed", cmp.Or(fact.ClosedAt, fact.UpdatedAt)); err != nil || earlier {
			return intake.Result{}, err
		}
	}
	repeated := classify.RepeatedClose(*pr, cmp.Or(fact.ClosedAt, fact.UpdatedAt))
	if fact.HeadSHA != "" && fact.HeadSHA != pr.HeadSHA {
		*pr = classify.AdvancePullRequestHead(*pr, classify.Arrival{}, fact.HeadSHA)
	}
	pr.State = record.PullRequestClosed
	pr.HeadUpdatedAt = classify.LatestClock(pr.HeadUpdatedAt, fact.UpdatedAt)
	if err := e.putPullRequest(ctx, tx, *pr); err != nil || repeated {
		return intake.Result{}, err
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return intake.Result{}, err
	}
	issue := s.issue
	if err := e.raisePullRequest(ctx, tx, s, "closed", *pr, false, cmp.Or(fact.ClosedAt, fact.UpdatedAt)); err != nil {
		return intake.Result{}, err
	}
	others, held, err := e.openOthers(ctx, tx, issue, *pr)
	if err != nil {
		return intake.Result{}, err
	}
	merging, err := e.closingMerge(ctx, tx, issue, *pr)
	if err != nil {
		return intake.Result{}, err
	}
	if merging != nil {
		return intake.Result{}, e.closedAfterMerge(ctx, tx, issue, *pr, *merging, held)
	}
	if held {
		return intake.Result{}, e.tellOthersOpen(ctx, tx, s, prName(pr.Repo, pr.Number), others)
	}
	return intake.Result{}, e.queueBranchRead(ctx, tx, s, *pr)
}

func (e *Engine) writeLeftRow(ctx context.Context, tx pgx.Tx, repo string, number int, end func(left *record.PullRequest) bool) (bool, error) {
	left, issue, err := e.leftRow(ctx, tx, repo, number)
	if err != nil || left == nil {
		return false, err
	}
	if !end(left) {
		return true, nil
	}
	e.logOnCommit(ctx, "workflow: GitHub ended a pull request its issue left on another repository; the record writes the end on that row alone and tells nobody",
		"issue", left.Issue, "issueRepo", issue.Repo, "pullRequest", prName(left.Repo, left.Number), "state", left.State)
	if err := e.store.PutPullRequest(ctx, tx, *left); err != nil {
		return true, err
	}
	if left.State == record.PullRequestMerged {
		if err := e.store.ObserveFlowMerge(ctx, tx, issue.Project, *left, e.now()); err != nil {
			return true, err
		}
	}
	return true, e.store.MarkPullRequestEndedWhileLeft(ctx, tx, left.Repo, left.Number)
}

func (e *Engine) reopenLeftRow(ctx context.Context, tx pgx.Tx, fact intake.PullRequestOpened) error {
	left, issue, err := e.leftRow(ctx, tx, fact.Repo, fact.Number)
	if err != nil || left == nil {
		return err
	}
	switch left.State {
	case record.PullRequestOpen:
		if !fact.UpdatedAt.After(left.HeadUpdatedAt) {
			return nil
		}
		left.HeadUpdatedAt = fact.UpdatedAt
		return e.store.PutPullRequest(ctx, tx, *left)
	case record.PullRequestClosed:
	default:
		return nil
	}
	var at *time.Time
	if !fact.UpdatedAt.IsZero() {
		at = &fact.UpdatedAt
	}
	reopened, err := e.store.ReopenPullRequestEndedWhileLeft(ctx, tx, left.Repo, left.Number, at)
	if err != nil || !reopened {
		return err
	}
	e.logOnCommit(ctx, "workflow: GitHub reopened a pull request its issue left on another repository, whose close the record wrote on that row alone; it stands open again and tells nobody",
		"issue", left.Issue, "issueRepo", issue.Repo, "pullRequest", prName(left.Repo, left.Number))
	return nil
}

func (e *Engine) closingMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, closed record.PullRequest) (*record.PullRequest, error) {
	if closed.Task == "" {
		return nil, nil
	}
	own, err := e.store.MergeRunPullRequestRow(ctx, tx, closed.Issue)
	if err != nil || !e.taskDeliveryRecorded(issue, own) || own.Task == closed.Task ||
		e.samePullRequest(*own, closed) {
		return nil, err
	}
	return own, nil
}

func (e *Engine) closedAfterMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, closed, merging record.PullRequest, held bool) error {
	name := prName(closed.Repo, closed.Number)
	e.logOnCommit(ctx, "workflow: the pull request of another task closed after the merge of the task that merges; the work it holds merged there, so the close tells nobody",
		"issue", issue.Key, "pullRequest", name, "task", closed.Task, "merged", prName(merging.Repo, merging.Number), "held", held)
	if held {
		return nil
	}
	_, err := e.judgeMergeWait(ctx, tx, issue.Key, nil, fmt.Sprintf("the pull request %s of task %q closed after its work merged in %s",
		name, closed.Task, prName(merging.Repo, merging.Number)))
	return err
}

func (e *Engine) earlierRunChange(ctx context.Context, tx pgx.Tx, pr record.PullRequest, what string, made time.Time) (bool, error) {
	if pr.State == record.PullRequestMerged || made.IsZero() {
		return false, nil
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return false, err
	}
	run, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return false, err
	}
	own, atMerge, err := e.ownOfRow(ctx, tx, *issue, pr)
	if err != nil || atMerge || changedInRun(made, own, *issue, run) {
		return false, err
	}
	if err := e.store.ClearEarlierRunPullRequest(ctx, tx, issue.Key, pr.Repo, pr.Number); err != nil {
		return false, err
	}
	name := prName(pr.Repo, pr.Number)
	began := "its run has no start recorded and stands in " + string(issue.Phase)
	if run != nil {
		began = "its run began at " + run.StartedAt.UTC().Format(time.RFC3339)
	}
	e.logOnCommit(ctx, "workflow: a merge or a close GitHub made before the issue's run began records nothing of the pull request",
		"issue", issue.Key, "pullRequest", name, "cause", fmt.Sprintf("GitHub %s it at %s, before %s", what, made.UTC().Format(time.RFC3339), began),
		"own", own, "linked", pr.Linked)
	if !pr.Linked {
		return true, nil
	}
	if err := e.store.MarkPullRequestLinkClearedRead(ctx, tx, pr.Repo, pr.Number); err != nil {
		return false, err
	}
	_, err = e.judgeMergeWait(ctx, tx, issue.Key, nil, fmt.Sprintf("its linked %s, %s before this run began, is recorded no more", name, what))
	return true, err
}

func (e *Engine) tellOthersOpen(ctx context.Context, tx pgx.Tx, s TaskScope, closed string, others []string) error {
	issue := s.issue
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "pr-closed-others-open", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("%s of %s was closed without a merge while its task %q was in %s. These pull requests of %s are still open: %s. "+
			"So nothing of %s moves, and a pull request left closed holds nothing of its close.",
			closed, issue.Key, s.Task(), s.at(), issue.Key, strings.Join(others, ", "), issue.Key)})
}

func (e *Engine) queueBranchRead(ctx context.Context, tx pgx.Tx, s TaskScope, closed record.PullRequest) error {
	issue := s.issue
	branches, err := e.taskBranches(ctx, tx, issue)
	if err != nil {
		return err
	}
	name := prName(closed.Repo, closed.Number)
	if len(branches) == 0 {
		return e.lastClosed(ctx, tx, s, name)
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.PullRequestBranchRead{Generation: issue.Generation, Repo: closed.Repo, Number: closed.Number,
		Branches: branches}); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the last open pull request of an issue closed without a merge; the daemon reads the branches of its tasks on GitHub before it decides the close",
		"issue", issue.Key, "pullRequest", name, "branches", strings.Join(branches, ", "))
	return nil
}

func (e *Engine) taskBranches(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]string, error) {
	if issue.GitHubRepo == "" {
		return nil, nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	candidates := []string{claim.IssueBranch(issue.Key)}
	if stored != nil {
		candidates = candidates[:0]
		for _, task := range stored.Tasks {
			candidates = append(candidates, task.BranchOf(issue.Key))
		}
	}
	var branches []string
	for _, branch := range candidates {
		if !slices.Contains(branches, branch) && stored.HoldsBranch(issue, issue.GitHubRepo, branch) {
			branches = append(branches, branch)
		}
	}
	slices.Sort(branches)
	return branches, nil
}

func (e *Engine) pullRequestBranchRead(ctx context.Context, tx pgx.Tx, fact intake.PullRequestBranchReadDone) (intake.Result, error) {
	if err := e.settleRoundsAfter(ctx, tx, func(ctx context.Context) error {
		for _, opened := range fact.Open {
			recorded, err := e.pullRequestRow(ctx, tx, opened.Repo, opened.Number)
			if err != nil {
				return err
			}
			opened.Reopened = recorded != nil && recorded.State == record.PullRequestClosed
			if _, err := e.pullRequestOpened(ctx, tx, opened); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return intake.Result{}, err
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	closed, err := e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	var why string
	switch {
	case issue.Generation != fact.Generation:
		why = fmt.Sprintf("the issue stands at generation %d, and the read was queued at generation %d", issue.Generation, fact.Generation)
	case !InWorkflow(*issue):
		why = "the issue has left the workflow"
	case closed == nil || closed.Issue != issue.Key || closed.State != record.PullRequestClosed:
		why = "the record no longer holds the pull request closed for the issue"
	}
	if why != "" {
		e.logOnCommit(ctx, "workflow: the read of the branches of an issue's tasks ended after the issue moved on; it decides nothing",
			"issue", fact.Issue, "pullRequest", prName(fact.Repo, fact.Number), "why", why)
		return intake.Result{}, nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	s, err := pullRequestScopeIn(*issue, stored, *closed)
	if err != nil {
		return intake.Result{}, err
	}
	name := prName(closed.Repo, closed.Number)
	others, held, err := e.openOthers(ctx, tx, *issue, *closed)
	if err != nil {
		return intake.Result{}, err
	}
	if held {
		return intake.Result{}, e.tellOthersOpen(ctx, tx, s, name, others)
	}
	if fact.Unread != "" {
		e.logOnCommit(ctx, "workflow: the read of a branch of an issue's tasks failed; the close of its last open pull request is decided as if that branch held none open",
			"issue", issue.Key, "pullRequest", name, "unread", fact.Unread)
	}
	return intake.Result{}, e.lastClosed(ctx, tx, s, name)
}

func (e *Engine) lastClosed(ctx context.Context, tx pgx.Tx, s TaskScope, closed string) error {
	issue := s.issue
	judged, err := e.judgeMergeWait(ctx, tx, issue.Key, nil, fmt.Sprintf("its last open pull request %s closed without a merge", closed))
	if err != nil || judged.moved || judged.waits || len(judged.holds) > 0 {
		return err
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "pr-closed-unmerged", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("pull request %s of %s closed without merging while its task %q was in %s", closed, issue.Key, s.Task(), s.at())})
}

func (e *Engine) openOthers(ctx context.Context, tx pgx.Tx, issue record.Issue, closed record.PullRequest) (others []string, held bool, err error) {
	set, err := e.pullRequestSet(ctx, tx, issue.Key)
	if err != nil {
		return nil, false, err
	}
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key)
	if err != nil {
		return nil, false, err
	}
	for _, pr := range set {
		if pr.State != record.PullRequestOpen || (pr.Number == closed.Number && strings.EqualFold(pr.Repo, closed.Repo)) {
			continue
		}
		others = append(others, prName(pr.Repo, pr.Number))
		if !held {
			if held, err = e.holdsOpen(ctx, tx, issue, holds, pr); err != nil {
				return nil, false, err
			}
		}
	}
	for _, hold := range holds {
		switch {
		case hold.row != nil:
			continue
		case hold.link.Refused != "":
			others = append(others, prName(hold.link.Repo, hold.link.Number)+" (Legion cannot read it)")
		default:
			others = append(others, prName(hold.link.Repo, hold.link.Number)+" (Legion has not read it yet)")
		}
		held = true
	}
	return others, held, nil
}

func (e *Engine) holdsOpen(ctx context.Context, tx pgx.Tx, issue record.Issue, holds []heldLink, pr record.PullRequest) (bool, error) {
	if slices.ContainsFunc(holds, func(held heldLink) bool { return held.row != nil && e.samePullRequest(*held.row, pr) }) {
		return true, nil
	}
	s, err := pullRequestScope(ctx, e.store, tx, issue, pr)
	if err != nil {
		return false, err
	}
	return e.ownOfTask(ctx, tx, s, pr)
}

func (e *Engine) dequeued(ctx context.Context, tx pgx.Tx, fact intake.PullRequestDequeued) (intake.Result, error) {
	pr, err := e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	if fact.Reason == intake.DequeuedByMerge && fact.Merge != nil {
		if pr != nil {
			message := "workflow: a pull request left the merge queue by its merge, which the event reports; the merge is applied, and nothing is read"
			if pr.State == record.PullRequestMerged {
				message = "workflow: a pull request left the merge queue after its merge was already recorded"
			}
			e.logOnCommit(ctx, message, "issue", pr.Issue, "pullRequest", fact.Number, "head", fact.HeadSHA,
				"reason", fact.Reason, "merge_queue_reads", 0, "mergeCommit", fact.Merge.MergeSHA)
		}
		return e.merged(ctx, tx, *fact.Merge)
	}
	if pr == nil {
		return intake.Result{}, nil
	}
	read := record.MergeQueueRead{Repo: pr.Repo, Number: fact.Number, Head: fact.HeadSHA}
	at, err := MergingAt(ctx, e.store, tx, pr.Issue, read.RepoOf, read.Number, read.Head)
	issue, why := at.Issue, at.Left
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	logRemoval := func(message string, reads int, extra ...any) {
		e.logOnCommit(ctx, message, append([]any{
			"issue", issue.Key, "pullRequest", fact.Number, "head", fact.HeadSHA,
			"reason", fact.Reason, "merging_at_head", why == "", "merge_queue_reads", reads,
		}, extra...)...)
	}
	if why != "" {
		logRemoval("workflow: a pull request left the merge queue where its issue does not merge at that head; nothing is read", 0, "why", why)
		return intake.Result{}, nil
	}
	if fact.Reason == intake.DequeuedByMerge {
		logRemoval("workflow: a pull request in merging left the merge queue by its merge; nothing is read, and its closed applies the merge", 0)
		return intake.Result{}, nil
	}
	if err := e.enqueue(ctx, tx, issue.Key, read); err != nil {
		return intake.Result{}, err
	}
	logRemoval("workflow: a pull request in merging left the merge queue; the daemon reads it from GitHub once", 1)
	return intake.Result{}, nil
}

func (e *Engine) mergeQueueReadDone(ctx context.Context, tx pgx.Tx, fact intake.MergeQueueReadDone) (intake.Result, error) {
	removal := record.MergeQueueRemoval{Repo: fact.Repo, Number: fact.Number, Head: fact.Head, Unread: fact.Unread}
	at, err := MergingAt(ctx, e.store, tx, fact.Issue, removal.RepoOf, removal.Number, removal.Head)
	issue, why := at.Issue, at.NoticeLeft()
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if why != "" {
		e.logOnCommit(ctx, "workflow: the merge-queue read finished without a merger to tell",
			"issue", issue.Key, "pullRequest", fact.Number, "head", fact.Head, "unread", fact.Unread, "why", why)
		return intake.Result{}, nil
	}
	if err := e.enqueue(ctx, tx, issue.Key, removal); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: the merger is owed word that its pull request left the merge queue",
		"issue", issue.Key, "pullRequest", fact.Number, "head", fact.Head, "unread", fact.Unread)
	return intake.Result{}, nil
}

type MergeAt struct {
	Issue       *record.Issue
	PullRequest *record.PullRequest
	Task        string
	Merger      claim.Token
	Left        string
}

func (at MergeAt) NoticeLeft() string {
	if at.Left != "" {
		return at.Left
	}
	if at.Merger == "" {
		return "the pull request has no open merger run"
	}
	return ""
}

func MergingAt(ctx context.Context, store record.Store, tx pgx.Tx, key string, repoOf func(string) string, number int, head string) (MergeAt, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return MergeAt{}, err
	}
	lingers, err := record.TreeLingers(ctx, store, tx, issue.Tree)
	if err != nil {
		return MergeAt{}, err
	}
	stored, err := store.Plan(ctx, tx, key, issue.Generation)
	if err != nil {
		return MergeAt{}, err
	}
	repo := repoOf(issue.GitHubRepo)
	rows, err := store.MergeRunPullRequestRows(ctx, tx, key)
	if err != nil {
		return MergeAt{}, err
	}
	at := MergeAt{Issue: issue}
	for i := range rows {
		if rows[i].Number == number && strings.EqualFold(rows[i].Repo, repo) {
			at.PullRequest, at.Task = &rows[i], rows[i].Task
			break
		}
	}
	var assignedLink bool
	if at.PullRequest == nil {
		if task, sole := stored.MergingTask(); sole || stored == nil {
			linked, err := store.PullRequestRowByNumber(ctx, tx, repo, number)
			if err != nil {
				return MergeAt{}, err
			}
			at.Task = task
			if linked != nil && linked.Issue == key && linked.Linked {
				at.PullRequest = linked
				assignedLink = true
			}
		}
	}
	standing := *issue
	runTask := at.Task
	if stored == nil {
		runTask = defaultTask
	} else if s, ok := scopeOn(*issue, stored, at.Task); ok {
		standing.Phase = s.at()
	}
	at.Left = leftMergingAt(standing, lingers, at.PullRequest, repo, number, head)
	if at.Left != "" || runTask == "" {
		return at, nil
	}
	place := record.StepPlace{Task: runTask, Kind: record.PlaceMerge}
	run, ran, err := store.LatestRun(ctx, tx, key, place)
	if err != nil {
		return MergeAt{}, err
	}
	if ran && run.Mark == record.RunOpen && run.Ref.Generation() == issue.Generation && run.Role == claim.RoleMerger &&
		(assignedLink || run.PullRequest.Names(repo, number)) {
		at.Task, at.Merger = runTask, run.Claim
	}
	return at, nil
}

func leftMergingAt(issue record.Issue, lingers bool, pr *record.PullRequest, repo string, number int, head string) string {
	switch {
	case issue.Phase != phase.Merging:
		return fmt.Sprintf("the issue stands in %s, not merging", issue.Phase)
	case record.OutOfWorkflow(issue.Status):
		return fmt.Sprintf("the issue is out of the workflow at status %s", issue.Status)
	case lingers:
		return "the issue's tree lingers or has closed"
	case pr == nil:
		return "the record holds no pull request for the issue"
	case pr.Number != number || !strings.EqualFold(pr.Repo, repo):
		return fmt.Sprintf("the record holds pull request %s for the issue", prName(pr.Repo, pr.Number))
	case pr.State != record.PullRequestOpen:
		return fmt.Sprintf("the pull request is %s", pr.State)
	case pr.HeadSHA != head:
		return fmt.Sprintf("the record holds the pull request at %s", pr.HeadSHA)
	}
	return ""
}

func (e *Engine) pullRequestMissing(ctx context.Context, tx pgx.Tx, fact intake.PullRequestMissing) (intake.Result, error) {
	s, ok, err := e.issueOfPullRequest(ctx, tx, record.PullRequest{Issue: fact.Issue, Repo: fact.Repo, Branch: fact.Branch})
	if err != nil || !ok || s.at() != phase.Implementing {
		return intake.Result{}, err
	}
	issue := s.issue
	row, err := e.phaseRowOn(ctx, tx, issue, s.walk, claim.RoleImplementer)
	if err != nil || row.HandoffCommit != fact.HandoffCommit {
		return intake.Result{}, err
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil || record.LetsImplementationMove(pr) {
		return intake.Result{}, err
	}
	worker, err := e.taskWorkerOf(ctx, tx, s, claim.RoleImplementer)
	if err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("%s's implementer completed at %s, and GitHub shows no open pull request on %s %s, so %s stays in implementing. "+
			"Tell its implementer (envoy_publish to `%s%s`) to open the pull request from %s; the daemon records it and moves %s to the next step of its task once it is open at %s. "+
			"When the work should not go on, decide %s's phase as for a pull request closed without merging.",
			issue.Key, fact.HandoffCommit, fact.Repo, fact.Branch, issue.Key, notify.RoleTopicPrefix, worker, fact.Branch, issue.Key, fact.HandoffCommit, issue.Key)})
}
