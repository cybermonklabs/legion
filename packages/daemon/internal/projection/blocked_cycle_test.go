package projection

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A blocked_by cycle stands in `admission.blocked` named as a cycle (record.BlockedIssue.Cycle):
// LEGION-101, a Dispatch child of LEGION-100, is blocked_by LEGION-100, which waits for its open
// children, so neither can start until a person takes that link off (record.OpenChild.Cycle). Its
// row names LEGION-100 as the issue it waits on, as before, and as the cycle, which no row said
// before (dispatch://INFRA-6532, t-queued-root). The parent's own row, which names its open child,
// is no cycle row and carries no `cycle`; neither does the control, LEGION-120, a plain root of the
// line an unfinished Dispatch link holds, whose row is the row it was. The rows are read as the
// served state writes them, so a key that never reaches the wire fails here.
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
