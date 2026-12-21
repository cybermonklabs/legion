package sandbox

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// Suspend of a role's current process stops that child through its launcher and nothing else: the
// issue Sandbox stays Running, so every sibling role in the pod keeps running, and the role's
// Secret and session stay for a Resume.
func TestSuspendStopsOnlyTheRecordedRoleProcess(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	root := g.spawn(rootSpec(t))
	loc := g.spawn(workerSpec(t))
	g.clearActions()
	if err := g.r.Suspend(g.ctx, loc); err != nil {
		t.Fatal(err)
	}
	name := SandboxName(workerToken)
	stops := 0
	for _, frame := range g.sent(workerToken) {
		if stop, ok := frame.(shimwire.LauncherStop); ok {
			stops++
			if stop.Generation != loc.Sandbox.Generation {
				t.Fatalf("stop of generation %d, want the recorded %d", stop.Generation, loc.Sandbox.Generation)
			}
		}
	}
	if stops != 1 {
		t.Fatalf("%d stops sent to the tester's launcher, want 1", stops)
	}
	for _, frame := range g.sent(rootToken) {
		if _, ok := frame.(shimwire.LauncherStop); ok {
			t.Fatal("the architect's launcher was sent a stop for the tester's suspension")
		}
	}
	expectSteps(t, steps(t, g.writes(), name))
	if g.sandbox(name).mode() != modeRunning || g.secret(roleSecretName(name, claim.RoleTester)) == nil {
		t.Fatal("suspend changed the issue pod or removed what a resume needs")
	}
	if obs, err := g.r.Probe(g.ctx, root); err != nil || obs.Kind != runtime.Alive {
		t.Fatalf("the architect after the tester's suspension: %s, %v", obs.Kind, err)
	}
}

// A locator that is no longer the role's current process is already stopped (decision 3d): a
// newer generation of the same role in the same pod, a pod the controller replaced, or no pod.
// Nothing is written and no stop is sent.
func TestSuspendWithAStaleLocator(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	stopsOf := func(g *rig) int {
		n := 0
		for _, frame := range g.sent(workerToken) {
			if _, ok := frame.(shimwire.LauncherStop); ok {
				n++
			}
		}
		return n
	}
	t.Run("a newer generation of the role is left alone", func(t *testing.T) {
		g := newRig(t, nil)
		old := g.spawn(workerSpec(t))
		if err := g.r.Suspend(g.ctx, old); err != nil {
			t.Fatal(err)
		}
		spec := workerSpec(t)
		spec.Generation = old.Sandbox.Generation + 1
		newer := g.spawn(spec)
		g.clearActions()
		stops := stopsOf(g)
		if err := g.r.Suspend(g.ctx, old); err != nil {
			t.Fatalf("a stale locator is stopped, not an error: %v", err)
		}
		if writes := g.writes(); len(writes) > 0 || stopsOf(g) != stops {
			t.Fatalf("a stale Suspend wrote %v and sent %d stops", writes, stopsOf(g)-stops)
		}
		if newer.Sandbox.PodUID != old.Sandbox.PodUID {
			t.Fatalf("the newer generation ran in pod %s, want the same issue pod %s", newer.Sandbox.PodUID, old.Sandbox.PodUID)
		}
		if obs, err := g.r.Probe(g.ctx, newer); err != nil || obs.Kind != runtime.Alive {
			t.Fatalf("the newer generation after the stale Suspend: %s, %v", obs.Kind, err)
		}
	})
	t.Run("a pod the controller recreated is not the recorded process", func(t *testing.T) {
		g := newRig(t, nil)
		loc := g.spawn(workerSpec(t))
		g.recreatePod(name, loc.Sandbox.PodUID)
		g.clearActions()
		if err := g.r.Suspend(g.ctx, loc); err != nil {
			t.Fatal(err)
		}
		if writes := g.writes(); len(writes) > 0 || stopsOf(g) != 0 {
			t.Fatalf("Suspend of the replaced pod's process wrote %v and sent %d stops", writes, stopsOf(g))
		}
	})
	t.Run("no pod", func(t *testing.T) {
		g := newRig(t, nil)
		loc := g.spawn(workerSpec(t))
		g.setHold(true)
		if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
			t.Fatal(err)
		}
		g.eventually("the store to lose the pod", func() bool { return g.r.storedPod(name) == nil })
		g.clearActions()
		if err := g.r.Suspend(g.ctx, loc); err != nil {
			t.Fatal(err)
		}
		if writes := g.writes(); len(writes) > 0 || stopsOf(g) != 0 {
			t.Fatalf("Suspend with no pod wrote %v and sent %d stops", writes, stopsOf(g))
		}
	})
}

