package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const labelledChild = "LEGION-209"

func (g *rig) childUnder(tree string) (sandboxUID, podUID types.UID) {
	g.t.Helper()
	spec := childSpec(g.t)
	spec.Tree = tree
	g.spawn(spec)
	name := SandboxName(childToken)
	g.store.mu.Lock()
	g.store.homes[labelledChild] = testTree
	g.store.mu.Unlock()
	g.store.close(tree)
	return g.sandbox(name).UID, g.pod(name).UID
}

func (g *rig) requireTheChildsPod(sandboxUID, podUID types.UID, tree string) {
	g.t.Helper()
	name := SandboxName(childToken)
	s, pod := g.sandbox(name), g.pod(name)
	if s == nil || s.UID != sandboxUID || s.mode() != modeRunning || s.Labels[labelTree] != labelValue(tree) || s.Labels[labelIssue] != labelValue(labelledChild) {
		g.t.Fatalf("the child's Sandbox = %+v, want %s still running, in tree %s", s, sandboxUID, tree)
	}
	if pod == nil || pod.UID != podUID {
		g.t.Fatalf("the child's pod = %+v, want %s, which holds the child's unpushed work", pod, podUID)
	}
}

func TestTheOrphanSweepMovesAWorkingChildsSandboxIntoTheTreeItIsIn(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	sandboxUID, podUID := g.childUnder(labelledChild)
	name := SandboxName(childToken)
	g.now.Store(new(g.sandbox(name).CreationTimestamp.Add(3 * time.Minute)))
	stored, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
	if err != nil {
		t.Fatal(err)
	}
	beforeTheMove := stored.(*unstructured.Unstructured).DeepCopy()
	g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
		if err != nil {
			return true, nil, err
		}
		written := object.(*unstructured.Unstructured).DeepCopy()
		written.SetResourceVersion(nextRigVersion())
		return false, nil, g.dyn.Tracker().Update(sandboxGVR, written, testNamespace)
	})
	for range 2 {
		if err := g.r.ReconcileOrphans(g.ctx, nil, 2*time.Minute); err != nil {
			t.Fatal(err)
		}
		g.requireTheChildsPod(sandboxUID, podUID, testTree)
	}
	if err := g.r.sweep(g.ctx, beforeTheMove, nil); err != nil {
		t.Fatalf("a sweep that still reads the Sandbox as it was before the move: %v", err)
	}
	g.requireTheChildsPod(sandboxUID, podUID, testTree)
	if err := g.r.SuspendIssue(g.ctx, labelledChild, testTree, func(context.Context) (bool, error) { return true, nil }); err != nil {
		t.Fatalf("the close of the child's root could not suspend the child's Sandbox: %v", err)
	}
	if s := g.sandbox(name); s != nil && s.mode() != modeSuspended {
		t.Fatalf("the child's Sandbox after the suspension = %+v", s)
	}
}

func TestTheOrphanSweepDeletesAChildsSandboxThatNoLiveTreeHolds(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		label string
		leave func(*rig)
	}{
		"the child has left every tree": {labelledChild, func(g *rig) {
			g.store.mu.Lock()
			defer g.store.mu.Unlock()
			delete(g.store.homes, labelledChild)
		}},
		"the child's tree is cleaned up": {labelledChild, func(g *rig) { g.store.close(testTree) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			g.childUnder(tc.label)
			tc.leave(g)
			if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
				t.Fatal(err)
			}
			if s := g.sandbox(SandboxName(childToken)); s != nil {
				t.Fatalf("the sweep kept the Sandbox %+v, which no live tree holds", s)
			}
		})
	}
}

func TestALaunchInTheChildsTreeKeepsThePodOfASandboxUnderTheChildsOwnKey(t *testing.T) {
	t.Parallel()
	tester := claim.Token("legion-legion-legion-209-tester")
	launchIn := func(g *rig, tree string) error {
		g.launcher(tester)
		spec := testSpec(g.t, tester, claim.RoleTester, labelledChild)
		spec.Tree = tree
		_, err := g.r.Spawn(g.ctx, spec)
		return err
	}
	launch := func(g *rig) error { return launchIn(g, testTree) }
	t.Run("no tree of that key is live", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil)
		sandboxUID, podUID := g.childUnder(labelledChild)
		g.store.running[labelledChild] = runningClaim{tree: labelledChild, claim: string(childToken) + ":working"}
		if err := launch(g); err != nil {
			t.Fatal(err)
		}
		g.requireTheChildsPod(sandboxUID, podUID, testTree)
	})
	t.Run("a hand-over of the child is pending", func(t *testing.T) {
		t.Parallel()
		for name, end := range map[string]struct{ home, tree string }{
			"and then gives the child a tree of its own": {labelledChild, labelledChild},
			"and then is cancelled":                      {testTree, testTree},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				g := newRig(t, nil)
				sandboxUID, podUID := g.childUnder(labelledChild)
				homeIs := func(home string) {
					g.store.mu.Lock()
					defer g.store.mu.Unlock()
					g.store.homes[labelledChild] = home
				}
				homeIs(labelledChild)
				g.store.running[labelledChild] = runningClaim{tree: testTree, claim: string(childToken) + ":working"}
				if err := launch(g); !errors.Is(err, runtime.ErrPreviousTreeInUse) {
					t.Fatalf("a launch in the closing root's tree = %v, want it to wait for the hand-over", err)
				}
				g.requireTheChildsPod(sandboxUID, podUID, labelledChild)
				homeIs(end.home)
				if err := launchIn(g, end.tree); err != nil {
					t.Fatal(err)
				}
				g.requireTheChildsPod(sandboxUID, podUID, end.tree)
			})
		}
	})
	t.Run("the child still runs a tree of its own", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil)
		sandboxUID, podUID := g.childUnder(labelledChild)
		g.store.mu.Lock()
		delete(g.store.closed, labelledChild)
		g.store.mu.Unlock()
		g.store.running[labelledChild] = runningClaim{tree: labelledChild, claim: string(childToken) + ":working"}
		if err := launch(g); !errors.Is(err, runtime.ErrPreviousTreeInUse) || !strings.Contains(err.Error(), "still runs roles") {
			t.Fatalf("a launch over the pod of a tree that still runs = %v, want it to wait for that tree's roles", err)
		}
		g.requireTheChildsPod(sandboxUID, podUID, labelledChild)
	})
	t.Run("the launch names another tree than the child's", func(t *testing.T) {
		t.Parallel()
		for name, row := range map[string]struct {
			home string
			want func(error) bool
		}{
			"the child is in a tree": {home: testTree, want: func(err error) bool { return errors.Is(err, runtime.ErrLaunchOfLeftTree) }},
			"the child is in no tree": {want: func(err error) bool {
				return err != nil && !errors.Is(err, runtime.ErrPreviousTreeInUse) && strings.Contains(err.Error(), "still runs roles")
			}},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				g := newRig(t, nil)
				sandboxUID, podUID := g.childUnder(labelledChild)
				g.store.mu.Lock()
				g.store.homes[labelledChild] = row.home
				g.store.running[labelledChild] = runningClaim{tree: labelledChild, claim: string(childToken) + ":working"}
				g.store.mu.Unlock()
				if err := launchIn(g, "LEGION-300"); !row.want(err) {
					t.Fatalf("a launch in a tree that the child is not in (home %q) = %v, want it refused, and the pod kept", row.home, err)
				}
				g.requireTheChildsPod(sandboxUID, podUID, labelledChild)
			})
		}
	})
}
