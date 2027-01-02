package sandbox

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func withFreePlaces(n int) rigOption {
	return withOptions(func(o *Options) { o.FreePlaces = n })
}

func podPlaceToken(t *testing.T, name claim.Agent) claim.Token {
	t.Helper()
	token, err := claim.AgentToken(testProject, testTree, name)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestAnAgentThatTheRunningPodLacksStartsInAFreePlace(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withFreePlaces(2))
	first := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	built := builtRoles(g.pod(first.Sandbox.Name).Spec)
	if want := append(slices.Clone(claim.Roles), "place-1", "place-2"); !slices.Equal(built, want) {
		t.Fatalf("the pod's slots = %v, want %v", built, want)
	}
	slots := g.r.IssuePodSlots(testTree)
	for _, name := range []claim.Agent{"architect", "reviewer", "place-1", "place-2"} {
		if !slices.Contains(slots, name) {
			t.Errorf("the live pod's slots = %v, want %s among them", slots, name)
		}
	}
	if got := g.r.IssuePodSlots("LEGION-7777"); got != nil {
		t.Errorf("the slots of an issue with no pod = %v, want none", got)
	}

	if _, err := g.r.Spawn(g.ctx, testSpec(t, podPlaceToken(t, "newcomer"), claim.RoleReviewer, testTree)); !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Fatalf("the start of an agent under a name that the pod lacks = %v, want %v", err, runtime.ErrAwaitsPodUpdate)
	}
	place := podPlaceToken(t, "place-1")
	loc := g.spawn(testSpec(t, place, claim.RoleReviewer, testTree))
	if loc.Sandbox.PodUID != first.Sandbox.PodUID {
		t.Errorf("the agent started in pod %s, want the running pod %s", loc.Sandbox.PodUID, first.Sandbox.PodUID)
	}
	if start := lastStart(t, g, place); start.Generation != 1 {
		t.Errorf("the place's launcher got the start of generation %d, want 1", start.Generation)
	}
	secret := g.secret(roleSecretName(first.Sandbox.Name, "place-1"))
	owner := string(secret.Data[GitHubDefaultKey])
	if token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(owner)]); err != nil || token != staticCredentialToken(claim.RoleReviewer) {
		t.Errorf("the place's gh files hold %q (%v), want the App of the role that runs there, %q", token, err, staticCredentialToken(claim.RoleReviewer))
	}
}

func TestANewPodKeepsTakenPlacesAndAddsFreeOnes(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withFreePlaces(2))
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims,
		supervise.Claim{Token: podPlaceToken(t, "place-1"), Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, State: supervise.StateIdle, Generation: 1},
		supervise.Claim{Token: podPlaceToken(t, "place-2"), Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, State: supervise.StateQueued, Over: true, Generation: 1})
	g.store.mu.Unlock()
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	if got, want := builtRoles(g.pod(loc.Sandbox.Name).Spec), append(slices.Clone(claim.Roles), "place-1", "place-3", "place-4"); !slices.Equal(got, want) {
		t.Errorf("the pod's slots = %v, want the place that an agent works in and two that no agent had, %v", got, want)
	}
}

func TestAnIssueAdoptsAWarmPodThatHasFreePlaces(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1, withFreePlaces(2))
	warm := g.awaitReadyGuests(1)[0]
	loc := g.spawn(workerSpec(t))
	if loc.Sandbox.Name != warm.Name {
		t.Fatalf("started in %s, want the adopted pod %s", loc.Sandbox.Name, warm.Name)
	}
	if built := builtRoles(g.pod(loc.Sandbox.Name).Spec); !slices.Contains(built, "place-1") || !slices.Contains(built, "place-2") {
		t.Errorf("the adopted pod's slots = %v, want place-1 and place-2 among them", built)
	}
}