// Release is claim-scoped. It stops at most the role process and MUST NOT delete, suspend or
// otherwise change its issue Sandbox, even when this runtime sees no sibling role: the tree's
// reserved cleanup (store.CleanupReservedTree, then CleanupTree) alone deletes issue Sandboxes.
func TestReleaseNeverDeletesTheIssueSandbox(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	for label, locate := range map[string]func(runtime.Locator) *runtime.Locator{
		"current": func(loc runtime.Locator) *runtime.Locator { return &loc },
		"stale": func(runtime.Locator) *runtime.Locator {
			stale := sandboxLocator(workerToken, "uid-pod-long-gone")
			return &stale
		},
		"no locator": func(runtime.Locator) *runtime.Locator { return nil },
	} {
		t.Run(label, func(t *testing.T) {
			g := newRig(t, nil)
			g.issueLaunchers(workerToken)
			loc := g.spawn(workerSpec(t))
			if label != "current" {
				if err := g.r.Suspend(g.ctx, loc); err != nil {
					t.Fatal(err)
				}
			}
			g.clearActions()
			if err := g.r.Release(g.ctx, runtime.Known{Claim: workerToken, Locator: locate(loc)}); err != nil {
				t.Fatal(err)
			}
			if g.sandbox(name) == nil || g.pod(name) == nil || g.sandbox(name).mode() != modeRunning {
				t.Fatal("claim release changed the issue pod; only the durable issue-resource cleanup may do that")
			}
			for _, write := range g.writes() {
				if write.resource == "sandboxes" {
					t.Fatalf("claim release wrote the issue Sandbox: %+v", write)
				}
			}
			if err := g.r.Release(g.ctx, runtime.Known{Claim: workerToken}); err != nil {
				t.Fatalf("releasing an already released claim: %v", err)
			}
		})
	}
}

// Release takes the claim once. A claim paired with another claim's locator is refused before
// anything is sent or deleted: releasing one claim never ends another's Sandbox or process.
func TestReleaseRefusesALocatorOfAnotherClaim(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.spawn(workerSpec(t))
	other := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	g.clearActions()
	if err := g.r.Release(g.ctx, runtime.Known{Claim: workerToken, Locator: &other}); err == nil || !strings.Contains(err.Error(), string(otherToken)) {
		t.Fatalf("Release = %v, want a refusal naming the locator's claim", err)
	}
	for _, token := range []claim.Token{workerToken, otherToken} {
		for _, frame := range g.sent(token) {
			if _, ok := frame.(shimwire.LauncherStop); ok {
				t.Fatalf("the refused release sent %s's launcher a stop", token)
			}
		}
	}
	if writes := g.writes(); len(writes) > 0 {
		t.Fatalf("the refused release wrote %v", writes)
	}
	if g.sandbox(SandboxName(workerToken)) == nil {
		t.Fatal("a refused release deleted the issue sandbox")
	}
}

// The daemon reads its claims before it sweeps, and a retry after boot sweeps at a grace of 0
// while it launches claims, so a claim launched after that read is missing from known. Its tree's
// lifecycle is open, as its launch's own lifecycle check required: the sweep keeps its Sandbox,
// whether the launch has finished or is still waiting for its pod.
func TestTheOrphanSweepKeepsTheSandboxesOfALiveTreeUnknownClaimsLaunched(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	var known []runtime.Known // read before either launch
	g.spawn(workerSpec(t))
	g.setHold(true)
	g.launcher(childToken)
	launching := make(chan error, 1)
	go func() {
		_, err := g.r.Spawn(g.ctx, childSpec(t))
		launching <- err
	}()
	g.eventually("the launching child issue's sandbox in the runtime's store", func() bool {
		_, ok, _ := g.r.sandboxes.GetStore().GetByKey(testNamespace + "/" + SandboxName(childToken))
		return ok
	})
	if err := g.r.ReconcileOrphans(g.ctx, known, 0); err != nil {
		t.Fatal(err)
	}
	if g.sandbox(SandboxName(workerToken)) == nil {
		t.Fatal("a sandbox launched after the claims were read was swept as an orphan")
	}
	if g.sandbox(SandboxName(childToken)) == nil {
		t.Fatal("a sandbox still launching was swept as an orphan")
	}
	g.setHold(false)
	if err := <-launching; err != nil {
		t.Fatalf("the child issue's launch: %v", err)
	}
}

