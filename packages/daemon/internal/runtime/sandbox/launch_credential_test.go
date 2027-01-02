package sandbox

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const (
	waitLine      = "sandbox runtime: the start waits for its slot's gh files to hold its credential"
	keptWriteLine = "sandbox runtime: a launch wrote its slot's github credential"
)

func namedAppBundle(lease string) appauth.RoleCredential {
	return func(_ context.Context, _ string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		app, err := appauth.AppRoleFor(role, appauth.Planned{})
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
	before := len(g.sent(spec.Claim))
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
	frames := g.sent(spec.Claim)[before:]
	start := slices.IndexFunc(frames, func(frame shimwire.Frame) bool {
		command, ok := frame.(shimwire.LauncherStart)
		return ok && command.Generation == spec.Generation
	})
	if start < 0 {
		t.Fatal("the kept pod's launcher received no start")
	}
	replays := 0
	for i, frame := range frames {
		replay, ok := frame.(shimwire.LauncherRefreshGitHub)
		if !ok {
			continue
		}
		replays++
		if i >= start {
			t.Fatalf("the credential update at frame %d must precede start at frame %d", i, start)
		}
		if got, err := ghconfig.TokenFromHosts([]byte(replay.GH["sjawhar/hosts.yml"])); err != nil || got != token {
			t.Fatalf("the tester update does not carry the new GitHub token: %v", err)
		}
	}
	if replays != 1 {
		t.Fatalf("the kept pod's launcher received %d credential updates, want one before start", replays)
	}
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

func TestOutsideWorkerCredentialsStayOnTheSourceRepositoryAcrossRefresh(t *testing.T) {
	t.Parallel()
	const source = "acme/source"
	leases := []string{"ghs_source_first", "ghs_source_second", "ghs_source_revoked"}
	leaseNumber := 0
	var loc runtime.Locator
	var revoked bool
	var duringMint func()
	var watchBroadMints bool
	var broadMints int
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOver(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			if watchBroadMints && role == claim.RoleTester {
				broadMints++
			}
			return staticCredential(ctx, issue, role, repo)
		}, appauth.RoleApps{
			OutsideTask: func(_ context.Context, got runtime.Locator) (*appauth.OutsideTaskLease, error) {
				if got.Claim != loc.Claim || got.Incarnation != loc.Incarnation || revoked {
					return nil, errors.New("the slot does not have the current original task")
				}
				return &appauth.OutsideTaskLease{
					Repository: ghrepo.MustParse(source), Role: claim.RoleTester,
				}, nil
			},
		})
		o.GitHubRepositoryCredential = func(_ context.Context, who appauth.RepositoryLeaseRole, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			if who.App != appauth.Review || who.Profile != "tester" || repo.String() != source {
				t.Errorf("credential request = %+v on %s, want the tester's App/profile on %s", who, repo, source)
			}
			token := leases[leaseNumber]
			if duringMint != nil {
				duringMint()
			}
			return ghconfig.Bundle{Default: "acme", Dirs: map[string]ghconfig.Rendered{
				"acme": ghconfig.Render(token, string(who.App), staticCredentialExpiry),
			}}, nil
		}
	}))
	root := g.spawn(rootSpec(t))
	name := roleSecretName(root.Sandbox.Name, claim.RoleTester)
	worker := workerSpec(t)
	worker.TaskScope = true
	worker.TaskRepositoryCredential = &runtime.TaskGitHubRole{App: "review", Profile: "tester"}
	worker.Repository = ghrepo.MustParse(source)
	l, err := g.r.prepare(worker)
	if err != nil {
		t.Fatal(err)
	}
	pod := g.pod(root.Sandbox.Name)
	verify := func(want string) {
		t.Helper()
		secret := g.secret(name)
		sourceToken, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey("acme")])
		if err != nil || sourceToken != want {
			t.Fatalf("the exact slot did not project its source credential: %v", err)
		}
		for dir := range secret.Data {
			if exposed, named := GitHubHostsDir(dir); named && exposed != "acme" {
				if got, err := ghconfig.TokenFromHosts(secret.Data[dir]); err == nil && got != want {
					t.Errorf("outside slot still exposes another credential at %s", exposed)
				}
			}
		}
	}
	start, _, release, err := g.r.writeLaunchCredential(g.ctx, pod, &l, true, time.Now().Add(time.Minute))
	release()
	if err != nil || start == nil || start.TokenDigest != shimwire.GitHubTokenDigest(leases[0]) {
		t.Fatalf("credential handoff did not wait for the scoped token: %v", err)
	}
	verify(leases[0])
	loc = g.r.locatorFor(worker.Claim, worker.Role, pod.UID, worker.Generation)
	loc.OutsideTask = true
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims, supervise.Claim{
		Token: worker.Claim, Project: testProject, Tree: testTree, Issue: testTree, Role: worker.Role,
		Generation: worker.Generation, Locator: &loc,
	})
	g.store.mu.Unlock()
	leaseNumber++
	g.r.refreshGitHubCredentials(g.ctx)
	verify(leases[1])
	secrets := g.r.kube.CoreV1().Secrets(g.r.namespace)
	held := g.secret(name)
	record := held.Annotations[launchedRoleAnnotation]
	updateRecord := func(value string) {
		t.Helper()
		secret := g.secret(name).DeepCopy()
		secret.Annotations[launchedRoleAnnotation] = value
		if _, err := secrets.Update(g.ctx, secret, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	updateRecord(launchedRecord(worker.Generation, worker.Role))
	watchBroadMints = true
	g.r.refreshGitHubCredentials(g.ctx)
	watchBroadMints = false
	if broadMints != 0 {
		t.Fatalf("missing scope let the outside slot request %d broader credentials", broadMints)
	}
	verify(leases[1])
	updateRecord(record)
	duringMint = func() {
		revoked = true
		duringMint = nil
	}
	leaseNumber++
	g.r.refreshGitHubCredentials(g.ctx)
	verify(leases[1])
	if !revoked {
		t.Fatal("the refresh did not reach the repository-only mint")
	}
	g.r.refreshGitHubCredentials(g.ctx)
	verify(leases[1])
	if got := slotHostsToken(t, g, root.Sandbox.Name, claim.RoleArchitect); got != staticCredentialToken(claim.RoleArchitect) {
		t.Fatal("the outside worker changed the architect's ordinary GitHub credential")
	}
	ordinary := workerSpec(t)
	ordinary.Generation++
	l, err = g.r.prepare(ordinary)
	if err != nil {
		t.Fatal(err)
	}
	_, _, release, err = g.r.writeLaunchCredential(g.ctx, pod, &l, true, time.Now().Add(time.Minute))
	release()
	if err != nil {
		t.Fatal(err)
	}
	if got := slotHostsToken(t, g, root.Sandbox.Name, claim.RoleTester); got != staticCredentialToken(claim.RoleTester) {
		t.Fatal("the next ordinary worker inherited the previous task's GitHub credential")
	}
}

func TestOutsideSpawnKeepsTheSelectedTeamPodAndItsArchitect(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubRepositoryCredential = func(_ context.Context, role appauth.RepositoryLeaseRole, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			if repo.String() != "acme/source" || role.App != appauth.Review {
				t.Errorf("launch requested the wrong source role credential: %v %s", role, repo)
			}
			return ghconfig.Bundle{Default: "acme", Dirs: map[string]ghconfig.Rendered{
				"acme": ghconfig.Render("ghs_task_source", string(role.App), staticCredentialExpiry),
			}}, nil
		}
	}))
	architect := g.spawn(rootSpec(t))
	worker := workerSpec(t)
	worker.TaskScope, worker.TaskPodUID = true, architect.Sandbox.PodUID
	worker.Repository = ghrepo.MustParse("acme/source")
	worker.TaskRepositoryCredential = &runtime.TaskGitHubRole{App: "review", Profile: "tester"}
	var bound runtime.Locator
	worker.PrepareTaskPodStart = func(_ context.Context, loc runtime.Locator) error {
		bound = loc
		return nil
	}
	loc := g.spawn(worker)
	if loc.Sandbox.PodUID != architect.Sandbox.PodUID || bound.Claim != worker.Claim || bound.Incarnation != loc.Incarnation {
		t.Fatalf("placed worker = %+v, reserved worker = %+v, architect = %+v", loc, bound, architect)
	}
	start := lastStart(t, g, worker.Claim)
	if env := startEnv(start); env[workspace.TaskRepositoryVariable] != "acme/source" || env["LEGION_WORKSPACE"] == "" {
		t.Fatalf("the selected slot did not receive its workspace inputs: %+v", env)
	}
	if old, err := g.r.Probe(g.ctx, architect); err != nil || old.Kind != runtime.Alive {
		t.Fatalf("outside launch interrupted the team architect: %v, %v", old.Kind, err)
	}
	busy := worker
	busy.Generation++
	busy.PrepareTaskPodStart = func(context.Context, runtime.Locator) error {
		t.Error("a busy slot reached process reservation")
		return nil
	}
	if _, err := g.r.Spawn(g.ctx, busy); !errors.Is(err, runtime.ErrTaskPodHeld) {
		t.Fatalf("outside spawn into the same occupied slot = %v, want a placement hold", err)
	}
	if last := lastStart(t, g, worker.Claim); last.Generation != worker.Generation {
		t.Fatalf("busy slot received another start at generation %d", last.Generation)
	}
}

