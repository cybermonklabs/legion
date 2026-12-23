package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// NoRecordedPullRequestLine is the line that names a checks settlement dropped because no pull
// request the daemon records matches its repository and number (checks): a settlement that
// reaches the engine with no record, one the daemon applies with no stream position. A settlement
// a durable consumer delivers for a pull request the daemon does not record is kept for the path
// that records it (intake's kept.go) and is not dropped; one whose pull request no path records
// within the kept facts' bound is deleted, and the deletion pass counts it
// (intake.Consumers.DeleteExpiredKeptFacts).
const NoRecordedPullRequestLine = "workflow: a checks settlement was dropped: no pull request is recorded for it"

func (e *Engine) checks(ctx context.Context, tx pgx.Tx, fact intake.PullRequestChecks, woken []claim.Token) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	if pr == nil {
		e.logDroppedSettlement(ctx, fact, NoRecordedPullRequestLine)
		return intake.Result{}, nil
	}
	candidate := settlementCandidate(fact)
	told := settledViewOf(*pr)
	settled, applied := classify.ApplyCheckSettlement(*pr, candidate)
	if !applied {
		e.logUnappliedSettlement(ctx, fact, *pr, candidate)
		if pr.Run != nil {
			*pr = settled
			if err := e.store.PutPullRequest(ctx, tx, *pr); err != nil {
				return intake.Result{}, err
			}
		}
		return intake.Result{}, nil
	}
	*pr = settled
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.tellChecks(ctx, tx, pr, told, woken, fact.StatusesUnread)
}

func settlementCandidate(fact intake.PullRequestChecks) classify.SettlementCandidate {
	return classify.SettlementCandidate{Head: fact.HeadSHA, CheckRuns: fact.CheckRuns, Generation: fact.Generation, Snapshot: fact.Snapshot,
		Failing: fact.Failing, Cancelled: fact.Cancelled, Concluded: fact.Concluded, Statuses: fact.Statuses}
}

func (e *Engine) logUnappliedSettlement(ctx context.Context, fact intake.PullRequestChecks, pr record.PullRequest, candidate classify.SettlementCandidate) {
	stood, stands := classify.SettlementFor(pr, candidate)
	if !stands {
		e.logDroppedSettlement(ctx, fact, "workflow: a checks settlement stands for no head the record holds",
			"recorded_head", pr.HeadSHA, "checked_head", pr.CheckedHead, "head_run_open", pr.Run != nil, "issue", pr.Issue)
		return
	}
	switch classified := classify.ClassifySettlement(stood, candidate); classified {
	case classify.SettlementStale, classify.SettlementConflict:
		e.logDroppedSettlement(ctx, fact, "workflow: a checks settlement of the head was not applied",
			"classification", string(classified), "recorded_generation", stood.Generation, "recorded_snapshot", stood.Snapshot, "issue", pr.Issue)
	}
}

func (e *Engine) logDroppedSettlement(ctx context.Context, fact intake.PullRequestChecks, msg string, args ...any) {
	identity := fact.Identity()
	args = append(identity.Attributes(), args...)
	pg.OnCommit(ctx, func() {
		if e.droppedSettlements.Add(identity) {
			e.log.Info(msg, args...)
		}
	})
}

const conflictConfirmWait = time.Minute

// MergeStateReadLine is the line mergeability writes, once its fact commits, for each read of a
// pull request's merge state whose pull request the record holds: whatever GitHub answered -
// clean, a conflict or `unknown` - and whatever the engine then decides of it, a read it drops for
// a head the record has left or for being older than the read the record holds included. It names
// the issue, the repository and the pull request; the head GitHub answered for (head) and the one
// the record stands at (recordedHead); the base branch GitHub named, else the record's (base); the
// base commit GitHub's answer names (baseSha, intake.PullRequestMergeability.BaseSHA), empty where
// it names none; GitHub's mergeability and merge state; and the moment the reader had the answer
// in hand (readAt), zero for a fact that carries none. The base commit is the one the answer names,
// not one GitHub says it computed the mergeability against (record.ConflictRead).
//
// A line is a read whose fact committed, not every call made to GitHub: a read whose fact rolled
// back writes none, and its caller reads again; a fact applied again under an event id already
// applied writes none, since no handler runs for it; a read of a pull request the record does not
// hold writes none; and a fact minted by something that read no GitHub - a test's - writes one all
// the same.
const MergeStateReadLine = "workflow: GitHub's merge state of a pull request was read"

