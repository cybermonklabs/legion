package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const AwaitingChildrenNoticeKind = record.NoticeKind("awaiting-children")

const waitingOnChildren = "WAITING_ON_CHILDREN"

const (
	parentWaitsLine   = "workflow: a parent waits on its open children"
	parentReturnsLine = "workflow: a parent's open children are finished, so it goes back to the step its return takes"
)

type childrenHold struct {
	Start            phase.Phase
	Task             string
	TaskPull         record.PullRequestSnapshot
	Cause            string
	Open             []record.OpenChild
	Summary, Verdict string
	Ended            claim.Role
	EndedClaim       claim.Token
	Readmission      *record.Readmission
}

func (e *Engine) awaitChildren(ctx context.Context, tx pgx.Tx, s TaskScope, from phase.Phase, hold childrenHold) error {
	return e.holdChildrenWait(ctx, tx, s, from, hold, true)
}

func (e *Engine) holdChildrenWait(ctx context.Context, tx pgx.Tx, s TaskScope, from phase.Phase, hold childrenHold, tells bool) error {
	issue, w := s.issue, s.walk
	if from == phase.AwaitingChildren {
		return nil
	}
	if !record.OpenChildHolds(hold.Start) || hold.Task == "" || hold.Cause == "" || len(hold.Open) == 0 {
		return fmt.Errorf("a move of %s into awaiting_children holds a start of planning through accepting or of step with its task and its cause, for an open child; this one holds %q with a task of %d bytes, cause %q and %d open children",
			issue.Key, hold.Start, len(hold.Task), hold.Cause, len(hold.Open))
	}
	if s.taskID == (record.TaskID{}) {
		return fmt.Errorf("a move of %s into awaiting_children holds the start of %s of task %s, which names no stored task: a wait holds the start of a task of the issue's plan", issue.Key, hold.Start, w.Task)
	}
	now := e.now()
	reason := childrenWaitReason(issue.Key, hold)
	wait := record.ChildrenWait{Owner: s.taskID, Start: hold.Start, Task: hold.Task, TaskPull: hold.TaskPull,
		Reason: reason, Since: now, Readmission: hold.Readmission}
	if held := s.issue.ChildrenWait; held != nil {
		if held.Owner != s.taskID {
			return fmt.Errorf("a move of task %s of %s into awaiting_children holds the start of %s, while the issue's wait holds the start of task %s: one wait holds the start of one task",
				w.Task, issue.Key, hold.Start, held.Owner)
		}
		wait = *held
	}
	wait.Children = addOpenChildren(slices.Clip(wait.Children), hold.Open)
	s.issue.SetChildrenWait(&wait)
	at, heldAt, stored, err := e.tasksStanding(ctx, tx, s)
	if err != nil {
		return err
	}
	waits := at == phase.AwaitingChildren
	writeStatus := true
	if issue.Status == "todo" && issue.HandedOver && claim.IsTreeRoot(issue.Key, issue.Tree) {
		writeStatus, err = e.generationStarted(ctx, tx, issue, nil)
		if err != nil {
			return err
		}
	}
	if status := PhaseStatus(at); status != "" && writeStatus {
		if err := e.endsAcceptedBases(ctx, tx, issue, status); err != nil {
			return err
		}
		if err := e.status(ctx, tx, issue, status, ""); err != nil {
			return err
		}
		s.issue.Status = status
	}
	if writeStatus {
		_, err = e.putScopeAt(ctx, tx, &s, at, heldAt, stored, nil, false)
	} else {
		s.issue, err = e.putStanding(ctx, tx, s.issue, at, heldAt)
	}
	if err != nil {
		return err
	}
	issue = s.issue
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, now); err != nil {
		return err
	}
	if waits && e.cfg.Pods != nil {
		if err := e.cfg.Pods.CancelPodBackstops(ctx, tx, issue.Key); err != nil {
			return err
		}
	}
	owned := s.pullRequestTask()
	cleared, err := e.clearMergeForwardWhere(ctx, tx, issue.Key, func(pr record.PullRequest) bool { return waits || pr.Task == owned })
	if err != nil {
		return err
	}
	var dropped *record.DroppedMergeForward
	before, err := e.ownAmong(ctx, tx, s, cleared)
	if err != nil {
		return err
	}
	if before != nil {
		if asked, open := record.OpenMergeForward(*before); open && !asked.Withdrawn {
			dropped = &record.DroppedMergeForward{Head: asked.Head, Base: asked.Base, Role: asked.Asked()}
		}
	}
	e.logOnCommit(ctx, parentWaitsLine, "issue", issue.Key, "tree", issue.Tree,
		"from", from, "holds", hold.Start, "children", openChildNames(hold.Open))
	if tells {
		if err := e.notice(ctx, tx, issue.Key, awaitingChildrenNotice(issue.Key, from, hold, w.childrenReturn(hold.Start))); err != nil {
			return err
		}
	}
	oneAgent := false
	if dropped != nil && hold.Ended != dropped.Role {
		to := roleRecipient{issue: issue.Key, role: dropped.Role, row: issue.Key}
		if to.worker, err = e.mergeForwardAskedWorkerOf(ctx, tx, s, dropped.Role); err != nil {
			return err
		}
		addressed, err := e.addressRoles(ctx, tx, issue.Project, []roleRecipient{to}, nil, nil)
		if err != nil {
			return err
		}
		for _, to := range addressed {
			if err := e.enqueue(ctx, tx, to.issue, record.RoleMessage{Role: string(to.token), Body: dropped.RoleMessageBody(issue.Key)}); err != nil {
				return err
			}
			oneAgent = oneAgent || (hold.EndedClaim != "" && to.token == hold.EndedClaim)
		}
	}
	if hold.Ended == "" {
		return nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	named, err := record.SuperviseClaimNamed(project, issue.Key, hold.Ended, hold.EndedClaim)
	if err != nil {
		return err
	}
	ended := record.PhaseEnded{Role: hold.Ended, Claim: named, From: from, To: phase.AwaitingChildren, Reason: reason, MergeForward: dropped}
	if oneAgent {
		ended.MergeForward = nil
	}
	return e.enqueue(ctx, tx, issue.Key, ended)
}

