package sandbox

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"reflect"
	"regexp"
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
// The stand-in answers by App role and repository and by nothing else, as the daemon's own
// function does (appauth.GitHubCredential): a bundle is that pair, which is why the walk builds
// one per pair and hands it to every role of it (appauth.Bundles). So the implement App's
// failure is the implementer's and the merger's, and the review App's new lease is the four
// roles' that run as it; the controller's bundle comes from the function that answers by owner,
// and a render of it that holds no directory for the owner its Secret records — that owner's
// last live issue closed (appauth.ControllerCredential) — is written all the same, the recorded
// owner's directory keeping what it holds.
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
		// The controller's bundle comes from the one function that answers by owner, over the same
		// lease: its launch asks for no owner and its refresh for the one its Secret records.
		// Once refuse holds, its bundle holds no directory for the owner the pod was fixed at.
		o.ControllerCredential = func(ctx context.Context, defaultOwner string) (ghconfig.Bundle, error) {
			bundle, err := credential(ctx, "", claim.RoleController, ghrepo.MustParse("sjawhar/legion"))
			if err != nil || defaultOwner == "" {
				return bundle, err
			}
			bundle.Default = defaultOwner
			if refuse.Load() {
				bundle.Default = "acme"
				delete(bundle.Dirs, defaultOwner)
			}
			return bundle, nil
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
	if token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey("sjawhar")]); err != nil || token != "ghs_review_first" {
		t.Errorf("the controller's sjawhar hosts.yml holds %q (%v), want the files its launch wrote, %q", token, err, "ghs_review_first")
	}
	if token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey("acme")]); err != nil || token != "ghs_review_second_read" {
		t.Errorf("the controller's acme hosts.yml holds %q (%v), want the re-minted lease %q", token, err, "ghs_review_second_read")
	}
	logged := logs.String()
	if !strings.Contains(logged, "github credential refresh failed") || !strings.Contains(logged, "role="+string(claim.RoleMerger)) {
		t.Errorf("the runtime logged %q, want the merger's failed refresh named", logged)
	}
	if strings.Contains(logged, "holds no directory for the Secret's default owner") {
		t.Errorf("the runtime logged %q, want the controller's refresh to go on without its default owner's directory", logged)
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

// spawnIssueOn launches an issue whose pod and cache are both for repo.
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

// refreshTick is the refresher's tick over the Secrets: the walk of the pod store and then the
// repository caches, the pair refreshGitHubCredentialsEvery runs, since a cache's Secret is the
// second call's.
func refreshTick(g *rig) {
	g.r.refreshGitHubCredentials(g.ctx)
	g.r.refreshCacheTokens(g.ctx)
}

// A re-minted lease reaches the provisioning Secret of every live issue pod on one tick, whatever
// its workspace-init has done. The kubelet can run the init container again after it rebuilds the
// pod's sandbox, and workspace-init reads the token's file anew before every transfer from GitHub,
// so a boot token aged past the hour GitHub gives one would leave the pod unable to fetch its
// repository again. The repository cache's Secret follows on the same tick. The cache's bearer
// token in each pod's Secret stays because the cache's token did not change. A pod no launcher
// runs in any more, one the walk can judge nothing by, and a Secret another Sandbox owns are left
// as they are. The lease is minted once per repository, and a repository whose mint fails is
// logged once and left to the next tick.
func TestTheRefresherKeepsEveryLivePodsProvisioningTokenFresh(t *testing.T) {
	t.Parallel()
	t.Run("every live pod and the repository cache follow the lease", func(t *testing.T) {
		tokens := &leaseTokens{}
		first, second := "first", "second"
		tokens.lease.Store(&first)
		logs := &logBuffer{}
		g := newRig(t, nil, withLog(logs), withOptions(func(o *Options) { o.Tokens = tokens }))
		repo := rootSpec(t).Repository
		owner, cache := repo.Owner(), CacheSandboxName(testProject, repo)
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
		bearer := string(g.secret(secretName(inFetch)).Data[cacheTokenKey])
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

		refreshTick(g)

		want := []string{secretName(running), secretName(pastFetch), secretName(inFetch), cacheSecretName(cache)}
		if updated := secretUpdates(g.writes()); !slices.Equal(slices.Sorted(slices.Values(updated)), slices.Sorted(slices.Values(want))) {
			t.Fatalf("the tick updated %v, want every live pod's provisioning Secret and the repository cache's: %v", updated, want)
		}
		for _, name := range live {
			secret := g.secret(secretName(name))
			if got := string(secret.Data[provisionTokenKey]); got != "ghs_second_"+owner || string(secret.Data[cacheTokenKey]) != bearer || len(secret.Data) != 2 {
				t.Errorf("%s's provisioning Secret holds %q beside the cache token %q, want the second lease's and the bearer token %q kept",
					name, got, secret.Data[cacheTokenKey], bearer)
			}
		}
		if got := string(g.secret(cacheSecretName(cache)).Data[provisionTokenKey]); got != "ghs_second_"+owner {
			t.Errorf("the repository cache's Secret holds %q, want the second lease's", got)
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

		// The same tick again with the lease where it is: the walk mints once for the repository
		// however many of its pods it holds — the mint refreshCacheTokens makes is the repository
		// cache's own (writeCacheSecret) — reads each live pod's provisioning Secret once, and
		// writes nothing at all.
		g.clearActions()
		minted := tokens.minted(repo)
		g.r.refreshGitHubCredentials(g.ctx)
		if got := tokens.minted(repo) - minted; got != 1 {
			t.Errorf("the walk minted %s's token %d times over the %d pods whose Secret it reads, want once", repo, got, len(minting))
		}
		g.r.refreshCacheTokens(g.ctx)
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
		owner, cache := repo.Owner(), CacheSandboxName(testProject, repo)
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

		refreshTick(g)

		want := []string{secretName(one), secretName(two), cacheSecretName(cache)}
		if updated := secretUpdates(g.writes()); !slices.Equal(slices.Sorted(slices.Values(updated)), slices.Sorted(slices.Values(want))) {
			t.Fatalf("the next tick updated %v, want both pods' provisioning Secrets and the cache's %v", updated, want)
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

		refreshTick(g)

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

const (
	cacheTokenRefreshed  = "sandbox runtime: repository cache token refreshed"
	cacheTokenReadFailed = "sandbox runtime: repository cache token read failed"
)

// newCacheRefreshRig starts the refresher fixtures on the first GitHub lease.
func newCacheRefreshRig(t *testing.T) (*rig, *leaseTokens, *logBuffer) {
	t.Helper()
	tokens := &leaseTokens{}
	first := "first"
	tokens.lease.Store(&first)
	logs := &logBuffer{}
	return newRig(t, nil, withLog(logs), withOptions(func(o *Options) { o.Tokens = tokens })), tokens, logs
}

// deleteCacheSecret models loss of the Secret without a delete by the runtime.
func deleteCacheSecret(g *rig, cache string) {
	g.t.Helper()
	if err := g.kube.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("secrets"), testNamespace, cacheSecretName(cache)); err != nil {
		g.t.Fatal(err)
	}
}

// setCacheToken changes the API's cache token without changing the runtime's remembered copy.
func setCacheToken(g *rig, cache, token string) {
	g.t.Helper()
	editSecret(g, cacheSecretName(cache), func(s *corev1.Secret) { s.Data[cacheTokenKey] = []byte(token) })
}

// cacheSecretToken reads the fixture's cache token without recording an API request.
func cacheSecretToken(g *rig, cache string) string {
	g.t.Helper()
	secret := g.secret(cacheSecretName(cache))
	if secret == nil {
		g.t.Fatalf("the cache %s has no Secret, want its Secret with a bearer token", cache)
	}
	return string(secret.Data[cacheTokenKey])
}

// wantBootTokens checks both keys without printing any of their values.
func wantBootTokens(g *rig, pod, cacheToken, lease, cacheTokenDescription string) {
	g.t.Helper()
	s := g.secret(secretName(pod))
	if s == nil {
		g.t.Errorf("%s has no boot Secret, want a Secret with both tokens", pod)
		return
	}
	if got := string(s.Data[cacheTokenKey]); got != cacheToken {
		held := "a different cache token"
		if got == "" {
			held = "no cache token"
		}
		g.t.Errorf("%s's boot Secret holds %s, want %s", pod, held, cacheTokenDescription)
	}
	if string(s.Data[provisionTokenKey]) != lease {
		g.t.Errorf("%s's boot Secret holds a different provisioning lease, want the expected lease", pod)
	}
	if len(s.Data) != 2 {
		g.t.Errorf("%s's boot Secret holds %d data keys, want just the cache token and provisioning lease", pod, len(s.Data))
	}
}

// wantCacheReadWarnings checks the count and fields of cache read failures without printing logs.
func wantCacheReadWarnings(t *testing.T, logged string, repo ghrepo.Repository, cache string, want int) {
	t.Helper()
	lines := linesHolding(logged, cacheTokenReadFailed)
	if len(lines) != want {
		t.Errorf("the runtime logged %d repository cache token read failed lines for %s, want %d", len(lines), cache, want)
	}
	for _, line := range lines {
		fields := strings.Fields(line)
		if !slices.Contains(fields, "cache="+cache) || !slices.Contains(fields, "repo="+repo.String()) ||
			!slices.Contains(fields, "level=WARN") || !strings.Contains(line, " err=") {
			t.Errorf("a repository cache token read failed line lacks a warning level, error, or matching repo and cache fields, want all four for %s", cache)
		}
	}
}

// Every regenerated cache token reaches the boot Secrets of live issue pods in both init layouts.
// A missing or malformed token leaves the boot Secrets alone on the tick that repairs the cache.
func TestEveryWayACachesTokenChangesReachesEveryLivePod(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		remake    bool
		malformed bool
	}{
		{name: "the cache is made again", remake: true},
		{name: "the cache's Secret is lost"},
		{name: "the cache's Secret holds a malformed token", malformed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			g, _, logs := newCacheRefreshRig(t)
			legacy := spawnIssueOn(t, g, "ACME-1", cacheRepo)
			running := spawnIssueOn(t, g, "ACME-2", cacheRepo)
			initializingPod := spawnIssueOn(t, g, "ACME-3", cacheRepo)
			restarting := spawnIssueOn(t, g, "ACME-4", cacheRepo)
			unscheduled := spawnIssueOn(t, g, "ACME-5", cacheRepo)
			pods := []string{running, initializingPod, restarting, unscheduled, legacy}
			cacheStored(g, cacheRepo)
			cache := CacheSandboxName(testProject, cacheRepo)
			old := cacheSecretToken(g, cache)
			const lease = "ghs_first_acme"
			for _, pod := range pods {
				wantBootTokens(g, pod, old, lease, "the cache's token at launch")
			}

			g.editPod(initializingPod, "the store to hold the pod running workspace-init", initializing)
			g.editPod(restarting, "the store to hold the pod restarting workspace-init after a 401", func(p *corev1.Pod) {
				initializing(p)
				status := &p.Status.InitContainerStatuses[0]
				status.RestartCount = 1
				status.State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
				status.LastTerminationState.Terminated = &corev1.ContainerStateTerminated{ExitCode: 3, Reason: "Error"}
			})
			g.update(g.pod(unscheduled), func(p *corev1.Pod) {
				p.Spec.NodeName = ""
				p.Status = corev1.PodStatus{Phase: corev1.PodPending}
			})
			g.eventually("the store to hold the unscheduled pod before any init runs", func() bool {
				p := g.r.storedPod(unscheduled)
				return p != nil && p.Spec.NodeName == "" && p.Status.Phase == corev1.PodPending && len(p.Status.InitContainerStatuses) == 0
			})
			var legacySpec corev1.PodSpec
			var legacyStatus corev1.PodStatus
			g.update(g.pod(legacy), func(p *corev1.Pod) {
				// In legion-v25.2.3 workspace-fetch mounts the whole boot Secret.
				// workspace-init provisions from the feed without mounting that Secret.
				image := p.Spec.InitContainers[0].Image
				p.Spec.InitContainers = []corev1.Container{
					{
						Name: "workspace-fetch", Image: image,
						Command:      []string{"legion", "workspace-init", "fetch", "--repo", "acme/widgets", "--feed", "/legion/feed"},
						VolumeMounts: []corev1.VolumeMount{{Name: provisionVolume, MountPath: "/var/run/legion/provision", ReadOnly: true}},
						Env:          []corev1.EnvVar{{Name: "LEGION_REPOSITORY_CACHE_TOKEN_FILE", Value: "/var/run/legion/provision/LEGION_REPOSITORY_CACHE_TOKEN"}},
					},
					{
						Name: "workspace-init", Image: image,
						Command: []string{"legion", "workspace-init", "provision", "--issue", "ACME-1", "--repo", "acme/widgets",
							"--default-branch", "main", "--root", "/legion", "--credential-helper", "!legion git-credential", "--feed", "/legion/feed"},
					},
				}
				for i, v := range p.Spec.Volumes {
					if v.Name == provisionVolume {
						p.Spec.Volumes[i].Secret = &corev1.SecretVolumeSource{
							SecretName: secretName(legacy),
							Items:      []corev1.KeyToPath{{Key: provisionTokenKey, Path: provisionTokenKey}, {Key: cacheTokenKey, Path: cacheTokenKey}},
						}
					}
				}
				p.Status = runningStatusOf(p.Spec)
				fetched := *p.Status.InitContainerStatuses[0].DeepCopy()
				fetched.Name = "workspace-fetch"
				p.Status.InitContainerStatuses = append([]corev1.ContainerStatus{fetched}, p.Status.InitContainerStatuses...)
				legacySpec, legacyStatus = p.Spec, p.Status
			})
			g.eventually("the store to hold the Running pod in the legion-v25.2.3 layout", func() bool {
				p := g.r.storedPod(legacy)
				return p != nil && reflect.DeepEqual(p.Spec, legacySpec) && reflect.DeepEqual(p.Status, legacyStatus)
			})

			const malformed = "not-a-token"
			if row.malformed {
				setCacheToken(g, cache, malformed)
			} else {
				if row.remake {
					if err := g.dyn.Tracker().Delete(sandboxGVR, testNamespace, cache); err != nil {
						t.Fatal(err)
					}
					if err := g.kube.Tracker().Delete(podsGVR, testNamespace, cache); err != nil {
						t.Fatal(err)
					}
				}
				deleteCacheSecret(g, cache)
			}
			if row.remake {
				if err := g.r.EnsureRepositoryCache(g.ctx, cacheRepo); err != nil {
					t.Fatal(err)
				}
			} else {
				g.clearActions()
				refreshTick(g)
				updates := secretUpdates(g.writes())
				for _, pod := range pods {
					wantBootTokens(g, pod, old, lease, "the old token until the next tick")
					if slices.Contains(updates, secretName(pod)) {
						t.Errorf("the first tick updated %s's boot Secret, want no write until the cache token is valid", pod)
					}
				}
				if row.malformed {
					wantCacheReadWarnings(t, logs.String(), cacheRepo, cache, 1)
				} else {
					wantCacheReadWarnings(t, logs.String(), cacheRepo, cache, 0)
				}
			}

			newToken := cacheSecretToken(g, cache)
			if !cacheBearerShape.MatchString(newToken) || newToken == old {
				t.Fatalf("the cache %s did not get a different valid token, want a new token", cache)
			}
			refreshTick(g)

			logged := logs.String()
			refreshed := linesHolding(logged, cacheTokenRefreshed)
			for _, pod := range pods {
				wantBootTokens(g, pod, newToken, lease, "the cache's new token")
				var count int
				for _, line := range refreshed {
					fields := strings.Fields(line)
					if slices.Contains(fields, "sandbox="+pod) {
						count++
						if !slices.Contains(fields, "repo="+cacheRepo.String()) || !slices.Contains(fields, "cache="+cache) || !slices.Contains(fields, "level=INFO") {
							t.Errorf("%s's repository cache token refreshed line lacks the info level or matching repo and cache fields, want all three", pod)
						}
					}
				}
				if count != 1 {
					t.Errorf("the runtime logged %d repository cache token refreshed lines for %s, want one", count, pod)
				}
			}
			if len(refreshed) != len(pods) {
				t.Errorf("the runtime logged %d repository cache token refreshed lines, want %d", len(refreshed), len(pods))
			}
			for _, token := range []string{old, newToken, lease, malformed} {
				if strings.Contains(logged, token) {
					t.Error("a log line contains a token value, want no token values in logs")
				}
			}
			if row.malformed {
				hexToken := regexp.MustCompile(`[0-9a-fA-F]{64}`)
				for _, line := range linesHolding(logged, cacheTokenReadFailed) {
					if hexToken.MatchString(line) {
						t.Error("a repository cache token read failed line contains 64 hex digits, want no token values")
					}
				}
			}
		})
	}
}

// The walk keeps the last token when it cannot judge a pod or its cache.
// An available lease or cache token is refreshed independently, with one write when needed.
func TestTheCacheTokenRefreshLeavesWhatItCannotJudge(t *testing.T) {
	t.Parallel()
	const firstLease = "ghs_first_acme"
	const secondLease = "ghs_second_acme"
	next := strings.Repeat("1", 64)
	gadgets := ghrepo.MustParse("acme/gadgets")
	cache := CacheSandboxName(testProject, cacheRepo)
	gadgetCache := CacheSandboxName(testProject, gadgets)

	t.Run("pods the walk skips", func(t *testing.T) {
		t.Parallel()
		g, _, _ := newCacheRefreshRig(t)
		skipped := []struct {
			key  string
			edit func(*corev1.Pod)
			held func(*corev1.Pod) bool
		}{
			{"ACME-1", func(p *corev1.Pod) { now := metav1.Now(); p.DeletionTimestamp = &now },
				func(p *corev1.Pod) bool { return p.DeletionTimestamp != nil }},
			{"ACME-2", func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded },
				func(p *corev1.Pod) bool { return p.Status.Phase == corev1.PodSucceeded }},
			{"ACME-3", func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed },
				func(p *corev1.Pod) bool { return p.Status.Phase == corev1.PodFailed }},
			{"ACME-4", func(p *corev1.Pod) { delete(p.Labels, labelIssue) },
				func(p *corev1.Pod) bool { return p.Labels[labelIssue] == "" }},
			{"ACME-5", func(p *corev1.Pod) { p.OwnerReferences = nil },
				func(p *corev1.Pod) bool { return len(p.OwnerReferences) == 0 }},
			{"ACME-6", func(p *corev1.Pod) {
				for i, c := range p.Spec.InitContainers {
					if at := slices.Index(c.Command, "--repo"); c.Name == initContainer && at >= 0 {
						p.Spec.InitContainers[i].Command[at+1] = cacheRepo.Name()
					}
				}
			}, func(p *corev1.Pod) bool { _, named := fetchRepository(p); return !named }},
		}
		var pods []string
		for _, row := range skipped {
			pods = append(pods, spawnIssueOn(t, g, row.key, cacheRepo))
		}
		for i, row := range skipped {
			pod := pods[i]
			g.update(g.pod(pod), row.edit)
			g.eventually("the store to hold the skipped pod "+pod+" as edited", func() bool {
				p := g.r.storedPod(pod)
				return p != nil && row.held(p)
			})
		}
		old := cacheSecretToken(g, cache)
		setCacheToken(g, cache, next)
		g.clearActions()

		g.r.refreshGitHubCredentials(g.ctx)

		reads := secretReadsByName(g.requests())
		for _, pod := range pods {
			wantBootTokens(g, pod, old, firstLease, "the old cache token")
			if got := reads[secretName(pod)]; got != 0 {
				t.Errorf("the walk read %s's boot Secret %d times, want none", pod, got)
			}
		}
	})

	t.Run("a Secret another Sandbox owns", func(t *testing.T) {
		t.Parallel()
		g, _, _ := newCacheRefreshRig(t)
		pod := spawnIssueOn(t, g, "ACME-1", cacheRepo)
		boot := secretName(pod)
		editSecret(g, boot, func(s *corev1.Secret) { s.OwnerReferences[0].UID = "uid-another-sandbox" })
		before := g.secret(boot)
		setCacheToken(g, cache, next)
		g.clearActions()

		g.r.refreshGitHubCredentials(g.ctx)

		if !reflect.DeepEqual(g.secret(boot), before) {
			t.Errorf("the walk changed %s's foreign boot Secret, want it kept as it was", pod)
		}
		if updated := secretUpdates(g.writes()); slices.Contains(updated, boot) {
			t.Errorf("the walk updated %s's foreign boot Secret, want no update", pod)
		}
	})

	t.Run("a cache that has no Secret", func(t *testing.T) {
		t.Parallel()
		g, _, logs := newCacheRefreshRig(t)
		pod := spawnIssueOn(t, g, "ACME-1", cacheRepo)
		cacheStored(g, cacheRepo)
		old := cacheSecretToken(g, cache)
		if err := g.dyn.Tracker().Delete(sandboxGVR, testNamespace, cache); err != nil {
			t.Fatal(err)
		}
		deleteCacheSecret(g, cache)
		g.eventually("the cache Sandbox to leave the store", func() bool {
			s, err := g.r.storedSandbox(cache)
			return err == nil && s == nil
		})
		g.clearActions()

		for range 2 {
			refreshTick(g)
			wantBootTokens(g, pod, old, firstLease, "the old cache token")
		}

		if updated := secretUpdates(g.writes()); slices.Contains(updated, secretName(pod)) {
			t.Errorf("the ticks updated %s's boot Secret, want no update while the cache is absent", pod)
		}
		if n := len(linesHolding(logs.String(), "sandbox runtime: repository cache token")); n != 0 {
			t.Errorf("the runtime logged %d repository cache token lines, want none while the cache is absent", n)
		}
	})

	t.Run("a cache Secret the API refuses", func(t *testing.T) {
		t.Parallel()
		g, tokens, logs := newCacheRefreshRig(t)
		pods := []string{spawnIssueOn(t, g, "ACME-1", cacheRepo), spawnIssueOn(t, g, "ACME-2", cacheRepo)}
		cacheStored(g, cacheRepo)
		old := cacheSecretToken(g, cache)
		g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
			if a.(k8stesting.GetAction).GetName() == cacheSecretName(cache) {
				return true, nil, apierrors.NewForbidden(corev1.Resource("secrets"), cacheSecretName(cache), errors.New("the API refuses the cache Secret"))
			}
			return false, nil, nil
		})
		tokens.lease.Store(new("second"))

		for tick := 1; tick <= 2; tick++ {
			refreshTick(g)
			for _, pod := range pods {
				wantBootTokens(g, pod, old, secondLease, "the old cache token")
			}
			wantCacheReadWarnings(t, logs.String(), cacheRepo, cache, tick)
		}
	})

	t.Run("a mint that fails", func(t *testing.T) {
		t.Parallel()
		g, tokens, logs := newCacheRefreshRig(t)
		pods := []string{spawnIssueOn(t, g, "ACME-1", cacheRepo), spawnIssueOn(t, g, "ACME-2", cacheRepo)}
		setCacheToken(g, cache, next)
		tokens.refuse.Store(new(cacheRepo.String()))

		g.r.refreshGitHubCredentials(g.ctx)

		for _, pod := range pods {
			wantBootTokens(g, pod, next, firstLease, "the cache's new token")
		}
		failures := linesHolding(logs.String(), "sandbox runtime: provisioning token mint failed")
		if len(failures) != 1 {
			t.Errorf("the walk logged %d provisioning token mint failed lines, want one for %s", len(failures), cacheRepo)
		} else if !strings.Contains(failures[0], "repo="+cacheRepo.String()) ||
			!strings.Contains(failures[0], "level=WARN") || !strings.Contains(failures[0], " err=") {
			t.Errorf("the mint failure line lacks the repository, warning level, or error, want all three for %s", cacheRepo)
		}
	})

	t.Run("an unchanged lease", func(t *testing.T) {
		t.Parallel()
		g, _, logs := newCacheRefreshRig(t)
		pods := []string{spawnIssueOn(t, g, "ACME-1", cacheRepo), spawnIssueOn(t, g, "ACME-2", cacheRepo)}
		setCacheToken(g, cache, next)
		g.clearActions()

		g.r.refreshGitHubCredentials(g.ctx)

		for _, pod := range pods {
			wantBootTokens(g, pod, next, firstLease, "the cache's new token")
		}
		want := []string{secretName(pods[0]), secretName(pods[1])}
		if updated := slices.Sorted(slices.Values(secretUpdates(g.writes()))); !slices.Equal(updated, want) {
			t.Errorf("the walk updated Secrets %v, want one update per boot Secret: %v", updated, want)
		}
		logged := logs.String()
		if got := len(linesHolding(logged, cacheTokenRefreshed)); got != len(pods) {
			t.Errorf("the walk logged %d repository cache token refreshed lines, want %d", got, len(pods))
		}
		if got := len(linesHolding(logged, "sandbox runtime: provisioning token refreshed")); got != 0 {
			t.Errorf("the walk logged %d provisioning token refreshed lines, want none for the unchanged lease", got)
		}
	})

	t.Run("two repositories", func(t *testing.T) {
		t.Parallel()
		g, _, _ := newCacheRefreshRig(t)
		widgetsPods := []string{spawnIssueOn(t, g, "ACME-1", cacheRepo), spawnIssueOn(t, g, "ACME-2", cacheRepo)}
		gadgetPods := []string{spawnIssueOn(t, g, "ACME-3", gadgets), spawnIssueOn(t, g, "ACME-4", gadgets)}
		gadgetToken := strings.Repeat("2", 64)
		setCacheToken(g, cache, next)
		setCacheToken(g, gadgetCache, gadgetToken)

		g.r.refreshGitHubCredentials(g.ctx)

		for _, pod := range widgetsPods {
			wantBootTokens(g, pod, next, firstLease, "the new token for "+cacheRepo.String())
		}
		for _, pod := range gadgetPods {
			wantBootTokens(g, pod, gadgetToken, firstLease, "the new token for "+gadgets.String())
		}
	})

	t.Run("a conflict", func(t *testing.T) {
		t.Parallel()
		g, tokens, logs := newCacheRefreshRig(t)
		pod := spawnIssueOn(t, g, "ACME-1", cacheRepo)
		boot, cacheSecret := secretName(pod), cacheSecretName(cache)
		t2 := strings.Repeat("2", 64)
		setCacheToken(g, cache, next)
		var beforeRetry int
		conflicts := conflictSecretUpdates(g, boot, 1, func(s *corev1.Secret) {
			beforeRetry = len(g.requests())
			setCacheToken(g, cache, t2)
			s.Data[cacheTokenKey] = []byte(t2)
		})
		tokens.lease.Store(new("second"))
		g.clearActions()

		// The cache maintenance pass also reads the cache Secret. Count only the walk's reads.
		g.r.refreshGitHubCredentials(g.ctx)

		if updated := secretUpdates(g.writes()); conflicts.Load() != 1 || !slices.Equal(updated, []string{boot}) {
			t.Errorf("the walk had %d conflicts and recorded updates to %v, want one conflict and one retry of %s", conflicts.Load(), updated, boot)
		}
		wantBootTokens(g, pod, t2, secondLease, "the newer cache token written during the conflict")
		if got := len(linesHolding(logs.String(), cacheTokenRefreshed)); got != 0 {
			t.Errorf("the walk logged %d repository cache token refreshed lines for %s, want none on a lease-only retry", got, pod)
		}
		requests := g.requests()
		initialReads, retryReads := secretReadsByName(requests[:beforeRetry]), secretReadsByName(requests[beforeRetry:])
		for _, name := range []string{boot, cacheSecret} {
			if got := retryReads[name]; got != 1 {
				t.Errorf("the retry read Secret %s %d times, want once", name, got)
			}
			if got := initialReads[name]; got != 1 {
				t.Errorf("the walk read Secret %s %d times before the conflict, want once", name, got)
			}
		}
	})

	t.Run("nothing changed", func(t *testing.T) {
		t.Parallel()
		g, tokens, _ := newCacheRefreshRig(t)
		pods := []string{spawnIssueOn(t, g, "ACME-1", cacheRepo), spawnIssueOn(t, g, "ACME-2", cacheRepo)}
		cacheStored(g, cacheRepo)
		tokens.lease.Store(new("second"))
		refreshTick(g)
		g.clearActions()

		g.r.refreshGitHubCredentials(g.ctx)

		if writes := g.writes(); len(writes) != 0 {
			t.Errorf("the walk wrote %v, want no writes when both tokens are current", writes)
		}
		reads := secretReadsByName(g.requests())
		for _, pod := range pods {
			if got := reads[secretName(pod)]; got != 1 {
				t.Errorf("the walk read %s's boot Secret %d times, want once", pod, got)
			}
		}
		if got := reads[cacheSecretName(cache)]; got != 1 {
			t.Errorf("the walk read %s's cache Secret %d times, want once", cache, got)
		}
	})
}

