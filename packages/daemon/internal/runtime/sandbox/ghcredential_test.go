package sandbox

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// secretUpdates are the Secret updates among writes, by name.
func secretUpdates(writes []action) []string {
	var names []string
	for _, w := range writes {
		if w.verb == "update" && w.resource == "secrets" {
			names = append(names, w.name)
		}
	}
	return names
}

// secretReadsByName counts Secret gets by name among the runtime's requests.
func secretReadsByName(requests []action) map[string]int {
	reads := map[string]int{}
	for _, request := range requests {
		if request.verb == "get" && request.resource == "secrets" {
			reads[request.name]++
		}
	}
	return reads
}

// linesHolding are the lines of logged that hold text.
func linesHolding(logged, text string) []string {
	var held []string
	for _, line := range strings.Split(logged, "\n") {
		if strings.Contains(line, text) {
			held = append(held, line)
		}
	}
	return held
}

// The implementer slot has a stored tester claim. Its bundle follows that claim both at
// build and at refresh. With the same owner directories, the change of App causes no drift.
func TestASlotsGhFilesFollowItsClaimsRole(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
	}))
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims,
		supervise.Claim{Token: deploymentImplementer, Project: testProject, Role: claim.RoleTester, Issue: testTree},
		supervise.Claim{Token: otherToken, Project: testProject, Role: claim.RoleReviewer, Issue: testTree})
	g.store.mu.Unlock()
	name := g.spawn(rootSpec(t)).Sandbox.Name
	want := "ghs_review_current"
	if got := slotHostsToken(t, g, name, claim.RoleImplementer); got != want {
		t.Fatalf("build put %q in the implementer slot, want the stored tester role's %q", got, want)
	}
	secret := roleSecretName(name, claim.RoleImplementer)
	editSecret(g, secret, func(s *corev1.Secret) {
		s.Data[GitHubHostsKey(string(s.Data[GitHubDefaultKey]))] = []byte(ghconfig.Hosts("ghs_stale"))
	})
	g.r.refreshGitHubCredentials(g.ctx)
	for _, slot := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer, claim.RoleArchitect} {
		if got := slotHostsToken(t, g, name, slot); got != want {
			t.Errorf("refresh left %q in the %s slot, want %q", got, slot, want)
		}
	}
	if pod := g.r.storedPod(name); pod == nil {
		t.Fatalf("pod %s not in store", name)
	} else if moved := g.r.driftedInPod(pod, claim.RoleImplementer); len(moved) != 0 {
		t.Fatalf("the slot drifted after its App changed: %+v", moved)
	}
}

// The refresher brings a live pod's role Secrets to the current render of each role's credential
// for the default owner its Secret records, and touches nothing else, the controller's included: a
// Secret whose owners' hosts.yml are already the render is not written, one another Sandbox owns is
// skipped, one that records no default is logged and left, and a rewrite changes the stale owner's
// two gh keys alone — the other owner's, the default, the launcher token and the annotations the
// binding wrote stay — and is logged naming the sandbox, the role, its App, the lease's expiry and
// the owner it rewrote.
func TestTheRefresherRewritesOnlyTheOwnersWhoseGhFilesAreStale(t *testing.T) {
	t.Parallel()
	logs := &lockedLog{}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}))
	g.spawn(rootSpec(t))
	g.spawn(controllerSpec(t))
	issue, controller := SandboxName(rootToken), SandboxName(controllerToken)
	stale, foreign := roleSecretName(issue, claim.RoleTester), roleSecretName(issue, claim.RoleReviewer)
	unrecorded := roleSecretName(issue, claim.RolePlanner)
	editSecret(g, stale, func(s *corev1.Secret) { s.Data[GitHubHostsKey("acme")] = []byte(ghconfig.Hosts("ghs_stale_lease")) })
	editSecret(g, foreign, func(s *corev1.Secret) {
		s.Data[GitHubHostsKey("acme")] = []byte(ghconfig.Hosts("ghs_stale_lease"))
		s.OwnerReferences[0].UID = "uid-another-sandbox"
	})
	editSecret(g, unrecorded, func(s *corev1.Secret) {
		s.Data[GitHubHostsKey("acme")] = []byte(ghconfig.Hosts("ghs_stale_lease"))
		delete(s.Data, GitHubDefaultKey)
	})
	before := g.secret(stale).DeepCopy()
	g.clearActions()

	g.r.refreshGitHubCredentials(g.ctx)

	if updated := secretUpdates(g.writes()); !slices.Equal(updated, []string{stale}) {
		t.Fatalf("the refresher updated %v, want %s alone", updated, stale)
	}
	after := g.secret(stale)
	if token, err := ghconfig.TokenFromHosts(after.Data[GitHubHostsKey("acme")]); err != nil || token != staticOwnerToken(claim.RoleTester, "acme") {
		t.Errorf("the tester's acme hosts.yml holds %q (%v), want %q", token, err, staticOwnerToken(claim.RoleTester, "acme"))
	}
	if string(after.Data[GitHubConfigKey("acme")]) != ghconfig.Config {
		t.Errorf("the tester's acme config.yml is %q, want %q", after.Data[GitHubConfigKey("acme")], ghconfig.Config)
	}
	for _, key := range []string{LauncherTokenFile, GitHubDefaultKey, GitHubHostsKey("sjawhar"), GitHubConfigKey("sjawhar")} {
		if !slices.Equal(after.Data[key], before.Data[key]) {
			t.Errorf("the refresher changed the tester's %s", key)
		}
	}
	if len(after.Data) != 8 {
		t.Errorf("the tester's Secret holds %v, want the launcher token, the default, the bundle's renames, the trusted list and two owners' two gh files", slices.Sorted(maps.Keys(after.Data)))
	}
	if !maps.Equal(after.Annotations, before.Annotations) || before.Annotations[launcherPodUIDAnnotation] == "" || before.Annotations[annotationIssue] != testTree {
		t.Errorf("the refresher left annotations %v, want the binding's %v kept", after.Annotations, before.Annotations)
	}
	if kept := g.secret(foreign); string(kept.Data[GitHubHostsKey("acme")]) != ghconfig.Hosts("ghs_stale_lease") {
		t.Errorf("the refresher rewrote %s, which another Sandbox owns", foreign)
	}
	if kept := g.secret(unrecorded); string(kept.Data[GitHubHostsKey("acme")]) != ghconfig.Hosts("ghs_stale_lease") {
		t.Errorf("the refresher rewrote %s, which records no default owner", unrecorded)
	}
	if secret := g.secret(roleSecretName(controller, claim.RoleController)); len(secret.Data) != 8 || string(secret.Data[GitHubDefaultKey]) != "sjawhar" {
		t.Errorf("the controller's Secret holds %v, want the launcher token, the default sjawhar, the bundle's renames, the trusted list and the review App's gh files of both owners",
			slices.Sorted(maps.Keys(secret.Data)))
	}
	var refreshed, failed []string
	for _, line := range strings.Split(logs.String(), "\n") {
		switch {
		case strings.Contains(line, "github credential refreshed"):
			refreshed = append(refreshed, line)
		case strings.Contains(line, "github credential refresh failed"):
			failed = append(failed, line)
		}
	}
	if len(refreshed) != 1 {
		t.Fatalf("the runtime logged %d refreshed credentials %q, want the tester's alone", len(refreshed), refreshed)
	}
	for _, want := range []string{"sandbox=" + issue, "role=" + string(claim.RoleTester), "app=" + string(appauth.Review), "expiresAt=2026-10-08T13:00:00", "dirs=[acme]"} {
		if !strings.Contains(refreshed[0], want) {
			t.Errorf("the runtime logged %q, want %q in it", refreshed[0], want)
		}
	}
	if len(failed) != 1 || !strings.Contains(failed[0], "role="+string(claim.RolePlanner)) || !strings.Contains(failed[0], GitHubDefaultKey) {
		t.Errorf("the runtime logged failures %q, want the planner's alone, naming %s", failed, GitHubDefaultKey)
	}
}

