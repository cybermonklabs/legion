package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The doors below are the engine's writes and reads the workflow core's adapter
// (internal/corerun/workflowcore) carries the core's effects through and loads its state with. They
// take and answer record types alone, since the adapter reaches the engine through an interface of
// its own and imports no internal/workflow: the engine's own tests build that adapter over their
// engine.

// StartStep starts role's step of task on issue, the step the task stands at as the record holds it
// once its move is written, as a move's start does (start): the task its worker is told is composed
// from where the work stands, the report of the step that ended, handoff, the row that report
// completed (startReport), and the move's reason; the entry is raised and the run opened (enter),
// and the start is queued (started), naming owed, the core's owe_task effect it carries out. from
// is the phase the move left and movedBack whether it went back.
func (e *Engine) StartStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role, handoff record.PhaseRow,
	from phase.Phase, movedBack bool, reason string, owed int64,
) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	return e.startWith(ctx, tx, s, role, record.WaitedStart{StartReport: startReport(issue, handoff), StartReason: reason, StepWaitFrom: from,
		StartMovedBack: movedBack}, startMarks{owedEffect: owed}, taskPull{})
}

// CloseHeld says whether a merge of issue GitHub already made waits in merging rather than closing
// at the move into merging, as startMove reads it: a link of the issue's set holds its close
// (setHolds), or this process's boot has not yet taken the links of the running issues (awaitsBoot).
func (e *Engine) CloseHeld(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key)
	if err != nil || len(holds) > 0 {
		return len(holds) > 0, err
	}
	return e.awaitsBoot(ctx, tx)
}

// TellCloseHolds tells issue's architect of each link of its set that holds the close of a merge
// already made and that no notice named yet (setHolds, tellHolds), as the take of that merge at the
// move into merging does; nothing where no link holds, the boot's wait among them.
func (e *Engine) TellCloseHolds(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key)
	if err != nil {
		return err
	}
	return e.tellHolds(ctx, tx, issue, holds)
}

// RecordDefect records text as a defect of issue that the workflow core found (its record_defect):
// a failed step of a task that implements nothing, which no return can take back. It is the write a
// role's report_defect makes (defectReport) past that report's gates, which judge a role's call and
// not the core's finding: a defect whose text, trimmed with its white space folded, is an open
// reported defect's of the issue is that defect, and nothing is written; otherwise the defect is
// recorded at the issue's generation for role at head, the stored wait that close-wait.md renders
// names it (waitNamesDefects), and the owning architect is told (defect-reported). The next change
// of the issue carries it (R22).
func (e *Engine) RecordDefect(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, head, text string) error {
	open, err := e.store.OpenDefects(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	for _, defect := range open {
		if defect.Kind == record.DefectKindDefect && foldedDefectText(defect.Text) == foldedDefectText(text) {
			return nil
		}
	}
	id, err := e.store.PutDefect(ctx, tx, record.Defect{Issue: issue.Key, Generation: issue.Generation, Kind: record.DefectKindDefect,
		Text: strings.TrimSpace(text), Role: role, Head: head, ReportedAt: e.now()})
	if err != nil {
		return err
	}
	if err := e.waitNamesDefects(ctx, tx, issue, nil); err != nil {
		return err
	}
	if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "defect-reported", Role: claim.RoleArchitect, Reason: fmt.Sprintf(
		"Legion recorded defect %d of %s at head %s, the %s's failure that no return can take back: %s The next change of %s carries it after the merge; withdraw it with withdraw_defect where it is no defect.",
		id, issue.Key, head, role, strings.TrimSpace(text), issue.Key)}); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a defect of the change was recorded", "issue", issue.Key, "defect", id, "role", role,
		"phase", issue.Phase, "generation", issue.Generation)
	return nil
}

// EnterStep moves task id of issue into place, the place the workflow core chose, whose phase is
// to, through the engine's own move (arrive, then startMove), which every mover shares: the task's
// move, the Dispatch status, the issue's write and its marks; the waits the move ends, the clear of
// the starting role's handoff, the start of the step with the sign-off mark and owed, the core's
// owe_task effect it carries out; the retro beside the merge, the news, the merge forward and the
// take of a merge already made. It enters place and no other: the move's own place is the core's.
// The end of the run the task left is the core's too (its end_step): arrive's naming of that end
// is put back as the core left it. handoff is the report of the step that ended, movedBack whether
// the move went back and reason its reason. The core tells the move's notices itself, so the move
// tells none.
func (e *Engine) EnterStep(ctx context.Context, tx pgx.Tx, issue record.Issue, id string, place record.TaskPlace, to phase.Phase,
	handoff record.PhaseRow, movedBack bool, reason string, owed int64,
) error {
	s, err := e.scopeOf(ctx, tx, issue, id)
	if err != nil {
		return err
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return err
	}
	pull := startPullFrom(s, pr)
	runs, err := factRunsOf(ctx)
	if err != nil {
		return err
	}
	left, standing := standingStep(s)
	at := runAt{issue: issue.Key, generation: issue.Generation, place: left.place}
	named, wasNamed := runs.ends[at]
	from, _, err := e.arrive(ctx, tx, &s, coreTrigger(handoff, movedBack), to, place, nil, handoff, pr, reason)
	if err != nil {
		return err
	}
	switch {
	case standing && wasNamed:
		runs.ends[at] = named
	case standing:
		delete(runs.ends, at)
	}
	if s.walk.Place != place {
		return fmt.Errorf("enter task %s of %s at %v: the engine's move left it at %v", id, issue.Key, place, s.walk.Place)
	}
	return e.startMove(ctx, tx, s, pr, moveStart{into: to, role: s.walk.endingRole(to), pull: pull, owedEffect: owed,
		start: record.WaitedStart{StartReport: startReport(issue, handoff), StartReason: reason, StepWaitFrom: from, StartMovedBack: movedBack}})
}

