package sandbox

import (
	"testing"
	"time"
)

func TestAnImageProbeWithoutABudgetCreatesNothing(t *testing.T) {
	t.Parallel()
	for _, budget := range []time.Duration{0, -1} {
		t.Run(budget.String(), func(t *testing.T) {
			g := newProbeRig(t, nil)
			g.succeeds(okLine() + "\n")
			p := probeOptionsToDeadline(t)
			p.Budget = budget

			wantContains(t, g.probe(p), "image probe: a positive budget and a positive retry wait are required")
			if n := g.creates.Load(); n != 0 {
				t.Errorf("created the probe Sandbox %d times at budget %s, want none: the settings are refused before anything is created", n, budget)
			}
		})
	}
	t.Run("a budget", func(t *testing.T) {
		g := newProbeRig(t, nil)
		g.succeeds(okLine() + "\n")

		if err := g.probe(probeOptionsToDeadline(t)); err != nil {
			t.Fatalf("ProbeImage = %v, want a pass", err)
		}
		if n := g.creates.Load(); n != 1 {
			t.Errorf("created the probe Sandbox %d times, want once", n)
		}
		g.eventually("the probe Sandbox to be deleted", func() bool { return g.sandbox(probeSandboxName) == nil })
	})
}
