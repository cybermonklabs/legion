package workflow

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

type MergerReceipt struct {
	Claim      string
	Commit     string
	Generation int64
	Entry      int64
}

func sameMergerRun(s State, r Report, entry Run) bool {
	run, found := reportedRun(s, r)
	return found && run == entry
}

func owesMerger(s State, t Task, entry Run, row Row) bool {
	return isDone(t) && entry.Task == t.ID && entry.Place == t.At && entry.Role == Merger &&
		entry.Given && !entry.BeforeWait && row.Completed == 0 &&
		(onMainByOwnPullRequest(t) || t.State == TaskVerifying && s.MergerOwed)
}

func mergerOwed(s State) bool {
	for _, t := range s.Tasks {
		entry, found := entryRun(s.Runs, t.ID, t.At, Merger)
		if found && owesMerger(s, t, entry, rowAt(s.Rows, t.ID, t.At, Merger)) {
			return true
		}
	}
	return false
}

func agentHoldsStep(s State, task Task, step LineStep, identity agentIdentity) bool {
	if step.Phase != Merging {
		return agentRunning(s, task.ID, identity)
	}
	for _, t := range s.Tasks {
		if t.ID == task.ID || t.State != TaskRunning || t.Wait != "" || t.AgentHeldByChildren {
			continue
		}
		other, ok := stepAt(t, t.At)
		if !ok || other.Phase != Merging || !agentsMatch(identity, agentOfStep(other, claimOf(s, t, t.At))) {
			continue
		}
		entry, found := entryRun(s.Runs, t.ID, t.At, Merger)
		if found && !entry.Ended {
			return true
		}
	}
	return false
}

func allTasksSettledExcept(tasks []Task, except int) bool {
	for i, task := range tasks {
		if i != except && !inputDone(task) {
			return false
		}
	}
	return true
}

func (st *stepping) takeStandingMerge(t Task) {
	step, ok := stepAt(t, t.At)
	if !ok || step.Phase != Merging || t.State != TaskRunning && t.State != TaskStopped || !onMainByOwnPullRequest(t) {
		return
	}
	if st.s.OutOfWorkflow || holdsTaskMerge(st.s, t) || t.PullRepo == "" || t.PullNumber <= 0 {
		return
	}
	st.mootOwed(func(o Owed) bool { return o.Task == t.ID && o.Place == t.At && o.Role == step.Role }, core.RunEnd)
	st.takeMerge(t, step, claimOf(st.s, t, t.At), Notice{})
}

func (st *stepping) finishIssueAfterMerge() {
	if st.s.OwnState != "" || st.s.OutOfWorkflow || aTaskVerifies(st.s.Tasks) {
		return
	}
	mergers, candidate, waived := 0, -1, -1
	var waitsOnPassed bool
	for i, task := range st.s.Tasks {
		step, at := stepAt(task, task.At)
		if Merges(task) {
			mergers++
			if core.TaskDelivered(true, at && step.Phase == Merging && isDone(task)) {
				switch {
				case onMainByOwnPullRequest(task) && task.PullRepo != "" && task.PullNumber > 0:
					candidate = i
				case !onMainByOwnPullRequest(task) && task.UnchangedWork:
					waived = i
				}
				continue
			}
			if !isDone(task) || !onMain(task) {
				return
			}
			continue
		}
		if !inputDone(task) {
			if !st.s.Attests || !stepsPassed(task) {
				return
			}
			waitsOnPassed = true
		}
	}
	if candidate < 0 {
		candidate = waived
	}
	if candidate < 0 || mergers > 1 && waitsOnPassed {
		return
	}
	t := st.s.Tasks[candidate]
	if st.s.CloseHeld {
		if slices.ContainsFunc(st.effects, func(effect Effect) bool { return effect.Kind == EffectTellCloseHolds }) {
			return
		}
		st.emit(Effect{Kind: EffectTellCloseHolds, Merge: PullRequestKey{Repo: t.PullRepo, Number: t.PullNumber}})
		return
	}
	for i := len(st.effects) - 1; i >= 0; i-- {
		settled := &st.effects[i]
		if settled.Kind != EffectTakeMerge && settled.Kind != EffectFinishUnchanged {
			continue
		}
		at, ok := taskIndex(st.s.Tasks, settled.Step.Task)
		if !ok {
			continue
		}
		if settled.Kind == EffectFinishUnchanged {
			candidate, t = at, st.s.Tasks[at]
			break
		}
		taken := st.s.Tasks[at]
		taken.State = TaskVerifying
		st.s.Tasks = putTask(st.s.Tasks, at, taken)
		settled.MergeEarly = false
		return
	}
	t.State = TaskVerifying
	st.s.Tasks = putTask(st.s.Tasks, candidate, t)
	st.emit(Effect{Kind: EffectEnterVerifying, Step: StepRecord{Task: t.ID}})
}

