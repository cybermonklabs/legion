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

// PullRequestNames is intake's ReviewResolver's: repo and the other name of its configured rename
// pair, the names a pull request of repo can be kept under (intake.PullRequestNamesOf).
func (e *Engine) PullRequestNames(repo string) []string {
	return intake.PullRequestNamesOf(e.cfg.RepositoryRenames, repo)
}

// Logger is intake's ReviewResolver's: the engine's log, where a recording writes the give-up of a
// kept review GitHub reports gone.
func (e *Engine) Logger() *slog.Logger { return e.log }

// Project is intake's ReviewResolver's: the project this engine records pull requests for, whose
// kept reviews alone a recording reads before it applies them.
func (e *Engine) Project() string { return e.cfg.Project }

// GiveUpGoneReview is intake's ReviewResolver's: it gives up the kept review id GitHub reports gone
// through the engine's records (record.Store.GiveUpGoneKeptReview), in the recording's transaction
// tx, at the engine's clock, so the daemon's records wake the notice that counts it on commit.
func (e *Engine) GiveUpGoneReview(ctx context.Context, tx pgx.Tx, id int64, lastError string) (record.IntakeFailure, bool, error) {
	return e.store.GiveUpGoneKeptReview(ctx, tx, id, lastError, e.now())
}

// ResolveKeptReview is intake's ReviewResolver: a review kept while its pull request was not
// recorded, with the reads its webhook would have taken had the pull request been recorded made
// now, before the transaction that records the pull request applies it (Config.ResolveReview). With
// no reader configured the review is answered as it was kept.
func (e *Engine) ResolveKeptReview(ctx context.Context, review intake.PullRequestReview) (intake.PullRequestReview, error) {
	if e.cfg.ResolveReview == nil {
		return review, nil
	}
	return e.cfg.ResolveReview(ctx, review)
}

// KeptFact is intake's Keeper: a close or a merge of a pull request the record holds no row of,
// kept for the path that records it, still queues the read of the link that names it, as its
// handler does for such a pull request (closed, merged, readUnrecordedLink). Every other kept fact
// does nothing here.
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
	if reopened && recorded.State == record.PullRequestClosed {
		if _, pending := pr.ReviewForward(); pending != "" && pr.ForwardRead.Generation == issue.Generation {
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
	return pastTheSinksHold(e.coreEvents.PullRequest(ctx, tx, s.issue.Key, pullRequestEventKey(kind, pr, at), s.taskID.String(), pr, tells, at))
}

func (e *Engine) ownOfTask(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest) (bool, error) {
	own, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil || own == nil {
		return false, err
	}
	return e.samePullRequest(*own, pr), nil
}

func (e *Engine) pullRequestSynchronized(ctx context.Context, tx pgx.Tx, fact intake.PullRequestSynchronized) (intake.Result, error) {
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
		return intake.Result{}, nil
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
	if fact.Base != "" {
		pr.Base = fact.Base
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	base, err := e.OtherIssueBase(ctx, tx, issue.DefaultBranch, pr)
	if err != nil {
		return intake.Result{}, err
	}
	pr.MergedIntoIssueBase = base != nil
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	if err := e.closeOtherTaskPullRequests(ctx, tx, *pr, *issue); err != nil {
		return intake.Result{}, err
	}
	if err := e.tellBaseMerged(ctx, tx, *pr); err != nil {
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
	}
	if own && !pr.MergedIntoIssueBase {
		pr.MergedAsOwn = true
		if err := e.putPullRequest(ctx, tx, *pr); err != nil {
			return intake.Result{}, err
		}
	}
	if err := e.raisePullRequest(ctx, tx, s, "merged", *pr, false, fact.MergedAt); err != nil {
		return intake.Result{}, err
	}
	if pr.MergedIntoIssueBase {
		var path stackedCheckPath
		if !pr.Linked {
			path, err = e.stackedMergePath(ctx, tx, pr)
			if err != nil {
				return intake.Result{}, err
			}
		}
		if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.PRMergedIntoBaseNotice, Role: claim.RoleArchitect,
			Reason: otherIssueBaseReason(*issue, pr, path, e.checkRole() != "")}); err != nil {
			return intake.Result{}, err
		}
		if err := e.closeOtherTasksOnceCarried(ctx, tx, *issue, pr.Branch, path); err != nil {
			return intake.Result{}, err
		}
		if pr.Linked || own {
			if err := e.reaskRound(ctx, tx, s, pr, prior, byMerge); err != nil {
				return intake.Result{}, err
			}
		}
		if pr.Linked {
			if _, err := e.judgeMergeWait(ctx, tx, issue.Key, pr, fmt.Sprintf("its linked pull request %s merged into %s", prName(pr.Repo, pr.Number), pr.Base)); err != nil {
				return intake.Result{}, err
			}
		}
		return intake.Result{}, e.openStackedChecks(ctx, tx, issue.Project, pr)
	}
	if !own {
		if err := e.mergedNotOwn(ctx, tx, s, pr, prior); err != nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.openStackedChecks(ctx, tx, issue.Project, pr)
	}
	if _, held := record.SinksHold(*issue, s.plan); held && s.walk.Place.Kind == record.PlaceMerge {
		if err := e.takeHeldTaskMerge(ctx, tx, s, *pr); err != nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.openStackedChecks(ctx, tx, issue.Project, pr)
	}
	if s.walk.Merges {
		merge := record.Merge{Number: pr.Number, Head: pr.HeadSHA, SHA: fact.MergeSHA, Base: pr.Base, Repo: fact.Repo, MergedAt: fact.MergedAt.UTC()}
		written, err := e.store.PutMergeSnapshot(ctx, tx, pr.Issue, merge)
		if err != nil {
			return intake.Result{}, err
		}
		fresh, err := e.store.Issue(ctx, tx, pr.Issue)
		if err != nil || fresh == nil {
			return intake.Result{}, err
		}
		if s, err = pullRequestScopeIn(*fresh, s.plan, *pr); err != nil {
			return intake.Result{}, err
		}
		issue = &s.issue
		if !written && (issue.Merge.Number != pr.Number || issue.Merge.SHA != fact.MergeSHA) {
			return intake.Result{}, fmt.Errorf("record the merge of %s's pull request #%d at %s: the snapshot of #%d at %s refused it",
				issue.Key, pr.Number, fact.MergeSHA, issue.Merge.Number, issue.Merge.SHA)
		}
	}
	if s.awaitsMerge() {
		if _, err := e.closeMerged(ctx, tx, s, pr, pr); err != nil {
			return intake.Result{}, err
		}
	} else {
		if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "pr-merged", Role: claim.RoleArchitect,
			Reason: fmt.Sprintf("pull request %s of %s merged while its task %q was in %s, not merging", prName(pr.Repo, pr.Number), issue.Key, s.Task(), s.at())}); err != nil {
			return intake.Result{}, err
		}
		if err := e.reaskRound(ctx, tx, s, pr, prior, byMerge); err != nil {
			return intake.Result{}, err
		}
	}
	return intake.Result{}, e.openStackedChecks(ctx, tx, issue.Project, pr)
}