func (e *Engine) mergeability(ctx context.Context, tx pgx.Tx, fact intake.PullRequestMergeability) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil {
		return intake.Result{}, err
	}
	base := pr.Base
	if fact.Base != "" {
		base = fact.Base
	}
	e.logOnCommit(ctx, MergeStateReadLine,
		"issue", pr.Issue, "repo", pr.Repo, "pullRequest", pr.Number, "head", fact.HeadSHA, "recordedHead", pr.HeadSHA,
		"base", base, "baseSha", fact.BaseSHA, "mergeable", string(fact.Mergeable), "mergeState", string(fact.MergeState), "readAt", fact.ReadAt)
	if fact.HeadSHA != pr.HeadSHA {
		e.logOnCommit(ctx, "workflow: GitHub's merge state answered for a head the record does not hold; the read is dropped",
			"issue", pr.Issue, "pullRequest", pr.Number, "answered", fact.HeadSHA, "head", pr.HeadSHA,
			"mergeable", string(fact.Mergeable), "mergeState", string(fact.MergeState))
		return intake.Result{}, nil
	}
	if !fact.ReadAt.IsZero() && fact.ReadAt.Before(pr.StateReadAt) {
		e.logOnCommit(ctx, "workflow: GitHub's merge state answered before the read the record holds; the read is dropped",
			"issue", pr.Issue, "pullRequest", pr.Number, "head", pr.HeadSHA, "readAt", fact.ReadAt, "stateReadAt", pr.StateReadAt,
			"mergeable", string(fact.Mergeable), "mergeState", string(fact.MergeState))
		return intake.Result{}, nil
	}
	if fact.MergeState == record.MergeStateDraft && !pr.Draft && !fact.ReadAt.IsZero() && fact.ReadAt.Before(pr.DraftChangedAt) {
		e.logOnCommit(ctx, "workflow: GitHub's merge state answers draft from before the daemon recorded the pull request ready; the read is dropped",
			"issue", pr.Issue, "pullRequest", pr.Number, "head", pr.HeadSHA, "readAt", fact.ReadAt, "draftChangedAt", pr.DraftChangedAt,
			"mergeable", string(fact.Mergeable))
		return intake.Result{}, nil
	}
	readAt := fact.ReadAt
	if readAt.IsZero() {
		readAt = e.now()
	}
	prior := *pr
	conflicting, first, decide := pr.ConflictingHead, pr.ConflictRead, false
	switch fact.Mergeable {
	case record.MergeabilityConflicting:
		switch {
		case pr.State != record.PullRequestOpen:
		case conflicting == pr.HeadSHA:
			decide = true
		case first != nil && first.Head == pr.HeadSHA && first.Base == base:
			if readAt.Sub(first.At) >= conflictConfirmWait {
				conflicting, first, decide = pr.HeadSHA, nil, true
			}
		default:
			first = &record.ConflictRead{Head: pr.HeadSHA, Base: base, At: readAt}
			if err := e.enqueueAt(ctx, tx, pr.Issue, record.ConflictConfirm{Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA, FirstReadAt: readAt}, readAt.Add(conflictConfirmWait)); err != nil {
				return intake.Result{}, err
			}
			e.logOnCommit(ctx, "workflow: a conflict read waits for a second read",
				"issue", pr.Issue, "pullRequest", pr.Number, "head", pr.HeadSHA, "base", base, "readAt", readAt)
		}
	case record.MergeabilityMergeable:
		if conflicting == pr.HeadSHA {
			conflicting = ""
			if notice := pr.ConflictNotice; notice != nil && !notice.Delivered {
				pr.ConflictNotice = nil
			}
		}
		if first != nil {
			e.logOnCommit(ctx, "workflow: a second read did not confirm the conflict",
				"issue", pr.Issue, "pullRequest", pr.Number, "head", first.Head, "base", first.Base,
				"firstReadAt", first.At, "readAt", readAt, "mergeable", string(fact.Mergeable), "mergeState", string(fact.MergeState))
			first = nil
		}
	}
	stateReadAt := pr.StateReadAt
	if !fact.ReadAt.IsZero() {
		stateReadAt = fact.ReadAt
	}
	nulls, since := 0, time.Time{}
	if fact.Mergeable == record.MergeabilityUnknown {
		nulls, since = 1, stateReadAt
		if classify.NullMergeableStanding(*pr) {
			nulls, since = pr.NullMergeableReads+1, pr.NullMergeableSince
		}
	}
	if pr.Mergeability != fact.Mergeable || pr.MergeState != fact.MergeState || !classify.SameCount(pr.ReviewsRequested, fact.ReviewsRequested) ||
		pr.HeadChecks != fact.HeadChecks || pr.NullMergeableReads != nulls || !pr.NullMergeableSince.Equal(since) ||
		!pr.EvidenceReadAt.Equal(stateReadAt) || pr.Base != base || pr.BaseMoved != "" || pr.ConflictingHead != conflicting ||
		pr.ConflictRead != first || !stateReadAt.Equal(pr.StateReadAt) {
		pr.Mergeability, pr.MergeState, pr.ReviewsRequested, pr.HeadChecks = fact.Mergeable, fact.MergeState, fact.ReviewsRequested, fact.HeadChecks
		pr.NullMergeableReads, pr.NullMergeableSince, pr.EvidenceReadAt = nulls, since, stateReadAt
		pr.Base, pr.BaseMoved, pr.ConflictingHead, pr.ConflictRead, pr.StateReadAt = base, "", conflicting, first, stateReadAt
		if err := e.putPullRequest(ctx, tx, *pr); err != nil {
			return intake.Result{}, err
		}
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return intake.Result{}, err
	}
	issue, w := &s.issue, s.walk
	at, hold := s.standing()
	var reviewer record.PhaseRow
	if s.reviewRoundOpen() {
		reviewer, err = e.phaseRowOn(ctx, tx, *issue, w, claim.RoleReviewer)
		if err != nil {
			return intake.Result{}, err
		}
	}
	if decide {
		green := classify.GreenContexts(*pr)
		why := classify.ConflictNeedsMerge(at, hold, s.reviewerRunsAt(at), w.Line, pr, &reviewer, fact.Rules, green)
		if why != "" {
			var checks []string
			if why == record.ConflictCheckNotGreen {
				checks = classify.RequiredWithNoPass(fact.Rules, green)
			}
			if err := e.mergeForward(ctx, tx, s, pr, why, checks); err != nil {
				return intake.Result{}, err
			}
		} else {
			var required []string
			if fact.Rules != nil {
				required = fact.Rules.Required
			}
			e.logOnCommit(ctx, "workflow: a confirmed conflict needs no merge yet",
				"issue", pr.Issue, "pullRequest", pr.Number, "head", pr.HeadSHA, "base", base, "phase", at,
				"required", required, "green", green, "headChecks", pr.HeadChecks)
		}
		if err := e.tellConfirmedConflict(ctx, tx, s, pr); err != nil {
			return intake.Result{}, err
		}
	}
	if !s.reviewRoundOpen() {
		return intake.Result{}, nil
	}
	if fact.Mergeable == record.MergeabilityMergeable || decide && pr.HeadChecks == record.HeadChecksConcluded {
		if deferredReviewOf(reviewer, pr) != nil {
			return intake.Result{}, e.finishDeferredReview(ctx, tx, s, reviewer, pr, byMergeState)
		}
	}
	pulls, err := e.roundPullsAt(ctx, tx, s, pr)
	if err != nil {
		return intake.Result{}, err
	}
	_, err = e.settleRound(ctx, tx, s, reviewer, pulls, e.reviewRound(s.roundAt(), reviewer, e.withPull(pulls, prior)), byMergeState)
	return intake.Result{}, err
}

func settledChecks(pr record.PullRequest) string {
	return settledViewOf(pr).line()
}

type settledView struct {
	head     string
	shown    map[string]string
	runs     map[string]int64
	statuses string
}

func settledViewOf(pr record.PullRequest) settledView {
	if pr.CheckedHead == "" {
		return settledView{}
	}
	conclusions := make(map[string]record.RunConclusion, len(pr.CheckRuns)+len(pr.Failing)+len(pr.Cancelled))
	for _, run := range pr.CheckRuns {
		conclusions[run.Name] = record.RunSucceeded
		if run.Conclusion == record.RunSkipped {
			conclusions[run.Name] = record.RunSkipped
		}
	}
	for _, name := range pr.Cancelled {
		conclusions[name] = record.RunCancelled
	}
	for _, name := range pr.Failing {
		conclusions[name] = record.RunFailed
	}
	shown := make(map[string]string, len(conclusions))
	for name, conclusion := range conclusions {
		shown[name] = string(conclusion)
	}
	runs := make(map[string]int64, len(pr.CheckRuns))
	for _, run := range pr.CheckRuns {
		shown[run.Name] = shownAs(run, conclusions[run.Name])
		runs[run.Name] = run.ID
	}
	return settledView{head: pr.CheckedHead, shown: shown, runs: runs, statuses: namedStatuses(keptStatuses(pr, pr.CheckedHead))}
}

func (v settledView) line() string {
	if v.head == "" {
		return ""
	}
	if len(v.shown) == 0 {
		return "CI settled at " + v.head + " reporting no check" + v.statuses
	}
	return "CI settled at " + v.head + ": " + namedConclusions(v.shown) + v.statuses + skippedClause(v.shown)
}

func (v settledView) changesOnlySkippedRuns(told settledView) bool {
	if told.head == "" || v.head != told.head || v.statuses != told.statuses {
		return false
	}
	for name, word := range told.shown {
		if now, kept := v.shown[name]; !kept || now != word {
			return false
		}
	}
	skipped := false
	for name, word := range v.shown {
		_, said := told.shown[name]
		id, ran := v.runs[name]
		toldID, toldRan := told.runs[name]
		if said && ran == toldRan && id == toldID {
			continue
		}
		switch {
		case word == string(record.RunSkipped):
			skipped = true
		case !said:
			return false
		case word != "success" && word != string(record.RunSucceeded):
			return false
		}
	}
	return skipped
}

func headChecks(pr record.PullRequest) string {
	runs := classify.HeadRuns(pr)
	shown := make(map[string]string, len(runs))
	for _, run := range runs {
		shown[run.Name] = shownAs(run, run.Conclusion)
	}
	if len(shown) == 0 {
		return ""
	}
	var statuses []record.CommitStatus
	if classify.Settled(pr) {
		statuses = keptStatuses(pr, pr.HeadSHA)
	}
	return "GitHub reported on head " + pr.HeadSHA + ": " + namedConclusions(shown) + namedStatuses(statuses) + skippedClause(shown)
}

func shownAs(run record.AttemptRun, conclusion record.RunConclusion) string {
	if run.GitHubConclusion != "" && run.Conclusion == conclusion {
		return run.GitHubConclusion
	}
	return string(conclusion)
}

func namedConclusions(shown map[string]string) string {
	names := make([]string, 0, len(shown))
	for name := range shown {
		names = append(names, name)
	}
	slices.Sort(names)
	for i, name := range names {
		names[i] = strconv.Quote(name) + " " + shown[name]
	}
	return strings.Join(names, ", ")
}

const skippedRanNothing = "a skipped check ran nothing on this head"

const neutralWord = "neutral"

func skippedClause(shown map[string]string) string {
	for _, word := range shown {
		if word == string(record.RunSkipped) {
			return "; " + skippedRanNothing
		}
	}
	return ""
}

func keptStatuses(pr record.PullRequest, head string) []record.CommitStatus {
	var kept []record.CommitStatus
	for _, status := range pr.Statuses {
		if status.StampedWith(head) {
			kept = append(kept, status)
		}
	}
	slices.SortFunc(kept, func(a, b record.CommitStatus) int { return strings.Compare(a.Context, b.Context) })
	return kept
}

