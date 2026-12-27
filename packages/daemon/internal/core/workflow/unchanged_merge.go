package workflow

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func unchangedDelivers(s State, t Task, verdicts map[string]bool) bool {
	return t.UnchangedWork && !t.WorkOutstanding && !slices.ContainsFunc(t.Needs, func(id string) bool {
		need, found := taskOf(s.Tasks, id)
		return !found || !deliveredWork(s, need, verdicts)
	})
}

func deliveredWork(s State, t Task, verdicts map[string]bool) bool {
	if verdict, judged := verdicts[t.ID]; judged {
		return verdict
	}
	verdicts[t.ID] = false
	verdict := onMain(t) || slices.ContainsFunc(s.Tasks, func(other Task) bool { return slices.Contains(other.Needs, t.ID) && onMain(other) }) ||
		unchangedDelivers(s, t, verdicts)
	verdicts[t.ID] = verdict
	return verdict
}

func finishesUnchanged(s State, t Task) bool {
	step, ok := stepAt(t, t.At)
	return ok && step.Phase == Merging && !s.OutOfWorkflow && !onMainByOwnPullRequest(t) &&
		(t.State == TaskRunning || t.State == TaskStopped) && unchangedDelivers(s, t, map[string]bool{})
}

func (st *stepping) finishUnchangedMerges() {
	for _, t := range slices.Clone(st.s.Tasks) {
		if finishesUnchanged(st.s, t) {
			step, _ := stepAt(t, t.At)
			st.finishUnchanged(t, step, Notice{})
		}
	}
}

func (st *stepping) finishUnchanged(t Task, step LineStep, ended Notice) {
	st.mootOwed(func(o Owed) bool { return o.Task == t.ID && o.Place == t.At && o.Role == step.Role }, core.RunEnd)
	ti, _ := taskIndex(st.s.Tasks, t.ID)
	t.State, t.Wait = TaskDone, ""
	st.mootAgentTask(t.ID, core.RunEnd)
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.forgetRunningAgent(t.ID)
	st.s.MergerOwed = mergerOwed(st.s)
	st.tellEnded(ended)
	st.emit(Effect{Kind: EffectFinishUnchanged, Step: StepRecord{Task: t.ID, Place: t.At, Role: step.Role}})
	st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticePhaseFinished, Task: t.ID, Place: t.At,
		Role: step.Role, Phase: Merging, Summary: unchangedMergeWords(t.ID)}})
}

func unchangedMergeWords(task string) string {
	return "task " + task + " needs no merge: every run of its steps started and ended at the same commit, " +
		"it names no unmerged pull request, and every task it needs is delivered"
}