// A lease the daemon re-minted reaches every role of every live pod on the next tick, the
// controller's included: each role's Secret is rewritten to its own App's new tokens, every
// owner's. A role whose render fails keeps its last files, logged, while the roles of the
// pod's other App are refreshed.
//
// The stand-in answers by App role and repository, as the walk's memo does when its source does
// not distinguish roles within an App. The implement App's failure leaves its roles unchanged,
// while the review App and the controller receive fresh leases for both owners.
func TestTheRefresherFollowsAReMintedLeaseIntoEveryRolesSecret(t *testing.T) {
	t.Parallel()
	var lease atomic.Pointer[string]
	first, second := "first", "second"
	lease.Store(&first)
	var refuse atomic.Bool
	logs := &lockedLog{}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
		credential := func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			if refuse.Load() {
				app, err := appauth.AppRoleFor(role, nil, appauth.Planned{})
				if err != nil {
					return ghconfig.Bundle{}, err
				}
				if app == appauth.Implement {
					return ghconfig.Bundle{}, errors.New("no installation token: GitHub is down")
				}
			}
			return namedAppBundle(*lease.Load())(ctx, issue, role, repo)
		}
		o.GitHubBundles = appauth.BundlesOf(credential)
		// The controller receives read-only leases for both installations.
		o.ControllerCredential = func(_ context.Context, defaultOwner string) (ghconfig.Bundle, error) {
			if defaultOwner == "" {
				defaultOwner = "sjawhar"
			}
			dirs := make(map[string]ghconfig.Rendered, 2)
			for _, owner := range []string{"acme", "sjawhar"} {
				token := "ghs_review_" + *lease.Load() + "_read_" + owner
				dirs[owner] = ghconfig.Render(token, string(appauth.Review), staticCredentialExpiry)
			}
			return ghconfig.Bundle{Default: defaultOwner, Dirs: dirs}, nil
		}
	}))
	g.spawn(rootSpec(t))
	g.spawn(controllerSpec(t))
	issue := SandboxName(rootToken)
	g.clearActions()

	g.r.refreshGitHubCredentials(g.ctx)
	if updated := secretUpdates(g.writes()); len(updated) != 0 {
		t.Fatalf("the refresher updated %v while every Secret held the current render", updated)
	}

	lease.Store(&second)
	refuse.Store(true)
	g.r.refreshGitHubCredentials(g.ctx)
	want := []string{roleSecretName(SandboxName(controllerToken), claim.RoleController)}
	for _, role := range claim.Roles {
		if appOf(t, role) == appauth.Review {
			want = append(want, roleSecretName(issue, role))
		}
	}
	if updated := secretUpdates(g.writes()); !slices.Equal(slices.Sorted(slices.Values(updated)), slices.Sorted(slices.Values(want))) {
		t.Fatalf("the refresher updated %v, want the Secrets of the pod's review-App roles and the controller's: %v", updated, want)
	}
	for _, role := range claim.Roles {
		secret := g.secret(roleSecretName(issue, role))
		lease := second
		if appOf(t, role) == appauth.Implement {
			lease = first
		}
		app := string(appOf(t, role))
		for owner, expected := range map[string]string{"sjawhar": "ghs_" + app + "_" + lease, "acme": "ghs_" + app + "_" + lease + "_read"} {
			if token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(owner)]); err != nil || token != expected {
				t.Errorf("%s's %s hosts.yml holds %q (%v), want %q", role, owner, token, err, expected)
			}
		}
	}
	secret := g.secret(roleSecretName(SandboxName(controllerToken), claim.RoleController))
	for _, owner := range []string{"sjawhar", "acme"} {
		want := "ghs_review_second_read_" + owner
		if token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(owner)]); err != nil || token != want {
			t.Errorf("the controller's %s hosts.yml holds %q (%v), want the read lease %q", owner, token, err, want)
		}
	}
	logged := logs.String()
	if !strings.Contains(logged, "github credential refresh failed") || !strings.Contains(logged, "role="+string(claim.RoleMerger)) {
		t.Errorf("the runtime logged %q, want the merger's failed refresh named", logged)
	}
	if strings.Contains(logged, "holds no directory for the Secret's default owner") {
		t.Errorf("the runtime logged %q, want the controller's default owner refreshed", logged)
	}
}

// One tick builds one gh bundle per App role and repository, however many of the pod's roles
// run as that App (appauth.Bundles): a bundle is that pair and no more, and each build opens
// with a live read of every page of its App's installations under a fresh JWT
// (appauth.GitHubCredential), so a six-role issue pod asking for six cost four of those reads
// for nothing. The memo is the tick's own: the next tick builds afresh, which is what a
// bundle's directories must rest on (INFRA-2543 R2). A build that fails is kept by nothing, so
// the tick's next role of that App asks again and fails naming itself.
func TestATickBuildsOneBundlePerAppRoleAndRepository(t *testing.T) {
	t.Parallel()
	var built sync.Map
	var fail atomic.Bool
	logs := &lockedLog{}
	count := func(app appauth.AppRole) int {
		asked, _ := built.LoadOrStore(app, new(atomic.Int64))
		return int(asked.(*atomic.Int64).Load())
	}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
		o.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			app, err := appauth.AppRoleFor(role, nil, appauth.Planned{})
			if err != nil {
				return ghconfig.Bundle{}, err
			}
			asked, _ := built.LoadOrStore(app, new(atomic.Int64))
			asked.(*atomic.Int64).Add(1)
			if fail.Load() && app == appauth.Implement {
				return ghconfig.Bundle{}, errors.New("no installation token: GitHub is down")
			}
			return staticCredential(ctx, issue, role, repo)
		})
	}))
	g.spawn(rootSpec(t))
	built.Clear()

	g.r.refreshGitHubCredentials(g.ctx)
	if implement, review := count(appauth.Implement), count(appauth.Review); implement != 1 || review != 1 {
		t.Fatalf("the tick built %d implement and %d review bundles for the pod's six roles, want one each", implement, review)
	}

	built.Clear()
	g.r.refreshGitHubCredentials(g.ctx)
	if implement, review := count(appauth.Implement), count(appauth.Review); implement != 1 || review != 1 {
		t.Fatalf("the next tick built %d implement and %d review bundles, want it to read GitHub afresh, once per App", implement, review)
	}

	// A failure is memoised by nothing: both roles of the implement App ask, and each is logged
	// under its own name.
	built.Clear()
	fail.Store(true)
	g.r.refreshGitHubCredentials(g.ctx)
	if implement := count(appauth.Implement); implement != 2 {
		t.Fatalf("the tick asked the failing App %d times, want once for each of its two roles", implement)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleMerger} {
		if !strings.Contains(logs.String(), "role="+string(role)) {
			t.Errorf("the runtime logged %q, want the failure of %s named", logs.String(), role)
		}
	}
}

// A controller's bundle is asked for by owner at its launch and at every refresh
// (Options.ControllerCredential), so a project that gains an owner sorting before the one its
// Secret records still refreshes it for that owner: the controller works no repository, and a
// bundle asked for by repository takes its default from the first owner the project serves,
// which would be another owner than the one the pod's GH_CONFIG_DIR was fixed at. Asked for by
// the recorded owner, the bundle is built around the directory the pod reads, the one a mint
// may not leave out (appauth's mintBundle), and the recorded default stays as the launch wrote
// it.
func TestAControllerIsRefreshedForTheOwnerItsSecretRecords(t *testing.T) {
	t.Parallel()
	var gained atomic.Bool
	// asked is the owner the controller's bundle was last asked for: none by its launch, and
	// the recorded one by its refresh, which is what this test holds the tick to.
	var asked atomic.Pointer[string]
	asked.Store(new(string))
	logs := &lockedLog{}
	app := string(appOf(t, claim.RoleController))
	// The project served sjawhar alone when the controller's pod was launched, and has since
	// gained acme, which sorts before it.
	bundle := func(dflt string) ghconfig.Bundle {
		rendered := ghconfig.Bundle{Default: dflt, Dirs: map[string]ghconfig.Rendered{
			"sjawhar": ghconfig.Render("ghs_review_read_sjawhar", app, staticCredentialExpiry),
		}}
		if gained.Load() {
			rendered.Dirs["acme"] = ghconfig.Render("ghs_review_read_acme", app, staticCredentialExpiry)
		}
		return rendered
	}
	first := func() string {
		if gained.Load() {
			return "acme"
		}
		return "sjawhar"
	}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
		o.GitHubBundles = appauth.BundlesOf(func(_ context.Context, _ string, _ claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			owner := strings.ToLower(repo.Owner())
			if owner == "" {
				owner = first()
			}
			return bundle(owner), nil
		})
		o.ControllerCredential = func(_ context.Context, defaultOwner string) (ghconfig.Bundle, error) {
			asked.Store(&defaultOwner)
			if defaultOwner == "" {
				defaultOwner = first()
			}
			return bundle(defaultOwner), nil
		}
	}))
	g.spawn(controllerSpec(t))
	name := roleSecretName(SandboxName(controllerToken), claim.RoleController)
	if recorded := string(g.secret(name).Data[GitHubDefaultKey]); recorded != "sjawhar" {
		t.Fatalf("the controller's Secret records the default %q, want the one owner its launch served, sjawhar", recorded)
	}
	gained.Store(true)
	if asked, _ := g.r.newGitHubBundles().Bundle(g.ctx, "", claim.RoleController, ghrepo.Repository{}); asked.Default != "acme" {
		t.Fatalf("a bundle asked for by repository defaults to %q, want the project's new first owner acme, which the Secret does not record", asked.Default)
	}
	g.clearActions()

	g.r.refreshGitHubCredentials(g.ctx)

	if updated := secretUpdates(g.writes()); !slices.Equal(updated, []string{name}) {
		t.Fatalf("the refresher updated %v, want the controller's Secret %s", updated, name)
	}
	if owner := *asked.Load(); owner != "sjawhar" {
		t.Errorf("the refresh asked the controller's bundle for the owner %q, want sjawhar, the owner its Secret records", owner)
	}
	secret := g.secret(name)
	if string(secret.Data[GitHubDefaultKey]) != "sjawhar" {
		t.Errorf("the refresher wrote the default %q, want the recorded sjawhar untouched", secret.Data[GitHubDefaultKey])
	}
	if token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey("acme")]); err != nil || token != "ghs_review_read_acme" {
		t.Errorf("the controller's acme hosts.yml holds %q (%v), want the new owner's read token", token, err)
	}
	if logged := logs.String(); strings.Contains(logged, "github credential refresh failed") {
		t.Errorf("the runtime logged %q, want the controller refreshed rather than refused", logged)
	}
}

