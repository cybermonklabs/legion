package sandbox

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// planOfTheRigsIssue is the plan in force of the rig's issue alone: coder, of the type
// implementation, and prober, of the type testing. Every other issue's plan defines no role.
func planOfTheRigsIssue(_ context.Context, issue string, role claim.Role) (appauth.Planned, error) {
	if issue != testTree {
		return appauth.Planned{}, nil
	}
	return map[claim.Role]appauth.Planned{
		"coder":  {Defines: true, Type: plan.TypeImplementation},
		"prober": {Defines: true, Type: plan.TypeTesting},
	}[role], nil
}

// The slot of an agent whose name is a role of the issue's plan holds the gh files of the App of
// that role's type, read on the slot's own issue: on the rig's issue, coder (implementation) holds
// the implement App's lease and prober (testing) the review App's, so a review step of the plan
// never acts as the App that wrote the change. The pod's build mints both slots for the agents'
// first steps, and the refresh, once a claim of each is stored, brings a slot whose files went
// stale back to its role's App, reading the issue off the slot's Secret.
func TestASlotOfARoleOfAPlanHoldsTheAppOfItsType(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{"coder": "coder", "prober": "prober"}),
		withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, planOfTheRigsIssue))
	name := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree)).Sandbox.Name
	want := map[claim.Role]string{"coder": "ghs_implement_", "prober": "ghs_review_"}
	held := func(when string) {
		t.Helper()
		for slot, prefix := range want {
			secret := g.secret(roleSecretName(name, slot))
			if secret == nil {
				t.Fatalf("%s, the Sandbox has no Secret of the slot %s", when, slot)
			}
			owner := string(secret.Data[GitHubDefaultKey])
			if token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(owner)]); err != nil || !strings.HasPrefix(token, prefix) {
				t.Errorf("%s, the %s Secret's %s hosts.yml holds %q (%v), want a token that begins %s", when, slot, owner, token, err, prefix)
			}
		}
	}
	held("after the pod's build")

	g.store.mu.Lock()
	for slot := range want {
		token, err := claim.AgentToken(testProject, testTree, claim.Agent(slot))
		if err != nil {
			t.Fatal(err)
		}
		g.store.claims = append(g.store.claims, supervise.Claim{Token: token, Issue: testTree, Role: slot, Generation: 1})
	}
	g.store.mu.Unlock()
	secrets := g.kube.CoreV1().Secrets(testNamespace)
	for slot := range want {
		secret := g.secret(roleSecretName(name, slot))
		owner := string(secret.Data[GitHubDefaultKey])
		secret.Data[GitHubHostsKey(owner)] = []byte(ghconfig.Render("ghs_stale", "stale", staticCredentialExpiry).Hosts)
		if _, err := secrets.Update(g.ctx, secret, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	g.r.refreshGitHubCredentials(g.ctx)
	held("after a refresh of the stale slots")
}

// A role of the deployment acts as one App on every issue whose plan does not define its name, so
// one tick builds its bundle once for the repository however many issue pods hold its slot
// (Options.RoleApps, appauth.NewBundles): the checker's slot in the pods of two issues of one
// repository is one build.
func TestATickBuildsARoleOfTheDeploymentOnceForEveryIssuePod(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	built := map[claim.Role][]string{}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.RoleApps.Deployed = appauth.DeploymentApps{"checker": appauth.Implement}
		o.GitHubCredential = appauth.CredentialOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			mu.Lock()
			built[role] = append(built[role], issue)
			mu.Unlock()
			if role == "checker" {
				return staticCredential(ctx, issue, claim.RoleImplementer, repo)
			}
			return staticCredential(ctx, issue, role, repo)
		})
	}))
	g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	g.spawn(testSpec(t, childToken, claim.RoleImplementer, "LEGION-209"))
	mu.Lock()
	clear(built)
	mu.Unlock()

	g.r.refreshGitHubCredentials(g.ctx)

	mu.Lock()
	defer mu.Unlock()
	if got := built["checker"]; len(got) != 1 {
		t.Errorf("the tick built the checker's bundle for the issues %q, want one build for both pods of the repository", got)
	}
}

// A read of the plan that fails while a launch judges the App its slot holds (slotAppChanges) is an
// error the launch retries, never a slot read as starting another App: that answer would hold the
// launch for the pod's update round, which a read that failed for a moment must not cost. The
// agent coder's slot holds the App of the plan's coder, read on the slot's own name; its claim,
// launched again as the implementer (a name of Legion's, whose App reads no plan), meets a plan
// that cannot be read for the slot's name. The control is the same launch with the plan readable,
// which starts in the kept pod: the implementer and the coder act as one App.
//
// The fault it guards: a failed read answered that the slot changes App, so the launch waited for
// the pod's update round.
func TestAFailedPlanReadOfTheAppASlotHoldsIsAnErrorAndNoWaitForTheRound(t *testing.T) {
	t.Parallel()
	coder := claim.Token("legion-legion-legion-208-coder")
	for _, tc := range []struct {
		name  string
		fails bool
	}{
		{"the plan cannot be read", true},
		{"the control: the plan reads", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failing := new(atomic.Bool)
			planned := func(ctx context.Context, issue string, role claim.Role) (appauth.Planned, error) {
				if failing.Load() {
					return appauth.Planned{}, errors.New("the store is down")
				}
				return planOfTheRigsIssue(ctx, issue, role)
			}
			g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{"coder": "coder"}),
				withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, planned))
			first := testSpec(t, coder, "coder", testTree)
			first.PlanRole = true
			loc := g.spawn(first)
			launcher := redialWaiting(t, g, coder, 0, false, false)
			failing.Store(tc.fails)
			again, err := g.r.Spawn(g.ctx, nextGeneration(testSpec(t, coder, claim.RoleImplementer, testTree), 2))
			if !tc.fails {
				if err != nil || again.Sandbox == nil || again.Sandbox.PodUID != loc.Sandbox.PodUID {
					t.Fatalf("Spawn of generation 2 as the implementer = %+v, %v, want it started in the kept pod %s", again.Sandbox, err, loc.Sandbox.PodUID)
				}
				return
			}
			if errors.Is(err, runtime.ErrAwaitsPodUpdate) || err == nil || !strings.Contains(err.Error(), "the store is down") {
				t.Fatalf("Spawn of generation 2 as the implementer = %v, want the failed read's error, which is not runtime.ErrAwaitsPodUpdate", err)
			}
			if got := launcher.commands(); got != "" {
				t.Errorf("the failed launch sent the coder's launcher %q, want nothing", got)
			}
		})
	}
}