func addOpenChildren(children []string, open []record.OpenChild) []string {
	for _, child := range open {
		if !slices.Contains(children, child.Key) {
			children = append(children, child.Key)
		}
	}
	return children
}

func (e *Engine) endsAcceptedBases(ctx context.Context, tx pgx.Tx, issue record.Issue, status string) error {
	if status == issue.Status || !record.AcceptedStatus(issue.Status) {
		return nil
	}
	why, _, err := record.BasisAcceptance(ctx, e.store, tx, issue.Key)
	if err != nil || why == "" {
		return err
	}
	return e.endPendingOn(ctx, tx, issue.Key, ancestorLeft(issue.Key, why, "", true))
}

func (e *Engine) childrenHolding(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, from, to phase.Phase, pr *record.PullRequest) ([]record.OpenChild, error) {
	if !record.OpenChildHolds(from) {
		return nil, nil
	}
	return e.childrenHoldingStart(ctx, tx, issue, stored, to, pr)
}

func (e *Engine) childrenHoldingStart(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, to phase.Phase,
	pr *record.PullRequest) ([]record.OpenChild, error) {
	if !record.OpenChildHolds(to) || record.IssueMerged(pr) || issue.WaitsOnChildren() || !unboundChildrenHold(stored) {
		return nil, nil
	}
	return e.childrenOpen(ctx, tx, issue, nil)
}

func unboundChildrenHold(stored *record.StoredPlan) bool {
	return stored == nil || len(stored.Tasks) <= 1
}

