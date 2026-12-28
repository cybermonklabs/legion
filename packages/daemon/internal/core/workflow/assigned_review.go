package workflow

import (
	"fmt"
	"maps"
	"slices"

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
	Targets         map[string]AssignedReviewTarget
	AlreadyRecorded bool
}

type AssignedReviewTarget struct {
	Head         string
	Authors      []string
	AuthorsKnown bool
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
	if a == nil || len(a.Targets) == 0 || r.Role != Reviewer || r.Claim != a.Claim || r.Generation != a.Generation ||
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
	var failed []string
	if receipt.Event == AssignedReviewRequestChanges {
		verdict = VerdictFail
		targets := slices.Sorted(maps.Keys(a.Targets))
		var code string
		failed, code, _ = attestationReport(r.Task, targets, r.FailedTasks, true)
		if code != "" {
			return st.refuse(409, code,
				fmt.Sprintf("The assigned review covers %v. Name each failed task once in failedTasks. Nothing was recorded.", targets))
		}
	} else {
		switch {
		case len(r.FailedTasks) > 0:
			return st.refuse(409, "FAILED_TASKS_NEED_REJECTION", failedNeedRejectionWords)
		case !a.independent():
			return st.refuse(409, "ASSIGNED_REVIEW_NOT_INDEPENDENT",
				"The assigned reviewer supplies no independent pass for the delivered implementation. The pass is still owed.")
		}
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
	for _, task := range failed {
		st.emit(Effect{Kind: EffectRecordDefect, Defect: Defect{Task: task, Role: r.Role, Head: a.Targets[task].Head,
			Why: fmt.Sprintf("Assigned review report %s failed task %s. %s", r.Record, task, r.Summary)}})
	}
	st.emit(Effect{Kind: EffectJudgeClose})
	return st.s, st.effects
}

func (a AssignedReview) independent() bool {
	passes := []core.AttestedPass{{Agent: a.Agent, Current: true}}
	for _, target := range a.Targets {
		if core.IndependentPassStands(target.Authors, target.AuthorsKnown, passes) {
			return true
		}
	}
	return false
}
