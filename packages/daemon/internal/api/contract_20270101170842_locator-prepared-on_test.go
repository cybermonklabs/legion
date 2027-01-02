package api

import (
	"bytes"
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const preparedLocatorIssue = "LEGION-254"

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  locatorPreparedOnContract,
		states: func(*testing.T) []State { return []State{preparedLocatorState()} },
		carry: func(state State) State {
			maps.Copy(state.Issues, preparedLocatorState().Issues)
			return state
		},
	})
}

func preparedLocatorState() State {
	view := func(role claim.Role) (claim.Token, ClaimView) {
		token, _ := claim.NewToken("legion", preparedLocatorIssue, role)
		c := claimInPod(token, statePodUID, 0)
		c.State, c.Generation = supervise.StateLaunching, 1
		c.Locator.Sandbox.Name = "legion-legion-legion-254"
		c.Locator.PreparedOn = &runtime.LauncherConnection{
			LauncherID: statePodUID, ConnectionID: "connection-1",
			PreparedAt: time.Date(2026, 9, 22, 9, 30, 0, 0, time.UTC),
		}
		return token, ClaimViewOf(c)
	}
	architectToken, architect := view(claim.RoleArchitect)
	workerToken, worker := view(claim.RoleImplementer)
	return State{
		Daemon:   DaemonInfo{Project: "legion"},
		Settings: Settings{WorkerBootTimeoutSeconds: 180},
		Issues: map[string]Issue{preparedLocatorIssue: {
			Key: preparedLocatorIssue, Phase: phase.Implementing, Status: "Implementing", Architect: &architect,
			Workers: map[claim.Role]PhaseView{claim.RoleImplementer: {Claim: worker}},
			Claims: map[claim.Token]IssueClaimView{
				architectToken: {Role: claim.RoleArchitect, Claim: architect},
				workerToken:    {Role: claim.RoleImplementer, Claim: worker},
			},
		}},
	}
}

func TestPreparedLocatorRespectsTheCallerContract(t *testing.T) {
	t.Parallel()
	state := preparedLocatorState()
	original := state.Issues[preparedLocatorIssue]
	preparation := *original.Architect.Locator.PreparedOn
	entry := entryNumber(locatorPreparedOnContract)
	const remote = "192.0.2.1:41000"
	handler := stateServer(t, state, podClaims(0))
	for _, contract := range []int{entry - 1, entry} {
		wantPrepared := contract >= entry
		stateBody := stateStating(t, handler, remote, contract)
		var gotState State
		if err := json.Unmarshal(stateBody, &gotState); err != nil {
			t.Fatal(err)
		}
		recordBody := recordOf(t, handler, remote, preparedLocatorIssue, contract)
		var gotIssue Issue
		if err := json.Unmarshal(recordBody, &gotIssue); err != nil {
			t.Fatal(err)
		}
		for _, got := range []struct {
			answer string
			body   []byte
			issue  Issue
		}{
			{"state", stateBody, gotState.Issues[preparedLocatorIssue]},
			{"issue record", recordBody, gotIssue},
		} {
			if bytes.Contains(got.body, []byte(`"preparedOn":`)) != wantPrepared {
				t.Errorf("%s carries preparedOn at contract %d, want presence %t", got.answer, contract, wantPrepared)
			}
			if got.issue.Architect == nil || len(got.issue.Workers) != 1 || len(got.issue.Claims) != 2 {
				t.Fatalf("%s at contract %d did not serve the fixture claims", got.answer, contract)
			}
			views := []ClaimView{*got.issue.Architect, got.issue.Workers[claim.RoleImplementer].Claim}
			for _, claim := range got.issue.Claims {
				views = append(views, claim.Claim)
			}
			for _, view := range views {
				if view.Locator == nil || view.Locator.Sandbox == nil {
					t.Fatalf("%s at contract %d dropped the Sandbox locator", got.answer, contract)
				}
				if at := view.Locator.PreparedOn; (at != nil) != wantPrepared || at != nil && *at != preparation {
					t.Errorf("%s at contract %d gave claim %s preparation %+v, want presence %t", got.answer, contract, view.Locator.Claim, at, wantPrepared)
				}
			}
		}
	}
	if original.Architect.Locator.PreparedOn == nil {
		t.Fatal("narrowing cleared preparation on the source locator")
	}
}
