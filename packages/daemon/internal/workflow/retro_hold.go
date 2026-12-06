package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// retroHeld is the first of the three holds on issue's acceptance that holds it (acceptanceHeld,
// in R8's order) where issue moves into the phase the pass of its task's last step moves it into
// (to, Walk.afterSteps: the retro, or merging on the line of the retro beside the merge) and its
// task's last step is not the owner's sign-off, and no hold for every other move. A parent is
// accepted only once checks across the issues under it prove each of its requirements
// (dispatch://INFRA-3320 R8): after the issues beneath it on its Dispatch chain, the roots of any
// tree that rest on its approval, and its open Dispatch children. The owner's sign-off is refused
// while any of them holds it (acceptanceHolds), so a task whose last step is the sign-off passes
// into its retro, or its merge, with none of them holding it. A task whose last step is another
// has no such refusal before its retro: a task with no step acceptance:owner, and a task whose
// sign-off stands before another step (`implementer acceptance:owner reviewer`), where an issue
// may come to hold the parent after the sign-off. Such a parent is held before its retro instead
// (transition), from the phase it moved into for its children (record.HoldForChildren), until none
// of the three holds it (StartHeldRetro): on the line of the retro beside the merge it is held
// before its merge and its retro, from merging. The hold releases the parent's slot even with a
// live binding (record.SlotRule.KeepsSlotAt, which reads such a parent at its retro on either
// line), leaving that slot free for a child. An issue with no plan rows walks today's line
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
// of that hold, in the words of the sign-off's refusal of it (acceptanceHold.holding); what that
// refusal tells the owner to do about them (holdTexts.retro); and what starts the retro
// (intake.HeldParentRetroStarts). A notice of the issues beneath it or of its open Dispatch
// children ends with the sentence on a write the daemon has not taken yet and that write's rules
// word for word (endChildWords), as the sign-off's refusal does (endChildrenFirst); a resting root
// is a tree of its own, which no status write of this architect ends. It names the retro and the
// implementer whose work the hold keeps, as the held notice of any hold names the phase it is from
// (HeldNotice).
func retroHeldNotice(parent string, held acceptanceHold, movedBack bool, from phase.Phase) record.Notice {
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
	return record.Notice{Kind: "retro-held", Role: phase.RoleFor(phase.Retro), Phase: phase.Retro, Reason: reason}
}

// tellRetroHeld tells the owner of parent, held before its retro on w, the walk of its run, what
// holds it (retroHeldNotice): once for each of the three holds on its acceptance and each run of
// the retro the hold stands in place of. The hold tells the first that holds the parent as it is
// entered (holdBeforeRetro, where entry is the trigger of the move that entered it), and each read
// of the holds after it (StartHeldRetro, at the settle of each fact and at an admission pass,
// where entry is "") tells the first that holds it then where no notice of the run has named that
// hold: so the owner hears of each hold as it comes first in R8's order, naming each issue that
// holds the parent then, and never again for a settle or a pass that finds the same hold. The run
// is the count of starts of the place the hold stands in place of on the parent's task
// (record.StepStarts) in its generation, which the release raises: its retro's, or its merge's on
// the line of the retro beside the merge, whose retro starts once in a run and whose merger starts
// at each release. So a parent held again after a later pass of its last step is told again. The
// marks are written in the notice's own transaction.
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
	starts, err := e.store.StepStarts(ctx, tx, parent.Key, place.StepPlace(w.Task))
	if err != nil {
		return err
	}
	run := fmt.Sprintf("%s:%d:%s:%d", parent.Key, parent.Generation, w.Task, starts.Starts)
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
	return e.notice(ctx, tx, parent.Key, retroHeldNotice(parent.Key, held, movedBack, record.PlacedAt(parent)))
}

// heldParentWait is why parent, held before its retro (record.HoldForChildren), still waits,
// decided once (heldParentWaitOf) for both answers that say it: the refusal of a release of the
// hold (planHoldRefusal) and the reason posted beside the status a todo on a held root is set back
// to (releaseHeldRoot). held is the first of the three holds on its acceptance that holds it
// (acceptanceHeld). With none holding it its tree alone holds it, since the settle of every fact
// and every admission pass release such a parent where its tree runs (releaseHeldParents, admit's
// childrenWaits): tree is the tree the state names for parent on its Dispatch chain
// (record.Chains.StateTree), whose gate root runs nothing yet, as R4's rule reads it
// (record.TreeRuns): it waits in the line for the slot it does not hold.
type heldParentWait struct {
	parent record.Issue
	held   acceptanceHold
	tree   string
}