func (e *Engine) childrenHoldingTaskStart(ctx context.Context, tx pgx.Tx, s TaskScope, to phase.Phase) ([]record.OpenChild, *record.PullRequest, error) {
	pr, err := e.scopePullRequest(ctx, tx, s)
	if err != nil {
		return nil, nil, err
	}
	open, err := e.childrenHoldingStart(ctx, tx, s.issue, s.plan, to, pr)
	return open, pr, err
}

func (e *Engine) childrenHoldingSamePhaseStart(ctx context.Context, tx pgx.Tx, s TaskScope) ([]record.OpenChild, *record.PullRequest, error) {
	open, pr, err := e.childrenHoldingTaskStart(ctx, tx, s, s.at())
	if err != nil || len(open) == 0 {
		return nil, pr, err
	}
	if _, exempt, err := e.samePhaseExempt(ctx, tx, s); err != nil || exempt {
		return nil, pr, err
	}
	return open, pr, nil
}

func (e *Engine) samePhaseExempt(ctx context.Context, tx pgx.Tx, s TaskScope) (record.Run, bool, error) {
	entry, err := e.entryRunOn(ctx, tx, s.issue, s.walk, s.walk.endingRole(s.at()))
	if err != nil {
		return record.Run{}, false, err
	}
	return entry, entry.AcceptedEntry(), nil
}

func (e *Engine) holdForChildren(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, to phase.Phase,
	place record.TaskPlace, handoff record.PhaseRow, pr *record.PullRequest, reason string, open []record.OpenChild, ended claim.Role,
	reports []record.PhaseRow, disclosure ...string,
) error {
	issue, from := s.issue, s.at()
	if err := e.nameMoveEnd(ctx, s, trigger, placeNamed(place, to), handoff); err != nil {
		return err
	}
	replaced := noticeFor(trigger, issue, from, to, handoff, reason, ended)
	moved := s
	if err := e.moveTask(ctx, tx, &moved, to, place, record.TaskRunning); err != nil {
		return err
	}
	pull, err := e.startPull(ctx, tx, moved, startPullFrom(s, pr))
	if err != nil {
		return err
	}
	at, err := e.standingPart(ctx, tx, moved, nil, pull)
	if err != nil {
		return err
	}
	waiting := s
	waiting.walk = moved.walk
	report := moveReport(moved.issue, handoff, reports, at.reports)
	taskReason := reason
	if len(disclosure) > 0 && disclosure[0] != "" {
		taskReason = strings.TrimSpace(reason + "\n\n" + disclosure[0])
	}
	return e.awaitChildren(ctx, tx, waiting, from, childrenHold{Start: to, Task: taskReported(moved.issue, at, report, taskReason), TaskPull: pull.snapshot(),
		Cause: heldCause(trigger, from, ended, replaced, reason), Open: open,
		Summary: replaced.Summary, Verdict: replaced.Verdict, Readmission: readmissionIn(ctx, issue.Key)})
}

func heldCause(trigger TriggerKind, from phase.Phase, ended claim.Role, replaced record.Notice, reason string) string {
	switch {
	case replaced.Reason != "":
		return replaced.Reason
	case trigger == TriggerReviewApproved:
		return "a review approved the head"
	case trigger == TriggerReviewRejected && reason != "":
		return "a review asked for changes: " + reason
	case trigger == TriggerReviewRejected:
		return "a review asked for changes"
	}
	return fmt.Sprintf("the %s completed %s", ended, from)
}

func childrenWaitReason(parent string, hold childrenHold) string {
	return fmt.Sprintf("%s, while these Dispatch children of %s were open: %s", hold.Cause, parent, openChildNames(hold.Open))
}

func openChildNames(open []record.OpenChild) string {
	named := make([]string, len(open))
	for i, child := range open {
		named[i] = fmt.Sprintf("%s (%s)", child.Key, child.Status)
	}
	return strings.Join(named, ", ")
}

