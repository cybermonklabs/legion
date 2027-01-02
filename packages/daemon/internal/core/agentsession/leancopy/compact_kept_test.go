package leancopy_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy"
)

func keptOnRecovery(s agentsession.State) bool {
	_, effects := agentsession.Step(s, agentsession.Recovered{})
	return slices.Contains(effects, agentsession.Effect(agentsession.Compact{Method: s.Method, CoversTo: s.CoversTo}))
}

// A compaction the state owes keeps its boundary through every later event: after each event of the
// generated valid runs, a state that owes a Compact gets it again from Recovered, so Recovered never
// drops a compaction a run can reach. Control: the same states with Shown read as 0, as a layout-0
// checkpoint reads it, drop their compaction.
func TestAReachableCompactionIsKeptOnRecovery(t *testing.T) {
	var owed, dropped int
	var first string
	for seed := seedBase; seed < seedBase+seedCount; seed++ {
		r := generateValid(seeded(seed), runLength)
		s := r.start
		for i, e := range r.events {
			s, _ = agentsession.Step(s, e)
			if !s.Compacting || s.Lost {
				continue
			}
			owed++
			if !keptOnRecovery(s) {
				t.Errorf("seed %d, after events[%d] %s: Recovered drops the owed Compact{%s %d}", seed, i, leancopy.FormatEvent(e), s.Method, s.CoversTo)
			}
			old := s
			old.Shown = 0
			if !keptOnRecovery(old) {
				dropped++
				if first == "" {
					first = fmt.Sprintf("seed %d, after events[%d]", seed, i)
				}
			}
		}
	}
	if owed == 0 {
		t.Fatal("UNKNOWN: no generated state owed a compaction, so nothing was checked")
	}
	if dropped == 0 {
		t.Errorf("the control (Shown read as 0) dropped none of %d owed compactions", owed)
	}
	t.Logf("checked %d states that owe a compaction; the control dropped %d, first at %s", owed, dropped, first)
}