// heldParentWaitOf decides why parent, held before its retro, still waits, on the Dispatch chains
// of its project read once with parent named (record.ReadChains): the first hold on its acceptance
// that holds it (acceptanceHeldOn), and where none does, its tree on those chains.
func (e *Engine) heldParentWaitOf(ctx context.Context, tx pgx.Tx, parent record.Issue) (heldParentWait, error) {
	chains, err := record.ReadChains(ctx, tx, e.store, parent.Project, []string{parent.Key})
	if err != nil {
		return heldParentWait{}, err
	}
	held, err := e.acceptanceHeldOn(ctx, tx, parent, chains)
	if err != nil || held.code != "" {
		return heldParentWait{parent: parent, held: held}, err
	}
	return heldParentWait{parent: parent, tree: chains.StateTree(parent.Key)}, nil
}

// refusal is the answer to a release of the hold, which would start the retro's role early: the
// hold that holds the parent, naming each of its issues (intake.RetryOfHeldParent), or why the
// tree runs nothing yet (intake.RetryOfHeldParentUntilTreeRuns).
func (w heldParentWait) refusal() *intake.Refusal {
	if w.held.code != "" {
		return intake.RetryOfHeldParent(w.parent.Key, record.PlacedAt(w.parent), w.held.holding())
	}
	return intake.RetryOfHeldParentUntilTreeRuns(w.parent.Key, record.PlacedAt(w.parent), w.tree)
}

// reason is the reason posted beside the status a todo on the held root is set back to, which the
// person who set the todo reads: the hold that holds the root, naming each of its issues
// (intake.HeldParentWaitsForChildren), or why its tree runs nothing yet
// (intake.HeldParentWaitsForTree). It carries none of the architect's rules for ending a child,
// which only the architect's retro-held notice gives (retroHeldNotice).
func (w heldParentWait) reason() string {
	if w.held.code != "" {
		return intake.HeldParentWaitsForChildren(w.parent.Key, record.PlacedAt(w.parent), w.held.holding())
	}
	return intake.HeldParentWaitsForTree(w.parent.Key, record.PlacedAt(w.parent), w.tree)
}

// releaseHeldParents is where a parent held before its retro (record.HoldForChildren) is released
// at the settle of every fact and of every other transaction the daemon settles (SettleFact,
// intake.OpenSettlers) that wrote an issue (record.IssuesWritten) or in which a root stopped
// resting on an ancestor (restEnded): each such parent of each project of a written issue or of
// such an ancestor has its retro started where none of the three holds on its acceptance holds it
// and its tree runs, and is told a hold no notice of its run has named where one does
// (StartHeldRetro). Every change of what stands beneath a parent writes an issue: an issue beneath
// it that leaves the workflow (leave), a change of parent in Dispatch that moves one out from under
// it, which admission records on the moved issue (admit's recordObservation), and the promotion or
// the return to work of a gate root, which makes a tree that ran nothing run again. A change of
// parent leaves the moved issue on a chain that no longer passes through the parent it left, so
// the parents are read by project, and not from the chains of the written issues: the issues of
// the project held before their retro, and those alone (record.Store.HeldForChildrenIssues), so a
// settle costs one read and the work of the parents held so, whatever the number of issues at
// work. A root that rests on the parent's approval stops resting on it when it leaves the workflow
// or when its step's wait on the parent's approval request ends, each of which names the parent
// (restEnded). The end of a hold over a Dispatch child, a child never released among them, changes
// the daemon's mirror of Dispatch alone, which the admission pass reads for every held parent of
// its project (admit's childrenWaits, StartHeldRetro). So nothing leaves a parent held with nothing
// holding it in a tree that runs past the next settle or pass: such a parent stands in a tree that
// runs nothing, whose gate root waits in the line, and the hold's refusal of a retry names that
// wait (planHoldRefusal) where it names no issue that holds it. Each project is read once, and a
// fact that wrote no issue and ended no rest reads nothing.
func (e *Engine) releaseHeldParents(ctx context.Context, tx pgx.Tx, written []string) error {
	if len(written) == 0 {
		return nil
	}
	issues, err := e.store.IssuesByKey(ctx, tx, written)
	if err != nil {
		return err
	}
	var projects []string
	for _, issue := range issues {
		if !slices.Contains(projects, issue.Project) {
			projects = append(projects, issue.Project)
		}
	}
	for _, project := range projects {
		held, err := e.store.HeldForChildrenIssues(ctx, tx, project)
		if err != nil {
			return err
		}
		for _, parent := range held {
			if _, err := e.StartHeldRetro(ctx, tx, parent); err != nil {
				return err
			}
		}
	}
	return nil
}