func awaitingChildrenNotice(parent string, from phase.Phase, hold childrenHold, returns childrenReturn) record.Notice {
	reason := fmt.Sprintf("%s is in awaiting_children, holding the start of %s: %s. No phase of %s starts while Dispatch shows an open child under it: %s.",
		parent, returns.Held.named(), hold.Cause, parent, openChildNames(hold.Open)) + childCycleSentences(hold.Open)
	back := returnClause(returns)
	reason += fmt.Sprintf(" The wait ends when no child under %[1]s is open: each one released and run until it leaves the workflow, closed, moved to icebox, or moved out from under %[1]s to an issue outside its tree or to no parent."+
		" Then %[1]s resumes automatically%[4]s. The task names each finished child whose own pull request merged during the wait. Resuming does not require a separate merge of the base branch into the task branch. Each testing round of %[1]s runs on its head merged with the tip of the pull request's base branch."+
		" It holds no admission slot while it waits, and request_backward_move, sign_off and stop_task on it are refused (%[2]s)."+
		" %[3]s",
		parent, waitingOnChildren, childrenLeave, back)
	return record.Notice{Kind: AwaitingChildrenNoticeKind, Role: claim.RoleArchitect, Phase: from, Summary: hold.Summary, Verdict: hold.Verdict, Reason: reason}
}

func (e *Engine) StopForChildren(ctx context.Context, tx pgx.Tx, issue record.Issue, open []record.OpenChild, owed []record.OwedStart) (bool, error) {
	if !record.OpenChildHolds(issue.Phase) || len(open) == 0 || issue.WaitsOnChildren() {
		return false, nil
	}
	s, err := e.standingScope(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	stands := s.at()
	if !record.OpenChildHolds(stands) || !unboundChildrenHold(s.plan) {
		return false, nil
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return false, err
	}
	if record.IssueMerged(pr) {
		return false, nil
	}
	entry, exempt, err := e.samePhaseExempt(ctx, tx, s)
	if err != nil || exempt {
		return false, err
	}
	role := s.walk.endingRole(stands)
	w := s.walk
	hold := childrenHold{Start: stands, Open: open}
	if stands == phase.Accepting {
		pull, err := e.startPull(ctx, tx, s, startPullFrom(s, pr))
		if err != nil {
			return false, err
		}
		at, err := e.standingPart(ctx, tx, s, nil, pull)
		if err != nil {
			return false, err
		}
		report, stepBefore, err := e.acceptedReport(ctx, tx, issue, w)
		if err != nil {
			return false, err
		}
		hold.Cause = "the head the step before accepting passed waited in accepting for the architect's sign-off"
		if !stepBefore {
			hold.Cause = "the task, whose first step is accepting, waited in accepting for the architect's sign-off"
		}
		hold.Task = task(issue, at, report, "")
		hold.TaskPull = pull.snapshot()
	} else {
		if hold.Task, hold.TaskPull, err = e.entryWork(ctx, tx, s, entry); err != nil {
			return false, err
		}
		var worker claim.Token
		if recordsSteps(issue) {
			if worker, err = e.taskWorkerOf(ctx, tx, s, role); err != nil {
				return false, err
			}
		}
		if hold.Readmission, err = e.queuedReadmission(ctx, tx, s, role, worker); err != nil {
			return false, err
		}
		if undeliveredStart(issue, stands, role, owed) {
			hold.Cause = fmt.Sprintf("its start of %s was written and had not reached the %s", stands, role)
		} else {
			var named claim.Token
			if recordsSteps(issue) {
				project, err := claim.ProjectToken(issue.Project)
				if err != nil {
					return false, err
				}
				if named, err = record.SuperviseClaimNamed(project, issue.Key, role, worker); err != nil {
					return false, err
				}
			}
			hold.Cause, hold.Ended, hold.EndedClaim = fmt.Sprintf("the admission pass stopped the %s's %s phase", role, stands), role, worker
			if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "retire_task", Tree: issue.Tree, Role: role, Claim: named,
				Generation: issue.Generation, Phase: stands, Entry: entry.Entry.Entry}); err != nil {
				return false, err
			}
		}
	}
	for _, start := range owed {
		if err := e.store.FinishOutbox(ctx, tx, start.ID, start.LeaseToken); err != nil {
			return false, fmt.Errorf("finish the start of %s's %s before its wait on its children: %w", issue.Key, start.Role, err)
		}
		if err := e.OwedStartFinished(ctx, tx, start); err != nil {
			return false, err
		}
	}
	return true, e.awaitChildren(ctx, tx, s, stands, hold)
}

