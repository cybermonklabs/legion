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

func (e *Engine) technicalReviewReadOwed(s TaskScope, reviewer record.PhaseRow, pr *record.PullRequest) bool {
	issue, at := s.issue, s.at()
	if reviewer.Role != claim.RoleReviewer || e.cfg.ReadMergeState == nil || !s.reviewOpen() || !record.InWorkflow(issue) || !classify.ReviewedConflictingHead(&reviewer, pr) {
		return false
	}
	_, owed := record.OwedMergeForward(*pr, issue, nil, at)
	return !owed
}

// ConflictReviewer is the reviewer's own phases row for pr's task, as store holds it in tx, and
// false where that task's reviewer's step does not run where it stands (TaskScope.reviewOpen: in
// reviewing, or at a join whose reviewer's step runs) or the record holds no issue of pr. The task's
// scope (pullRequestScopeIn) selects the task whose branch pr is on, else the task that merges.
// taskReviewer reads the role's row where that task stands, as mergeability weighs the conflict
// it confirms. Every planned step, including one of a plan of one task, reads its own row; a run
// with no plan rows reads the role's row now.
func ConflictReviewer(ctx context.Context, store record.Store, tx pgx.Tx, pr record.PullRequest) (record.PhaseRow, bool, error) {
	issue, err := store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return record.PhaseRow{}, false, err
	}
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return record.PhaseRow{}, false, err
	}
	s, err := pullRequestScopeIn(*issue, stored, pr)
	if err != nil {
		return record.PhaseRow{}, false, err
	}
	if !s.reviewOpen() {
		return record.PhaseRow{}, false, nil
	}
	rows, err := store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return record.PhaseRow{}, false, err
	}
	_, row := taskReviewer(s, rows)
	return row, true, nil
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

func (e *Engine) finishDeferredReview(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pr *record.PullRequest, by string) error {
	issue, at := s.issue, s.at()
	if !record.InWorkflow(issue) {
		return nil
	}
	if _, owed := record.OwedMergeForward(*pr, issue, nil, at); owed {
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
	return e.tellStuckReview(ctx, tx, s, e.reviewRound(s.roundAt(), row, pulls), by)
}

func (e *Engine) tellStuckReview(ctx context.Context, tx pgx.Tx, s TaskScope, r round, by string) error {
	issue := s.issue
	var reviewer claim.Token
	if recordsSteps(issue) {
		var err error
		reviewer, err = e.taskWorkerOf(ctx, tx, s, claim.RoleReviewer)
		if err != nil {
			return err
		}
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

type dueWait struct {
	row   *record.PhaseRow
	issue *record.Issue
	scope TaskScope
	found bool
	pr    *record.PullRequest
	read  bool
}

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
	plans := make(map[string]*record.StoredPlan)
	waits := make([]dueWait, len(due))
	for i := range due {
		row := &due[i]
		wait := dueWait{row: row, issue: byKey[row.Issue]}
		if issue := wait.issue; issue != nil && record.InWorkflow(*issue) {
			stored, seen := plans[row.Issue]
			if !seen {
				if stored, err = records.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
					return nil, err
				}
				plans[row.Issue] = stored
			}
			if row.StepTask == "" {
				if wait.scope, err = standingScopeOn(*issue, stored); err != nil {
					return nil, err
				}
				wait.found = true
			} else {
				wait.scope, wait.found = scopeOrNoPlan(*issue, stored, row.StepTask)
			}
		}
		waits[i] = wait
	}
	return waits, nil
}

func (w *dueWait) heldForRound() bool {
	s := w.scope
	return w.found && s.at() == phase.Held && (s.placedAt() == phase.Reviewing || s.joinsReview(s.placedAt()))
}

func (w *dueWait) acts(ctx context.Context, tx pgx.Tx, records record.Store) (bool, error) {
	switch {
	case !w.found:
		return true, nil
	case w.heldForRound():
		return false, nil
	case w.scope.reviewOpen():
		return true, nil
	}
	pr, err := w.heldOn(ctx, tx, records)
	return err == nil && pr == nil, err
}

func (w *dueWait) heldOn(ctx context.Context, tx pgx.Tx, records record.Store) (*record.PullRequest, error) {
	if w.read {
		return w.pr, nil
	}
	if w.found && w.row.Decision != nil && w.row.Decision.DeferredStuck != nil {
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
		if err := e.finishDeferredReview(ctx, tx, wait.scope, *wait.row, wait.pr, "the wait for a merge-state answer expired"); err != nil {
			return err
		}
	}
	return nil
}
