package projection

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The state's own word for the member of a tree whose root a person moved to triage: tree_parked,
// as for a root in backlog or icebox, since triage stops work without finishing it
// (record.HeldTreeParked).
//
// It is the state's half of a pair, the other being internal/admit's
// TestTheTickNoticeCarriesTheHeldIssues, which records the same member and requires the same
// word of the tick. Such a root is read differently by the two: its leave wrote it done in phase,
// so the tick's live read (record.Store.LiveIssues) leaves it out and meets it in the records that
// read leaves behind (record.ReadTreeRoots), while the state reads the project's whole record and
// holds the root among the pass's own issues. The word reads the root's status off whichever
// record each reader holds, so one issue reads one word wherever it is read (C1).
func TestTheMemberOfARootInTriageReadsTreeParked(t *testing.T) {
	root := treeRoot("LEGION-200", "triage", phase.Done)
	member := treeMember("LEGION-201", "LEGION-200", "LEGION-200", "todo", phase.Admitted)
	store := projectionStore{issues: []record.Issue{root, member}}

	want := api.HeldIssue{Issue: "LEGION-201", Reason: record.HeldTreeParked, HeldBy: []string{"LEGION-200"}}
	if got := wordFor(t, store, "LEGION-201"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the held row of %s = %#v, want %#v", "LEGION-201", got, want)
	}
}
