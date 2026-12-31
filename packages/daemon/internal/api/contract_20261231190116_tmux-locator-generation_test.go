package api

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  tmuxLocatorGenerationContract,
		states: func(*testing.T) []State { return []State{tmuxLocatorGenerationState()} },
		carry: func(state State) State {
			for key, issue := range state.Issues {
				changed, _ := withEachClaimView(issue, withTmuxGeneration)
				state.Issues[key] = changed
			}
			return state
		},
	})
}

const tmuxLocatorGeneration = 3

func withTmuxGeneration(view ClaimView) ClaimView {
	if view.Locator == nil || view.Locator.Tmux == nil {
		return view
	}
	locator := *view.Locator
	pane := *locator.Tmux
	pane.Generation = tmuxLocatorGeneration
	locator.Tmux = &pane
	view.Locator = &locator
	return view
}

func tmuxLocatorGenerationState() State {
	token, _ := claim.NewToken("legion", "LEGION-208", claim.RoleArchitect)
	view := withTmuxGeneration(ClaimViewOf(supervise.Claim{Token: token, State: supervise.StateReady, Locator: &runtime.Locator{
		Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "31881:9442101",
		Tmux: &runtime.TmuxLocator{Window: "@4", Pane: "%12"},
	}}))
	return State{Issues: map[string]Issue{"LEGION-208": {
		Key: "LEGION-208", Phase: phase.Implementing, Architect: &view,
		Claims: map[claim.Token]IssueClaimView{token: {Role: claim.RoleArchitect, Claim: view}},
	}}}
}

func TestAnOlderContractReceivesNoTmuxLocatorGeneration(t *testing.T) {
	t.Parallel()
	state := tmuxLocatorGenerationState()
	entry := entryNumber(tmuxLocatorGenerationContract)
	const operator = "192.0.2.1:41000"
	for _, contract := range []int{entry - 1, entry, DaemonAPIVersion()} {
		handler := stateServer(t, state, podClaims(0))
		var served State
		if err := json.Unmarshal(stateStating(t, handler, operator, contract), &served); err != nil {
			t.Fatalf("decode the state at %d: %v", contract, err)
		}
		var record Issue
		if err := json.Unmarshal(recordOf(t, handler, operator, "LEGION-208", contract), &record); err != nil {
			t.Fatalf("decode the record at %d: %v", contract, err)
		}
		want := uint64(0)
		if contract >= entry {
			want = tmuxLocatorGeneration
		}
		for route, issue := range map[string]Issue{"state": served.Issues["LEGION-208"], "record": record} {
			if issue.Architect == nil || len(issue.Claims) != 1 {
				t.Fatalf("the %s at %d serves the architect %+v and the claims %+v, want the one claim in both", route, contract, issue.Architect, issue.Claims)
			}
			views := []ClaimView{*issue.Architect}
			for _, held := range issue.Claims {
				views = append(views, held.Claim)
			}
			for _, view := range views {
				if pane := view.Locator.Tmux; pane.Pane != "%12" || pane.Generation != want {
					t.Errorf("the %s at %d serves the pane %+v, want %%12 of generation %d (0 is no key)", route, contract, *pane, want)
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
	if state.Issues["LEGION-208"].Architect.Locator.Tmux.Generation != tmuxLocatorGeneration {
		t.Fatal("the shaping wrote into the source state")
	}
}