// A launch of a claim that begins while the sweep deletes a leftover Sandbox under the claim's
// name waits for that delete, then launches into a Sandbox of its own: it never takes up the
// leftover the delete then takes from under it, which would cost the claim a launch.
func TestALaunchBegunDuringAnOrphansDeleteWaitsForIt(t *testing.T) {
	t.Parallel()
	leftover := SandboxName(workerToken)
	var armed atomic.Bool
	got := make(chan struct{}, 1)
	launching := make(chan error, 1)
	var g *rig
	hooks := &sandboxHooks{
		beforeDelete: func(name string) {
			if name != leftover || !armed.CompareAndSwap(true, false) {
				return
			}
			go func() {
				_, err := g.r.Spawn(g.ctx, workerSpec(t))
				launching <- err
			}()
			// The launch reads the claim's Sandbox as soon as nothing holds it back; give it the
			// chance before this delete goes ahead.
			select {
			case <-got:
			case <-time.After(time.Second):
			}
		},
		afterGet: func(name string) {
			if name == leftover {
				select {
				case got <- struct{}{}:
				default:
				}
			}
		},
	}
	g = newRig(t, []k8sruntime.Object{
		sandboxObject(t, leftover, "uid-sandbox-leftover", modeSuspended, claimLabels(claim.RoleTester)),
	}, withSandboxHooks(hooks))
	g.launcher(workerToken)
	// The leftover's tree had its cleanup confirmed; the launch is its re-admission's.
	g.store.close(testTree)
	armed.Store(true)
	if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
		t.Fatal(err)
	}
	if armed.Load() {
		t.Fatal("the sweep never deleted the leftover")
	}
	if err := <-launching; err != nil {
		t.Fatalf("the launch begun during the leftover's delete: %v", err)
	}
	if s := g.sandbox(leftover); s == nil || s.UID == "uid-sandbox-leftover" {
		t.Fatalf("the claim's sandbox after its launch is %+v, want one of its own", s)
	}
}

// The sweep deletes the project's Sandboxes of a tree whose cleanup confirmed (or that has no
// lifecycle), only past the grace, and in the foreground, as the tree cleanup does
// (deleteSandbox). A Sandbox of a live tree survives whatever claims are known, with or without a
// locator: a suspended role has no locator while its issue is still in the live tree (N3), and a
// claim launched after the daemon read its claims is missing from known. The image
// probe's Sandbox is no claim's and is the probe's own to delete (#1266), and one whose labels name
// no issue and tree is kept and reported: what cannot be told apart from a live tree's is never
// deleted.
func TestTheOrphanSweepDeletesOnlySandboxesOfClosedTreesPastTheGrace(t *testing.T) {
	t.Parallel()
	orphan := claim.Token("legion-legion-legion-9-planner")
	probe := "legion-probe-legion-1d10089a0000"
	unlabelled := "legion-legion-legion-77"
	g := newRig(t, []k8sruntime.Object{
		sandboxObject(t, SandboxName(orphan), "uid-sandbox-orphan", modeSuspended,
			map[string]string{labelProject: testProject, labelTree: "LEGION-9", labelIssue: "LEGION-9"}),
		sandboxObject(t, SandboxName(rootToken), "uid-sandbox-root", modeSuspended, claimLabels(claim.RoleArchitect)),
		sandboxObject(t, probe, "uid-sandbox-probe", modeRunning, map[string]string{labelProject: testProject, labelProbe: "image"}),
		sandboxObject(t, unlabelled, "uid-sandbox-unlabelled", modeSuspended, map[string]string{labelProject: testProject}),
	})
	g.store.close("LEGION-9")
	deletes := map[string]metav1.DeleteOptions{}
	g.dyn.PrependReactor("delete", "sandboxes", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		delete := action.(k8stesting.DeleteAction)
		deletes[delete.GetName()] = delete.GetDeleteOptions()
		return false, nil, nil
	})
	created := g.sandbox(SandboxName(orphan)).CreationTimestamp.Time
	g.now.Store(new(created.Add(time.Minute)))
	if err := g.r.ReconcileOrphans(g.ctx, nil, 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	if g.sandbox(SandboxName(orphan)) == nil {
		t.Fatal("an orphan inside the grace was deleted")
	}
	g.now.Store(new(created.Add(3 * time.Minute)))
	if err := g.r.ReconcileOrphans(g.ctx, nil, 2*time.Minute); err == nil || !strings.Contains(err.Error(), unlabelled) {
		t.Fatalf("sweep past the grace = %v, want the unlabelled Sandbox %s reported", err, unlabelled)
	}
	if g.sandbox(SandboxName(orphan)) != nil {
		t.Fatal("an orphan of a closed tree past the grace survived")
	}
	if policy := deletes[SandboxName(orphan)].PropagationPolicy; policy == nil || *policy != metav1.DeletePropagationForeground {
		t.Fatalf("the orphan's delete propagation = %v, want foreground, so its PVC is gone before its Sandbox is", policy)
	}
	if g.sandbox(SandboxName(rootToken)) == nil {
		t.Fatal("the live tree's root Sandbox, and with it the issue's volume, was deleted though no claim of it was known")
	}
	for _, kept := range []string{probe, unlabelled} {
		if g.sandbox(kept) == nil {
			t.Fatalf("Sandbox %s was swept as an orphan", kept)
		}
	}
}