// coreTrigger is the trigger of the engine's table a completion of handoff's role would be, which a
// move the core chose names in the engine's journal: the planner's, the implementer's, the tester's
// and the reviewer's own, and a step's pass or fail for any other role.
func coreTrigger(handoff record.PhaseRow, movedBack bool) TriggerKind {
	switch handoff.Role {
	case claim.RolePlanner:
		return TriggerPlannerCompleted
	case claim.RoleImplementer:
		return TriggerImplementationReady
	case claim.RoleTester:
		if movedBack {
			return TriggerTesterFailed
		}
		return TriggerTesterPassed
	case claim.RoleReviewer:
		if movedBack {
			return TriggerReviewRejected
		}
		return TriggerReviewApproved
	}
	if movedBack {
		return TriggerStepFailed
	}
	return TriggerStepPassed
}

// SendOwedEntryOfStep is SendOwedEntry on the scope of step of issue (ScopeOfStep).
func (e *Engine) SendOwedEntryOfStep(ctx context.Context, tx pgx.Tx, issue record.Issue, step record.RunningStep, run record.Run) error {
	s, err := e.ScopeOfStep(ctx, tx, issue, step)
	if err != nil {
		return err
	}
	return e.SendOwedEntry(ctx, tx, s, step.Role, run)
}

// JudgeClose is the judge of issue's close (judgeClose), which the merger's completion in verifying
// asks again once the record no longer owes it.
func (e *Engine) JudgeClose(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	return e.judgeClose(ctx, tx, issue)
}

// FactOpen says whether ctx carries one of the engine's facts already (OpenFact): the fact of a
// handler whose event the core applies inside it, which that fact settles.
func (e *Engine) FactOpen(ctx context.Context) bool {
	_, ok := ctx.Value(factRunsKey{}).(*factRuns)
	return ok
}

// PutTaskStanding writes issue where its tasks put it once the core moved task (putScope): the copy
// of its phase and hold, and, where that phase is another than the copy names, the phase's
// Dispatch status, its write queued, and the run's mark, as a move's write of the issue does.
func (e *Engine) PutTaskStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	_, err = e.putScope(ctx, tx, &s)
	return err
}

// NameStepEnd names how the run of the step at place of issue ended, which the fact's settle, or
// the start of the next step before it (settleStart), writes (nameEnd): result, the step place the
// work returns to (nil for none), the handoff record of the completion that ended it, and the commit
// it ended at ("" for the head of the run's pull request).
func (e *Engine) NameStepEnd(ctx context.Context, issue record.Issue, place record.StepPlace, result string, returnedTo *int, report, commit string) error {
	return e.nameEnd(ctx, issue, standing{place: place}, StepEnd{Result: StepResult(result), ReturnedTo: returnedTo, Report: report, Commit: commit})
}

// ReportEndedStep adds report, a completion's handoff record, to the record of ref, a run of task's
// step that a move already ended (reportEndedStep).
func (e *Engine) ReportEndedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, ref record.StepRef, report string) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	return e.reportEndedStep(ctx, tx, s, ref, report)
}

// RateRetro writes the retro's rating of the plan onto the record of task's retro (rateRetro).
func (e *Engine) RateRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, rating record.PlanRating) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	return e.rateRetro(ctx, tx, s, rating)
}

// ReadMergeStateOnCommit asks GitHub's merge state of the pull request repo#number once the
// transaction on ctx commits, as a reviewer's completion whose read is owed asks it; nothing where
// the deployment reads none.
func (e *Engine) ReadMergeStateOnCommit(ctx context.Context, repo string, number int) {
	if e.cfg.ReadMergeState == nil {
		return
	}
	read := PullRequestKey{Repo: repo, Number: number}
	store.OnCommit(ctx, func() { e.cfg.ReadMergeState(read) })
}