func TestLocalOwnerReviewReservesTheSelectedRoleBeforeItsStart(t *testing.T) {
	t.Parallel()
	refused := errors.New("the exact review lost its launch")
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{name: "bind the exact role", want: "start 1"},
		{name: "a refused binding sends no start", err: refused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil)
			original := g.spawn(workerSpec(t))
			spec := rootSpec(t)
			spec.TaskScope, spec.ReviewTask = true, new(true)
			g.launcher(spec.Claim)
			var prepared []runtime.Locator
			spec.PrepareTaskPodStart = func(_ context.Context, loc runtime.Locator) error {
				prepared = append(prepared, loc)
				if commandsOf(g.sent(spec.Claim)) != "" {
					t.Error("the launcher started before the task bound its role")
				}
				return tc.err
			}
			loc, err := g.r.Spawn(g.ctx, spec)
			if !errors.Is(err, tc.err) || tc.err != nil && !errors.Is(err, runtime.ErrTaskPreparation) {
				t.Fatalf("spawn = %v, want %v", err, tc.err)
			}
			if commands := commandsOf(g.sent(spec.Claim)); commands != tc.want ||
				len(prepared) != 1 || prepared[0].Sandbox == nil || prepared[0].Claim != spec.Claim ||
				prepared[0].Sandbox.Generation != spec.Generation || prepared[0].Sandbox.PodUID != original.Sandbox.PodUID {
				t.Fatalf("start commands = %q, prepared = %+v, want %q and one binding for %s generation %d",
					commands, prepared, tc.want, spec.Claim, spec.Generation)
			}
			if tc.err == nil && (loc.Sandbox == nil || prepared[0].Sandbox.PodUID != loc.Sandbox.PodUID ||
				prepared[0].Incarnation != loc.Incarnation) {
				t.Fatalf("reserved role = %+v, started role = %+v", prepared[0], loc)
			}
		})
	}
}

