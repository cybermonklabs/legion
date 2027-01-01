package api

import (
	"encoding/json"
	"maps"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  tmuxLocatorGenerationContract,
		states: func(*testing.T) []State { return []State{tmuxLocatorGenerationState()} },
		carry: func(state State) State {
			maps.Copy(state.Issues, tmuxLocatorGenerationState().Issues)
			return state
		},
	})
}

const (
	tmuxLocatorGeneration      = 3
	tmuxLocatorGenerationIssue = "LEGION-243"
)

func tmuxLocatorGenerationView(role claim.Role) (claim.Token, ClaimView) {
	token, _ := claim.NewToken("legion", tmuxLocatorGenerationIssue, role)
	return token, ClaimViewOf(supervise.Claim{Token: token, State: supervise.StateReady, Locator: &runtime.Locator{
		Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "31881:9442101",
		Tmux: &runtime.TmuxLocator{Window: "@4", Pane: "%12", Generation: tmuxLocatorGeneration},
	}})
}

// tmuxLocatorGenerationState is the state that the entry's record is taken from. It holds the
// architect alone: the records of the contracts before this entry name no worker on tmux, and they
// are not written again.
func tmuxLocatorGenerationState() State {
	token, view := tmuxLocatorGenerationView(claim.RoleArchitect)
	return State{Issues: map[string]Issue{tmuxLocatorGenerationIssue: {
		Key: tmuxLocatorGenerationIssue, Phase: phase.Implementing, Architect: &view,
		Claims: map[claim.Token]IssueClaimView{token: {Role: claim.RoleArchitect, Claim: view}},
	}}}
}

func TestAnOlderContractReceivesNoTmuxLocatorGeneration(t *testing.T) {
	t.Parallel()
	type servedView struct {
		Locator struct {
			Tmux map[string]any `json:"tmux"`
		} `json:"locator"`
	}
	type servedClaim struct {
		Claim servedView `json:"claim"`
	}
	type servedIssue struct {
		Architect servedView             `json:"architect"`
		Workers   map[string]servedClaim `json:"workers"`
		Claims    map[string]servedClaim `json:"claims"`
	}
	state := tmuxLocatorGenerationState()
	issue := state.Issues[tmuxLocatorGenerationIssue]
	token, worker := tmuxLocatorGenerationView(claim.RoleImplementer)
	issue.Workers = map[claim.Role]PhaseView{claim.RoleImplementer: {Claim: worker}}
	issue.Claims[token] = IssueClaimView{Role: claim.RoleImplementer, Claim: worker}
	state.Issues[tmuxLocatorGenerationIssue] = issue
	entry := entryNumber(tmuxLocatorGenerationContract)
	const operator = "192.0.2.1:41000"
	for _, contract := range []int{entry - 1, entry, DaemonAPIVersion()} {
		handler := stateServer(t, state, podClaims(0))
		var served struct {
			Issues map[string]servedIssue `json:"issues"`
		}
		if err := json.Unmarshal(stateStating(t, handler, operator, contract), &served); err != nil {
			t.Fatalf("decode the state at %d: %v", contract, err)
		}
		var record servedIssue
		if err := json.Unmarshal(recordOf(t, handler, operator, tmuxLocatorGenerationIssue, contract), &record); err != nil {
			t.Fatalf("decode the record at %d: %v", contract, err)
		}
		for route, issue := range map[string]servedIssue{"state": served.Issues[tmuxLocatorGenerationIssue], "record": record} {
			views := []servedView{issue.Architect}
			for _, held := range issue.Workers {
				views = append(views, held.Claim)
			}
			for _, held := range issue.Claims {
				views = append(views, held.Claim)
			}
			if len(views) != 4 {
				t.Fatalf("the %s at %d serves %d views, want the architect, the worker and the claim of each", route, contract, len(views))
			}
			for _, view := range views {
				pane := view.Locator.Tmux
				if generation, carried := pane["generation"]; pane["pane"] != "%12" || carried != (contract >= entry) ||
					carried && generation != float64(tmuxLocatorGeneration) {
					t.Errorf("the %s at %d serves the pane %v, want pane %%12 with generation %d: %t",
						route, contract, pane, tmuxLocatorGeneration, contract >= entry)
				}
			}
		}
		_, narrowings := stateNarrowedStating(t, state, operator, podClaims(0), contract)
		said := false
		for _, line := range narrowings {
			said = said || line.Dropped == droppedAt(t, entry)
		}
		if said != (contract < entry) {
			t.Errorf("a line saying the generation was dropped is written at %d = %v, want %v: %+v", contract, said, contract < entry, narrowings)
		}
	}
	for _, held := range []*runtime.Locator{issue.Architect.Locator, issue.Workers[claim.RoleImplementer].Claim.Locator} {
		if held.Tmux.Generation != tmuxLocatorGeneration {
			t.Fatal("the shaping wrote into the source state")
		}
	}
}
