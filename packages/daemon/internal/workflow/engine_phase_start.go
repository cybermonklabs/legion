package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) followsSignOff(ctx context.Context, tx pgx.Tx, s TaskScope, to phase.Phase) (record.SignOffTaken, error) {
	if to != phase.Merging {
		return record.SignOffTaken{}, nil
	}
	place, ok := s.walk.PlaceOf(phase.Accepting)
	if !ok {
		return record.SignOffTaken{}, nil
	}
	return e.store.TakeSignOff(ctx, tx, s.taskID, place)
}

// UnprovedStartLine is the line of a merger's start that carries no sign-off mark because the
// backfill could prove neither that an earlier release's sign-off was owed nor that it was used.
// The line does not say which queue the launch waits in: a waiting message or a charged death
// still puts it first (supervise's WakeQueue).
const UnprovedStartLine = "workflow: the merger's start has no proved sign-off priority: the records prove neither that an earlier release's sign-off is owed nor that a move into merging used it"

func (e *Engine) logUnprovedStart(ctx context.Context, s TaskScope, reason string) error {
	merger, err := stepClaim(s.issue, s.issue.Key, claim.RoleMerger)
	if err != nil {
		return err
	}
	issue, generation := s.issue.Key, s.issue.Generation
	pg.OnCommit(ctx, func() {
		e.log.Warn(UnprovedStartLine, "issue", issue, "generation", generation, "claim", string(merger), "reason", reason,
			"sinceBoot", e.unprovedStarts.Add(1))
	})
	return nil
}

type moveStart struct {
	into                 phase.Phase
	role                 claim.Role
	start                record.WaitedStart
	notices              []record.Notice
	skipsMergeForward    bool
	pull                 taskPull
	owedEffect           int64
	obligation           *record.ObligationRef
	obligationGeneration uint64
}

func (e *Engine) startMove(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, move moveStart) error {
	issue, w := s.issue, s.walk
	if record.Accepted(issue) {
		if err := e.endPendingOn(ctx, tx, issue.Key, movedAccepted(issue.Key, move.into)); err != nil {
			return err
		}
	}
	if err := e.clearHandoff(ctx, tx, issue, w, move.role); err != nil {
		return err
	}
	taken, err := e.followsSignOff(ctx, tx, s, move.into)
	if err != nil {
		return err
	}
	pull := move.pull
	var linkedMerge *record.PullRequest
	if move.into == phase.Merging {
		wasDecided := pull.decided
		if pull, err = e.startPull(ctx, tx, s, pull); err != nil {
			return err
		}
		pr = pull.row
		if pr == nil {
			ownAbsenceKnown := !wasDecided && pull.decided
			linkedMerge, err = e.linkedMergeOfTask(ctx, tx, s, nil, ownAbsenceKnown)
			if err != nil {
				return err
			}
		}
	}
	merge := pr
	if linkedMerge != nil {
		merge = linkedMerge
	}
	standing := record.MergedInMerging(merge, move.into)
	closes := mergeClosesAtMove(merge, move.into)
	linkHolds := false
	if closes {
		holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key)
		if err != nil {
			return err
		}
		linkHolds = len(holds) > 0
		if !linkHolds {
			if linkHolds, err = e.awaitsBoot(ctx, tx); err != nil {
				return err
			}
		}
		standing = !linkHolds
	}
	if standing {
		if linkedMerge == nil {
			err = e.startStandingStep(ctx, tx, s, pull)
		} else if step, ok := standingStep(s); ok {
			err = e.startMadeMerge(ctx, tx, s, step, decidedPull(linkedMerge))
		}
		if err != nil {
			return err
		}
	} else if err := e.startWith(ctx, tx, s, move.role, move.start, startMarks{afterSignOff: taken.Owed, owedEffect: move.owedEffect, obligation: move.obligation, obligationGeneration: move.obligationGeneration}, pull); err != nil {
		return err
	} else if taken.Unproved != "" && move.role == claim.RoleMerger {
		if err := e.logUnprovedStart(ctx, s, taken.Unproved); err != nil {
			return err
		}
	}
	if w.RetroBesideMerge && move.into == phase.Merging {
		if err := e.giveRetroBesideMerge(ctx, tx, s, pr, closes && !linkHolds); err != nil {
			return err
		}
	}
	if err := e.queueMovedNews(ctx, tx, issue); err != nil {
		return err
	}
	for _, told := range move.notices {
		if err := e.notice(ctx, tx, issue.Key, told); err != nil {
			return err
		}
	}
	if !move.skipsMergeForward {
		if err := e.mergeForwardOnEntry(ctx, tx, s); err != nil {
			return err
		}
	}
	if !closes {
		return nil
	}
	_, err = e.closeMerged(ctx, tx, s, merge, nil)
	return err
}