// A write the API server refuses as a conflict — a launch bound the Secret to its new pod between
// the refresher's read and its write — is retried once on a fresh read, so the binding's annotation
// and the new gh files both land.
func TestTheRefresherRetriesAConflictedWriteOnce(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.spawn(rootSpec(t))
	issue := SandboxName(rootToken)
	stale := roleSecretName(issue, claim.RoleArchitect)
	editSecret(g, stale, func(s *corev1.Secret) { s.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("ghs_stale_lease")) })
	var conflicted atomic.Bool
	g.kube.PrependReactor("update", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		secret := a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret)
		if secret.Name == stale && conflicted.CompareAndSwap(false, true) {
			editSecret(g, stale, func(s *corev1.Secret) { s.Annotations["legion.dev/test-bound"] = "between" })
			return true, nil, apierrors.NewConflict(corev1.Resource("secrets"), stale, errors.New("the object has been modified"))
		}
		return false, nil, nil
	})
	g.clearActions()

	g.r.refreshGitHubCredentials(g.ctx)

	// The rig records a request once the conflict reactor has let it through, so the refused write
	// is the reactor's own evidence and the retry the one recorded update.
	if updated := secretUpdates(g.writes()); !conflicted.Load() || !slices.Equal(updated, []string{stale}) {
		t.Fatalf("the refresher's recorded updates were %v after a conflict served: %t; want one retry of %s", updated, conflicted.Load(), stale)
	}
	after := g.secret(stale)
	if token, err := ghconfig.TokenFromHosts(after.Data[GitHubHostsKey("sjawhar")]); err != nil || token != staticCredentialToken(claim.RoleArchitect) {
		t.Errorf("the architect's hosts.yml holds %q (%v), want %q", token, err, staticCredentialToken(claim.RoleArchitect))
	}
	if after.Annotations["legion.dev/test-bound"] != "between" {
		t.Errorf("the retry wrote over the annotation written between read and write: %v", after.Annotations)
	}
}

// A pod that is not live is not refreshed: one whose phase is past Running, or one being deleted,
// runs its launchers no more, so its Secrets are left as they are.
func TestTheRefresherLeavesAPodThatIsNotLiveAlone(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(*corev1.Pod){
		"a succeeded pod":   func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded },
		"a failed pod":      func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed },
		"a terminating pod": func(p *corev1.Pod) { now := metav1.Now(); p.DeletionTimestamp = &now },
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			g.spawn(rootSpec(t))
			issue := SandboxName(rootToken)
			stale := roleSecretName(issue, claim.RolePlanner)
			editSecret(g, stale, func(s *corev1.Secret) { s.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("ghs_stale_lease")) })
			g.update(g.pod(issue), edit)
			g.eventually("the store to hold the pod as edited", func() bool {
				pod := g.r.storedPod(issue)
				return pod != nil && (pod.Status.Phase != corev1.PodRunning || pod.DeletionTimestamp != nil)
			})
			g.clearActions()
			g.r.refreshGitHubCredentials(g.ctx)
			if updated := secretUpdates(g.writes()); len(updated) != 0 {
				t.Fatalf("the refresher updated %v for %s", updated, name)
			}
		})
	}
}

// leaseTokens is a provisioning token source whose lease the test re-mints: each token is the
// lease's name and the owner's. Every mint is counted under the lower-cased repository the
// walk's own memo keys by, so a test reads what a tick cost, and the repository refuse names is
// refused, so a test reads what a tick does when GitHub mints nothing.
type leaseTokens struct {
	lease  atomic.Pointer[string]
	refuse atomic.Pointer[string]
	mu     sync.Mutex
	mints  map[string]int
}

func (l *leaseTokens) Token(_ context.Context, repo ghrepo.Repository) (string, error) {
	l.mu.Lock()
	if l.mints == nil {
		l.mints = map[string]int{}
	}
	l.mints[strings.ToLower(repo.String())]++
	l.mu.Unlock()
	if refused := l.refuse.Load(); refused != nil && strings.EqualFold(*refused, repo.String()) {
		return "", errors.New("the implement App's installation does not reach " + repo.String())
	}
	return "ghs_" + *l.lease.Load() + "_" + repo.Owner(), nil
}

// minted is how often repo's token has been asked for.
func (l *leaseTokens) minted(repo ghrepo.Repository) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.mints[strings.ToLower(repo.String())]
}

// spawnIssue launches the architect of the issue named key on g — an issue of the test tree with a
// pod of its own — and returns that pod's name.
func spawnIssue(t *testing.T, g *rig, key string) string {
	t.Helper()
	return spawnIssueOn(t, g, key, ghrepo.Repository{})
}

// spawnIssueOn launches an issue on repo.
func spawnIssueOn(t *testing.T, g *rig, key string, repo ghrepo.Repository) string {
	t.Helper()
	token, err := claim.NewToken(testProject, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, token, claim.RoleArchitect, key)
	if !repo.IsZero() {
		spec.Repository = repo
	}
	g.spawn(spec)
	return SandboxName(token)
}

// provisioned is the token the provisioning Secret of the pod named name holds.
func provisioned(g *rig, name string) string {
	g.t.Helper()
	secret := g.secret(secretName(name))
	if secret == nil {
		g.t.Fatalf("no provisioning Secret %s", secretName(name))
	}
	return string(secret.Data[provisionTokenKey])
}

