package workflow

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func reviewKey(repo string, number int) PullRequestKey {
	return PullRequestKey{Repo: strings.ToLower(repo), Number: number}
}

func reviewPull(pr record.PullRequest) record.StepPullRequest {
	return record.StepPullRequest{Repo: pr.Repo, Number: pr.Number}
}

// A copied projection must never be adopted as a new direct review. Adopt even the pull
// requests whose first recount finds no vote.
func (e *Engine) adoptReviewRound(ctx context.Context, tx pgx.Tx, reviewer record.PhaseRow, pulls roundPulls, start time.Time) error {
	if pulls.own != nil {
		if err := e.store.AdoptLegacyReviewFacts(ctx, tx, reviewPull(*pulls.own), reviewer.Decision, start); err != nil {
			return err
		}
	}
	for i := range pulls.others {
		pr := &pulls.others[i]
		if err := e.store.AdoptLegacyReviewFacts(ctx, tx, reviewPull(*pr), pr.ReviewDecision, start); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) recountReviewRound(ctx context.Context, tx pgx.Tx, s TaskScope, reviewer *record.PhaseRow, pulls *roundPulls, waiting bool) error {
	entry, err := e.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return err
	}
	_, err = e.projectReviewRound(ctx, tx, s, reviewer, pulls, entry, "", waiting)
	return err
}

func (e *Engine) projectReviewRound(ctx context.Context, tx pgx.Tx, s TaskScope, reviewer *record.PhaseRow, pulls *roundPulls, entry record.Run, reviewerClaim claim.Token, waiting bool) (int64, error) {
	start := reviewRoundStart(s, entry)
	if err := e.adoptReviewRound(ctx, tx, *reviewer, *pulls, start); err != nil {
		return 0, err
	}
	count := reviewCountScope{start: start, claim: reviewerClaim, entry: entry.Entry.Entry,
		appLogin: e.cfg.ReviewAppLogin, commentReviews: e.cfg.CommentReviews,
		inactive:              !s.reviewRoundStands() || s.walk.Wait == record.StepWaitVerifying,
		waitingToStart:        s.walk.Wait == record.StepWaitJoin || s.walk.Wait == record.StepWaitAgent,
		waitingForAttestation: waiting}
	if s.plan != nil {
		task, _ := s.plan.TaskOf(s.walk.Task)
		count.held = task.ReviewRoundHeld
	}
	return e.writeReviewProjection(ctx, tx, s, reviewer, pulls, count)
}

func (e *Engine) writeReviewProjection(ctx context.Context, tx pgx.Tx, s TaskScope, reviewer *record.PhaseRow, pulls *roundPulls, count reviewCountScope) (int64, error) {
	keys := make([]record.StepPullRequest, 0, 1+len(pulls.others))
	shared := make(map[PullRequestKey]bool, 1+len(pulls.others))
	if pulls.own != nil {
		keys = append(keys, reviewPull(*pulls.own))
		shared[reviewKey(pulls.own.Repo, pulls.own.Number)] = true
	}
	for i := range pulls.others {
		pr := &pulls.others[i]
		keys = append(keys, reviewPull(*pr))
		shared[reviewKey(pr.Repo, pr.Number)] = mergesInRound(*pr, false)
	}
	if len(keys) == 0 {
		return 0, nil
	}
	facts, err := e.store.ReviewFacts(ctx, tx, keys)
	if err != nil {
		return 0, err
	}
	sources := make(map[PullRequestKey][]record.ReviewFact, len(keys))
	needClaim := false
	for _, fact := range facts {
		key := reviewKey(fact.Repo, fact.Number)
		sources[key] = append(sources[key], fact)
		needClaim = needClaim || fact.AppClaim != "" && count.isApp(fact)
	}
	if count.claim == "" && !count.commentReviews && !count.waitingToStart && needClaim {
		count.claim, err = e.reviewersClaim(ctx, tx, s)
		if err != nil {
			return 0, err
		}
	}
	var ownApp int64
	if pulls.own != nil {
		next, app := countReviews(count, pulls.own, true, reviewer.Decision, sources, shared)
		ownApp = app
		if next != reviewer.Decision {
			reviewer.Decision = nameReviewTarget(pulls.own, next, reviewer.Decision)
			if err := e.store.PutPhase(ctx, tx, *reviewer); err != nil {
				return 0, err
			}
		}
	}
	for i := range pulls.others {
		pr := &pulls.others[i]
		next, _ := countReviews(count, pr, false, pr.ReviewDecision, sources, shared)
		if next != pr.ReviewDecision {
			pr.ReviewDecision = next
			if err := e.store.SetLinkedReviewDecision(ctx, tx, pr.Repo, pr.Number, next); err != nil {
				return 0, err
			}
		}
	}
	return ownApp, nil
}

func (e *Engine) recountAfterAttestation(ctx context.Context, tx pgx.Tx, s TaskScope) error {
	return e.recountScopedReviews(ctx, tx, s, false)
}

func (e *Engine) recountLinkedReviewRound(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	plan, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	s := noPlanScope(issue)
	if plan != nil {
		task, ok := plan.MergingTask()
		if !ok {
			return nil
		}
		s, ok = scopeOn(issue, plan, task)
		if !ok {
			return nil
		}
		s, err = scopeWithRun(ctx, e.store, tx, s)
		if err != nil {
			return err
		}
	}
	if !s.reviewRoundStands() || s.walk.Wait == record.StepWaitVerifying {
		return nil
	}
	return e.recountScopedReviews(ctx, tx, s, s.walk.Wait == record.StepWaitAttestation)
}

func (e *Engine) recountScopedReviews(ctx context.Context, tx pgx.Tx, s TaskScope, waiting bool) error {
	own, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return err
	}
	pulls, err := e.roundPullsOn(ctx, tx, s, own)
	if err != nil {
		return err
	}
	reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return err
	}
	return e.recountReviewRound(ctx, tx, s, &reviewer, &pulls, waiting)
}
