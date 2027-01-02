package api

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  infrastructureFailureContract,
		states: func(*testing.T) []State { return []State{stateWithInfrastructureFailure()} },
		carry: func(state State) State {
			failure := stateWithInfrastructureFailure().Issues["LEGION-209"].Architect.InfrastructureFailure
			for key, issue := range state.Issues {
				changed, _ := withEachClaimView(issue, func(view ClaimView) ClaimView {
					view.InfrastructureFailure = failure
					return view
				})
				state.Issues[key] = changed
			}
			return state
		},
	})
}

func stateWithInfrastructureFailure() State {
	const key = "LEGION-209"
	at := time.Date(2026, 9, 22, 18, 1, 7, 0, time.UTC)
	c := ClaimViewOf(supervise.Claim{
		State: supervise.StateFailed, Failure: "Kubernetes refused the launch", FailureCause: supervise.CauseLaunchRefused,
		FailedAt: at, InfrastructureFailure: &supervise.InfrastructureFailure{
			Stage: "launch", Boundary: "kubernetes", Class: "permanent", Code: "Forbidden", At: at,
			Cause: supervise.CauseLaunchRefused, Detail: "creation is forbidden",
		},
	})
	return State{Issues: map[string]Issue{key: {
		Key: key, Phase: phase.Implementing, Architect: &c,
		Workers: map[claim.Role]PhaseView{claim.RoleImplementer: {Claim: c}},
		Claims:  map[claim.Token]IssueClaimView{"legion-LEGION-209-implementer": {Role: claim.RoleImplementer, Claim: c}},
	}}}
}

func TestInfrastructureFailureStateContractBoundary(t *testing.T) {
	t.Parallel()
	state := stateWithInfrastructureFailure()
	at := entryNumber(infrastructureFailureContract)
	for _, contract := range []int{at - 1, at} {
		body, _ := stateNarrowedStating(t, state, shapeCaller, nil, contract)
		var served State
		if err := json.Unmarshal(body, &served); err != nil {
			t.Fatal(err)
		}
		issue := served.Issues["LEGION-209"]
		for _, c := range []ClaimView{*issue.Architect, issue.Workers[claim.RoleImplementer].Claim, issue.Claims["legion-LEGION-209-implementer"].Claim} {
			if c.Failure == nil || c.Failure.Cause != supervise.CauseLaunchRefused {
				t.Fatalf("contract %d lost the existing launch cause: %+v", contract, c.Failure)
			}
			got := c.InfrastructureFailure
			if contract == at && (got == nil || got.Boundary != "kubernetes" || got.Class != "permanent" || got.Code != "Forbidden" || got.Cause != "launch_refused") {
				t.Fatalf("contract %d returned %+v; want a permanent Kubernetes Forbidden at launch", contract, got)
			}
			if contract < at && (got != nil || bytes.Contains(body, []byte(`"infrastructureFailure"`))) {
				t.Fatalf("contract %d returned a key its strict decoder does not know", contract)
			}
		}
	}
}
