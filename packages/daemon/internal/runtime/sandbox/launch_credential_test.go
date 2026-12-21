package sandbox

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	waitLine      = "sandbox runtime: the start waits for its slot's gh files to hold its credential"
	keptWriteLine = "sandbox runtime: a launch wrote its slot's github credential"
)

func namedAppBundle(lease string) appauth.RoleCredential {
	return func(_ context.Context, _ string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		app, err := appauth.AppRoleFor(role, nil, appauth.Planned{})
		if err != nil {
			return ghconfig.Bundle{}, err
		}
		owner := strings.ToLower(repo.Owner())
		token := "ghs_" + string(app) + "_" + lease
		return ghconfig.Bundle{Default: owner, Dirs: map[string]ghconfig.Rendered{
			"acme": ghconfig.Render(token+"_read", string(app), staticCredentialExpiry),
			owner:  ghconfig.Render(token, string(app), staticCredentialExpiry),
		}}, nil
	}
}

func checkCredentialStart(t *testing.T, g *rig, name string, token claim.Token, generation uint64, hostsToken string) {
	t.Helper()
	start := lastStart(t, g, token)
	got := start.GitHubCredential
	if start.Generation != generation || got == nil || got.HostsFile != "sjawhar/hosts.yml" || got.TokenDigest != shimwire.GitHubTokenDigest(hostsToken) {
		t.Fatalf("generation %d names %+v, want generation %d and the slot token's digest", start.Generation, got, generation)
	}
	if wait := time.Duration(got.WaitMs) * time.Millisecond; wait <= 0 || wait > g.r.startBound(g.sandbox(name)) {
		t.Errorf("credential wait = %s, want a positive wait within the launch bound", wait)
	}
}

func TestOwnerSlotChecksCredentialBeforeDelivery(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
	}))
	var projected atomic.Value
	projected.Store(shimwire.GitHubTokenDigest("ghs_review_current"))
	g.credentialCheck = func(check shimwire.LauncherCredentialCheck) bool {
		return check.HostsFile == "sjawhar/hosts.yml" && check.TokenDigest == projected.Load().(string)
	}
	loc := g.spawn(rootSpec(t))
	if err := g.r.SlotHoldsCredential(g.ctx, loc, claim.RoleArchitect); err != nil {
		t.Fatalf("the live owner can read its default review App: %v", err)
	}
	const implement = "ghs_implement_current"
	if err := g.r.WriteSlotCredential(g.ctx, loc, claim.RoleImplementer, nil); err != nil {
		t.Fatalf("write the implement credential into the running owner's slot: %v", err)
	}
	if err := g.r.SlotHoldsCredential(g.ctx, loc, claim.RoleImplementer); !errors.Is(err, runtime.ErrSlotCredentialPending) {
		t.Fatalf("the Secret is updated but the projection still holds the review App: %v", err)
	}
	projected.Store(shimwire.GitHubTokenDigest(implement))
	if err := g.r.SlotHoldsCredential(g.ctx, loc, claim.RoleImplementer); err != nil {
		t.Fatalf("the live owner now reads the implement App: %v", err)
	}
	stale := loc
	at := *loc.Sandbox
	at.Generation++
	stale.Sandbox = &at
	if err := g.r.SlotHoldsCredential(g.ctx, stale, claim.RoleImplementer); !errors.Is(err, runtime.ErrSlotCredentialPending) {
		t.Fatalf("an unrelated incarnation used the running child's projection: %v", err)
	}
	if err := g.r.WriteSlotCredential(g.ctx, loc, claim.RoleArchitect, nil); err != nil {
		t.Fatalf("restore the owner's review App: %v", err)
	}
	if err := g.r.SlotHoldsCredential(g.ctx, loc, claim.RoleImplementer); !errors.Is(err, runtime.ErrSlotCredentialPending) {
		t.Fatalf("the retired implement credential still passes: %v", err)
	}
	projected.Store(shimwire.GitHubTokenDigest("ghs_review_current"))
	if err := g.r.SlotHoldsCredential(g.ctx, loc, claim.RoleArchitect); err != nil {
		t.Fatalf("the live owner can read the restored review App: %v", err)
	}
	withdrawn := func(context.Context) (bool, error) { return false, nil }
	if err := g.r.WriteSlotCredential(g.ctx, loc, claim.RoleImplementer, withdrawn); !errors.Is(err, runtime.ErrSlotCredentialPending) {
		t.Fatalf("a withdrawn act changed the live slot's Secret: %v", err)
	}
	if err := g.r.SlotHoldsCredential(g.ctx, loc, claim.RoleArchitect); err != nil {
		t.Fatalf("a withdrawn implementation displaced the review App: %v", err)
	}
}

