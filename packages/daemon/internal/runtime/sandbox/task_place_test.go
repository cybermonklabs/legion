package sandbox

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

func TestPlacedPodUsesOneSandboxPerTask(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withWaitsToTheirSpan())
	shared := g.spawn(rootSpec(t))
	review := withTaskPlace(workerSpec(t), runtime.PlacePod, "review")
	review.Checkout = runtime.TaskCheckout{RequestID: "r44-first", Base: taskCheckoutBase}
	first := g.spawn(review)
	want := keyedPodName(review.Claim, review.Issue, review.Place.Branch)
	if first.Sandbox.Name != want {
		t.Errorf("placed launch locator names %s, want its task's Sandbox %s", first.Sandbox.Name, want)
	}
	same := g.spawn(withTaskPlace(testSpec(t, otherToken, claim.RoleReviewer, testTree), runtime.PlacePod, "review"))
	another := withTaskPlace(testSpec(t, claim.Token("legion-legion-legion-208-planner"), claim.RolePlanner, testTree), runtime.PlacePod, "plan")
	other := g.spawn(another)
	if first.Sandbox.PodUID == shared.Sandbox.PodUID {
		t.Errorf("the task and the issue both run in pod %s", shared.Sandbox.PodUID)
	}
	if first.Sandbox.Name != same.Sandbox.Name || first.Sandbox.PodUID != same.Sandbox.PodUID {
		t.Errorf("two launches of the same task use %s/%s and %s/%s", first.Sandbox.Name, first.Sandbox.PodUID, same.Sandbox.Name, same.Sandbox.PodUID)
	}
	if want := keyedPodName(another.Claim, another.Issue, another.Place.Branch); other.Sandbox.Name != want || other.Sandbox.PodUID == first.Sandbox.PodUID {
		t.Errorf("another task's locator is %+v, want a separate pod in %s", other.Sandbox, want)
	}
	for _, loc := range []runtime.Locator{first, other} {
		s := g.sandbox(loc.Sandbox.Name)
		if s == nil || s.Labels[labelProject] != testProject || s.Labels[labelIssue] != testTree || s.Labels[labelTree] != testTree {
			t.Errorf("Sandbox %s is missing the issue and tree labels: %+v", loc.Sandbox.Name, s)
		}
	}
	pod := g.pod(first.Sandbox.Name)
	if pod == nil || len(pod.Spec.InitContainers) == 0 {
		t.Fatal("the task pod has no workspace init")
	}
	init := pod.Spec.InitContainers[0].Command
	if !slices.Contains(init, "--task-branch") || !slices.Contains(init, review.Place.Branch) || !slices.Contains(init, "--task-revision") || !slices.Contains(init, review.Place.At) {
		t.Errorf("task-pod workspace-init received %v, want its branch and revision", init)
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
	if got := containerNamed(t, pod.Spec, workerContainer).WorkingDir; got != TreeRoot {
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

func TestPlacedPodDoesNotAdoptAReadyWarmPod(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1, withWaitsToTheirSpan())
	guest := g.awaitReadyGuests(1)[0]
	spec := withTaskPlace(workerSpec(t), runtime.PlacePod, "review")
	loc := g.spawn(spec)
	want := keyedPodName(spec.Claim, spec.Issue, spec.Place.Branch)
	if loc.Sandbox.Name != want || loc.Sandbox.Name == guest.Name {
		t.Errorf("task ran in %s rather than its fresh Sandbox %s (warm pod %s)", loc.Sandbox.Name, want, guest.Name)
	}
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
	spec := withTaskPlace(workerSpec(t), runtime.PlacePod, "test")
	loc := g.spawn(spec)
	want := keyedPodName(spec.Claim, spec.Issue, spec.Place.Branch)
	if loc.Sandbox.Name != want {
		t.Errorf("kept-volume task ran in %s, want %s", loc.Sandbox.Name, want)
	}
	for _, v := range g.pod(loc.Sandbox.Name).Spec.Volumes {
		if v.Name != issueVolume {
			continue
		}
		if pvc := v.PersistentVolumeClaim; pvc == nil || pvc.ClaimName != "issue-"+want || pvc.ClaimName == "issue-"+shared.Sandbox.Name {
			t.Fatalf("task's persistent volume = %+v, want issue-%s and not the issue's volume", pvc, want)
		}
		return
	}
	t.Fatal("task pod has no work volume")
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
		s := d.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: uid})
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

