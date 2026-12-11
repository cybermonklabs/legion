package metrics

import (
	"fmt"
	"testing"
	"time"
)

func TestRegistryUsesCatalogueBounds(t *testing.T) {
	catalogue := Catalogue()
	found := 0
	for i := range catalogue {
		for j := range catalogue[i].Labels {
			if catalogue[i].Labels[j].FromSet == "role" {
				catalogue[i].Labels[j].Bound = 9
				found++
			}
		}
	}
	if found == 0 {
		t.Fatal("catalogue has no role labels")
	}
	sets := testSets()
	sets.Roles = nil
	for i := range 9 {
		sets.Roles = append(sets.Roles, fmt.Sprintf("role%d", i))
	}
	r := newRegistry("TEST", BuildInfo{}, sets, catalogue)
	r.Turn("role8", "ended", time.Second)
	requireSamples(t, r, `legion_turns_total{outcome="ended",project="TEST",role="role8"} 1`)
}