func TestRetiredSandboxIsExcludedFromRuntimeInventory(t *testing.T) {
	t.Parallel()
	const retiredName = "legion-legion-cache-acme-widgets-d782c874"
	retiredLabels := map[string]string{labelProject: testProject, "legion.dev/cache": "true"}
	retired := withClaimTemplate(t, sandboxRunning(t, retiredName, retiredLabels, "cache"), "cache")
	retired.SetAnnotations(map[string]string{"legion.dev/cache-repo": "acme/widgets"})
	retiredPod := podObject(retiredName, recorded, string(retired.GetUID()), retiredLabels, runningStatus())
	retiredPod.Spec = corev1.PodSpec{Containers: []corev1.Container{{Name: "cache", Image: testImage}}}

	orphanLabels := map[string]string{labelProject: testProject, labelTree: "LEGION-9", labelIssue: "LEGION-9"}
	orphan := sandboxRunning(t, "legion-legion-legion-9", orphanLabels, "roles")
	for _, u := range []*unstructured.Unstructured{retired, orphan} {
		if err := unstructured.SetNestedField(u.Object, "high", "spec", "podTemplate", "metadata", "labels", labelGatewayClass); err != nil {
			t.Fatal(err)
		}
	}
	g := newRig(t, []k8sruntime.Object{retired, retiredPod, orphan}, withoutController())
	sandboxes := g.dyn.Resource(sandboxGVR).Namespace(testNamespace)
	if err := rejectLegacyIssueSandboxes(g.ctx, sandboxes, testProject, g.opts.IssueDisks(), g.opts.Log); err != nil {
		t.Fatalf("boot census rejected existing objects: %v", err)
	}
	if _, exists, err := g.r.sandboxes.GetStore().GetByKey(testNamespace + "/" + orphan.GetName()); err != nil || !exists {
		t.Fatalf("issue Sandbox in informer: %t, %v", exists, err)
	}
	if _, exists, err := g.r.sandboxes.GetStore().GetByKey(testNamespace + "/" + retiredName); err != nil || exists {
		t.Errorf("retired Sandbox in informer: %t, %v, want absent", exists, err)
	}
	if g.r.storedPod(retiredName) != nil {
		t.Error("retired pod was loaded into the pod informer")
	}
	for resource, actions := range map[string][]k8stesting.Action{"sandboxes": g.dyn.Actions(), "pods": g.kube.Actions()} {
		watches := 0
		for _, action := range actions {
			if action.Matches("watch", resource) {
				watches++
				selector := action.(k8stesting.WatchAction).GetWatchRestrictions().Labels
				if selector.Matches(labels.Set(retiredLabels)) || !selector.Matches(labels.Set(orphanLabels)) {
					t.Errorf("%s watch selector %q must exclude the retired object and include the issue", resource, selector)
				}
			}
		}
		if watches == 0 {
			t.Errorf("no watch on %s", resource)
		}
	}

	targets, err := g.r.GatewayClassDifferences(g.ctx)
	if err != nil || len(targets) != 1 || targets[0].SandboxUID != string(orphan.GetUID()) {
		t.Errorf("gateway-class differences = %+v, %v; want only the issue Sandbox", targets, err)
	}
	target := runtime.GatewayClassTarget{Sandbox: retiredName, SandboxUID: string(retired.GetUID())}
	if got, err := g.r.WriteGatewayClass(g.ctx, target); err != nil || got.Outcome != runtime.GatewayClassGone {
		t.Errorf("write of a previously queued gateway-class target = %+v, %v; want gone", got, err)
	}
	g.store.close("LEGION-9")
	if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
		t.Errorf("orphan sweep: %v", err)
	}
	if g.sandbox(orphan.GetName()) != nil {
		t.Error("the orphaned issue Sandbox survived the sweep")
	}
	got, err := sandboxes.Get(g.ctx, retiredName, metav1.GetOptions{})
	if err != nil || !reflect.DeepEqual(got, retired) {
		t.Errorf("retired Sandbox disappeared or changed: %v, %v", got, err)
	}
}

