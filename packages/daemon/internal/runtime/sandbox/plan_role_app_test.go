package sandbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func planOfTheRigsIssue(_ context.Context, issue string, role claim.Role) (appauth.Planned, error) {
	if issue != testTree {
		return appauth.Planned{}, nil
	}
	return map[claim.Role]appauth.Planned{
		"coder":  {Defines: true, Type: plan.TypeImplementation},
		"prober": {Defines: true, Type: plan.TypeTesting},
	}[role], nil
}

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
		g.store.claims = append(g.store.claims, supervise.Claim{Token: token, Project: testProject, Issue: testTree, Role: slot, Generation: 1})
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

func TestATickBuildsARoleOfAPlanWithTheRolesOfItsApp(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var built []claim.Role
	g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{"coder": "coder"}), withOptions(func(o *Options) {
		o.RoleApps.Plan = planOfTheRigsIssue
		o.GitHubBundles = appauth.BundlesOver(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			mu.Lock()
			built = append(built, role)
			mu.Unlock()
			if role == "coder" {
				return staticCredential(ctx, issue, claim.RoleImplementer, repo)
			}
			return staticCredential(ctx, issue, role, repo)
		}, o.RoleApps)
	}))
	name := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree)).Sandbox.Name
	g.spawn(testSpec(t, childToken, claim.RoleImplementer, "LEGION-209"))
	coder, err := claim.AgentToken(testProject, testTree, "coder")
	if err != nil {
		t.Fatal(err)
	}
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims, supervise.Claim{Token: coder, Project: testProject, Issue: testTree, Role: "coder", Generation: 1})
	g.store.mu.Unlock()
	secrets := g.kube.CoreV1().Secrets(testNamespace)
	secret := g.secret(roleSecretName(name, "coder"))
	if secret == nil {
		t.Fatalf("the pod %s has no coder Secret", name)
	}
	owner := string(secret.Data[GitHubDefaultKey])
	secret.Data[GitHubHostsKey(owner)] = []byte(ghconfig.Render("ghs_stale", "stale", staticCredentialExpiry).Hosts)
	if _, err := secrets.Update(g.ctx, secret, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	built = nil
	mu.Unlock()

	g.r.refreshGitHubCredentials(g.ctx)
	secret = g.secret(roleSecretName(name, "coder"))
	if token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(owner)]); err != nil || token != staticCredentialToken(claim.RoleImplementer) {
		t.Errorf("the coder Secret of %s holds %q (%v), want the implement App credential", name, token, err)
	}

	mu.Lock()
	defer mu.Unlock()
	implement := slices.DeleteFunc(slices.Clone(built), func(role claim.Role) bool { return role != "coder" && appOf(t, role) != appauth.Implement })
	if len(implement) != 1 {
		t.Errorf("the tick built the implement App's bundle for the roles %q, want one build for the coder's and the implementer's slots of both pods of the repository", implement)
	}
}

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
			failing.Store(tc.fails)
			again, err := g.r.Spawn(g.ctx, nextGeneration(first, 2))
			if !tc.fails {
				if err != nil || again.Sandbox == nil || again.Sandbox.PodUID != loc.Sandbox.PodUID {
					t.Fatalf("Spawn of generation 2 = %+v, %v, want it started in the kept pod %s", again.Sandbox, err, loc.Sandbox.PodUID)
				}
				return
			}
			if errors.Is(err, runtime.ErrAwaitsPodUpdate) || err == nil || !strings.Contains(err.Error(), "the store is down") {
				t.Fatalf("Spawn of generation 2 = %v, want the failed read's error, which is not runtime.ErrAwaitsPodUpdate", err)
			}
			if start := lastStart(t, g, coder); start.Generation != first.Generation {
				t.Errorf("the failed launch sent the coder's launcher generation %d's start, want generation %d's alone", start.Generation, first.Generation)
			}
		})
	}
}

