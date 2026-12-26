package sandbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const taskRevision = "f2f134541b30dfa5160a5d1ce5e17b76c967c661"
const taskCopyBranchEnv = "LEGION_TASK_COPY_BRANCH"
const taskCopyRevisionEnv = "LEGION_TASK_COPY_REVISION"
const taskCheckoutRequestEnv = "LEGION_TASK_CHECKOUT_REQUEST_ID"
const taskCheckoutBaseEnv = "LEGION_TASK_CHECKOUT_BASE"
const taskCheckoutBase = "0bd13b864f5ab77e76d19ea879f78215329d82f8"

func withTaskPlace(spec runtime.SpawnSpec, kind runtime.PlaceKind, task string) runtime.SpawnSpec {
	spec.Place = runtime.Place{Kind: kind, Task: task, Branch: "legion/" + spec.Issue + "." + task, At: taskRevision}
	return spec
}

func locatedPod(t *testing.T, g *rig, loc runtime.Locator) (*sandbox, *corev1.Pod) {
	t.Helper()
	s, pod := g.sandbox(loc.Sandbox.Name), g.pod(loc.Sandbox.Name)
	if s == nil || pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
		t.Fatalf("the locator names the Sandbox %s and the pod %s, which do not exist together", loc.Sandbox.Name, loc.Sandbox.PodUID)
	}
	if owner := metav1.GetControllerOf(pod); owner == nil || owner.UID != s.UID {
		t.Fatalf("the pod %s is not controlled by its locator's Sandbox %s (uid %s): %+v", pod.UID, s.Name, s.UID, owner)
	}
	return s, pod
}

