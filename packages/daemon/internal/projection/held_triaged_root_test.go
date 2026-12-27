package projection

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheMemberOfARootOutOfTheWorkflowUnderAnOpenGateIsUnclassified(t *testing.T) {
	root := treeRoot("LEGION-200", "triage", phase.Done)
	member := treeMember("LEGION-201", "LEGION-200", "LEGION-200", "todo", phase.Admitted)
	store := projectionStore{
		issues: []record.Issue{root, member},
		gates:  map[string]map[record.DesignStep]record.DesignGate{"LEGION-200": openGate("LEGION-200", projectedAt.Add(-time.Hour))},
		mirror: []record.DispatchIssueRow{eligibleRow("LEGION-201", "todo")},
	}

	want := api.HeldIssue{Issue: "LEGION-201", Reason: record.HeldUnclassified}
	if got := wordFor(t, store, "LEGION-201"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the held row of %s = %#v, want %#v", "LEGION-201", got, want)
	}
}
