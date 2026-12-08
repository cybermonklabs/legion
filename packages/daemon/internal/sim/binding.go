package sim

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// This file holds the binding of an issue's slot to the approving review of its head, which the
// daemon's own rule keeps a slot in accepting, retro and merging by (record.SlotRule's
// BindsPastReview), and the hold of a parent before its merge and its retro for the children
// beneath it.
//
// The daemon writes the binding at the approving review that ends reviewing (workflow's
// oweSlot), and owes the slot again at the release of a parent held before its retro (workflow's
// StartHeldRetro). It ends the binding where it takes the merge (closeMerged, enterVerifying):
// at the merge where the issue stands in merging, and at the move into merging where the merge
// came before it (startMove). It ends it too at a leave (linger.go), at a pull request of another
// number for the issue (putPullRequest), at a plan version that changes or removes the bound task
// or a stop of that task (plan_given.go, plan_stop.go), and at a new generation (record's
// clearGeneration). A push and a dismissed review end nothing. The run reads each of those a
// recorded window shows: the review a segment ends in approval, the merge of the issue's pull
// request in the run's queue where the issue stands in merging, and the start of its merging
// where that merge came earlier (run.endBindingAtMerge), the merging a segment ends in the merge
// where no stay of its stage is still in its queue or still to enter it, the issue's leave, the
// opening of each of its pull requests, and the entry of a new generation, which only a leave
// comes before.
// A window records no plan version and no stop of a task, so the run ends no binding for either
// (assumption 33).

// binds says whether the run's rule binds a slot past the review.
func (r *run) binds() bool { return r.shaped && r.rule.bindsPastReview }

// bindAt writes or ends the binding of the issue's slot at the end of the piece ended: an
// approval of the head writes it and owes the slot to the next pass, and a merging that ends in
// the merge ends it where no stay of the stage is still in its queue or still to enter it. Where
// one still is, the merge of that stay ends it (run.endBindingAtMerge), or the issue's leave: the
// daemon moves the issue out of merging only at the merge, and under a rule that runs the retro
// beside the merge, the merging ends before the merge its pull request waits for in the queue.
func (r *run) bindAt(iss *issueRun, ended piece) {
	switch {
	case !r.binds():
	case ended.merged:
		if iss.inQueue == 0 && !iss.current().entering() {
			r.unbind(iss)
		}
	case ended.approved:
		if !iss.bound {
			r.bound = append(r.bound, iss)
		}
		iss.bound, iss.owed = true, true
	}
}

// unbind ends the binding of the issue's slot, with what it owed and an earlier merge whose take
// it waited for.
func (r *run) unbind(iss *issueRun) {
	iss.bound, iss.owed, iss.retroHeld, iss.mergedEarly = false, false, false, false
}

// endBindingAtMerge reads the merge of a pull request of the issue in the run's queue
// (run.release): it ends the binding of the issue's slot where the issue stands in merging
// (standsInMerging), the retro that runs beside the merge included, as the daemon takes a merge
// only there (workflow's merged, awaitsMerge, closeMerged). A merge that comes before the issue
// reaches merging ends none: the daemon records it, tells the architect and keeps the binding,
// and its move into merging takes that merge (startMove, closeMerged), so the binding ends where
// the issue starts its merging (endBindingAtMerging).
func (r *run) endBindingAtMerge(iss *issueRun) {
	switch {
	case !iss.bound:
	case iss.standsInMerging():
		r.unbind(iss)
		r.touch(iss)
	default:
		iss.mergedEarly = true
	}
}

// endBindingAtMerging ends, as the issue starts a piece of the phase in, the binding of an issue
// whose pull request merged before it reached merging (endBindingAtMerge), where that piece is
// its move into merging.
func (r *run) endBindingAtMerging(iss *issueRun, in phase.Phase) {
	if iss.mergedEarly && in == phase.Merging {
		r.unbind(iss)
	}
}

