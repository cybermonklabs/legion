package projection

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The member is unclassified, not design-gated: an open gate still applies when its root
// is outside the workflow and holds no slot.
func TestTheMemberOfARootOutOfTheWorkflowUnderAnOpenGateIsUnclassified(t *testing.T) {
	root := treeRoot("LEGION-200", "triage", phase.Done)
	member := treeMember("LEGION-201", "LEGION-200", "LEGION-200", "todo", phase.Admitted)
	store := projectionStore{
		issues: []record.Issue{root, member},
		gates:  map[string]map[record.DesignStep]record.DesignGate{"LEGION-200": openGate("LEGION-200", projectedAt.Add(-time.Hour))},
	}

	want := api.HeldIssue{Issue: "LEGION-201", Reason: record.HeldUnclassified}
	if got := wordFor(t, store, "LEGION-201"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the held row of %s = %#v, want %#v", "LEGION-201", got, want)
	}
}