func namedStatuses(statuses []record.CommitStatus) string {
	if len(statuses) == 0 {
		return ""
	}
	named := make([]string, len(statuses))
	for i, status := range statuses {
		named[i] = strconv.Quote(status.Context) + " " + string(status.State)
	}
	return "; commit statuses: " + strings.Join(named, ", ")
}

const ciMessageEnd = ". Nothing moved on it: decide whether to re-run the checks, wait for them, or fix the code."

const settlementUnnamedLine = "workflow: a CI settlement left out a recipient whose claim the daemon cannot name"

func (e *Engine) tellChecks(ctx context.Context, tx pgx.Tx, pr *record.PullRequest, told settledView, woken []claim.Token, statusesUnread bool) error {
	now := settledViewOf(*pr)
	settled := now.line()
	if settled == "" || settled == told.line() || now.changesOnlySkippedRuns(told) {
		return nil
	}
	recorded, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || recorded == nil {
		return err
	}
	if recorded.Phase == phase.AwaitingChildren {
		return nil
	}
	stored, err := e.store.Plan(ctx, tx, recorded.Key, recorded.Generation)
	if err != nil {
		return err
	}
	scope, steps, selected, err := e.settlementReachOn(ctx, tx, *recorded, *pr, stored)
	if err != nil {
		return err
	}
	issue := *recorded
	at, hold, task := issue.Phase, issue.Hold, ""
	if selected {
		at, hold = scope.standing()
		task = scope.walk.Task
	}
	if at == phase.AwaitingChildren {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	owner := issue.Key
	if at != phase.Accepting {
		owner, err = e.owningArchitect(ctx, tx, *recorded)
		if err != nil {
			return err
		}
	}
	recipients := []roleRecipient{{issue: owner, role: claim.RoleArchitect, row: issue.Key}}
	runs, err := e.store.Runs(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	tell := func(task string, role claim.Role) error {
		if role == claim.RoleArchitect {
			return nil
		}
		to := roleRecipient{issue: issue.Key, role: role, row: issue.Key}
		var err error
		if task != "" {
			s, ok := scopeOrNoPlan(issue, stored, task)
			if !ok {
				return fmt.Errorf("tell the checks of %s to task %s: its plan holds no such task", issue.Key, task)
			}
			var run record.Run
			if place, placed := s.walk.runPlace(role); placed {
				run, _ = record.RunOfStep(runs, issue.Key, record.RunningStep{Task: place.Task, Place: place.TaskPlace()})
			}
			to.worker, err = entryWorker(s, role, run)
		}
		if err != nil {
			return err
		}
		recipients = append(recipients, to)
		return nil
	}
	working := record.StandsAtOf(at, hold)
	for _, step := range steps {
		if step.Phase != working {
			continue
		}
		if err := tell(step.Task, step.Role); err != nil {
			return err
		}
	}
	stopped, ok, err := e.store.StoppedStep(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	if ok {
		if err := tell(stopped.Task, stopped.Role); err != nil {
			return err
		}
	}
	if working != phase.Merging {
		s, err := pullRequestScopeIn(issue, stored, *pr)
		if err != nil {
			return err
		}
		if role, named := implementationAgent(s.walk, s.standsAt()); named {
			if err := tell(task, role); err != nil {
				return err
			}
		}
	}
	unnamable := e.logUnnamable(ctx, settlementUnnamedLine, "repo", pr.Repo, "pullRequest", pr.Number, "head", now.head)
	addressed, err := e.addressRoles(ctx, tx, issue.Project, recipients, unnamable, nil)
	if err != nil {
		return err
	}
	checks, statuses := ciListed(*pr, statusesUnread)
	body := "Pull request " + prName(pr.Repo, pr.Number) + ": CI settled at " + now.head + checks + skippedClause(now.shown) + statuses + ciMessageEnd
	for _, to := range addressed {
		if slices.Contains(woken, to.token) {
			continue
		}
		if err := e.enqueue(ctx, tx, to.issue, record.RoleMessage{Role: string(to.token), Body: body}); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) owningArchitect(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, error) {
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		return issue.Tree, nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	walk, err := record.ReadOwnerWalk(ctx, e.store, tx, project, issue.Tree)
	if err != nil {
		return "", err
	}
	return walk.Owner(issue, false), nil
}

const answerSkew = 10 * time.Second

func (e *Engine) byReviewer(review intake.PullRequestReview, reviewer claim.Token) bool {
	return e.byReviewApp(review.Author) && reviewer != "" && submission(review).Claim == reviewer
}

func (e *Engine) reviewerDecides(review intake.PullRequestReview, reviewer claim.Token) bool {
	return !e.cfg.CommentReviews && e.byReviewer(review, reviewer)
}

// CommentReviews is Config.CommentReviews, which the workflow core's loader gives every pull request
// it reads (corerun/workflowcore's Engine), so a round the core finds stuck at the reviewer's
// completion names what ends it as this engine's own stuck notices do (undecidedReason,
// verdictEnds).
func (e *Engine) CommentReviews() bool {
	return e.cfg.CommentReviews
}

// DecidesRound says whether review may decide a review round: it is the reviewer's own and may
// decide its round as that (reviewerDecides, with reviewer the claim reviewersClaim reads), or its
// author has write access or higher to the repository, which intake read from GitHub before the
// fact reached this transaction (intake.ResolveAuthorCanWrite). On a public repository any account
// can review a pull request, so anyone else's review decides nothing. GitHub's 404, or a 403 that
// is not its rate limit, reads as no write access; any other failed read is retried before the
// review reaches here. A review-App review that is not the reviewer's own decides nothing either,
// in the reviewer's first round as in every later one, and under Config.CommentReviews no
// review-App review decides at all: it is set aside, not counted as a writer's - the daemon never
// asks GitHub about the review App's own login (daemon's reviewerCanWrite) - or dropped as a
// stranger's. It is the half of the whole judgement (RefusesRound) that answers for who wrote a
// review, and a refusal it leaves stands at every head (RefusedAtEveryHead): an account's standing,
// the claim a review was submitted for and the project's review_on_github are not things the
// record's next head changes.
func (e *Engine) DecidesRound(review intake.PullRequestReview, reviewer claim.Token) bool {
	return e.reviewerDecides(review, reviewer) || review.AuthorCanWrite
}

// RoundRefusal is RefusesRound's answer: why a review must not decide a review round, and how long
// that refusal stands, which says whether the reviewer's row keeps it for the stuck notice
// (review).
type RoundRefusal struct {
	Reason string
	Lasts  RefusalLasts
}

// RefusalLasts is how long a refusal of a review stands (RoundRefusal.Lasts), one of its two
// values. The zero value is neither of them, so a refusal whose writer names no Lasts stands at no
// head and the reviewer's row keeps nothing of it (review).
type RefusalLasts int

const (
	// RefusedAtThisHead is a refusal at the head the record holds now and no further: the
	// reviewer's own review submitted at a head the pull request has left. It is the one refusal
	// the reviewer's row keeps for the stuck notice (review), as a decision the round could still
	// have had.
	RefusedAtThisHead RefusalLasts = iota + 1
	// RefusedAtEveryHead is a refusal that stands whatever the record comes to hold: who wrote the
	// review (DecidesRound). It is no decision the round lost, so the reviewer's row keeps nothing
	// of it.
	RefusedAtEveryHead
)

// RefusesRound is the whole of why review, one that decides (intake.PullRequestReview.Decides),
// must not decide pr's round, a RoundRefusal with no reason when nothing refuses it: who wrote it
// (DecidesRound, with reviewer the claim reviewersClaim reads), then the head it read
// (refusesRound).
func (e *Engine) RefusesRound(review intake.PullRequestReview, pr record.PullRequest, reviewer claim.Token) RoundRefusal {
	if !e.DecidesRound(review, reviewer) {
		switch {
		case !e.byReviewApp(review.Author):
			return RoundRefusal{Reason: "its author is neither the review App nor an account with write access to the repository", Lasts: RefusedAtEveryHead}
		case e.cfg.CommentReviews:
			return RoundRefusal{Reason: commentReviewsDecideNothing + ", the reviewer's own included", Lasts: RefusedAtEveryHead}
		case review.Submitted == nil:
			return RoundRefusal{Reason: "the review App submitted it and the daemon has no record of submitting it, so it is nobody's", Lasts: RefusedAtEveryHead}
		}
		return RoundRefusal{Reason: fmt.Sprintf("the daemon submitted it for the claim %s, not the reviewer's", review.Submitted.Claim), Lasts: RefusedAtEveryHead}
	}
	return e.refusesRound(review, pr)
}

func (e *Engine) refusesRound(review intake.PullRequestReview, pr record.PullRequest) RoundRefusal {
	if !e.byReviewApp(review.Author) {
		return RoundRefusal{}
	}
	if head := submission(review).Head; head != pr.HeadSHA {
		return RoundRefusal{Reason: fmt.Sprintf("it was submitted at %s, not the head %s", head, pr.HeadSHA), Lasts: RefusedAtThisHead}
	}
	return RoundRefusal{}
}

func (e *Engine) reviewersClaim(ctx context.Context, tx pgx.Tx, s TaskScope) (claim.Token, error) {
	if !recordsSteps(s.issue) {
		return "", nil
	}
	return e.taskWorkerOf(ctx, tx, s, claim.RoleReviewer)
}

func (e *Engine) reviewersAnswer(fact intake.PullRequestReview, reviewer record.PhaseRow, reviewerClaim claim.Token) bool {
	return e.reviewerDecides(fact, reviewerClaim) && fact.SubmittedAt.After(reviewer.CompletedAt.Add(answerSkew))
}

func (e *Engine) review(ctx context.Context, tx pgx.Tx, fact intake.PullRequestReview) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil {
		return intake.Result{}, err
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return intake.Result{}, err
	}
	issue := &s.issue
	reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return intake.Result{}, err
	}
	pulls, err := e.roundPullsAt(ctx, tx, s, pr)
	if err != nil {
		return intake.Result{}, err
	}
	dismissal := strings.EqualFold(fact.State, "dismissed")
	if dismissal {
		if err := e.dismissReview(ctx, tx, s, pr, reviewer, pulls, fact); err != nil {
			return intake.Result{}, err
		}
		if fact.ID == 0 || (e.cfg.CommentReviews && e.byReviewApp(fact.Author)) || !reviewFresh(*pr, fact) {
			return intake.Result{}, nil
		}
	}
	entry, err := e.entryRunOn(ctx, tx, *issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.attachSubmittedReview(ctx, tx, &fact); err != nil {
		return intake.Result{}, err
	}
	own := pulls.own == pr
	dismissed := slices.Contains(pr.DismissedReviewIDs, fact.ID)
	var reviewerClaim claim.Token
	byApp := e.byReviewApp(fact.Author)
	if byApp {
		reviewerClaim, err = e.reviewersClaim(ctx, tx, s)
		if err != nil {
			return intake.Result{}, err
		}
	}
	before, by := e.reviewRound(s.roundAt(), reviewer, pulls), byOtherReview
	reviewerAnswered := !dismissed && e.reviewersAnswer(fact, reviewer, reviewerClaim)
	if reviewerAnswered {
		before, by = round{}, byAnswer
	}
	state := strings.ToLower(fact.State)
	decides := fact.Decides() || dismissal
	if decides {
		if why, seen := earlierRound(fact, entry, byApp, s.walk.Wait); why != "" {
			e.logOnCommit(ctx, "workflow: a review of a round that is over decides nothing: "+why, "issue", issue.Key, "pull_request", pr.Number,
				"author", fact.Author, "state", state, "submitted_at", fact.SubmittedAt, "submitted_entry", submission(fact).Entry,
				"entry", entry.Entry.Entry, "entry_raised_at", entry.StartedAt)
			if seen {
				return intake.Result{}, e.seeReview(ctx, tx, pr, fact)
			}
			return intake.Result{}, nil
		}
		if !reviewFresh(*pr, fact) {
			return intake.Result{}, nil
		}
	}
	refused := ""
	if decides {
		if refusal := e.RefusesRound(fact, *pr, reviewerClaim); refusal.Reason != "" {
			args := []any{"issue", issue.Key, "pull_request", pr.Number, "author", fact.Author, "state", state,
				"submitted_claim", string(submission(fact).Claim), "reviewer_claim", string(reviewerClaim),
				"submitted_head", submission(fact).Head, "head", pr.HeadSHA, "body_truncated", fact.BodyTruncated}
			if byApp {
				e.warnOnCommit(ctx, "workflow: a review decides nothing: "+refusal.Reason, args...)
			} else {
				e.logOnCommit(ctx, "workflow: a review decides nothing: "+refusal.Reason, args...)
			}
			decides = false
			if refusal.Lasts == RefusedAtThisHead {
				refused = refusal.Reason
			}
		}
	}
	if !decides {
		if dismissed {
			return intake.Result{}, nil
		}
		switch {
		case refused == "":
		case own && (reviewer.Decision == nil || reviewer.Decision.State == ""):
			decision := reviewDecisionCopy(reviewer.Decision)
			decision.Refused = refused
			reviewer.Decision = &decision
			if err := e.store.PutPhase(ctx, tx, reviewer); err != nil {
				return intake.Result{}, err
			}
		case !own && pr.Linked && (pr.ReviewDecision == nil || pr.ReviewDecision.State == ""):
			decision := reviewDecisionCopy(pr.ReviewDecision)
			decision.Refused = refused
			pr.ReviewDecision = &decision
			if err := e.putPullRequest(ctx, tx, *pr); err != nil {
				return intake.Result{}, err
			}
			pulls = e.withPull(pulls, *pr)
		}
		_, err := e.settleReview(ctx, tx, s, reviewer, pulls, before, by, reviewerAnswered)
		return intake.Result{}, err
	}
	if !s.reviewRoundStands() || s.walk.Wait == record.StepWaitVerifying {
		return intake.Result{}, e.seeReview(ctx, tx, pr, fact)
	}
	head := e.reviewHead(fact)
	order := fact.Order()
	var decision *record.ReviewDecision
	if !dismissed {
		decision = &record.ReviewDecision{State: state, Body: fact.Body, Head: head, Person: !byApp, ReviewID: order.ID}
	}
	ownDecided, err := e.decideEach(ctx, tx, &pulls, pr, head, order, decision)
	if err != nil {
		return intake.Result{}, err
	}
	if ownDecided {
		if decision != nil && e.byReviewer(fact, reviewerClaim) {
			if why := reviewedCommitStays(fact, entry); why != "" {
				e.logOnCommit(ctx, "workflow: the reviewer's own review moves no reviewed commit: "+why,
					"issue", issue.Key, "pull_request", pr.Number, "head", decision.Head, "submitted_entry", submission(fact).Entry, "entry", entry.Entry.Entry)
			} else if err := recordReview(ctx, tx, e.store, *issue, &reviewer, entry, decision.Head); err != nil {
				return intake.Result{}, err
			}
		}
		if decision != nil {
			decision.PullRequest = &record.StepPullRequest{Repo: pulls.own.Repo, Number: pulls.own.Number}
		}
		reviewer.Decision = decision
		if err := e.store.PutPhase(ctx, tx, reviewer); err != nil {
			return intake.Result{}, err
		}
	}
	_, err = e.settleReview(ctx, tx, s, reviewer, pulls, before, by, reviewerAnswered)
	return intake.Result{}, err
}

func (e *Engine) decideEach(ctx context.Context, tx pgx.Tx, pulls *roundPulls, pr *record.PullRequest, head string, order record.ReviewOrder, decision *record.ReviewDecision) (bool, error) {
	inRound := mergesInRound(*pr, e.roundsOwn(pulls.own, *pr))
	shares := func(other record.PullRequest) bool {
		return e.samePullRequest(other, *pr) || inRound && head != "" && other.HeadSHA == head
	}
	newer := func(target *record.PullRequest) bool {
		if fence, ok := target.ReviewFences[head]; ok && order.ID != 0 && !order.After(fence) {
			return false
		}
		prior := target.ReviewApplied
		left := target.ReviewAppliedHead != "" && target.ReviewAppliedHead != target.HeadSHA && head == target.HeadSHA
		return order.ID == 0 || left || prior.ID == 0 && prior.SubmittedAt.IsZero() || order.After(prior)
	}
	sourceChanged := order.ID != 0
	if sourceChanged {
		pr.ReviewSeen = order
		pr.DirectReview = &record.DirectReview{Order: order, Head: head}
		if decision != nil {
			of := *decision
			pr.DirectReview.Decision = &of
		}
	}
	ownDecided := pulls.own != nil && shares(*pulls.own) && newer(pulls.own)
	if ownDecided && order.ID != 0 {
		if pulls.own != pr {
			own, err := e.pullRequest(ctx, tx, pulls.own.Repo, pulls.own.Number)
			if err != nil {
				return false, err
			}
			if own == nil {
				return false, fmt.Errorf("review target %s is not recorded", prName(pulls.own.Repo, pulls.own.Number))
			}
			applyOrder(own, order, head)
			if err := e.putPullRequest(ctx, tx, *own); err != nil {
				return false, err
			}
			pulls.own = own
		} else {
			applyOrder(pr, order, "")
			sourceChanged = true
		}
	}
	for at := range pulls.others {
		other := &pulls.others[at]
		if !shares(*other) || !newer(other) {
			continue
		}
		whole, copied := pr, ""
		if !e.samePullRequest(*other, *pr) {
			var err error
			whole, err = e.pullRequest(ctx, tx, other.Repo, other.Number)
			if err != nil {
				return false, err
			}
			if whole == nil {
				continue
			}
			copied = head
		}
		if order.ID != 0 {
			applyOrder(whole, order, copied)
		}
		whole.ReviewDecision = nil
		if decision != nil {
			of := *decision
			whole.ReviewDecision = &of
		}
		if whole == pr {
			sourceChanged = true
		} else if err := e.putPullRequest(ctx, tx, *whole); err != nil {
			return false, err
		}
		*other = *whole
	}
	if sourceChanged {
		if err := e.putPullRequest(ctx, tx, *pr); err != nil {
			return false, err
		}
	}
	return ownDecided, nil
}

func (e *Engine) dismissReview(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, reviewer record.PhaseRow, pulls roundPulls, fact intake.PullRequestReview) error {
	if fact.ID == 0 || (e.cfg.CommentReviews && e.byReviewApp(fact.Author)) {
		return nil
	}
	if !slices.Contains(pr.DismissedReviewIDs, fact.ID) {
		pr.DismissedReviewIDs = append(pr.DismissedReviewIDs, fact.ID)
		if err := e.putPullRequest(ctx, tx, *pr); err != nil {
			return err
		}
	}
	waiting := s.walk.Wait == record.StepWaitAttestation
	if worksLinks(s) && !s.reviewRoundStands() {
		linked, err := e.issuePullRequests(ctx, tx, s.issue, pulls.own)
		if err != nil {
			return err
		}
		pulls.others = linked.scoped
	}
	before := e.reviewRound(s.roundAt(), reviewer, pulls)
	matches := func(d *record.ReviewDecision) bool {
		return d != nil && d.ReviewID == fact.ID && !(waiting && d.State == "changes_requested")
	}
	changed := false
	if matches(reviewer.Decision) {
		reviewer.Decision = nil
		if err := e.store.PutPhase(ctx, tx, reviewer); err != nil {
			return err
		}
		changed = true
	}
	if matches(pr.ReviewDecision) {
		pr.ReviewDecision = nil
		if err := e.putPullRequest(ctx, tx, *pr); err != nil {
			return err
		}
		changed = true
	}
	for i := range pulls.others {
		other := &pulls.others[i]
		if e.samePullRequest(*other, *pr) {
			*other = *pr
		} else if matches(other.ReviewDecision) {
			other.ReviewDecision = nil
			if err := e.PutLinkedDecision(ctx, tx, other.Repo, other.Number, nil); err != nil {
				return err
			}
			changed = true
		}
	}
	if !changed {
		return nil
	}
	_, err := e.settleRound(ctx, tx, s, reviewer, pulls, before, "GitHub's review dismissal")
	return err
}

func (e *Engine) dropDismissedDecisions(ctx context.Context, tx pgx.Tx, s TaskScope) error {
	own, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil || own == nil {
		return err
	}
	pulls, err := e.roundPullsOn(ctx, tx, s, own)
	if err != nil {
		return err
	}
	dismissed := slices.Clone(own.DismissedReviewIDs)
	for _, other := range pulls.others {
		dismissed = append(dismissed, other.DismissedReviewIDs...)
	}
	gone := func(d *record.ReviewDecision) bool {
		return d != nil && d.ReviewID != 0 && slices.Contains(dismissed, d.ReviewID)
	}
	reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return err
	}
	if gone(reviewer.Decision) {
		reviewer.Decision = nil
		if err := e.store.PutPhase(ctx, tx, reviewer); err != nil {
			return err
		}
	}
	for _, other := range pulls.others {
		if gone(other.ReviewDecision) {
			if err := e.PutLinkedDecision(ctx, tx, other.Repo, other.Number, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func takeBackPushedDecision(pr *record.PullRequest) bool {
	d := pr.ReviewDecision
	if d == nil {
		return false
	}
	if d.State == "approved" {
		if classify.ApprovalStands(*pr, d.Head) || d.Head != "" && pr.Base != "" && !classify.ApprovalSetAside(*pr, d.Head) {
			return false
		}
	} else if d.Head != "" && d.Head == pr.HeadSHA && !classify.CodeOnItsWay(*pr) {
		return false
	}
	pr.ReviewDecision = nil
	return true
}

func (e *Engine) applyDirectReview(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) (bool, error) {
	kept := pr.DirectReview
	if !keptReviewAt(*pr) || !s.reviewRoundStands() || s.walk.Wait == record.StepWaitVerifying {
		return false, nil
	}
	entry, err := e.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return false, err
	}
	if raised := entry.StartedAt; !kept.Order.SubmittedAt.IsZero() && !raised.IsZero() && kept.Order.SubmittedAt.Before(raised.Add(-answerSkew)) {
		return false, nil
	}
	own, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return false, err
	}
	var decision *record.ReviewDecision
	if kept.Decision != nil && !slices.Contains(pr.DismissedReviewIDs, kept.Order.ID) {
		of := *kept.Decision
		decision = &of
	}
	switch {
	case e.roundsOwn(own, *pr):
		reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return false, err
		}
		if decision != nil {
			decision.PullRequest = &record.StepPullRequest{Repo: pr.Repo, Number: pr.Number}
		}
		reviewer.Decision = decision
		if err := e.store.PutPhase(ctx, tx, reviewer); err != nil {
			return false, err
		}
	case worksLinks(s) && pr.Linked:
		pr.ReviewDecision = decision
	default:
		return false, nil
	}
	applyOrder(pr, kept.Order, "")
	return true, e.putPullRequest(ctx, tx, *pr)
}

func keptReviewAt(pr record.PullRequest) bool {
	kept := pr.DirectReview
	if kept == nil || kept.Head != pr.HeadSHA || kept.Order.ID != pr.ReviewSeen.ID || pr.ReviewAppliedHead == "" || pr.ReviewAppliedHead == pr.HeadSHA {
		return false
	}
	fence, fenced := pr.ReviewFences[kept.Head]
	return !fenced || kept.Order.After(fence)
}

func applyOrder(target *record.PullRequest, order record.ReviewOrder, copiedAt string) {
	if at, prior := target.ReviewAppliedHead, target.ReviewApplied; at != "" && !order.After(prior) {
		if fence, ok := target.ReviewFences[at]; !ok || prior.After(fence) {
			fences := maps.Clone(target.ReviewFences)
			if fences == nil {
				fences = map[string]record.ReviewOrder{}
			}
			fences[at] = prior
			target.ReviewFences = fences
		}
	}
	target.ReviewApplied, target.ReviewAppliedHead = order, copiedAt
}

func reviewedCommitStays(review intake.PullRequestReview, entry record.Run) string {
	switch submitted := submission(review).Entry; {
	case entry.Entry.Task == "":
		return "the reviewer's run holds no entry's task"
	case submitted == 0:
		return "its claim served no entry when it submitted it"
	case submitted != entry.Entry.Entry:
		return fmt.Sprintf("it was submitted at entry %d and the reviewer's run stands at entry %d", submitted, entry.Entry.Entry)
	}
	return ""
}

func earlierRound(review intake.PullRequestReview, entry record.Run, byApp bool, wait record.StepWait) (why string, seen bool) {
	if byApp && wait == record.StepWaitAgent {
		return fmt.Sprintf("a step of its task waits for its agent, so no round has begun since the reviewer's run stood at entry %d, the round the review is of", entry.Entry.Entry), true
	}
	raised := entry.StartedAt
	if review.SubmittedAt.IsZero() || raised.IsZero() || !review.SubmittedAt.Before(raised.Add(-answerSkew)) {
		return "", false
	}
	if !byApp {
		return fmt.Sprintf("it was submitted at %s, before entry %d was raised at %s", review.SubmittedAt, entry.Entry.Entry, raised), false
	}
	if submitted := submission(review).Entry; submitted != 0 && submitted != entry.Entry.Entry {
		return fmt.Sprintf("it was submitted at entry %d, at %s, before entry %d was raised at %s",
			submitted, review.SubmittedAt, entry.Entry.Entry, raised), false
	}
	return "", false
}

func reviewFresh(pr record.PullRequest, review intake.PullRequestReview) bool {
	return review.ID == 0 || (review.ID != pr.ReviewSeen.ID && review.Order().After(pr.ReviewSeen))
}

func (e *Engine) seeReview(ctx context.Context, tx pgx.Tx, pr *record.PullRequest, review intake.PullRequestReview) error {
	if review.ID == 0 || !reviewFresh(*pr, review) {
		return nil
	}
	pr.ReviewSeen = review.Order()
	return e.putPullRequest(ctx, tx, *pr)
}

func (e *Engine) reviewHead(review intake.PullRequestReview) string {
	if e.byReviewApp(review.Author) {
		return submission(review).Head
	}
	return review.CommitID
}

const (
	byCompletion       = "the reviewer's completion"
	byAnswer           = "the reviewer's review"
	byOtherReview      = "a review that is not the reviewer's answer"
	byPush             = "a push"
	byDraft            = "GitHub's draft flag of the pull request"
	byMergeState       = "GitHub's merge state for the head"
	byMerge            = "the pull request's merge"
	byMergeStateUnread = "a read of GitHub's merge state for the head that failed"
	byReopen           = "the pull request's reopen"
)

func (e *Engine) mergeStateUnread(ctx context.Context, tx pgx.Tx, fact intake.PullRequestMergeStateUnread) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil || pr.State != record.PullRequestOpen || pr.HeadSHA != fact.HeadSHA {
		return intake.Result{}, err
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return intake.Result{}, err
	}
	return intake.Result{}, e.reaskRound(ctx, tx, s, pr, *pr, byMergeStateUnread)
}

type roundOutcome int

const (
	roundOpen roundOutcome = iota
	roundApproved
	roundRejected
	roundStuck
)

type stuckCause int

const (
	stuckUndecided stuckCause = iota + 1
	stuckApprovedOtherCode
	stuckMergeState
)

type round struct {
	outcome           roundOutcome
	cause             stuckCause
	head              string
	state             record.MergeState
	hold              record.StuckHold
	reason            string
	waitsOnMergeState bool
	invalidated       bool
	codeOnItsWay      bool
	body              string
	other             *record.PullRequest
}

func (r round) decisionOf(row record.PhaseRow) *record.ReviewDecision {
	if r.other == nil {
		return row.Decision
	}
	return r.other.ReviewDecision
}

func (r round) stuckAs(other round) bool {
	return r.outcome == roundStuck && other.outcome == roundStuck &&
		r.cause == other.cause && r.head == other.head
}

func stuckMergeStateReason(pr record.PullRequest, outcome classify.MergeOutcome) string {
	held := ""
	switch outcome {
	case classify.MergeWaitsToldNullMergeable:
		held = fmt.Sprintf(" GitHub has answered `mergeable` null for it on %d read(s) in a row since %s, and has not computed whether it merges cleanly into its base; the daemon reads it again.",
			pr.NullMergeableReads, pr.NullMergeableSince.UTC().Format(time.RFC3339))
	case classify.MergeWaitsToldReviewRequested:
		held = fmt.Sprintf(" GitHub holds %d review request(s) open on the pull request: a review it asked a person, a team or a code owner for and that is not given yet.", *pr.ReviewsRequested)
	}
	return fmt.Sprintf("the reviewer's approval stands on head %s of pull request %s, and GitHub reports that head %s.%s %s. The issue waits in reviewing until GitHub reports that head clean, unstable, has_hooks or behind, or blocked with the head MERGEABLE, no check or status of it running, every check run it reported there concluded and no review request open",
		pr.HeadSHA, prName(pr.Repo, pr.Number), pr.MergeState, held, headChecks(pr))
}

func mergesInRound(pr record.PullRequest, own bool) bool {
	return !pr.Draft || own
}

func (e *Engine) reviewRound(at phase.Phase, row record.PhaseRow, pulls roundPulls) round {
	if at != phase.Reviewing {
		return round{}
	}
	r := e.pullRound(at, row, pulls.own, true)
	if r.outcome == roundRejected {
		return r
	}
	invalidated, onItsWay := r.invalidatesReport(), r.codeOnItsWay
	for i := range pulls.others {
		other := &pulls.others[i]
		if !mergesInRound(*other, false) {
			continue
		}
		o := e.pullRound(at, decisionRow(row, other.ReviewDecision), other, false)
		o.other = other
		invalidated = o.invalidatesReport() || invalidated
		onItsWay = o.codeOnItsWay || onItsWay
		switch {
		case o.outcome == roundRejected:
			return o
		case o.outcome == roundStuck && r.outcome != roundStuck,
			o.outcome == roundOpen && r.outcome == roundApproved:
			r = o
		}
	}
	r.invalidated, r.codeOnItsWay = invalidated, onItsWay
	return r
}

func (r round) invalidatesReport() bool {
	return r.outcome != roundApproved && r.outcome != roundRejected && !r.waitsOnMergeState && !r.codeOnItsWay
}

func decisionRow(row record.PhaseRow, decision *record.ReviewDecision) record.PhaseRow {
	row.Decision = decision
	return row
}

func (e *Engine) pullRound(at phase.Phase, row record.PhaseRow, pr *record.PullRequest, own bool) round {
	if at != phase.Reviewing {
		return round{}
	}
	completed := row.Completed()
	decided := ""
	if row.Decision != nil {
		decided = row.Decision.State
	}
	if decided == "changes_requested" {
		return round{outcome: roundRejected, body: row.Decision.Body}
	}
	if pr == nil {
		return round{}
	}
	_, pendingFrom := pr.ReviewForward()
	switch {
	case decided == "approved" && classify.ApprovalStands(*pr, row.Decision.Head):
		if row.Decision.Person {
			if !completed {
				return round{waitsOnMergeState: classify.RoundWaitsOnMergeState(at, false, row, pr)}
			}
			if own && row.HandoffCommit != row.Decision.Head {
				return round{outcome: roundStuck, cause: stuckApprovedOtherCode, head: pr.HeadSHA, reason: e.personApprovalUnreadReason(row, *pr)}
			}
		}
		switch pr.State {
		case record.PullRequestClosed:
			return round{}
		case record.PullRequestMerged:
			return round{outcome: roundApproved}
		}
		if !classify.RoundWaitsOnMergeState(at, false, row, pr) {
			return round{outcome: roundApproved}
		}
		outcome := classify.MergeOutcomeOf(*pr, e.now())
		if !outcome.Told() {
			return round{waitsOnMergeState: true}
		}
		return round{outcome: roundStuck, cause: stuckMergeState, head: pr.HeadSHA, state: pr.MergeState, hold: outcome.Hold(),
			waitsOnMergeState: true, reason: stuckMergeStateReason(*pr, outcome)}
	case decided == "approved" && (row.Decision.Head != "" && row.Decision.Head == pendingFrom || classify.CodeOnItsWay(*pr)):
		return round{codeOnItsWay: true}
	case !completed:
		return round{}
	case decided == "":
		return round{outcome: roundStuck, cause: stuckUndecided, head: pr.HeadSHA, reason: e.undecidedReason(row, *pr)}
	case classify.ApprovalSetAside(*pr, row.Decision.Head):
		ends := fmt.Sprintf("only an APPROVE of %s or a REQUEST_CHANGES ends the round", pr.HeadSHA)
		if e.cfg.CommentReviews {
			ends = verdictEnds(pr.HeadSHA)
		}
		return round{outcome: roundStuck, cause: stuckApprovedOtherCode, head: pr.HeadSHA,
			reason: fmt.Sprintf("the reviewer approved %s on pull request %s, which does not approve head %s: a push since may have changed code, so %s",
				row.Decision.Head, prName(pr.Repo, pr.Number), pr.HeadSHA, ends)}
	}
	return round{}
}

type roundPulls struct {
	own    *record.PullRequest
	others []record.PullRequest
}

func worksLinks(s TaskScope) bool {
	if s.plan == nil {
		return true
	}
	merging, _ := s.plan.MergingTask()
	return s.walk.Task == merging
}

func (e *Engine) roundPullsOn(ctx context.Context, tx pgx.Tx, s TaskScope, own *record.PullRequest) (roundPulls, error) {
	pulls := roundPulls{own: own}
	if !worksLinks(s) || !s.reviewRoundStands() {
		return pulls, nil
	}
	scoped, err := e.issuePullRequests(ctx, tx, s.issue, own)
	if err != nil {
		return roundPulls{}, err
	}
	pulls.others = scoped.scoped
	return pulls, nil
}

func (e *Engine) roundPullsAt(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) (roundPulls, error) {
	own, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return roundPulls{}, err
	}
	if e.roundsOwn(own, *pr) {
		own = pr
	}
	pulls, err := e.roundPullsOn(ctx, tx, s, own)
	if err != nil {
		return roundPulls{}, err
	}
	if own == pr {
		return pulls, nil
	}
	return e.withPull(pulls, *pr), nil
}

func (e *Engine) roundsOwn(own *record.PullRequest, pr record.PullRequest) bool {
	if own == nil {
		return !pr.Linked
	}
	return e.samePullRequest(*own, pr)
}

func (e *Engine) withPull(pulls roundPulls, pr record.PullRequest) roundPulls {
	if pulls.own != nil && e.samePullRequest(*pulls.own, pr) {
		pulls.own = &pr
		return pulls
	}
	others := slices.Clone(pulls.others)
	for at := range others {
		if e.samePullRequest(others[at], pr) {
			others[at] = pr
		}
	}
	pulls.others = others
	return pulls
}

func (e *Engine) personApprovalUnreadReason(row record.PhaseRow, pr record.PullRequest) string {
	completedAt := row.HandoffCommit
	if completedAt == "" {
		completedAt = "no head"
	}
	ends := fmt.Sprintf("only the reviewer's own APPROVE of %s or a REQUEST_CHANGES ends the round", pr.HeadSHA)
	if e.cfg.CommentReviews {
		ends = verdictEnds(pr.HeadSHA)
	}
	return fmt.Sprintf("a person approved head %s on pull request %s, and the reviewer completed its round at %s, so it has not read the approved code: %s",
		row.Decision.Head, prName(pr.Repo, pr.Number), completedAt, ends)
}

func verdictEnds(head string) string {
	return fmt.Sprintf("only the reviewer's verdict at its completion at %s or a REQUEST_CHANGES ends the round", head)
}

const commentReviewsDecideNothing = "under review_on_github comment no review of the review App decides a round"

func (e *Engine) undecidedReason(row record.PhaseRow, pr record.PullRequest) string {
	var reason string
	if e.cfg.CommentReviews {
		reason = fmt.Sprintf("the reviewer completed its round on pull request %s with no verdict that decides it: %s, so only the reviewer's verdict approve or changes at its completion at head %s, or an APPROVE of that head or a REQUEST_CHANGES from an account with write access to the repository, ends the round",
			prName(pr.Repo, pr.Number), commentReviewsDecideNothing, pr.HeadSHA)
	} else {
		reason = fmt.Sprintf("the reviewer completed its round on pull request %s with no review that decides it: only an APPROVE of head %s or a REQUEST_CHANGES ends the round, from an account with write access to the repository or from the reviewer's own submit_review, which the daemon posts as the review App at the head its record holds (a review-App review the daemon did not submit for the reviewer's claim, or one it posted at a head the pull request has left, decides nothing), and a COMMENT decides nothing",
			prName(pr.Repo, pr.Number), pr.HeadSHA)
	}
	if row.Decision != nil && row.Decision.Refused != "" {
		reason += "; a review that would otherwise have decided this round was set aside - " + row.Decision.Refused
	}
	return reason
}

func (e *Engine) settleRound(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pulls roundPulls, before round, by string) (bool, error) {
	return e.settleReview(ctx, tx, s, row, pulls, before, by, false)
}

func (e *Engine) settleReview(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pulls roundPulls, before round, by string, reviewerAnswered bool) (bool, error) {
	if s.walk.Wait == record.StepWaitVerifying {
		return false, nil
	}
	issue, at := s.issue, s.at()
	r := e.reviewRound(s.roundAt(), row, pulls)
	joined := s.walk.joinedPlace(claim.RoleReviewer)
	if joined > 0 && r.invalidated {
		task, _ := s.plan.TaskOf(s.walk.Task)
		if slices.Contains(task.JoinReported, joined) {
			return false, e.settleJoin(ctx, tx, s, pulls.own)
		}
	}
	switch r.outcome {
	case roundRejected:
		if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
			return false, err
		}
		if s.plan != nil && s.plan.TaskAttestations || record.IssueMerged(pulls.own) {
			ready, err := e.rejectedAttestation(ctx, tx, s, row, pulls.own, r.other)
			if err != nil || !ready {
				return false, err
			}
		}
		if joined > 0 {
			return true, e.reportJoined(ctx, tx, s, joined, 0, pulls.own)
		}
		return true, e.transition(ctx, tx, s, TriggerReviewRejected, record.TaskPlace{}, row, pulls.own, r.body)
	case roundApproved:
		ready, err := e.approveAttestation(ctx, tx, s, row)
		if err != nil || !ready {
			return false, err
		}
		if joined > 0 {
			return true, e.reportJoined(ctx, tx, s, joined, 0, pulls.own)
		}
		return true, e.transition(ctx, tx, s, TriggerReviewApproved, record.TaskPlace{}, row, pulls.own, "")
	case roundStuck:
		if r.cause == stuckMergeState {
			return false, e.tellStuckMergeState(ctx, tx, s, row, r, by)
		}
		stuckPR := pulls.own
		if r.other != nil {
			stuckPR = r.other
		}
		if r.cause == stuckUndecided && stuckPR != nil && !reviewerAnswered {
			if row.Decision != nil && row.Decision.DeferredStuck != nil {
				if deferredReviewOf(row, stuckPR) != nil {
					return false, nil
				}
				if err := e.clearDeferredReview(ctx, tx, row); err != nil {
					return false, err
				}
			}
			if classify.ReviewedConflictingHead(&row, stuckPR) {
				if _, owed := record.OwedMergeForward(*stuckPR, issue, nil, at); owed {
					return false, nil
				}
			}
		}
		if r.stuckAs(before) {
			return false, nil
		}
		if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
			return false, err
		}
		return false, e.tellStuckReview(ctx, tx, s, r, by)
	}
	return false, nil
}

