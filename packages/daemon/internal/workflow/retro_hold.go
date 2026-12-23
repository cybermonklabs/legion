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

func (e *Engine) retroHeld(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, to phase.Phase) (acceptanceHold, error) {
	steps := w.steps()
	if to != w.afterSteps() || len(steps) == 0 || steps[len(steps)-1] == phase.Accepting {
		return acceptanceHold{}, nil
	}
	return e.acceptanceHeld(ctx, tx, issue)
}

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
	return record.Notice{Kind: "retro-held", Role: record.PlaceRole(record.PlaceRetro, record.PlanStep{}), Phase: phase.Retro, Reason: reason}
}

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
	return e.notice(ctx, tx, parent.Key, retroHeldNotice(parent.Key, held, movedBack, w.placePhase()))
}

type heldParentWait struct {
	parent  record.Issue
	from    phase.Phase
	held    acceptanceHold
	lingers bool
}

func (e *Engine) heldParentWaitOf(ctx context.Context, tx pgx.Tx, parent record.Issue, from phase.Phase) (heldParentWait, error) {
	held, err := e.acceptanceHeld(ctx, tx, parent)
	if err != nil || held.code != "" {
		return heldParentWait{parent: parent, from: from, held: held}, err
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, parent.Tree)
	return heldParentWait{parent: parent, from: from, lingers: lingers}, err
}

func (w heldParentWait) refusal() *intake.Refusal {
	if w.held.code != "" {
		return intake.RetryOfHeldParent(w.parent.Key, w.from, w.held.holding())
	}
	return intake.RetryOfHeldParentUntilTreeRuns(w.parent.Key, w.from, w.parent.Tree, w.lingers)
}

func (w heldParentWait) reason() string {
	if w.held.code != "" {
		return intake.HeldParentWaitsForChildren(w.parent.Key, w.from, w.held.holding())
	}
	return intake.HeldParentWaitsForTree(w.parent.Key, w.from, w.parent.Tree, w.lingers)
}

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
	scopes, err := e.scopes(ctx, tx, parent)
	if err != nil {
		return false, err
	}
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

func (e *Engine) releaseHeld(ctx context.Context, tx pgx.Tx, s TaskScope, marks startMarks, agentWait int64, agentWaitSince time.Time) error {
	parent, w := s.issue, s.walk
	into := w.afterSteps()
	steps := w.steps()
	if place, _ := w.PlaceOf(into); len(steps) == 0 || w.Place != place {
		return fmt.Errorf("start the held retro of %s: task %s stands at %+v of the line %v, not at its %s", parent.Key, w.Task, w.Place, w.Line, into)
	}
	rows, err := e.store.Phases(ctx, tx, parent.Key)
	if err != nil {
		return err
	}
	last, _ := record.StepRowOf(rows, claim.Role(w.Steps[len(steps)-1].Role), w.Task, len(steps))
	var reports []record.PhaseRow
	first := plan.JoinStart(len(steps), func(at int) bool { return w.Steps[at-1].Together })
	if first < len(steps) {
		reports = make([]record.PhaseRow, len(steps)-first+1)
		for place := first; place < len(steps); place++ {
			reports[place-first], _ = record.StepRowOf(rows, claim.Role(w.Steps[place-1].Role), w.Task, place)
		}
		reports[len(reports)-1] = last
	}
	pull, err := e.startPull(ctx, tx, s, taskPull{})
	if err != nil {
		return err
	}
	pr := pull.row
	status := PhaseStatus(into)
	if err := e.status(ctx, tx, parent, status, ""); err != nil {
		return err
	}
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
	if err := e.store.MarkIssueMoved(ctx, tx, parent.Key, e.now()); err != nil {
		return err
	}
	started := "its retro starts"
	if w.RetroBesideMerge {
		started = "its merge and its retro start"
	}
	e.logOnCommit(ctx, "workflow: nothing holds a parent held before its retro any longer, and "+started, "issue", parent.Key, "tree", parent.Tree,
		"task", w.Task, "act", "children_done", "from", phase.Held, "to", into, "status", parent.Status)
	return e.startMove(ctx, tx, s, pr, moveStart{into: into, role: w.endingRole(into), pull: pull, owedEffect: marks.owedEffect,
		obligation: marks.obligation, obligationGeneration: marks.obligationGeneration,
		start: record.WaitedStart{StartReport: moveReport(parent, last, reports, priorReportsOf(s.walk)), StepWaitFrom: phase.Held, AgentWaitEffect: agentWait,
			AgentWaitSince: agentWaitSince},
		skipsPullRequestCheck: !w.RetroBesideMerge})
}
