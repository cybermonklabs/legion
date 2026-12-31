package sandbox

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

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

func (g *rig) stopsRunning(issue string) {
	g.store.mu.Lock()
	defer g.store.mu.Unlock()
	delete(g.store.running, issue)
}

func (g *rig) treeOpens(tree string) {
	g.store.mu.Lock()
	defer g.store.mu.Unlock()
	delete(g.store.closed, tree)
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
	return g.sweepChild()
}

func (g *rig) sweepChild() error {
	g.t.Helper()
	name := SandboxName(childToken)
	g.eventually("the runtime's store to hold the child's Sandbox as the API server does", func() bool {
		cached, found, _ := g.r.sandboxes.GetStore().GetByKey(testNamespace + "/" + name)
		s := g.sandbox(name)
		if s == nil || !found {
			return s == nil && !found
		}
		return cached.(*unstructured.Unstructured).GetResourceVersion() == s.ResourceVersion
	})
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

// A worker of the moved child that runs in the old tree when the child's launch reads the issue's home, and stops
// right after that read, takes no pod with it: the launch waits with runtime.ErrPreviousTreeInUse and leaves the
// child's Sandbox and pod as they are. The next launch, with nobody left in the old tree, relabels the Sandbox and
// keeps the pod.
func TestAWorkerThatStopsDuringTheMovedChildsLaunchTakesNoPodWithIt(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	s, p := g.movedChild()
	g.runsIn(labelledChild, testTree)
	g.store.afterHomeRead(func() {
		g.store.afterHomeRead(func() { g.stopsRunning(labelledChild) })
	})
	if err := g.launchMoved(labelledChild); !errors.Is(err, runtime.ErrPreviousTreeInUse) {
		t.Fatalf("the child's launch whose worker in the old tree stops after the launch read the home = %v, want %v", err, runtime.ErrPreviousTreeInUse)
	}
	g.requireTheChildsPod(s, p, testTree)
	if err := g.launchMoved(labelledChild); err != nil {
		t.Fatalf("the child's next launch, with nobody left in the old tree: %v", err)
	}
	g.requireTheChildsPod(s, p, labelledChild)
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
		for label, sandboxTree := range map[string]string{
			"its Sandbox in its home tree":          row.home,
			"its Sandbox still in the tree it left": testTree,
			"its Sandbox in a third tree":           "LEGION-301",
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
			t.Run(name+"/"+label+"/running", func(t *testing.T) {
				t.Parallel()
				g := newRig(t, nil)
				spec := childSpec(t)
				spec.Tree = sandboxTree
				g.spawn(spec)
				g.homeOf(labelledChild, row.home)
				sandboxName := SandboxName(childToken)
				s, p := g.sandbox(sandboxName).UID, g.pod(sandboxName).UID
				refused(t, g)
				g.requireTheChildsPod(s, p, sandboxTree)
			})
			t.Run(name+"/"+label+"/suspended", func(t *testing.T) {
				t.Parallel()
				sandboxName := SandboxName(childToken)
				g := newRig(t, []k8sruntime.Object{sandboxObject(t, sandboxName, "uid-sandbox-moved-child", modeSuspended,
					map[string]string{labelProject: testProject, labelTree: labelValue(sandboxTree), labelIssue: labelledChild})})
				g.homeOf(labelledChild, row.home)
				refused(t, g)
				if s := g.sandbox(sandboxName); s == nil || s.UID != "uid-sandbox-moved-child" || s.Labels[labelTree] != labelValue(sandboxTree) || s.mode() != modeSuspended {
					t.Fatalf("the child's suspended Sandbox after the refused launch = %+v, want it unchanged in tree %s", s, sandboxTree)
				}
			})
		}
	}
}

func TestALaunchOfATreeItsIssueLeftAdoptsNoWarmPod(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	guest := g.awaitReadyGuests(1)[0]
	g.homeOf(testTree, "LEGION-300")
	g.launcher(rootToken)
	if _, err := g.r.Spawn(g.ctx, rootSpec(t)); !errors.Is(err, runtime.ErrLaunchOfLeftTree) {
		t.Fatalf("a launch of the tree its issue left = %v, want %v", err, runtime.ErrLaunchOfLeftTree)
	}
	if s := g.sandbox(guest.Name); s == nil || s.UID != guest.UID || s.Labels[labelIssue] != "" {
		t.Fatalf("the warm pod after the refused launch = %+v, want it in the pool with no issue", s)
	}
	g.r.pool.mu.Lock()
	adopted := len(g.r.pool.adopted)
	g.r.pool.mu.Unlock()
	if adopted != 0 {
		t.Fatalf("the pool records %d adoptions after the refused launch, want none", adopted)
	}
}

