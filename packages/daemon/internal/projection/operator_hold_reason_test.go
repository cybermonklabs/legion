package projection

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const operatorHoldClause = " The operator holds its tree: an operator spawn opened that tree under this root's key and its cleanup has not confirmed, so the promotion passes over it until the operator's close of that tree confirms its cleanup."

func TestARootTheOperatorHoldsNamesTheOperatorsHoldInItsWaitingReason(t *testing.T) {
	const operatorRoot, closingRoot, reservedRoot, confirmedRoot, plainRoot = "LEGION-500", "LEGION-505", "LEGION-510", "LEGION-515", "LEGION-520"
	line := []string{operatorRoot, closingRoot, reservedRoot, confirmedRoot, plainRoot}
	placed := func(place string) string {
		return "It has not started. It is " + place + " of 5 issues that have not started, in Dispatch's delivery rank."
	}
	want := map[string]string{
		operatorRoot: placed("1st") + operatorHoldClause, closingRoot: placed("2nd") + operatorHoldClause,
		reservedRoot: placed("3rd"), confirmedRoot: placed("4th"), plainRoot: placed("5th"),
	}
	issues := make([]record.Issue, 0, len(line))
	for _, key := range line {
		issues = append(issues, treeRoot(key, "todo", phase.Admitted))
	}
	store := projectionStore{
		issues: issues,
		heldLifecycles: map[string]treelifecycle.Lifecycle{
			operatorRoot:  {Epoch: 1, Authority: treelifecycle.AuthorityOperator},
			closingRoot:   {Epoch: 1, Authority: treelifecycle.AuthorityOperator, CleanupStarted: true},
			reservedRoot:  {Epoch: 1, Authority: treelifecycle.AuthorityWorkflow, CleanupStarted: true},
			confirmedRoot: {Epoch: 1, Authority: treelifecycle.AuthorityOperator, CleanupStarted: true, CleanupConfirmedAt: projectedAt.Add(-time.Minute)},
		},
	}
	got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	if !reflect.DeepEqual(got.Admission.Waiting, line) {
		t.Fatalf("admission.waiting = %v, want %v: each root keeps its place in the line", got.Admission.Waiting, line)
	}
	for _, key := range line {
		view := got.Issues[key].WaitingLine
		if view == nil {
			t.Fatalf("%s stands in %v and carries no waitingLine", key, got.Admission.Waiting)
		}
		if view.Kind != record.LineQueuedRoot.String() {
			t.Errorf("%s stands in the line as %q, want a queued root", key, view.Kind)
		}
		if view.Reason != want[key] {
			t.Errorf("the reason of %s = %q, want %q", key, view.Reason, want[key])
		}
	}
}