func (e *Engine) tellStuckMergeState(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, r round, by string) error {
	issue := s.issue
	d := r.decisionOf(row)
	if told(r, d) {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	var reviewer claim.Token
	if recordsSteps(issue) {
		var err error
		reviewer, err = e.taskWorkerOf(ctx, tx, s, claim.RoleReviewer)
		if err != nil {
			return err
		}
	}
	if reviewer != "" {
		if err := e.enqueue(ctx, tx, issue.Key, record.RoleMessage{Role: string(reviewer),
			Body: "The round you approved is stuck: " + r.reason + "."}); err != nil {
			return err
		}
	}
	findings := toldFindings(d, r.head)
	d.ToldStuckHead, d.ToldStuckState = r.head, r.state
	d.ToldStuck = append(findings, toldFinding(r))
	if err := e.markStuckTold(ctx, tx, row, r); err != nil {
		return err
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "review-stuck", Role: claim.RoleReviewer, Phase: phase.Reviewing,
		Summary: by, Reason: r.reason})
}

func (e *Engine) markStuckTold(ctx context.Context, tx pgx.Tx, row record.PhaseRow, r round) error {
	if r.other == nil {
		return e.store.PutPhase(ctx, tx, row)
	}
	pr, err := e.pullRequest(ctx, tx, r.other.Repo, r.other.Number)
	if err != nil || pr == nil {
		return err
	}
	pr.ReviewDecision = r.decisionOf(row)
	return e.putPullRequest(ctx, tx, *pr)
}