func TestPlacedPodUsesOneSandboxPerTask(t *testing.T) {
	t.Parallel()
	const runningBranch = "legion/LEGION-208.running"
	store := &replacementTaskStore{fakeStore: newFakeStore(), branches: []string{runningBranch}}
	g := newRig(t, nil, withWaitsToTheirSpan(), withOptions(func(o *Options) { o.Store = store }))
	shared := g.spawn(rootSpec(t))
	_, issuePod := locatedPod(t, g, shared)
	const restoreBranchesEnv = "LEGION_WORKSPACE_TASK_BRANCHES"
	if got := envOf(issuePod.Spec.InitContainers[0])[restoreBranchesEnv]; got != runningBranch {
		t.Fatalf("issue pod's workspace-init restores branches %q, want %q", got, runningBranch)
	}
	review := withTaskPlace(workerSpec(t), runtime.PlacePod, "review")
	review.TaskScope = true
	var bound runtime.Locator
	review.PrepareTaskPodStart = func(_ context.Context, loc runtime.Locator) error {
		if state, connected := g.r.launchers.state(review.Claim, loc.Sandbox.PodUID); !connected || state.Child != nil {
			t.Errorf("claim %s is not at an idle launcher before the custody write: connected %t, state %+v", review.Claim, connected, state)
		}
		bound = loc
		return nil
	}
	review.Checkout = runtime.TaskCheckout{RequestID: "r44-first", Base: taskCheckoutBase}
	first := g.spawn(review)
	if bound.Claim != first.Claim || bound.Incarnation != first.Incarnation || bound.Sandbox == nil || *bound.Sandbox != *first.Sandbox {
		t.Fatalf("bound task process = %+v, want the launched process %+v", bound, first)
	}
	same := g.spawn(withTaskPlace(testSpec(t, otherToken, claim.RoleReviewer, testTree), runtime.PlacePod, "review"))
	other := g.spawn(withTaskPlace(testSpec(t, claim.Token("legion-legion-legion-208-planner"), claim.RolePlanner, testTree), runtime.PlacePod, "plan"))
	if want := keyedPodName(review.Claim, review.Issue, review.Place.Branch); first.Sandbox.Name != want {
		t.Errorf("placed task uses Sandbox %s, want %s derived from %s", first.Sandbox.Name, want, review.Place.Branch)
	}
	if first.Sandbox.Name == shared.Sandbox.Name || first.Sandbox.PodUID == shared.Sandbox.PodUID {
		t.Errorf("the task runs in the issue's Sandbox and pod: %+v and %+v", first.Sandbox, shared.Sandbox)
	}
	if first.Sandbox.Name != same.Sandbox.Name || first.Sandbox.PodUID != same.Sandbox.PodUID {
		t.Errorf("two launches of the same task use %s/%s and %s/%s", first.Sandbox.Name, first.Sandbox.PodUID, same.Sandbox.Name, same.Sandbox.PodUID)
	}
	for _, loc := range []runtime.Locator{first, shared} {
		if other.Sandbox.Name == loc.Sandbox.Name || other.Sandbox.PodUID == loc.Sandbox.PodUID {
			t.Errorf("another task's locator is %+v, want a Sandbox and pod apart from %+v", other.Sandbox, loc.Sandbox)
		}
	}
	for _, loc := range []runtime.Locator{first, other} {
		s, _ := locatedPod(t, g, loc)
		if s.Labels[labelProject] != testProject || s.Labels[labelIssue] != testTree || s.Labels[labelTree] != testTree {
			t.Errorf("Sandbox %s is missing the issue and tree labels: %+v", loc.Sandbox.Name, s.Labels)
		}
	}
	_, pod := locatedPod(t, g, first)
	if len(pod.Spec.InitContainers) == 0 {
		t.Fatal("the task pod has no workspace init")
	}
	init := pod.Spec.InitContainers[0].Command
	if !slices.Contains(init, "--task-branch") || !slices.Contains(init, review.Place.Branch) || !slices.Contains(init, "--task-revision") || !slices.Contains(init, review.Place.At) {
		t.Errorf("task-pod workspace-init received %v, want its branch and revision", init)
	}
	if got := envOf(pod.Spec.InitContainers[0])[restoreBranchesEnv]; got != "" {
		t.Errorf("task pod's workspace-init restores the issue's running branches %q", got)
	}
	for _, arg := range []struct{ flag, value string }{
		{"--task-checkout-id", review.Checkout.RequestID},
		{"--task-checkout-base", review.Checkout.Base},
	} {
		i := slices.Index(init, arg.flag)
		if i < 0 || i+1 == len(init) || init[i+1] != arg.value {
			t.Errorf("task-pod workspace-init received %v, want %s %s", init, arg.flag, arg.value)
		}
	}
	if got := pod.Spec.Containers[0].WorkingDir; got != TreeRoot {
		t.Errorf("launcher container starts in %s, want the volume root %s", got, TreeRoot)
	}
	env := startEnv(lastStart(t, g, review.Claim))
	if env[taskCopyBranchEnv] != review.Place.Branch || env[taskCopyRevisionEnv] != review.Place.At {
		t.Errorf("the task pod's start frame did not name the task copy: branch %q, revision %q", env[taskCopyBranchEnv], env[taskCopyRevisionEnv])
	}
	if env[taskCheckoutRequestEnv] != review.Checkout.RequestID || env[taskCheckoutBaseEnv] != review.Checkout.Base {
		t.Errorf("task pod start frame checkout = (%q, %q), want (%q, %q)", env[taskCheckoutRequestEnv], env[taskCheckoutBaseEnv], review.Checkout.RequestID, review.Checkout.Base)
	}
}

func TestPlacedPodStartsASourceOnlyRepositoryChecker(t *testing.T) {
	t.Parallel()
	spec := sourceCheckerSpec(t)
	g := newRig(t, nil, withProjectTokens(&namedLeases{}), withTestBootTimeout())
	pod := startPlacedChecker(t, g, spec)
	slot, _ := spec.Claim.Slot()
	if got := slotHostsToken(t, g, pod.Name, claim.Role(slot)); got != "ghs_review_write_sjawhar" {
		t.Fatal("the checker's slot did not receive the review App's credential")
	}
}

