package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestGoalOpenNeedsRootWorkflowLabelWorkStartAndSpecApproval(t *testing.T) {
	t.Parallel()
	root := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Status: "in_progress", Phase: phase.Implementing,
		HandedOver: true, WorkStart: &record.WorkStartMark{}}
	for _, tc := range []struct {
		name     string
		change   func(*record.Issue)
		approved bool
		want     bool
	}{
		{name: "working root", approved: true, want: true},
		{name: "reparented root", approved: true, change: func(i *record.Issue) { i.Tree = "LEGION-209" }},
		{name: "backlog", approved: true, change: func(i *record.Issue) { i.Status = "backlog" }},
		{name: "icebox", approved: true, change: func(i *record.Issue) { i.Status = "icebox" }},
		{name: "triage", approved: true, change: func(i *record.Issue) { i.Status = "triage" }},
		{name: "closed status", approved: true, change: func(i *record.Issue) { i.Status = "done" }},
		{name: "closed phase", approved: true, change: func(i *record.Issue) { i.Phase = phase.Done }},
		{name: "label removed", approved: true, change: func(i *record.Issue) { i.HandedOver = false }},
		{name: "work not started", approved: true, change: func(i *record.Issue) { i.WorkStart = nil }},
		{name: "spec not approved"},
		{name: "verifying without a slot", approved: true, want: true, change: func(i *record.Issue) {
			i.Status, i.Phase = "testing", phase.Verifying
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := root
			if tc.change != nil {
				tc.change(&issue)
			}
			if got := goalOpen(issue, tc.approved); got != tc.want {
				t.Fatalf("goal open = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestGoalCheckReasonNamesThePlanInForce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		link string
		want string
	}{
		{"dispatch://LEGION-208/artifact/plan-md@v7", "Run the goal check of LEGION-208 with skill://legion-goal-check: spec dispatch://LEGION-208/spec, plan dispatch://LEGION-208/artifact/plan-md@v7, goal-check document dispatch://LEGION-208/artifact/goal-check-md."},
		{"", "Run the goal check of LEGION-208 with skill://legion-goal-check: spec dispatch://LEGION-208/spec, plan the default task (no plan document), goal-check document dispatch://LEGION-208/artifact/goal-check-md."},
	} {
		if got := GoalCheckReason("LEGION-208", tc.link); got != tc.want {
			t.Errorf("goal check reason = %q, want %q", got, tc.want)
		}
	}
}

func TestGoalOpeningIdentityUsesDatabasePrecision(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Generation: 4}
	at := time.Unix(100, 123456789)
	const want = "LEGION-208:4:100123456"
	if a, b := openingID(issue, at), openingID(issue, at.Truncate(time.Microsecond)); a != want || b != want {
		t.Fatalf("opening identities = %q and %q, want both %q", a, b, want)
	}
}