func told(r round, d *record.ReviewDecision) bool {
	return slices.Contains(toldFindings(d, r.head), toldFinding(r))
}

func toldFindings(d *record.ReviewDecision, head string) []record.StuckTold {
	switch {
	case d == nil || d.ToldStuckHead != head:
		return nil
	case len(d.ToldStuck) == 0 && d.ToldStuckState != "":
		return []record.StuckTold{{State: d.ToldStuckState}}
	}
	return d.ToldStuck
}

func toldFinding(r round) record.StuckTold {
	if r.hold != "" {
		return record.StuckTold{Hold: r.hold}
	}
	return record.StuckTold{State: r.state}
}

func (e *Engine) askMergeState(ctx context.Context, tx pgx.Tx, fact intake.Fact) error {
	if e.cfg.ReadMergeState == nil {
		return nil
	}
	var prs []record.PullRequest
	var pr *record.PullRequest
	var err error
	cause, settled := causeOther, ""
	switch fact := fact.(type) {
	case intake.PullRequestOpened:
		pr, err = e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
		cause = causeMove
	case intake.PullRequestBranchReadDone:
		for _, opened := range fact.Open {
			found, readErr := e.pullRequestRow(ctx, tx, opened.Repo, opened.Number)
			if readErr != nil {
				return readErr
			}
			if found != nil {
				prs = append(prs, *found)
			}
		}
		cause = causeMove
	case intake.PullRequestSynchronized:
		pr, err = e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
		cause = causeMove
	case intake.Push:
		prs, err = e.pullRequestRowsOnBranch(ctx, tx, fact.Repo, fact.Branch)
	case intake.PullRequestChecks:
		pr, err = e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
		settled = fact.HeadSHA
	case intake.PullRequestReview:
		pr, err = e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
	case intake.PullRequestReviewRequests:
		pr, err = e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
	case intake.PullRequestDraft:
		pr, err = e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
	case intake.HandoffComplete:
		if fact.Role != claim.RoleReviewer {
			return nil
		}
		pr, err = e.completedPullRequestRow(ctx, tx, fact)
		cause = causeCompletion
	case intake.BasePush:
		return nil
	default:
		return nil
	}
	if err != nil {
		return err
	}
	if pr != nil {
		if settled != "" {
			cause = causeMove
			if settled == pr.HeadSHA {
				cause = causeHeadSettled
			}
		}
		prs = append(prs, *pr)
	}
	for at := range prs {
		owed, _, err := e.mergeStateOwed(ctx, tx, &prs[at], cause)
		if err != nil {
			return err
		}
		if owed {
			read := keyOf(prs[at])
			pg.OnCommit(ctx, func() { e.cfg.ReadMergeState(read) })
		}
	}
	return nil
}