// A launch whose issue moves to tree LEGION-300 after the launch adopted a warm pod, and before the
// launch reads the issue's home again, is refused with runtime.ErrLaunchOfLeftTree. The warm pod then
// keeps its uid and the issue's label and carries the label of tree LEGION-300, and the issue's next
// launch, in tree LEGION-300, runs in that warm pod's pod and makes no Sandbox of the issue's own.
// Where the patch of the tree label is refused, the warm pod is gone and the pool records no adoption
// of the issue.
func TestAWarmPodAdoptedByALaunchThatItsIssuesMoveRefusesIsLabelledForTheTreeTheIssueIsIn(t *testing.T) {
	t.Parallel()
	for name, refuseLabel := range map[string]bool{"labelled": false, "the label is refused": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newWarmRig(t, 1)
			guest := g.awaitReadyGuests(1)[0]
			podUID := g.pod(guest.Name).UID
			if refuseLabel {
				refusal := capturedAnswer(t, "admission-denied").statusError(t)
				g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					patch := a.(k8stesting.PatchAction)
					if patch.GetName() != guest.Name || !strings.Contains(string(patch.GetPatch()), labelPatchPath(labelTree)) {
						return false, nil, nil
					}
					return true, nil, refusal
				})
			}
			g.homeOf(testTree, testTree)
			g.store.afterHomeRead(func() { g.homeOf(testTree, "LEGION-300") })
			g.launcher(rootToken)
			if _, err := g.r.Spawn(g.ctx, rootSpec(t)); !errors.Is(err, runtime.ErrLaunchOfLeftTree) {
				t.Fatalf("a launch whose issue moved after it adopted a warm pod = %v, want %v", err, runtime.ErrLaunchOfLeftTree)
			}
			s := g.sandbox(guest.Name)
			if refuseLabel {
				g.r.pool.mu.Lock()
				record, adopted := g.r.pool.adopted[labelValue(testTree)]
				g.r.pool.mu.Unlock()
				if s != nil && s.UID == guest.UID || adopted {
					t.Fatalf("with its tree label refused the warm pod after the refused launch = %+v and the pool records adoption %+v (%t); want the warm pod gone and no adoption",
						s, record, adopted)
				}
				return
			}
			if s == nil || s.UID != guest.UID || s.Labels[labelTree] != labelValue("LEGION-300") || s.Labels[labelIssue] != labelValue(testTree) {
				t.Fatalf("the warm pod after the refused launch = %+v, want uid %s with the label of issue %s and of tree LEGION-300", s, guest.UID, testTree)
			}
			spec := rootSpec(t)
			spec.Tree = "LEGION-300"
			loc, err := g.r.Spawn(g.ctx, spec)
			if err != nil || loc.Sandbox == nil || loc.Sandbox.Name != guest.Name || loc.Sandbox.PodUID != string(podUID) {
				t.Fatalf("the issue's next launch, in tree LEGION-300, = %+v, %v; want it in warm pod %s, pod %s", loc.Sandbox, err, guest.Name, podUID)
			}
			if own := g.sandbox(SandboxName(rootToken)); own != nil {
				t.Fatalf("the issue's next launch made its own Sandbox %s beside the warm pod it adopted", own.Name)
			}
		})
	}
}

