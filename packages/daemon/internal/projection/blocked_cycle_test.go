package projection

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestABlockedByCycleIsNamedAsACycleInAdmissionBlocked(t *testing.T) {
	store := projectionStore{
		issues: []record.Issue{treeRoot("LEGION-100", "todo", phase.Admitted),
			treeRoot("LEGION-101", "todo", phase.Admitted), treeRoot("LEGION-120", "todo", phase.Admitted)},
		gates: map[string]map[record.DesignStep]record.DesignGate{
			"LEGION-100": openGate("LEGION-100", projectedAt.Add(-time.Hour)),
			"LEGION-101": shutGate("LEGION-101")},
		mirror: []record.DispatchIssueRow{
			{Key: "LEGION-101", Project: "LEGION", Status: "todo", Parent: "LEGION-100", Blockers: []string{"LEGION-100"}},
			{Key: "LEGION-120", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-900"}},
			{Key: "LEGION-900", Project: "LEGION", Status: "todo"},
		},
	}
	state, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	var got []string
	for _, row := range state.Admission.Blocked {
		wire, err := json.Marshal(row)
		if err != nil {
			t.Fatalf("marshal the blocked row of %s: %v", row.Issue, err)
		}
		got = append(got, string(wire))
	}
	want := []string{
		`{"issue":"LEGION-100","blockedBy":["LEGION-101"]}`,
		`{"issue":"LEGION-101","blockedBy":["LEGION-100"],"cycle":"LEGION-100"}`,
		`{"issue":"LEGION-120","blockedBy":["LEGION-900"]}`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("admission.blocked on the wire = %q, want %q: the cycle named on its child's row alone", got, want)
	}
}

func TestTheStateNamesTheBlockersDispatchShowedOfAWaitingIssue(t *testing.T) {
	const named, hidden, blocker = "LEGION-120", "LEGION-121", "OTHER-7"
	store := projectionStore{
		issues: []record.Issue{treeRoot(named, "todo", phase.Admitted), treeRoot(hidden, "todo", phase.Admitted)},
		mirror: []record.DispatchIssueRow{
			{Key: named, Project: "LEGION", Status: "todo"},
			{Key: hidden, Project: "LEGION", Status: "todo"},
		},
		visible: map[string]record.VisibleBlockers{named: {Revision: 3, Keys: []string{blocker}}, hidden: {Revision: 3}},
	}
	state, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Cap: 2, Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	if want := []string{named, hidden}; !slices.Equal(state.Admission.Waiting, want) {
		t.Fatalf("admission.waiting = %v, want %v", state.Admission.Waiting, want)
	}
	if want := []record.BlockedIssue{{Issue: named, BlockedBy: []string{blocker}}}; !reflect.DeepEqual(state.Admission.Blocked, want) {
		t.Fatalf("admission.blocked = %+v, want %+v", state.Admission.Blocked, want)
	}
	for key, names := range map[string]bool{named: true, hidden: false} {
		why := state.Issues[key].Why
		if why == nil || strings.Contains(why.Reason, blocker) != names {
			t.Errorf("the reason of %s is %+v, want it to name %s = %t", key, why, blocker, names)
		}
	}
}

func TestTheStateForgetsTheBlockersDispatchShowedBeforeAnIssueMovedBackToTodo(t *testing.T) {
	const running, restarted, returned, moved, current, stopped = "LEGION-110", "LEGION-111", "LEGION-120", "LEGION-121", "LEGION-122", "LEGION-123"
	const blocker = "OTHER-7"
	readmitted := func(key string) record.Issue {
		root := treeRoot(key, "todo", phase.Admitted)
		root.ReadmittedSeq, root.TodoMoveSeq = 5, 5
		return root
	}
	byArchitect := treeMember(restarted, running, running, "todo", phase.Admitted)
	byArchitect.TodoMoveSeq = 5
	notReadmitted := treeRoot(moved, "todo", phase.Admitted)
	notReadmitted.TodoMoveSeq = 5
	held := readmitted(stopped)
	held.StoppedBy = stopped
	before := record.VisibleBlockers{Revision: 4, Keys: []string{blocker}}
	store := projectionStore{
		issues: []record.Issue{treeRoot(running, "in_progress", phase.Implementing), byArchitect,
			readmitted(returned), notReadmitted, readmitted(current), held},
		slots:      []record.Slot{{Issue: running, AdmittedAt: projectedAt.Add(-time.Hour)}},
		lifecycles: []string{running},
		gates:      map[string]map[record.DesignStep]record.DesignGate{running: openGate(running, projectedAt.Add(-time.Hour))},
		mirror: []record.DispatchIssueRow{
			{Key: running, Project: "LEGION", Status: "in_progress"},
			{Key: restarted, Project: "LEGION", Status: "todo", Parent: running},
			{Key: returned, Project: "LEGION", Status: "todo"},
			{Key: moved, Project: "LEGION", Status: "todo"},
			{Key: current, Project: "LEGION", Status: "todo"},
			{Key: stopped, Project: "LEGION", Status: "todo"},
		},
		visible: map[string]record.VisibleBlockers{restarted: before, returned: before, moved: before, stopped: before,
			current: {Revision: 5, Keys: []string{blocker}}},
	}
	state, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Cap: 2, Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	if want := []string{restarted, returned, moved, current, stopped}; !slices.Equal(state.Admission.Waiting, want) {
		t.Fatalf("admission.waiting = %v, want %v", state.Admission.Waiting, want)
	}
	if want := []record.BlockedIssue{{Issue: current, BlockedBy: []string{blocker}}}; !reflect.DeepEqual(state.Admission.Blocked, want) {
		t.Fatalf("admission.blocked = %+v, want %+v: every other answer is older than its issue's move to todo", state.Admission.Blocked, want)
	}
	for _, key := range []string{restarted, returned, moved} {
		if why := state.Issues[key].Why; why == nil || strings.Contains(why.Reason, blocker) {
			t.Errorf("the reason of %s is %+v, want one that does not name %s", key, why, blocker)
		}
	}
}