func (e *Engine) completedPullRequestRow(ctx context.Context, tx pgx.Tx, fact intake.HandoffComplete) (*record.PullRequest, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return nil, err
	}
	s, ok, err := e.completionScope(ctx, tx, *issue, fact)
	if err != nil || !ok {
		return nil, err
	}
	return e.scopePullRequestRow(ctx, tx, s)
}

type mergeStateCause int

const (
	causeOther mergeStateCause = iota
	causeMove
	causeHeadSettled
	causeCompletion
)

func (e *Engine) mergeStateOwed(ctx context.Context, tx pgx.Tx, pr *record.PullRequest, cause mergeStateCause) (bool, *record.Issue, error) {
	if pr.State != record.PullRequestOpen {
		return false, nil, nil
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return false, nil, err
	}
	issue := &s.issue
	if !record.InWorkflow(*issue) {
		return false, issue, nil
	}
	if cause == causeMove {
		return true, issue, nil
	}
	if !s.reviewRoundOpen() {
		return cause == causeHeadSettled && settlementRedecidesConflict(s, nil, *pr), issue, nil
	}
	reviewer, err := e.phaseRowOn(ctx, tx, *issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return false, issue, err
	}
	if cause != causeCompletion && e.technicalReviewReadOwed(s, reviewer, pr) {
		return true, issue, nil
	}
	if cause == causeHeadSettled && settlementRedecidesConflict(s, &reviewer, *pr) {
		return true, issue, nil
	}
	own := true
	if pr.Linked {
		ownPR, err := e.scopePullRequestRow(ctx, tx, s)
		if err != nil {
			return false, issue, err
		}
		own = e.roundsOwn(ownPR, *pr)
		if !mergesInRound(*pr, own) {
			return false, issue, nil
		}
		if !own {
			reviewer = decisionRow(reviewer, pr.ReviewDecision)
		}
	}
	r := e.pullRound(s.roundAt(), reviewer, pr, own)
	return r.waitsOnMergeState || r.outcome == roundApproved, issue, nil
}