func mergeClosesAtMove(pr *record.PullRequest, into phase.Phase) bool {
	return record.MergedInMerging(pr, into) && !pr.MergedIntoIssueBase
}

func (e *Engine) markRunStarted(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	now := e.now()
	mark := func(started record.Issue) error {
		run, err := e.store.RunRetro(ctx, tx, started.Key, started.Generation)
		if err != nil {
			return err
		}
		at := now
		if run == nil {
			if at, err = e.runStart(ctx, tx, started, now); err != nil {
				return err
			}
		}
		return e.store.MarkRunStarted(ctx, tx, started.Key, started.Generation, started.Tree, at, true)
	}
	if err := mark(issue); err != nil || claim.IsTreeRoot(issue.Key, issue.Tree) {
		return err
	}
	members, err := e.treeMembers(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, above := range record.Above(issue, members) {
		if err := mark(above); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) markRunStartedAtRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, now time.Time) error {
	run, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
	if err != nil || run != nil {
		return err
	}
	at, err := e.runStart(ctx, tx, issue, now)
	if err != nil {
		return err
	}
	return e.store.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, at, false)
}

func (e *Engine) queueMovedNews(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if afterStarts(ctx, issue.Key, func(ctx context.Context, tx pgx.Tx) error { return e.queueMovedNews(ctx, tx, issue) }) {
		return nil
	}
	facts, err := record.TreeNewsFacts(ctx, e.store, tx, e.cfg.Steps, issue.Tree)
	if err != nil {
		return err
	}
	if _, owes := record.OwedNews(facts).Member(issue.Key); owes {
		return record.QueueDesignNews(ctx, e.store, tx, issue.Tree, e.now())
	}
	return nil
}

