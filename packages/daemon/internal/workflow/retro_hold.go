package workflow

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// retroHeld is the first of the three holds on issue's acceptance that holds it (acceptanceHeld,
// in R8's order) where issue moves into the phase the pass of its task's last step moves it into
// (to, Walk.afterSteps: the retro, or merging on the line of the retro beside the merge) and its
// task's last step is not the owner's sign-off, and no hold for every other move. A parent is
// accepted only once checks across the issues under it prove each of its requirements
// (dispatch://INFRA-3320 R8): after the issues beneath it in its tree, the roots of any tree that
// rest on its approval, and its open Dispatch children. The owner's sign-off is refused while any
// of them holds it (acceptanceHolds), so a task whose last step is the sign-off passes into its
// retro, or its merge, with none of them holding it. A task whose last step is another has no such
// refusal before its retro: a task with no step acceptance:owner, and a task whose sign-off stands
// before another step (`implementer acceptance:owner reviewer`), where an issue may come to hold
// the parent after the sign-off. Such a parent is held before its retro instead (transition), from
// the phase it moved into for its children (record.HoldForChildren), until none of the three holds
// it (StartHeldRetro): on the line of the retro beside the merge it is held before its merge and
// its retro, from merging. The hold releases the parent's slot even with a live binding
// (record.SlotRule.KeepsSlotAt, which reads such a parent at its retro on either line), leaving
// that slot free for a child. An issue with no plan rows walks today's line
// (todaysWalk), whose last step is the owner's sign-off, so it is never held so.
func (e *Engine) retroHeld(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, to phase.Phase) (acceptanceHold, error) {
	steps := w.steps()
	if to != w.afterSteps() || len(steps) == 0 || steps[len(steps)-1] == phase.Accepting {
		return acceptanceHold{}, nil
	}
	return e.acceptanceHeld(ctx, tx, issue)
}