func TestAMoveDuringALaunchDoesNotRelabelTheSandboxForTheTreeItLeft(t *testing.T) {
	t.Parallel()
	sandboxName := SandboxName(childToken)
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, sandboxName, "uid-sandbox-moved-child", modeSuspended,
		map[string]string{labelProject: testProject, labelTree: labelValue("LEGION-301"), labelIssue: labelledChild})})
	g.homeOf(labelledChild, testTree)
	g.store.afterHomeRead(func() { g.homeOf(labelledChild, "LEGION-300") })
	if err := g.launchMoved(testTree); !errors.Is(err, runtime.ErrLaunchOfLeftTree) {
		t.Fatalf("a launch of the tree the child moved out of during the launch = %v, want %v", err, runtime.ErrLaunchOfLeftTree)
	}
	if s := g.sandbox(sandboxName); s == nil || s.UID != "uid-sandbox-moved-child" || s.Labels[labelTree] != labelValue("LEGION-301") || s.mode() != modeSuspended {
		t.Fatalf("the child's Sandbox after the refused launch = %+v, want it unchanged in tree LEGION-301", s)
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
		if err := g.sweepChild(); err != nil {
			t.Fatal(err)
		}
		g.requireTheChildsPod(s, p, testTree)
	})
	t.Run("its hand-over is cancelled and its old root is gone", func(t *testing.T) {
		t.Parallel()
		g, _, _ := waiting(t)
		g.store.close(testTree)
		g.homeOf(labelledChild, testTree)
		if err := g.sweepChild(); err != nil {
			t.Fatal(err)
		}
		g.requireNoChildSandbox("the sweep after the cancelled hand-over of a child whose old root is gone")
	})
	t.Run("its hand-over is cancelled into a root that waits for its slot, until that root leaves the wait", func(t *testing.T) {
		t.Parallel()
		g, s, p := waiting(t)
		g.store.close(testTree)
		g.store.rootWaits(testTree, true)
		g.homeOf(labelledChild, testTree)
		if err := g.sweepChild(); err != nil {
			t.Fatal(err)
		}
		g.requireTheChildsPod(s, p, testTree)
		g.store.rootWaits(testTree, false)
		g.homeOf(labelledChild, "")
		if err := g.sweepChild(); err != nil {
			t.Fatal(err)
		}
		g.requireNoChildSandbox("the sweep after the root the child's hand-over was cancelled into left its wait for its slot")
	})
	t.Run("it leaves the line or closes", func(t *testing.T) {
		t.Parallel()
		g, _, _ := waiting(t)
		g.store.close(testTree)
		g.homeOf(labelledChild, "")
		if err := g.sweepChild(); err != nil {
			t.Fatal(err)
		}
		g.requireNoChildSandbox("the sweep after the waiting child left the line")
	})
}

func TestAMoveAndATreeEndBetweenTheHomeReadsDeleteNoSandbox(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		label, home string
		end         func(g *rig) error
	}{
		"cleanup": {label: testTree, home: "LEGION-300", end: func(g *rig) error { return g.r.CleanupTree(g.ctx, testTree) }},
		"sweep":   {label: labelledChild, home: testTree, end: func(g *rig) error { return g.sweepChild() }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			spec := childSpec(t)
			spec.Tree = row.label
			g.spawn(spec)
			g.store.close(row.label)
			g.homeOf(labelledChild, row.home)
			sandboxName := SandboxName(childToken)
			s, p := g.sandbox(sandboxName).UID, g.pod(sandboxName).UID
			g.store.afterHomeRead(func() {
				g.homeOf(labelledChild, labelledChild)
				g.store.close(row.home)
			})
			if err := row.end(g); err != nil {
				t.Fatal(err)
			}
			if got := g.sandbox(sandboxName); got == nil || got.UID != s || got.mode() != modeRunning {
				t.Fatalf("the child's Sandbox after its move and the end of tree %s between two reads of its home = %+v, want %s kept running: its issue had a tree at every moment", row.home, got, s)
			}
			if pod := g.pod(sandboxName); pod == nil || pod.UID != p {
				t.Fatalf("the child's pod = %+v, want %s, which holds the child's unpushed work", pod, p)
			}
		})
	}
}

// A person moves the root of a tree back to todo after the tree's end began (the cleanup is reserved, or the tree
// is closed for the orphan sweep): the root waits for its slot to open the tree again. The tree's cleanup and the
// orphan sweep keep the tree's Sandboxes for it, each with its pod: the Sandbox of a child whose home is that tree
// again, and the root's own Sandbox.
func TestATreesEndKeepsTheSandboxesOfARootThatWaitsForItsSlot(t *testing.T) {
	t.Parallel()
	for _, end := range treeEnds {
		t.Run(end+" keeps the child's Sandbox", func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			s, p := g.movedChild()
			g.homeOf(labelledChild, testTree)
			g.store.close(testTree)
			g.store.rootWaits(testTree, true)
			if err := g.endTree(end, testTree); err != nil {
				t.Fatal(err)
			}
			g.requireTheChildsPod(s, p, testTree)
		})
		t.Run(end+" keeps the root's own Sandbox", func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			g.homeOf(testTree, testTree)
			name := g.spawn(workerSpec(t)).Sandbox.Name
			s, p := g.sandbox(name).UID, g.pod(name).UID
			g.store.close(testTree)
			g.store.rootWaits(testTree, true)
			var err error
			if end == "cleanup" {
				err = g.r.CleanupTree(g.ctx, testTree)
			} else {
				err = g.sweepStored(name)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := g.sandbox(name); got == nil || got.UID != s || got.mode() != modeRunning || got.Labels[labelTree] != labelValue(testTree) {
				t.Fatalf("the root's Sandbox after the %s of its tree while the root waits for its slot = %+v, want %s still running in tree %s", end, got, s, testTree)
			}
			if pod := g.pod(name); pod == nil || pod.UID != p {
				t.Fatalf("the root's pod = %+v, want %s, which holds the root's unpushed work", pod, p)
			}
		})
	}
}

