package workflow

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) StartStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role, handoff record.PhaseRow,
	from phase.Phase, movedBack bool, reason string, owed record.ObligationRef, obligationGeneration uint64, agentWaitSince time.Time,
	fresh bool,
) (bool, error) {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return false, err
	}
	if why, named, lost := s.walk.lostWork(s.walk.Place, e.cfg.Deployment); lost {
		return false, e.refuseLostStart(ctx, tx, issue, task, why, named, owed, obligationGeneration)
	}
	marks := owedStartMarks(owed, obligationGeneration)
	marks.freshSession = fresh
	if movedBack && handoff.Role != "" {
		if err := record.RememberSendBack(ctx, tx, issue, s.pullRequestTask(), handoff.Role, from, s.walk.placePhase(), string(coreTrigger(from, handoff, true))); err != nil {
			return false, err
		}
	}
	return true, e.startWith(ctx, tx, s, role, record.WaitedStart{StartReport: startReport(issue, handoff, priorReportsOf(s.walk)), StartReason: reason, StepWaitFrom: from,
		StartMovedBack: movedBack, AgentWaitEffect: agentWaitEffectOf(owed), AgentWaitSince: agentWaitSince}, marks, taskPull{})
}

func (e *Engine) refuseLostStart(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, why, role string,
	owed record.ObligationRef, obligationGeneration uint64,
) error {
	refusal := why + "; no agent starts for it until the deployment's `models` setting lists the model again, or the owner gives the step another role"
	e.logOnCommit(ctx, "workflow: a step's start is refused: the deployment no longer lists its model", "issue", issue.Key,
		"task", task, "role", role, "reason", refusal)
	if owed.Kind != obligationStepKind || owed.Episode == 0 {
		return nil
	}
	written, err := e.store.RecordRefusedStart(ctx, tx, issue.Project, issue.Key, obligationGeneration, owed.Episode, refusal)
	if err != nil || !written {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, record.ControllerNotice{Kind: record.CoreObligationControllerNotice, Reason: refusal, Obligation: &owed})
}

const obligationStepKind = "step"

func owedStartMarks(owed record.ObligationRef, obligationGeneration uint64) startMarks {
	if owed.Kind != obligationStepKind || owed.Episode == 0 {
		return startMarks{}
	}
	return startMarks{owedEffect: owed.Episode, obligation: &owed, obligationGeneration: obligationGeneration}
}

const obligationStartKind = "start"

func agentWaitEffectOf(owed record.ObligationRef) int64 {
	if owed.Kind == obligationStartKind {
		return owed.Episode
	}
	return 0
}

func (e *Engine) StartWaitedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, id string, role claim.Role, owed record.ObligationRef,
	obligationGeneration uint64, fresh bool,
) error {
	s, err := e.scopeOf(ctx, tx, issue, id)
	if err != nil {
		return err
	}
	row, ok := s.plan.TaskOf(id)
	if !ok {
		return fmt.Errorf("start the waited step of task %s of %s: its plan holds no such task", id, issue.Key)
	}
	agents, _ := stepAgentsAt(s.walk)
	e.logOnCommit(ctx, "workflow: a freed agent starts the step that waited for it", "issue", issue.Key, "tree", issue.Tree, "task", id,
		"place", placeWords(s.walk.Place), "role", role, "agent", agents.name())
	marks := owedStartMarks(owed, obligationGeneration)
	marks.freshSession = fresh
	return e.startWaited(ctx, tx, s, role, row.WaitedStart, marks)
}

func (e *Engine) StartHandedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, id string, role claim.Role,
	owed record.ObligationRef, obligationGeneration uint64,
) error {
	h, ok := ctx.Value(givenStartKey{}).(handOff)
	if !ok || h.issue != issue.Key || h.task != id {
		return fmt.Errorf("start the step of task %s of %s the workflow core owed at once: no start of it is handed to the core", id, issue.Key)
	}
	s, err := e.scopeOf(ctx, tx, issue, id)
	if err != nil {
		return err
	}
	owedMarks := owedStartMarks(owed, obligationGeneration)
	marks := h.marks
	marks.owedEffect, marks.obligation, marks.obligationGeneration = owedMarks.owedEffect, owedMarks.obligation, owedMarks.obligationGeneration
	return e.startWith(ctx, tx, s, role, h.begun, marks, h.pull)
}

func (e *Engine) TreeWaits(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil || root == nil {
		return root == nil, err
	}
	if root.Lingers() {
		return false, nil
	}
	running, err := record.TreeRunning(ctx, e.store, tx, *root, e.cfg.Steps)
	return !running, err
}

func (e *Engine) MergeCannotLand(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil || root == nil || !root.Lingers() {
		return true, err
	}
	runs, ok := ctx.Value(factRunsKey{}).(*factRuns)
	if !ok {
		runs = &factRuns{}
	}
	canLand, err := e.mergeCanLand(ctx, tx, runs, issue, *root)
	return !canLand, err
}

