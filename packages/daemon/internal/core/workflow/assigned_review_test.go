package workflow

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func assignedReviewCase() (State, Event) {
	s := State{Issue: "LEGION-208", Generation: 7, LastEffect: 3,
		Tasks: []Task{{ID: "delivery", State: TaskVerifying}},
		AssignedReview: &AssignedReview{
			Entry: 42, Generation: 7, TreeGeneration: 12, Task: "delivery", Head: "delivered-head",
			Claim: "review-claim", Agent: "reviewer", Session: "review-session",
			Receipt: AssignedReviewReceipt{ID: 1099511627777, Event: AssignedReviewApprove, Entry: 42, Head: "delivered-head", Session: "review-session"},
			Targets: map[string]AssignedReviewTarget{"delivery": {Head: "delivered-head", Authors: []string{"builder"}, AuthorsKnown: true}},
		}}
	e := NewReport(100, Report{AssignedReview: true, Key: "handoff-key", Role: Reviewer, Claim: "review-claim", Generation: 7,
		Task: "delivery", Entry: 42, Commit: "delivered-head", Session: "review-session", Record: "saved-report", Version: 1,
		Body: "review body", Summary: "review findings"})
	return s, e
}

func TestAssignedReviewRefusesWithoutSpending(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		set  func(*State, *Event)
		code string
	}{
		{"stale_scope", func(s *State, _ *Event) { s.AssignedReview = nil }, "REVIEW_ASSIGNMENT_STALE"},
		{"no_assigned_targets", func(s *State, _ *Event) { s.AssignedReview.Targets = nil }, "REVIEW_ASSIGNMENT_STALE"},
		{"wrong_role", func(_ *State, e *Event) { e.Report.Role = Tester }, "REVIEW_ASSIGNMENT_STALE"},
		{"wrong_claim", func(_ *State, e *Event) { e.Report.Claim = "another-claim" }, "REVIEW_ASSIGNMENT_STALE"},
		{"wrong_generation", func(_ *State, e *Event) { e.Report.Generation-- }, "REVIEW_ASSIGNMENT_STALE"},
		{"wrong_task", func(_ *State, e *Event) { e.Report.Task = "other-task" }, "REVIEW_ASSIGNMENT_STALE"},
		{"wrong_entry", func(_ *State, e *Event) { e.Report.Entry-- }, "REVIEW_ASSIGNMENT_STALE"},
		{"wrong_head", func(_ *State, e *Event) { e.Report.Commit = "older-head" }, "REVIEW_ASSIGNMENT_STALE"},
		{"wrong_session", func(_ *State, e *Event) { e.Report.Session = "older-session" }, "REVIEW_ASSIGNMENT_STALE"},
		{"not_submitted", func(s *State, _ *Event) { s.AssignedReview.Receipt = AssignedReviewReceipt{} }, "ASSIGNED_REVIEW_RECEIPT_REQUIRED"},
		{"no_review_id", func(s *State, _ *Event) { s.AssignedReview.Receipt.ID = 0 }, "ASSIGNED_REVIEW_RECEIPT_REQUIRED"},
		{"comment_receipt", func(s *State, _ *Event) { s.AssignedReview.Receipt.Event = "comment" }, "ASSIGNED_REVIEW_RECEIPT_REQUIRED"},
		{"old_receipt_entry", func(s *State, _ *Event) { s.AssignedReview.Receipt.Entry-- }, "ASSIGNED_REVIEW_RECEIPT_REQUIRED"},
		{"old_receipt_head", func(s *State, _ *Event) { s.AssignedReview.Receipt.Head = "older-head" }, "ASSIGNED_REVIEW_RECEIPT_REQUIRED"},
		{"old_receipt_session", func(s *State, _ *Event) { s.AssignedReview.Receipt.Session = "older-session" }, "ASSIGNED_REVIEW_RECEIPT_REQUIRED"},
		{"reviewer_implemented", func(s *State, _ *Event) {
			s.AssignedReview.Targets["delivery"] = AssignedReviewTarget{Head: "delivered-head", Authors: []string{"reviewer"}, AuthorsKnown: true}
		}, "ASSIGNED_REVIEW_NOT_INDEPENDENT"},
		{"unknown_authors", func(s *State, _ *Event) {
			s.AssignedReview.Targets["delivery"] = AssignedReviewTarget{Head: "delivered-head", Authors: []string{"builder"}}
		}, "ASSIGNED_REVIEW_NOT_INDEPENDENT"},
		{"approval_names_failures", func(_ *State, e *Event) {
			e.Report.FailedTasks = []string{"delivery"}
		}, "FAILED_TASKS_NEED_REJECTION"},
		{"rejection_names_unassigned_task", func(s *State, e *Event) {
			s.AssignedReview.Receipt.Event = AssignedReviewRequestChanges
			s.AssignedReview.Targets = map[string]AssignedReviewTarget{"dependency": {Head: "dependency-head"}}
			e.Report.FailedTasks = []string{"delivery"}
		}, "FAILED_TASK_INVALID"},
		{"rejection_repeats_task", func(s *State, e *Event) {
			s.AssignedReview.Receipt.Event = AssignedReviewRequestChanges
			e.Report.FailedTasks = []string{"delivery", "delivery"}
		}, "FAILED_TASK_INVALID"},
		{"judging_rejection_needs_failed_tasks", func(s *State, e *Event) {
			s.AssignedReview.Receipt.Event = AssignedReviewRequestChanges
			s.AssignedReview.Targets["dependency"] = AssignedReviewTarget{Head: "dependency-head"}
			e.JudgeAssignedReview = true
			e.Report.Record, e.Report.Version = "", 0
		}, "FAILED_TASKS_REQUIRED"},
		{"no_handoff_record", func(_ *State, e *Event) { e.Report.Record = "" }, "HANDOFF_REPORT_REQUIRED"},
		{"no_handoff_version", func(_ *State, e *Event) { e.Report.Version = 0 }, "HANDOFF_REPORT_REQUIRED"},
		{"already_recorded", func(s *State, _ *Event) { s.AssignedReview.AlreadyRecorded = true }, "HANDOFF_ALREADY_RECORDED"},
		{"judging_without_receipt", func(s *State, e *Event) {
			e.JudgeAssignedReview = true
			s.AssignedReview.Receipt = AssignedReviewReceipt{}
		}, "ASSIGNED_REVIEW_RECEIPT_REQUIRED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, e := assignedReviewCase()
			tc.set(&s, &e)
			next, effects := Step(s, e)
			if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != tc.code || effects[0].Refuse.Status != 409 {
				t.Fatalf("effects = %+v, want a single 409 %s refusal", effects, tc.code)
			}
			s.LastEffect++
			if !reflect.DeepEqual(next, s) {
				t.Fatalf("the refusal changed state: %+v, want %+v", next, s)
			}
		})
	}
}