// The sweep decides on a Sandbox as the informer held it, and takes the pod's launch turn only once
// its tree looks closed. An issue of that closed tree can be re-admitted in between — a child
// re-admitted as a root of its own, whose launch keeps the suspended Sandbox, relabelled for the
// new tree with its UID unchanged (TestAnOrphanRootKeepsTheSandboxItsOldTreeLeft), and runs a pod
// in it before the sweep's turn comes. The delete is fenced to what the decision read, as the
// controller branch's is (TestAControllerSandboxWrittenSinceItsDeleteWasDecidedStays): the
// re-admitted issue keeps its running Sandbox on this sweep and on the next, which reads the
// Sandbox under its live tree. Its Sandbox owns no volume claim template, the shape this runtime
// makes for an issue, so the launch relabels it rather than replacing it
// (TestALaunchReplacesTheIssueSandboxOfTheSupersededDiskShape).
func TestAnIssueSandboxReadmittedSinceItsDeleteWasDecidedStays(t *testing.T) {
	t.Parallel()
	orphan := claim.Token("legion-legion-legion-209-architect")
	name := SandboxName(orphan)
	oldTree := map[string]string{labelProject: testProject, labelTree: labelValue(testTree), labelIssue: labelValue("LEGION-209")}
	spec := testSpec(t, orphan, claim.RoleArchitect, "LEGION-209")
	spec.Tree = "LEGION-209"
	var g *rig
	var loc runtime.Locator
	store := &readmittingStore{fakeStore: newFakeStore(), tree: testTree}
	store.readmit = func() { loc = g.spawn(spec) }
	g = newRig(t, []k8sruntime.Object{sandboxObject(t, name, "uid-sandbox-old-tree", modeSuspended, oldTree)},
		withOptions(func(o *Options) { o.Store = store }))
	g.dyn.PrependReactor("delete", "sandboxes", fenceSandboxDeletes(g))
	store.close(testTree)
	if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
		t.Fatal(err)
	}
	if !store.readmitted.Load() {
		t.Fatal("the sweep never read the old tree's lifecycle, so the re-admission never ran between its decision and its delete")
	}
	kept := func(when string) {
		t.Helper()
		s := g.sandbox(name)
		if s == nil || s.UID != "uid-sandbox-old-tree" || s.Labels[labelTree] != labelValue("LEGION-209") || s.mode() != modeRunning {
			t.Fatalf("the re-admitted issue's Sandbox %s = %+v; want the relabelled Sandbox uid-sandbox-old-tree kept Running under tree LEGION-209", when, s)
		}
		if pod := g.pod(name); pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
			t.Fatalf("the re-admitted issue's pod %s = %+v; want the launch's pod %s still running", when, pod, loc.Sandbox.PodUID)
		}
	}
	kept("after the sweep that decided on the old tree's Sandbox")
	g.eventually("the runtime's store to hold the Sandbox relabelled", func() bool {
		s, _ := g.r.storedSandbox(name)
		return s != nil && s.Labels[labelTree] == labelValue("LEGION-209")
	})
	if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
		t.Fatal(err)
	}
	kept("after the next sweep")
}

