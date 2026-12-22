package workflow

import (
	"cmp"
	"slices"
)

func signOffPlace(mark SignOffMark, task string, place int64) bool {
	return mark.Task == task && mark.Place == place
}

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

// clearAcceptance clears both views of the sign-off from the visit that ended.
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

// SelectMergeEntry makes the same sign-off and retro decision for a move the engine has already
// written. startsMerger is the entry outcome, including a start that will wait for its agent.
// The caller saves the removed mark and writes the selected retro in that move's transaction.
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

// enterMerge consumes the entering task's acceptance mark and reserves its retro, if any.
// Its caller emits the optional retro after the start effects, before carrying a take.
func (st *stepping) enterMerge(t *Task, startsMerger bool) (SignOffCredit, RetroBesideMerge) {
	step, ok := stepAt(*t, t.At)
	if !ok || step.Phase != Merging {
		return SignOffCredit{}, RetroBesideMerge{}
	}
	var credit SignOffCredit
	if i := slices.IndexFunc(t.Line, func(s LineStep) bool { return s.Phase == Accepting }); i >= 0 {
		mark := st.clearAcceptance(t.ID, int64(i)+1, t.Line[i].Role)
		if startsMerger && mark.Place != 0 && mark.Generation == st.s.Generation {
			credit = SignOffCredit{Proved: mark.Unproved == "", Unproved: mark.Unproved}
		}
	}
	if t.RetroOpened || slices.ContainsFunc(t.Line, func(s LineStep) bool { return s.Phase == Retro }) {
		return credit, RetroBesideMerge{}
	}
	t.RetroOpened = true
	return credit, RetroBesideMerge{Task: t.ID, Place: t.At, Generation: st.s.Generation}
}

func (st *stepping) creditMergeStart(t *Task) RetroBesideMerge {
	credit, retro := st.enterMerge(t, true)
	if credit != (SignOffCredit{}) {
		st.emit(Effect{Kind: EffectSignOffCredit, Step: StepRecord{Task: t.ID, Place: t.At}, Credit: credit})
	}
	return retro
}

// keepEntryRetro saves a reservation where no other part of the entry writes the task.
func (st *stepping) keepEntryRetro(t Task, retro RetroBesideMerge) {
	if retro.Place != 0 {
		ti, _ := taskIndex(st.s.Tasks, t.ID)
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
	}
}

func (st *stepping) openEntryRetro(retro RetroBesideMerge) {
	if retro.Place != 0 {
		st.emit(Effect{Kind: EffectRetroBesideMerge, Retro: retro, Step: StepRecord{Task: retro.Task, Place: retro.Place}})
	}
}
