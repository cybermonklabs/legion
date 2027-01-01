package sandbox

import (
	"strconv"
	"testing"
)

func TestANumberBelowOneIsNoContract(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		contract int
		refused  bool
	}{{contract: 0, refused: true}, {contract: -1, refused: true}, {contract: 1}} {
		t.Run(strconv.Itoa(tc.contract), func(t *testing.T) {
			g := newProbeRig(t, nil)
			g.succeeds(okLine(tc.contract) + "\n")
			p := probeOptionsToDeadline(t)
			p.Contract = tc.contract

			err := g.probe(p)

			if !tc.refused {
				if err != nil {
					t.Fatalf("ProbeImage at contract %d = %v, want a pass: one is a contract", tc.contract, err)
				}
				if n := g.creates.Load(); n != 1 {
					t.Errorf("created the probe Sandbox %d times at contract %d, want once", n, tc.contract)
				}
				g.eventually("the probe Sandbox to be deleted", func() bool { return g.sandbox(probeSandboxName) == nil })
				return
			}
			wantContains(t, err, "image probe: a contract, a positive budget, and a positive retry wait are required")
			if n := g.creates.Load(); n != 0 {
				t.Errorf("created the probe Sandbox %d times at contract %d, want none: the settings are refused before anything is created", n, tc.contract)
			}
		})
	}
}