// Init containers can run again after the kubelet rebuilds the pod's sandbox, so even a pod that
// finished provisioning needs a fresh lease.
func TestTheRefresherKeepsEveryLivePodsProvisioningTokenFresh(t *testing.T) {
	t.Parallel()
	t.Run("every live issue pod follows the lease", func(t *testing.T) {
		tokens := &leaseTokens{}
		first, second := "first", "second"
		tokens.lease.Store(&first)
		logs := &logBuffer{}
		g := newRig(t, nil, withLog(logs), withOptions(func(o *Options) { o.Tokens = tokens }))
		repo := rootSpec(t).Repository
		owner := repo.Owner()
		running := spawnIssue(t, g, "LEGION-301")
		pastFetch := spawnIssue(t, g, "LEGION-302")
		inFetch := spawnIssue(t, g, "LEGION-303")
		deleting := spawnIssue(t, g, "LEGION-304")
		succeeded := spawnIssue(t, g, "LEGION-305")
		failed := spawnIssue(t, g, "LEGION-306")
		unlabelled := spawnIssue(t, g, "LEGION-307")
		unowned := spawnIssue(t, g, "LEGION-308")
		unparsed := spawnIssue(t, g, "LEGION-309")
		foreign := spawnIssue(t, g, "LEGION-310")
		live := []string{running, pastFetch, inFetch}
		// skipped are the pods whose provisioning Secret the walk never reads; left is every pod
		// whose Secret stays as it was, which is those and the one another Sandbox owns; minting
		// is every pod whose Secret the walk reads.
		skipped := []string{deleting, succeeded, failed, unlabelled, unowned, unparsed}
		left := append(slices.Clone(skipped), foreign)
		minting := append(slices.Clone(live), foreign)
		for _, name := range append(slices.Clone(live), left...) {
			if got := provisioned(g, name); got != "ghs_first_"+owner {
				t.Fatalf("%s's provisioning Secret holds %q at launch, want the first lease's", name, got)
			}
		}
		g.update(g.pod(pastFetch), initializing)
		g.update(g.pod(inFetch), initializing)
		g.update(g.pod(deleting), func(p *corev1.Pod) { now := metav1.Now(); p.DeletionTimestamp = &now })
		g.update(g.pod(succeeded), func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded })
		g.update(g.pod(failed), func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed })
		g.update(g.pod(unlabelled), func(p *corev1.Pod) { delete(p.Labels, labelIssue) })
		g.update(g.pod(unowned), func(p *corev1.Pod) { p.OwnerReferences = nil })
		g.update(g.pod(unparsed), func(p *corev1.Pod) {
			for i, c := range p.Spec.InitContainers {
				if at := slices.Index(c.Command, "--repo"); c.Name == initContainer && at >= 0 {
					p.Spec.InitContainers[i].Command[at+1] = repo.Name()
				}
			}
		})
		editSecret(g, secretName(foreign), func(s *corev1.Secret) { s.OwnerReferences[0].UID = "uid-another-sandbox" })
		g.eventually("the store to hold every pod as the test left it", func() bool {
			for name, held := range map[string]func(*corev1.Pod) bool{
				pastFetch:  func(p *corev1.Pod) bool { return p.Status.Phase == corev1.PodPending },
				inFetch:    func(p *corev1.Pod) bool { return p.Status.Phase == corev1.PodPending },
				deleting:   func(p *corev1.Pod) bool { return p.DeletionTimestamp != nil },
				succeeded:  func(p *corev1.Pod) bool { return p.Status.Phase == corev1.PodSucceeded },
				failed:     func(p *corev1.Pod) bool { return p.Status.Phase == corev1.PodFailed },
				unlabelled: func(p *corev1.Pod) bool { _, err := podKindOf(p.Labels); return err != nil },
				unowned:    func(p *corev1.Pod) bool { return metav1.GetControllerOf(p) == nil },
				unparsed:   func(p *corev1.Pod) bool { _, named := fetchRepository(p); return !named },
			} {
				if pod := g.r.storedPod(name); pod == nil || !held(pod) {
					return false
				}
			}
			return true
		})
		tokens.lease.Store(&second)
		g.clearActions()

		g.r.refreshGitHubCredentials(g.ctx)

		want := []string{secretName(running), secretName(pastFetch), secretName(inFetch)}
		if updated := secretUpdates(g.writes()); !slices.Equal(slices.Sorted(slices.Values(updated)), slices.Sorted(slices.Values(want))) {
			t.Fatalf("the tick updated %v, want every live issue pod's provisioning Secret: %v", updated, want)
		}
		for _, name := range live {
			secret := g.secret(secretName(name))
			if got := string(secret.Data[provisionTokenKey]); got != "ghs_second_"+owner || len(secret.Data) != 1 {
				t.Errorf("%s's provisioning Secret holds %q in %d keys, want the second lease alone", name, got, len(secret.Data))
			}
		}
		for _, name := range left {
			if got := provisioned(g, name); got != "ghs_first_"+owner {
				t.Errorf("%s's provisioning Secret holds %q, want it left as it was", name, got)
			}
		}
		logged := logs.String()
		if n := strings.Count(logged, "sandbox runtime: provisioning token refreshed"); n != len(live) {
			t.Errorf("the tick logged %d provisioning refreshes, want one for each of %v: %s", n, live, logged)
		}
		for _, quiet := range []string{"sandbox runtime: provisioning token mint failed", "sandbox runtime: provisioning token refresh failed"} {
			if strings.Contains(logged, quiet) {
				t.Errorf("the tick logged %q, want none: %s", quiet, logged)
			}
		}
		for _, line := range strings.Split(logged, "\n") {
			if !strings.Contains(line, "provisioning token") {
				continue
			}
			for _, quiet := range []string{unparsed, foreign} {
				if strings.Contains(line, quiet) {
					t.Errorf("the tick logged %q of %s, want it passed over in silence", line, quiet)
				}
			}
		}

		g.clearActions()
		minted := tokens.minted(repo)
		g.r.refreshGitHubCredentials(g.ctx)
		if got := tokens.minted(repo) - minted; got != 1 {
			t.Errorf("the walk minted %s's token %d times over the %d pods whose Secret it reads, want once", repo, got, len(minting))
		}
		if updated := secretUpdates(g.writes()); len(updated) != 0 {
			t.Errorf("the tick updated %v while every Secret held the lease", updated)
		}
		reads := secretReadsByName(g.requests())
		for _, name := range minting {
			if reads[secretName(name)] != 1 {
				t.Errorf("the tick read %s's provisioning Secret %d times, want once", name, reads[secretName(name)])
			}
		}
		for _, name := range skipped {
			if reads[secretName(name)] != 0 {
				t.Errorf("the tick read %s's provisioning Secret %d times, want none", name, reads[secretName(name)])
			}
		}
	})

	t.Run("a repository whose mint fails is logged once and tried again", func(t *testing.T) {
		tokens := &leaseTokens{}
		first, second := "first", "second"
		tokens.lease.Store(&first)
		logs := &logBuffer{}
		g := newRig(t, nil, withLog(logs), withOptions(func(o *Options) { o.Tokens = tokens }))
		repo := rootSpec(t).Repository
		owner := repo.Owner()
		one, two := spawnIssue(t, g, "LEGION-311"), spawnIssue(t, g, "LEGION-312")
		refused := repo.String()
		tokens.lease.Store(&second)
		tokens.refuse.Store(&refused)
		g.clearActions()
		minted := tokens.minted(repo)

		g.r.refreshGitHubCredentials(g.ctx)

		if got := tokens.minted(repo) - minted; got != 1 {
			t.Errorf("the walk minted %s's token %d times over its two pods, want once", repo, got)
		}
		if updated := secretUpdates(g.writes()); len(updated) != 0 {
			t.Fatalf("the walk updated %v after the mint failed", updated)
		}
		for _, name := range []string{one, two} {
			if got := provisioned(g, name); got != "ghs_first_"+owner {
				t.Errorf("%s's provisioning Secret holds %q, want it left as it was", name, got)
			}
		}
		failures := linesHolding(logs.String(), "sandbox runtime: provisioning token mint failed")
		if len(failures) != 1 || !strings.Contains(failures[0], "repo="+repo.String()) || !strings.Contains(failures[0], "err=") || !strings.Contains(failures[0], "level=WARN") {
			t.Errorf("the walk logged %q, want one warning naming %s and the error", failures, repo)
		}

		tokens.refuse.Store(nil)
		g.clearActions()

		g.r.refreshGitHubCredentials(g.ctx)

		want := []string{secretName(one), secretName(two)}
		if updated := secretUpdates(g.writes()); !slices.Equal(slices.Sorted(slices.Values(updated)), slices.Sorted(slices.Values(want))) {
			t.Fatalf("the next tick updated %v, want both pods' provisioning Secrets: %v", updated, want)
		}
		for _, name := range []string{one, two} {
			if got := provisioned(g, name); got != "ghs_second_"+owner {
				t.Errorf("%s's provisioning Secret holds %q after the mint worked again, want the second lease's", name, got)
			}
		}
	})

	t.Run("a Secret the API refuses leaves the tick's other pods written", func(t *testing.T) {
		tokens := &leaseTokens{}
		first, second := "first", "second"
		tokens.lease.Store(&first)
		logs := &logBuffer{}
		g := newRig(t, nil, withLog(logs), withOptions(func(o *Options) { o.Tokens = tokens }))
		owner := rootSpec(t).Repository.Owner()
		unreadable := spawnIssue(t, g, "LEGION-313")
		unwritable := spawnIssue(t, g, "LEGION-314")
		written := spawnIssue(t, g, "LEGION-315")
		g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
			if a.(k8stesting.GetAction).GetName() == secretName(unreadable) {
				return true, nil, errors.New("the API server is unreachable")
			}
			return false, nil, nil
		})
		g.kube.PrependReactor("update", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
			if a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret).Name == secretName(unwritable) {
				return true, nil, errors.New("the API server is busy")
			}
			return false, nil, nil
		})
		tokens.lease.Store(&second)
		g.clearActions()

		g.r.refreshGitHubCredentials(g.ctx)

		if got := provisioned(g, written); got != "ghs_second_"+owner {
			t.Errorf("the pod beside the two refused Secrets holds %q, want the second lease's", got)
		}
		for _, name := range []string{unreadable, unwritable} {
			if got := provisioned(g, name); got != "ghs_first_"+owner {
				t.Errorf("%s's provisioning Secret holds %q, want the refused write left it as it was", name, got)
			}
		}
		failures := linesHolding(logs.String(), "sandbox runtime: provisioning token refresh failed")
		if len(failures) != 2 {
			t.Fatalf("the tick logged %q, want one failure for each refused Secret", failures)
		}
		for _, name := range []string{unreadable, unwritable} {
			if !slices.ContainsFunc(failures, func(line string) bool { return strings.Contains(line, "sandbox="+name) }) {
				t.Errorf("the tick logged %q, want %s's refusal named", failures, name)
			}
		}
	})
}

func TestTheProvisioningRefresherRetriesAConflictedWrite(t *testing.T) {
	t.Parallel()
	tokens := &leaseTokens{}
	tokens.lease.Store(new("first"))
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Tokens = tokens
		o.GitBaseURL = "https://git.example.test/mirror"
		o.GitCA = []byte("configured certificate")
	}))
	pod := spawnIssue(t, g, "LEGION-316")
	boot := secretName(pod)
	built := g.pod(pod).Spec
	init := built.InitContainers[0]
	env := envOf(init)
	if got := env["LEGION_GIT_BASE_URL"]; got != "https://git.example.test/mirror" {
		t.Errorf("workspace-init Git base = %q", got)
	}
	if got := env["LEGION_GIT_ORIGIN_CA_FILE"]; got != ProvisionDir+"/"+gitOriginCAKey {
		t.Errorf("workspace-init Git CA file = %q, want it under %s", got, ProvisionDir)
	}
	projected := slices.ContainsFunc(built.Volumes, func(v corev1.Volume) bool {
		return v.Name == provisionVolume && v.Secret != nil && v.Secret.SecretName == boot &&
			slices.Contains(v.Secret.Items, corev1.KeyToPath{Key: gitOriginCAKey, Path: gitOriginCAKey})
	})
	if !projected || string(g.secret(boot).Data[gitOriginCAKey]) != "configured certificate" {
		t.Fatal("workspace-init must project the configured CA from its provisioning Secret")
	}
	conflicts := conflictSecretUpdates(g, boot, 1, func(s *corev1.Secret) {
		s.Data[gitOriginCAKey] = []byte("updated certificate")
	})
	tokens.lease.Store(new("second"))
	g.clearActions()

	g.r.refreshGitHubCredentials(g.ctx)

	if got := conflicts.Load(); got != 1 {
		t.Errorf("provisioning Secret conflicts = %d, want 1", got)
	}
	if reads := secretReadsByName(g.requests())[boot]; reads != 2 {
		t.Errorf("provisioning Secret reads = %d, want an initial read and a reread after the conflict", reads)
	}
	if got, want := provisioned(g, pod), "ghs_second_"+rootSpec(t).Repository.Owner(); got != want {
		t.Errorf("provisioning token = %q, want %q after the retry", got, want)
	}
	if got := string(g.secret(boot).Data[gitOriginCAKey]); got != "updated certificate" {
		t.Errorf("provisioning CA = %q, want the concurrent update preserved", got)
	}
}