// A launch can make a pod's cache again and write the cache's new token into the pod's boot
// Secret after the walk has read that cache's Secret and before it reads the boot Secret. The
// walk's read of the boot Secret then carries the launch's write, so its update is no conflict,
// and a token the walk decided from its earlier read of the cache would put the old cache's token
// back: the token the new cache answers 401 to. Each row makes that launch at one read of a boot
// Secret and requires the launched pod to keep the cache's current token; the second row makes it
// at the second pod of a repository, after the walk has read the cache's Secret for the first.
func TestTheWalkNeverWritesAnOlderCacheTokenOverALaunchsNewerOne(t *testing.T) {
	t.Parallel()
	const lease = "ghs_first_acme"
	cache := CacheSandboxName(testProject, cacheRepo)
	for _, row := range []struct {
		name string
		keys []string
	}{
		{name: "a launch between the reads of the cache's Secret and the pod's boot Secret", keys: []string{"ACME-1"}},
		{name: "a launch at the second pod of a repository", keys: []string{"ACME-1", "ACME-2"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			g, _, _ := newCacheRefreshRig(t)
			var pods, boots []string
			for _, key := range row.keys {
				pod := spawnIssueOn(t, g, key, cacheRepo)
				pods, boots = append(pods, pod), append(boots, secretName(pod))
			}
			newer := strings.Repeat("2", 64)
			if cacheSecretToken(g, cache) == newer {
				t.Fatal("the cache's token at launch is the launch's newer token; the row proves nothing")
			}
			var bootReads atomic.Int32
			var launched atomic.Pointer[string]
			g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				name := a.(k8stesting.GetAction).GetName()
				if !slices.Contains(boots, name) || bootReads.Add(1) != int32(len(boots)) {
					return false, nil, nil
				}
				// The launch: the cache made again with a new token, and the pod provisioned with it
				// (issuePod.provision), before the get it answers reads the boot Secret.
				setCacheToken(g, cache, newer)
				editSecret(g, name, func(s *corev1.Secret) { s.Data[cacheTokenKey] = []byte(newer) })
				launched.Store(&name)
				return false, nil, nil
			})

			g.r.refreshGitHubCredentials(g.ctx)

			boot := launched.Load()
			if boot == nil {
				t.Fatalf("the walk read the boot Secrets %d times, want each of %v read once", bootReads.Load(), boots)
			}
			pod := pods[slices.Index(boots, *boot)]
			wantBootTokens(g, pod, newer, lease, "the newer token the launch wrote")

			g.r.refreshGitHubCredentials(g.ctx)
			for _, pod := range pods {
				wantBootTokens(g, pod, newer, lease, "the cache's current token at the next walk")
			}
		})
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