type refusedLaunchWriteDeadline struct {
	net.Conn
	err   error
	armed *atomic.Bool
}

func (c refusedLaunchWriteDeadline) SetWriteDeadline(when time.Time) error {
	if c.armed.Load() {
		return c.err
	}
	return c.Conn.SetWriteDeadline(when)
}

func TestNativeTaskRechecksItsPodAfterLaunchConfirmation(t *testing.T) {
	t.Parallel()
	deadlineRefused := errors.New("the launcher write deadline could not be set")
	for _, change := range []string{"unchanged", "pod deleting", "sandbox deleting", "launcher closed", "write deadline refused"} {
		t.Run(change, func(t *testing.T) {
			var refuseDeadline atomic.Bool
			spec := workerSpec(t)
			g := newRig(t, nil, func(g *rig, o *Options) {
				o.BootTimeout = 3 * time.Second
				g.wrapLauncherConn = func(token claim.Token, conn net.Conn) net.Conn {
					if token != spec.Claim {
						return conn
					}
					return refusedLaunchWriteDeadline{Conn: conn, err: deadlineRefused, armed: &refuseDeadline}
				}
			})
			original := g.spawn(rootSpec(t))
			spec.TaskScope, spec.ReviewTask = true, new(true)
			g.launcher(spec.Claim)
			var prepared runtime.Locator
			spec.PrepareTaskPodStart = func(_ context.Context, loc runtime.Locator) error {
				prepared = loc
				switch change {
				case "pod deleting":
					g.update(g.pod(loc.Sandbox.Name), func(pod *corev1.Pod) {
						now := metav1.Now()
						pod.DeletionTimestamp = &now
					})
				case "sandbox deleting":
					object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, loc.Sandbox.Name)
					if err != nil {
						return err
					}
					s := object.(*unstructured.Unstructured).DeepCopy()
					now := metav1.Now()
					s.SetDeletionTimestamp(&now)
					s.SetResourceVersion(nextRigVersion())
					return g.dyn.Tracker().Update(sandboxGVR, s, testNamespace)
				case "launcher closed":
					session := launcherSessionOf(g, spec.Claim)
					if session == nil {
						t.Fatal("the selected launcher was not connected at confirmation")
					}
					session.Close()
				case "write deadline refused":
					refuseDeadline.Store(true)
				}
				return nil
			}
			loc, err := g.r.Spawn(g.ctx, spec)
			if prepared.Sandbox == nil || prepared.Claim != spec.Claim || prepared.Sandbox.PodUID != original.Sandbox.PodUID {
				t.Fatalf("the test never prepared the task's exact process: %+v, %v", prepared, err)
			}
			starts := startsSent(g, spec.Claim, 0)
			if change == "unchanged" {
				if err != nil || len(starts) != 1 || loc.Sandbox == nil || loc.Sandbox.PodUID != prepared.Sandbox.PodUID {
					t.Fatalf("unchanged selected Pod start: locator %+v, frames %v, error %v", loc, starts, err)
				}
				return
			}
			if change == "write deadline refused" && !errors.Is(err, deadlineRefused) {
				t.Fatalf("the launcher did not reach the injected write-deadline failure: %v", err)
			}
			if len(starts) != 0 || loc.Sandbox != nil || !errors.Is(err, runtime.ErrTaskPreparation) {
				t.Fatalf("want a definite refusal before Start after %s, got locator %+v, %d Start frames and error %v",
					change, loc, len(starts), err)
			}
		})
	}
}