func (e *Engine) CloseHeld(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key)
	if err != nil || len(holds) > 0 {
		return len(holds) > 0, err
	}
	return e.awaitsBoot(ctx, tx)
}

func (e *Engine) TellCloseHolds(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key)
	if err != nil {
		return err
	}
	return e.tellHolds(ctx, tx, issue, holds)
}

// RecordDefect records text as a defect of issue that the workflow core found (its record_defect):
// a failed step of role named, at head, a task whose work is already on main, which no return can
// take back (R7). It is the write a role's report_defect makes (defectReport) past that report's
// gates, which judge a role's call and not the core's finding: a defect whose text, trimmed with its
// white space folded, is an open reported defect's of the issue is that defect, and nothing is
// written; otherwise the defect is recorded at the issue's generation for role at head, the stored
// wait that close-wait.md renders names it (waitNamesDefects), and the owning architect is told
// (defect-reported). The next change of the issue carries it (R22), starting as every change does:
// in verifying, once no run of the issue is open (startChangeIfDue, changeAfterRunEnds); no change
// starts outside verifying (changeDue), so a defect recorded earlier waits for that change.
func (e *Engine) RecordDefect(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, head, text string) error {
	open, err := e.store.OpenDefects(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	for _, defect := range open {
		if defect.Kind == record.DefectKindDefect && defect.Role == role && defect.Head == head &&
			foldedDefectText(defect.Text) == foldedDefectText(text) {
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
		"Legion recorded defect %d of %s at head %s: the %s's failure names work already on main, which no return can take back. %s The next change of %s carries it; withdraw it with withdraw_defect where it is no defect.",
		id, issue.Key, head, role, strings.TrimSpace(text), issue.Key)}); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a defect of the change was recorded", "issue", issue.Key, "defect", id, "role", role,
		"phase", issue.Phase, "generation", issue.Generation)
	return nil
}

func (e *Engine) EnterStep(ctx context.Context, tx pgx.Tx, issue record.Issue, id string, place record.TaskPlace, to phase.Phase,
	handoff record.PhaseRow, movedBack bool, reason string, owed record.ObligationRef, obligationGeneration uint64, agentWaitSince time.Time,
) (bool, error) {
	s, err := e.scopeOf(ctx, tx, issue, id)
	if err != nil {
		return false, err
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return false, err
	}
	pull := startPullFrom(s, pr)
	runs, err := factRunsOf(ctx)
	if err != nil {
		return false, err
	}
	left, standing := standingStep(s)
	at := runAt{issue: issue.Key, generation: issue.Generation, place: left.place}
	named, wasNamed := runs.ends[at]
	from, _, err := e.arrive(ctx, tx, &s, coreTrigger(s.at(), handoff, movedBack), to, place, nil, handoff, pr, reason)
	if err != nil {
		return false, err
	}
	if movedBack {
		sender, trigger := handoff.Role, coreTrigger(from, handoff, true)
		if sender == "" && standing {
			sender = claim.Role(left.role)
		}
		if handoff.Role == "" && runs.requestedBack(issue.Key, id) {
			trigger = TriggerBackward
		}
		if err := record.RememberSendBack(ctx, tx, issue, s.pullRequestTask(), sender, from, to, string(trigger)); err != nil {
			return false, err
		}
	}
	switch {
	case standing && wasNamed:
		runs.ends[at] = named
	case standing:
		delete(runs.ends, at)
	}
	if s.walk.Place != place {
		return false, fmt.Errorf("enter task %s of %s at %v: the engine's move left it at %v", id, issue.Key, place, s.walk.Place)
	}
	if why, lost, refused := s.walk.lostWork(place, e.cfg.Deployment); refused {
		if s.walk.endingRole(to) == claim.RoleReviewer {
			if err := e.startReviewRound(ctx, tx, issue, id, readPull(pr), false); err != nil {
				return false, err
			}
		}
		return false, e.refuseLostStart(ctx, tx, issue, id, why, lost, owed, obligationGeneration)
	}
	m := owedStartMarks(owed, obligationGeneration)
	move := moveStart{into: to, role: s.walk.endingRole(to), pull: pull, owedEffect: m.owedEffect, obligation: m.obligation,
		obligationGeneration: m.obligationGeneration,
		start: record.WaitedStart{StartReport: startReport(issue, handoff, priorReportsOf(s.walk)), StartReason: withCarried(reason, runs.carried[issue.Key+"/"+id]),
			StepWaitFrom: from, StartMovedBack: movedBack, AgentWaitEffect: agentWaitEffectOf(owed), AgentWaitSince: agentWaitSince}}
	return true, e.startMove(ctx, tx, s, pr, move)
}

func coreTrigger(from phase.Phase, handoff record.PhaseRow, movedBack bool) TriggerKind {
	if from == phase.Accepting && !movedBack {
		return TriggerSignOff
	}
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
	case claim.RoleArchitect:
		if !movedBack {
			return TriggerSignOff
		}
	}
	if movedBack {
		return TriggerStepFailed
	}
	return TriggerStepPassed
}

