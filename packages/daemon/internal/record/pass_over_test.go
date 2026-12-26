package record

import (
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestTheLineReadsThePassRecordsOnlyOverItsOwnRecords(t *testing.T) {
	t.Parallel()
	root := chainIssue("LEGION-900", "LEGION-900", "", phase.Admitted, "in_progress")
	child := chainIssue("LEGION-903", "LEGION-900", "LEGION-902", phase.Admitted, "todo")
	issues := []Issue{root, child}
	built := &passChain{issues: issues}
	facts := LineFacts{pass: built}
	if passOver(issues, facts) != built {
		t.Fatalf("the line over the records the pass read keys records of its own, want the pass's")
	}
	for _, tc := range []struct {
		name   string
		issues []Issue
		facts  LineFacts
	}{
		{"a copy of the records", slices.Clone(issues), facts},
		{"a part of the records", issues[:1], facts},
		{"facts no pass read", issues, LineFacts{}},
	} {
		got := passOver(tc.issues, tc.facts)
		if got == built {
			t.Fatalf("%s: the line keys the pass's records, want its own", tc.name)
		}
		if want := byKey(tc.issues); !reflect.DeepEqual(got.own(), want) {
			t.Fatalf("%s: the line's own records hold %v, want %v", tc.name, slices.Sorted(maps.Keys(got.own())), slices.Sorted(maps.Keys(want)))
		}
	}
}
