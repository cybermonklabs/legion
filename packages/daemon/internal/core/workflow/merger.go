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

func (st *stepping) mergerCompleted(r Report, entry Run) {
	receipt := MergerReceipt{Claim: r.Claim, Commit: r.Commit, Generation: st.s.Generation, Entry: entry.Entry}
	st.s.Receipts = put(st.s.Receipts, receipt, func(x, y MergerReceipt) int {
		return cmp.Or(cmp.Compare(x.Claim, y.Claim), cmp.Compare(x.Commit, y.Commit), cmp.Compare(x.Generation, y.Generation), cmp.Compare(x.Entry, y.Entry))
	})
	st.emit(Effect{Kind: EffectJudgeClose})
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
	ti, found := taskIndex(s.Tasks, r.Task)
	g := newestReceipt(s.Receipts, r.Claim, r.Commit).Generation
	return r.Serving == 0 && r.Role == Merger && found && standing(s.Tasks[ti]) == Verifying && g != 0 && g == s.Generation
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