// StartHeldRetro starts the retro of parent where it is held before it (record.HoldForChildren),
// its tree runs — its gate root on its Dispatch chain (record.Chains.GateRoot) runs by R4's rule
// (gateRootRuns, record.TreeRuns), on the chains of its project read once with parent named
// (record.ReadChains) — and none of the three holds on its acceptance holds it on those chains
// (acceptanceHeldOn), in the transaction whose settle or admission pass finds it so, and answers
// whether it started it; every other issue it leaves as it stands. Where a hold still holds the
// parent, its owner is told it if no notice of the run has named it yet (tellRetroHeld). A tree
// that runs nothing, one whose gate root waits in the line for its slot, or one on a chain with no
// gate root, starts no retro and tells nothing, as it runs no transition: the promotion or the
// return that runs it again writes its gate root, and that settle starts the retro. The settle
// reads each held parent of each project of an issue the fact wrote (releaseHeldParents). The
// admission pass reads, with nobody acting, a held parent of its project whose holds its own facts
// show changed or gone (admit's childrenWaits), because the end of a hold over a Dispatch child, a
// child closed, moved to icebox or moved out from under the parent, never released or not, and the
// start of one, change the daemon's mirror of Dispatch alone, which no settle of the engine reads.
//
// The hold is cleared and parent stands where its task already stands, the phase the hold is from:
// its retro ({retro 0}, moveTask at the hold), or, on the line of the retro beside the merge, its
// merge ({merge 0}). That phase's Dispatch status is queued through Engine.status, since the hold
// wrote none and the record still holds the status of the last step (PhaseStatus(held) is empty).
// The phase's worker is started with the task the pass of the last step would have started it with
// (transition): the handoff of the step the task passed last, which the hold kept on that step's
// phases row, and the pull request. Its start raises its entry and the count of starts of its
// place (start, which writes its step), not restart, which raises neither, since this act never
// ran. On the line of the retro beside the merge the merger starts so, or, on a pull request
// GitHub has already merged, the merge step alone, whose merge the move then takes where it merged
// into no other issue's branch (mergeClosesAtMove, closeMerged: the parent waits in verifying for
// its close), and the same release gives the implementer the retro as a task of no phase beside it
// (giveRetroBesideMerge), which goes on while the parent verifies: the release runs
// the part of a move it shares with the pass of the last step (startMove). The act is
// children_done, which the log line names: no row of the table moves a held issue.
func (e *Engine) StartHeldRetro(ctx context.Context, tx pgx.Tx, parent record.Issue) (bool, error) {
	if !record.HeldForChildren(parent) || !record.InLegionsWork(parent) {
		return false, nil
	}
	chains, err := record.ReadChains(ctx, tx, e.store, parent.Project, []string{parent.Key})
	if err != nil {
		return false, err
	}
	gateRoot := chains.GateRoot(parent.Key)
	root, recorded := chains.Record(gateRoot)
	if !recorded {
		return false, nil
	}
	if running, err := e.gateRootRuns(ctx, tx, chains, root, gateRoot); err != nil || !running {
		return false, err
	}
	// The task held for the issues beneath the parent is the one whose copy stands held for them
	// (scopeStanding), whatever the plan's count of tasks: the task whose line runs a retro, or a
	// running task at its retro whose issue the release before held for them.
	scopes, err := e.scopes(ctx, tx, parent)
	if err != nil {
		return false, err
	}
	at := slices.IndexFunc(scopes, func(s TaskScope) bool { return record.HeldForChildren(s.issue) })
	if at < 0 {
		return false, fmt.Errorf("start the held retro of %s: no task of its plan is held for the issues beneath it", parent.Key)
	}
	s := scopes[at]
	w := s.walk
	// A parent whose plan rows a way back dropped is held by no plan (planHold): it is a plain
	// hold, which a retry releases, and nothing starts a retro its task cannot stand at.
	if !w.Stored {
		return false, nil
	}
	held, err := e.acceptanceHeldOn(ctx, tx, parent, chains)
	if err != nil {
		return false, err
	}
	if held.code != "" {
		return false, e.tellRetroHeld(ctx, tx, parent, w, held, "")
	}
	into := w.afterSteps()
	steps := w.steps()
	if place, _ := w.PlaceOf(into); len(steps) == 0 || w.Place != place {
		return false, fmt.Errorf("start the held retro of %s: task %s stands at %+v of the line %v, not at its %s", parent.Key, w.Task, w.Place, w.Line, into)
	}
	// The report of the task's last step is on its role's row at that step's own place: the task
	// stands at its retro, the implementer's place 0, so the engine's row of the implementer where
	// the task stands is the retro's own, which no start has raised yet, and a last step of the
	// implementer's would give the retro no report. The role is the one the stored step names
	// (acceptedRoleOn reads a step's role so too): the phase of a step of a role the deployment
	// defines is step, which phase.RoleFor names no role for, and its report is named by its role.
	rows, err := e.store.Phases(ctx, tx, parent.Key)
	if err != nil {
		return false, err
	}
	last, _ := record.StepRowOf(rows, claim.Role(w.Steps[len(steps)-1].Role), w.Task, len(steps))
	// The pull request is the held task's own (scopePullRequestRow), the task that merges, whose
	// merge is the issue's: on a plan of several tasks the issue's own branch holds another task's,
	// and the merger's task, the merge a move into merging finds made (record.MergedInMerging,
	// mergeClosesAtMove) and the retro's task each read this one.
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return false, err
	}
	status := PhaseStatus(into)
	if err := e.status(ctx, tx, &parent, status, ""); err != nil {
		return false, err
	}
	// The task held with its parent where it stands runs again there (releaseTask, the scope's
	// release of its own task), as the parent does: the release moves no task (moveTask). The hold
	// read the parent's running steps at its retro (record.RunningOf), each marked held with its
	// task (record.RunningStep.Held), so the copy in hand reads them again with the hold gone, as a
	// fresh read of it does: at its retro, or, where the release puts back merging, the steps of that
	// phase.
	if err := e.releaseTask(ctx, tx, &s); err != nil {
		return false, err
	}
	s.issue.Phase, s.issue.Hold, s.issue.Status = into, nil, status
	takeStatusCount(&s.issue, &parent)
	if err := e.readRunning(ctx, tx, &s.issue); err != nil {
		return false, err
	}
	if binding := s.issue.LiveSlotBinding(); binding != nil && binding.Task == w.Task && e.cfg.SlotRule.KeepsSlotAt(s.issue, into) {
		if err := e.oweSlot(ctx, tx, &s.issue, *binding); err != nil {
			return false, err
		}
	}
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return false, err
	}
	parent = s.issue
	// The release takes the issue out of held into a phase, which is a movement (the rule in
	// dispatchIssue).
	if err := e.store.MarkIssueMoved(ctx, tx, parent.Key, e.now()); err != nil {
		return false, err
	}
	started := "its retro starts"
	if w.RetroBesideMerge {
		started = "its merge and its retro start"
	}
	e.logOnCommit(ctx, "workflow: nothing holds a parent held before its retro any longer, and "+started, "issue", parent.Key, "gate_root", gateRoot,
		"task", w.Task, "act", "children_done", "from", phase.Held, "to", into, "status", parent.Status)
	// The rest is the part of a move the release shares with the pass of the last step (startMove,
	// as transition calls it), whose end of the waits on an accepted issue ends every wait of a step
	// of another root on the parent as an ancestor: the parent now stands in its retro or its merge,
	// with no hold, so it is accepted (record.Accepted) as the pass of its last step makes it
	// (dispatch://INFRA-3320). It differs in three ways, each for its own reason. The role it starts,
	// and whose handoff it clears, is the role of the phase the release puts back (phase.RoleFor):
	// the implementer of the retro, or the merger of the merge. The release enters only those two
	// phases, whose roles their phase names, where transition reads the role from the walk it moved
	// (Walk.endingRole), because a move of the table can enter a step of a role the deployment
	// defines (phase.Step), which phase.RoleFor names no role for. The release sends no notice of
	// its move: the notice of the hold told the owner what its release starts (retroHeldNotice,
	// intake.HeldParentRetroStarts), and the log line above names the release. And a release into
	// the retro, on the line of a run whose row holds retro_beside_merge false, asks nothing of the
	// merge forward, as the hold before it asked nothing (holdBeforeRetro): the retro is where the
	// merge comes next (classify.MergeComesNext), an ask made in implementing stays on the record for
	// the move into merging, which asks the merger, and the merge policy of the retro
	// (mergeForwardOnEntry) writes, so the release does not apply it: it withdraws an implementer's
	// ask the retro does not owe, holds a worker an open ask holds there, and tells a confirmed
	// conflict. The start is the release's own, of a step that never ran, from held, with the report
	// of the task's last step and the pull request (startReport).
	if err := e.startMove(ctx, tx, s, pr, moveStart{into: into, role: phase.RoleFor(into),
		start:             record.WaitedStart{StartReport: startReport(parent, last, pr), StepWaitFrom: phase.Held},
		skipsMergeForward: !w.RetroBesideMerge}); err != nil {
		return false, err
	}
	return true, nil
}