func markMerged(pr *record.PullRequest, fact intake.PullRequestMerged) {
	pr.State, pr.MergeSHA, pr.MergedAt = record.PullRequestMerged, fact.MergeSHA, fact.MergedAt
	pr.ConflictingHead, pr.ConflictRead, pr.ConflictNotice = "", nil, nil
}

func (e *Engine) closeOtherTaskPullRequests(ctx context.Context, tx pgx.Tx, merged record.PullRequest, issue record.Issue) error {
	if merged.MergedIntoIssueBase {
		return nil
	}
	own, err := e.store.MergeRunPullRequestRow(ctx, tx, merged.Issue)
	if err != nil {
		return fmt.Errorf("read the merge pull request of %s: %w", merged.Issue, err)
	}
	if own == nil || own.Number != merged.Number || !e.sameRepository(own.Repo, merged.Repo) {
		return nil
	}
	return e.queueOtherTaskCloses(ctx, tx, merged, issue)
}

func (e *Engine) stackedMergeOfRun(ctx context.Context, tx pgx.Tx, issue, branch string) (*record.PullRequest, error) {
	own, err := e.store.MergeRunPullRequestRow(ctx, tx, issue)
	if err != nil {
		return nil, fmt.Errorf("read the merge pull request of %s: %w", issue, err)
	}
	if own == nil || own.State != record.PullRequestMerged || !own.MergedIntoIssueBase || own.Branch != branch {
		return nil, nil
	}
	return own, nil
}

func (e *Engine) closeOtherTasksOnceCarried(ctx context.Context, tx pgx.Tx, issue record.Issue, branch string, path stackedCheckPath) error {
	if path.carrier == nil {
		return nil
	}
	own, err := e.stackedMergeOfRun(ctx, tx, issue.Key, branch)
	if err != nil || own == nil {
		return err
	}
	return e.queueOtherTaskCloses(ctx, tx, *own, issue)
}

func (e *Engine) queueOtherTaskCloses(ctx context.Context, tx pgx.Tx, merged record.PullRequest, issue record.Issue) error {
	prs, err := e.store.TaskPullRequestRows(ctx, tx, merged.Issue)
	if err != nil {
		return fmt.Errorf("read the pull requests of the tasks of %s: %w", merged.Issue, err)
	}
	var open []int
	for _, pr := range prs {
		if pr.State == record.PullRequestOpen && pr.Task != "" && (pr.Number != merged.Number || !e.sameRepository(pr.Repo, merged.Repo)) {
			open = append(open, pr.Number)
		}
	}
	if len(open) == 0 {
		return nil
	}
	return e.enqueue(ctx, tx, issue.Key, record.TaskPullRequestsClose{Generation: issue.Generation, Numbers: open,
		Comment: fmt.Sprintf("Merged in #%d.", merged.Number)})
}

func (e *Engine) basePullRequestRow(ctx context.Context, tx pgx.Tx, repo, key, branch string) (*record.PullRequest, error) {
	pr, err := e.store.PullRequestRowOnBranch(ctx, tx, key, branch)
	if err != nil || pr == nil {
		return nil, err
	}
	return e.ownPullRequest(ctx, tx, pr, repo)
}