func TestReviewCapabilityReadsTheExactKeyedPod(t *testing.T) {
	t.Parallel()
	g, keyed := keyedPodFixture(t)
	old, live := g.r.podContractOf(keyed.Sandbox.Name)
	made, err := strconv.Atoi(old.Recorded)
	if !live || err != nil {
		t.Fatalf("read the keyed pod's contract: %+v, live %t, error %v", old, live, err)
	}
	g.r.contracts.SHA256ReviewHeads = made + 1
	g.r.contracts.Daemon = made + 1
	shared := g.spawn(rootSpec(t))
	sharedContract, live := g.r.podContractOf(shared.Sandbox.Name)
	if !live || sharedContract.Recorded != strconv.Itoa(made+1) || shared.Sandbox.PodUID == keyed.Sandbox.PodUID {
		t.Fatalf("the issue pod must be a distinct, compatible pod: %+v, live %t", sharedContract, live)
	}

	if reason, lacks := g.r.PodLacksSHA256ReviewHeadsFor(runtime.Known{Claim: keyed.Claim, Locator: &keyed}); !lacks || !strings.Contains(reason.Text, "64-digit") {
		t.Errorf("the awaited keyed pod's capability = %+v, lacks %t; want the 64-digit gap", reason, lacks)
	}
	if reason, lacks := g.r.PodLacksSHA256ReviewHeadsFor(runtime.Known{Claim: shared.Claim, Locator: &shared}); lacks {
		t.Errorf("the compatible issue pod reports a gap: %+v", reason)
	}
	stale := keyed
	keyedSandbox := *keyed.Sandbox
	keyedSandbox.PodUID = "replaced-pod"
	stale.Sandbox = &keyedSandbox
	stale.Incarnation = runtime.SandboxIncarnation(stale.Sandbox.PodUID, stale.Sandbox.Generation)
	if reason, lacks := g.r.PodLacksSHA256ReviewHeadsFor(runtime.Known{Claim: stale.Claim, Locator: &stale}); lacks {
		t.Errorf("the replaced keyed pod's locator acquired a gap from the live pod: %+v", reason)
	}
}

func TestPlacedPodWorkspaceReadUsesTheRequestedPod(t *testing.T) {
	t.Parallel()
	g, keyed := keyedPodFixture(t)
	shared := g.spawn(rootSpec(t))
	sharedReads := readingLauncher(t, g, rootToken, shared.Sandbox.PodUID)
	taskReads := readingLauncher(t, g, workerToken, keyed.Sandbox.PodUID)
	work, err := g.r.PodWorkspaceWorkOf(g.ctx, testTree, keyed.Sandbox.PodUID, nil)
	if err != nil || work.PodUID != keyed.Sandbox.PodUID || taskReads.Load() != 1 || sharedReads.Load() != 0 {
		t.Errorf("task pod workspace read = %+v, %v with %d task reads and %d issue reads; want one task read only", work, err, taskReads.Load(), sharedReads.Load())
	}
}

func TestTreeCleanupDeletesTheTaskPodAndIssuePod(t *testing.T) {
	t.Parallel()
	testPlacedPodRemoval(t, func(g *rig) error { return g.r.CleanupTree(g.ctx, testTree) })
}

func TestSuspendingATaskSandboxEndsThatPodAndKeepsTheIssuePod(t *testing.T) {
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
	spec := withTaskPlace(workerSpec(t), runtime.PlacePod, "test")
	g.spawn(spec)
	other := childSpec(t)
	other.Tree = other.Issue
	kept := g.spawn(other)
	want := keyedPodName(spec.Claim, spec.Issue, spec.Place.Branch)
	if g.sandbox(want) == nil || g.pod(want) == nil {
		t.Errorf("before removal, the placed launch did not make its own Sandbox and pod %s", want)
	}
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
	for _, name := range []string{shared.Sandbox.Name, want} {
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
