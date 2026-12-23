package api

import (
	"slices"
	"testing"
)

func TestTypedWaitFieldsStartAtTheirContract(t *testing.T) {
	entry := entryNumber(typedEngineWaitsContract)
	for _, contract := range []int{entry - 1, entry} {
		var paths []string
		for _, row := range requestRecordsOfBuild(t) {
			if row.Contract == contract && row.Route == "POST /legion/v1/claims/wait" {
				paths = row.FieldPaths
				break
			}
		}
		if !slices.Contains(paths, "wakeAt") {
			t.Fatalf("contract %d has no wait deadline", contract)
		}
		for _, field := range []string{"ends_on", "ends_on.*", "ends_on.*.id", "ends_on.*.type", "wait_id"} {
			if got, want := slices.Contains(paths, field), contract == entry; got != want {
				t.Errorf("contract %d carries %s: got %t, want %t", contract, field, got, want)
			}
		}
	}
}