func TestPlacedPodUsesTheSourceCheckersExistingRepositoryScope(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const sourceToken = "ghs_source_checker"
	spec := sourceCheckerSpec(t)
	spec.Repository = ghrepo.MustParse(repo)
	spec.TaskRepositoryCredential = &runtime.TaskGitHubRole{App: "review", Profile: "architect"}
	minted := 0
	g := newRig(t, nil, withProjectTokens(&namedLeases{}), withTestBootTimeout(), withOptions(func(o *Options) {
		o.GitHubRepositoryCredential = func(_ context.Context, role appauth.RepositoryLeaseRole, repository ghrepo.Repository) (ghconfig.Bundle, error) {
			if role.App != appauth.Review || role.Profile != "architect" || repository.String() != repo {
				t.Errorf("credential request = %s/%s on %s, want review/architect on %s", role.App, role.Profile, repository, repo)
			}
			minted++
			return ghconfig.Bundle{Default: "acme", Dirs: map[string]ghconfig.Rendered{
				"acme": ghconfig.Render(sourceToken, string(role.App), staticCredentialExpiry),
			}}, nil
		}
	}))
	pod := startPlacedChecker(t, g, spec)
	slot, _ := spec.Claim.Slot()
	if got := slotHostsToken(t, g, pod.Name, claim.Role(slot)); got != sourceToken || minted == 0 {
		t.Fatal("the keyed checker did not receive its repository-only credential")
	}
	start := lastStart(t, g, spec.Claim)
	if start.GitHubCredential == nil || start.GitHubCredential.TokenDigest != shimwire.GitHubTokenDigest(sourceToken) {
		t.Fatal("the checker's start did not require the repository-only credential")
	}
	secret := g.secret(roleSecretName(pod.Name, claim.Role(slot)))
	if _, exposesOtherOwner := secret.Data[GitHubHostsKey("sjawhar")]; exposesOtherOwner {
		t.Fatal("the checker's slot also exposes a credential for another owner")
	}
}

func sourceCheckerSpec(t *testing.T) runtime.SpawnSpec {
	t.Helper()
	// The worker spec has resolved the source repository's checker, but the
	// executing team's plan has no definition for it.
	token, err := claim.AgentToken(testProject, testTree, "task-source-checker")
	if err != nil {
		t.Fatal(err)
	}
	spec := withTaskPlace(testSpec(t, token, "checker", testTree), runtime.PlacePod, "source-check")
	spec.PlanRole, spec.RoleType, spec.TaskScope = true, "testing", true
	return spec
}

func startPlacedChecker(t *testing.T, g *rig, spec runtime.SpawnSpec) *corev1.Pod {
	t.Helper()
	token := spec.Claim
	slot, _ := token.Slot()
	name := keyedPodName(token, spec.Issue, spec.Place.Branch)
	type result struct {
		loc runtime.Locator
		err error
	}
	started := make(chan result, 1)
	go func() {
		loc, err := g.r.Spawn(g.ctx, spec)
		started <- result{loc, err}
	}()
	g.eventually("the checker's keyed pod to be observed", func() bool {
		view, err := g.r.view(name)
		return err == nil && view.pod != nil
	})
	pod := g.r.storedPod(name)
	secretName := roleSecretName(name, claim.Role(slot))
	hello := shimwire.LauncherHello{Sandbox: name, PodUID: string(pod.UID), Role: string(slot), LauncherID: "source-checker", CredentialWait: true}
	secret := g.secret(secretName)
	if secret != nil {
		g.eventually("the checker's launcher Secret to be bound to its pod", func() bool {
			secret = g.secret(secretName)
			return secret != nil && secret.Annotations[launcherPodUIDAnnotation] == string(pod.UID)
		})
		hello.Token = string(secret.Data[LauncherTokenFile])
	}
	if handler, _, reason := g.r.LauncherResolver()(hello); handler == nil {
		t.Errorf("the checker's launcher was refused: %s", reason)
	} else {
		g.serveRigLauncher(handler.(*launcherSession), token, 0)
	}
	launch := testwait.Receive(t, "the checker's launch result", started)
	if launch.err != nil {
		t.Fatalf("spawn the source-only checker: %v", launch.err)
	}
	_, pod = locatedPod(t, g, launch.loc)
	if !KeyedSandbox(token, pod.Name) {
		t.Fatalf("checker started in %s, want its keyed Sandbox", pod.Name)
	}
	lastStart(t, g, token)
	return pod
}

