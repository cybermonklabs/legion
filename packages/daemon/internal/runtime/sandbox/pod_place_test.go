package sandbox

import (
	"errors"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
	slots, building := g.r.IssuePodSlots(testTree)
	if building {
		t.Error("the live pod reads as one that a launch still builds")
	}
	for _, name := range []claim.Agent{"architect", "reviewer", "place-1", "place-2"} {
		if !slices.Contains(slots, name) {
			t.Errorf("the live pod's slots = %v, want %s among them", slots, name)
		}
	}
	if got, building := g.r.IssuePodSlots("LEGION-7777"); got != nil || building {
		t.Errorf("the slots of an issue with no pod = %v (building %t), want none and no launch", got, building)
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

func TestTheSlotsOfAPodThatALaunchBuildsAreKnownBeforeThePodIsThere(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withFreePlaces(2))
	g.setHold(true)
	name := SandboxName(deploymentImplementer)
	if got, building := g.r.IssuePodSlots(testTree); got != nil || building {
		t.Fatalf("before the first launch the slots = %v (building %t), want none and no launch", got, building)
	}
	release, err := g.r.lockPod(g.ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if got, building := g.r.IssuePodSlots(testTree); got != nil || !building {
		t.Errorf("while a launch holds the turn of the pod and has written no Sandbox, the slots = %v (building %t), want none yet", got, building)
	}
	release()

	g.launcher(deploymentImplementer)
	launched := make(chan error, 1)
	go func() {
		_, err := g.r.Spawn(g.ctx, testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
		launched <- err
	}()
	g.eventually("the store to hold the running Sandbox, which has no pod yet", func() bool {
		s, err := g.r.storedSandbox(name)
		return err == nil && s != nil && s.mode() == modeRunning
	})
	slots, building := g.r.IssuePodSlots(testTree)
	if pod := g.r.storedPod(name); pod != nil {
		t.Fatalf("the pod %s is there already, so this reads no template", pod.UID)
	}
	if building || !slices.Contains(slots, "place-1") || !slices.Contains(slots, "place-2") {
		t.Errorf("the slots of the coming pod = %v (building %t), want place-1 and place-2 among them", slots, building)
	}
	g.setHold(false)
	if err := testwait.Receive(t, "the launch", launched); err != nil {
		t.Fatal(err)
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

func secretVerbs(g *rig, name string) []string {
	var verbs []string
	for _, request := range secretRequests(g) {
		if request.name == name {
			verbs = append(verbs, request.verb)
		}
	}
	return verbs
}

func TestAFreePlaceCostsOnlyItsCreateAndItsBinding(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withFreePlaces(3))
	places := []claim.Role{"place-1", "place-2", "place-3"}
	first := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	name := first.Sandbox.Name
	for _, place := range places {
		if got, want := secretVerbs(g, roleSecretName(name, place)), []string{"create", "update"}; !slices.Equal(got, want) {
			t.Errorf("the pod's launch sent %v for the Secret of %s, want %v", got, place, want)
		}
	}
	wantBound(t, g, name, first.Sandbox.PodUID, append(slices.Clone(claim.Roles), places...)...)

	g.clearActions()
	second := g.spawn(testSpec(t, podPlaceToken(t, "place-1"), claim.RoleReviewer, testTree))
	if second.Sandbox.PodUID != first.Sandbox.PodUID {
		t.Fatalf("the agent started in pod %s, want the running pod %s", second.Sandbox.PodUID, first.Sandbox.PodUID)
	}
	for _, place := range places[1:] {
		if got := secretVerbs(g, roleSecretName(name, place)); len(got) != 0 {
			t.Errorf("the start in place-1 sent %v for the Secret of %s, want nothing", got, place)
		}
	}
	for _, role := range append(slices.Clone(claim.Roles), "place-1") {
		if got := secretVerbs(g, roleSecretName(name, role)); len(got) == 0 || got[0] != "get" {
			t.Errorf("the start in place-1 sent %v for the Secret of %s, want its binding read", got, role)
		}
	}
}

func TestADaemonThatHoldsNoBindingOfAFreePlaceReadsIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		edit func(*corev1.Secret)
		want string
	}{
		"bound to the pod":      {edit: func(*corev1.Secret) {}},
		"bound to another pod":  {edit: func(s *corev1.Secret) { s.Annotations[launcherPodUIDAnnotation] = "uid-another-pod" }, want: unboundLaunchers},
		"another Sandbox's own": {edit: func(s *corev1.Secret) { s.OwnerReferences = nil }, want: unboundLaunchers},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withFreePlaces(2))
			loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
			secret := roleSecretName(loc.Sandbox.Name, "place-2")
			editSecret(g, secret, tc.edit)
			restarted := secondRuntime(t, g, func(o *Options) { o.FreePlaces = 2 })()
			s, err := restarted.storedSandbox(loc.Sandbox.Name)
			if err != nil || s == nil {
				t.Fatalf("the restarted runtime's store holds Sandbox %v (%v)", s, err)
			}
			g.clearActions()
			if got, err := restarted.launcherBound(g.ctx, s, restarted.storedPod(loc.Sandbox.Name), &launch{}); err != nil || got != tc.want {
				t.Errorf("launcherBound = %q, %v, want %q", got, err, tc.want)
			}
			if got := secretVerbs(g, secret); !slices.Equal(got, []string{"get"}) {
				t.Errorf("the restarted runtime sent %v for the Secret of place-2, want one read", got)
			}
		})
	}
}