func (e *Engine) StopPromotedWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, owed []record.OwedStart) (bool, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return false, err
	}
	open, err := e.childrenHoldingStart(ctx, tx, issue, stored, issue.Phase, nil)
	if err != nil {
		return false, err
	}
	return e.StopForChildren(ctx, tx, issue, open, owed)
}

func (e *Engine) queuedReadmission(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, worker claim.Token) (*record.Readmission, error) {
	issue := s.issue
	if !recordsSteps(issue) {
		return nil, nil
	}
	run, err := e.store.RoleRun(ctx, tx, worker, issue, role)
	if err != nil {
		return nil, err
	}
	at := s.at()
	var readmission *record.Readmission
	for _, queued := range run.Queued {
		if startActs(queued, 0, at) && queued.Request.Readmission != nil {
			readmission = queued.Request.Readmission
		}
	}
	return readmission, nil
}

func (e *Engine) HoldPromotedStart(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, task string, pull record.PullRequestSnapshot, carriedSlot bool,
	readmission *record.Readmission) (bool, error) {
	if carriedSlot {
		return false, nil
	}
	issue, at := s.issue, s.at()
	open, _, err := e.childrenHoldingSamePhaseStart(ctx, tx, s)
	if err != nil || len(open) == 0 {
		return false, err
	}
	e.logOnCommit(ctx, "workflow: a re-admitted tree's first run holds a member's phase for its open Dispatch children", "issue", issue.Key,
		"tree", issue.Tree, "phase", at, "role", role, "children", openChildNames(open))
	return true, e.awaitChildren(ctx, tx, s, at, childrenHold{Start: at, Task: task, TaskPull: pull, Open: open,
		Cause: fmt.Sprintf("the re-admitted tree's first run brought the %s's %s phase back", role, at), Readmission: readmission})
}

func undeliveredStart(issue record.Issue, at phase.Phase, role claim.Role, owed []record.OwedStart) bool {
	for _, start := range owed {
		if start.Phase == at && start.Generation == issue.Generation && start.Role == role {
			return true
		}
	}
	return false
}

