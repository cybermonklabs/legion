package requests

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// TestHoldForOwnerLeavesAHumanTierSecretToThePodsOwner: for a Pod bob launched for ada, a
// human-tier name waits on ada alone. A request that would wait on anyone waits on ada, so bob
// cannot approve it; one that ada approves keeps its approver; one that another person approves,
// or that the policy grants without a person, is denied ReasonOwnerApprovesLaunch. An agent-tier
// name is left as the policy decided it, and only a request still waiting on ada for a
// human-tier name carries the binding.
func TestHoldForOwnerLeavesAHumanTierSecretToThePodsOwner(t *testing.T) {
	t.Parallel()
	const ada, bob = "ada@example.com", "bob@example.com"
	set := policytest.Current(t, memory.New(
		policytest.Secret("HUMAN_KEY", fixtureOperator, policy.TierHuman, "human-v1"),
		policytest.Secret("AGENT_KEY", fixtureOperator, policy.TierAgent, "agent-v1"),
	)).Get()
	launch := &LaunchBinding{Launcher: bob, Owner: ada}
	for _, row := range []struct {
		name         string
		decisions    []SecretDecision
		state        string
		approver     string
		wantHeld     bool
		wantState    string
		wantApprover string
		wantDenied   []string
	}{
		{name: "the owner approves", decisions: []SecretDecision{{Name: "HUMAN_KEY", Decision: policy.Approval}}, state: "pending", approver: ada,
			wantHeld: true, wantState: "pending", wantApprover: ada},
		{name: "anyone approves", decisions: []SecretDecision{{Name: "HUMAN_KEY", Decision: policy.Approval}}, state: "pending", approver: record.AnyoneApprover,
			wantHeld: true, wantState: "pending", wantApprover: ada},
		{name: "the launcher approves", decisions: []SecretDecision{{Name: "HUMAN_KEY", Decision: policy.Approval}}, state: "pending", approver: bob,
			wantState: "denied", wantApprover: bob, wantDenied: []string{"HUMAN_KEY"}},
		{name: "granted without a person", decisions: []SecretDecision{{Name: "HUMAN_KEY", Decision: policy.Automatic}}, state: "granted",
			wantState: "denied", wantDenied: []string{"HUMAN_KEY"}},
		{name: "agent tier only", decisions: []SecretDecision{{Name: "AGENT_KEY", Decision: policy.Automatic}}, state: "granted",
			wantState: "granted"},
		{name: "agent tier waiting on anyone", decisions: []SecretDecision{{Name: "AGENT_KEY", Decision: policy.Approval}}, state: "pending", approver: record.AnyoneApprover,
			wantState: "pending", wantApprover: record.AnyoneApprover},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := evaluation{decisions: slices.Clone(row.decisions), state: row.state, approver: row.approver}
			held := holdForOwner(set, &e, launch)
			var denied []string
			for _, d := range e.decisions {
				if d.Decision == policy.Deny {
					denied = append(denied, d.Name)
				}
			}
			if held != row.wantHeld || e.state != row.wantState || e.approver != row.wantApprover || !slices.Equal(denied, row.wantDenied) {
				t.Fatalf("holdForOwner = held %v, state %q, approver %q, denied %q; want %v, %q, %q, %q",
					held, e.state, e.approver, denied, row.wantHeld, row.wantState, row.wantApprover, row.wantDenied)
			}
			for _, d := range e.denials {
				if d.reason != ReasonOwnerApprovesLaunch {
					t.Errorf("denial of %s says %q; want ReasonOwnerApprovesLaunch", d.name, d.reason)
				}
			}
		})
	}
}