func TestPlacedPodsKeepDistinctSourceCopies(t *testing.T) {
	t.Parallel()
	for _, task := range []string{"default/d", "default/check"} {
		t.Run(task, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)), withWaitsToTheirSpan())
			g.spawn(rootSpec(t))
			a := workerSpec(t)
			a.Place = runtime.Place{Kind: runtime.PlacePod, Task: "default/d", Branch: "legion/LEGION-208.source-2-default-d-aaaaaaaaaaaa", At: taskRevision}
			b := testSpec(t, otherToken, claim.RoleReviewer, testTree)
			b.Place = runtime.Place{Kind: runtime.PlacePod, Task: task, Branch: "legion/LEGION-208.source-3-default-d-bbbbbbbbbbbb", At: taskRevision}
			first, second := g.spawn(a), g.spawn(b)
			if first.Sandbox.Name == second.Sandbox.Name || first.Sandbox.PodUID == second.Sandbox.PodUID {
				t.Errorf("two source copies share their Sandbox or pod: %+v and %+v", first.Sandbox, second.Sandbox)
			}
			volumes := make([]string, 0, 2)
			for _, placed := range []struct {
				spec runtime.SpawnSpec
				loc  runtime.Locator
			}{{a, first}, {b, second}} {
				pod := g.pod(placed.loc.Sandbox.Name)
				if pod == nil || g.sandbox(placed.loc.Sandbox.Name) == nil || len(pod.Spec.InitContainers) == 0 {
					t.Fatalf("no provisioned Sandbox and pod for %+v", placed.loc.Sandbox)
				}
				init := pod.Spec.InitContainers[0].Command
				i := slices.Index(init, "--task-branch")
				if i < 0 || i+1 == len(init) || init[i+1] != placed.spec.Place.Branch {
					t.Errorf("pod %s workspace-init = %v, want --task-branch %s", pod.Name, init, placed.spec.Place.Branch)
				}
				for _, volume := range pod.Spec.Volumes {
					if volume.Name == issueVolume && volume.PersistentVolumeClaim != nil {
						volumes = append(volumes, volume.PersistentVolumeClaim.ClaimName)
					}
				}
			}
			if len(volumes) != 2 || volumes[0] == volumes[1] {
				t.Errorf("task pods' persistent volume claims = %v, want one each", volumes)
			}
			again := g.resumeNext(second, &b)
			if again.Sandbox.Name != second.Sandbox.Name || again.Sandbox.PodUID != second.Sandbox.PodUID {
				t.Errorf("the second placement relaunched in %+v, want its existing pod %+v", again.Sandbox, second.Sandbox)
			}
		})
	}
}

// A task identifier can be 64 bytes and an issue key long, but a DNS label and a label value hold at
// most 63 characters.
func TestAPlacedPodOfALongIssueAndTaskFitsKubernetesNames(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withWaitsToTheirSpan())
	issue := strings.Repeat("WIDGETS", 10) + "-12345678"
	spec := func(role claim.Role) runtime.SpawnSpec {
		token, err := claim.NewToken(testProject, issue, role)
		if err != nil {
			t.Fatal(err)
		}
		return testSpec(t, token, role, issue)
	}
	locs := []runtime.Locator{
		g.spawn(spec(claim.RoleArchitect)),
		g.spawn(withTaskPlace(spec(claim.RoleTester), runtime.PlacePod, strings.Repeat("t", 63)+"a")),
		g.spawn(withTaskPlace(spec(claim.RolePlanner), runtime.PlacePod, strings.Repeat("t", 63)+"b")),
	}
	sandboxes := map[string]bool{}
	for _, loc := range locs {
		s, pod := locatedPod(t, g, loc)
		sandboxes[s.Name] = true
		for _, name := range []string{s.Name, pod.Name} {
			if errs := validation.IsDNS1123Label(name); len(errs) > 0 {
				t.Errorf("the name %q is no Kubernetes hostname: %v", name, errs)
			}
		}
		for _, labels := range []map[string]string{s.Labels, pod.Labels} {
			for key, value := range labels {
				if errs := validation.IsValidLabelValue(value); len(errs) > 0 {
					t.Errorf("Sandbox %s carries the label %s=%q, which Kubernetes refuses: %v", s.Name, key, value, errs)
				}
			}
		}
	}
	if len(sandboxes) != len(locs) {
		t.Errorf("the issue and its two tasks run in the Sandboxes %v, want one each", sandboxes)
	}
}

