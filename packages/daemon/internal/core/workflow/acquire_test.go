package workflow

import (
	"reflect"
	"testing"
)

const acquireIssue, acquireTree = "ACME-2", "ACME-1"

// acquireRow is one row of the take-in's table: its edit of the take-in of ACME-2 into the tree of
// ACME-1, and the decision Acquire makes of it.
type acquireRow struct {
	name string
	edit func(*AcquireRequest)
	want AcquireDecision
}

func (row acquireRow) request() AcquireRequest {
	r := AcquireRequest{Issue: acquireIssue, Tree: acquireTree}
	if row.edit != nil {
		row.edit(&r)
	}
	return r
}

// acquireRows is the take-in's table, which acquire_leancopy_test.go also runs through the Lean copy.
func acquireRows() []acquireRow {
	const issue, tree = acquireIssue, acquireTree
	architect := AcquireClaim{Token: "acme-acme-2-architect", Issue: issue, Role: Architect, Session: "ses-b", State: "ready"}
	unstarted := AcquireClaim{Token: "acme-acme-2-architect", Issue: issue, Role: Architect, State: "queued", Unstarted: true}
	queued := AcquireStart{Row: 7, Issue: issue, Role: Architect}
	return []acquireRow{
		{name: "a queued root with no claim is taken", want: AcquireDecision{Outcome: AcquireTake}},
		{name: "a queued start that has not acted is held for the receipt", edit: func(r *AcquireRequest) {
			r.Within, r.Claims, r.Starts = issue, []AcquireClaim{unstarted}, []AcquireStart{queued}
		}, want: AcquireDecision{Outcome: AcquireTake, Hold: []int64{7}}},
		{name: "a root whose architect released its claim without a plan is taken", edit: func(r *AcquireRequest) {
			r.Within = issue
		}, want: AcquireDecision{Outcome: AcquireTake}},
		{name: "a live managing claim holds it", edit: func(r *AcquireRequest) {
			r.Within, r.Claims = issue, []AcquireClaim{architect}
		}, want: AcquireDecision{Outcome: AcquireHeld, Holder: "the architect of ACME-2 (claim acme-acme-2-architect, ready, session ses-b)"}},
		{name: "a silent holder still holds it", edit: func(r *AcquireRequest) {
			silent := architect
			silent.State = "idle"
			r.Within, r.Claims = issue, []AcquireClaim{silent}
		}, want: AcquireDecision{Outcome: AcquireHeld, Holder: "the architect of ACME-2 (claim acme-acme-2-architect, idle, session ses-b)"}},
		{name: "a start a lane runs now holds it", edit: func(r *AcquireRequest) {
			acting := queued
			acting.Acting = true
			r.Within, r.Starts = issue, []AcquireStart{acting}
		}, want: AcquireDecision{Outcome: AcquireHeld, Holder: "the start of the architect of ACME-2, which runs now"}},
		{name: "another owner's plan makes it a handover", edit: func(r *AcquireRequest) {
			r.PlannedBy = []string{tree, issue}
		}, want: AcquireDecision{Outcome: AcquirePlanned, Holder: "the plan the owner of the tree of ACME-2 gave ACME-2"}},
		{name: "the taking tree's own plan given ahead stands", edit: func(r *AcquireRequest) {
			r.PlannedBy = []string{tree}
		}, want: AcquireDecision{Outcome: AcquireTake}},
		{name: "open children need include_children", edit: func(r *AcquireRequest) {
			r.Children = []string{"ACME-3", "ACME-4"}
		}, want: AcquireDecision{Outcome: AcquireChildren, Holder: "ACME-3, ACME-4"}},
		{name: "include_children takes them in", edit: func(r *AcquireRequest) {
			r.Children, r.IncludeChildren = []string{"ACME-3"}, true
		}, want: AcquireDecision{Outcome: AcquireTake}},
		{name: "a waiting take-in fences a second taker", edit: func(r *AcquireRequest) {
			r.Pending = "ACME-9"
		}, want: AcquireDecision{Outcome: AcquirePending, Holder: "the take-in of ACME-2 into the tree of ACME-9"}},
		{name: "a member of the taking tree is taken already", edit: func(r *AcquireRequest) {
			r.Within, r.Claims = tree, []AcquireClaim{architect}
		}, want: AcquireDecision{Outcome: AcquireTaken}},
		{name: "done work is not taken", edit: func(r *AcquireRequest) {
			r.Done = true
		}, want: AcquireDecision{Outcome: AcquireClosed, Holder: "ACME-2 is done"}},
	}
}

func TestAcquireTakesOnlyUnclaimedUnplannedWork(t *testing.T) {
	t.Parallel()
	for _, row := range acquireRows() {
		t.Run(row.name, func(t *testing.T) {
			if got := Acquire(row.request()); !reflect.DeepEqual(got, row.want) {
				t.Fatalf("Acquire = %+v, want %+v", got, row.want)
			}
		})
	}
}

func TestATakenInIssueStartsOnlyFromItsSelectedPlan(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ takenIn, selected, want bool }{
		{false, false, true}, {false, true, true}, {true, false, false}, {true, true, true},
	} {
		if got := TakenInMayStart(row.takenIn, row.selected); got != row.want {
			t.Errorf("TakenInMayStart(%v, %v) = %v, want %v", row.takenIn, row.selected, got, row.want)
		}
	}
}
