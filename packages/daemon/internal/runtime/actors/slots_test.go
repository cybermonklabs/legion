package actors

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// An issue actor adds a plan agent's slot to its live launcher. After the actor runs, the plan
// names the agent reviewer-2, whose role names a GitHub App, and its spawn sends an adoption that
// names the actor's slots and reviewer-2, whose launcher takes the start. The plan's agent
// stranger-1, whose role the plan does not define, gets no slot: its spawn is refused. The control
// is a spawn that takes only the issue's roles: the spawn of reviewer-2 is refused.
func TestAnIssueActorAddsAPlanAgentsSlotToItsLiveLauncher(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var planned map[claim.Agent]claim.Role
	g := newRig(t, func(o *Options) {
		o.IssueRoles = []claim.Role{claim.RoleArchitect, claim.RoleImplementer}
		o.PlanAgents = func(context.Context, string) (map[claim.Agent]claim.Role, error) {
			mu.Lock()
			defer mu.Unlock()
			return maps.Clone(planned), nil
		}
	})
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleArchitect, 1)); err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	mu.Lock()
	planned = map[claim.Agent]claim.Role{"reviewer-2": claim.RoleReviewer, "stranger-1": "stranger"}
	mu.Unlock()
	agent := g.spec(testIssue, claim.RoleReviewer, 1)
	agent.Claim = g.claimOf(testIssue, "reviewer-2")
	if _, err := g.r.Spawn(g.ctx, agent); err != nil {
		t.Fatalf("the spawn of the plan agent reviewer-2 = %v, want its slot added to the live actor", err)
	}
	adoptions := g.adoptionsOf(owner.UID)
	if len(adoptions) < 2 {
		t.Fatalf("the actor took %d adoptions, want its first and the one that adds reviewer-2", len(adoptions))
	}
	if first := slices.Sorted(maps.Keys(adoptions[0].Roles)); !slices.Equal(first, []string{"architect", "implementer"}) {
		t.Errorf("the first adoption names %v, want the issue's roles", first)
	}
	if last := slices.Sorted(maps.Keys(adoptions[len(adoptions)-1].Roles)); !slices.Equal(last, []string{"architect", "implementer", "reviewer-2"}) {
		t.Errorf("the last adoption names %v, want the issue's roles and reviewer-2, and not stranger-1", last)
	}
	if _, started := g.launcherStart(agent.Claim, 1); !started {
		t.Error("the launcher of slot reviewer-2 took no start of generation 1")
	}
	stranger := g.spec(testIssue, claim.RoleReviewer, 1)
	stranger.Claim, stranger.Role = g.claimOf(testIssue, "stranger-1"), "stranger"
	if _, err := g.r.Spawn(g.ctx, stranger); err == nil || !strings.Contains(err.Error(), "none of the slots") {
		t.Errorf("the spawn of stranger-1 = %v, want a refusal: its role names no App, so the actor adds no slot for it", err)
	}
}

// After a daemon restart, an actor's launcher names in its hello each slot it serves, and the
// runtime keeps them. Its next adoption names the served slot auditor-9, which no plan agent or
// claim holds, and a role hello of auditor-9 is taken, as when the role reconnects. The controls are
// an adoption of the computed slots alone, which the launcher refuses, and a resolver that takes
// only the issue's roles, which refuses the hello.
func TestAnActorsAdoptionKeepsEachSlotItsLauncherNamesInItsHello(t *testing.T) {
	t.Parallel()
	g := newRig(t, func(o *Options) {
		o.IssueRoles = []claim.Role{claim.RoleArchitect}
	})
	g.adoptedRoles = []string{"architect", "auditor-9"}
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleArchitect, 1)); err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	if adoptions := g.adoptionsOf(owner.UID); len(adoptions) == 0 || !slices.Equal(slices.Sorted(maps.Keys(adoptions[0].Roles)), []string{"architect", "auditor-9"}) {
		t.Errorf("the adoptions are %+v, want one naming architect and the served auditor-9", adoptions)
	}
	actor := substrate.Actor{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}
	token := g.issuer.actorToken(t, actor, g.actors.LauncherAudience())
	if _, refusal := g.hello(shimwire.LauncherHello{Token: token, Sandbox: actor.Name, PodUID: actor.UID, Role: "auditor-9",
		LauncherID: "role-auditor-9-again", ActivationUID: owner.Activation, CredentialWait: true}); refusal != "" {
		t.Errorf("the role hello of the served slot auditor-9 was refused: %s", refusal)
	}
}

func (g *rig) adoptionsOf(uid string) []shimwire.LauncherAdopt {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.adoptions[uid])
}
