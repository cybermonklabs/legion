package api

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestACallerBelowTheGateBasisContractIsServedNoTreeRuns(t *testing.T) {
	t.Parallel()
	state := populatedState(t)
	const operator = "192.0.2.1:41000"

	for _, tc := range []struct {
		name   string
		remote string
		claims []supervise.Claim
		stated int
	}{
		{name: "a caller stating the contract just below", remote: operator, claims: podClaims(DaemonAPIVersion()), stated: entryNumber(gateBasisContract) - 1},
		{name: "a caller stating shapedAnswersContract", remote: operator, claims: podClaims(DaemonAPIVersion()), stated: shapedAnswersContract},
		{name: "a pod at pauseContract", remote: statePodAddr + ":41000", claims: podClaims(pauseContract)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			behind := issueViews(t, stateStating(t, stateServer(t, state, tc.claims), tc.remote, tc.stated))
			for key, view := range behind {
				if runs, carried := view["treeRuns"]; carried {
					t.Errorf("%s is served treeRuns = %v below %d; its plugin's reader does not name the key", key, runs, entryNumber(gateBasisContract))
				}
			}
			for _, key := range []string{"pullRequest", "check"} {
				if value := behind["LEGION-207"][key]; value == nil {
					t.Errorf("LEGION-207 is served no %s below %d, want every key of it beside the narrowed one", key, entryNumber(gateBasisContract))
				}
			}
		})
	}

	for _, tc := range []struct {
		name   string
		remote string
		claims []supervise.Claim
		stated int
	}{
		{name: "a caller stating the contract", remote: operator, claims: podClaims(pauseContract), stated: entryNumber(gateBasisContract)},
		{name: "a pod whose claims record the contract", remote: statePodAddr + ":41000", claims: podClaims(entryNumber(gateBasisContract))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := issueViews(t, stateStating(t, stateServer(t, state, tc.claims), tc.remote, tc.stated))
			for key, issue := range state.Issues {
				runs, carried := at[key]["treeRuns"]
				switch {
				case issue.TreeRuns == nil && carried:
					t.Errorf("%s, no root, is served treeRuns = %v", key, runs)
				case issue.TreeRuns != nil && runs != *issue.TreeRuns:
					t.Errorf("%s is served treeRuns = %v at %d, want %v", key, runs, entryNumber(gateBasisContract), *issue.TreeRuns)
				}
			}
		})
	}
}