// recordedSmoke is the repository every test spec records (testSpec), and servingSmoke the one
// GitHub holds it under after the transfer: the pair a deployment configures over that move,
// and the only repository the project serves.
var (
	recordedSmoke = ghrepo.MustParse("sjawhar/legion-smoke")
	servingSmoke  = ghrepo.MustParse("cybermonklabs/legion-smoke")
	smokeRename   = ghrepo.MustRename("sjawhar/legion-smoke", "cybermonklabs/legion-smoke")
)

// namedLeases is the daemon's lease source as appauth.GitHubCredential asks it: each token names
// the App, the owner the lease was minted for and whether it writes, so a Secret's hosts.yml says
// which installation its token came from, and every mint is recorded, so a test reads which
// installations GitHub was asked about at all.
type namedLeases struct {
	mu     sync.Mutex
	minted []string
}

func (l *namedLeases) lease(role appauth.AppRole, owner, kind string) (appauth.Lease, error) {
	l.mu.Lock()
	l.minted = append(l.minted, owner+"'s "+kind+" lease")
	l.mu.Unlock()
	return appauth.Lease{Token: leaseNamed(role, owner, kind), ExpiresAt: staticCredentialExpiry}, nil
}

func (l *namedLeases) Token(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return l.lease(role, strings.ToLower(owner), "write")
}

func (l *namedLeases) ReadToken(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return l.lease(role, strings.ToLower(owner), "read")
}

// asked is every lease GitHub was asked for, deduplicated and sorted.
func (l *namedLeases) asked() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Compact(slices.Sorted(slices.Values(l.minted)))
}

// leaseNamed is the token namedLeases mints for an App, an owner and a kind of lease.
func leaseNamed(role appauth.AppRole, owner, kind string) string {
	return "ghs_" + string(role) + "_" + kind + "_" + owner
}

// An issue recorded on the repository as it was keeps writing the repository as GitHub holds it
// now across a refresh, pod after pod. The refresher reads the repository from the pod itself
// (fetchRepository, the --repo workspace-init names) and asks the credential by it, so the
// configured pair is resolved for that one repository: the sjawhar directory, the name the record
// spells, holds the write lease minted for cybermonklabs, and so does cybermonklabs' own
// directory — the one the record's repository routes to, which the pod's GH_CONFIG_DIR names,
// fixed at its launch — the two of them holding that one lease. A refresh that asked by the owner
// its Secret records instead would mint sjawhar's own token and leave it there, which is every
// push of the issue's trees refused.
func TestTheRefresherKeepsARenamedIssuesWriteLeaseInItsOwnDirectory(t *testing.T) {
	t.Parallel()
	leases := &namedLeases{}
	listed := func() []ghrepo.Repository { return []ghrepo.Repository{servingSmoke} }
	served := servesOneOf(listed)
	renames := ghrepo.MustRenames(smokeRename)
	installed, left := appauth.NewInstalled(), appauth.NewLeftOut()
	installs := installedOnServed{repos: listed}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.GitHubBundles(sourceOf(leases, installs), served, renames, installed, left, appauth.RoleApps{}, nil)
		o.ControllerCredential = appauth.ControllerCredential(sourceOf(leases, installs), served, renames, installed, left, nil)
		o.GitHubDirs = func(repo ghrepo.Repository, roles []appauth.AppRole) []string {
			return appauth.GitHubDirs(served, renames, installed, left, roles, repo)
		}
	}))
	g.spawn(rootSpec(t))
	issue := SandboxName(rootToken)
	role := claim.RoleArchitect
	app := appOf(t, role)
	name := roleSecretName(issue, role)
	write := leaseNamed(app, "cybermonklabs", "write")
	if repo, named := fetchRepository(g.pod(issue)); !named || repo.String() != recordedSmoke.String() {
		t.Fatalf("the pod's fetch names %s (%t), want the repository the issue is recorded on, %s", repo, named, recordedSmoke)
	}

	// One tick after the launch changes nothing: the refresh renders the bundle the launch
	// wrote, so the lease minted for cybermonklabs stays in sjawhar's directory.
	g.clearActions()
	g.r.refreshGitHubCredentials(g.ctx)
	if updated := secretUpdates(g.writes()); len(updated) != 0 {
		t.Fatalf("the tick after the launch updated %v, want the launch's own render left as it is", updated)
	}
	if token, err := ghconfig.TokenFromHosts(g.secret(name).Data[GitHubHostsKey("sjawhar")]); err != nil || token != write {
		t.Fatalf("the sjawhar directory holds %q (%v) one tick after the launch, want %q", token, err, write)
	}

	// A pod created before this change holds, in that same sjawhar directory, the token the
	// owner rule minted: the sjawhar installation's own, which cannot push a repository that
	// installation no longer covers. The directory's name authorises nothing, so the tick
	// writes the lease of the owner serving the repository now over it, and nothing else of the
	// Secret moves — the other owner's files, the recorded default, the launcher token and the
	// annotations the binding wrote all stay.
	editSecret(g, name, func(s *corev1.Secret) {
		s.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts(leaseNamed(app, "sjawhar", "write")))
	})
	before := g.secret(name).DeepCopy()
	g.clearActions()

	g.r.refreshGitHubCredentials(g.ctx)

	if updated := secretUpdates(g.writes()); !slices.Equal(updated, []string{name}) {
		t.Fatalf("the tick updated %v, want %s alone: the token the old owner rule left cannot push the repository", updated, name)
	}
	after := g.secret(name)
	for dir, want := range map[string]string{"sjawhar": write, "cybermonklabs": write} {
		if token, err := ghconfig.TokenFromHosts(after.Data[GitHubHostsKey(dir)]); err != nil || token != want {
			t.Errorf("the %s directory holds %q (%v), want %q", dir, token, err, want)
		}
	}
	for _, key := range []string{LauncherTokenFile, GitHubDefaultKey, GitHubHostsKey("cybermonklabs"), GitHubConfigKey("cybermonklabs")} {
		if !slices.Equal(after.Data[key], before.Data[key]) {
			t.Errorf("the refresh changed %s", key)
		}
	}
	if got := string(after.Data[GitHubDefaultKey]); got != "cybermonklabs" || len(after.Data) != 8 {
		t.Errorf("the Secret records the default %q and holds %v, want cybermonklabs, the directory the record's repository routes to, still and both owners' two gh files beside the launcher token, the bundle's renames and the trusted list",
			got, slices.Sorted(maps.Keys(after.Data)))
	}
	if !maps.Equal(after.Annotations, before.Annotations) {
		t.Errorf("the refresh left annotations %v, want the binding's %v kept", after.Annotations, before.Annotations)
	}
	if asked := leases.asked(); !slices.Equal(asked, []string{"cybermonklabs's write lease"}) {
		t.Errorf("GitHub was asked for %v over the launch and both ticks, want cybermonklabs' write lease alone: the two directories hold it, and the installation the repository left is asked for nothing", asked)
	}
}

// renamedIssueOnBothOwners launches the issue recorded on the smoke repository's pair's `from`,
// sjawhar/legion-smoke, under a daemon serving the repository it moved to and another repository
// of sjawhar's, so the pair resolves while the App is installed on both owners: the case where the
// directory a request is answered from turns on the repository and not on the owner. It answers
// the rig, the issue pod's name, the architect's Secret's name and App, and the runtime's log.
func renamedIssueOnBothOwners(t *testing.T) (g *rig, pod, name string, app appauth.AppRole, logs *lockedLog) {
	t.Helper()
	logs = &lockedLog{}
	g = newRig(t, nil, withOptions(servingRenamed(servingSmoke, otherOfRecordedOwner)), withOptions(func(o *Options) {
		o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}))
	g.spawn(rootSpec(t))
	pod = SandboxName(rootToken)
	return g, pod, roleSecretName(pod, claim.RoleArchitect), appOf(t, claim.RoleArchitect), logs
}

// staleGhKeys records dflt as the default of every role's Secret of the issue pod named pod, and
// writes into each of dirs a token no render holds, as a Secret an earlier daemon wrote looks once
// the hour its tokens last has passed.
func staleGhKeys(g *rig, pod, dflt string, dirs ...string) {
	g.t.Helper()
	for _, role := range podKindFor(claim.RoleArchitect).roles(g.r.issueRoles) {
		name := roleSecretName(pod, role)
		if g.secret(name) == nil {
			continue
		}
		editSecret(g, name, func(s *corev1.Secret) {
			s.Data[GitHubDefaultKey] = []byte(dflt)
			for _, dir := range dirs {
				s.Data[GitHubHostsKey(dir)] = []byte(ghconfig.Hosts("ghs_expired_" + strings.ReplaceAll(dir, "/", "_")))
				s.Data[GitHubConfigKey(dir)] = []byte(ghconfig.Config)
			}
		})
	}
}

// ownerRoutedItems is what a gh volume projected for dirs before the bundle carried a pairs file:
// each directory's two files, and neither the pairs file nor the trusted list, which came after
// it, which is how the refresher reads that the pod's wrappers route by owner alone.
func ownerRoutedItems(dirs ...string) []corev1.KeyToPath {
	return slices.DeleteFunc(ghItemsFor(dirs...), func(item corev1.KeyToPath) bool {
		return item.Key == GitHubPairsKey || item.Key == PrepushRepositoriesKey
	})
}

