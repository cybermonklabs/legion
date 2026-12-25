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

func TestADispatchBlockerWaitIsServedWithNoBlockedByAndAChildWaitNamesItsOpenChildren(t *testing.T) {
	store := projectionStore{
		issues: []record.Issue{treeRoot("LEGION-100", "todo", phase.Admitted),
			treeRoot("LEGION-101", "todo", phase.Admitted), treeRoot("LEGION-120", "todo", phase.Admitted)},
		gates: map[string]map[record.DesignStep]record.DesignGate{
			"LEGION-100": openGate("LEGION-100", projectedAt.Add(-time.Hour)),
			"LEGION-101": shutGate("LEGION-101")},
		mirror: []record.DispatchIssueRow{
			{Key: "LEGION-101", Project: "LEGION", Status: "todo", Parent: "LEGION-100", Eligible: new(false)},
			unmetRow("LEGION-120", "LEGION-900"),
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
		`{"issue":"LEGION-120"}`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("admission.blocked on the wire = %q, want %q: a parent names its open child, and a wait on blockers Dispatch reports unfinished names none", got, want)
	}
}