func TestPlacedPodDoesNotAdoptAReadyWarmPod(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1, withWaitsToTheirSpan())
	guest := g.awaitReadyGuests(1)[0]
	loc := g.spawn(withTaskPlace(workerSpec(t), runtime.PlacePod, "review"))
	if loc.Sandbox.Name == guest.Name {
		t.Errorf("the task ran in the warm pod's Sandbox %s", guest.Name)
	}
	locatedPod(t, g, loc)
	if virtual, err := g.r.VirtualWorkspaceOf(loc); virtual || err != nil {
		t.Errorf("task pod's virtual workspace = %t, %v; want a nonvirtual workspace", virtual, err)
	}
	if len(g.adoptionsOf(guest.Name)) != 0 || g.sandbox(guest.Name).Labels[labelIssue] != "" {
		t.Error("the task adopted a warm pod")
	}
}

func TestPlacedPodUsesItsOwnKeptVolume(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)), withWaitsToTheirSpan())
	shared := g.spawn(rootSpec(t))
	loc := g.spawn(withTaskPlace(workerSpec(t), runtime.PlacePod, "test"))
	s, pod := locatedPod(t, g, loc)
	disk := podDiskSource(t, pod.Spec).PersistentVolumeClaim
	if disk == nil || !slices.ContainsFunc(s.Spec.VolumeClaimTemplates, func(c volumeClaimTemplate) bool { return disk.ClaimName == c.Metadata.Name+"-"+s.Name }) {
		t.Fatalf("the task's pod takes its disk from %+v, want the claim of a volume claim template of its own Sandbox %s", disk, s.Name)
	}
	if issueDisk := podDiskSource(t, g.pod(shared.Sandbox.Name).Spec).PersistentVolumeClaim; issueDisk == nil || issueDisk.ClaimName == disk.ClaimName {
		t.Errorf("the task's pod and the issue's pod take their disks from %+v and %+v, want two kept volumes", disk, issueDisk)
	}
}

func TestPlacedWorktreeStartsInTheIssueSandboxWithATaskCopyRequest(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withWaitsToTheirSpan())
	issue := rootSpec(t)
	issue.Place.Kind = runtime.PlaceIssue
	shared := g.spawn(issue)
	issueStart := lastStart(t, g, issue.Claim)
	if startEnv(issueStart)[taskCopyBranchEnv] != "" || !slices.Contains(issueStart.Argv, "--warm-codegraph") {
		t.Error("an issue placement no longer starts with only the shared workspace")
	}
	spec := withTaskPlace(workerSpec(t), runtime.PlaceWorktree, "test")
	spec.Checkout = runtime.TaskCheckout{RequestID: "r44-kept", Base: taskCheckoutBase}
	loc := g.spawn(spec)
	if loc.Sandbox.Name != shared.Sandbox.Name || loc.Sandbox.PodUID != shared.Sandbox.PodUID {
		t.Fatalf("worktree uses %s/%s; want the issue pod %s/%s", loc.Sandbox.Name, loc.Sandbox.PodUID, shared.Sandbox.Name, shared.Sandbox.PodUID)
	}
	start := lastStart(t, g, spec.Claim)
	env := startEnv(start)
	if got := env["LEGION_WORKSPACE"]; got != "/legion/workspaces/sjawhar/legion-smoke/legion-208" {
		t.Errorf("LEGION_WORKSPACE = %q, want the issue copy", got)
	}
	if env[taskCopyBranchEnv] != spec.Place.Branch || env[taskCopyRevisionEnv] != spec.Place.At {
		t.Errorf("start frame task copy request = (%q, %q), want (%q, %q)", env[taskCopyBranchEnv], env[taskCopyRevisionEnv], spec.Place.Branch, spec.Place.At)
	}
	if env[taskCheckoutRequestEnv] != spec.Checkout.RequestID || env[taskCheckoutBaseEnv] != spec.Checkout.Base {
		t.Errorf("kept pod start frame checkout = (%q, %q), want (%q, %q)", env[taskCheckoutRequestEnv], env[taskCheckoutBaseEnv], spec.Checkout.RequestID, spec.Checkout.Base)
	}
	if slices.Contains(start.Argv, "--warm-codegraph") {
		t.Error("the worktree launch still starts codegraph in the issue's working copy")
	}
}