// hostsTokens is the token each of dirs' hosts.yml holds in secret.
func hostsTokens(t *testing.T, secret *corev1.Secret, dirs ...string) map[string]string {
	t.Helper()
	tokens := make(map[string]string, len(dirs))
	for _, dir := range dirs {
		token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(dir)])
		if err != nil {
			t.Errorf("%s's hosts.yml: %v", dir, err)
		}
		tokens[dir] = token
	}
	return tokens
}

func slotHostsToken(t *testing.T, g *rig, name string, slot claim.Role) string {
	t.Helper()
	secret := g.secret(roleSecretName(name, slot))
	if secret == nil {
		t.Fatalf("no Secret for slot %s of %s", slot, name)
	}
	dir := string(secret.Data[GitHubDefaultKey])
	return hostsTokens(t, secret, dir)[dir]
}

// A pod a launch of this daemon made projects the pairs file, and its refresh writes the bundle as
// it is built now: each owner's directory holding that owner's own lease. The default the launch
// recorded stays: cybermonklabs, the directory the issue's repository routes to
// (ghconfig.RouteDir), the owner holding the repository the pair moved.
func TestTheRefresherServesAPodProjectingThePairsTheLayoutBuiltNow(t *testing.T) {
	t.Parallel()
	g, pod, name, app, logs := renamedIssueOnBothOwners(t)
	if got := string(g.secret(name).Data[GitHubDefaultKey]); got != "cybermonklabs" {
		t.Fatalf("the launch recorded the default %q, want cybermonklabs, the directory sjawhar/legion-smoke routes to", got)
	}
	staleGhKeys(g, pod, "cybermonklabs", "cybermonklabs", "sjawhar")

	g.r.refreshGitHubCredentials(g.ctx)

	after := g.secret(name)
	want := map[string]string{"cybermonklabs": leaseNamed(app, "cybermonklabs", "write"), "sjawhar": leaseNamed(app, "sjawhar", "write")}
	if got := hostsTokens(t, after, "cybermonklabs", "sjawhar"); !maps.Equal(got, want) {
		t.Errorf("the refresh wrote %v, want %v: each owner's directory its own lease", got, want)
	}
	if got := string(after.Data[GitHubDefaultKey]); got != "cybermonklabs" {
		t.Errorf("the Secret records the default %q after the refresh, want cybermonklabs", got)
	}
	if logged := logs.String(); strings.Contains(logged, "github credential refresh failed") {
		t.Errorf("the runtime logged %q, want no refresh refused", logged)
	}
}

// A pod a daemon of before the pairs file launched projects none, so its wrappers route by owner
// alone, and until its update round replaces it (movedGhDirs) the refresh serves it the layout it
// was launched with: the sjawhar directory, which /sjawhar/legion-smoke.git is answered from in
// that pod, holds cybermonklabs' lease, the installation holding the repository the pair moved,
// and the default stays the sjawhar its Secret records. Served the layout built now, its refresh
// would put sjawhar's own lease where that pod's push of the moved repository reads it.
func TestTheRefresherServesAPodProjectingNoPairsTheLayoutItWasLaunchedWith(t *testing.T) {
	t.Parallel()
	g, pod, name, app, logs := renamedIssueOnBothOwners(t)
	projectGhItems(t, g, g.r, pod, ownerRoutedItems("cybermonklabs", "sjawhar"))
	staleGhKeys(g, pod, "sjawhar", "cybermonklabs", "sjawhar")

	g.r.refreshGitHubCredentials(g.ctx)

	after := g.secret(name)
	moved := leaseNamed(app, "cybermonklabs", "write")
	if got, want := hostsTokens(t, after, "cybermonklabs", "sjawhar"), map[string]string{"cybermonklabs": moved, "sjawhar": moved}; !maps.Equal(got, want) {
		t.Errorf("the refresh wrote %v, want %v: the pair's `from` owner's directory holds the lease of the owner it moved to", got, want)
	}
	if got := string(after.Data[GitHubDefaultKey]); got != "sjawhar" {
		t.Errorf("the Secret records the default %q after the refresh, want the sjawhar it was launched with", got)
	}
	if logged := logs.String(); strings.Contains(logged, "github credential refresh failed") {
		t.Errorf("the runtime logged %q, want no refresh refused", logged)
	}
}

// A pod a daemon of before INFRA-2543 launched projects a `<owner>/<repo>` directory for each
// repository of an owner it served beside the one its role writes to, and its wrappers still read
// them. No bundle holds such a directory now, so the refresh fills each with the lease that
// repository routes to (ghconfig.RouteDir) at every tick, where a key left as the launch wrote it
// expires within the hour while the pod lives: sjawhar/other takes sjawhar's own lease, and
// sjawhar/legion-smoke, the pair's `from`, takes cybermonklabs' — the installation holding the
// repository GitHub serves for that name — and never sjawhar's, which cannot write it.
func TestTheRefresherFillsTheRepositoryDirectoriesAnOlderPodProjects(t *testing.T) {
	t.Parallel()
	g, pod, name, app, logs := renamedIssueOnBothOwners(t)
	dirs := []string{"cybermonklabs", "sjawhar", "sjawhar/legion-smoke", "sjawhar/other"}
	projectGhItems(t, g, g.r, pod, ownerRoutedItems(dirs...))
	staleGhKeys(g, pod, "sjawhar", dirs...)

	g.r.refreshGitHubCredentials(g.ctx)

	want := map[string]string{
		"sjawhar/other":        leaseNamed(app, "sjawhar", "write"),
		"sjawhar/legion-smoke": leaseNamed(app, "cybermonklabs", "write"),
	}
	if got := hostsTokens(t, g.secret(name), "sjawhar/legion-smoke", "sjawhar/other"); !maps.Equal(got, want) {
		t.Errorf("the refresh left the repository directories holding %v, want %v: each the lease its repository routes to", got, want)
	}
	if logged := logs.String(); strings.Contains(logged, "github credential refresh failed") {
		t.Errorf("the runtime logged %q, want no refresh refused", logged)
	}
}

// A Secret recording an owner the pod's own layout holds no directory for is no Secret of this
// issue's role: the refresh is refused and writes nothing, whichever layout the pod's projection
// names.
func TestTheRefresherRefusesASecretRecordingAnotherIssuesDefault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		items []corev1.KeyToPath
	}{
		{"a pod projecting the pairs", nil},
		{"a pod projecting none", ownerRoutedItems("cybermonklabs", "sjawhar")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, pod, name, _, logs := renamedIssueOnBothOwners(t)
			if tc.items != nil {
				projectGhItems(t, g, g.r, pod, tc.items)
			}
			staleGhKeys(g, pod, "acme", "cybermonklabs", "sjawhar")
			g.clearActions()

			g.r.refreshGitHubCredentials(g.ctx)

			if updated := secretUpdates(g.writes()); slices.Contains(updated, name) {
				t.Errorf("the refresher updated %v, want %s left as it is", updated, name)
			}
			if logged := logs.String(); !strings.Contains(logged, "holds no directory for the Secret's default owner acme") {
				t.Errorf("the runtime logged %q, want the render refused for the directory the Secret records", logged)
			}
		})
	}
}

// installedOnOwners is a role's App installed on a fixed set of owner accounts, whatever
// repositories the daemon serves (appauth.OwnerInstallations): the account that installs an App
// decides where it is installed, and no change of the served names moves that (INFRA-2543), which
// is what a test that moves the served names alone wants.
type installedOnOwners []string

func (i installedOnOwners) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return slices.Clone(i), nil
}

type changingInstalledOwners struct{ owners atomic.Pointer[[]string] }

func (i *changingInstalledOwners) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return slices.Clone(*i.owners.Load()), nil
}

// A controller keeps refreshing both installed owners after the last live issue on its default
// owner closes. Its alpha directory must not retain an expired token when zeta remains active.
func TestAControllersRefreshKeepsItsInstalledDefaultOwnerAfterItsIssuesClose(t *testing.T) {
	t.Parallel()
	small := []ghrepo.Repository{ghrepo.MustParse("alpha/one"), ghrepo.MustParse("alpha/two")}
	big := []ghrepo.Repository{ghrepo.MustParse("zeta/a"), ghrepo.MustParse("zeta/b"), ghrepo.MustParse("zeta/c")}
	both := slices.Concat(small, big)
	var live atomic.Pointer[[]ghrepo.Repository]
	live.Store(&both)
	listed := func() []ghrepo.Repository { return *live.Load() }
	logs := &lockedLog{}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
		served := servesOneOf(listed)
		installed, left := appauth.NewInstalled(), appauth.NewLeftOut()
		apps := sourceOf(&namedLeases{}, installedOnOwners{"alpha", "zeta"})
		o.ControllerCredential = appauth.ControllerCredential(apps, served, ghrepo.Renames{}, installed, left, o.Log)
		o.GitHubDirs = func(repo ghrepo.Repository, roles []appauth.AppRole) []string {
			return appauth.GitHubDirs(served, ghrepo.Renames{}, installed, left, roles, repo)
		}
	}))
	loc := g.spawn(controllerSpec(t))
	name := roleSecretName(loc.Sandbox.Name, claim.RoleController)
	if got := string(g.secret(name).Data[GitHubDefaultKey]); got != "alpha" {
		t.Fatalf("the controller's launch recorded the default %q, want alpha, the first owner sorted", got)
	}

	live.Store(&big)
	editSecret(g, name, func(s *corev1.Secret) {
		for _, dir := range []string{"alpha", "zeta"} {
			s.Data[GitHubHostsKey(dir)] = []byte(ghconfig.Hosts("ghs_expired_" + dir))
		}
	})
	g.r.refreshGitHubCredentials(g.ctx)

	if failed := linesHolding(logs.String(), "github credential refresh failed"); len(failed) > 0 {
		t.Errorf("the runtime logged %q, want the refresh to go on", failed)
	}
	want := map[string]string{"alpha": leaseNamed(appauth.Review, "alpha", "read"), "zeta": leaseNamed(appauth.Review, "zeta", "read")}
	if got := hostsTokens(t, g.secret(name), "alpha", "zeta"); !maps.Equal(got, want) {
		t.Errorf("the refresh left the controller's directories holding %v, want fresh read leases %v", got, want)
	}
}