// ReviewRoundCap is the deployment's review round cap (Config.ReviewRoundCap).
func (e *Engine) ReviewRoundCap() int { return e.cfg.ReviewRoundCap }

// LinkedPullRequests is each open linked pull request issue's roles work beside own, its own pull
// request (nil for none), as the review round reads them (issuePullRequests).
func (e *Engine) LinkedPullRequests(ctx context.Context, tx pgx.Tx, issue record.Issue, own *record.PullRequest) ([]record.PullRequest, error) {
	pulls, err := e.issuePullRequests(ctx, tx, issue, own)
	return pulls.scoped, err
}

// PutLinkedDecision writes decision, nil for none, as the review decision the linked pull request
// repo#number holds of its own, as the reviewer's start clears it (clearLinkedDecisions) and a stuck
// round's told mark writes it.
func (e *Engine) PutLinkedDecision(ctx context.Context, tx pgx.Tx, repo string, number int, decision *record.ReviewDecision) error {
	pr, err := e.pullRequest(ctx, tx, repo, number)
	if err != nil || pr == nil {
		return err
	}
	pr.ReviewDecision = decision
	return e.putPullRequest(ctx, tx, *pr)
}

// HeadChecks is the line of each check run GitHub reported on pr's head (headChecks).
func (e *Engine) HeadChecks(pr record.PullRequest) string { return headChecks(pr) }

// ProvenReview is the head run proves a review read (provenReview), "" for none: the head
// reviewHistoryRow credits from before the review history to such a run.
func (e *Engine) ProvenReview(run record.Run) string { return provenReview(run) }

// TaskWorker is the claim of the worker on role's step of task on issue (taskWorkerOf): the claim of
// the task's open run of role where it is the project's, else the role's own claim.
func (e *Engine) TaskWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role) (claim.Token, error) {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return "", err
	}
	return e.taskWorkerOf(ctx, tx, s, role)
}

// ChildrenOpen is each open Dispatch child under issue that holds a phase's start (childrenOpen).
func (e *Engine) ChildrenOpen(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]record.OpenChild, error) {
	return e.childrenOpen(ctx, tx, issue, nil)
}

// AwaitChildren holds the start of start, the phase of the place the workflow core moved task id
// to, on issue's wait on its open children, as holdForChildren does after its move: the wait keeps
// the task that start would have given, built on the report of the step that ended, handoff, at
// the standing of the work there, with the start's pull request and the fact's re-admission; the
// issue is written where its tasks put it, the pod's backstops cancelled and the merge forward
// dropped as awaitChildren does (holdChildrenWait). from is the phase the move left and movedBack
// whether it went back. The core tells the awaiting-children notice itself, so this tells none.
func (e *Engine) AwaitChildren(ctx context.Context, tx pgx.Tx, issue record.Issue, id string, start, from phase.Phase, handoff record.PhaseRow,
	movedBack bool,
) error {
	s, err := e.scopeOf(ctx, tx, issue, id)
	if err != nil {
		return err
	}
	open, err := e.childrenOpen(ctx, tx, issue, nil)
	if err != nil {
		return err
	}
	pull, err := e.startPull(ctx, tx, s, startPullFrom(s, nil))
	if err != nil {
		return err
	}
	at, err := e.standingPart(ctx, tx, s, nil, pull)
	if err != nil {
		return err
	}
	var trigger TriggerKind
	if from == phase.Reviewing {
		trigger = TriggerReviewApproved
		if movedBack {
			trigger = TriggerReviewRejected
		}
	}
	return e.holdChildrenWait(ctx, tx, s, from, childrenHold{Start: start, Task: task(s.issue, at, handoff, ""), TaskPull: pull.snapshot(),
		Cause: heldCause(trigger, from, handoff.Role, record.Notice{}, ""), Open: open, Summary: handoff.Summary, Verdict: handoff.Verdict,
		Readmission: readmissionIn(ctx, issue.Key)}, false)
}

// RecordPass counts the core's move of task back from from to to as a move back does (recordPass):
// the task's pass and the move's pair, unless an open merge forward of the head excuses it, and
// each deployment hook that counts it fires, unless waiting, the move's start held by an open
// child.
func (e *Engine) RecordPass(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, from, to phase.Phase, waiting bool) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return err
	}
	return e.recordPass(ctx, tx, s, from, to, pr, waiting)
}

// AttestationReport is the report of row, an attesting step's completion, as a return of its failed
// input and the late report of a rejected review tell it (attestationReport).
func (e *Engine) AttestationReport(issue record.Issue, row record.PhaseRow) string {
	return attestationReport(issue, row)
}

// Enqueue queues payload for issue now, as the engine queues each of its own rows (enqueue).
func (e *Engine) Enqueue(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload) error {
	return e.enqueue(ctx, tx, issue, payload)
}