// MergeStateReadOwed says whether a fact of pr, an open pull request the record holds, that moves
// neither its head nor its base would owe a read of GitHub's merge state as the record stands
// (mergeStateOwed, as a CI settlement of the recorded head weighs it): the round waits on GitHub's
// answer or an approval ends it, a technical review stands at a confirmed conflict, or a
// settlement decides a conflict again. A read such a fact asked for is held in memory
// (Config.ReadMergeState), so a restart ends it, and the daemon's start read reads the pull
// request in its place.
func (e *Engine) MergeStateReadOwed(ctx context.Context, tx pgx.Tx, pr record.PullRequest) (bool, error) {
	owed, _, err := e.mergeStateOwed(ctx, tx, &pr, causeHeadSettled)
	return owed, err
}

func settlementRedecidesConflict(s TaskScope, reviewer *record.PhaseRow, pr record.PullRequest) bool {
	at, hold := s.standing()
	if !classify.ConflictRound(pr) && !classify.FirstConflictReadWaits(pr) {
		return false
	}
	if _, owed := record.OwedMergeForward(pr, s.issue, nil, record.StandsAtOf(at, hold)); owed {
		return false
	}
	return classify.ConflictReadsHeadChecks(at, hold, s.reviewerRunsAt(at), s.walk.Line, reviewer, pr)
}