func (e *Engine) stackedBaseRow(ctx context.Context, tx pgx.Tx, repo, branch string, mergedAt time.Time) (*record.PullRequest, error) {
	recorded, err := e.pullRequestRowsOnBranchInEveryState(ctx, tx, repo, branch)
	if err != nil {
		return nil, err
	}
	var carrier *record.PullRequest
	for at := range recorded {
		row := &recorded[at]
		if row.State != record.PullRequestMerged || row.Base == "" || !row.MergedAt.After(mergedAt) {
			continue
		}
		if carrier == nil || row.MergedAt.Before(carrier.MergedAt) {
			carrier = row
		}
	}
	if carrier != nil {
		return carrier, nil
	}
	if key, named := claim.BranchIssue(branch); named {
		own, err := e.basePullRequestRow(ctx, tx, repo, key, branch)
		if err != nil {
			return nil, err
		}
		if own != nil && !mergedWithNoBase(own) {
			return own, nil
		}
	}
	for at := range recorded {
		if !mergedWithNoBase(&recorded[at]) {
			return &recorded[at], nil
		}
	}
	return nil, nil
}

func mergedWithNoBase(pr *record.PullRequest) bool {
	return pr.State == record.PullRequestMerged && pr.Base == ""
}

func (e *Engine) laterMergeOf(ctx context.Context, tx pgx.Tx, repo, branch string, after time.Time) (*record.PullRequest, error) {
	recorded, err := e.pullRequestRowsOnBranchInEveryState(ctx, tx, repo, branch)
	if err != nil {
		return nil, err
	}
	var next *record.PullRequest
	for at := range recorded {
		row := &recorded[at]
		if row.State != record.PullRequestMerged || row.Base == "" || !row.MergedAt.After(after) || row.Base != branch && claim.JoinedBranch(row.Base) == branch {
			continue
		}
		if next == nil || row.MergedAt.Before(next.MergedAt) {
			next = row
		}
	}
	return next, nil
}

// IssueBase is a branch, not the issue's base, that a pull request merged into (OtherIssueBase):
// the issue whose branch it is (pr's own issue for a join branch of its own key), and the first
// pull request the record holds of another issue on it in every state, nil where it holds none, as
// for a parent that has opened no pull request yet or for any join branch.
type IssueBase struct {
	Issue       string
	PullRequest *record.PullRequest
}

// OtherIssueBase judges whether pr's base holds no merge of pr's issue: another Legion issue's
// branch, or any join branch. The issue's own base is defaultBranch, the issue's default branch
// (record.Issue.DefaultBranch), where Legion creates every issue's branch (record.IssueBranch),
// and a merge into it is the issue's. Any other base is another issue's branch where the record
// holds a pull request of another issue on it in the same repository, regardless of state and of
// how the branch is spelled, so a merged or closed one counts as an open one does (the first in
// every state, IssueBase.PullRequest); or, with no such pull request, where its name is a branch
// Legion makes for an issue (claim.MadeBranchIssue: the issue's own branch, a task's branch, or the
// join branch of either) that names an issue other than pr's, whether or not that issue has a pull
// request yet and whether or not the record holds it: not closing keeps the work of the other tasks
// and tells the architect, where closing would lose it. A join branch of pr's own issue holds no
// merge of it either (claim.JoinedBranch): the daemon merges a join branch into the branch it was
// made of only when that task joins its needs, before anything merges into the join, so the change
// is not on the issue's base (stackedMergePath). A base of any other name, a Legion branch of pr's
// own issue that is no join branch or no Legion branch, holds the issue's merge. It returns nil
// where either branch name is unknown. It is the one judge of whether a merge holds no merge of the
// issue: merged records its answer on the merged pull request
// (record.PullRequest.MergedIntoIssueBase), which every later reader of that row reads, and the
// daemon's merge read asks it of each merged candidate GitHub answers.
func (e *Engine) OtherIssueBase(ctx context.Context, tx pgx.Tx, defaultBranch string, pr *record.PullRequest) (*IssueBase, error) {
	if pr.Base == "" || defaultBranch == "" || pr.Base == defaultBranch {
		return nil, nil
	}
	recorded, err := e.pullRequestRowsOnBranchInEveryState(ctx, tx, pr.Repo, pr.Base)
	if err != nil {
		return nil, err
	}
	for at := range recorded {
		if recorded[at].Issue != pr.Issue {
			return &IssueBase{Issue: recorded[at].Issue, PullRequest: &recorded[at]}, nil
		}
	}
	if key, named := claim.MadeBranchIssue(pr.Base); named && (key != pr.Issue || claim.JoinedBranch(pr.Base) != pr.Base) {
		return &IssueBase{Issue: key}, nil
	}
	return nil, nil
}

type stackedCheckPath struct {
	carrier   *record.PullRequest
	waitFor   string
	after     time.Time
	older     bool
	unordered bool
	stranded  *record.PullRequest
}

func (e *Engine) stackedMergePath(ctx context.Context, tx pgx.Tx, pr *record.PullRequest) (stackedCheckPath, error) {
	var reached time.Time
	for pr.Base != "" && !pr.MergedAt.IsZero() {
		if !pr.MergedIntoIssueBase {
			return stackedCheckPath{carrier: pr}, nil
		}
		if joined := claim.JoinedBranch(pr.Base); joined != pr.Base {
			if joined != pr.Branch {
				return stackedCheckPath{stranded: pr}, nil
			}
			if reached.IsZero() {
				reached = pr.MergedAt
			}
			next, err := e.laterMergeOf(ctx, tx, pr.Repo, pr.Branch, reached)
			if err != nil {
				return stackedCheckPath{}, err
			}
			if next == nil {
				return stackedCheckPath{waitFor: pr.Branch, after: reached}, nil
			}
			pr = next
			continue
		}
		next, err := e.stackedBaseRow(ctx, tx, pr.Repo, pr.Base, pr.MergedAt)
		if err != nil {
			return stackedCheckPath{}, err
		}
		if next == nil || next.State != record.PullRequestMerged {
			return stackedCheckPath{waitFor: pr.Base, after: pr.MergedAt}, nil
		}
		if !next.MergedAt.IsZero() && next.MergedAt.Before(pr.MergedAt) {
			return stackedCheckPath{waitFor: pr.Base, after: pr.MergedAt, older: true}, nil
		}
		if !next.MergedAt.After(pr.MergedAt) {
			return stackedCheckPath{waitFor: pr.Base, after: pr.MergedAt, unordered: true}, nil
		}
		reached, pr = pr.MergedAt, next
	}
	return stackedCheckPath{}, nil
}