// A same-role launch into the kept pod updates the slot before it sends the start. A start with
// the same token and role does not rewrite the Secret or log a second wait.
func TestALaunchIntoAKeptPodWritesItsSlotsCredentialAtOnce(t *testing.T) {
	t.Parallel()
	logs := &lockedLog{}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Log = slog.New(slog.NewTextHandler(logs, nil))
		o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
	}))
	root := g.spawn(rootSpec(t))
	if got := lastStart(t, g, rootToken).GitHubCredential; got != nil {
		t.Fatalf("the start that built the pod named %+v, want no wait", got)
	}
	name := root.Sandbox.Name
	slot := roleSecretName(name, claim.RoleTester)
	editSecret(g, slot, func(s *corev1.Secret) {
		s.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("ghs_stale"))
	})
	g.clearActions()
	spec := workerSpec(t)
	if loc := g.spawn(spec); loc.Sandbox.PodUID != root.Sandbox.PodUID {
		t.Fatalf("the launch started in pod %s, want %s", loc.Sandbox.PodUID, root.Sandbox.PodUID)
	}
	const token = "ghs_review_current"
	if got := slotHostsToken(t, g, name, spec.Role); got != token {
		t.Fatalf("the slot holds %q after launch, want %q", got, token)
	}
	if updates := secretUpdates(g.writes()); !slices.Equal(updates, []string{slot}) {
		t.Fatalf("the launch updated %v, want only %s", updates, slot)
	}
	if got := g.secret(slot).Annotations[launchedRoleAnnotation]; got != launchedRecord(spec.Generation, spec.Role) {
		t.Errorf("launch record = %q, want generation %d and role %s", got, spec.Generation, spec.Role)
	}
	checkCredentialStart(t, g, name, spec.Claim, spec.Generation, token)
	if lines := linesHolding(logs.String(), waitLine); len(lines) != 1 || !strings.Contains(lines[0], "slot=tester") || !strings.Contains(lines[0], "app=review") {
		t.Fatalf("wait lines = %q, want one naming the tester slot and review App", lines)
	}
	g.clearActions()
	spec.Generation++
	g.spawn(spec)
	if updates := secretUpdates(g.writes()); len(updates) != 0 {
		t.Errorf("the unchanged credential caused Secret updates: %v", updates)
	}
	checkCredentialStart(t, g, name, spec.Claim, spec.Generation, token)
	if lines := linesHolding(logs.String(), waitLine); len(lines) != 1 {
		t.Errorf("the unchanged credential caused a second wait log: %q", lines)
	}

	editSecret(g, slot, func(s *corev1.Secret) {
		s.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("ghs_review_previous"))
	})
	spec.Generation++
	g.spawn(spec)
	checkCredentialStart(t, g, name, spec.Claim, spec.Generation, token)
	if lines := linesHolding(logs.String(), waitLine); len(lines) != 2 || !strings.Contains(lines[1], "app=review") {
		t.Errorf("the changed token of the same App logged %q, want a second wait for review", lines)
	}
}