func TestAPodBuildWritesOverSecretsThatItsFirstAbsentOneDidNotForetell(t *testing.T) {
	t.Parallel()
	spec := func(t *testing.T) runtime.SpawnSpec {
		return testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree)
	}
	rewritten := func(t *testing.T, g *rig, loc runtime.Locator, role claim.Role, old string) {
		t.Helper()
		secret := g.secret(roleSecretName(loc.Sandbox.Name, role))
		if !ownedBySandbox(secret.OwnerReferences, g.sandbox(loc.Sandbox.Name).UID) {
			t.Errorf("the Secret of %s has the owner %+v, want the Sandbox", role, secret.OwnerReferences)
		}
		if token := string(secret.Data[LauncherTokenFile]); token == "" || token == old {
			t.Errorf("the Secret of %s holds the token %q, want a new one", role, token)
		}
		wantBound(t, g, loc.Sandbox.Name, loc.Sandbox.PodUID, role)
	}
	t.Run("one that an earlier Sandbox of the name left", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil, withFreePlaces(2))
		left := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name: roleSecretName(SandboxName(deploymentImplementer), "place-1"), Namespace: testNamespace, UID: "uid-left",
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "agents.x-k8s.io/v1beta1", Kind: "Sandbox", Name: SandboxName(deploymentImplementer), UID: "uid-earlier"}},
			},
			Data: map[string][]byte{LauncherTokenFile: []byte("left")},
		}
		if err := g.kube.Tracker().Add(left); err != nil {
			t.Fatal(err)
		}
		loc := g.spawn(spec(t))
		for _, role := range append(slices.Clone(claim.Roles), "place-1", "place-2") {
			rewritten(t, g, loc, role, "left")
		}
	})
	t.Run("the Sandbox's own, of which the first was deleted", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil, withFreePlaces(2))
		first := g.spawn(spec(t))
		roles := append(slices.Clone(claim.Roles), "place-1", "place-2")
		old := map[claim.Role]string{}
		for _, role := range roles {
			old[role] = string(g.secret(roleSecretName(first.Sandbox.Name, role)).Data[LauncherTokenFile])
		}
		if err := g.kube.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("secrets"), testNamespace, roleSecretName(first.Sandbox.Name, roles[0])); err != nil {
			t.Fatal(err)
		}
		second := g.spawnReplacing(testSpec(t, podPlaceToken(t, "reviewer"), claim.RoleReviewer, testTree))
		if second.Sandbox.PodUID == first.Sandbox.PodUID {
			t.Fatal("the start kept a pod that lacks a launcher Secret, want it replaced")
		}
		for _, role := range roles {
			rewritten(t, g, second, role, old[role])
		}
	})
}

func TestAPodWhoseFreePlaceWasLeftUnboundIsReplaced(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withFreePlaces(2))
	first := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	name := first.Sandbox.Name
	place := roleSecretName(name, "place-1")
	editSecret(g, roleSecretName(name, claim.RoleTester), func(s *corev1.Secret) { s.Annotations[launcherPodUIDAnnotation] = "uid-another-pod" })
	refused := false
	g.kube.PrependReactor("update", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		secret := a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret)
		if secret.Name != place || refused || secret.Annotations[launcherPodUIDAnnotation] == first.Sandbox.PodUID {
			return false, nil, nil
		}
		refused = true
		return true, nil, apierrors.NewForbidden(corev1.Resource("secrets"), place, errors.New("the binding is refused"))
	})
	reviewer := testSpec(t, podPlaceToken(t, "reviewer"), claim.RoleReviewer, testTree)
	g.waitOutReports(reviewer)
	if err := failedLaunch(t, g, reviewer); err == nil || !strings.Contains(err.Error(), "bind its role launchers to the new pod") {
		t.Fatalf("Spawn = %v, want the launch failed on the binding of place-1", err)
	}
	half := string(g.pod(name).UID)
	if half == first.Sandbox.PodUID {
		t.Fatal("the failed launch left the first pod, want the pod that it bound in part")
	}
	wantBound(t, g, name, half, claim.Roles...)

	next := g.spawnReplacing(nextGeneration(reviewer, 2))
	if next.Sandbox.PodUID == half {
		t.Fatalf("the start kept pod %s, whose place-1 is not bound to it, want it replaced", half)
	}
	wantBound(t, g, name, next.Sandbox.PodUID, append(slices.Clone(claim.Roles), "place-1", "place-2")...)
}