func TestAnArchitectStoppedWhileItsPodPreparesSendsNoStartFrame(t *testing.T) {
	t.Parallel()
	stop := errors.New("the architect lost its admission while its pod prepared")
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{name: "a stopped issue sends no command", err: stop},
		{name: "the same eligible issue starts once", want: "start 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil)
			spec := rootSpec(t)
			g.launcher(spec.Claim)
			checks := 0
			spec.CheckProcessStart = func(_ context.Context) error {
				checks++
				if len(g.requests()) == 0 || commandsOf(g.sent(spec.Claim)) != "" {
					t.Error("the check must run after pod provision and before the first launcher command")
				}
				return tc.err
			}
			_, err := g.r.Spawn(g.ctx, spec)
			if !errors.Is(err, tc.err) {
				t.Fatalf("spawn = %v, want %v", err, tc.err)
			}
			if got := commandsOf(g.sent(spec.Claim)); got != tc.want || checks != 1 {
				t.Fatalf("the architect received %q with %d final checks, want %q and one check", got, checks, tc.want)
			}
		})
	}
}

func TestArchitectStopBeforeAuthenticatedStart(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := rootSpec(t)
	g.launcher(spec.Claim)
	var checked, finished bool
	var revoke func(context.Context) (bool, error)
	spec.CheckProcessStart = func(context.Context) error {
		checked = true
		return nil
	}
	spec.OrderProcessStart = func(_ context.Context, issue string, cut func(context.Context) (bool, error)) (runtime.FinishProcessStart, error) {
		if issue != spec.Issue || !checked || cut == nil {
			t.Fatalf("the start of %s did not register after its callback", issue)
		}
		revoke = cut
		return func(unknown func(context.Context) error) { finished = unknown == nil }, nil
	}
	g.r.launchers.beforeStart = func(ctx context.Context, _ claim.Token) {
		if revoked, err := revoke(ctx); !revoked || err != nil {
			t.Fatalf("stop before the authenticated write = %t, %v", revoked, err)
		}
	}
	if _, err := g.r.Spawn(g.ctx, spec); !errors.Is(err, runtime.ErrProcessStartStopped) || !finished {
		t.Fatalf("spawn = %v, confirmed refusal = %t", err, finished)
	}
	if got := commandsOf(g.sent(spec.Claim)); got != "" {
		t.Fatalf("the launcher received %q for a start that was never issued", got)
	}
}

