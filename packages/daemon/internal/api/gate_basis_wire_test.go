package api

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func stateWithLegacyGatedSteps(t *testing.T) State {
	t.Helper()
	state := populatedState(t)
	for key, issue := range state.Issues {
		if issue.TreeRuns == nil {
			continue
		}
		step := GatedStepView{Step: record.DesignStepSpec, Status: GatedStepUnregistered}
		switch key {
		case "LEGION-207":
			step.Status = GatedStepOpenOnBasis
			step.Basis = &GatedStepBasis{Issue: "LEGION-200", ArtifactID: "spec-200", Version: 5}
		case "LEGION-214":
			step.Status = GatedStepPendingOnBasis
			step.Basis = &GatedStepBasis{Issue: "LEGION-200", ArtifactID: "spec-200", Version: 6, AskID: "ask-200"}
		}
		issue.DesignGate = &GateView{ArtifactID: "spec-" + key, CurrentVersion: 4}
		issue.GatedSteps = []GatedStepView{step}
		state.Issues[key] = issue
	}
	return state
}

// A plugin below gateBasisContract reads `gatedSteps[].status` with an enum of the four words
// before it, and a strict one refuses the whole body for a key it does not name. So a caller
// below it is served no `treeRuns` on any issue, and no `gatedSteps` on an issue any step of
// which reads `open_on_basis` or `pending_on_basis` — neither `waiting` nor `approved` is true of
// such a step — while every other issue keeps its gated steps and every key beside them, its
// `designGate` among them. That holds for each way a caller below it reaches the daemon: one that
// states a number between shapedAnswersContract and this contract, which is served the shape of
// the nearest recorded contract at or below it (recordedContractAtOrBelow: one of the entries of
// SupportedContracts below this contract, none of which carries `treeRuns` or a step on a basis),
// one that states shapedAnswersContract itself, and one that states nothing from a pod whose claims
// record a contract below shapedAnswersContract, the newest a pod reading places (podContracts). A
// caller at the contract is served both: every root's `treeRuns`, and the two steps with their
// basis, whether it states the contract or asks from a pod whose claims record it, which no pod
// reading counts.
func TestACallerBelowTheGateBasisContractIsServedNoTreeRunsAndNoStepOnABasis(t *testing.T) {
	state := stateWithLegacyGatedSteps(t)
	onBasis := map[string]GatedStepStatus{"LEGION-207": GatedStepOpenOnBasis, "LEGION-214": GatedStepPendingOnBasis}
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
				steps, carried := view["gatedSteps"]
				if _, basis := onBasis[key]; basis && carried {
					t.Errorf("%s is served gatedSteps %v below %d; no word that reader knows is true of a step on a basis", key, steps, entryNumber(gateBasisContract))
				} else if want := state.Issues[key].GatedSteps; !basis && (len(want) > 0) != carried {
					t.Errorf("%s is served gatedSteps = %v below %d, want them as the record says: %+v", key, carried, entryNumber(gateBasisContract), want)
				}
			}
			for _, key := range []string{"pullRequest", "check", "designGate"} {
				if value := behind["LEGION-207"][key]; value == nil {
					t.Errorf("LEGION-207 is served no %s below %d, want every key of it beside the basis", key, entryNumber(gateBasisContract))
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
				view := at[key]
				runs, carried := view["treeRuns"]
				switch {
				case issue.TreeRuns == nil && carried:
					t.Errorf("%s, no root, is served treeRuns = %v", key, runs)
				case issue.TreeRuns != nil && runs != *issue.TreeRuns:
					t.Errorf("%s is served treeRuns = %v at %d, want %v", key, runs, entryNumber(gateBasisContract), *issue.TreeRuns)
				}
				status, basis := onBasis[key]
				if !basis {
					continue
				}
				steps, _ := view["gatedSteps"].([]any)
				if len(steps) != 1 {
					t.Fatalf("%s is served gatedSteps %v at %d, want its one step", key, view["gatedSteps"], entryNumber(gateBasisContract))
				}
				step := steps[0].(map[string]any)
				if step["status"] != string(status) || step["basis"] == nil {
					t.Errorf("%s is served the step %v at %d, want %s with its basis", key, step, entryNumber(gateBasisContract), status)
				}
			}
		})
	}
}