// A launch into a kept pod writes the review App's credential to the implementer slot when that
// agent runs a tester step. A second start keeps the credential, and a first start still names
// the digest if a refresh wrote the credential before it.
func TestALaunchOfAReroledClaimWritesItsSlotsCredentialAtOnce(t *testing.T) {
	t.Parallel()
	logs := &lockedLog{}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Log = slog.New(slog.NewTextHandler(logs, nil))
		o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
	}))
	root := g.spawn(rootSpec(t))
	if got := lastStart(t, g, rootToken).GitHubCredential; got != nil {
		t.Fatalf("the start that built the pod named %+v, want no wait", got)
	}
	name := root.Sandbox.Name
	spec := reroledSpec(t)
	slot := roleSecretName(name, claim.RoleImplementer)
	g.clearActions()
	if loc := g.spawn(spec); loc.Sandbox.PodUID != root.Sandbox.PodUID {
		t.Fatalf("the launch started in pod %s, want %s", loc.Sandbox.PodUID, root.Sandbox.PodUID)
	}
	const token = "ghs_review_current"
	if got := slotHostsToken(t, g, name, claim.RoleImplementer); got != token {
		t.Fatalf("the implementer slot holds %q after launch, want %q", got, token)
	}
	if updates := secretUpdates(g.writes()); !slices.Equal(updates, []string{slot}) {
		t.Fatalf("the launch updated %v, want only %s", updates, slot)
	}
	waits := func() []string { return linesHolding(logs.String(), waitLine) }
	checkCredentialStart(t, g, name, spec.Claim, spec.Generation, token)
	if lines := waits(); len(lines) != 1 || !strings.Contains(lines[0], "slot=implementer") || !strings.Contains(lines[0], "app=review") {
		t.Fatalf("wait lines = %q, want one naming the implementer slot and review App", lines)
	}
	writes := func() []string { return linesHolding(logs.String(), keptWriteLine) }
	writesAfterLaunch := writes()
	if len(writesAfterLaunch) != 1 || !strings.Contains(writesAfterLaunch[0], "slot=implementer") ||
		!strings.Contains(writesAfterLaunch[0], "role=tester") || !strings.Contains(writesAfterLaunch[0], "app=review") {
		t.Fatalf("credential writes = %q, want one for the implementer slot running as tester with the review App", writesAfterLaunch)
	}

	g.clearActions()
	spec.Generation++
	g.spawn(spec)
	if updates := secretUpdates(g.writes()); len(updates) != 0 {
		t.Errorf("the unchanged credential caused Secret updates: %v", updates)
	}
	checkCredentialStart(t, g, name, spec.Claim, spec.Generation, token)
	if lines := waits(); len(lines) != 1 {
		t.Fatalf("the unchanged credential caused a second wait log: %q", lines)
	}

	refreshed := testSpec(t, "legion-legion-legion-208-planner", claim.RoleTester, testTree)
	editSecret(g, roleSecretName(name, claim.RolePlanner), func(s *corev1.Secret) {
		s.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("ghs_stale"))
	})
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims, supervise.Claim{Token: refreshed.Claim, Project: testProject, Tree: testTree, Issue: testTree, Role: refreshed.Role})
	g.store.mu.Unlock()
	g.r.refreshGitHubCredentials(g.ctx)
	if got := slotHostsToken(t, g, name, claim.RolePlanner); got != token {
		t.Fatalf("the planner slot holds %q after the refresh, want %q", got, token)
	}
	g.spawn(refreshed)
	checkCredentialStart(t, g, name, refreshed.Claim, refreshed.Generation, token)
	if lines := waits(); len(lines) != 1 {
		t.Fatalf("wait lines after the refresher's write = %q, want no additional wait log", lines)
	}
	if lines := writes(); !slices.Equal(lines, writesAfterLaunch) {
		t.Fatalf("launches with a current credential logged %q, want only %q", lines, writesAfterLaunch)
	}
}

