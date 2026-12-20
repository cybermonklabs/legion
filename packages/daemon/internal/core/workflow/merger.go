package workflow

import (
	"cmp"
	"fmt"
)

// MergerReceipt is the receipt of a merger's completion taken in verifying while its issue owed it:
// the Claim that sent it at Commit, the Generation it was of, and the Entry of the merger's run it
// was recorded on.
type MergerReceipt struct {
	Claim      string
	Commit     string
	Generation int64
	Entry      int64
}

// mergerCompleted keeps the receipt of r, the merger's completion taken in verifying on entry, the
// merger's run. The receipt outlasts what a repeat of r could otherwise be judged on: the claim's
// task, which the claim drops once its issue left merging, and the merger's row, which the next
// change clears. The close is judged again, since a next change waits for this completion.
func (st *stepping) mergerCompleted(r Report, entry Run) {
	receipt := MergerReceipt{Claim: r.Claim, Commit: r.Commit, Generation: st.s.Generation, Entry: entry.Entry}
	st.s.Receipts = put(st.s.Receipts, receipt, func(x, y MergerReceipt) int {
		return cmp.Or(cmp.Compare(x.Claim, y.Claim), cmp.Compare(x.Commit, y.Commit), cmp.Compare(x.Generation, y.Generation), cmp.Compare(x.Entry, y.Entry))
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
// newest receipt says was taken in this generation while its task still waits in verifying.
func recoversByReceipt(s State, r Report) bool {
	ti, found := taskIndex(s.Tasks, r.Task)
	g := newestReceipt(s.Receipts, r.Claim, r.Commit).Generation
	return r.Serving == 0 && r.Role == Merger && found && standing(s.Tasks[ti]) == Verifying && g != 0 && g == s.Generation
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

func mergeNoPullRequestWords(issue, task string) string {
	work := issue
	if task != "" {
		work = fmt.Sprintf("task %s of %s", task, issue)
	}
	return fmt.Sprintf("the record holds no pull request of %s, so this completion of its merge has no merge to report: open the pull request of that work from its task's branch and complete the merge again, or, where that branch holds nothing main lacks, tell the architect; nothing was recorded", work)
}

func mergerNewPullWords(issue, task string, pr PullRequest) string {
	return fmt.Sprintf("task %s of %s has a new pull request of its own, %s#%d at %s: merge that one, not the pull request your task named",
		task, issue, pr.Repo, pr.Number, pr.Head)
}