// StartFirstPhase starts the first phase of one issue the waiting line has just given a slot to.
// For a child it also starts the child's own architect, which owns the child while it holds its
// role, and tells the architect above the child that it started (ChildStartedNotice). It is the
// half of the old gate-opening behaviour that needs a slot, and it is deliberately the only half
// here.
//
// It is the one place a child's first phase starts the child's architect (a later phase start
// starts a failed one again, reviveArchitect), because every door into a child's run — an
// architect's release_children or rerun_child, a person's todo under a live tree, the close of the
// last issue a child waited on — reaches the child's first phase only here. A start in each door
// would start an architect for a child that then waits at admitted for a slot, and build a pod
// for it. The start is the plain one (gateOpened's), with no task: the architect's catch-up at
// its launch's ready tells it the child and every issue under it (claimReady). Starting a claim
// that already exists resumes its session, so a child that comes back — a rerun, a person's move
// back to todo — gets the architect that worked it before (in a new session once supervise's
// Machine.forgetSession has dropped the old one). A root's architect is admission's, started
// when its tree was admitted, so a root's first phase starts no architect.
//
// It replaces the two doors that used to start a first phase themselves, the gate's opening
// (advanceAdmittedTree) and a child's release (enterChild), which are gone. Neither could stay:
// an issue that started at its gate's opening would be in a worker phase with no slot, and would
// then join the line's first part by the moment its gate opened rather than by its tree root's
// Dispatch rank, so a tree that keeps filing children would take the slots a higher-ranked root
// is waiting for. An issue that has not started waits at admitted in the line's second part,
// which is ordered by that rank, and this is where it starts.
//
// Choosing the issues — a member of a live tree, standing where enterChild left it
// (phase.Admitted) with its tree's design gate open and no unfinished Dispatch issue of its own
// — happens outside the cap loop, once per admission pass, over the facts that pass already read
// (record.Waiting and the mirror rows admission loads beside it). That selection needs no slot
// and costs nothing, so a pass that stops at a held candidate still makes it, and the state's
// `blocked` still reports exactly what the deciders decided.
//
// The start itself, the child's architect's start, its log line and the notice all say that the
// issue starts its first step, so all of them wait for the slot and travel together: told for an
// issue that got no slot, the notice would tell the architect above the child that a child began
// work it has not begun, and the architect would run for a child that does none. A pass that stops
// at a held candidate therefore withholds the starts and the notice of them alike, which is the
// honest set. The notice names the phase the move reached (phaseNow), the first step of the child's
// plan, which is planning only on today's default steps.
//
// waited is every issue the mirror row still names, in Dispatch's own order, all of them done by
// now — or empty, when the issue named none or someone took its blocked-by links off while it
// waited, which the notice's reason says instead. A child's move out of admitted tells nobody
// (noticeFor), so this child-status is the one notice of its start. A tree's own root gets no
// notice here: the architect this would tell is the root's own, which the phase-finished of the
// move out of admitted already tells (noticeFor).
//
// A first step whose role the engine's deployment no longer defines starts nothing: the move into
// it (startReady) stops the task where it stands, at admitted, and holds the issue where no other
// task of it runs (stopLostRole), whose owner the task-stopped notice tells. So a held issue is
// told no start and logs none here, a root as well as a child. The start of a child's own
// architect, which the gate's opening queues before the move (gateOpened), stays: that architect
// owns the stopped child, and its next version of the plan starts the task again.
func (e *Engine) StartFirstPhase(ctx context.Context, tx pgx.Tx, issue record.Issue, waited []string) error {
	if err := e.gateOpened(ctx, tx, issue); err != nil {
		return err
	}
	first, err := e.phaseNow(ctx, tx, issue)
	if err != nil {
		return err
	}
	if first == phase.Held {
		return nil
	}
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		e.logOnCommit(ctx, "workflow: the root of this tree takes its slot and starts its own first phase", "issue", issue.Key)
		return nil
	}
	if len(waited) == 0 {
		e.logOnCommit(ctx, "workflow: this child names no issue it waits on any longer, so it starts",
			"issue", issue.Key, "tree", issue.Tree)
	} else {
		e.logOnCommit(ctx, "workflow: this child's blocker waits ended, so it starts",
			"issue", issue.Key, "tree", issue.Tree, "blockers", waited)
	}
	return e.notice(ctx, tx, issue.Key, ChildStartedNotice(issue.Key, issue.Tree, first, waited))
}