func (e *Engine) recordPass(ctx context.Context, tx pgx.Tx, s TaskScope, from, to phase.Phase, pr *record.PullRequest,
	waiting bool,
) error {
	issue, task := s.issue, s.walk.Task
	counts, err := e.store.ReturnCounts(ctx, tx, issue.Key, issue.Generation, task)
	if err != nil {
		return err
	}
	counts.Pass++
	if openMergeForHead(pr) || from == to && !phase.IsMovePair(from, to) {
		return e.store.PutReturnCounts(ctx, tx, issue.Key, issue.Generation, task, counts)
	}
	if counts.BackwardMoves == nil {
		counts.BackwardMoves = make(map[string]int, 1)
	}
	counts.BackwardMoves[phase.Pair(from, to)]++
	if err := e.store.PutReturnCounts(ctx, tx, issue.Key, issue.Generation, task, counts); err != nil {
		return err
	}
	if waiting {
		return nil
	}
	return e.fireWorkBackHooks(ctx, tx, s, from, to, counts.BackwardMoves, pr)
}

func openMergeForHead(pr *record.PullRequest) bool {
	if pr == nil {
		return false
	}
	ask, open := record.OpenMergeForward(*pr)
	return open && !ask.Withdrawn
}

func taskLabel(w Walk) string {
	if !w.Stored {
		return ""
	}
	return "task " + w.Task + ": "
}

func taskSentence(w Walk) string {
	if !w.Stored {
		return ""
	}
	return fmt.Sprintf(" %s: %s.", planTaskLabel, w.Task)
}