func TestPlacedIssueJoinerSkipsCodegraphWarmup(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withWaitsToTheirSpan())
	first := rootSpec(t)
	issue := g.spawn(first)
	if !slices.Contains(lastStart(t, g, first.Claim).Argv, "--warm-codegraph") {
		t.Fatal("the first launch did not request CodeGraph warm-up")
	}

	joiner := workerSpec(t)
	joiner.Place.Kind = runtime.PlaceIssue
	joiner.SkipCodegraphWarmup = true
	loc := g.spawn(joiner)
	if loc.Sandbox.PodUID != issue.Sandbox.PodUID {
		t.Fatalf("the joiner launched in pod %s, want %s", loc.Sandbox.PodUID, issue.Sandbox.PodUID)
	}
	if slices.Contains(lastStart(t, g, joiner.Claim).Argv, "--warm-codegraph") {
		t.Error("the joiner requested CodeGraph warm-up in the first session's copy")
	}
}

func TestColdWorktreeLaunchLeavesItsPinnedCopyToRoleInit(t *testing.T) {
	t.Parallel()
	spec := withTaskPlace(workerSpec(t), runtime.PlaceWorktree, "test")
	const otherBranch = "legion/LEGION-208.other"
	store := &replacementTaskStore{fakeStore: newFakeStore(), branches: []string{otherBranch, spec.Place.Branch}}
	g := newRig(t, nil, withWaitsToTheirSpan(), withOptions(func(o *Options) { o.Store = store }))
	loc := g.spawn(spec)
	_, pod := locatedPod(t, g, loc)
	init := slices.IndexFunc(pod.Spec.InitContainers, func(c corev1.Container) bool { return c.Name == "workspace-init" })
	if init < 0 {
		t.Fatal("the issue pod has no workspace-init container")
	}
	if got := envOf(pod.Spec.InitContainers[init])["LEGION_WORKSPACE_TASK_BRANCHES"]; got != otherBranch {
		t.Errorf("workspace-init restores %q, want only %q so role init can create %s at its pinned revision", got, otherBranch, spec.Place.Branch)
	}
}

func TestLaunchCannotSupplyTheRuntimeTaskCopyRequest(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	for _, name := range []string{taskCopyBranchEnv, taskCopyRevisionEnv, taskCheckoutRequestEnv, taskCheckoutBaseEnv} {
		spec := workerSpec(t)
		spec.Env = map[string]string{name: "not-a-runtime-request"}
		if _, err := g.r.prepare(spec); err == nil {
			t.Errorf("a launch spec was allowed to set %s", name)
		}
	}
}

func keyedPodFixture(t *testing.T) (*rig, runtime.Locator) {
	t.Helper()
	spec := workerSpec(t)
	r, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	l := launchOf(t, r, spec)
	l.name = keyedPodName(spec.Claim, spec.Issue, "test")
	s := r.sandboxManifest(l)
	s.UID, s.CreationTimestamp = "uid-sandbox-keyed", metav1.NewTime(rigNow)
	s.Spec.PodTemplate, s.Spec.OperatingMode = r.podTemplate(l), modeRunning
	u, err := encodeSandbox(s)
	if err != nil {
		t.Fatal(err)
	}
	pod := podObject(s.Name, "uid-pod-keyed", string(s.UID), s.Spec.PodTemplate.Metadata.Labels, runningStatus())
	pod.Spec = s.Spec.PodTemplate.Spec
	pod.Spec.ServiceAccountName = "former-task-account"
	for i := range pod.Spec.Containers {
		if pod.Spec.Containers[i].Name == runtime.IssuePodContainer {
			pod.Spec.Containers[i].Image = nextImage
		}
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name: roleSecretName(s.Name, claim.RoleTester), Namespace: testNamespace,
		Annotations:     map[string]string{launcherPodUIDAnnotation: string(pod.UID), annotationIssue: spec.Issue},
		OwnerReferences: pod.OwnerReferences,
	}, Data: map[string][]byte{LauncherTokenFile: []byte("keyed-launcher-token")}}
	g := newRig(t, []k8sruntime.Object{u, pod, secret}, withWaitsToTheirSpan())
	loc := r.locatorFor(spec.Claim, spec.Role, pod.UID, spec.Generation)
	loc.Sandbox.Name = l.name
	return g, loc
}