func (e *Engine) SendOwedEntryOfStep(ctx context.Context, tx pgx.Tx, issue record.Issue, step record.RunningStep, run record.Run,
	owed record.ObligationRef, obligationGeneration uint64, fresh bool, reason string,
) error {
	s, err := e.ScopeOfStep(ctx, tx, issue, step)
	if err != nil {
		return err
	}
	marks := owedStartMarks(owed, obligationGeneration)
	marks.freshSession, marks.resend, marks.retryReason = fresh, true, reason
	if err := e.sendOwedEntry(ctx, tx, s, step.Role, run, nil, marks); err != nil {
		return err
	}
	return e.holdSentWorker(ctx, tx, s, step.Role, run.Claim, nil)
}

func (e *Engine) CarryReturn(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) error {
	runs, err := factRunsOf(ctx)
	if err != nil {
		return err
	}
	carried, err := e.carryReturn(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	if runs.carried == nil {
		runs.carried = map[string][]record.Defect{}
	}
	runs.carried[issue.Key+"/"+task] = carried
	return nil
}

func (e *Engine) JudgeClose(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	return e.judgeClose(ctx, tx, issue)
}

func (e *Engine) FactOpen(ctx context.Context) bool {
	_, ok := ctx.Value(factRunsKey{}).(*factRuns)
	return ok
}

func (e *Engine) PutTaskStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, taskFinished bool) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	_, err = e.putScopeWithFinish(ctx, tx, &s, taskFinished)
	return err
}

func (e *Engine) StartReady(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role) error {
	if issue.Phase == phase.Done {
		return nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	return e.startReady(ctx, tx, issue, stored, coreTrigger("", record.PhaseRow{Role: role}, false), fmt.Sprintf("task %s passed its last step", task))
}

func (e *Engine) NameStepEnd(ctx context.Context, issue record.Issue, place record.StepPlace, result string, returnedTo *int, report, commit string, pull *record.StepPullRequest) error {
	return e.nameEnd(ctx, issue, standing{place: place}, StepEnd{Result: StepResult(result), ReturnedTo: returnedTo, Report: report, Commit: commit, PullRequest: pull})
}

func (e *Engine) ReportEndedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, ref record.StepRef, report string) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	return e.reportEndedStep(ctx, tx, s, ref, report)
}

func (e *Engine) RateRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, rating record.PlanRating) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	return e.rateRetro(ctx, tx, s, rating)
}

func (e *Engine) ReadMergeStateOnCommit(ctx context.Context, repo string, number int) {
	if e.cfg.ReadMergeState == nil {
		return
	}
	read := PullRequestKey{Repo: repo, Number: number}
	pg.OnCommit(ctx, func() { e.cfg.ReadMergeState(read) })
}

func (e *Engine) LinkedPullRequests(ctx context.Context, tx pgx.Tx, issue record.Issue, own *record.PullRequest) ([]record.PullRequest, error) {
	pulls, err := e.issuePullRequests(ctx, tx, issue, own)
	return pulls.scoped, err
}

func (e *Engine) PutLinkedDecision(ctx context.Context, tx pgx.Tx, repo string, number int, decision *record.ReviewDecision) error {
	pr, err := e.pullRequestRow(ctx, tx, repo, number)
	if err != nil || pr == nil {
		return err
	}
	decision.CarryReviewSource(pr.ReviewDecision)
	return e.store.SetLinkedReviewDecision(ctx, tx, pr.Repo, pr.Number, decision)
}

// RecountAfterAttestation updates the task's review decisions when a wait stops suppressing votes.
func (e *Engine) RecountAfterAttestation(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	return e.recountScopedReviews(ctx, tx, s, s.walk.Wait == record.StepWaitAttestation)
}

func (e *Engine) HeadChecks(pr record.PullRequest) string { return headChecks(pr) }

func (e *Engine) ProvenReview(run record.Run) string { return provenReview(run) }

func (e *Engine) TaskWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role) (claim.Token, error) {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return "", err
	}
	return e.taskWorkerOf(ctx, tx, s, role)
}

func (e *Engine) ChildrenOpen(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]record.OpenChild, error) {
	return e.childrenOpen(ctx, tx, issue, nil)
}

func (e *Engine) AwaitChildren(ctx context.Context, tx pgx.Tx, issue record.Issue, id string, start, from phase.Phase, handoff record.PhaseRow,
	movedBack bool, reason, cause string,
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
	return e.holdChildrenWait(ctx, tx, s, from, childrenHold{Start: start, Task: task(s.issue, at, handoff, reason), TaskPull: pull.snapshot(),
		Cause: cmp.Or(cause, heldCause(trigger, from, handoff.Role, record.Notice{}, "")), Open: open, Summary: handoff.Summary, Verdict: handoff.Verdict,
		Readmission: readmissionIn(ctx, issue.Key)}, false)
}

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

func (e *Engine) AttestationReport(issue record.Issue, row record.PhaseRow) string {
	return attestationReport(issue, row)
}

func (e *Engine) Enqueue(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload) error {
	return e.enqueue(ctx, tx, issue, payload)
}