func TestALaunchIntoAKeptPodNamesNoCredentialToALauncherThatDoesNotWait(t *testing.T) {
	t.Parallel()
	logs := &lockedLog{}
	g := newRig(t, nil, func(g *rig, o *Options) {
		g.legacyCredentialHello = true
		o.Log = slog.New(slog.NewTextHandler(logs, nil))
		o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
	})
	root := g.spawn(rootSpec(t))
	g.clearActions()
	spec := workerSpec(t)
	if loc := g.spawn(spec); loc.Sandbox.PodUID != root.Sandbox.PodUID {
		t.Fatal("the launch did not keep the pod")
	}
	if credential := lastStart(t, g, spec.Claim).GitHubCredential; credential != nil {
		t.Fatalf("the start named %+v to a launcher that did not advertise the wait", credential)
	}
	if lines := linesHolding(logs.String(), waitLine); len(lines) != 0 {
		t.Errorf("the daemon logged a wait the launcher did not advertise: %q", lines)
	}
	if updates := secretUpdates(g.writes()); !slices.Equal(updates, []string{roleSecretName(root.Sandbox.Name, spec.Role)}) {
		t.Errorf("the launch wrote %v, want the tester slot's Secret even without a wait", updates)
	}
}

// A refresh cannot overwrite the token the launcher is waiting for, even if its read of the
// Secret preceded a launch that found its token already stored and therefore wrote nothing.
func TestARefreshLeavesTheSlotOfAKeptPodsLaunchOnTheStartsToken(t *testing.T) {
	t.Parallel()
	for _, early := range []bool{false, true} {
		name := "refresh begins during the wait"
		if early {
			name = "refresh reads the slot before the launch"
		}
		t.Run(name, func(t *testing.T) {
			var g *rig
			root := rootSpec(t)
			spec := root
			spec.Generation++
			lease, earlyLaunch := "first", false
			hold := make(chan struct{})
			release := sync.OnceFunc(func() { close(hold) })
			launched := make(chan error, 1)
			launch := func() {
				g.commandsMu.Lock()
				g.holdStart = hold
				g.commandsMu.Unlock()
				go func() { _, err := g.r.Spawn(g.ctx, spec); launched <- err }()
				testwait.WithinPolling(t, 10*time.Second, 5*time.Millisecond, "generation 2's start", func() bool {
					return slices.ContainsFunc(g.sent(spec.Claim), func(frame shimwire.Frame) bool {
						start, ok := frame.(shimwire.LauncherStart)
						return ok && start.Generation == spec.Generation
					})
				})
			}
			g = newRig(t, nil, withOptions(func(o *Options) {
				o.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
					if earlyLaunch && role == spec.Role {
						earlyLaunch = false
						launch()
						lease = "next"
					}
					return namedAppBundle(lease)(ctx, issue, role, repo)
				})
			}))
			t.Cleanup(release)
			pod := g.spawn(root).Sandbox.Name
			if early {
				earlyLaunch = true
			} else {
				launch()
				lease = "next"
			}
			g.r.refreshGitHubCredentials(g.ctx)
			if earlyLaunch {
				t.Fatal("the refresh never reached the launch barrier")
			}
			const first = "ghs_review_first"
			if start := lastStart(t, g, spec.Claim); start.Generation != spec.Generation || start.GitHubCredential == nil ||
				start.GitHubCredential.TokenDigest != shimwire.GitHubTokenDigest(first) {
				t.Fatalf("the start at generation %d names %+v, want generation %d and the first lease's digest", start.Generation, start.GitHubCredential, spec.Generation)
			}
			if got := slotHostsToken(t, g, pod, spec.Role); got != first {
				t.Fatalf("the refresh left %q while the launcher waits for %q", got, first)
			}
			release()
			if err := testwait.Receive(t, "the kept pod launch's result", launched); err != nil {
				t.Fatal(err)
			}
			g.r.refreshGitHubCredentials(g.ctx)
			if got := slotHostsToken(t, g, pod, spec.Role); got != "ghs_review_next" {
				t.Errorf("the next refresh left %q, want the new lease", got)
			}
		})
	}
}
