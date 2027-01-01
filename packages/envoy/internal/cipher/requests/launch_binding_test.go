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
			err := (&Machine{}).checkLaunch(t.Context(), set, row.launch, row.recipient, row.names, false)
			if row.want == nil && err != nil || row.want != nil && !errors.Is(err, row.want) {
				t.Fatalf("checkLaunch = %v; want %v", err, row.want)
			}
			if row.want != nil && !errors.Is(err, podperson.ErrManagedPodImageChanged) {
				t.Fatalf("checkLaunch = %v; want a refusal callers answer as podperson.ErrManagedPodImageChanged", err)
			}
		})
	}
}

// TestLaunchNeedsOwnerIsOneRuleForARequestAndItsRelease: AGENT_PAT is agent tier and has a
// human-tier profile, AGENT_PAT_ADMIN. A Pod bob launched for ada that asks for AGENT_PAT, or for its
// agent-tier profile AGENT_PAT_READ, by its own name carries no launch binding, and each release of
// that grant passes without one: the human-tier profile nobody asked for counts for nothing. The same
// profile asked for through a github_app field (narrowed), which chooses among every profile of
// AGENT_PAT after the binding is read, carries one, and a release of its grant with none is refused
// ErrLaunchUnapproved, as is a grant of the human-tier profile by its own name. The release reads the
// names the grant was requested as (requestedAs), so launchNeedsOwner answers a release as it
// answered its request.
func TestLaunchNeedsOwnerIsOneRuleForARequestAndItsRelease(t *testing.T) {
	t.Parallel()
	const ada, bob = "ada@example.com", "bob@example.com"
	set := policytest.ProfiledCurrent(t, memory.New(
		policytest.Secret("AGENT_PAT", fixtureOperator, policy.TierAgent, "agent-v1"),
	), policytest.KindsFile(
		`{"name": "AGENT_PAT_READ", "source": "AGENT_PAT", "proxy": "github"}`,
		`{"name": "AGENT_PAT_ADMIN", "source": "AGENT_PAT", "proxy": "github", "tier": "human"}`,
	)).Get()
	for _, name := range []string{"AGENT_PAT", "AGENT_PAT_READ", "AGENT_PAT_ADMIN"} {
		if _, served := set.Secrets[name]; !served {
			t.Fatalf("%s was not served: %+v", name, set.Refused)
		}
	}
	if set.Secrets["AGENT_PAT"].Tier != policy.TierAgent || set.Secrets["AGENT_PAT_READ"].Tier != policy.TierAgent ||
		set.Secrets["AGENT_PAT_ADMIN"].Tier != policy.TierHuman || !slices.Contains(set.ProfilesOf("AGENT_PAT"), "AGENT_PAT_ADMIN") {
		t.Fatalf("the fixture needs an agent-tier AGENT_PAT and AGENT_PAT_READ beside a human-tier profile AGENT_PAT_ADMIN of AGENT_PAT; profiles %v", set.ProfilesOf("AGENT_PAT"))
	}
	launched := &podperson.Recipient{Owner: ada, Launcher: bob, PodUID: "pod-2"}
	for _, row := range []struct {
		name     string
		request  []string
		narrowed bool
		granted  []requestedSecret
		want     error
	}{
		{name: "agent-tier name with a human-tier profile, asked for by its own name", request: []string{"AGENT_PAT"},
			granted: []requestedSecret{{name: "AGENT_PAT"}}},
		{name: "agent-tier profile, asked for by its own name", request: []string{"AGENT_PAT_READ"},
			granted: []requestedSecret{{name: "AGENT_PAT_READ"}}},
		{name: "agent-tier profile a github_app field chose", request: []string{"AGENT_PAT"}, narrowed: true,
			granted: []requestedSecret{{name: "AGENT_PAT_READ", gitHubAppField: true}}, want: ErrLaunchUnapproved},
		{name: "human-tier profile, asked for by its own name", request: []string{"AGENT_PAT_ADMIN"},
			granted: []requestedSecret{{name: "AGENT_PAT_ADMIN"}}, want: ErrLaunchUnapproved},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if bound := launchNeedsOwner(set, row.request, row.narrowed); bound != (row.want != nil) {
				t.Fatalf("launchNeedsOwner(%v, narrowed=%t) = %t; want a request bound exactly where a release of its grant without a binding is refused", row.request, row.narrowed, bound)
			}
			names, narrowed := requestedAs(set, row.granted)
			if !slices.Equal(names, row.request) || narrowed != row.narrowed {
				t.Fatalf("requestedAs = %v, narrowed=%t; want the request's %v, narrowed=%t", names, narrowed, row.request, row.narrowed)
			}
			err := (&Machine{}).checkLaunch(t.Context(), set, nil, launched, names, narrowed)
			if row.want == nil && err != nil || row.want != nil && !errors.Is(err, row.want) {
				t.Fatalf("checkLaunch = %v; want %v", err, row.want)
			}
		})
	}
}
