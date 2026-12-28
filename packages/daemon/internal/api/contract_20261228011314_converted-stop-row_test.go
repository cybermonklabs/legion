package api

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  convertedStopRowContract,
		states: func(*testing.T) []State { return []State{convertedStopRowState()} },
		carry: func(state State) State {
			for key, issue := range state.Issues {
				changed, _ := withEachClaimView(issue, withConvertedStopRow)
				state.Issues[key] = changed
			}
			return state
		},
	})
}

const convertedStopRow = 1001

func withConvertedStopRow(view ClaimView) ClaimView {
	view.ConvertedStopRow = convertedStopRow
	return view
}

func convertedStopRowClaim(role claim.Role) supervise.Claim {
	token, _ := claim.NewToken("legion", "LEGION-208", role)
	c := claimInPod(token, statePodUID, 0)
	c.State, c.Locator = supervise.StateQueued, nil
	c.LastStartRow, c.StoppedStartRow = 900, convertedStopRow
	return c
}

func convertedStopRowState() State {
	architect := convertedStopRowClaim(claim.RoleArchitect)
	implementer := convertedStopRowClaim(claim.RoleImplementer)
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

// A claim a converted stop fences carries its stop's row; one whose last start row passed that row,
// and one no stop released, carry none: the key says a stop holds the claim now.
func TestAClaimViewCarriesTheConvertedStopRowOnlyWhileTheStopFencesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		last, stopped int64
		want          int64
	}{
		{name: "fenced, no start handed since the stop", last: 900, stopped: convertedStopRow, want: convertedStopRow},
		{name: "fenced, the last start at the stop's own row", last: convertedStopRow, stopped: convertedStopRow, want: convertedStopRow},
		{name: "a start queued after the stop was handed over", last: convertedStopRow + 1, stopped: convertedStopRow},
		{name: "no stop released it", last: 900},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := convertedStopRowClaim(claim.RoleImplementer)
			c.LastStartRow, c.StoppedStartRow = tc.last, tc.stopped
			if got := ClaimViewOf(c).ConvertedStopRow; got != tc.want {
				t.Errorf("the state's claim view carries convertedStopRow %d, want %d", got, tc.want)
			}
			if got := operatorView(c, supervise.StepRecord{}).ConvertedStopRow; got != tc.want {
				t.Errorf("the operator's claim carries convertedStopRow %d, want %d", got, tc.want)
			}
		})
	}
}

func servedConvertedStopRow(view map[string]any) (float64, bool) {
	row, carried := view["convertedStopRow"]
	if !carried {
		return 0, false
	}
	number, _ := row.(float64)
	return number, true
}

func TestAnOlderContractReceivesNoConvertedStopRow(t *testing.T) {
	t.Parallel()
	state := convertedStopRowState()
	entry := entryNumber(convertedStopRowContract)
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
				row, carried := servedConvertedStopRow(view)
				if carried != (contract >= entry) {
					t.Errorf("the %s at %d carries convertedStopRow: %t, want %t", route, contract, carried, contract >= entry)
				}
				if carried && row != convertedStopRow {
					t.Errorf("the %s at %d carries convertedStopRow %v, want %d", route, contract, row, convertedStopRow)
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
			t.Errorf("a line saying the claim views' convertedStopRow was dropped is written at %d = %v, want %v: %+v",
				contract, said, want, narrowings)
		}
	}
	if state.Issues["LEGION-208"].Architect.ConvertedStopRow != convertedStopRow {
		t.Fatal("the shaping wrote into the source state")
	}
	for token, held := range state.Issues["LEGION-208"].Claims {
		if held.Claim.ConvertedStopRow != convertedStopRow {
			t.Fatalf("the shaping wrote into the source state's claim map view of %s", token)
		}
	}
}