func TestKeyedPodAuthenticatesItsLauncherAndAcceptsItsLocator(t *testing.T) {
	t.Parallel()
	g, loc := keyedPodFixture(t)
	hello := rigLauncherHello(g, loc.Sandbox.Name, loc.Sandbox.PodUID, claim.RoleTester)
	accept := g.r.LauncherResolver()
	if handler, _, reason := accept(hello); handler == nil {
		t.Errorf("the keyed pod's correct launcher hello was refused: %s", reason)
	}
	wrong := hello
	wrong.Token = "wrong-token"
	if handler, _, _ := accept(wrong); handler != nil {
		t.Error("the keyed pod accepted a wrong launcher token")
	}
	if err := g.r.checkLocator(loc); err != nil {
		t.Errorf("a locator of the keyed Sandbox was refused: %v", err)
	}
	wrongLoc := loc
	wrongLoc.Claim = childToken
	if err := g.r.checkLocator(wrongLoc); err == nil {
		t.Error("a keyed locator for another issue was accepted")
	}
}

func TestKeyedPodLaunchersKeepBothConnections(t *testing.T) {
	t.Parallel()
	d := testLaunchers()
	connect := func(uid string) *launcherSession {
		s := d.accept(workerToken, testTree, shimwire.LauncherHello{PodUID: uid})
		close(s.ready)
		t.Cleanup(s.close)
		return s
	}
	first, second := connect("issue-pod"), connect("task-pod")
	if !d.current(first) || !d.current(second) {
		t.Fatal("connecting the same claim in a task pod displaced its issue pod's launcher")
	}
	for _, s := range []*launcherSession{first, second} {
		if _, ok := d.state(workerToken, s.podUID); !ok {
			t.Errorf("the claim's ready launcher in %s cannot be read", s.podUID)
		}
	}
	if replacement := connect("task-pod"); !d.current(first) || d.current(second) || !d.current(replacement) {
		t.Fatal("reconnecting did not replace just the task pod's connection")
	}
}

func TestKeyedPodCredentialRefreshUsesRecordedSlot(t *testing.T) {
	t.Parallel()
	g, loc := keyedPodFixture(t)
	g.store.mu.Lock()
	g.store.claims = []supervise.Claim{{Project: testProject, Issue: testTree, Token: loc.Claim, Role: claim.RoleImplementer, Generation: loc.Sandbox.Generation, Locator: &loc}}
	g.store.mu.Unlock()
	holders, err := g.r.slotHolders(g.ctx, []string{testTree})
	if err != nil {
		t.Fatal(err)
	}
	slot, _ := loc.Claim.Slot()
	if got := g.r.slotAppRole(holders, SandboxName(loc.Claim), slot, ""); got != claim.RoleTester {
		t.Errorf("shared pod inherited the task pod's credential role: %s", got)
	}
	if got := g.r.slotAppRole(holders, loc.Sandbox.Name, slot, ""); got != claim.RoleImplementer {
		t.Errorf("task pod lost its recorded credential role: got %s, want implementer", got)
	}
}

func TestAKeyedPodIsReadAndReplacedByItsIssueUnderItsOwnName(t *testing.T) {
	t.Parallel()
	g, keyed := keyedPodFixture(t)
	shared := g.spawn(rootSpec(t))
	roles := []claim.Role{claim.RoleTester}
	if drift, err := g.r.IssuePodDrift(g.ctx, testTree, keyed.Sandbox.PodUID, roles); err != nil || !slices.ContainsFunc(drift, func(d runtime.DriftReason) bool {
		return d.Kind == runtime.DriftAccount && strings.Contains(d.Text, "former-task-account")
	}) {
		t.Errorf("the keyed pod's drift = %v, %v; want the task's former service account", drift, err)
	}
	if _, err := g.r.IssuePodDrift(g.ctx, testTree, "missing-pod", roles); !errors.Is(err, runtime.ErrPodGone) {
		t.Errorf("drift of a missing pod = %v, want %v", err, runtime.ErrPodGone)
	}
	if name, held := g.r.KeyedPod(testTree, keyed.Sandbox.PodUID); !held || name != keyed.Sandbox.Name {
		t.Errorf("the held task pod resolves to %q, %t; want %s", name, held, keyed.Sandbox.Name)
	}
	asked := 0
	if err := g.r.ReplaceIssuePod(g.ctx, testTree, keyed.Sandbox.PodUID, func(context.Context) error { asked++; return nil }); err != nil {
		t.Errorf("replacement of the task pod: %v", err)
	}
	if s := g.sandbox(keyed.Sandbox.Name); asked != 1 || s.mode() != modeSuspended {
		t.Errorf("replacement consulted its fence %d times and left the task's Sandbox %s", asked, s.mode())
	}
	if name, held := g.r.KeyedPod(testTree, keyed.Sandbox.PodUID); !held || name != keyed.Sandbox.Name {
		t.Errorf("the displaced task pod resolves to %q, %t; want %s", name, held, keyed.Sandbox.Name)
	}
	if pod := g.pod(shared.Sandbox.Name); pod == nil || string(pod.UID) != shared.Sandbox.PodUID {
		t.Errorf("replacement displaced the issue's pod %s", shared.Sandbox.PodUID)
	}
}