func (e *Engine) gateOpened(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if err := e.planFirstStep(ctx, tx, issue); err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.IssueBranchOf(issue)); err != nil {
		return err
	}
	if !claim.IsTreeRoot(issue.Key, issue.Tree) {
		start, err := e.childArchitectStart(ctx, tx, issue)
		if err != nil {
			return err
		}
		if err := e.enqueue(ctx, tx, issue.Key, start); err != nil {
			return err
		}
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	if stored == nil {
		return e.transition(ctx, tx, noPlanScope(issue), TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{}, nil, "")
	}
	if _, held, err := e.HoldForSinks(ctx, tx, issue); err != nil || held {
		return err
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers || issue.Phase != phase.Admitted {
		return err
	}
	return e.startReady(ctx, tx, issue, stored, TriggerGateOpened, "the design gate opened")
}

func (e *Engine) stopLostRole(ctx context.Context, tx pgx.Tx, s TaskScope, lost record.TaskPlace, end StepEnd) error {
	why, told := lostStop(s, lost, e.cfg.Deployment)
	refusal, err := e.stopTask(ctx, tx, s, why, told.Reason, end, false)
	if err != nil {
		return err
	}
	if refusal != nil {
		return fmt.Errorf("stop task %s of %s at its lost role: %s", s.walk.Task, s.issue.Key, refusal.Message)
	}
	return e.notice(ctx, tx, s.issue.Key, told)
}

func (e *Engine) keepLostStop(ctx context.Context, tx pgx.Tx, s TaskScope, lost record.TaskPlace, fact intake.DispatchIssue) error {
	why, told := lostStop(s, lost, e.cfg.Deployment)
	if err := e.store.StopTask(ctx, tx, s.taskID, why); err != nil {
		return err
	}
	kept := s.issue.Status
	s.walk.State, s.walk.StoppedReason = record.TaskStopped, why
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a todo starts no task whose step names a role the deployment no longer defines; the task stays stopped",
		"issue", s.issue.Key, "tree", s.issue.Tree, "task", s.walk.Task, "step", lost.Position, "reason", why)
	if err := e.enqueue(ctx, tx, s.issue.Key, record.OrdinaryStatusWrite(kept, fact.Status, told.Reason)); err != nil {
		return err
	}
	return e.notice(ctx, tx, s.issue.Key, told)
}

func lostStop(s TaskScope, lost record.TaskPlace, d plan.Deployment) (string, record.Notice) {
	why, role, _ := s.walk.lostWork(lost, d)
	return why, record.Notice{Kind: "task-stopped", Role: claim.Role(role), Phase: s.standsAt(),
		Reason: fmt.Sprintf("task %s of %s was stopped: %s", s.walk.Task, s.issue.Key, why)}
}

func (e *Engine) stopLostRoles(ctx context.Context, tx pgx.Tx) error {
	issues, err := e.store.Issues(ctx, tx)
	if err != nil {
		return err
	}
	var names []string
	shadowed := map[string][]string{}
	for _, issue := range issues {
		if issue.Project != e.cfg.Project || issue.Phase == phase.Done || record.OutOfWorkflow(issue.Status) {
			continue
		}
		scopes, err := e.scopes(ctx, tx, issue)
		if err != nil {
			return err
		}
		for _, role := range plannedRoles(scopes) {
			if !e.cfg.Deployment.Defines(role.Role) || !plan.Overrides(role.Role, true) {
				continue
			}
			if _, seen := shadowed[role.Role]; !seen {
				names = append(names, role.Role)
			}
			shadowed[role.Role] = append(shadowed[role.Role], issue.Key)
		}
		stopped := false
		for _, s := range scopes {
			if stopped {
				if s, err = e.scopeAgain(ctx, tx, s); err != nil {
					return err
				}
			}
			if planHold(s) {
				continue
			}
			lost, ok := s.walk.lostStep(e.cfg.Deployment)
			if !ok {
				continue
			}
			if refusal := stopRefusal(s); refusal != nil {
				e.logOnCommit(ctx, "workflow: a task whose step no role may start under the deployment is not stopped where it stands",
					"issue", issue.Key, "task", s.walk.Task, "step", lost.Position, "reason", refusal.Message)
				continue
			}
			if err := e.stopLostRole(ctx, tx, s, lost, stepStopped); err != nil {
				return err
			}
			stopped = true
		}
	}
	for _, name := range names {
		e.logOnCommit(ctx, "workflow: a role of the deployment has the name of a role the plan in force of an issue defines; each such issue keeps its plan's role until a version of its plan changes it, and every other issue takes the deployment's",
			"role", name, "issues", shadowed[name])
	}
	return nil
}

func plannedRoles(scopes []TaskScope) []record.PlanRole {
	if len(scopes) == 0 {
		return nil
	}
	return scopes[0].walk.Roles
}