func (e *Engine) ReturnFromChildren(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if !issue.WaitsOnChildren() {
		return nil
	}
	c, err := e.ownerStart(ctx, tx, issue)
	if err != nil {
		return err
	}
	if err := e.goBack(ctx, tx, &c); err != nil {
		return err
	}
	back := &c.back
	at, hold, stored, err := e.tasksStanding(ctx, tx, *back)
	if err != nil {
		return err
	}
	status := PhaseStatus(at)
	if err := e.status(ctx, tx, issue, status, ""); err != nil {
		return err
	}
	if status != "" {
		back.issue.Status = status
	}
	if _, err := e.putScopeAt(ctx, tx, back, at, hold, stored, nil, false); err != nil {
		return err
	}
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return err
	}
	if c.stopped {
		s, err := e.scopeAgain(ctx, tx, c.back)
		if err != nil {
			return err
		}
		return e.stopLostRole(ctx, tx, s, c.lost, stepStopped)
	}
	e.logOnCommit(ctx, parentReturnsLine, "issue", issue.Key,
		"tree", issue.Tree, "task", c.back.walk.Task, "held", c.held.Start, "to", c.back.workPhase(), "merged", c.prMerged())
	if err := e.clearHandoff(ctx, tx, c.back.issue, c.back.walk, c.role); err != nil {
		return err
	}
	begun := record.WaitedStart{StartTask: c.work, StartPull: c.pull.snapshot(),
		StepWaitFrom: phase.AwaitingChildren, StartMovedBack: true, Readmission: c.held.Readmission}
	if c.back.walk.joins() {
		begun.StartReport, begun.StartReason = c.report, c.reason
	}
	if err := e.start(ctx, tx, c.back, c.role, begun, c.pull); err != nil {
		return err
	}
	if err := e.queueMovedNews(ctx, tx, back.issue); err != nil {
		return err
	}
	if c.starts {
		return nil
	}
	why := "its pull request merged during the wait"
	if !c.prMerged() {
		why = fmt.Sprintf("its walk holds no step between the implementer's and %s", c.back.workPhase())
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: AwaitingChildrenNoticeKind, Role: claim.RoleArchitect, Phase: phase.AwaitingChildren,
		Reason: fmt.Sprintf("%s left awaiting_children: no Dispatch child of it is open now, and %s, so it is back in %s with no forward merge. It waits on your sign_off, as an issue in %s does.",
			issue.Key, why, c.back.workPhase(), c.back.workPhase())})
}

type childrenBack struct {
	back            TaskScope
	held            record.ChildrenWait
	role            claim.Role
	work            string
	report, reason  string
	pr              *record.PullRequest
	pull            taskPull
	lost            record.TaskPlace
	starts, stopped bool
}

func (c childrenBack) prMerged() bool {
	return record.IssueMerged(c.pr)
}

func (e *Engine) ownerStart(ctx context.Context, tx pgx.Tx, issue record.Issue) (childrenBack, error) {
	wait := *issue.ChildrenWait
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return childrenBack{}, err
	}
	s, ok := scopeOn(issue, stored, wait.Owner.String())
	if !ok || s.taskID != wait.Owner || s.at() != phase.AwaitingChildren {
		return childrenBack{}, fmt.Errorf("return %s from awaiting_children: its wait holds the start of %s of task %s at generation %d, and its plan at generation %d holds no such task waiting there; nothing is written, and no other task takes that start",
			issue.Key, wait.Start, wait.Owner, wait.Owner.Generation(), issue.Generation)
	}
	return childrenBack{back: s, held: wait}, nil
}

func (e *Engine) goBack(ctx context.Context, tx pgx.Tx, c *childrenBack) error {
	s, held := c.back, c.held
	var err error
	if c.pr, err = e.scopePullRequestRow(ctx, tx, s); err != nil {
		return err
	}
	w := s.walk
	back := s
	back.issue.SetChildrenWait(nil)
	returns := w.childrenReturn(held.Start)
	rebuilt := !c.prMerged() && returns.Past
	to := held.Start
	place, found := w.placeIn(held.Start)
	if !found && w.Stored {
		return w.noPlaceOfStart(s.issue.Key, held.Start)
	}
	if rebuilt {
		place, to = returns.Back.Place, returns.Back.At
	}
	if err := e.moveTask(ctx, tx, &back, to, place, record.TaskRunning); err != nil {
		return err
	}
	if lost, ok := back.walk.lostAt(place, e.cfg.Deployment); ok {
		c.back, c.stopped, c.lost = back, true, lost
		return nil
	}
	role := back.walk.endingRole(back.workPhase())
	starts := role != "" && role != claim.RoleArchitect
	tells := back.workPhase() == phase.Accepting
	work := ""
	if starts || tells {
		if c.pull, err = e.savedPull(ctx, tx, back, held.TaskPull); err != nil {
			return err
		}
		at, err := e.standingPart(ctx, tx, back, nil, c.pull)
		if err != nil {
			return err
		}
		if work, c.report, c.reason, err = e.returnTask(ctx, tx, held, back.issue, back.walk, at, returns, rebuilt); err != nil {
			return err
		}
	}
	c.back, c.role, c.work, c.starts = back, role, work, starts
	return nil
}

