package sandbox

import (
	"errors"
	"testing"

	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const movedTester = claim.Token("legion-legion-legion-209-tester")

var treeEnds = []string{"cleanup", "sweep"}

func (g *rig) movedChild() (sandboxUID, podUID types.UID) {
	g.t.Helper()
	spec := childSpec(g.t)
	spec.Tree = testTree
	g.spawn(spec)
	g.homeOf(labelledChild, labelledChild)
	name := SandboxName(childToken)
	return g.sandbox(name).UID, g.pod(name).UID
}

func (g *rig) homeOf(issue, home string) {
	g.store.mu.Lock()
	defer g.store.mu.Unlock()
	g.store.homes[issue] = home
}

func (g *rig) runsIn(issue, tree string) {
	g.store.mu.Lock()
	defer g.store.mu.Unlock()
	g.store.running[issue] = runningClaim{tree: tree, claim: string(childToken) + ":working"}
}

func (g *rig) launchMoved(tree string) error {
	g.launcher(movedTester)
	spec := testSpec(g.t, movedTester, claim.RoleTester, labelledChild)
	spec.Tree = tree
	_, err := g.r.Spawn(g.ctx, spec)
	return err
}

func (g *rig) endTree(end, tree string) error {
	if end == "cleanup" {
		return g.r.CleanupTree(g.ctx, tree)
	}
	return g.r.ReconcileOrphans(g.ctx, nil, 0)
}

func (g *rig) requireNoChildSandbox(why string) {
	g.t.Helper()
	if s := g.sandbox(SandboxName(childToken)); s != nil {
		g.t.Fatalf("%s kept the child's Sandbox %+v", why, s)
	}
}

func TestAMovedChildKeepsItsPodWhenItsOldTreeEnds(t *testing.T) {
	t.Parallel()
	moves := map[string]func(g *rig) (sandboxUID, podUID types.UID, old, home string){
		"into a tree of its own": func(g *rig) (types.UID, types.UID, string, string) {
			s, p := g.movedChild()
			return s, p, testTree, labelledChild
		},
		"into another root's live tree": func(g *rig) (types.UID, types.UID, string, string) {
			s, p := g.childUnder("LEGION-300")
			return s, p, "LEGION-300", testTree
		},
	}
	for _, end := range treeEnds {
		for name, move := range moves {
			t.Run(end+" of a child moved "+name, func(t *testing.T) {
				t.Parallel()
				g := newRig(t, nil)
				s, p, old, home := move(g)
				g.store.close(old)
				if err := g.endTree(end, old); err != nil {
					t.Fatal(err)
				}
				g.requireTheChildsPod(s, p, home)
				if err := g.launchMoved(home); err != nil {
					t.Fatalf("the child's launch in tree %s after the %s: %v", home, end, err)
				}
				g.requireTheChildsPod(s, p, home)
			})
		}
	}
}

func TestAMovedChildsLaunchInItsTreeKeepsItsPod(t *testing.T) {
	t.Parallel()
	for _, old := range []string{"live", "ended"} {
		t.Run("old tree "+old, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			s, p := g.movedChild()
			if old == "ended" {
				g.store.close(testTree)
			}
			if err := g.launchMoved(labelledChild); err != nil {
				t.Fatal(err)
			}
			g.requireTheChildsPod(s, p, labelledChild)
		})
	}
}

func TestTheSandboxOfAMovedChildWithNoTreeIsDeleted(t *testing.T) {
	t.Parallel()
	for _, end := range treeEnds {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			g.movedChild()
			g.homeOf(labelledChild, "")
			g.store.close(testTree)
			g.store.close(labelledChild)
			if err := g.endTree(end, testTree); err != nil {
				t.Fatal(err)
			}
			g.requireNoChildSandbox("the " + end + " of the tree a child with no tree left")
		})
	}
}

func TestAWorkerStillInTheOldTreeHoldsTheMovedChildsSandbox(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"launch", "cleanup", "sweep"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			s, p := g.movedChild()
			g.runsIn(labelledChild, testTree)
			if at == "launch" {
				if err := g.launchMoved(labelledChild); !errors.Is(err, runtime.ErrPreviousTreeInUse) {
					t.Fatalf("the child's launch while its worker runs in the old tree = %v, want it to wait", err)
				}
			} else {
				g.store.close(testTree)
				if err := g.endTree(at, testTree); err != nil {
					t.Fatal(err)
				}
			}
			g.requireTheChildsPod(s, p, testTree)
		})
	}
}