// A removed installation makes the controller's recorded default unavailable. The refresh must
// leave its Secret untouched, then replace both expired read tokens when the installation returns.
func TestAControllerRefreshRetriesWhenItsDefaultInstallationReturns(t *testing.T) {
	t.Parallel()
	both := []ghrepo.Repository{ghrepo.MustParse("alpha/one"), ghrepo.MustParse("zeta/a")}
	zeta := []ghrepo.Repository{ghrepo.MustParse("zeta/a")}
	var installations atomic.Pointer[[]ghrepo.Repository]
	installations.Store(&both)
	listed := func() []ghrepo.Repository { return *installations.Load() }
	logs := &lockedLog{}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
		served := servesOneOf(func() []ghrepo.Repository { return both })
		installed, left := appauth.NewInstalled(), appauth.NewLeftOut()
		apps := sourceOf(&namedLeases{}, installedOnServed{repos: listed})
		o.ControllerCredential = appauth.ControllerCredential(apps, served, ghrepo.Renames{}, installed, left, o.Log)
		o.GitHubDirs = func(repo ghrepo.Repository, roles []appauth.AppRole) []string {
			return appauth.GitHubDirs(served, ghrepo.Renames{}, installed, left, roles, repo)
		}
	}))
	loc := g.spawn(controllerSpec(t))
	name := roleSecretName(loc.Sandbox.Name, claim.RoleController)
	if got := string(g.secret(name).Data[GitHubDefaultKey]); got != "alpha" {
		t.Fatalf("the controller's launch recorded %q, want alpha", got)
	}
	editSecret(g, name, func(s *corev1.Secret) {
		for _, owner := range []string{"alpha", "zeta"} {
			s.Data[GitHubHostsKey(owner)] = []byte(ghconfig.Hosts("ghs_expired_" + owner))
		}
	})
	installations.Store(&zeta)
	g.clearActions()
	g.r.refreshGitHubCredentials(g.ctx)
	if updated := secretUpdates(g.writes()); slices.Contains(updated, name) {
		t.Errorf("the refresh updated %v despite the missing default installation", updated)
	}
	if got := hostsTokens(t, g.secret(name), "alpha", "zeta"); !maps.Equal(got, map[string]string{"alpha": "ghs_expired_alpha", "zeta": "ghs_expired_zeta"}) {
		t.Errorf("the failed refresh wrote controller tokens %v", got)
	}
	if failed := linesHolding(logs.String(), "github credential refresh failed"); !slices.ContainsFunc(failed, func(line string) bool {
		return strings.Contains(line, "alpha")
	}) {
		t.Errorf("the refresh logged %q, want the missing default alpha named", failed)
	}
	installations.Store(&both)
	g.clearActions()
	g.r.refreshGitHubCredentials(g.ctx)
	if updated := secretUpdates(g.writes()); !slices.Contains(updated, name) {
		t.Errorf("the retry updated %v, want the controller's Secret %s", updated, name)
	}
	want := map[string]string{"alpha": leaseNamed(appauth.Review, "alpha", "read"), "zeta": leaseNamed(appauth.Review, "zeta", "read")}
	if got := hostsTokens(t, g.secret(name), "alpha", "zeta"); !maps.Equal(got, want) {
		t.Errorf("the retry left controller tokens %v, want %v", got, want)
	}
}

// A controller pod that Agent Sandbox makes again outside a launch keeps the Secret of the pod
// before it, and the default owner that Secret records. Where the controller's bundle no longer
// holds that owner (the review App left alpha, or is installed on no owner), the next launch
// replaces the pod, keeps its Sandbox and so its volume, writes a fresh default, and resumes the
// session in the new pod. Before, each such launch was refused, "the credential holds no directory
// for the Secret's default owner alpha", until the launch budget ran out. Where the bundle still
// holds the default, the launch keeps the pod.
func TestARecreatedControllerPodWhoseDefaultOwnerLeftIsReplacedAtLaunch(t *testing.T) {
	t.Parallel()
	both := []ghrepo.Repository{ghrepo.MustParse("alpha/one"), ghrepo.MustParse("zeta/two")}
	for _, tc := range []struct {
		name      string
		installed []string // the owners the review App is installed on once the pod is made again
		replaced  bool
		want      string // the default the Secret records after the launch
	}{
		{"the review App left alpha", []string{"zeta"}, true, "zeta"},
		{"the review App is installed on no owner", []string{}, true, ""},
		{"alpha is still installed", []string{"alpha", "zeta"}, false, "alpha"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			installations := &changingInstalledOwners{}
			initial := []string{"alpha", "zeta"}
			installations.owners.Store(&initial)
			g := newRig(t, nil, withOptions(func(o *Options) {
				served := servesOneOf(func() []ghrepo.Repository { return both })
				installed, left := appauth.NewInstalled(), appauth.NewLeftOut()
				apps := sourceOf(&namedLeases{}, installations)
				o.ControllerCredential = appauth.ControllerCredential(apps, served, ghrepo.Renames{}, installed, left, o.Log)
				o.GitHubDirs = func(repo ghrepo.Repository, roles []appauth.AppRole) []string {
					return appauth.GitHubDirs(served, ghrepo.Renames{}, installed, left, roles, repo)
				}
			}))
			spec := controllerSpec(t)
			first := g.spawn(spec)
			sandboxUID := g.sandbox(first.Sandbox.Name).UID
			secretName := roleSecretName(first.Sandbox.Name, claim.RoleController)
			if got := string(g.secret(secretName).Data[GitHubDefaultKey]); got != "alpha" {
				t.Fatalf("the controller's launch recorded the default %q, want alpha, the first owner sorted", got)
			}

			installations.owners.Store(&tc.installed)
			recreated := g.recreatePod(first.Sandbox.Name, first.Sandbox.PodUID)
			if handler, _, reason := g.r.LauncherResolver()(rigLauncherHello(g, first.Sandbox.Name, recreated, claim.RoleController)); handler == nil {
				t.Fatalf("the recreated controller's hello was refused: %s", reason)
			}
			g.connect(spec.Claim)
			wantBound(t, g, first.Sandbox.Name, recreated, claim.RoleController)
			g.clearActions()

			next := g.resumeNext(first, &spec)

			if replaced := next.Sandbox.PodUID != recreated; replaced != tc.replaced {
				t.Fatalf("the launch replaced the recreated pod %s: %t, want %t", recreated, replaced, tc.replaced)
			}
			if got := g.sandbox(first.Sandbox.Name).UID; got != sandboxUID {
				t.Errorf("the controller's Sandbox changed from %s to %s, taking its volume", sandboxUID, got)
			}
			if got := string(g.secret(secretName).Data[GitHubDefaultKey]); got != tc.want {
				t.Errorf("the Secret records the default %q after the launch, want %q", got, tc.want)
			}
			start := lastStart(t, g, controllerToken)
			wantDir := GHConfigDir
			if tc.want != "" {
				wantDir += "/" + tc.want
			}
			if got := startEnv(start)["GH_CONFIG_DIR"]; got != wantDir {
				t.Errorf("the resumed controller's GH_CONFIG_DIR is %q, want %q", got, wantDir)
			}
			if start.ResumeFile != resumeSession {
				t.Errorf("the resumed controller's session is %q, want %q", start.ResumeFile, resumeSession)
			}
		})
	}
}