func (e *Engine) returnTask(ctx context.Context, tx pgx.Tx, held record.ChildrenWait, back record.Issue, w Walk, at Standing,
	returns childrenReturn, rebuilt bool,
) (work, report, reason string, err error) {
	merged, err := e.mergedChildren(ctx, tx, back.Key, held.Children)
	if err != nil {
		return "", "", "", err
	}
	if !rebuilt && !w.joins() {
		work = held.Task
		if merged != "" {
			work += " " + merged + "."
		}
		return work, "", "", nil
	}
	implementer, err := e.phaseRowOn(ctx, tx, back, w, claim.RoleImplementer)
	if err != nil {
		return "", "", "", err
	}
	report = startReport(back, implementer, at.reports)
	if !rebuilt {
		work = held.Task
		reason = fmt.Sprintf("%s goes back from awaiting_children now that no Dispatch child of it is open, to the start of %s it held. The held start was for this: %s",
			back.Key, returns.Held.named(), held.Reason)
		if merged != "" {
			work += " " + merged + "."
			reason += ". " + merged
		}
		return work, report, reason, nil
	}
	ran := "tested its head"
	if at.phase != phase.Testing {
		ran = "ran"
	}
	reason = fmt.Sprintf("%s goes back from awaiting_children now that no Dispatch child of it is open, and starts %s, since no round before the wait %s on a base that carries its children's merges. The held start of %s was for this: %s",
		back.Key, returnStarts(returns), ran, returns.Held.named(), held.Reason)
	if merged != "" {
		reason += ". " + merged
	}
	return taskReported(back, at, report, reason), report, reason, nil
}

func (e *Engine) mergedChildren(ctx context.Context, tx pgx.Tx, parent string, children []string) (string, error) {
	if len(children) == 0 {
		return "", nil
	}
	records, err := e.store.IssuesOf(ctx, tx, e.cfg.Project, children)
	if err != nil {
		return "", err
	}
	var done []string
	for _, child := range records {
		if child.Phase == phase.Done {
			done = append(done, child.Key)
		}
	}
	if len(done) == 0 {
		return "", nil
	}
	prs, err := e.store.PullRequestsOf(ctx, tx, done)
	if err != nil {
		return "", err
	}
	var named []string
	for _, key := range children {
		if pr, ok := prs[key]; ok && record.IssueMerged(&pr) {
			named = append(named, fmt.Sprintf("%s (pull request %s)", key, prName(pr.Repo, pr.Number)))
		}
	}
	if len(named) == 0 {
		return "", nil
	}
	return fmt.Sprintf("These Dispatch children of %s merged during the wait: %s", parent, strings.Join(named, ", ")), nil
}

func (e *Engine) KeepWaitChildren(ctx context.Context, tx pgx.Tx, issue record.Issue, open []record.OpenChild) (bool, error) {
	if !issue.WaitsOnChildren() {
		return false, nil
	}
	wait := *issue.ChildrenWait
	wait.Children = addOpenChildren(slices.Clip(wait.Children), open)
	if len(wait.Children) == len(issue.ChildrenWait.Children) {
		return false, nil
	}
	issue.SetChildrenWait(&wait)
	return true, e.WriteIssue(ctx, tx, issue)
}