func (st *stepping) mergerCompleted(r Report, entry Run) {
	receipt := MergerReceipt{Claim: r.Claim, Commit: r.Commit, Generation: st.s.Generation, Entry: entry.Entry}
	st.s.Receipts = put(st.s.Receipts, receipt, func(x, y MergerReceipt) int {
		return cmp.Or(cmp.Compare(x.Claim, y.Claim), cmp.Compare(x.Commit, y.Commit), cmp.Compare(x.Generation, y.Generation), cmp.Compare(x.Entry, y.Entry))
	})
	st.s.MergerOwed = mergerOwed(st.s)
}

func (st *stepping) servesNoRun(t Task, r Report) (State, []Effect) {
	if recoversByReceipt(st.s, r) {
		return st.refuse(409, "HANDOFF_ALREADY_RECORDED", alreadyRecordedWords(st.s.Issue, st.s.Generation))
	}
	if g := newestReceipt(st.s.Receipts, r.Claim, r.Commit).Generation; r.Role == Merger && g != 0 && g < st.s.Generation {
		return st.refuse(409, "HANDOFF_NO_RUN", recordedEarlierWords(st.s.Issue, g, st.s.Generation))
	}
	return st.refuse(409, "HANDOFF_NO_RUN", noRunWords(st.s.Issue, st.s.Generation, standing(t), r.ClaimHolds))
}

func recoversByReceipt(s State, r Report) bool {
	if r.Serving != 0 || r.Role != Merger {
		return false
	}
	receipt := newestReceipt(s.Receipts, r.Claim, r.Commit)
	if receipt.Generation == 0 || receipt.Generation != s.Generation {
		return false
	}
	if run, found := runAtEntry(s.Runs, Report{Role: Merger, Claim: r.Claim, Entry: receipt.Entry}); found {
		r.Task = run.Task
	}
	t, found := taskOf(s.Tasks, r.Task)
	if !found {
		return false
	}
	return t.State == TaskVerifying || t.State == TaskDone && onMainByOwnPullRequest(t) &&
		slices.ContainsFunc(s.Tasks, func(other Task) bool { return other.ID != t.ID && other.State != TaskDone })
}

func newestReceipt(receipts []MergerReceipt, claim, commit string) MergerReceipt {
	var newest MergerReceipt
	for _, receipt := range receipts {
		if receipt.Claim == claim && receipt.Commit == commit &&
			cmp.Or(cmp.Compare(receipt.Generation, newest.Generation), cmp.Compare(receipt.Entry, newest.Entry)) > 0 {
			newest = receipt
		}
	}
	return newest
}

func noRunWords(issue string, generation int64, p Phase, holds string) string {
	return fmt.Sprintf("this completion belongs to no run of %s: %s; nothing was recorded. Push nothing further, end this turn without completing and tell the architect; if the daemon queues this claim a generation-%d %s task (none may: this run's phase can be another claim's) and its work and handoff are already done, call the same handoff_complete in that task's turn, and never redo the work or write a second handoff",
		issue, holds, generation, p)
}

func recordedEarlierWords(issue string, recorded, current int64) string {
	return fmt.Sprintf("this completion belongs to no run of %s: the daemon already recorded it as the merger's completion of generation %d, and %s is now on generation %d; nothing was recorded. That completion stands: end this turn without completing, and do not send it again",
		issue, recorded, issue, current)
}

func alreadyRecordedWords(issue string, generation int64) string {
	return fmt.Sprintf("this completion of %s was already received: the daemon recorded it as the merger's completion of generation %d; this call changed nothing", issue, generation)
}