// retroHeldNotice tells the owner of parent that Legion holds it before its retro while held, the
// first of the three holds on its acceptance, holds it: the move that entered the hold, the pass of
// its task's last step or, where movedBack, a move back out of merging; what the hold holds the
// parent before, by from, the phase it is from (intake.HeldParentWaitsBefore: on the line of the
// retro beside the merge, from merging, its merge and its retro, which start together); each issue
// of that hold, in the words the hold's texts name them with (acceptanceHold.holding); what those
// texts tell the owner to do about them (holdTexts.retro); and what starts the retro
// (intake.HeldParentRetroStarts). A notice of the issues beneath it or of its open Dispatch
// children ends with the sentence on a write the daemon has not taken yet and that write's rules
<<<<<<< HEAD
// word for word (endChildWords), as the close's refusal does (endChildrenFirst); a resting root
// is a tree of its own, which no status write of this architect ends. It names the retro and the
// implementer whose work the hold keeps, as the held notice of any hold names the phase it is from
// (HeldNotice).
func retroHeldNotice(parent string, held acceptanceHold, movedBack bool, from phase.Phase) record.Notice {
||||||| merged common ancestors
// word for word (endChildWords), as the sign-off's refusal does (endChildrenFirst); a resting root
// is a tree of its own, which no status write of this architect ends. It names the retro and the
// implementer whose work the hold keeps, as the held notice of any hold names the phase it is from
// (HeldNotice).
func retroHeldNotice(parent string, held acceptanceHold, movedBack bool, from phase.Phase) record.Notice {
=======
// word for word (endChildWords), as the sign-off's refusal does (endChildrenFirst); a resting root
// is a tree of its own, which no status write of this architect ends. It names the retro and its
// work role, not the owner who may do the retro of a task with no implementation step.
func retroHeldNotice(parent string, held acceptanceHold, movedBack bool, from phase.Phase, steps []record.PlanStep) record.Notice {
>>>>>>> b1118023d0dfbe5caf20db192dcf60da7b524cf3
	texts := acceptanceHolds[held.code]
	entered := "%[1]s passed its last step"
	if movedBack {
		entered = "%[1]s moved back from merging"
	}
	reason := fmt.Sprintf(entered+", and Legion holds it before %[4]s while %[2]s. "+texts.retro+" %[3]s", parent, held.holding(), intake.HeldParentRetroStarts,
		intake.HeldParentWaitsBefore(from))
	if texts.childRules {
		reason += " " + endChildWords
	}
	role := record.PlaceRoleAt(steps, record.TaskPlace{Kind: record.PlaceRetro})
	return record.Notice{Kind: "retro-held", Role: role, Phase: phase.Retro, Reason: reason}
}

// tellRetroHeld tells the owner of parent, held before its retro on w, the walk of its run, what
// holds it (retroHeldNotice): once for each of the three holds on its acceptance and each run of
// the retro the hold stands in place of. The hold tells the first that holds the parent as it is
// entered (holdBeforeRetro, where entry is the trigger of the move that entered it), and each read
// of the holds after it (StartHeldRetro, at the settle of each fact and at an admission pass,
// where entry is "") tells the first that holds it then where no notice of the run has named that
// hold: so the owner hears of each hold as it comes first in R8's order, naming each issue that
// holds the parent then, and never again for a settle or a pass that finds the same hold. The run
// is the count of starts of the latest run of the place the hold stands in place of on the
// parent's task (record.Store.LatestRun, 0 where the place has none) in its generation, which the
// release raises: its retro's, or its merge's on the line of the retro beside the merge, whose
// retro starts once in a run and whose merger starts at each release. So a parent held again
// after a later pass of its last step is told again. The marks are written in the notice's own
// transaction.
//
// Each notice of a run names the move that entered its hold: the hold marks a run a move back out
// of merging entered (TriggerBackward), and a later read words its notice by that mark. A run with
// no such mark was entered by the pass of the task's last step, or by an earlier release, whose
// hold marked no move; a later read words the notice of such a run as that pass.
//
// The issues beneath the parent are told by a later read only in a run whose hold this release
// entered, which marks the run so: a hold an earlier release entered held the parent for the
// issues beneath it alone and told its owner of them then, so the first settle after the upgrade
// tells them nothing again, and tells only a hold of the other two that comes to hold the parent.
func (e *Engine) tellRetroHeld(ctx context.Context, tx pgx.Tx, parent record.Issue, w Walk, held acceptanceHold, entry TriggerKind) error {
	place, _ := w.PlaceOf(w.afterSteps())
	latest, _, err := e.store.LatestRun(ctx, tx, parent.Key, place.StepPlace(w.Task))
	if err != nil {
		return err
	}
	run := fmt.Sprintf("%s:%d:%s:%d", parent.Key, parent.Generation, w.Task, latest.Ref.Starts())
	movedBack := entry == TriggerBackward
	if entry != "" {
		if _, err := e.store.MarkProcessed(ctx, tx, "retro-held-entered", run); err != nil {
			return err
		}
		if movedBack {
			if _, err := e.store.MarkProcessed(ctx, tx, "retro-held-moved-back", run); err != nil {
				return err
			}
		}
	} else if held.code == signOffChildInWorkflow {
		if ours, err := e.store.Processed(ctx, tx, "retro-held-entered", run); err != nil || !ours {
			return err
		}
	}
	fresh, err := e.store.MarkProcessed(ctx, tx, "retro-held-told", run+":"+held.code)
	if err != nil || !fresh {
		return err
	}
	if entry == "" {
		if movedBack, err = e.store.Processed(ctx, tx, "retro-held-moved-back", run); err != nil {
			return err
		}
	}
	return e.notice(ctx, tx, parent.Key, retroHeldNotice(parent.Key, held, movedBack, w.placePhase(), w.Steps))
}

// heldParentWait is why parent, held before its retro (record.HoldForChildren), still waits,
// decided once (heldParentWaitOf) for both answers that say it: the refusal of a release of the
// hold (planHoldRefusal) and the reason posted beside the status a todo on a held root is set back
// to (releaseHeldRoot). from is the phase its held task's hold is from (TaskScope.placedAt), which
// both answers name. held is the first of the three holds on its acceptance that holds it
// (acceptanceHeld). With none holding it its tree alone holds it, since the settle of every fact
// and every admission pass release such a parent in a tree that runs (settleBeside, the workflow
// core's releaseHeldRetro, admit's
// childrenWaits): the tree lingers after its root left the workflow, where lingers says so, and
// otherwise its root waits in the line for the promotion that opens it, a hand-over among them
// (record.TreeRuns, record.QueuedRoot).
type heldParentWait struct {
	parent  record.Issue
	from    phase.Phase
	held    acceptanceHold
	lingers bool
}

// heldParentWaitOf decides why parent, whose task is held before its retro from the phase from,
// still waits.
func (e *Engine) heldParentWaitOf(ctx context.Context, tx pgx.Tx, parent record.Issue, from phase.Phase) (heldParentWait, error) {
	held, err := e.acceptanceHeld(ctx, tx, parent)
	if err != nil || held.code != "" {
		return heldParentWait{parent: parent, from: from, held: held}, err
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, parent.Tree)
	return heldParentWait{parent: parent, from: from, lingers: lingers}, err
}

// refusal is the answer to a release of the hold, which would start the retro's role early: the
// hold that holds the parent, naming each of its issues (intake.RetryOfHeldParent), or why the
// tree runs nothing yet (intake.RetryOfHeldParentUntilTreeRuns).
func (w heldParentWait) refusal() *intake.Refusal {
	if w.held.code != "" {
		return intake.RetryOfHeldParent(w.parent.Key, w.from, w.held.holding())
	}
	return intake.RetryOfHeldParentUntilTreeRuns(w.parent.Key, w.from, w.parent.Tree, w.lingers)
}

// reason is the reason posted beside the status a todo on the held root is set back to, which the
// person who set the todo reads: the hold that holds the root, naming each of its issues
// (intake.HeldParentWaitsForChildren), or why its tree runs nothing yet
// (intake.HeldParentWaitsForTree). It carries none of the architect's rules for ending a child,
// which only the architect's retro-held notice gives (retroHeldNotice).
func (w heldParentWait) reason() string {
	if w.held.code != "" {
		return intake.HeldParentWaitsForChildren(w.parent.Key, w.from, w.held.holding())
	}
	return intake.HeldParentWaitsForTree(w.parent.Key, w.from, w.parent.Tree, w.lingers)
}

// A parent held before its retro (record.HoldForChildren) is released at the settle of every fact
// and of every other transaction the daemon settles (SettleFact, intake.OpenSettlers), where none
// of the three holds on its acceptance holds it and its tree runs, and is told a hold no notice of
// its run has named where one does: the workflow core releases a parent the fact wrote (its
// settle's releaseHeldRetro), and the engine each other held parent of each tree in which the fact
// wrote an issue, or which holds an ancestor a root stopped resting on in the fact (restEnded)
// (settleBeside, StartHeldRetro). Every change of what stands beneath a parent is the write of an
// issue of the parent's tree: an issue beneath it that leaves the workflow (leave), a re-parent in
// Dispatch that moves one out from under it (admit's recordObservation), the parent itself handed
// over as a root of its own with its hold and its plan once its old root's linger closes (admit's
// readmit), and the promotion or the reopen of a root, which makes a tree that ran nothing run
// again. A root that rests on the parent's approval stops resting on it when it leaves the workflow
// or when its step's wait on the parent's approval request ends, each of which names the parent
// (restEnded). The end of a hold over a Dispatch child, a child never released among them, changes
// the daemon's mirror of Dispatch alone, which the admission pass reads for every held parent of
// its project (admit's childrenWaits, StartHeldRetro). So nothing leaves a parent held with nothing
// holding it in a tree that runs past the next settle or pass: such a parent stands in a tree that
// runs nothing, whose root lingers or waits in the line, and the hold's refusal of a retry names
// that wait (planHoldRefusal) where it names no issue that holds it.

// StartHeldRetro starts the retro of parent where it is held before it (record.HoldForChildren),
// none of the three holds on its acceptance holds it (acceptanceHeld) and its tree runs
// (record.TreeRunning), in the transaction whose settle or admission pass finds it so, and answers
// whether it started it; every other issue it leaves as it stands. Where a hold still holds the
// parent, its owner is told it if no notice of the run has named it yet (tellRetroHeld). A tree
// that runs nothing, one whose root lingers or waits in the line for its tree to open, starts no
// retro, as it runs no transition: the promotion or the reopen that runs it again writes its root,
// and that settle starts the retro. The settle reads each held parent of each tree the fact wrote
// that the workflow core does not settle (settleBeside). The admission pass reads, with nobody
// acting, a held parent of its project whose holds its own facts show changed or gone (admit's
// childrenWaits), because the end of a hold over a Dispatch child, a child closed, moved to icebox
// or moved out from under the parent, never released or not, and the start of one, change the
// daemon's mirror of Dispatch alone, which no settle of the engine reads. The release itself is
// releaseHeld.
func (e *Engine) StartHeldRetro(ctx context.Context, tx pgx.Tx, parent record.Issue) (bool, error) {
	if !record.HeldForChildren(parent) || !record.InWorkflow(parent) {
		return false, nil
	}
	root, err := e.store.Issue(ctx, tx, parent.Tree)
	if err != nil || root == nil {
		return false, err
	}
	if running, err := record.TreeRunning(ctx, e.store, tx, *root, e.cfg.Steps); err != nil || !running {
		return false, err
	}
	// The task held for the issues beneath the parent is the one that stands held for them
	// (TaskScope.heldFor, its own row's hold), whatever the plan's count of tasks: the task whose
	// line runs a retro.
	scopes, err := e.scopes(ctx, tx, parent)
	if err != nil {
		return false, err
	}
	// A parent whose plan rows a way back dropped holds no task (noPlanScope), so no plan holds it
	// (planHold), and nothing starts a retro its task cannot stand at.
	if len(scopes) == 1 && !scopes[0].walk.Stored {
		return false, nil
	}
	at := slices.IndexFunc(scopes, func(s TaskScope) bool { return s.heldFor(record.HoldForChildren) })
	if at < 0 {
		return false, fmt.Errorf("start the held retro of %s: no task of its plan is held for the issues beneath it", parent.Key)
	}
	s := scopes[at]
	held, err := e.acceptanceHeld(ctx, tx, parent)
	if err != nil {
		return false, err
	}
	if held.code != "" {
		return false, e.tellRetroHeld(ctx, tx, parent, s.walk, held, "")
	}
	return true, e.releaseHeld(ctx, tx, s, startMarks{}, 0, time.Time{})
}

// ReleaseHeldStep makes the release of task id of issue, held before its retro for its children,
// that the workflow core decided (its settle's releaseHeldRetro), whose save wrote the task free of
// its hold where it stands: the rest of the release, as StartHeldRetro makes it (releaseHeld), its
// start naming owed, the core's owe_task or the start obligation of the core's wait for a busy
// agent, and its opening generation; a zero owed names none. agentWaitSince is the moment that
// wait's await_agent holds the start from, zero for any other owed (StartStep).
func (e *Engine) ReleaseHeldStep(ctx context.Context, tx pgx.Tx, issue record.Issue, id string, owed record.ObligationRef, obligationGeneration uint64,
	agentWaitSince time.Time,
) error {
	s, err := e.scopeOf(ctx, tx, issue, id)
	if err != nil {
		return err
	}
	return e.releaseHeld(ctx, tx, s, owedStartMarks(owed, obligationGeneration), agentWaitEffectOf(owed), agentWaitSince)
}

// releaseHeld releases s's task, held before its retro, and its issue, with marks on its start and
// agentWait, the core's wait for a busy agent it may start under (agentWaitEffectOf), held from
// agentWaitSince.
//
// The hold is cleared and parent stands where its task already stands, the phase the hold is from:
// its retro ({retro 0}, moveTask at the hold), or, on the line of the retro beside the merge, its
// merge ({merge 0}). That phase's Dispatch status is queued through Engine.status, since the hold
// wrote none and the record still holds the status of the last step (PhaseStatus(held) is empty).
// The phase's worker is started with the task the pass of the last step would have started it with
// (transition): the reports of the task's final step or final join, each kept on its own step row,
// and the task's selected pull request. Its start raises
// its entry and start count rather than restarting an act that never ran. Beside the merge, the
// release starts the merger or takes its already merged pull request, and gives the implementation
// worker the retro as a task of no phase (startMove).
func (e *Engine) releaseHeld(ctx context.Context, tx pgx.Tx, s TaskScope, marks startMarks, agentWait int64, agentWaitSince time.Time) error {
	parent, w := s.issue, s.walk
	into := w.afterSteps()
	steps := w.steps()
	if place, _ := w.PlaceOf(into); len(steps) == 0 || w.Place != place {
		return fmt.Errorf("start the held retro of %s: task %s stands at %+v of the line %v, not at its %s", parent.Key, w.Task, w.Place, w.Line, into)
	}
	// The report of the task's last step is on its role's row at that step's own place: the task
	// stands at its retro, the implementer's place 0, so the engine's row of the implementer where
	// the task stands is the retro's own, which no start has raised yet, and a last step of the
	// implementer's would give the retro no report. The role is the one the stored step names
	// (acceptedRoleOn reads a step's role so too): a step of a role the issue's plan
	// defines runs as step, whose phase names no role of its own, and its report names its role.
	rows, err := e.store.Phases(ctx, tx, parent.Key)
	if err != nil {
		return err
	}
	last, _ := record.StepRowOf(rows, claim.Role(w.Steps[len(steps)-1].Role), w.Task, len(steps))
	// Keep the final join's step rows in place order; a serial final step has no reports slice.
	var reports []record.PhaseRow
	first := plan.JoinStart(len(steps), func(at int) bool { return w.Steps[at-1].Together })
	if first < len(steps) {
		reports = make([]record.PhaseRow, len(steps)-first+1)
		for place := first; place < len(steps); place++ {
			reports[place-first], _ = record.StepRowOf(rows, claim.Role(w.Steps[place-1].Role), w.Task, place)
		}
		reports[len(reports)-1] = last
	}
	// A new start selects the task's current branch-own pull request once.
	pull, err := e.startPull(ctx, tx, s, taskPull{})
	if err != nil {
		return err
	}
	pr := pull.row
	status := PhaseStatus(into)
	if err := e.status(ctx, tx, parent, status, ""); err != nil {
		return err
	}
	// The task held with its parent where it stands runs again there (releaseTask, the scope's
	// release of its own task), as the parent does: the release moves no task (moveTask). The hold
	// read the parent's running steps at its retro (record.RunningOf), each marked held with its
	// task (record.RunningStep.Held), so the scope in hand reads them again with the hold gone, as a
	// fresh read of the issue does (runningAt, at the task's standing): at its retro, or, where the
	// release puts back merging, the steps of that phase.
	if err := e.releaseTask(ctx, tx, &s); err != nil {
		return err
	}
	s.issue.Status = status
	if err := e.readRunning(ctx, tx, &s); err != nil {
		return err
	}
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return err
	}
	if binding := s.issue.LiveSlotBinding(); binding != nil && binding.Task == w.Task && e.cfg.SlotRule.KeepsSlotAt(s.issue, into) {
		if err := e.oweSlot(ctx, tx, &s.issue, *binding); err != nil {
			return err
		}
	}
	parent = s.issue
	// The release takes the issue out of held into a phase, which is a movement (the rule in
	// dispatchIssue).
	if err := e.store.MarkIssueMoved(ctx, tx, parent.Key, e.now()); err != nil {
		return err
	}
	started := "its retro starts"
	if w.RetroBesideMerge {
		started = "its merge and its retro start"
	}
	e.logOnCommit(ctx, "workflow: nothing holds a parent held before its retro any longer, and "+started, "issue", parent.Key, "tree", parent.Tree,
		"task", w.Task, "act", "children_done", "from", phase.Held, "to", into, "status", parent.Status)
	// The rest is the part of a move the release shares with the pass of the last step (startMove,
	// as transition calls it), whose end of the waits on an accepted issue ends every wait of a step
	// of another root on the parent as an ancestor: the parent now stands in its retro or its merge,
	// with no hold, so it is accepted (record.Accepted) as the pass of its last step makes it.
	// The role it starts, and whose handoff it clears, is read as
	// transition reads it, on the task's walk (Walk.endingRole): the implementer of the retro, or
	// the merger of the merge. It differs in two ways, each for its own reason. The release sends no
	// notice of its move: the notice of the hold told the owner what its release starts
	// (retroHeldNotice, intake.HeldParentRetroStarts), and the log line above names the release. And
	// a release into the retro, on the line of a run whose row holds retro_beside_merge false, asks
	// nothing of the merge forward, as the hold before it asked nothing (holdBeforeRetro): the retro
	// is where the merge comes next (classify.MergeComesNext), an ask made in implementing stays on
	// the record for the move into merging, which asks the merger, and the merge policy of the retro
	// (mergeForwardOnEntry) writes, so the release does not apply it: it withdraws an implementer's
	// ask the retro does not owe, holds a worker an open ask holds there, and tells a confirmed
	// conflict. The start carries each report of the final step or join and the selected pull request.
	return e.startMove(ctx, tx, s, pr, moveStart{into: into, role: w.endingRole(into), pull: pull, owedEffect: marks.owedEffect,
		obligation: marks.obligation, obligationGeneration: marks.obligationGeneration,
		start: record.WaitedStart{StartReport: moveReport(parent, last, reports, priorReportsOf(s.walk)), StepWaitFrom: phase.Held, AgentWaitEffect: agentWait,
			AgentWaitSince: agentWaitSince},
		skipsMergeForward: !w.RetroBesideMerge})
}