// A change of the served names that starts or stops a configured pair resolving moves the default
// of every bundle built after it, and a live pod's refresh goes on all the same. A pair resolves
// only while the daemon serves its `to` and not its `from` (ghrepo.Renames.Moving). With the App
// installed on both owners, each directory holds its owner's installation-wide lease. The issue
// recorded on sjawhar/legion-smoke defaults to sjawhar while the daemon serves both
// names, and to cybermonklabs once it no longer serves the old name.
//
// The pod's GH_CONFIG_DIR stays at the directory its launch recorded. The directory set is the
// same two owners in both states and the pod projects the pairs file, so nothing opens an
// update round over it (movedGhDirs): a refresh that refused the moved default would stop for
// the rest of the pod's life, and every token in the pod would expire within the hour. Each
// tick after a change, in either direction, therefore writes every role's two directories their
// owners' current leases, rewrites the pairs key (GitHubPairsKey) from the pairs the Secret
// held to the ones that resolve now, which is what the pod's wrappers route the moved
// repository by, and leaves the recorded default where the launch fixed it.
func TestACredentialRefreshGoesOnAfterTheServedNamesMovedTheRoutedDefault(t *testing.T) {
	t.Parallel()
	// state is one state of the served names the pair turns on: the repositories served, the
	// directory a bundle built under it routes sjawhar/legion-smoke to, and the pairs file
	// such a bundle carries.
	type state struct {
		repos         []ghrepo.Repository
		routed, pairs string
	}
	// With both names served each is a repository of its own and the pair moves nothing; with
	// the old name gone the pair moves it to cybermonklabs.
	bothNames := state{[]ghrepo.Repository{servingSmoke, recordedSmoke}, "sjawhar", ""}
	oldNameGone := state{[]ghrepo.Repository{servingSmoke}, "cybermonklabs", ghconfig.RenderPairs([]ghrepo.Rename{smokeRename})}
	dirs := []string{"cybermonklabs", "sjawhar"}
	for _, tc := range []struct {
		name              string
		launched, changed state
	}{
		{"the old name stops being served", bothNames, oldNameGone},
		{"the old name is served again", oldNameGone, bothNames},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var held atomic.Pointer[[]ghrepo.Repository]
			held.Store(&tc.launched.repos)
			listed := func() []ghrepo.Repository { return *held.Load() }
			served := servesOneOf(listed)
			renames := ghrepo.MustRenames(smokeRename)
			installed, left := appauth.NewInstalled(), appauth.NewLeftOut()
			leases, installs, logs := &namedLeases{}, installedOnOwners(dirs), &lockedLog{}
			g := newRig(t, nil, withOptions(func(o *Options) {
				o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
				o.Tokens = servingTokens{served: served, renames: renames}
				o.GitHubBundles = appauth.GitHubBundles(sourceOf(leases, installs), served, renames, installed, left, appauth.RoleApps{}, nil)
				o.ControllerCredential = appauth.ControllerCredential(sourceOf(leases, installs), served, renames, installed, left, nil)
				o.GitHubDirs = func(repo ghrepo.Repository, roles []appauth.AppRole) []string {
					return appauth.GitHubDirs(served, renames, installed, left, roles, repo)
				}
			}))
			g.spawn(rootSpec(t))
			pod := SandboxName(rootToken)
			roles := podKindFor(claim.RoleArchitect).roles(g.r.issueRoles)
			recorded := tc.launched.routed
			// pairs is what every role's Secret holds under GitHubPairsKey: the launch's own
			// here, and after each tick the pairs that tick wrote.
			pairs := tc.launched.pairs
			for _, role := range roles {
				secret := g.secret(roleSecretName(pod, role))
				if got := string(secret.Data[GitHubDefaultKey]); got != recorded {
					t.Fatalf("the launch recorded the default %q for %s, want %s, the directory %s routes to under the served names the pod was launched with",
						got, role, recorded, recordedSmoke)
				}
				if got := string(secret.Data[GitHubPairsKey]); got != pairs {
					t.Fatalf("the launch wrote the pairs %q for %s, want %q, the ones that resolve under the served names the pod was launched with", got, role, pairs)
				}
			}

			// refreshed moves the served names to next, ages every role's tokens past their
			// hour, runs one tick, and holds every role's Secret to what a daemon serving next
			// renders for a pod fixed at the recorded default.
			refreshed := func(when string, next state) {
				t.Helper()
				held.Store(&next.repos)
				if bundle, err := g.r.newGitHubBundles().Bundle(g.ctx, testTree, claim.RoleArchitect, recordedSmoke); err != nil || bundle.Default != next.routed {
					t.Fatalf("%s: a bundle built for %s defaults to %q (%v), want %s", when, recordedSmoke, bundle.Default, err, next.routed)
				}
				if next.pairs == pairs {
					t.Fatalf("%s: the served names move between two states that carry the same pairs %q, so no tick can show the key rewritten", when, pairs)
				}
				staleGhKeys(g, pod, recorded, dirs...)

				g.r.refreshGitHubCredentials(g.ctx)

				for _, role := range roles {
					secret, app := g.secret(roleSecretName(pod, role)), appOf(t, role)
					want := map[string]string{"cybermonklabs": leaseNamed(app, "cybermonklabs", "write"), "sjawhar": leaseNamed(app, "sjawhar", "write")}
					if got := hostsTokens(t, secret, dirs...); !maps.Equal(got, want) {
						t.Errorf("%s: the tick left %s's directories holding %v, want %v: a live pod's tokens are refreshed whichever directory a bundle built now routes its repository to",
							when, role, got, want)
					}
					if got := string(secret.Data[GitHubPairsKey]); got != next.pairs {
						t.Errorf("%s: %s's Secret holds the pairs %q, want the tick to have rewritten the %q it held to %q, which the pod's wrappers route %s by",
							when, role, got, pairs, next.pairs, recordedSmoke)
					}
					if got := string(secret.Data[GitHubDefaultKey]); got != recorded {
						t.Errorf("%s: %s's Secret records the default %q, want %s, the directory the pod's GH_CONFIG_DIR was fixed at", when, role, got, recorded)
					}
				}
				if failed := linesHolding(logs.String(), "github credential refresh failed"); len(failed) > 0 {
					t.Errorf("%s: the runtime logged %q, want no refresh refused", when, failed)
				}
				if moved, drifted := g.r.movedGhDirs(g.pod(pod), claim.RoleArchitect); drifted {
					t.Errorf("%s: the pod's gh directories read as moved (%s), want no drift: the pod holds every directory the daemon serves and projects the pairs file, so the refresh is all that keeps its tokens alive",
						when, moved.String())
				}
				pairs = next.pairs
			}
			refreshed("after the change", tc.changed)
			refreshed("after the change is undone", tc.launched)
		})
	}
}

// The trusted list is a key of every role's Secret beside the pairs (PrepushRepositoriesKey),
// which a kept pod's projection rereads in place when the Secret changes, so the refresher keeps
// it current as it keeps the pairs. A tick whose leases, pairs and list are all what the Secrets
// hold writes nothing. A Secret whose list alone is stale, every lease in it current, is written
// all the same: the no-change comparison reads the list. And a daemon restarted under another
// list rewrites every role's key at its first tick, the rest of each Secret as it was.
func TestACredentialRefreshRewritesThePrepushList(t *testing.T) {
	t.Parallel()
	launched := []string{"https://github.com/cybermonklabs/legion.git"}
	restarted := []string{"https://github.com/cybermonklabs/legion.git", "git@git.example.test:acme/widgets.git"}
	g := newRig(t, nil, withOptions(func(o *Options) { o.PrepushRepositories = launched }))
	pod := g.spawn(rootSpec(t)).Sandbox.Name
	roles := podKindFor(claim.RoleArchitect).roles(g.r.issueRoles)
	secrets := make([]string, 0, len(roles))
	for _, role := range roles {
		secrets = append(secrets, roleSecretName(pod, role))
	}
	holds := func(t *testing.T, when, want string) {
		t.Helper()
		for _, name := range secrets {
			if got := string(g.secret(name).Data[PrepushRepositoriesKey]); got != want {
				t.Errorf("%s: %s holds the trusted list %q, want %q", when, name, got, want)
			}
		}
	}
	roleUpdates := func() []string {
		return slices.DeleteFunc(secretUpdates(g.writes()), func(name string) bool { return !slices.Contains(secrets, name) })
	}
	holds(t, "the launch", "https://github.com/cybermonklabs/legion.git\n")

	g.clearActions()
	g.r.refreshGitHubCredentials(g.ctx)
	if updated := roleUpdates(); len(updated) != 0 {
		t.Errorf("a tick with nothing changed updated %v, want no role Secret written", updated)
	}

	stale := roleSecretName(pod, claim.RoleArchitect)
	editSecret(g, stale, func(s *corev1.Secret) {
		s.Data[PrepushRepositoriesKey] = []byte("https://github.com/acme/planted.git\n")
	})
	g.clearActions()
	g.r.refreshGitHubCredentials(g.ctx)
	if updated := roleUpdates(); !slices.Equal(updated, []string{stale}) {
		t.Errorf("a tick over a Secret whose list alone is stale updated %v, want %s alone", updated, stale)
	}
	holds(t, "after the tick over the stale list", "https://github.com/cybermonklabs/legion.git\n")

	held := map[string]map[string][]byte{}
	for _, name := range secrets {
		held[name] = maps.Clone(g.secret(name).Data)
	}
	r2 := secondRuntime(t, g, func(o *Options) { o.PrepushRepositories = restarted })()
	r2.refreshGitHubCredentials(g.ctx)
	holds(t, "the restarted daemon's first tick", "https://github.com/cybermonklabs/legion.git\ngit@git.example.test:acme/widgets.git\n")
	for _, name := range secrets {
		after := maps.Clone(g.secret(name).Data)
		delete(after, PrepushRepositoriesKey)
		delete(held[name], PrepushRepositoriesKey)
		if !maps.EqualFunc(after, held[name], func(a, b []byte) bool { return string(a) == string(b) }) {
			t.Errorf("the restarted daemon's tick changed %s beside its trusted list", name)
		}
	}
}