func TestALaunchOfTheOldTreeDoesNotTakeTheMovedChildsSandboxBack(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		home    string
		waiting bool
	}{
		"the child moved into a tree of its own":     {home: labelledChild},
		"the child moved into another root's tree":   {home: "LEGION-300"},
		"the child waits to enter a tree of its own": {home: labelledChild, waiting: true},
	} {
		refused := func(t *testing.T, g *rig) {
			t.Helper()
			if row.waiting {
				g.store.close(row.home)
			}
			err := g.launchMoved(testTree)
			if errors.Is(err, runtime.ErrPreviousTreeInUse) != row.waiting || errors.Is(err, runtime.ErrLaunchOfLeftTree) == row.waiting {
				t.Fatalf("a launch of the tree the child left = %v, want it refused as a wait (%t), or as a launch of a tree its issue left", err, row.waiting)
			}
		}
		t.Run(name+"/running", func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			spec := childSpec(t)
			spec.Tree = row.home
			g.spawn(spec)
			g.homeOf(labelledChild, row.home)
			sandboxName := SandboxName(childToken)
			s, p := g.sandbox(sandboxName).UID, g.pod(sandboxName).UID
			refused(t, g)
			g.requireTheChildsPod(s, p, row.home)
		})
		t.Run(name+"/suspended", func(t *testing.T) {
			t.Parallel()
			sandboxName := SandboxName(childToken)
			g := newRig(t, []k8sruntime.Object{sandboxObject(t, sandboxName, "uid-sandbox-moved-child", modeSuspended,
				map[string]string{labelProject: testProject, labelTree: labelValue(row.home), labelIssue: labelledChild})})
			g.homeOf(labelledChild, row.home)
			refused(t, g)
			if s := g.sandbox(sandboxName); s == nil || s.UID != "uid-sandbox-moved-child" || s.Labels[labelTree] != labelValue(row.home) || s.mode() != modeSuspended {
				t.Fatalf("the child's suspended Sandbox after the refused launch = %+v, want it unchanged in tree %s", s, row.home)
			}
		})
	}
}

func TestAChildWaitingForItsSlotKeepsItsPodUnderItsOwnKey(t *testing.T) {
	t.Parallel()
	for _, end := range treeEnds {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			s, p := g.movedChild()
			g.store.close(labelledChild)
			if end == "sweep" {
				g.store.close(testTree)
			}
			if err := g.endTree(end, testTree); err != nil {
				t.Fatal(err)
			}
			g.requireTheChildsPod(s, p, labelledChild)
		})
	}
}

func TestTheSandboxOfAWaitingChildEndsWithItsWait(t *testing.T) {
	t.Parallel()
	waiting := func(t *testing.T) (*rig, types.UID, types.UID) {
		t.Helper()
		g := newRig(t, nil)
		s, p := g.movedChild()
		g.store.close(labelledChild)
		if err := g.r.CleanupTree(g.ctx, testTree); err != nil {
			t.Fatal(err)
		}
		g.requireTheChildsPod(s, p, labelledChild)
		return g, s, p
	}
	t.Run("its hand-over is cancelled while its old root lives", func(t *testing.T) {
		t.Parallel()
		g, s, p := waiting(t)
		g.homeOf(labelledChild, testTree)
		if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
			t.Fatal(err)
		}
		g.requireTheChildsPod(s, p, testTree)
	})
	t.Run("its hand-over is cancelled and its old root is gone", func(t *testing.T) {
		t.Parallel()
		g, _, _ := waiting(t)
		g.store.close(testTree)
		g.homeOf(labelledChild, testTree)
		if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
			t.Fatal(err)
		}
		g.requireNoChildSandbox("the sweep after the cancelled hand-over of a child whose old root is gone")
	})
	t.Run("it leaves the line or closes", func(t *testing.T) {
		t.Parallel()
		g, _, _ := waiting(t)
		g.store.close(testTree)
		g.homeOf(labelledChild, "")
		if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
			t.Fatal(err)
		}
		g.requireNoChildSandbox("the sweep after the waiting child left the line")
	})
}
