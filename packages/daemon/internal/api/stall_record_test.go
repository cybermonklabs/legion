package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func stepsServed(t *testing.T, body []byte) (calls []string, views int) {
	t.Helper()
	for _, view := range claimViews(t, body) {
		views++
		step, carried := view["step"]
		if !carried {
			continue
		}
		step, ok := step.(map[string]any)
		if !ok {
			t.Fatalf("a claim view of %s carries a step that is no object: %v", body, view["step"])
		}
		call, _ := step.(map[string]any)["callId"].(string)
		calls = append(calls, call)
	}
	return calls, views
}

func TestTheStateRouteServesAPodItsPluginContractsStallRecord(t *testing.T) {
	t.Parallel()
	full := stateFrom(t, populatedState(t), "192.0.2.1:41000", podClaims(stallRecordContract))
	wantCalls, wantViews := stepsServed(t, full)
	if len(wantCalls) == 0 || wantViews == 0 {
		t.Fatalf("the fixture's state %s carries no claim view with a step record; this test proves nothing", full)
	}
	_, olderViews := stepsServed(t, withoutDeploymentRoleKeys(t, full))

	for _, tc := range []struct {
		name   string
		remote string
		claims []supervise.Claim
		stall  bool
		roles  bool
	}{
		{name: "a pod whose plugin is the contract before this one", remote: statePodAddr + ":41000", claims: podClaims(stallRecordContract - 1)},
		{name: "a pod below PodUpdateContract, below every one of them", remote: statePodAddr + ":41000", claims: podClaims(supervise.PodUpdateContract - 1)},
		{name: "the same pod asking over IPv6", remote: "[::ffff:" + statePodAddr + "]:41000", claims: podClaims(stallRecordContract - 1)},
		{name: "a pod at stallRecordContract", remote: statePodAddr + ":41000", claims: podClaims(stallRecordContract), stall: true},
		{name: "a pod whose claims record no contract", remote: statePodAddr + ":41000", claims: podClaims(0), stall: true, roles: true},
		{name: "a caller in no pod", remote: "192.0.2.1:41000", claims: podClaims(stallRecordContract - 1), stall: true, roles: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := stateFrom(t, populatedState(t), tc.remote, tc.claims)
			calls, views := stepsServed(t, body)
			if want := map[bool]int{true: wantViews, false: olderViews}[tc.roles]; views != want {
				t.Fatalf("the state %s carries %d claim views, want %d", body, views, want)
			}
			if !tc.stall {
				if len(calls) > 0 {
					t.Errorf("the state %s names the calls %v; the reader before stallRecordContract refuses the key", body, calls)
				}
				return
			}
			if len(calls) != len(wantCalls) {
				t.Errorf("the state %s names the calls %v, want the fixture's %v", body, calls, wantCalls)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheStateServedToAPodBeforeTheStallRecordContractLeavesTheNextCallersStateWhole(t *testing.T) {
	t.Parallel()
	handler := stateServer(t, populatedState(t), podClaims(stallRecordContract-1))

	behind := stateAsked(t, handler, statePodAddr+":41000")
	operator := stateAsked(t, handler, "192.0.2.1:41000")

	if calls, _ := stepsServed(t, behind); len(calls) > 0 {
		t.Fatalf("the pod before the contract was served the calls %v, want no step record: %s", calls, behind)
	}
	if calls, _ := stepsServed(t, operator); len(calls) == 0 {
		t.Fatalf("the operator after it was served %s, want the step records the source answered", operator)
	}
}

func TestTheOperatorsControllerClaimCarriesItsStepRecord(t *testing.T) {
	t.Parallel()
	startedAt := time.Date(2026, 9, 22, 9, 40, 2, 0, time.UTC)
	step := supervise.StepRecord{
		At:            startedAt,
		TurnStartedAt: startedAt.Add(-30 * time.Second),
		Tool:          "bash",
		CallID:        "toolu_ctl_9",
		ArgsBytes:     64,
		ArgsHash:      "1f05c8a3b6e2497d",
		StartedAt:     startedAt,
	}
	view := operatorView(supervise.Claim{
		Token: claim.ControllerToken("legion"), Role: claim.RoleController,
		State: supervise.StateWorking, Session: "ses_controller",
	}, step)

	if view.Step == nil {
		t.Fatalf("the operator's controller claim = %+v, want the record of the call it is in", view)
	}
	if view.Step.Tool != step.Tool || view.Step.CallID != step.CallID || view.Step.ArgsBytes != step.ArgsBytes ||
		view.Step.ArgsHash != step.ArgsHash || view.Step.EndedAt != nil {
		t.Fatalf("the controller's step = %+v, want the open %s call it names with its arguments measured", view.Step, step.Tool)
	}

	encoded, err := json.Marshal(OperatorClaims{Claims: []OperatorClaim{view}})
	if err != nil {
		t.Fatalf("marshal the operator claim list: %v", err)
	}
	for _, want := range []string{`"step":`, `"callId":"toolu_ctl_9"`, `"argsHash":"1f05c8a3b6e2497d"`} {
		if !strings.Contains(string(encoded), want) {
			t.Errorf("the operator claim list %s carries no %s", encoded, want)
		}
	}
}

func TestAClaimWhoseAgentHasNotSteppedCarriesNoRecord(t *testing.T) {
	t.Parallel()
	if view := StepViewOf(supervise.StepRecord{}); view != nil {
		t.Fatalf("StepViewOf(the zero record) = %+v, want nothing", view)
	}
	encoded, err := json.Marshal(ClaimView{Session: "ses_planner", State: "queued"})
	if err != nil {
		t.Fatalf("marshal the claim view: %v", err)
	}
	if strings.Contains(string(encoded), "step") {
		t.Fatalf("the claim view of an agent that has not stepped = %s, want no step key", encoded)
	}
}
