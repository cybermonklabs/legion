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
	return e.store.PutPhase(ctx, tx, withoutDeferredReview(row))
}

// withoutDeferredReview is row with its wait for a merge-state answer gone, and with no decision
// where nothing else is left of it.
func withoutDeferredReview(row record.PhaseRow) record.PhaseRow {
	decision := *row.Decision
	decision.DeferredStuck = nil
	row.Decision = &decision
	if decision.Refused == "" && decision.State == "" {
		row.Decision = nil
	}
	return row
}

// finishDeferredReview consumes the wait in the transaction that sends its notice. An open
// merge request takes the notice's place. A lingering tree leaves the notice pending. s is the
// scope of the task whose round the wait is of, the one pr's facts are read on (pullRequestScope),
// and the phase its reviewer's step stands at is that task's standing (TaskScope.at). The notice
// is the round's, so the same transaction writes back each decision of the round the record set
// aside on this read (writeBackSetAside), and no later sweep tells the round for it
// (tellSetAsideRound).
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
	row = withoutDeferredReview(row)
	pulls, err := e.roundPullsAt(ctx, tx, s, pr)
	if err != nil {
		return err
	}
	if err := e.writeBackSetAside(ctx, tx, row, pulls); err != nil {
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
// pull request the wait still holds on. A row that holds no wait has its open round's pull requests
// in pulls once readSetAsideRound has read them (open).
type dueWait struct {
	row   *record.PhaseRow
	issue *record.Issue
	scope TaskScope
	found bool
	pr    *record.PullRequest
	read  bool
	open  bool
	pulls roundPulls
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
// before it changes any: then it clears each dead wait and expires each that still holds, on the
// scope of the task whose round it is of, so the notice names that task's own reviewer. A due row
// that holds no wait is one the record read with a person's approval stored with no head
// (DeferredReviewRows), which tellSetAsideRound settles; its round is read before any wait is
// changed too (readSetAsideRound).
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
		if err == nil && acts && holdsNoWait(*waits[i].row) {
			err = e.readSetAsideRound(ctx, tx, &waits[i])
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
		if holdsNoWait(*wait.row) {
			if err := e.tellSetAsideRound(ctx, tx, wait); err != nil {
				return err
			}
			continue
		}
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

// holdsNoWait says whether row, a due reviewer's row, holds no wait for a merge-state answer.
func holdsNoWait(row record.PhaseRow) bool {
	return row.Decision == nil || row.Decision.DeferredStuck == nil
}

// setAsideRoundSummary is the summary of a notice told for a round only because a decision the
// record set aside on its read made it stuck in a new way (settleRound, tellSetAsideRound).
const setAsideRoundSummary = "the daemon's upgrade set aside a person's approval stored with no commit"

// readSetAsideRound reads the pull requests of w's round where its review is open (open, pulls),
// before the sweep writes anything: another wait's settlement may write back a decision of this
// round, and w's round must still be judged as it stood with that decision stored.
func (e *Engine) readSetAsideRound(ctx context.Context, tx pgx.Tx, w *dueWait) error {
	if w.open = w.found && w.scope.reviewOpen(); !w.open {
		return nil
	}
	own, err := e.scopePullRequestRow(ctx, tx, w.scope)
	if err != nil {
		return err
	}
	w.pulls, err = e.roundPullsOn(ctx, tx, w.scope, own)
	return err
}

// tellSetAsideRound settles w, a completed reviewer's row that holds no wait, which the entry
// sweep reads because it, or a pull request of its issue, holds a person's approval stored with no
// head (record.HeadlessApprovalRefused). Where w's round is open it settles the round against the
// round as it stood with those approvals stored (settleRound, storedRound): the record's read, not
// a fact, moved the round, so the sweep tells it once, only where it is stuck in a new way, and
// through settleRound's rules. It writes the row and each such pull request of the issue as the
// record reads them (retireStoredHeadlessApprovals), so the sweep reads none of them again.
func (e *Engine) tellSetAsideRound(ctx context.Context, tx pgx.Tx, w *dueWait) error {
	if w.row.Decision != nil {
		if err := e.clearDeferredReview(ctx, tx, *w.row); err != nil {
			return err
		}
	}
	if w.open {
		stored := *w.row
		stored.Decision = asStoredDecision(stored.Decision)
		before := e.reviewRound(w.scope.roundAt(), stored, w.pulls.asStored())
		if _, err := e.settleRound(ctx, tx, w.scope, *w.row, w.pulls, before, setAsideRoundSummary); err != nil {
			return err
		}
	}
	return e.retireStoredHeadlessApprovals(ctx, tx, w.row.Issue)
}

// retireStoredHeadlessApprovals writes each pull request of issue that holds a person's approval
// stored with no head as the record reads it, the refusal record.HeadlessApprovalRefused, so no
// later entry sweep reads its issue's rows for it (record.Store.DeferredReviewRows).
func (e *Engine) retireStoredHeadlessApprovals(ctx context.Context, tx pgx.Tx, issue string) error {
	held, err := e.store.StoredHeadlessApprovalPullRequests(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, pr := range held {
		if err := e.rewritePullRequest(ctx, tx, pr.Repo, pr.Number); err != nil {
			return err
		}
	}
	return nil
}

// rewritePullRequest writes the pull request number of repo as the record reads it.
func (e *Engine) rewritePullRequest(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	whole, err := e.pullRequest(ctx, tx, repo, number)
	if err != nil || whole == nil {
		return err
	}
	return e.putPullRequest(ctx, tx, *whole)
}

// storedRound is the round of row and pulls with each decision the record set aside on this read
// as it is stored (asStoredDecision), and whether any decision of them was.
func (e *Engine) storedRound(s TaskScope, row record.PhaseRow, pulls roundPulls) (round, bool) {
	setAside := row.Decision != nil && row.Decision.SetAsideOnRead
	pulls.each(func(pr record.PullRequest) {
		setAside = setAside || pr.ReviewDecision != nil && pr.ReviewDecision.SetAsideOnRead
	})
	if !setAside {
		return round{}, false
	}
	row.Decision = asStoredDecision(row.Decision)
	return e.reviewRound(s.roundAt(), row, pulls.asStored()), true
}

// writeBackSetAside writes row and each pull request of pulls whose decision the record set aside
// on this read in that decision's new form, so the entry sweep reads none of them for it
// (record.Store.DeferredReviewRows).
func (e *Engine) writeBackSetAside(ctx context.Context, tx pgx.Tx, row record.PhaseRow, pulls roundPulls) error {
	if row.Decision != nil && row.Decision.SetAsideOnRead {
		if err := e.store.PutPhase(ctx, tx, row); err != nil {
			return err
		}
	}
	var err error
	pulls.each(func(pr record.PullRequest) {
		if err == nil && pr.ReviewDecision != nil && pr.ReviewDecision.SetAsideOnRead {
			err = e.rewritePullRequest(ctx, tx, pr.Repo, pr.Number)
		}
	})
	return err
}

// asStoredDecision is d as it is stored where the record read it as set aside
// (record.ReviewDecision.SetAsideOnRead): a person's approval with no head. Every other decision
// is d itself.
func asStoredDecision(d *record.ReviewDecision) *record.ReviewDecision {
	if d == nil || !d.SetAsideOnRead {
		return d
	}
	stored := *d
	stored.State, stored.Person, stored.Refused, stored.SetAsideOnRead = "approved", true, "", false
	return &stored
}

// each calls f with the round's own pull request, where it has one, and each other.
func (p roundPulls) each(f func(record.PullRequest)) {
	if p.own != nil {
		f(*p.own)
	}
	for _, pr := range p.others {
		f(pr)
	}
}

// asStored is p with each decision as it is stored (asStoredDecision), copied, so p is unchanged.
func (p roundPulls) asStored() roundPulls {
	stored := roundPulls{others: make([]record.PullRequest, len(p.others))}
	if p.own != nil {
		own := *p.own
		own.ReviewDecision = asStoredDecision(own.ReviewDecision)
		stored.own = &own
	}
	for i, pr := range p.others {
		pr.ReviewDecision = asStoredDecision(pr.ReviewDecision)
		stored.others[i] = pr
	}
	return stored
}