// accountBindings accounts, before the rule decides, for each binding that owes its issue a
// slot, as the daemon's pass does after its releases and before it promotes (admit's
// restoreOwedSlots): the issue takes a slot outside the cap, counted against it, where it holds
// none and keeps one where it stands, and the debt is cleared whether it does or not. A parent
// held before its retro owes the slot again at the pass that finds its hold over.
func (r *run) accountBindings() {
	kept := r.bound[:0]
	for _, iss := range r.bound {
		if !iss.bound {
			continue
		}
		kept = append(kept, iss)
		_, held := r.retroHold(iss)
		if iss.retroHeld && !held {
			iss.owed = true
		}
		iss.retroHeld = held
		if !iss.owed {
			continue
		}
		iss.owed = false
		if iss.slot || iss.out || iss.current() == nil || r.treeStopped(r.treeOf(iss)) ||
			!r.rule.keepsSlotAt(IssueState{Phase: iss.standsAt(), Bound: true, HeldForChildren: held}) {
			continue
		}
		if iss.running && iss.forWait {
			r.recordReturn(iss)
		}
		r.takeSlot(iss)
	}
	r.bound = kept
}

// retroHold is when the children of a parent began to hold it before its merge and its retro,
// and whether they hold it at the run's moment, under a rule whose open children hold an
// issue's acceptance: it has ended the last step of its work and not started the merge or the
// retro that follows, and a child that stood open under it when that step ended stands open
// still (run.openChildSince). The daemon holds such a parent at the pass of its last step, from
// merging, before its merge and its retro, which its release starts together (#6689: workflow's
// holdBeforeRetro and StartHeldRetro), and its slot with it (record.SlotRule.KeepsSlotAt,
// record.HeldForChildren); a child filed after that pass holds nothing of a merge already under
// way. The window records no root resting on a parent's approval, the other issue that holds
// it so, and the run reads the hold from the open children alone (assumption 33). Under a rule
// whose open children hold no acceptance, as under each recorded release, nothing holds the
// work past the last step.
func (r *run) retroHold(iss *issueRun) (time.Time, bool) {
	if !r.shaped || !r.rule.openChildHoldsAcceptance || iss.running || iss.piece == 0 {
		return time.Time{}, false
	}
	stage := iss.current()
	if stage == nil || iss.piece >= len(stage.pieces) {
		return time.Time{}, false
	}
	if !pastLastStep(stage.pieces[iss.piece].phase) || pastLastStep(stage.pieces[iss.piece-1].phase) {
		return time.Time{}, false
	}
	if _, open := r.openChildSince(iss, iss.ended); !open {
		return time.Time{}, false
	}
	return iss.ended, true
}

// pastLastStep says whether at is the merge or the retro that follow the last step of a task.
func pastLastStep(at phase.Phase) bool { return at == phase.Merging || at == phase.Retro }

// readOpenings reads the opening of each pull request of an issue the run runs work of as a fact
// of that issue's work, which a rule that moves the work moves with it: it tells the pull requests
// a conflict loop's own work opened on the moments the loop's stays and its bounds stand at
// (dropLoopFacts), and under a rule that binds a slot past the review, a pull request opened
// after the approval is one of another number than the one the approval bound, which ends the
// binding (workflow's putPullRequest). One opened before the window's start is the record's past
// (bindEntered), and one opened before the stage's work began belongs to no work of the run.
func (r *run) readOpenings() {
	for _, name := range r.repos {
		pulls := r.w.Repositories[name].PullRequests
		for at := range pulls {
			pull := &pulls[at]
			iss := r.issues[pull.Issue]
			if pull.OtherProject || iss == nil || len(iss.stages) == 0 || pull.Created.Before(r.w.From) {
				continue
			}
			if stage := markStage(iss, pull.Created); !pull.Created.Before(stage.recBase) {
				stage.marks = append(stage.marks, mark{rec: pull.Created, pull: pull})
			}
		}
	}
}

// bindEntered gives an issue the run enters at the window's start in a stretch of work the
// binding the record shows standing there: the last approval among the pieces it ran before the
// start, with no merge after it and no pull request of the issue opened between it and the start.
func (r *run) bindEntered(iss *issueRun, ran []piece) {
	if !r.binds() {
		return
	}
	var approved time.Time
	for _, each := range ran {
		switch {
		case each.merged:
			approved = time.Time{}
		case each.approved:
			approved = each.recEnd
		}
	}
	if approved.IsZero() {
		return
	}
	for _, name := range r.repos {
		for _, pull := range r.w.Repositories[name].PullRequests {
			if pull.Issue == iss.key && pull.Created.After(approved) && pull.Created.Before(r.now) {
				return
			}
		}
	}
	iss.bound = true
	r.bound = append(r.bound, iss)
}
