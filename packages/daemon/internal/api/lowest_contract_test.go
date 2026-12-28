package api

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func lowestServed(t *testing.T, body []byte) (lowest int, carried bool) {
	t.Helper()
	var state struct {
		LowestPluginContract *int `json:"lowestPluginContract"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	if state.LowestPluginContract == nil {
		return 0, false
	}
	return *state.LowestPluginContract, true
}

func claimWithoutLocator(token claim.Token, state supervise.ClaimState, contract int) supervise.Claim {
	return supervise.Claim{Token: token, State: state, PluginContract: contract}
}

func TestTheStateReportsTheLowestContractOfTheClaimsThatHoldAProcess(t *testing.T) {
	t.Parallel()
	const (
		otherPod = "4b8e1d60-3c92-4f7a-ae15-8d0c2b5f6a34"
		lowest   = 48
	)
	claims := []supervise.Claim{
		claimInPod("legion-legion-legion-208-planner", statePodUID, 52),
		claimInPod("legion-legion-legion-208-implementer", statePodUID, DaemonAPIVersion()),
		claimInPod("legion-legion-legion-210-planner", otherPod, lowest),
		claimInPod("legion-legion-legion-210-tester", otherPod, 0),
		{Token: "legion-legion-legion-211-architect", State: supervise.StateReady, PluginContract: 46, Locator: &runtime.Locator{
			Runtime: runtime.RuntimeTmux, Claim: "legion-legion-legion-211-architect", Incarnation: "31881:9442101",
			Tmux: &runtime.TmuxLocator{Window: "@4", Pane: "%12"},
		}},
		claimWithoutLocator("legion-legion-legion-207-tester", supervise.StateQueued, 36),
		claimWithoutLocator("legion-legion-legion-207-reviewer", supervise.StateFailed, 38),
		claimWithoutLocator("legion-legion-legion-207-merger", supervise.StateQueued, 41),
	}

	reported, carried := lowestServed(t, stateFrom(t, populatedState(t), "192.0.2.1:41000", claims))

	if !carried {
		t.Fatal("the state reports no lowest plugin contract, want the lowest of the claims that hold a process")
	}
	if reported != lowest {
		t.Errorf("the lowest plugin contract = %d, want %d: a queued or failed claim holds no process and lowers it by nothing, and a claim recording none moves it either way",
			reported, lowest)
	}
}

func TestTheStateReportsNoLowestContractWhereNoClaimHoldsAProcess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		claims []supervise.Claim
	}{
		{name: "no claim at all"},
		{name: "every claim stopped", claims: []supervise.Claim{
			claimWithoutLocator("legion-legion-legion-207-tester", supervise.StateQueued, 36),
			claimWithoutLocator("legion-legion-legion-207-reviewer", supervise.StateFailed, 38),
			claimWithoutLocator("legion-legion-legion-207-merger", supervise.StateQueued, 41),
		}},
		{name: "a running claim recording no contract", claims: []supervise.Claim{
			claimInPod("legion-legion-legion-208-planner", statePodUID, 0),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := stateFrom(t, populatedState(t), "192.0.2.1:41000", tc.claims)

			if reported, carried := lowestServed(t, body); carried {
				t.Errorf("the state reports a lowest plugin contract of %d, want no key: no claim of this project holds a process at a recorded contract", reported)
			}
		})
	}
}
