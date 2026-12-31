package sandbox

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// strandedGuest is a warm pod that the root's launch adopted and could not settle: the issue moved to tree
// LEGION-300 after the adoption, so the launch was refused (runtime.ErrLaunchOfLeftTree), and the launch's
// read of the warm pod again failed, so settleRefusedAdoption neither labelled it for that tree nor deleted it.
// The warm pod keeps the issue's label and carries no tree's.
func (g *rig) strandedGuest() *sandbox {
	g.t.Helper()
	guest := g.awaitReadyGuests(1)[0]
	var unread atomic.Bool
	g.dyn.PrependReactor("get", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if !unread.Load() || a.(k8stesting.GetAction).GetName() != guest.Name {
			return false, nil, nil
		}
		return true, nil, errors.New("the API server did not answer")
	})
	g.homeOf(testTree, testTree)
	g.store.afterHomeRead(func() {
		g.homeOf(testTree, "LEGION-300")
		unread.Store(true)
	})
	g.launcher(rootToken)
	if _, err := g.r.Spawn(g.ctx, rootSpec(g.t)); !errors.Is(err, runtime.ErrLaunchOfLeftTree) {
		g.t.Fatalf("a launch whose issue moved after it adopted a warm pod = %v, want %v", err, runtime.ErrLaunchOfLeftTree)
	}
	unread.Store(false)
	s := g.sandbox(guest.Name)
	if s == nil || s.UID != guest.UID || s.Labels[labelIssue] != labelValue(testTree) || s.Labels[labelTree] != "" {
		g.t.Fatalf("the warm pod after the refused launch whose read of it failed = %+v, want uid %s with the issue's label and no tree's", s, guest.UID)
	}
	return s
}

// sweepStored runs the orphan sweep once the runtime's store holds the Sandbox named name as the API server does.
func (g *rig) sweepStored(name string) error {
	g.t.Helper()
	g.eventually("the runtime's store to hold Sandbox "+name+" as the API server does", func() bool {
		cached, found, _ := g.r.sandboxes.GetStore().GetByKey(testNamespace + "/" + name)
		s := g.sandbox(name)
		if s == nil || !found {
			return s == nil && !found
		}
		return cached.(*unstructured.Unstructured).GetResourceVersion() == s.ResourceVersion
	})
	return g.r.ReconcileOrphans(g.ctx, nil, 0)
}

func (g *rig) adoptionOf(issue string, uid types.UID) bool {
	g.r.pool.mu.Lock()
	defer g.r.pool.mu.Unlock()
	record, adopted := g.r.pool.adopted[labelValue(issue)]
	return adopted && record.uid == uid
}

// A warm pod an issue adopted, whose launch neither labelled it with a tree nor settled it, is the orphan
// sweep's to settle once no launch holds its turn: the sweep labels it for the tree the issue is in, or deletes
// it where the issue is in no tree. It holds no data of the issue: no role ran in it. A launch that holds the
// warm pod's turn settles it itself, so the sweep leaves it to that launch.
func TestTheOrphanSweepSettlesAWarmPodAnIssueAdoptedThatNoLaunchSettled(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		home     string
		held     bool
		labelled string
		deleted  bool
	}{
		"the issue is in a live tree":            {home: "LEGION-300", labelled: "LEGION-300"},
		"the issue is in no tree":                {deleted: true},
		"a launch of the issue holds its turn":   {home: "LEGION-300", held: true},
		"the issue is in no tree, a launch held": {held: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newWarmRig(t, 1)
			guest := g.strandedGuest()
			g.homeOf(testTree, row.home)
			if row.held {
				release, err := g.r.lockPod(g.ctx, guest.Name)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			}
			if err := g.sweepStored(guest.Name); err != nil {
				t.Fatalf("the orphan sweep: %v", err)
			}
			s := g.sandbox(guest.Name)
			switch {
			case row.deleted && (s != nil && s.UID == guest.UID || g.adoptionOf(testTree, guest.UID)):
				t.Fatalf("with its issue in no tree the warm pod after the sweep = %+v, adopted %t; want it deleted and no adoption recorded",
					s, g.adoptionOf(testTree, guest.UID))
			case row.deleted:
			case s == nil || s.UID != guest.UID || s.Labels[labelIssue] != labelValue(testTree) || s.Labels[labelTree] != labelValue(row.labelled):
				t.Fatalf("the warm pod after the sweep = %+v, want uid %s with the label of issue %s and of tree %q", s, guest.UID, testTree, row.labelled)
			}
		})
	}
}

// The issue's next launch, in the tree the issue is in, takes the warm pod it adopted and labels it with that
// tree. Where the API server refuses that label, the launch deletes the warm pod and fails, naming why, and the
// launch after it runs in another Sandbox: no launch of the issue tries the refused warm pod again.
func TestANextLaunchWhoseTreeLabelTheAdoptedWarmPodRefusesDoesNotTryThatWarmPodAgain(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	guest := g.strandedGuest()
	podUID := g.pod(guest.Name).UID
	var refusals atomic.Int32
	g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		patch := string(a.(k8stesting.PatchAction).GetPatch())
		if !strings.Contains(patch, string(guest.UID)) || !strings.Contains(patch, labelPatchPath(labelTree)) {
			return false, nil, nil
		}
		refusals.Add(1)
		return true, nil, errors.New("the admission policy refuses the tree label")
	})
	spec := rootSpec(t)
	spec.Tree = "LEGION-300"
	g.launcher(rootToken)
	_, err := g.r.Spawn(g.ctx, spec)
	t.Logf("the issue's next launch answered %v after %d refused labels", err, refusals.Load())
	if err == nil || refusals.Load() == 0 {
		t.Fatalf("the issue's next launch = %v after %d refused labels, want it refused by the warm pod's label", err, refusals.Load())
	}
	if s := g.sandbox(guest.Name); s != nil && s.UID == guest.UID || g.adoptionOf(testTree, guest.UID) {
		t.Fatalf("the warm pod whose tree label was refused = %+v, adopted %t, after the launch; want it deleted and no adoption recorded",
			s, g.adoptionOf(testTree, guest.UID))
	}
	g.eventually("the runtime's store to drop the deleted warm pod", func() bool {
		objs, err := g.r.sandboxes.GetIndexer().ByIndex(poolIssueIndex, labelValue(testTree))
		return err == nil && len(objs) == 0
	})
	before := refusals.Load()
	g.launcher(rootToken)
	loc, err := g.r.Spawn(g.ctx, spec)
	if err != nil || loc.Sandbox == nil {
		t.Fatalf("the launch after the refused one = %+v, %v; want it running", loc.Sandbox, err)
	}
	if s := g.sandbox(loc.Sandbox.Name); s == nil || s.UID == guest.UID || loc.Sandbox.PodUID == string(podUID) || refusals.Load() != before {
		t.Fatalf("the launch after the refused one runs in %+v, pod %s, after %d more refused labels; want another Sandbox than warm pod %s and no refused label",
			s, loc.Sandbox.PodUID, refusals.Load()-before, guest.UID)
	}
}