// A write that commits right after a tree's end read the child's home, a move of the child into a live tree or the
// return of its tree's root to todo, meets no delete of the child's Sandbox decided on that read: the delete reaches
// the API server only while the store still says that the Sandbox belongs to no live tree and to no root that waits
// for its slot. The delete's fence is the Sandbox's uid and version, which neither write changes, so a delete decided
// before such a write would take the child's unpushed work with it.
func TestAWriteThatCommitsAfterTheHomeReadMeetsNoDeleteDecidedOnThatRead(t *testing.T) {
	t.Parallel()
	writes := map[string]struct {
		home  func(end string) string
		write func(g *rig)
	}{
		"the child moves into a tree of its own": {
			home:  func(string) string { return "" },
			write: func(g *rig) { g.homeOf(labelledChild, labelledChild) },
		},
		"the tree's root is moved back to todo": {
			// While the cleanup runs, the tree's lifecycle still stands and the child's home is the tree; once the
			// cleanup is confirmed, the child has none.
			home: func(end string) string {
				if end == "cleanup" {
					return testTree
				}
				return ""
			},
			write: func(g *rig) {
				g.store.rootWaits(testTree, true)
				g.homeOf(labelledChild, testTree)
			},
		},
	}
	for _, end := range treeEnds {
		for name, w := range writes {
			t.Run(end+", "+name, func(t *testing.T) {
				t.Parallel()
				g := newRig(t, nil)
				g.childUnder(testTree)
				g.homeOf(labelledChild, w.home(end))
				var mu sync.Mutex
				var deletedWhileKept []string
				g.dyn.PrependReactor("delete", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					if a.(k8stesting.DeleteAction).GetName() == SandboxName(childToken) {
						if kept := g.keepsTheChildsSandbox(); kept != "" {
							mu.Lock()
							deletedWhileKept = append(deletedWhileKept, kept)
							mu.Unlock()
						}
					}
					return false, nil, nil
				})
				written := false
				g.store.afterHomeRead(func() {
					w.write(g)
					mu.Lock()
					written = true
					mu.Unlock()
				})
				if err := g.endTree(end, testTree); err != nil {
					t.Fatal(err)
				}
				mu.Lock()
				defer mu.Unlock()
				if !written {
					t.Fatalf("the %s of tree %s read no home of the child, so the write never committed", end, testTree)
				}
				if len(deletedWhileKept) != 0 {
					t.Fatalf("the %s's delete of the child's Sandbox reached the API server after the write committed, while %s: the delete was decided on a read that no longer held, and takes the child's unpushed work",
						end, strings.Join(deletedWhileKept, "; "))
				}
			})
		}
	}
}

// keepsTheChildsSandbox names, from the store as it stands now, why the child's Sandbox must stay ("" for nothing): a
// home in a live tree, or a home whose root waits for its slot.
func (g *rig) keepsTheChildsSandbox() string {
	g.store.mu.Lock()
	defer g.store.mu.Unlock()
	switch home := g.store.homes[labelledChild]; {
	case home == "":
		return ""
	case !g.store.closed[home]:
		return "the child's home is live tree " + home
	case g.store.waiting[home]:
		return "the root of the child's home " + home + " waits for its slot"
	}
	return ""
}

