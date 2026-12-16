package workflow

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// headFailed applies hf, a check of CI or the merge that failed at the head of task hf.Task (design
// row 1 of INFRA-3570). It changes nothing where that task is none of the state's, the tree lingers,
// hf.Head is empty or is not the head of the task's own pull request (PullHead: the failure is
// stale), or the task neither runs nor waits passed at a step of its line. At the head of the task's
// last return (LastReturn) it makes no second return (repeatHeadFailed). Otherwise the task's owed
// starts are withdrawn as entry superseded, and:
//   - A task that implements goes back as a failed step that names no step does (returnPlace): to
//     its first implementation step, or its own place where none stands before it. It runs there,
//     its Pass raised, a review round counted, its passed head cleared and no wait, its last return
//     hf's head and failing checks, and the place is entered moved back with headFailedWords as the
//     reason.
//   - A task that implements nothing, where every task it reads (implementationInputs) is on main
//     (onMain), records one defect (headFailedDefectWords, once: recordDefect) and is cancelled with
//     that defect as the reason: cancel_task, which R16's cancellation carries out in the runner. It
//     ends with no merge and no pass, its wait, passed head and join cleared, and owes no start.
//   - Otherwise the task waits, passed, with no wait, its join cleared and its last return hf's head
//     and failing checks, so the settle joins it again once its inputs passed and reruns it from its
//     first attesting step (rejoinAttester); and each input that may go back returns, counted
//     (returnInputs), its owed start carrying the failure. An input on main stays where it is.
//
// In each of the three every open run of the task ends failed (endOpenRuns): the run at the task's
// place returning to the place a task that implements returns to, every other nowhere.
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
	if t.LastReturn.Head == hf.Head {
		return repeatHeadFailed(s, at, ti, t, hf)
	}
	why := headFailedWords(s.Issue, t.ID, hf)
	returned := HeadReturn{Head: hf.Head, Failing: hf.Failing}
	st := &stepping{s: s, at: at}
	st.mootOwed(func(o Owed) bool { return o.Task == t.ID }, core.EntrySuperseded)
	st.forgetRunningAgent(t.ID)
	if implements(t) {
		target, _ := returnPlace(t, 0)
		again := target == t.At
		back := t
		back.At, back.State, back.Wait, back.Pass, back.PassedHead, back.LastReturn = target, TaskRunning, "", t.Pass+1, "", returned
		if again {
			back.Reruns++
		} else {
			back.Reruns = 0
		}
		back, tells := countRound(st.s, back, ownPull(t), t.At)
		st.s.Tasks = putTask(st.s.Tasks, ti, back)
		owed := len(st.effects)
		st.enter(back, true, Handoff{}, why, Notice{})
		fresh, rerunTold := rerunTells(st.s, back, again)
		if fresh {
			st.freshStart(owed, t.ID)
		}
		for _, e := range tells {
			st.emit(e)
		}
		for _, e := range rerunTold {
			st.emit(e)
		}
		st.endOpenRuns(t.ID, t.At, target)
		return st.s, st.effects
	}
	inputs := implementationInputs(s.Tasks, t)
	if allOnMain(s.Tasks, inputs) {
		defect := Defect{Task: t.ID, Place: t.At, Why: headFailedDefectWords(s.Issue, t.ID, hf)}
		st.recordDefect(defect)
		cancelled := t
		cancelled.State, cancelled.Wait, cancelled.PassedHead, cancelled.JoinedHead, cancelled.JoinedInputs = TaskCancelled, "", "", "", nil
		st.s.Tasks = putTask(st.s.Tasks, ti, cancelled)
		st.emit(Effect{Kind: EffectCancelTask, Defect: defect})
		st.endOpenRuns(t.ID, t.At, 0)
		return st.s, st.effects
	}
	waiting := t
	waiting.State, waiting.Wait, waiting.JoinedHead, waiting.JoinedInputs, waiting.LastReturn = TaskPassed, "", "", nil, returned
	st.s.Tasks = putTask(st.s.Tasks, ti, waiting)
	st.returnInputs(inputs, FailedInput{Task: t.ID, Place: t.At}, true, Handoff{}, why)
	st.endOpenRuns(t.ID, t.At, 0)
	return st.s, st.effects
}

// repeatHeadFailed applies hf at the head of t's last return, t at index ti (LEGION, 00:01Z): no
// second return, so no move, no round, no run again, no moot and no run ended. The checks hf names
// that the last return does not hold (newly) join t.LastReturn.Failing, the union in order; where
// none is new, nothing changes. The newly failing checks still reach the work: t where it
// implements, else each of its implementation inputs that runs. Where a start of that work is not
// yet delivered (undelivered), the runner delivers it naming t.LastReturn.Failing, since a start the
// carrier queued stays queued; otherwise the claim of the step it stands at is told the newly failing
// checks (headFailedMoreWords), and the fix under way is not restarted.
func repeatHeadFailed(s State, at core.Time, ti int, t Task, hf HeadFailed) (State, []Effect) {
	var newly []string
	for _, check := range hf.Failing {
		if !slices.Contains(t.LastReturn.Failing, check) {
			newly = append(newly, check)
		}
	}
	if len(newly) == 0 {
		return s, nil
	}
	t.LastReturn.Failing = append(slices.Clone(t.LastReturn.Failing), newly...)
	st := &stepping{s: s, at: at}
	st.s.Tasks = putTask(s.Tasks, ti, t)
	work := []string{t.ID}
	if !implements(t) {
		work = slices.DeleteFunc(implementationInputs(s.Tasks, t), func(id string) bool {
			input, _ := taskOf(s.Tasks, id)
			return input.State != TaskRunning
		})
	}
	more := headFailedMoreWords(s.Issue, t.ID, hf.Head, newly)
	for _, id := range work {
		if undelivered(st.s, id) {
			continue
		}
		u, _ := taskOf(st.s.Tasks, id)
		step, _ := stepAt(u, u.At)
		st.emit(Effect{Kind: EffectTell, Tell: Tell{Claim: claimOf(st.s, u, u.At), Role: step.Role, Task: u.ID, Why: more}})
	}
	return st.s, st.effects
}

// undelivered says whether a start of task id is owed and not yet delivered: an owed task waits for
// its delivery, or an agent wait holds its start.
func undelivered(s State, id string) bool {
	return slices.ContainsFunc(s.Owed, func(o Owed) bool { return o.Task == id }) ||
		slices.ContainsFunc(s.AgentWaiters, func(w AgentWaiter) bool { return w.Task == id })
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

// endOpenRuns ends each open run of task id (OpenRuns), of any entry and generation, failed
// (LEGION, 22:33Z): returning to target where the run is at place, and to no step elsewhere. Each
// end_step names the run's Task, Place, Role, Claim, Entry and Generation, and those runs leave
// OpenRuns.
func (st *stepping) endOpenRuns(id string, place, target int64) {
	var kept []OpenRun
	for _, r := range st.s.OpenRuns {
		if r.Task != id {
			kept = append(kept, r)
			continue
		}
		var returnedTo int64
		if r.Place == place {
			returnedTo = target
		}
		st.emit(Effect{Kind: EffectEndStep, Step: StepRecord{Task: r.Task, Place: r.Place, Role: r.Role, Claim: r.Claim, Entry: r.Entry,
			Result: ResultFailed, ReturnedTo: returnedTo, Generation: r.Generation}})
	}
	if len(kept) != len(st.s.OpenRuns) {
		st.s.OpenRuns = kept
	}
}
