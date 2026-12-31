package requests

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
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

// TestCheckLaunchRefusesAnUnboundHumanTierGrantOfALaunchedPod: a grant whose request carries no
// launch binding, released to a Pod bob launched for ada, is refused ErrLaunchUnapproved when it
// holds a human-tier name, as where moveHeld carried a grant of ada's own Pod to it. An agent-tier
// grant, a Pod ada launched, an Engineering Pod and an enrollment with no managed recipient pass, and
// a binding of another Pod is refused podperson.ErrManagedPodImageChanged before any Pod read.
func TestCheckLaunchRefusesAnUnboundHumanTierGrantOfALaunchedPod(t *testing.T) {
	t.Parallel()
	const ada, bob = "ada@example.com", "bob@example.com"
	set := policytest.Current(t, memory.New(
		policytest.Secret("HUMAN_KEY", fixtureOperator, policy.TierHuman, "human-v1"),
		policytest.Secret("AGENT_KEY", fixtureOperator, policy.TierAgent, "agent-v1"),
	)).Get()
	launched := &podperson.Recipient{Owner: ada, Launcher: bob, PodUID: "pod-2"}
	for _, row := range []struct {
		name      string
		launch    *LaunchBinding
		recipient *podperson.Recipient
		names     []string
		want      error
	}{
		{name: "launched Pod, human tier, no binding", recipient: launched, names: []string{"AGENT_KEY", "HUMAN_KEY"}, want: ErrLaunchUnapproved},
		{name: "launched Pod, agent tier, no binding", recipient: launched, names: []string{"AGENT_KEY"}},
		{name: "owner's own Pod, human tier, no binding", recipient: &podperson.Recipient{Owner: ada, Launcher: ada}, names: []string{"HUMAN_KEY"}},
		{name: "Engineering Pod, human tier, no binding", recipient: &podperson.Recipient{Owner: ada, Launcher: bob,
			Engineering: podperson.EngineeringRecipient{Subject: "engineering"}}, names: []string{"HUMAN_KEY"}},
		{name: "no managed recipient, human tier, no binding", names: []string{"HUMAN_KEY"}},
		{name: "binding of another Pod", launch: &LaunchBinding{Launcher: bob, Owner: ada, PodUID: "pod-1"}, recipient: launched,
			names: []string{"HUMAN_KEY"}, want: podperson.ErrManagedPodImageChanged},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := (&Machine{}).checkLaunch(t.Context(), set, row.launch, row.recipient, row.names)
			if row.want == nil && err != nil || row.want != nil && !errors.Is(err, row.want) {
				t.Fatalf("checkLaunch = %v; want %v", err, row.want)
			}
			if row.want != nil && !errors.Is(err, podperson.ErrManagedPodImageChanged) {
				t.Fatalf("checkLaunch = %v; want a refusal callers answer as podperson.ErrManagedPodImageChanged", err)
			}
		})
	}
}
