package workflow

import (
	"cmp"
	"slices"
)

// signOffPlace says whether mark belongs to this task's acceptance place. The place can hold
// only one mark; its generation determines credit, not which place holds it (enterMerge).
func signOffPlace(mark SignOffMark, task string, place int64) bool {
	return mark.Task == task && mark.Place == place
}

// keepSignOff puts the owner's proved mark at t's acceptance into State.SignOffs before the
// sign-off pass moves t. A mark of this generation keeps its first SignedAt, even when an explicit
// sign-off replaces an unproved mark. A new generation uses the current event's moment.
func (st *stepping) keepSignOff(t Task) {
	mark := SignOffMark{Task: t.ID, Place: t.At, Generation: st.s.Generation, SignedAt: st.at}
	i, found := slices.BinarySearchFunc(st.s.SignOffs, mark, func(a, b SignOffMark) int {
		return cmp.Or(cmp.Compare(a.Task, b.Task), cmp.Compare(a.Place, b.Place))
	})
	if !found {
		st.s.SignOffs = slices.Insert(slices.Clone(st.s.SignOffs), i, mark)
		return
	}
	if was := st.s.SignOffs[i]; was.Generation == mark.Generation {
		mark.SignedAt = was.SignedAt
		if was == mark {
			return
		}
	}
	st.s.SignOffs = slices.Clone(st.s.SignOffs)
	st.s.SignOffs[i] = mark
}

// dropSignOff removes and returns the mark of task and place from State.SignOffs, even if it
// belongs to an earlier generation, or returns the zero mark where none is held. It emits nothing.
func (st *stepping) dropSignOff(task string, place int64) SignOffMark {
	i := slices.IndexFunc(st.s.SignOffs, func(m SignOffMark) bool { return signOffPlace(m, task, place) })
	if i < 0 {
		return SignOffMark{}
	}
	mark := st.s.SignOffs[i]
	st.s.SignOffs = slices.Delete(slices.Clone(st.s.SignOffs), i, i+1)
	if len(st.s.SignOffs) == 0 {
		st.s.SignOffs = nil
	}
	return mark
}

// clearAcceptance drops the acceptance's mark and clears the completion of every matching row
// in State.Rows, the synthetic view of that mark. It returns the removed mark without emitting
// credit, so a fresh visit to acceptance can clear an old sign-off without spending it on a start.
func (st *stepping) clearAcceptance(task string, place int64, role string) SignOffMark {
	mark := st.dropSignOff(task, place)
	cloned := false
	for i, row := range st.s.Rows {
		if row.Task == task && row.Place == place && row.Role == role && row.Completed != 0 {
			if !cloned {
				st.s.Rows, cloned = slices.Clone(st.s.Rows), true
			}
			st.s.Rows[i].Completed = 0
		}
	}
	return mark
}

// SelectMergeEntry reads task from State.Tasks and applies enterMerge to a move the engine has
// already written. startsMerger says the outcome owes a merger start, even if the agent is busy.
// It returns the changed state and the two decisions without emitting effects. The caller saves
// the exact removed mark before the start and writes the selected retro after it, in the same
// transaction.
func SelectMergeEntry(s State, task string, startsMerger bool) (State, SignOffCredit, RetroBesideMerge) {
	ti, ok := taskIndex(s.Tasks, task)
	if !ok {
		return s, SignOffCredit{}, RetroBesideMerge{}
	}
	st := stepping{s: s}
	t := s.Tasks[ti]
	credit, retro := st.enterMerge(&t, startsMerger)
	st.keepEntryRetro(t, retro)
	return st.s, credit, retro
}

// enterMerge reads t.At and t.Line to find the merge entered and the task's acceptance, if any: the
// last acceptance before the merge, the one whose sign-off releases it where a line names more than
// one. It removes that acceptance's mark and synthetic completion. Only an entry that owes a merger
// start gets credit, and only from a mark of State.Generation: priority if proved, otherwise the
// unproved reason. It reserves the retro on t when the line has no serial retro and t.RetroOpened
// is false. It emits nothing itself, so the caller can put that retro after the start and before
// any take of a merge already made.
func (st *stepping) enterMerge(t *Task, startsMerger bool) (SignOffCredit, RetroBesideMerge) {
	step, ok := stepAt(*t, t.At)
	if !ok || step.Phase != Merging {
		return SignOffCredit{}, RetroBesideMerge{}
	}
	var credit SignOffCredit
	for i := t.At - 2; i >= 0; i-- {
		if t.Line[i].Phase != Accepting {
			continue
		}
		mark := st.clearAcceptance(t.ID, i+1, t.Line[i].Role)
		if startsMerger && mark.Place != 0 && mark.Generation == st.s.Generation {
			credit = SignOffCredit{Proved: mark.Unproved == "", Unproved: mark.Unproved}
		}
		break
	}
	if t.RetroOpened || slices.ContainsFunc(t.Line, func(s LineStep) bool { return s.Phase == Retro }) {
		return credit, RetroBesideMerge{}
	}
	t.RetroOpened = true
	return credit, RetroBesideMerge{Task: t.ID, Place: t.At, Generation: st.s.Generation}
}

// creditMergeStart consumes the acceptance's mark for a merge that owes a worker (enterMerge).
// It emits any credit immediately before the caller emits owe_task or await_agent, and returns
// the selected retro for the caller to emit after those effects.
func (st *stepping) creditMergeStart(t *Task) RetroBesideMerge {
	credit, retro := st.enterMerge(t, true)
	if credit != (SignOffCredit{}) {
		st.emit(Effect{Kind: EffectSignOffCredit, Step: StepRecord{Task: t.ID, Place: t.At}, Credit: credit})
	}
	return retro
}

// keepEntryRetro saves t's RetroOpened reservation in State.Tasks where writing the entry does not
// otherwise replace the task. No selected retro means the task is unchanged.
func (st *stepping) keepEntryRetro(t Task, retro RetroBesideMerge) {
	if retro.Place != 0 {
		ti, _ := taskIndex(st.s.Tasks, t.ID)
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
	}
}

// openEntryRetro emits the reserved retro beside the merge, if one was selected. The caller puts
// it after the start or busy wait and the notice of the step ended, but before tell_close_holds
// or take_merge. Waking a saved start does not select or emit a retro.
func (st *stepping) openEntryRetro(retro RetroBesideMerge) {
	if retro.Place != 0 {
		st.emit(Effect{Kind: EffectRetroBesideMerge, Retro: retro, Step: StepRecord{Task: retro.Task, Place: retro.Place}})
	}
}