func TestProjectReleaseCancellationBeforeStartWriteProvesNoProcessStarted(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	spec := rootSpec(t)
	g.launcher(spec.Claim)
	ctx, cancel := context.WithCancel(g.ctx)
	defer cancel()
	var ordered, finished bool
	spec.OrderProcessStart = func(context.Context, string, func(context.Context) (bool, error)) (runtime.FinishProcessStart, error) {
		ordered = true
		return func(unresolved func(context.Context) error) { finished = unresolved == nil }, nil
	}
	g.r.launchers.beforeStart = func(context.Context, claim.Token) {
		if !ordered {
			t.Fatal("the Start reached the write before the release ordered it")
		}
		cancel()
	}
	_, err := g.r.Spawn(ctx, spec)
	if got := commandsOf(g.sent(spec.Claim)); strings.Contains(got, "start ") {
		t.Errorf("the launcher received %q after the project-release context was canceled before the write", got)
	}
	if !errors.Is(err, context.Canceled) || !errors.Is(err, runtime.ErrNoProcessStarted) || !finished {
		t.Fatalf("spawn = %v, settled = %t, want cancellation with proof that no process started", err, finished)
	}
}

func TestUnansweredArchitectStartNeedsItsGenerationStop(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	spec := rootSpec(t)
	g.spawn(spec)
	dropLauncher(t, g, spec.Claim)
	lost := redial(t, g, spec.Claim, 0, true)
	spec = nextGeneration(spec, 2)
	var settle func(context.Context) error
	spec.OrderProcessStart = func(context.Context, string, func(context.Context) (bool, error)) (runtime.FinishProcessStart, error) {
		return func(retry func(context.Context) error) { settle = retry }, nil
	}
	done := awaitLaunch(t, spawnAsync(g, spec))
	if got := lost.commands(); got != "start 2" || done.err == nil || settle == nil {
		t.Fatalf("the disconnected launcher got %q, launch = %v, unresolved = %t", got, done.err, settle != nil)
	}
	again := redial(t, g, spec.Claim, 2, false)
	if err := settle(g.ctx); err != nil {
		t.Fatal(err)
	}
	if got := again.commands(); got != "stop 2" {
		t.Fatalf("reconnected launcher got %q, want only the unanswered generation stopped", got)
	}
}