func (l *namedLeases) Token(_ context.Context, role appauth.AppRole, owner string, _ []string) (appauth.Lease, error) {
	return l.lease(role, strings.ToLower(owner), "write")
}

func (l *namedLeases) ReadToken(_ context.Context, role appauth.AppRole, owner string, _ []string) (appauth.Lease, error) {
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
		o.GitHubBundles = appauth.GitHubBundles(sourceOf(leases, installs), served, renames, installed, left, appauth.RoleApps{}, claimsOfListed(listed), nil)
		o.ControllerCredential = appauth.ControllerCredential(sourceOf(leases, installs), served, renames, installed, left, listed, nil)
		o.GitHubDirs = func(repo ghrepo.Repository, roles []appauth.AppRole) []string {
			return appauth.GitHubDirs(served, renames, installed, left, listed, roles, repo)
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

// A controller's refresh goes on when the last live issue of its default owner closes: a project
// whose small owner, alpha, goes from two live issues to none while its other owner, zeta, keeps
// three. The controller's launch defaulted to alpha, the first owner sorted. The refresh still
// asks for alpha, the daemon answers the owners the project's live repositories are still of,
// zeta, and the refresher writes zeta's directory its fresh lease and leaves alpha's as it was,
// rather than refuse the whole refresh and let every token of the pod expire.
func TestAControllersRefreshGoesOnWhenItsDefaultOwnerLeavesTheProject(t *testing.T) {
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
		o.ControllerCredential = appauth.ControllerCredential(apps, served, ghrepo.Renames{}, installed, left, listed, o.Log)
		o.GitHubDirs = func(repo ghrepo.Repository, roles []appauth.AppRole) []string {
			return appauth.GitHubDirs(served, ghrepo.Renames{}, installed, left, listed, roles, repo)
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
	want := map[string]string{"alpha": "ghs_expired_alpha", "zeta": leaseNamed(appauth.Review, "zeta", "read")}
	if got := hostsTokens(t, g.secret(name), "alpha", "zeta"); !maps.Equal(got, want) {
		t.Errorf("the refresh left the controller's directories holding %v, want %v: zeta's lease fresh, alpha's as it was", got, want)
	}
}

// A change of the served names that starts or stops a configured pair resolving moves the default
// of every bundle built after it, and a live pod's refresh goes on all the same. A pair resolves
// only while the daemon serves its `to` and not its `from` (ghrepo.Renames.Moving), and a bundle's
// default is the directory the issue's repository routes to by the pairs that resolve
// (appauth's bundleDirs). So with the App installed on both owners and the claim working
// sjawhar/oh-my-pi beside the served names, so each owner's directory holds a lease of its own,
// the issue recorded on sjawhar/legion-smoke defaults to sjawhar while the daemon serves both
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
				o.CacheRepositories = listed
				o.Tokens = servingTokens{served: served, renames: renames}
				claims := claimsOfListed(func() []ghrepo.Repository { return append(listed(), ghrepo.MustParse("sjawhar/oh-my-pi")) })
				o.GitHubBundles = appauth.GitHubBundles(sourceOf(leases, installs), served, renames, installed, left, appauth.RoleApps{}, claims, nil)
				o.ControllerCredential = appauth.ControllerCredential(sourceOf(leases, installs), served, renames, installed, left, listed, nil)
				o.GitHubDirs = func(repo ghrepo.Repository, roles []appauth.AppRole) []string {
					return appauth.GitHubDirs(served, renames, installed, left, listed, roles, repo)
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

// airlockLease is what one directory of a marked slot holds: the owner whose installation minted
// its lease, and the targets its marker names.
type airlockLease struct {
	minted  string
	targets []string
}

// airlockServings are the two layouts a marker's targets are read from: an owner per installation,
// the claim's repositories of two owners and one spelled as its repository's owner never spells
// it; and a configured rename's alias directory, sjawhar, which holds the lease of the owner the
// smoke repository moved to, cybermonklabs, the App being installed on that owner alone. Each row
// gives each directory's lease in the repositories form and in the owner form.
func airlockServings() []struct {
	name                string
	serving             func(*Options)
	repositories, owner map[string]airlockLease
} {
	return []struct {
		name                string
		serving             func(*Options)
		repositories, owner map[string]airlockLease
	}{
		{"an owner per installation", servingWith(ghrepo.Renames{}, recordedSmoke, ghrepo.MustParse("sjawhar/Other-Tool"), ghrepo.MustParse("acme/widgets")),
			map[string]airlockLease{"acme": {"acme", []string{"acme/widgets"}}, "sjawhar": {"sjawhar", []string{"sjawhar/legion-smoke", "sjawhar/other-tool"}}},
			map[string]airlockLease{"acme": {"acme", []string{"acme"}}, "sjawhar": {"sjawhar", []string{"sjawhar"}}}},
		{"a configured rename's alias directory", servingRenamed(servingSmoke),
			map[string]airlockLease{"cybermonklabs": {"cybermonklabs", []string{"cybermonklabs/legion-smoke"}}, "sjawhar": {"cybermonklabs", []string{"cybermonklabs/legion-smoke"}}},
			map[string]airlockLease{"cybermonklabs": {"cybermonklabs", []string{"cybermonklabs"}}, "sjawhar": {"cybermonklabs", []string{"cybermonklabs"}}}},
	}
}

// checkAirlockMarkers holds each slot of pod's Secret to the switch: a slot whose App is the
// implement App holds, in each directory of want, the lease that owner's installation minted with
// profile's marker beside it naming want's targets, hosts.yml being Hosts' own file whole and the
// marker after it; a slot of the review App holds no marker in any directory.
func checkAirlockMarkers(t *testing.T, g *rig, pod, profile string, want map[string]airlockLease) {
	t.Helper()
	for _, role := range podKindFor(claim.RoleImplementer).roles(g.r.issueRoles) {
		secret := g.secret(roleSecretName(pod, role))
		if secret == nil {
			t.Fatalf("no Secret for the %s slot of %s", role, pod)
		}
		app := legionApp(role)
		for dir, lease := range want {
			hosts := secret.Data[GitHubHostsKey(dir)]
			token, err := ghconfig.TokenFromHosts(hosts)
			if wantToken := leaseNamed(app, lease.minted, "write"); err != nil || token != wantToken {
				t.Errorf("the %s slot's %s hosts.yml holds the token %q (%v), want %q", role, dir, token, err, wantToken)
			}
			marker, marked, err := ghconfig.AirlockOf(hosts)
			switch {
			case err != nil:
				t.Errorf("the %s slot's %s marker: %v", role, dir, err)
			case app != appauth.Implement && marked:
				t.Errorf("the %s slot, the review App's, carries the marker %+v in %s, want none", role, marker, dir)
			case app != appauth.Implement:
			case !marked:
				t.Errorf("the %s slot's %s hosts.yml carries no marker, want %s's", role, dir, profile)
			case marker.Profile != profile || !slices.Equal(marker.Targets, lease.targets):
				t.Errorf("the %s slot's %s marker = %+v, want profile %s and targets %q", role, dir, marker, profile, lease.targets)
			case !strings.HasPrefix(string(hosts), ghconfig.Hosts(token)):
				t.Errorf("the %s slot's marked %s hosts.yml =\n%s\nwant Hosts(token) whole before the marker", role, dir, hosts)
			}
		}
	}
}

// Where the airlock switch maps a role's App, every directory of its gh bundle carries the marker
// beside its lease from the pod's first Secret write on, before any refresh tick, so a role whose
// launch is told the mirror never waits on a keeper with no grant to release: the profile the
// switch names for that App, and as targets the repositories of the claim that directory's lease
// names, of the owner whose installation minted it, lowercased. A configured rename's alias
// directory names the owner the repository moved to, whose installation minted its lease. The
// roles of the App the switch does not map carry no marker, and a refresh tick that finds nothing
// changed writes no role's Secret.
func TestTheMarkerNamesTheTasksRepositoriesBesideTheLease(t *testing.T) {
	t.Parallel()
	for _, tc := range airlockServings() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(tc.serving), withOptions(airlockSwitch(&GitHubAirlock{Implement: "GITHUB_WRITE"})))
			pod := g.spawn(childSpec(t)).Sandbox.Name
			checkAirlockMarkers(t, g, pod, "GITHUB_WRITE", tc.repositories)

			g.clearActions()
			refreshTick(g)
			roleSecret := func(name string) bool {
				return slices.ContainsFunc(podKindFor(claim.RoleImplementer).roles(g.r.issueRoles), func(role claim.Role) bool { return name == roleSecretName(pod, role) })
			}
			if updated := slices.DeleteFunc(secretUpdates(g.writes()), func(name string) bool { return !roleSecret(name) }); len(updated) != 0 {
				t.Errorf("a tick with nothing changed updated %v, want no role Secret written", updated)
			}
			checkAirlockMarkers(t, g, pod, "GITHUB_WRITE", tc.repositories)
		})
	}
}