// readmittingStore is the runtime's store whose first TreeLive read of tree runs readmit before it
// answers: a re-admission of one of the tree's issues that lands between the sweep's decision and
// the pod turn it takes to delete.
type readmittingStore struct {
	*fakeStore
	tree       string
	once       sync.Once
	readmit    func()
	readmitted atomic.Bool
}

func (s *readmittingStore) TreeLive(ctx context.Context, project, tree string) (bool, error) {
	if tree == s.tree {
		s.once.Do(func() {
			s.readmit()
			s.readmitted.Store(true)
		})
	}
	return s.fakeStore.TreeLive(ctx, project, tree)
}

// Adoption goes over the claim's connection, to the recorded process only, naming the branch of
// the task whose working copy it is.
func TestAdoptWorkingCopyAsksTheRecordedProcess(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	conn := fake.NewConn()
	g.conns.Register(workerToken, conn)
	loc := g.spawn(workerSpec(t))
	id := runtime.GitIdentity{Name: "legion-implement[bot]", Email: "1+legion-implement[bot]@users.noreply.github.com"}
	if err := g.r.AdoptWorkingCopy(g.ctx, loc, id, "legion/INFRA-1.d"); err != nil {
		t.Fatal(err)
	}
	if adoptions := conn.Adoptions(); len(adoptions) != 1 || adoptions[0].Identity != id || adoptions[0].Branch != "legion/INFRA-1.d" {
		t.Fatalf("adoptions %+v, want one of %s for legion/INFRA-1.d", adoptions, id.Name)
	}
	if err := g.r.AdoptWorkingCopy(g.ctx, sandboxLocator(workerToken, "uid-pod-stale"), id, ""); err == nil {
		t.Fatal("a stale locator's adoption was asked")
	}
}

// The start of a next change's working copy at its branch goes over the claim's connection, to the
// recorded process only, within the runtime's slow-command budget (Options.SlowCommandTimeout),
// the adoption's, since its `jj new` writes the working copy as slowly as a snapshot reads it, and
// answers what the shim answered. A shim's refusal comes back as that refusal, and a stale locator
// asks nothing.
func TestStartAtBranchAsksTheRecordedProcess(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	conn := fake.NewConn()
	g.conns.Register(workerToken, conn)
	loc := g.spawn(workerSpec(t))
	at := runtime.StartAt{Bookmark: "legion/ACME-1", Base: "main", MergedHead: strings.Repeat("c", 40)}
	answer := runtime.StartedAt{Moved: true, From: strings.Repeat("a", 40), At: strings.Repeat("b", 40)}
	conn.SetStartAtBranch(answer)
	started, err := g.r.StartAtBranch(g.ctx, loc, at)
	if err != nil || started != answer {
		t.Fatalf("StartAtBranch = %+v, %v; want the shim's %+v", started, err, answer)
	}
	if asked := conn.StartAts(); len(asked) != 1 || asked[0].StartAt != at || asked[0].Timeout != testSlowCommandTimeout {
		t.Fatalf("starts asked %+v, want one of %+v within the runtime's slow-command budget %v", asked, at, testSlowCommandTimeout)
	}
	conn.FailStartAtBranch(fmt.Errorf("worker-stream: refused start-at-branch: %w", runtime.ErrStartAtRefused))
	if _, err := g.r.StartAtBranch(g.ctx, loc, at); !errors.Is(err, runtime.ErrStartAtRefused) {
		t.Fatalf("StartAtBranch the shim refused = %v, want runtime.ErrStartAtRefused", err)
	}
	if _, err := g.r.StartAtBranch(g.ctx, sandboxLocator(workerToken, "uid-pod-stale"), at); err == nil {
		t.Fatal("a stale locator's start was asked")
	}
	if asked := conn.StartAts(); len(asked) != 2 {
		t.Fatalf("starts asked %+v, want none for the stale locator", asked)
	}
}