func TestAssignedReviewJudgementWritesNothingBeforeTheHandoffRecord(t *testing.T) {
	t.Parallel()
	s, e := assignedReviewCase()
	e.JudgeAssignedReview = true
	e.Report.Record, e.Report.Version = "", 0
	next, effects := Step(s, e)
	if len(effects) != 0 || !reflect.DeepEqual(next, s) {
		t.Fatalf("judgement before saving the report = %+v with %+v, want the unchanged state and no effects", next, effects)
	}
}

func TestAssignedReviewCompletesFromTheGitHubReceipt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		event      AssignedReviewEvent
		reportSays string
		targets    map[string]AssignedReviewTarget
		failed     []string
		verdict    string
		kinds      []EffectKind
		defects    []Defect
	}{
		{name: "approval", event: AssignedReviewApprove, reportSays: VerdictFail, verdict: "pass",
			targets: map[string]AssignedReviewTarget{
				"delivery":   {Head: "delivered-head", Authors: []string{"reviewer"}, AuthorsKnown: true},
				"dependency": {Head: "dependency-head", Authors: []string{"builder"}, AuthorsKnown: true},
			},
			kinds: []EffectKind{EffectCompleteAssignedReview, EffectJudgeClose}},
		{name: "request_changes", event: AssignedReviewRequestChanges, reportSays: VerdictPass, verdict: "fail",
			targets: map[string]AssignedReviewTarget{
				"dependency": {Head: "dependency-head", Authors: []string{"reviewer"}, AuthorsKnown: true},
			},
			kinds:   []EffectKind{EffectCompleteAssignedReview, EffectRecordDefect, EffectJudgeClose},
			defects: []Defect{{Task: "dependency", Role: Reviewer, Head: "dependency-head"}}},
		{name: "reject_only_the_named_dependency", event: AssignedReviewRequestChanges, verdict: "fail",
			targets: map[string]AssignedReviewTarget{
				"delivery":   {Head: "delivered-head"},
				"dependency": {Head: "dependency-head"},
			},
			failed:  []string{"dependency"},
			kinds:   []EffectKind{EffectCompleteAssignedReview, EffectRecordDefect, EffectJudgeClose},
			defects: []Defect{{Task: "dependency", Role: Reviewer, Head: "dependency-head"}}},
		{name: "reject_both_named_targets", event: AssignedReviewRequestChanges, verdict: "fail",
			targets: map[string]AssignedReviewTarget{
				"delivery":   {Head: "delivered-head"},
				"dependency": {Head: "dependency-head"},
			},
			failed: []string{"dependency", "delivery"},
			kinds:  []EffectKind{EffectCompleteAssignedReview, EffectRecordDefect, EffectRecordDefect, EffectJudgeClose},
			defects: []Defect{
				{Task: "dependency", Role: Reviewer, Head: "dependency-head"},
				{Task: "delivery", Role: Reviewer, Head: "delivered-head"},
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, e := assignedReviewCase()
			s.AssignedReview.Receipt.Event = tc.event
			s.AssignedReview.Targets = tc.targets
			e.Report.Verdict, e.Report.FailedTasks = tc.reportSays, tc.failed
			next, effects := Step(s, e)
			if kinds := effectKinds(effects); !slices.Equal(kinds, tc.kinds) {
				t.Fatalf("effects = %v, want %v", kinds, tc.kinds)
			}
			want := AssignedReviewCompletion{Entry: 42, Generation: 7, TreeGeneration: 12, Head: "delivered-head",
				Session: "review-session", ReviewID: 1099511627777, Record: "saved-report", Verdict: tc.verdict}
			if got := effects[0].AssignedReview; got == nil || *got != want {
				t.Fatalf("assigned review completion = %+v, want %+v", got, want)
			}
			for i, want := range tc.defects {
				got := effects[1+i].Defect
				got.Why = ""
				if got != want {
					t.Fatalf("defect %d = %+v, want %+v", i+1, got, want)
				}
			}
			s.Applied = []Applied{{Key: "handoff-key", Report: "review body"}}
			s.LastEffect += core.EffectID(len(tc.kinds))
			if !reflect.DeepEqual(next, s) {
				t.Fatalf("the completion should spend only the report key: %+v, want %+v", next, s)
			}
		})
	}
}