// Under the switch's owner form each marker names the owner whose installation minted the
// directory's lease and no repository, and the lease stays beside it, whatever the claim's
// repositories are.
func TestTheOwnerFormNamesTheOwnerAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range airlockServings() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(tc.serving), withOptions(airlockSwitch(&GitHubAirlock{Implement: "GITHUB_WRITE", Owner: true})))
			pod := g.spawn(childSpec(t)).Sandbox.Name
			checkAirlockMarkers(t, g, pod, "GITHUB_WRITE", tc.owner)
		})
	}
}

// The switch off is the key absent: the first tick of a daemon restarted without it rewrites each
// marked hosts.yml to Hosts' own file of the same lease, so the keeper's next tick drops the
// owner's grant and the relay goes direct. Nothing else of the Secret moves.
func TestRemovingTheSwitchRemovesTheMarker(t *testing.T) {
	t.Parallel()
	serving := servingWith(ghrepo.Renames{}, recordedSmoke, ghrepo.MustParse("acme/widgets"))
	g := newRig(t, nil, withOptions(serving), withOptions(airlockSwitch(&GitHubAirlock{Implement: "GITHUB_WRITE"})))
	pod := g.spawn(childSpec(t)).Sandbox.Name
	name := roleSecretName(pod, claim.RoleImplementer)
	dirs := []string{"acme", "sjawhar"}
	for _, dir := range dirs {
		if _, marked, err := ghconfig.AirlockOf(g.secret(name).Data[GitHubHostsKey(dir)]); err != nil || !marked {
			t.Fatalf("the implementer's %s hosts.yml before the rollback: marked %t, %v; want the marker, or the rollback proves nothing", dir, marked, err)
		}
	}
	held := maps.Clone(g.secret(name).Data)

	r2 := secondRuntime(t, g, func(o *Options) {
		serving(o)
		airlockSwitch(nil)(o)
	})()
	r2.refreshGitHubCredentials(g.ctx)

	after := g.secret(name).Data
	for _, dir := range dirs {
		hosts := after[GitHubHostsKey(dir)]
		token, err := ghconfig.TokenFromHosts(hosts)
		if want := leaseNamed(appauth.Implement, dir, "write"); err != nil || token != want {
			t.Fatalf("the implementer's %s hosts.yml after the rollback holds %q (%v), want %q", dir, token, err, want)
		}
		if string(hosts) != ghconfig.Hosts(token) {
			t.Errorf("the implementer's %s hosts.yml after the rollback =\n%s\nwant Hosts' own file of its lease:\n%s", dir, hosts, ghconfig.Hosts(token))
		}
		delete(after, GitHubHostsKey(dir))
		delete(held, GitHubHostsKey(dir))
	}
	if !maps.EqualFunc(after, held, func(a, b []byte) bool { return string(a) == string(b) }) {
		t.Errorf("the rollback's tick changed the implementer's Secret beside its hosts.yml: %v, was %v", slices.Sorted(maps.Keys(after)), slices.Sorted(maps.Keys(held)))
	}
}
