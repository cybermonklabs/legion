package api

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  locatorOutsideTaskContract,
		states: func(*testing.T) []State { return []State{locatorOutsideTaskState()} },
		carry: func(state State) State {
			for key, issue := range state.Issues {
				changed, _ := withEachClaimView(issue, withOutsideTask)
				state.Issues[key] = changed
			}
			return state
		},
	})
}

func withOutsideTask(view ClaimView) ClaimView {
	if view.Locator == nil {
		return view
	}
	locator := *view.Locator
	locator.OutsideTask = true
	view.Locator = &locator
	return view
}

func locatorOutsideTaskClaim(role claim.Role) supervise.Claim {
	token, _ := claim.NewToken("legion", "LEGION-208", role)
	c := claimInPod(token, statePodUID, 0)
	locator := *c.Locator
	locator.OutsideTask = true
	c.Locator = &locator
	return c
}

func locatorOutsideTaskState() State {
	architect := locatorOutsideTaskClaim(claim.RoleArchitect)
	implementer := locatorOutsideTaskClaim(claim.RoleImplementer)
	architectView := ClaimViewOf(architect)
	return State{Issues: map[string]Issue{"LEGION-208": {
		Key: "LEGION-208", Phase: phase.Implementing, Architect: &architectView,
		Workers: map[claim.Role]PhaseView{claim.RoleImplementer: {Claim: ClaimViewOf(implementer)}},
		Claims: map[claim.Token]IssueClaimView{
			architect.Token:   {Role: claim.RoleArchitect, Claim: ClaimViewOf(architect)},
			implementer.Token: {Role: claim.RoleImplementer, Claim: ClaimViewOf(implementer)},
		},
	}}}
}

func servedOutsideTask(t *testing.T, view map[string]any) (value, carried bool) {
	t.Helper()
	locator, held := view["locator"].(map[string]any)
	if !held {
		t.Fatalf("a claim view carries no locator: %v", view)
	}
	outside, carried := locator["outsideTask"]
	if !carried {
		return false, false
	}
	value, isBool := outside.(bool)
	if !isBool {
		t.Fatalf("a claim view's locator carries outsideTask %v (%T), want a boolean", outside, outside)
	}
	return value, true
}

func TestAnOlderContractReceivesNoLocatorOutsideTask(t *testing.T) {
	t.Parallel()
	state := locatorOutsideTaskState()
	entry := entryNumber(locatorOutsideTaskContract)
	const operator = "192.0.2.1:41000"
	for _, contract := range []int{entry - 1, entry, DaemonAPIVersion()} {
		handler := stateServer(t, state, podClaims(0))
		for route, body := range map[string][]byte{
			"state":  stateStating(t, handler, operator, contract),
			"record": recordOf(t, handler, operator, "LEGION-208", contract),
		} {
			var object map[string]any
			if err := json.Unmarshal(body, &object); err != nil {
				t.Fatalf("decode the %s at %d: %v", route, contract, err)
			}
			if route == "state" {
				object = object["issues"].(map[string]any)["LEGION-208"].(map[string]any)
			}
			views := []map[string]any{
				object["architect"].(map[string]any),
				object["workers"].(map[string]any)["implementer"].(map[string]any)["claim"].(map[string]any),
			}
			claims, _ := object["claims"].(map[string]any)
			if len(claims) != 2 {
				t.Fatalf("the %s at %d serves the claim map %v, want the architect's and the implementer's views", route, contract, object["claims"])
			}
			for _, held := range claims {
				views = append(views, held.(map[string]any)["claim"].(map[string]any))
			}
			for _, view := range views {
				outside, carried := servedOutsideTask(t, view)
				if carried != (contract >= entry) {
					t.Errorf("the %s at %d carries outsideTask: %t, want %t", route, contract, carried, contract >= entry)
				}
				if carried && !outside {
					t.Errorf("the %s at %d carries outsideTask false, want true", route, contract)
				}
			}
		}
	}
	for _, contract := range []int{entry - 1, entry} {
		_, narrowings := stateNarrowedStating(t, state, operator, podClaims(0), contract)
		said := false
		for _, line := range narrowings {
			said = said || line.Dropped == droppedAt(t, entry)
		}
		if want := contract < entry; said != want {
			t.Errorf("a line saying the claim views' outsideTask was dropped is written at %d = %v, want %v: %+v",
				contract, said, want, narrowings)
		}
	}
	if !state.Issues["LEGION-208"].Architect.Locator.OutsideTask {
		t.Fatal("the shaping wrote into the source state")
	}
	for token, held := range state.Issues["LEGION-208"].Claims {
		if !held.Claim.Locator.OutsideTask {
			t.Fatalf("the shaping wrote into the source state's claim map view of %s", token)
		}
	}
}
