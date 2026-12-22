package workflow

import (
	"cmp"
	"fmt"
	"slices"
)

// MergerReceipt is the receipt of a merger's completion taken while its task owed it (MergerDebt):
// the Claim that sent it at Commit, the Generation it was of, the Entry of the merger's run it was
// recorded on, and the Task whose merge it completed ("" for a receipt a release before kept).
type MergerReceipt struct {
	Claim      string
	Commit     string
	Generation int64
	Entry      int64
	Task       string
}

// MergerDebt is the completion a task's merge owes its merger: the take of Task's merge found a run
// of its merger given at Entry (takeMerge), and that run's completion has not landed. Each task that
// merges owes its own, so the completion of one merge clears no other's.
type MergerDebt struct {
	Task  string
	Entry int64
}

// owesMerger says whether task's merge still owes its merger's completion.
func owesMerger(s State, task string) bool {
	return slices.ContainsFunc(s.MergerOwed, func(d MergerDebt) bool { return d.Task == task })
}

// oweMerger keeps the debt of task's merge to its merger's run at entry, one per task.
func (st *stepping) oweMerger(task string, entry int64) {
	st.s.MergerOwed = put(st.s.MergerOwed, MergerDebt{Task: task, Entry: entry},
		func(x, y MergerDebt) int { return cmp.Compare(x.Task, y.Task) })
}

// lateMergerCompletion says whether r, a report of t judged not current, is the merger's
// completion of the run t's merge still owes (MergerDebt, at entry's Entry): the one completion a
// tree that lingers after the close of its last merge answers as already recorded, since that close
// waits for no merger (R22). A completion of any other entry, or of a task that owes none, is not.
func lateMergerCompletion(s State, t Task, r Report, entry Run, current bool) bool {
	return !current && r.Role == Merger && slices.Contains(s.MergerOwed, MergerDebt{Task: t.ID, Entry: entry.Entry})
}

// mergerCompleted keeps the receipt of r, the merger's completion of t's merge taken on entry, the
// merger's run, and clears t's debt alone. The receipt outlasts what a repeat of r could otherwise be
// judged on: the claim's task, which the claim drops once its task left merging, and the merger's
// row, which the next change clears. The close is judged again, since a next change waits for this
// completion.
func (st *stepping) mergerCompleted(t Task, r Report, entry Run) {
	st.s.MergerOwed = slices.DeleteFunc(slices.Clone(st.s.MergerOwed), func(d MergerDebt) bool { return d.Task == t.ID })
	if len(st.s.MergerOwed) == 0 {
		st.s.MergerOwed = nil
	}
	receipt := MergerReceipt{Claim: r.Claim, Commit: r.Commit, Generation: st.s.Generation, Entry: entry.Entry, Task: t.ID}
	st.s.Receipts = put(st.s.Receipts, receipt, func(x, y MergerReceipt) int {
		return cmp.Or(cmp.Compare(x.Claim, y.Claim), cmp.Compare(x.Commit, y.Commit), cmp.Compare(x.Generation, y.Generation),
			cmp.Compare(x.Entry, y.Entry), cmp.Compare(x.Task, y.Task))
	})
	st.emit(Effect{Kind: EffectJudgeClose})
}

// servesNoRun answers r, of task t, from a claim that serves no run. A merger's completion is sent
// again once its task has left merging, and its claim drops the task of a phase its issue left, so
// the repeat serves no run: its newest receipt alone says whether the completion was taken.
func (st *stepping) servesNoRun(t Task, r Report) (State, []Effect) {
	if recoversByReceipt(st.s, r) {
		return st.refuse(409, "HANDOFF_ALREADY_RECORDED", alreadyRecordedWords(st.s.Issue, st.s.Generation))
	}
	if g := newestReceipt(st.s.Receipts, r.Claim, r.Commit).Generation; r.Role == Merger && g != 0 && g < st.s.Generation {
		return st.refuse(409, "HANDOFF_NO_RUN", recordedEarlierWords(st.s.Issue, g, st.s.Generation))
	}
	return st.refuse(409, "HANDOFF_NO_RUN", noRunWords(st.s.Issue, st.s.Generation, standing(t), r.ClaimHolds))
}

// recoversByReceipt says whether r, a merger's report that serves no run, repeats the completion its
// newest receipt says was taken in this generation while the task whose merge it completed still
// stands at its taken merge: in verifying, or done while another task of the issue is not done (it
// still works, or the issue verifies over another merge). The receipt names that task; one a
// release before kept names none, and r's task stands in for it.
func recoversByReceipt(s State, r Report) bool {
	receipt := newestReceipt(s.Receipts, r.Claim, r.Commit)
	task := receipt.Task
	if task == "" {
		task = r.Task
	}
	ti, found := taskIndex(s.Tasks, task)
	if r.Serving != 0 || r.Role != Merger || !found || receipt.Generation == 0 || receipt.Generation != s.Generation {
		return false
	}
	switch standing(s.Tasks[ti]) {
	case Verifying:
		return true
	case Done:
		return slices.ContainsFunc(s.Tasks, func(u Task) bool { return u.State != TaskDone })
	}
	return false
}

// newestReceipt is the receipt of claim's completion at commit of the highest generation, then the
// highest entry; the zero receipt where none is kept.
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
