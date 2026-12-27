package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// technicalReviewReadOwed is the rule both the completion and the read scheduler use, of s's task
// and reviewer, its reviewer's row: owed only for the reviewer's own row (never the report of
// another step of a join, as the tester's of tester+reviewer), where the task's reviewer's step
// runs where the task stands (TaskScope.reviewOpen: in reviewing, or at a join whose reviewer's
// step runs), the phase the task stands at being its standing (TaskScope.at).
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

// clearDeferredReview ends the dead wait row holds (dueWait.heldOn's nil): its issue is gone or out
// of the workflow, its task is gone, or its pull request is gone, another issue's, or no longer
// open at the head and handoff the wait was written for. No expiry of the core's can reach such a
// wait, since none names it, so the sweep clears the row's own record of it.
func (e *Engine) clearDeferredReview(ctx context.Context, tx pgx.Tx, row record.PhaseRow) error {
	decision := *row.Decision
	decision.DeferredStuck = nil
	row.Decision = &decision
	if decision.Refused == "" && decision.State == "" && len(decision.Stuck) == 0 {
		row.Decision = nil
	}
	return e.store.PutPhase(ctx, tx, row)
}

// finishDeferredReview hands the core the expiry of the wait row holds on pr
// (CauseDeferredReviewExpired), in the sweep's transaction, the wait as the record holds it: the
// core alone matches the wait, ends it and decides whether to tell the owner, an owed merge forward
// of the conflicting head taking the notice's place. A lingering tree leaves the wait pending, as
// the core does, and hands the core nothing: the expiry's key, once spent, would never reach the
// core again. A core that holds the issue for its plan's unrecorded needs applies nothing, and the
// sweep goes on (pastTheSinksHold): the wait stays on the row, due, and the sweep after the hold
// ends hands it on.
func (e *Engine) finishDeferredReview(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pr *record.PullRequest) error {
	issue := s.issue
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
<<<<<<< HEAD
	const cause = coreworkflow.CauseDeferredReviewExpired
	task := s.taskID.String()
	kind := fmt.Sprintf("%s:%d:%s:%s:%d", cause, issue.Generation, task, row.HandoffRecord, row.HandoffVersion)
	key := pullRequestEventKey(kind, *pr, row.CompletedAt)
	return pastTheSinksHold(e.coreEvents.PullRequest(ctx, tx, issue.Key, key, task, *pr, false, "", false, cause, e.now()))
||||||| merged common ancestors
	if err := e.clearDeferredReview(ctx, tx, row); err != nil {
		return err
	}
	pulls, err := e.roundPullsAt(ctx, tx, s, pr)
	if err != nil {
		return err
	}
	return e.tellStuckReview(ctx, tx, s, e.reviewRound(s.roundAt(), row, pulls), by)
}

// tellStuckReview tells the architect about this task's stuck review round. Its topic names the
// reviewer claim of this task's stored run, not a reviewer working another task.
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
=======
	if err := e.clearDeferredReview(ctx, tx, row); err != nil {
		return err
	}
	if s.walk.PullRequestWork {
		// A deciding review replaces the pending mark. This notice is for the report that
		// left the review undecided, not a decision about whether the step can end.
		return e.tellStuckReview(ctx, tx, s, round{reason: e.undecidedReason(row, *pr)}, by)
	}
	pulls, err := e.roundPullsAt(ctx, tx, s, pr)
	if err != nil {
		return err
	}
	return e.tellStuckReview(ctx, tx, s, e.reviewRound(s.roundAt(), row, pulls), by)
}

// tellStuckReview tells the architect about this task's stuck review round. Its topic names the
// reviewer claim of this task's stored run, not a reviewer working another task.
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
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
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
// with its issue, nil where the project holds none, and the scope of the task whose round the wait
// is of: the row's own task (record.PhaseRow.StepTask, scopeOrNoPlan), or, for a row that names no
// task, the task where the issue stands (standingScopeOn). found is false where the issue is gone
// or out of the workflow, or its plan holds no such task. Once heldOn has read (read), pr is the
// pull request the wait still holds on.
type dueWait struct {
	row   *record.PhaseRow
	issue *record.Issue
	scope TaskScope
	found bool
	pr    *record.PullRequest
	read  bool
}

// dueWaits is the waits of project due at at, by issue, each with its task's scope, the plan of
// each issue read once.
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

// heldForRound says whether w's task stands held from the round the wait is of: from reviewing,
// or from a join that holds the reviewer's step (TaskScope.joinsReview). The release of the hold
// puts the task back at its review, where the wait still stands for the round it held.
func (w *dueWait) heldForRound() bool {
	s := w.scope
	return w.found && s.at() == phase.Held && (s.placedAt() == phase.Reviewing || s.joinsReview(s.placedAt()))
}

// acts reports whether the entry sweep acts on w, the one rule the gate and the sweep share: the
// sweep leaves the wait of a task held from its round (heldForRound), whatever its pull request
// holds, and a wait that still holds (heldOn) on a task whose review is not open
// (TaskScope.reviewOpen), in serial testing, for the serial review that follows; it acts on every
// other due wait, clearing a dead one even there, one whose issue or task is gone, and expiring
// one that holds where the task's review is open. So acts reads w's pull request only where w's
// review is not open.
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

// heldOn is the pull request w's wait still holds on (deferredReviewOf), one of w's issue, or nil
// where the wait is dead: its issue is gone or out of the workflow, its task is gone, or its pull
// request is gone, another issue's, or no longer open at the head and handoff the wait was written
// for. The wait names the pull request whose merge state it waits for, the task's own or one the
// issue links (record.DeferredReviewStuck's Repo and Number). It reads the pull request once for w.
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

// expireDeferredReviews runs on the entry sweep. GitHub need not give an answer, and
// neither the wait nor its deadline is lost on restart. It reads each due wait it acts on
// before it changes any: then it clears each dead wait (clearDeferredReview) and hands the core the
// expiry of each that still holds (finishDeferredReview), on the scope of the task whose round it is
// of, so the notice names that task's own reviewer.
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
		if err := e.finishDeferredReview(ctx, tx, wait.scope, *wait.row, wait.pr); err != nil {
			return err
		}
	}
	return nil
}
