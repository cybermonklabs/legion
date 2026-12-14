package workflow

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// technicalReviewReadOwed is the rule both the completion and the read scheduler use.
func (e *Engine) technicalReviewReadOwed(issue record.Issue, reviewer record.PhaseRow, pr *record.PullRequest) bool {
	if reviewer.Role != claim.RoleReviewer || e.cfg.ReadMergeState == nil || !issue.ReviewOpen() || !record.InWorkflow(issue) || !classify.ReviewedConflictingHead(&reviewer, pr) {
		return false
	}
	_, owed := record.OwedMergeForward(*pr, issue, issue.Phase)
	return !owed
}

func reviewDecisionCopy(decision *record.ReviewDecision) record.ReviewDecision {
	if decision != nil {
		return *decision
	}
	return record.ReviewDecision{}
}

func deferredReviewOf(row record.PhaseRow, pr *record.PullRequest) *record.DeferredReviewStuck {
	if row.Decision == nil || pr == nil || pr.State != record.PullRequestOpen {
		return nil
	}
	waiting := row.Decision.DeferredStuck
	if waiting == nil || waiting.Repo != pr.Repo || waiting.Number != pr.Number || waiting.Head != pr.HeadSHA ||
		waiting.HandoffRecord != row.HandoffRecord || waiting.HandoffVersion != row.HandoffVersion {
		return nil
	}
	return waiting
}

func (e *Engine) clearDeferredReview(ctx context.Context, tx pgx.Tx, row record.PhaseRow) error {
	decision := *row.Decision
	decision.DeferredStuck = nil
	row.Decision = &decision
	if decision.Refused == "" && decision.State == "" {
		row.Decision = nil
	}
	return e.store.PutPhase(ctx, tx, row)
}

// finishDeferredReview consumes the wait in the transaction that sends its notice. An open
// merge request takes the notice's place. A lingering tree leaves the notice pending. s is the
// scope of the task whose round the wait is of, the one pr's facts are read on (pullRequestScope).
func (e *Engine) finishDeferredReview(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pr *record.PullRequest, by string) error {
	issue := s.issue
	if !record.InWorkflow(issue) {
		return nil
	}
	if _, owed := record.OwedMergeForward(*pr, issue, issue.Phase); owed {
		return e.clearDeferredReview(ctx, tx, row)
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	if err := e.clearDeferredReview(ctx, tx, row); err != nil {
		return err
	}
	pulls, err := e.roundPullsAt(ctx, tx, s, pr)
	if err != nil {
		return err
	}
	return e.tellStuckReview(ctx, tx, issue, e.reviewRound(issue, row, pulls), by)
}

// tellStuckReview tells the architect a stuck review round, in a notice whose summary is by and
// whose topic is the topic of the claim of the worker on the reviewer's step (stepWorker).
// With no reviewer claim, the notice has no topic.
func (e *Engine) tellStuckReview(ctx context.Context, tx pgx.Tx, issue record.Issue, r round, by string) error {
	reviewer, err := e.stepWorker(ctx, tx, issue, claim.RoleReviewer, nil)
	if err != nil {
		return err
	}
	var topic string
	if reviewer != "" {
		topic = notify.RoleTopicPrefix + string(reviewer)
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "review-stuck", Role: claim.RoleReviewer, Phase: phase.Reviewing,
		Summary: by, Reason: r.reason, Topic: topic})
}

// HasDeferredReviewDue lets the daemon skip an entry sweep when no review needs it: it answers
// whether the sweep acts on any due wait (dueWait.acts), and reads no further than the first one.
// The sweep reads the waits again in its fact's own transaction, so the gate reads a wait's pull
// request only where acts needs it, and the sweep's read of every other is the only one.
func HasDeferredReviewDue(ctx context.Context, tx pgx.Tx, records record.Store, project string, at time.Time) (bool, error) {
	waits, err := dueWaits(ctx, tx, records, project, at)
	if err != nil {
		return false, err
	}
	for i := range waits {
		if acts, err := waits[i].acts(ctx, tx, records); err != nil || acts {
			return acts, err
		}
	}
	return false, nil
}