func (e *Engine) waitingRefusal(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, act architectAct, requester claim.Role) (intake.Result, error) {
	open, err := e.childrenOpen(ctx, tx, issue, nil)
	if err != nil {
		return intake.Result{}, err
	}
	held := phase.Phase("")
	if issue.ChildrenWait != nil {
		held = issue.ChildrenWait.Start
	}
	returns := w.childrenReturn(held)
	back := goesBack(returns)
	if len(open) == 0 {
		return refused(waitingOnChildren, fmt.Sprintf("%s waits in awaiting_children, holding the start of %s, and no Dispatch child of it is open now: at the next admission pass it %s. It stands in no phase that %s acts on, so this %s changed nothing",
			issue.Key, returns.Held.named(), back, act, act)), nil
	}
	var ending string
	if requester == claim.RoleArchitect {
		ending = fmt.Sprintf("Act on the children: release one that should run, or move one out from under %s to an issue outside its tree or to no parent. %s %s",
			issue.Key, otherProjectChild, endChildWords)
	} else {
		ending = fmt.Sprintf("The architect of %s acts on its children; tell it what you found.", issue.Key)
	}
	return refused(waitingOnChildren, fmt.Sprintf("%[1]s waits in awaiting_children on these open Dispatch children of it: %[2]s. It stands in no phase that %[3]s acts on, so this %[3]s changed nothing; once no child under it is open, %[1]s %[4]s. %[5]s",
		issue.Key, openChildNames(open), act, back, ending)), nil
}

func (w Walk) returnPlace(start phase.Phase) (record.TaskPlace, phase.Phase, bool) {
	held, ok := w.placeIn(start)
	if !ok || !record.ReturnsPastImplementing(start) || held.Kind != record.PlaceStep {
		return held, start, false
	}
	steps := w.steps()
	implementing := slices.Index(steps, phase.Implementing)
	if implementing < 0 || held.Position-1 <= implementing {
		return held, start, false
	}
	return placeAt(w.Line, implementing+1), steps[implementing+1], true
}

func (w Walk) noPlaceOfStart(key string, start phase.Phase) error {
	if _, onLine := w.PlaceOf(start); !onLine {
		return fmt.Errorf("move task %s of %s to %s: its line %v holds no such phase", w.Task, key, start, w.Line)
	}
	return fmt.Errorf("move task %s of %s to %s: it stands at %+v of its line %v, which runs as %q", w.Task, key, start, w.Place, w.Line,
		record.PhaseAt(w.Line, w.Place, record.TaskRunning))
}

type waitStart struct {
	Place record.TaskPlace
	At    phase.Phase
	Role  claim.Role
}

func (s waitStart) named() string {
	if s.At == phase.Step && s.Role != "" {
		return fmt.Sprintf("the %s's step", s.Role)
	}
	return string(s.At)
}

type childrenReturn struct {
	Held, Back waitStart
	Past       bool
}

func (r childrenReturn) moves() bool {
	return r.Held.Place != r.Back.Place
}

func (w Walk) childrenReturn(start phase.Phase) childrenReturn {
	held, _ := w.placeIn(start)
	back, returned, past := w.returnPlace(start)
	return childrenReturn{Held: w.startAt(held, start), Back: w.startAt(back, returned), Past: past}
}

func (w Walk) startAt(place record.TaskPlace, at phase.Phase) waitStart {
	start := waitStart{Place: place, At: at}
	if at == phase.Step {
		start.Role = record.StepRoleAt(w.Steps, place)
	}
	return start
}

func returnClause(r childrenReturn) string {
	if !r.moves() {
		return " at the step it was waiting to start"
	}
	return fmt.Sprintf(" at %s if its own pull request has not merged during the wait, or at %s if it has", r.Back.named(), r.Held.named())
}

func returnStarts(r childrenReturn) string {
	if r.moves() {
		return fmt.Sprintf("%s in place of the start of %s it held", r.Back.named(), r.Held.named())
	}
	return fmt.Sprintf("%s, the start it held", r.Back.named())
}

func goesBack(r childrenReturn) string {
	if r.moves() {
		return fmt.Sprintf("goes back to %s by itself, or to %s, the start it holds, if its pull request merged during the wait", r.Back.named(), r.Held.named())
	}
	return fmt.Sprintf("goes back to %s, the start it holds, by itself", r.Held.named())
}