func TestTreeCleanupDeletesTheTaskPodAndIssuePod(t *testing.T) {
	t.Parallel()
	testPlacedPodRemoval(t, func(g *rig) error { return g.r.CleanupTree(g.ctx, testTree) })
}

func TestSuspendingAPlacedTaskSandboxEndsThatPodAndKeepsTheIssuePod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withWaitsToTheirSpan())
	shared := g.spawn(rootSpec(t))
	spec := withTaskPlace(workerSpec(t), runtime.PlacePod, "test")
	task := g.spawn(spec)
	if task.Sandbox.Name == shared.Sandbox.Name {
		t.Fatalf("the placed launch took the issue's Sandbox %s", shared.Sandbox.Name)
	}
	if err := g.r.SuspendIssueSandbox(g.ctx, task.Sandbox.Name, spec.Issue, spec.Tree, authorized); err != nil {
		t.Fatalf("suspend the task pod's Sandbox: %v", err)
	}
	if g.sandbox(task.Sandbox.Name) != nil || g.pod(task.Sandbox.Name) != nil {
		t.Errorf("the task pod's Sandbox %s or its pod stands after the suspension deleted it", task.Sandbox.Name)
	}
	if g.sandbox(shared.Sandbox.Name) == nil || g.pod(shared.Sandbox.Name) == nil {
		t.Errorf("the suspension of the task pod took the issue's own pod %s", shared.Sandbox.Name)
	}
}

func TestOrphanSweepDeletesTheTaskPodAndIssuePodOfAClosedTree(t *testing.T) {
	t.Parallel()
	testPlacedPodRemoval(t, func(g *rig) error {
		g.store.close(testTree)
		return g.r.ReconcileOrphans(g.ctx, nil, 0)
	})
}

func testPlacedPodRemoval(t *testing.T, remove func(*rig) error) {
	t.Helper()
	g := newRig(t, nil, withWaitsToTheirSpan())
	shared := g.spawn(rootSpec(t))
	task := g.spawn(withTaskPlace(workerSpec(t), runtime.PlacePod, "test"))
	other := childSpec(t)
	other.Tree = other.Issue
	kept := g.spawn(other)
	if task.Sandbox.Name == shared.Sandbox.Name {
		t.Fatalf("before removal, the placed launch ran in the issue's Sandbox %s", shared.Sandbox.Name)
	}
	locatedPod(t, g, task)
	if err := remove(g); err != nil {
		t.Fatal(err)
	}
	deletes := map[string]metav1.DeletionPropagation{}
	for _, action := range g.dyn.Actions() {
		deletion, ok := action.(k8stesting.DeleteAction)
		if !ok || deletion.GetResource() != sandboxGVR {
			continue
		}
		policy := deletion.GetDeleteOptions().PropagationPolicy
		if policy != nil {
			deletes[deletion.GetName()] = *policy
		}
	}
	for _, name := range []string{shared.Sandbox.Name, task.Sandbox.Name} {
		if g.sandbox(name) != nil {
			t.Errorf("the tree's Sandbox %s survived removal", name)
		}
		if deletes[name] != metav1.DeletePropagationForeground {
			t.Errorf("the delete of %s used %q propagation, want foreground to remove its pod", name, deletes[name])
		}
	}
	if g.sandbox(kept.Sandbox.Name) == nil || g.pod(kept.Sandbox.Name) == nil {
		t.Error("removing a tree deleted a pod of another tree")
	}
}
