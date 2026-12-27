package catchup

import (
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

func TestAWitnessReadsNoLowerThanTheAppliedCopy(t *testing.T) {
	for _, row := range []struct {
		name             string
		appliedIdentity  string
		applied          uint64
		identity         string
		newest, resolved uint64
		refused          bool
	}{
		{"empty at start", "", 0, "control", 0, 0, false},
		{"first copy", "", 0, "control", 4, 4, false},
		{"same copy", "control", 4, "control", 4, 4, false},
		{"later copy", "control", 4, "control", 8, 8, false},
		{"validation naming applied copy", "control", 4, "control", 8, 4, false},
		{"empty below applied", "control", 4, "control", 0, 0, true},
		{"copy below applied", "control", 8, "control", 4, 4, true},
		{"validation below applied", "control", 8, "control", 9, 4, true},
		{"undecodable newest", "", 0, "control", 8, 0, true},
		{"validation missing copy", "control", 4, "control", 8, 0, true},
		{"restored sequence", "old-control", 8, "restored-control", 4, 4, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			walk := copyWalk{identity: row.identity, newest: chainLink[listenerwire.CatchupPassRecord]{Newest: row.newest, Seq: row.resolved}}
			err := witnessReadable(passView{Identity: row.appliedIdentity, Seq: row.applied}, walk)
			if (err != nil) != row.refused {
				t.Fatalf("witness of tip %d resolving to %d, applied %d of %s, read under %s: error %v, want refusal %t", row.newest, row.resolved, row.applied, row.appliedIdentity, row.identity, err, row.refused)
			}
		})
	}
}