// dueWait is a reviewer's row whose wait for a merge-state answer is due (DeferredReviewRows),
// with its issue, nil where the project holds none. Once heldOn has read (read), pr is the pull
// request the wait still holds on.
type dueWait struct {
	row   *record.PhaseRow
	issue *record.Issue
	pr    *record.PullRequest
	read  bool
}

// dueWaits is the waits of project due at at, by issue.
func dueWaits(ctx context.Context, tx pgx.Tx, records record.Store, project string, at time.Time) ([]dueWait, error) {
	due, err := records.DeferredReviewRows(ctx, tx, project, at.Add(-classify.NullMergeableTellAfter))
	if err != nil || len(due) == 0 {
		return nil, err
	}
	keys := make([]string, 0, len(due))
	for i := range due {
		keys = append(keys, due[i].Issue)
	}
	issues, err := records.IssuesOf(ctx, tx, project, keys)
	if err != nil {
		return nil, err
	}
	byKey := make(map[string]*record.Issue, len(issues))
	for i := range issues {
		byKey[issues[i].Key] = &issues[i]
	}
	waits := make([]dueWait, len(due))
	for i := range due {
		waits[i] = dueWait{row: &due[i], issue: byKey[due[i].Issue]}
	}
	return waits, nil
}

// acts reports whether the entry sweep acts on w, the one rule the gate and the sweep share: the
// sweep leaves a wait that still holds (heldOn) on an issue whose review is not open, in serial
// testing, for the serial review that follows, and acts on every other due wait, clearing a dead
// one even there and expiring one that holds. So acts reads w's pull request only where w's
// review is not open.
func (w *dueWait) acts(ctx context.Context, tx pgx.Tx, records record.Store) (bool, error) {
	if w.issue == nil || w.issue.ReviewOpen() {
		return true, nil
	}
	pr, err := w.heldOn(ctx, tx, records)
	return err == nil && pr == nil, err
}

// heldOn is the pull request w's wait still holds on (deferredReviewOf), one of w's issue, or nil
// where the wait is dead: its issue is gone or out of the workflow, or its pull request is gone,
// another issue's, or no longer open at the head and handoff the wait was written for. It reads
// the pull request once for w.
func (w *dueWait) heldOn(ctx context.Context, tx pgx.Tx, records record.Store) (*record.PullRequest, error) {
	if w.read {
		return w.pr, nil
	}
	if w.issue != nil && record.InWorkflow(*w.issue) && w.row.Decision != nil && w.row.Decision.DeferredStuck != nil {
		waiting := w.row.Decision.DeferredStuck
		pr, err := records.PullRequestRowByNumber(ctx, tx, waiting.Repo, waiting.Number)
		if err != nil {
			return nil, err
		}
		if pr != nil && pr.Issue == w.issue.Key && deferredReviewOf(*w.row, pr) != nil {
			w.pr = pr
		}
	}
	w.read = true
	return w.pr, nil
}

// expireDeferredReviews runs on the entry sweep. GitHub need not give an answer, and
// neither the wait nor its deadline is lost on restart. It reads each due wait it acts on
// before it changes any: then it clears each dead wait and expires each that still holds.
func (e *Engine) expireDeferredReviews(ctx context.Context, tx pgx.Tx) error {
	waits, err := dueWaits(ctx, tx, e.store, e.cfg.Project, e.now())
	if err != nil {
		return err
	}
	acted := waits[:0]
	for i := range waits {
		acts, err := waits[i].acts(ctx, tx, e.store)
		if err == nil && acts {
			_, err = waits[i].heldOn(ctx, tx, e.store)
		}
		if err != nil {
			return err
		}
		if acts {
			acted = append(acted, waits[i])
		}
	}
	for i := range acted {
		wait := &acted[i]
		if wait.pr == nil {
			if err := e.clearDeferredReview(ctx, tx, *wait.row); err != nil {
				return err
			}
			continue
		}
		s, err := pullRequestScope(ctx, e.store, tx, *wait.issue, *wait.pr)
		if err != nil {
			return err
		}
		if err := e.finishDeferredReview(ctx, tx, s, *wait.row, wait.pr, "the wait for a merge-state answer expired"); err != nil {
			return err
		}
	}
	return nil
}
