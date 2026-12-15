package workflow

import "github.com/sjawhar/legion/daemon/internal/core"

// headFailed applies hf, a check of CI or the merge that failed at the head of task hf.Task (design
// row 1 of INFRA-3570). It changes nothing where that task is none of the state's, the tree lingers,
// hf.Head is empty or is not the head of the task's own pull request (PullHead: the failure is
// stale), or the task neither runs nor waits passed at a step of its line. Otherwise the task's owed
// starts are withdrawn as entry superseded, and:
//   - A task that implements goes back as a failed step that names no step does (returnPlace): to
//     its first implementation step, or its own place where none stands before it. It runs there,
//     its Pass raised, a review round counted, its passed head cleared and no wait, and the place is
//     entered moved back with headFailedWords as the reason.
//   - A task that implements nothing, where every task it reads (implementationInputs) is on main
//     (onMain), records one defect (headFailedDefectWords) and is cancelled with that defect as the
//     reason: cancel_task, which R16's cancellation carries out in the runner. It ends with no merge
//     and no pass, its wait, passed head and join cleared, and owes no start.
//   - Otherwise the task waits, passed, with no wait and its join cleared, so the settle joins it
//     again once its inputs passed and reruns it from its first attesting step (rejoinAttester); and
//     each input that may go back returns, counted (returnInputs), its owed start carrying the
//     failure. An input on main stays where it is.
//
// In each of the three the run the task had open at its step ends failed: returning to the place a
// task that implements returns to, else nowhere. That run is read from the state before the step
// writes anything, so where the task returns to its own place, the new run of that place's entry is
// not the one ended.
func headFailed(s State, at core.Time, hf HeadFailed) (State, []Effect) {
	ti, found := taskIndex(s.Tasks, hf.Task)
	if !found {
		return s, nil
	}
	t := s.Tasks[ti]
	if _, ok := stepAt(t, t.At); s.Lingers || hf.Head == "" || hf.Head != t.PullHead ||
		!(t.State == TaskRunning || t.State == TaskPassed) || !ok {
		return s, nil
	}
	why := headFailedWords(s.Issue, t.ID, hf.Head, hf.Kind)
	ended, open := openRunEnd(s, t)
	st := &stepping{s: s, at: at}
	st.mootOwed(func(o Owed) bool { return o.Task == t.ID }, core.EntrySuperseded)
	st.forgetRunningAgent(t.ID)
	if implements(t) {
		target, _ := returnPlace(t, 0)
		returned := t
		returned.At, returned.State, returned.Wait, returned.Pass, returned.PassedHead = target, TaskRunning, "", t.Pass+1, ""
		returned, tells := countRound(st.s, returned, ownPull(t), t.At)
		st.s.Tasks = putTask(st.s.Tasks, ti, returned)
		st.enter(returned, true, Handoff{}, why, Notice{})
		for _, e := range tells {
			st.emit(e)
		}
		st.endFailedRun(ended, open, target)
		return st.s, st.effects
	}
	inputs := implementationInputs(s.Tasks, t)
	if allOnMain(s.Tasks, inputs) {
		defect := Defect{Task: t.ID, Place: t.At, Why: headFailedDefectWords(s.Issue, t.ID, hf.Head, hf.Kind)}
		st.emit(Effect{Kind: EffectRecordDefect, Defect: defect})
		cancelled := t
		cancelled.State, cancelled.Wait, cancelled.PassedHead, cancelled.JoinedHead, cancelled.JoinedInputs = TaskCancelled, "", "", "", nil
		st.s.Tasks = putTask(st.s.Tasks, ti, cancelled)
		st.emit(Effect{Kind: EffectCancelTask, Defect: defect})
		st.endFailedRun(ended, open, 0)
		return st.s, st.effects
	}
	waiting := t
	waiting.State, waiting.Wait, waiting.JoinedHead, waiting.JoinedInputs = TaskPassed, "", "", nil
	st.s.Tasks = putTask(st.s.Tasks, ti, waiting)
	st.returnInputs(inputs, FailedInput{Task: t.ID, Place: t.At}, true, Handoff{}, why)
	st.endFailedRun(ended, open, 0)
	return st.s, st.effects
}

// allOnMain says whether each task of ids is on main (onMain); true where ids is empty.
func allOnMain(tasks []Task, ids []string) bool {
	for _, id := range ids {
		if input, _ := taskOf(tasks, id); !onMain(input) {
			return false
		}
	}
	return true
}

// openRunEnd is the end_step of the run of the step t stands at in s, failed, and whether one is
// open: t runs that step with no wait, and a run of its role there exists (its entry's run, its Claim
// and Entry). The caller reads it before the step writes anything.
func openRunEnd(s State, t Task) (StepRecord, bool) {
	if t.State != TaskRunning || t.Wait != "" {
		return StepRecord{}, false
	}
	step, ok := stepAt(t, t.At)
	if !ok {
		return StepRecord{}, false
	}
	run, ran := entryRun(s.Runs, t.ID, t.At, step.Role)
	if !ran {
		return StepRecord{}, false
	}
	return StepRecord{Task: t.ID, Place: t.At, Role: step.Role, Claim: run.Claim, Entry: run.Entry, Result: ResultFailed}, true
}

// endFailedRun ends ended, the run openRunEnd read before the step wrote anything, failed and
// returning to returnedTo, where one was open.
func (st *stepping) endFailedRun(ended StepRecord, open bool, returnedTo int64) {
	if !open {
		return
	}
	ended.ReturnedTo = returnedTo
	st.emit(Effect{Kind: EffectEndStep, Step: ended})
}