func (e *Engine) openStackedChecks(ctx context.Context, tx pgx.Tx, project string, merged *record.PullRequest) error {
	if merged.Branch == "" || merged.Base == "" || merged.MergedAt.IsZero() {
		return nil
	}
	if err := e.closeOtherTasksCarriedBy(ctx, tx, merged); err != nil {
		return err
	}
	bases, err := e.stackedBasesCarriedBy(ctx, tx, merged)
	if err != nil {
		return err
	}
	for _, base := range bases {
		waits, err := e.stackedCheckWaitsOn(ctx, tx, project, merged.Repo, base)
		if err != nil {
			return err
		}
		for _, wait := range waits {
			if !merged.MergedAt.After(wait.After) {
				continue
			}
			issue, err := e.store.Issue(ctx, tx, wait.Issue)
			if err != nil {
				return err
			}
			if !e.checkCanOpen(issue, project, merged.Repo) {
				continue
			}
			if wait.Base != merged.Branch {
				if err := e.readStackedCarry(ctx, tx, *issue, wait, merged); err != nil {
					return err
				}
				continue
			}
			if err := e.carryWait(ctx, tx, *issue, wait, merged); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) stackedCheckWaitsOn(ctx context.Context, tx pgx.Tx, project, repo, base string) ([]record.StackedCheckWait, error) {
	repos := []string{repo}
	if other, ok := e.cfg.RepositoryRenames.Partner(repo); ok {
		repos = append(repos, other.String())
	}
	var waits []record.StackedCheckWait
	for _, repo := range repos {
		on, err := e.store.StackedCheckWaits(ctx, tx, project, repo, base)
		if err != nil {
			return nil, err
		}
		waits = appendWaits(waits, on)
	}
	return waits, nil
}

func appendWaits(waits, more []record.StackedCheckWait) []record.StackedCheckWait {
	for _, wait := range more {
		if !slices.ContainsFunc(waits, func(held record.StackedCheckWait) bool {
			return held.Issue == wait.Issue && held.Branch == wait.Branch && held.Base == wait.Base && held.After.Equal(wait.After)
		}) {
			waits = append(waits, wait)
		}
	}
	return waits
}

func (e *Engine) checkCanOpen(issue *record.Issue, project, repo string) bool {
	return issue != nil && issue.Project == project && StackedWaitsCanOpen(*issue) && e.sameRepository(issue.GitHubRepo, repo)
}

// StackedWaitsCanOpen distinguishes a close from a park, which also leaves the phase at done.
// It checks the issue, not whether any particular wait still stands.
func StackedWaitsCanOpen(issue record.Issue) bool {
	return issue.Phase == phase.Done && issue.Status == record.DoneStatus
}

func (e *Engine) carryWait(ctx context.Context, tx pgx.Tx, issue record.Issue, wait record.StackedCheckWait, merged *record.PullRequest) error {
	path, err := e.stackedMergePath(ctx, tx, merged)
	if err != nil {
		return err
	}
	if path.stranded != nil {
		if err := e.store.SetStackedCheckWait(ctx, tx, wait.Issue, wait.Branch, "", time.Time{}); err != nil {
			return err
		}
		return e.strandedNotice(ctx, tx, issue, wait.Branch, path.stranded)
	}
	if path.carrier == nil && (path.waitFor == "" || path.waitFor == merged.Branch && path.after.Equal(merged.MergedAt)) {
		return nil
	}
	wait.Base, wait.After = path.waitFor, path.after
	if err := e.store.SetStackedCheckWait(ctx, tx, wait.Issue, wait.Branch, wait.Base, wait.After); err != nil {
		return err
	}
	if path.carrier == nil {
		return e.carryIfAlreadyMerged(ctx, tx, issue, wait)
	}
	wake := false
	if !claim.IsTreeRoot(issue.Key, issue.Tree) {
		if wake, err = record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil {
			return err
		}
	}
	return e.openCheck(ctx, tx, issue, e.carriedMerge(issue, *path.carrier), wake)
}

func (e *Engine) carryIfAlreadyMerged(ctx context.Context, tx pgx.Tx, issue record.Issue, wait record.StackedCheckWait) error {
	base := wait.Base
	key, ok := claim.BranchIssue(base)
	if !ok {
		return nil
	}
	owner, err := e.store.Issue(ctx, tx, key)
	if err != nil || owner == nil {
		return err
	}
	merged, err := e.store.MergeRunPullRequestRow(ctx, tx, key)
	if err != nil || merged == nil || merged.State != record.PullRequestMerged || merged.MergedIntoIssueBase ||
		merged.Base != owner.DefaultBranch || merged.Branch == base || !merged.MergedAt.After(wait.After) ||
		!e.sameRepository(issue.GitHubRepo, merged.Repo) {
		return err
	}
	bases, err := e.stackedBasesCarriedBy(ctx, tx, merged)
	if err != nil || !slices.Contains(bases, base) {
		return err
	}
	return e.readStackedCarry(ctx, tx, issue, wait, merged)
}

func (e *Engine) carryStandingWaits(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	repos := []string{issue.GitHubRepo}
	if other, ok := e.cfg.RepositoryRenames.Partner(issue.GitHubRepo); ok {
		repos = append(repos, other.String())
	}
	var waits []record.StackedCheckWait
	for _, repo := range repos {
		of, err := e.store.StackedCheckWaitsOf(ctx, tx, issue.Key, repo)
		if err != nil {
			return err
		}
		waits = appendWaits(waits, of)
	}
	for _, wait := range waits {
		next, err := e.laterMergeOf(ctx, tx, issue.GitHubRepo, wait.Base, wait.After)
		if err != nil {
			return err
		}
		if next == nil {
			err = e.carryIfAlreadyMerged(ctx, tx, issue, wait)
		} else {
			err = e.carryWait(ctx, tx, issue, wait, next)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) stackedBasesCarriedBy(ctx context.Context, tx pgx.Tx, merged *record.PullRequest) ([]string, error) {
	bases := []string{merged.Branch}
	if merged.MergedIntoIssueBase || merged.Issue == "" {
		return bases, nil
	}
	issue, err := e.store.Issue(ctx, tx, merged.Issue)
	if err != nil || issue == nil || merged.Base != issue.DefaultBranch {
		return bases, err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return bases, err
	}
	merging, ok := stored.MergingTask()
	if !ok {
		return bases, nil
	}
	if task, holds := stored.TaskOfBranch(*issue, merged.Repo, merged.Branch); !holds || task != merging {
		return bases, nil
	}
	seen := map[string]bool{merged.Branch: true}
	for _, task := range stored.Tasks {
		if branch := task.BranchOf(issue.Key); !seen[branch] {
			seen[branch] = true
			bases = append(bases, branch)
		}
	}
	return bases, nil
}

func (e *Engine) readStackedCarry(ctx context.Context, tx pgx.Tx, issue record.Issue, wait record.StackedCheckWait, merged *record.PullRequest) error {
	base := wait.Base
	commit, why, err := e.waitingMergeCommit(ctx, tx, merged.Repo, wait)
	if err != nil {
		return err
	}
	switch {
	case commit == "":
		return e.tellUnshownCarry(ctx, tx, issue, wait, merged.Repo, merged.Number, why)
	case merged.HeadSHA == "":
		return e.tellUnshownCarry(ctx, tx, issue, wait, merged.Repo, merged.Number,
			fmt.Sprintf("the record holds no head of %s at its merge, so there is nothing to compare", prName(merged.Repo, merged.Number)))
	}
	read := record.StackedCarryRead{Repo: merged.Repo, Branch: wait.Branch, Base: base, After: wait.After,
		Commit: commit, Number: merged.Number, Head: merged.HeadSHA}
	if waiting, err := e.store.StackedCarryReadWaiting(ctx, tx, issue.Key, read); err != nil || waiting {
		return err
	}
	e.logOnCommit(ctx, "workflow: a stacked check waits on a branch of another task; GitHub is asked whether the head of the task that merges holds its change",
		"issue", issue.Key, "base", base, "commit", commit, "pullRequest", merged.Number, "head", merged.HeadSHA)
	return e.enqueue(ctx, tx, issue.Key, read)
}

func (e *Engine) waitingMergeCommit(ctx context.Context, tx pgx.Tx, repo string, wait record.StackedCheckWait) (string, string, error) {
	base := wait.Base
	repos := []string{repo}
	if other, ok := e.cfg.RepositoryRenames.Partner(repo); ok {
		repos = append(repos, other.String())
	}
	var merges []record.PullRequest
	for _, repo := range repos {
		on, err := e.store.StackedMergesOnBase(ctx, tx, repo, base)
		if err != nil {
			return "", "", err
		}
		merges = append(merges, on...)
	}
	var ownCommit string
	owned, ambiguous := false, false
	for _, merge := range merges {
		if merge.Issue != wait.Issue || merge.Branch != wait.Branch || !merge.MergedAt.Equal(wait.After) {
			continue
		}
		switch {
		case merge.MergeSHA == "" || owned && merge.MergeSHA != ownCommit:
			ambiguous = true
		case !owned:
			ownCommit = merge.MergeSHA
		}
		owned = true
	}
	switch {
	case ambiguous:
		return "", fmt.Sprintf("the record holds no one merge commit of %s's merge into `%s` at %s, so there is nothing to compare",
			wait.Issue, base, wait.After.UTC().Format(time.RFC3339)), nil
	case owned:
		return ownCommit, "", nil
	}
	var newest time.Time
	var commits []string
	unrecorded := false
	for _, merge := range merges {
		if merge.MergedAt.IsZero() || merge.MergedAt.After(wait.After) || merge.MergedAt.Before(newest) {
			continue
		}
		if merge.MergedAt.After(newest) {
			newest, commits, unrecorded = merge.MergedAt, nil, false
		}
		switch {
		case merge.MergeSHA == "":
			unrecorded = true
		case !slices.Contains(commits, merge.MergeSHA):
			commits = append(commits, merge.MergeSHA)
		}
	}
	switch {
	case newest.IsZero():
		return "", fmt.Sprintf("the record holds no merge into `%s` at or before %s, so there is nothing to compare", base, wait.After.UTC().Format(time.RFC3339)), nil
	case unrecorded:
		return "", fmt.Sprintf("the record holds a merge into `%s` at %s with no merge commit, so there is nothing to compare", base, newest.UTC().Format(time.RFC3339)), nil
	case len(commits) > 1:
		return "", fmt.Sprintf("the record holds more than one merge into `%s` at %s, so Legion cannot tell which holds the change", base, newest.UTC().Format(time.RFC3339)), nil
	}
	return commits[0], "", nil
}

func (e *Engine) stackedCarryRead(ctx context.Context, tx pgx.Tx, fact intake.StackedCarryReadDone) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if issue == nil || !e.checkCanOpen(issue, issue.Project, fact.Repo) {
		e.logOnCommit(ctx, "workflow: a stacked carry read is of an issue whose check no merge can open now; it changes nothing",
			"issue", fact.Issue, "base", fact.Base, "pullRequest", fact.Number)
		return intake.Result{}, nil
	}
	waits, err := e.stackedCheckWaitsOn(ctx, tx, issue.Project, fact.Repo, fact.Base)
	if err != nil {
		return intake.Result{}, err
	}
	at := slices.IndexFunc(waits, func(wait record.StackedCheckWait) bool {
		return wait.Issue == fact.Issue && wait.Branch == fact.Branch && wait.After.Equal(fact.After)
	})
	if at < 0 {
		e.logOnCommit(ctx, "workflow: a stacked carry read found the wait it was asked for moved or spent; it changes nothing",
			"issue", fact.Issue, "base", fact.Base, "after", fact.After, "pullRequest", fact.Number)
		return intake.Result{}, nil
	}
	wait := waits[at]
	carrier, err := e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	var why string
	switch {
	case fact.Unread != "":
		why = "the read of GitHub's compare of " + fact.Commit + " with " + fact.Head + " failed: " + fact.Unread
	case fact.Status != "ahead" && fact.Status != "identical":
		why = fmt.Sprintf("GitHub's compare of %s, the merge on `%s` the check waits from, with %s, the head of %s at its merge, is %q", fact.Commit, fact.Base, fact.Head,
			prName(fact.Repo, fact.Number), fact.Status)
	case carrier == nil || carrier.State != record.PullRequestMerged || carrier.HeadSHA != fact.Head:
		why = fmt.Sprintf("the record no longer holds %s merged at the head %s", prName(fact.Repo, fact.Number), fact.Head)
	default:
		e.logOnCommit(ctx, "workflow: GitHub shows the head of the task that merges holding a stacked change; its merge carries the wait",
			"issue", fact.Issue, "base", fact.Base, "commit", fact.Commit, "pullRequest", fact.Number, "status", fact.Status)
		return intake.Result{}, e.carryWait(ctx, tx, *issue, wait, carrier)
	}
	return intake.Result{}, e.tellUnshownCarry(ctx, tx, *issue, wait, fact.Repo, fact.Number, why)
}

func (e *Engine) tellUnshownCarry(ctx context.Context, tx pgx.Tx, issue record.Issue, wait record.StackedCheckWait, repo string, number int, why string) error {
	path := stackedCheckPath{waitFor: wait.Base}
	reason := fmt.Sprintf("The change of %s's pull request on `%s` waits on `%s`, and the merge of pull request %s into the default branch `%s` is not shown to hold it: %s.",
		issue.Key, wait.Branch, wait.Base, prName(repo, number), issue.DefaultBranch, why) + stackedDefaultBranchClause(issue.DefaultBranch, path, e.checkRole() != "")
	if e.checkRole() != "" {
		reason += stackedCheckClause(issue.DefaultBranch, path)
	}
	e.logOnCommit(ctx, "workflow: the merge of the task that merges is not shown to hold a stacked change; the check still waits on its branch",
		"issue", issue.Key, "branch", wait.Branch, "base", wait.Base, "pullRequest", number, "why", why)
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.PRMergedIntoBaseNotice, Role: claim.RoleArchitect, Reason: reason})
}

func (e *Engine) closeOtherTasksCarriedBy(ctx context.Context, tx pgx.Tx, merged *record.PullRequest) error {
	if merged.MergedIntoIssueBase {
		return nil
	}
	repos := []string{merged.Repo}
	if other, ok := e.cfg.RepositoryRenames.Partner(merged.Repo); ok {
		repos = append(repos, other.String())
	}
	seen := map[string]bool{merged.Branch: true}
	for frontier := []string{merged.Branch}; len(frontier) > 0; {
		base := frontier[0]
		frontier = frontier[1:]
		for _, repo := range repos {
			stacked, err := e.store.StackedMergesOnBase(ctx, tx, repo, base)
			if err != nil {
				return err
			}
			for at := range stacked {
				pr := &stacked[at]
				if !seen[pr.Branch] {
					seen[pr.Branch] = true
					frontier = append(frontier, pr.Branch)
				}
				path, err := e.stackedMergePath(ctx, tx, pr)
				if err != nil {
					return err
				}
				if path.carrier == nil || !e.samePullRequest(*path.carrier, *merged) {
					continue
				}
				issue, err := e.store.Issue(ctx, tx, pr.Issue)
				if err != nil {
					return err
				}
				if issue == nil {
					continue
				}
				if err := e.closeOtherTasksOnceCarried(ctx, tx, *issue, pr.Branch, path); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (e *Engine) tellBaseMerged(ctx context.Context, tx pgx.Tx, merged record.PullRequest) error {
	stacked, err := e.store.OpenPullRequestsOnBase(ctx, tx, merged.Repo, merged.Branch)
	if err != nil {
		return err
	}
	for _, open := range stacked {
		own, err := e.ownPullRequest(ctx, tx, &open, merged.Repo)
		if err != nil {
			return err
		}
		if own == nil {
			continue
		}
		if err := e.notice(ctx, tx, own.Issue, record.Notice{Kind: record.BaseMergedNotice, Role: claim.RoleArchitect,
			Reason: fmt.Sprintf("pull request #%d of %s merged at %s, and pull request #%d of %s is still based on its branch %s",
				merged.Number, merged.Issue, merged.MergeSHA, own.Number, own.Issue, merged.Branch)}); err != nil {
			return err
		}
	}
	return nil
}

func otherIssueBaseReason(issue record.Issue, pr *record.PullRequest, path stackedCheckPath, checksProduction bool) string {
	joined := claim.JoinedBranch(pr.Base)
	join := joined != pr.Base
	where := func() string {
		switch {
		case join && joined == pr.Branch:
			return stackedBaseMergeClause(issue.DefaultBranch, pr.Branch)
		case join:
			return stackedJoinClause(issue.DefaultBranch, pr)
		}
		return ""
	}
	if pr.Linked && issue.Phase != phase.Done {
		reason := fmt.Sprintf("Pull request %s, which %s links, merged into `%s`. The merge of a linked pull request holds the issue's close no longer, so the close of %s is judged again.",
			prName(pr.Repo, pr.Number), issue.Key, pr.Base, issue.Key)
		if join {
			reason += where()
		} else {
			reason += fmt.Sprintf(" The change reaches the default branch only through the merge of `%s`, directly or through later base merges.", pr.Base)
		}
		if checksProduction {
			reason += " This merge opens no production check of its own."
		}
		return reason
	}
	reason := fmt.Sprintf("Pull request #%d merged into `%s`. This merge closes nothing and moves no phase.", pr.Number, pr.Base)
	if join {
		reason += where()
	} else {
		reason += stackedBaseMergeClause(issue.DefaultBranch, pr.Base)
	}
	if issue.Phase == phase.Done {
		return reason + " The issue was already done before this merge. Do not write its status."
	}
	if !join || joined == pr.Branch && path.stranded != nil {
		reason += stackedDefaultBranchClause(issue.DefaultBranch, path, checksProduction)
	}
	if checksProduction {
		reason += stackedCheckClause(issue.DefaultBranch, path)
	}
	return reason + " " + mergeEndingOf(pr.Base, claim.IsTreeRoot(issue.Key, issue.Tree)).words()
}

func stackedBaseMergeClause(defaultBranch, base string) string {
	return fmt.Sprintf(" The change reaches the default branch `%s` only with the merge of `%s`, directly or through later base merges.", defaultBranch, base)
}

func stackedJoinClause(defaultBranch string, stranded *record.PullRequest) string {
	joined := claim.JoinedBranch(stranded.Base)
	return fmt.Sprintf(" The change is on `%s`, the join branch of `%s`, which %s merged into, and nothing Legion records merges the join into `%s` again unless the task's join row runs again (a retry, a repair or a later join), so Legion counts no merge it records as carrying the change to `%s` or to the default branch `%s`.",
		stranded.Base, joined, prName(stranded.Repo, stranded.Number), joined, joined, defaultBranch)
}

func stackedDefaultBranchClause(defaultBranch string, path stackedCheckPath, checksProduction bool) string {
	switch {
	case path.stranded != nil:
		return stackedJoinClause(defaultBranch, path.stranded)
	case path.carrier != nil && !checksProduction:
		return fmt.Sprintf(" The change reached `%s` through pull request #%d's merge.", path.carrier.Base, path.carrier.Number)
	case path.older:
		return fmt.Sprintf(" The change will not reach the default branch `%s` through the recorded merge of `%s`: that branch merged before it received the change.",
			defaultBranch, path.waitFor)
	case path.unordered:
		return fmt.Sprintf(" Legion does not count the recorded merge of `%s` as carrying the change to the default branch `%s`: Legion cannot tell whether its recorded merge came before or after this merge (both merged in the same second or no merge time was recorded).",
			path.waitFor, defaultBranch)
	case path.waitFor != "" && !checksProduction:
		return fmt.Sprintf(" A later merge of `%s` can carry the change to the default branch `%s`, directly or through later base merges.", path.waitFor, defaultBranch)
	case path.carrier == nil && path.waitFor == "":
		return fmt.Sprintf(" Legion cannot confirm that this change reaches the default branch `%s` through the recorded merges.", defaultBranch)
	}
	return ""
}

const strandedCheckWords = " No production check opens or waits for this change."

func stackedCheckClause(defaultBranch string, path stackedCheckPath) string {
	switch {
	case path.stranded != nil:
		return strandedCheckWords
	case path.carrier != nil:
		return fmt.Sprintf(" The production check uses pull request #%d's merge into `%s`.", path.carrier.Number, path.carrier.Base)
	case path.older || path.unordered:
		return fmt.Sprintf(" The production check waits for a later merge of `%s` that reaches `%s` or a branch that is not another issue's, directly or through later base merges.", path.waitFor, defaultBranch)
	case path.waitFor != "":
		return fmt.Sprintf(" The production check waits for `%s` to merge into `%s` or a branch that is not another issue's, directly or through later base merges.", path.waitFor, defaultBranch)
	default:
		return ""
	}
}

func (e *Engine) strandedNotice(ctx context.Context, tx pgx.Tx, issue record.Issue, branch string, stranded *record.PullRequest) error {
	reason := fmt.Sprintf("The change of %s's pull request on `%s` went on with the merge of pull request %s into `%s`.",
		issue.Key, branch, prName(stranded.Repo, stranded.Number), stranded.Base) + stackedJoinClause(issue.DefaultBranch, stranded)
	if e.checkRole() != "" {
		reason += strandedCheckWords
	}
	e.logOnCommit(ctx, "workflow: a stacked change is on a join branch, so no production check opens or waits for it",
		"issue", issue.Key, "branch", branch, "pullRequest", stranded.Number, "joinBranch", stranded.Base)
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.PRMergedIntoBaseNotice, Role: claim.RoleArchitect, Reason: reason})
}

func (e *Engine) closeMerged(ctx context.Context, tx pgx.Tx, s TaskScope, pr, applied *record.PullRequest) ([]heldLink, error) {
	if !s.awaitsMerge() {
		return nil, nil
	}
	return e.takeMerge(ctx, tx, s, pr, applied)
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
	if _, err := e.keepMergeOfRun(ctx, tx, &s.issue, *merge); err != nil {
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
	merging, err := e.closingMerge(ctx, tx, *pr)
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

func (e *Engine) closingMerge(ctx context.Context, tx pgx.Tx, closed record.PullRequest) (*record.PullRequest, error) {
	if closed.Task == "" {
		return nil, nil
	}
	own, err := e.store.MergeRunPullRequestRow(ctx, tx, closed.Issue)
	if err != nil || own == nil || own.State != record.PullRequestMerged || own.Task == closed.Task ||
		e.samePullRequest(*own, closed) {
		return nil, err
	}
	if own.MergedIntoIssueBase {
		path, err := e.stackedMergePath(ctx, tx, own)
		if err != nil || path.carrier == nil {
			return nil, err
		}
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
	if err != nil || pr == nil {
		return intake.Result{}, err
	}
	read := record.MergeQueueRead{Repo: pr.Repo, Number: fact.Number, Head: fact.HeadSHA}
	issue, _, why, err := MergingAt(ctx, e.store, tx, pr.Issue, read.RepoOf, read.Number, read.Head)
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
		if fact.Merge != nil {
			logRemoval("workflow: a pull request in merging left the merge queue by its merge, which the event reports; the merge is applied, and nothing is read", 0, "mergeCommit", fact.Merge.MergeSHA)
			return e.merged(ctx, tx, *fact.Merge)
		}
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
	issue, _, why, err := MergingAt(ctx, e.store, tx, fact.Issue, removal.RepoOf, removal.Number, removal.Head)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if why != "" {
		e.logOnCommit(ctx, "workflow: the merge-queue read finished after the issue left merging at that head; the merger is not told",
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

// MergingAt reads in tx what the merging rule judges issue key by: the issue, whether its tree
// lingers (record.TreeLingers) and the pull request whose merge is judged: the pull request of its
// merge, the task that merges, which the merger merges and the merge queue holds, the one the
// merger's run names where that task's place has a run, ended or not, and the one the record ranks
// where it has none (record.Store.MergeRunPullRequestRow), and where that is not repo#number, a
// linked pull request of the issue (PullRequestRowByNumber). repoOf names the repository of the
// pull request number names, given the issue's own (record.Issue.GitHubRepo): the RepoOf of the
// merge-queue row its caller writes or runs (record.MergeQueueRead.RepoOf,
// MergeQueueRemoval.RepoOf). It returns the issue and that pull request, with why the workflow no
// longer works the issue's merging phase at head of pull request number (leftMergingAt), "" while
// it does. An issue the record does not hold is a nil issue, no pull request and no reason. The
// facts that write the read and the merger's message (dequeued, mergeQueueReadDone) and the
// daemon's outbox rows that read the pull request and deliver the message read the issue through
// this one read, so all four judge it from the same records. It is exported for those outbox rows
// (the daemon's mergingAt). The pull request is its row alone: no caller writes it back, and none
// reads what it remembers of its settled heads.
func MergingAt(ctx context.Context, store record.Store, tx pgx.Tx, key string, repoOf func(issueRepo string) string, number int, head string) (*record.Issue, *record.PullRequest, string, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return nil, nil, "", err
	}
	lingers, err := record.TreeLingers(ctx, store, tx, issue.Tree)
	if err != nil {
		return nil, nil, "", err
	}
	repo := repoOf(issue.GitHubRepo)
	names := func(pr *record.PullRequest) bool {
		return pr != nil && pr.Number == number && strings.EqualFold(pr.Repo, repo)
	}
	pr, err := store.MergeRunPullRequestRow(ctx, tx, key)
	if err != nil {
		return nil, nil, "", err
	}
	if !names(pr) {
		linked, err := store.PullRequestRowByNumber(ctx, tx, repo, number)
		if err != nil {
			return nil, nil, "", err
		}
		if linked != nil && linked.Issue == key && linked.Linked {
			pr = linked
		}
	}
	return issue, pr, leftMergingAt(*issue, lingers, pr, repo, number, head), nil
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