func TestANumberedOnlyPlanSlotKeepsItsBrokerEnrollmentAndExchangeIdentity(t *testing.T) {
	t.Parallel()
	token, err := claim.AgentToken(testProject, testTree, "coder-2")
	if err != nil {
		t.Fatal(err)
	}
	g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{"coder-2": "coder"}),
		withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, planOfTheRigsIssue),
		withOptions(func(o *Options) { o.AgentSecrets = exchangeEnrolled() }))
	first := testSpec(t, token, "coder", testTree)
	first.PlanRole = true
	loc := g.spawn(first)
	pod := g.pod(loc.Sandbox.Name)
	if slices.Contains(builtRoles(pod.Spec), "coder") || !slices.Contains(builtRoles(pod.Spec), "coder-2") {
		t.Fatalf("the pod's slots = %v, want coder-2 with no coder", builtRoles(pod.Spec))
	}
	spec := nextGeneration(first, 2)
	spec.ResumeSessionFile = resumeSession
	again, err := g.r.Resume(g.ctx, &loc, spec)
	if err != nil || again.Sandbox == nil || again.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("Resume = %+v, %v, want the kept pod %s", again.Sandbox, err, loc.Sandbox.PodUID)
	}
	start := lastStart(t, g, token)
	env := startEnv(start)
	if start.Generation != 2 || !agentSecretsFlags(start, g.r) || env["AGENT_SECRETS_URL"] != g.r.agentSecrets.URL ||
		env[identityVariable] != "kubernetes" || env[tokenFileVariable] != AgentSecretsExchangeDir+"/"+AgentSecretsExchangeFile {
		t.Fatalf("the kept slot's start lost its broker or exchange identity: %+v", start)
	}
	if held := g.sandbox(loc.Sandbox.Name).Annotations[addressesAnnotation("coder-2")]; !strings.Contains(held, addressDigest(g.r.agentSecrets.URL)) {
		t.Fatalf("the slot's address record = %s, want the digest of its real broker URL %s", held, g.r.agentSecrets.URL)
	}
}

func TestAClaimSlotThatCannotBeResolvedLeavesTheSlotsOfThePlan(t *testing.T) {
	t.Parallel()
	errStoreDown := errors.New("the store is down")
	for _, tc := range []struct {
		name   string
		claims []claim.Agent
		slow   bool
		want   []claim.Role
	}{
		{name: "a claims read that uses up its bound", slow: true, want: []claim.Role{"coder-2"}},
		{name: "a claim-only role whose App cannot be read", claims: []claim.Agent{"coder-3", "prober-2"}, want: []claim.Role{"coder-2", "coder-3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var usedUp context.Context
			planned := func(ctx context.Context, issue string, role claim.Role) (appauth.Planned, error) {
				mu.Lock()
				expired := usedUp != nil && ctx == usedUp
				mu.Unlock()
				switch {
				case expired:
					return appauth.Planned{}, context.DeadlineExceeded
				case role == "prober":
					return appauth.Planned{}, errStoreDown
				}
				return planOfTheRigsIssue(ctx, issue, role)
			}
			g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{"coder-2": "coder"}),
				withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, planned))
			g.store.mu.Lock()
			for _, agent := range tc.claims {
				token, err := claim.AgentToken(testProject, testTree, agent)
				if err != nil {
					t.Fatal(err)
				}
				role, _, _ := strings.Cut(string(agent), "-")
				g.store.claims = append(g.store.claims, supervise.Claim{Token: token, Project: testProject, Tree: testTree, Issue: testTree,
					Role: claim.Role(role), State: supervise.StateLaunching, Generation: 1})
			}
			g.store.mu.Unlock()
			if tc.slow {
				g.store.onIssueClaims(func(ctx context.Context) error {
					mu.Lock()
					defer mu.Unlock()
					usedUp = ctx
					return context.DeadlineExceeded
				})
			}
			loc := g.spawn(testSpec(t, rootToken, claim.RoleArchitect, testTree))
			pod := g.pod(loc.Sandbox.Name)
			if pod == nil {
				t.Fatalf("the launch built no pod %s", loc.Sandbox.Name)
			}
			if got, want := builtRoles(pod.Spec), append(slices.Clone(claim.Roles), tc.want...); !slices.Equal(got, want) {
				t.Errorf("the pod's slots = %v, want %v: the plan's coder-2 whatever became of the claims' reads", got, want)
			}
		})
	}
}
