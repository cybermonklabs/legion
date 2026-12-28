package workflow

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// AssignedReview is the current delivered assignment and the serving claim's evidence.
type AssignedReview struct {
	Entry           int64
	Generation      int64
	TreeGeneration  int64
	Task            string
	Head            string
	Claim           string
	Agent           string
	Session         string
	Receipt         AssignedReviewReceipt
	Authors         []AssignedReviewAuthors
	AlreadyRecorded bool
}

type AssignedReviewAuthors struct {
	Agents []string
	Known  bool
}

type AssignedReviewEvent string

const (
	AssignedReviewApprove        AssignedReviewEvent = "approve"
	AssignedReviewRequestChanges AssignedReviewEvent = "request_changes"
)

type AssignedReviewReceipt struct {
	ID      int64
	Event   AssignedReviewEvent
	Entry   int64
	Head    string
	Session string
}

// EffectCompleteAssignedReview records the handoff and marks its assignment reported in the same transaction.
const EffectCompleteAssignedReview EffectKind = "complete_assigned_review"

type AssignedReviewCompletion struct {
	Entry          int64
	Generation     int64
	TreeGeneration int64
	Head           string
	Session        string
	ReviewID       int64
	Record         string
	Verdict        string
}

func assignedReviewReport(s State, at core.Time, r Report, judge bool) (State, []Effect) {
	st := &stepping{s: s, at: at}
	a := s.AssignedReview
	if a == nil || r.Role != Reviewer || r.Claim != a.Claim || r.Generation != a.Generation ||
		r.Entry != a.Entry || r.Commit != a.Head || r.Task != a.Task || r.Session == "" || r.Session != a.Session {
		return st.refuse(409, "REVIEW_ASSIGNMENT_STALE", "The claim does not serve the current assigned review at the delivered head and joined inputs.")
	}
	receipt := a.Receipt
	if receipt.ID <= 0 || receipt.Entry != a.Entry || receipt.Head != a.Head || receipt.Session != a.Session ||
		(receipt.Event != AssignedReviewApprove && receipt.Event != AssignedReviewRequestChanges) {
		return st.refuse(409, "ASSIGNED_REVIEW_RECEIPT_REQUIRED",
			"Submit a review at the assigned head from this claim's current session before completing the handoff.")
	}
	verdict := VerdictPass
	if receipt.Event == AssignedReviewRequestChanges {
		verdict = VerdictFail
	} else if !a.independent() {
		return st.refuse(409, "ASSIGNED_REVIEW_NOT_INDEPENDENT",
			"The assigned reviewer supplies no independent pass for the delivered implementation. The pass is still owed.")
	}
	if judge {
		return s, nil
	}
	if r.Record == "" || r.Version < 1 {
		return st.refuse(409, "HANDOFF_REPORT_REQUIRED", "The assigned review needs its saved handoff report.")
	}
	if a.AlreadyRecorded {
		return st.refuse(409, "HANDOFF_ALREADY_RECORDED", "This assigned review report was already recorded.")
	}
	st.spend(r)
	st.emit(Effect{Kind: EffectCompleteAssignedReview, AssignedReview: &AssignedReviewCompletion{
		Entry: a.Entry, Generation: a.Generation, TreeGeneration: a.TreeGeneration, Head: a.Head,
		Session: a.Session, ReviewID: receipt.ID, Record: r.Record, Verdict: verdict,
	}})
	if verdict == VerdictFail {
		st.emit(Effect{Kind: EffectRecordDefect, Defect: Defect{Task: r.Task, Role: r.Role, Head: r.Commit,
			Why: fmt.Sprintf("%s (assigned review report %s)", r.Summary, r.Record)}})
	}
	st.emit(Effect{Kind: EffectJudgeClose})
	return st.s, st.effects
}

func (a AssignedReview) independent() bool {
	passes := []core.AttestedPass{{Agent: a.Agent, Current: true}}
	for _, authors := range a.Authors {
		if core.IndependentPassStands(authors.Agents, authors.Known, passes) {
			return true
		}
	}
	return false
}