// The moved child's launch in its own tree reads, in the one read its relabel of the Sandbox decides on, a child in no
// tree whose worker still runs in the old tree. Right after that read the child's tree opens and that worker stops.
// The launch is refused there, as a Sandbox that still runs roles, and ends no pod: it would end the pod only on the
// child in no tree of the first state and the stopped worker of the second, which no single read showed. The next
// launch, with the child in its tree and nobody left in the old one, relabels the Sandbox and keeps the pod.
func TestAWorkerThatStopsAsTheMovedChildsTreeOpensDuringItsLaunchTakesNoPodWithIt(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	s, p := g.movedChild()
	g.homeOf(labelledChild, "")
	g.runsIn(labelledChild, testTree)
	g.store.afterHomeRead(func() {
		g.store.afterHomeRead(func() {
			g.homeOf(labelledChild, labelledChild)
			g.stopsRunning(labelledChild)
		})
	})
	if err := g.launchMoved(labelledChild); err == nil || !strings.Contains(err.Error(), "still runs roles") {
		t.Fatalf("the child's launch that read its worker still in the old tree = %v, want it refused while that worker runs", err)
	}
	g.requireTheChildsPod(s, p, testTree)
	if err := g.launchMoved(labelledChild); err != nil {
		t.Fatalf("the child's next launch, in its tree with nobody left in the old one: %v", err)
	}
	g.requireTheChildsPod(s, p, labelledChild)
}

// A launch of a tree the moved child left is refused on the state of the one read it decides on: a wait
// (runtime.ErrPreviousTreeInUse) where that read shows the child waiting to enter a tree of its own that is not yet
// live, else runtime.ErrLaunchOfLeftTree. In each row the child's own tree opens or ends right after that read. The
// read is the refusal's, before the launch reads the Sandbox (refuseLeftTree), or, for a child that moves out of the
// launch's tree after that refusal, the read that the relabel of the Sandbox decides on. The Sandbox and its pod stay
// in the old tree.
func TestALaunchOfATreeTheMovedChildLeftIsRefusedOnTheStateOfOneRead(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		atRelabel, liveAtRead bool
		want                  error
	}{
		"the refusal before the Sandbox is read, the child's own tree opening after the read": {want: runtime.ErrPreviousTreeInUse},
		"the refusal before the Sandbox is read, the child's own tree ending after the read":  {liveAtRead: true, want: runtime.ErrLaunchOfLeftTree},
		"the refusal at the Sandbox's relabel, the child's own tree opening after the read":   {atRelabel: true, want: runtime.ErrPreviousTreeInUse},
		"the refusal at the Sandbox's relabel, the child's own tree ending after the read":    {atRelabel: true, liveAtRead: true, want: runtime.ErrLaunchOfLeftTree},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			s, p := g.movedChild()
			ownTree := func(live bool) {
				if live {
					g.treeOpens(labelledChild)
				} else {
					g.store.close(labelledChild)
				}
			}
			ownTree(row.liveAtRead)
			changes := func() { ownTree(!row.liveAtRead) }
			launchTree := testTree
			if row.atRelabel {
				launchTree = "LEGION-300"
				g.homeOf(labelledChild, launchTree)
				g.store.afterHomeRead(func() {
					g.homeOf(labelledChild, labelledChild)
					g.store.afterHomeRead(changes)
				})
			} else {
				g.store.afterHomeRead(changes)
			}
			if err := g.launchMoved(launchTree); !errors.Is(err, row.want) {
				t.Fatalf("the launch of tree %s, which the child left = %v, want %v", launchTree, err, row.want)
			}
			g.requireTheChildsPod(s, p, testTree)
		})
	}
}

// The orphan sweep keeps a child's Sandbox, labelled with its root's tree, that it would delete only on two states
// together. The root waits for its slot after its tree's cleanup, and the child stays with it. The sweep reads under
// the Sandbox's turn; before it reads the child's home, the root is admitted, which opens its tree again, and the
// child leaves every tree. In the first state the Sandbox belongs to the tree on its label, and in the second that
// tree is live: each keeps the Sandbox, and the sweep keeps it.
func TestTheOrphanSweepKeepsASandboxThatOnlyTwoStatesTogetherWouldDelete(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := childSpec(t)
	spec.Tree = testTree
	g.spawn(spec)
	g.store.close(testTree)
	g.store.rootWaits(testTree, true)
	g.homeOf(labelledChild, testTree)
	sandboxName := SandboxName(childToken)
	s, p := g.sandbox(sandboxName).UID, g.pod(sandboxName).UID
	g.store.beforeHomeRead(func() {
		g.store.rootWaits(testTree, false)
		g.treeOpens(testTree)
		g.homeOf(labelledChild, "")
	})
	if err := g.sweepChild(); err != nil {
		t.Fatal(err)
	}
	g.requireTheChildsPod(s, p, testTree)
}
