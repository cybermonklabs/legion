package sandbox

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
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
// sweep's to delete once no launch holds its turn, whether or not the issue is in a tree: it holds no data of the
// issue, as no role ran in it. A launch that holds the warm pod's turn settles it itself, so the sweep leaves it to
// that launch.
func TestTheOrphanSweepSettlesAWarmPodAnIssueAdoptedThatNoLaunchSettled(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		home     string
		held     bool
		labelled string
		deleted  bool
	}{
		"the issue is in a live tree":            {home: "LEGION-300", deleted: true},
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
				t.Fatalf("the warm pod after the sweep = %+v, adopted %t; want it deleted and no adoption recorded",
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
// launch after it runs in another Sandbox: no launch of the issue tries the refused warm pod again. Where the
// label only did not land (the patch's own test failed, or the API server was busy or gave no answer), the launch
// fails and keeps the warm pod, and the launch after it runs there. A launch sends a label the API server is too
// busy for again until its boot timeout, five minutes of real time here, or until its context ends, so the third
// failed label ends the context.
func TestANextLaunchWhoseTreeLabelTheAdoptedWarmPodRefusesDoesNotTryThatWarmPodAgain(t *testing.T) {
	t.Parallel()
	captured := func(name string) func(*testing.T) error {
		return func(t *testing.T) error { return capturedAnswer(t, name).statusError(t) }
	}
	for name, row := range map[string]struct {
		answer func(*testing.T) error
		kept   bool
	}{
		"an admission policy denies it": {answer: captured("admission-denied")},
		"the daemon may not patch it":   {answer: captured("forbidden")},
		"its own test failed":           {answer: captured("test-failed-resourceversion"), kept: true},
		"too many requests": {answer: func(*testing.T) error {
			return apierrors.NewTooManyRequests("the server has received too many requests and has asked us to try again later", 1)
		}, kept: true},
		"no answer": {answer: func(*testing.T) error {
			return errors.New("read tcp 10.0.0.1:443: connection reset by peer")
		}, kept: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newWarmRig(t, 1)
			guest := g.strandedGuest()
			answer := row.answer(t)
			var failing atomic.Bool
			var failed atomic.Int32
			failing.Store(true)
			launch, end := context.WithCancel(g.ctx)
			defer end()
			g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				patch := string(a.(k8stesting.PatchAction).GetPatch())
				if !failing.Load() || !strings.Contains(patch, string(guest.UID)) || !strings.Contains(patch, labelPatchPath(labelTree)) {
					return false, nil, nil
				}
				if failed.Add(1) == 3 {
					end()
				}
				return true, nil, answer
			})
			spec := rootSpec(t)
			spec.Tree = "LEGION-300"
			g.launcher(rootToken)
			_, err := g.r.Spawn(launch, spec)
			t.Logf("the issue's next launch answered %v after %d failed labels", err, failed.Load())
			if !errors.Is(err, answer) || failed.Load() == 0 {
				t.Fatalf("the issue's next launch = %v after %d failed labels, want it failed by the label's answer %v", err, failed.Load(), answer)
			}
			s := g.sandbox(guest.Name)
			if stands := s != nil && s.UID == guest.UID; stands != row.kept || !row.kept && g.adoptionOf(testTree, guest.UID) {
				t.Fatalf("the warm pod whose tree label failed = %+v, its adoption recorded %t, after the launch; want it kept: %t, and no adoption recorded of a deleted one",
					s, g.adoptionOf(testTree, guest.UID), row.kept)
			}
			if !row.kept {
				g.eventually("the runtime's store to drop the deleted warm pod", func() bool {
					objs, err := g.r.sandboxes.GetIndexer().ByIndex(poolIssueIndex, labelValue(testTree))
					return err == nil && len(objs) == 0
				})
			}
			failing.Store(!row.kept)
			before := failed.Load()
			g.launcher(rootToken)
			loc, err := g.r.Spawn(g.ctx, spec)
			if err != nil || loc.Sandbox == nil {
				t.Fatalf("the launch after the failed one = %+v, %v; want it running", loc.Sandbox, err)
			}
			next := g.sandbox(loc.Sandbox.Name)
			if next == nil || (next.UID == guest.UID) != row.kept || failed.Load() != before {
				t.Fatalf("the launch after the failed one runs in %+v after %d more failed labels; want it in warm pod %s: %t, and no failed label",
					next, failed.Load()-before, guest.UID, row.kept)
			}
		})
	}
}

// The launch that adopts a warm pod labels it with its tree (ensureSandbox), and where that fails it settles the warm
// pod (settleRefusedAdoption) by the rule the issue's next launch keeps
// (TestANextLaunchWhoseTreeLabelTheAdoptedWarmPodRefusesDoesNotTryThatWarmPodAgain): a label the API server refuses
// deletes the warm pod, and the pool records no adoption of it; a label that only did not land keeps the warm pod
// and its adoption, and the issue's next launch runs there.
func TestTheLaunchThatAdoptedAWarmPodSettlesAFailedTreeLabelAsTheNextLaunchDoes(t *testing.T) {
	t.Parallel()
	captured := func(name string) func(*testing.T) error {
		return func(t *testing.T) error { return capturedAnswer(t, name).statusError(t) }
	}
	for name, row := range map[string]struct {
		answer func(*testing.T) error
		kept   bool
	}{
		"an admission policy denies it": {answer: captured("admission-denied")},
		"the daemon may not patch it":   {answer: captured("forbidden")},
		"its own test failed":           {answer: captured("test-failed-resourceversion"), kept: true},
		"too many requests": {answer: func(*testing.T) error {
			return apierrors.NewTooManyRequests("the server has received too many requests and has asked us to try again later", 1)
		}, kept: true},
		"no answer": {answer: func(*testing.T) error {
			return errors.New("read tcp 10.0.0.1:443: connection reset by peer")
		}, kept: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newWarmRig(t, 1)
			guest := g.awaitReadyGuests(1)[0]
			answer := row.answer(t)
			var failing atomic.Bool
			var failed atomic.Int32
			failing.Store(true)
			launch, end := context.WithCancel(g.ctx)
			defer end()
			g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				patch := string(a.(k8stesting.PatchAction).GetPatch())
				if !failing.Load() || !strings.Contains(patch, string(guest.UID)) || !strings.Contains(patch, labelPatchPath(labelTree)) {
					return false, nil, nil
				}
				if failed.Add(1) == 3 {
					end()
				}
				return true, nil, answer
			})
			g.homeOf(testTree, testTree)
			g.launcher(rootToken)
			_, err := g.r.Spawn(launch, rootSpec(t))
			t.Logf("the launch that adopted the warm pod answered %v after %d failed labels", err, failed.Load())
			if !errors.Is(err, answer) || failed.Load() == 0 {
				t.Fatalf("the launch that adopted the warm pod = %v after %d failed labels, want it failed by the label's answer %v", err, failed.Load(), answer)
			}
			s := g.sandbox(guest.Name)
			stands := s != nil && s.UID == guest.UID
			if stands != row.kept || g.adoptionOf(testTree, guest.UID) != row.kept {
				t.Fatalf("the warm pod whose tree label failed in the launch that adopted it = %+v, its adoption recorded %t; want it and its adoption kept: %t",
					s, g.adoptionOf(testTree, guest.UID), row.kept)
			}
			if !row.kept {
				g.eventually("the runtime's store to drop the deleted warm pod", func() bool {
					objs, err := g.r.sandboxes.GetIndexer().ByIndex(poolIssueIndex, labelValue(testTree))
					return err == nil && len(objs) == 0
				})
			}
			failing.Store(!row.kept)
			before := failed.Load()
			g.launcher(rootToken)
			loc, err := g.r.Spawn(g.ctx, rootSpec(t))
			if err != nil || loc.Sandbox == nil {
				t.Fatalf("the launch after the failed one = %+v, %v; want it running", loc.Sandbox, err)
			}
			next := g.sandbox(loc.Sandbox.Name)
			if next == nil || (next.UID == guest.UID) != row.kept || failed.Load() != before {
				t.Fatalf("the launch after the failed one runs in %+v after %d more failed labels; want it in warm pod %s: %t, and no failed label",
					next, failed.Load()-before, guest.UID, row.kept)
			}
		})
	}
}

// The pool makes a warm pod's name again once the name is free, so a launch that waited for the turn of the warm
// pod its issue adopted can read another warm pod under that name. That one is no issue's, or another issue's by
// the next moment: the launch writes nothing on it and fails as for a warm pod that is gone.
func TestALaunchWritesNothingOnAnotherWarmPodUnderTheNameOfTheOneItsIssueAdopted(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	guest := g.strandedGuest()
	const another = types.UID("uid-another-warm-pod")
	var made atomic.Bool
	g.dyn.PrependReactor("get", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if a.(k8stesting.GetAction).GetName() != guest.Name || made.Swap(true) {
			return false, nil, nil
		}
		g.trackerEdits.Lock()
		defer g.trackerEdits.Unlock()
		object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, guest.Name)
		if err != nil {
			return true, nil, err
		}
		next := object.(*unstructured.Unstructured).DeepCopy()
		next.SetUID(another)
		next.SetResourceVersion(nextRigVersion())
		labels := next.GetLabels()
		delete(labels, labelIssue)
		next.SetLabels(labels)
		if err := g.dyn.Tracker().Update(sandboxGVR, next, testNamespace); err != nil {
			return true, nil, err
		}
		return false, nil, nil
	})
	var written atomic.Int32
	g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		patch := a.(k8stesting.PatchAction)
		if patch.GetName() == guest.Name && strings.Contains(string(patch.GetPatch()), labelPatchPath(labelTree)) {
			written.Add(1)
		}
		return false, nil, nil
	})
	spec := rootSpec(t)
	spec.Tree = "LEGION-300"
	g.launcher(rootToken)
	_, err := g.r.Spawn(g.ctx, spec)
	t.Logf("the launch answered %v after %d tree labels on the other warm pod", err, written.Load())
	if want := "the warm pod " + guest.Name + " the issue adopted is gone"; !made.Load() || err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("the launch that read another warm pod under the name of its own = %v, want %q", err, want)
	}
	if s := g.sandbox(guest.Name); written.Load() != 0 || s != nil && s.UID == another && s.Labels[labelTree] != "" {
		t.Errorf("the other warm pod after the launch = %+v with %d tree labels written, want it with no tree's label", s, written.Load())
	}
}

// The orphan sweep handles Sandboxes one after another, so it settles a stranded warm pod by asking for its delete,
// not by waiting until the warm pod is gone: a warm pod that the API server is slow to delete holds back neither the
// Sandboxes the sweep handles after it nor the sweep's end, which the pod round of a waiting retro needs. The boot
// timeout, which bounds a wait for a delete, is two minutes here; the sweep ends well inside it, having asked for the
// warm pod's delete once and recording no adoption of it.
func TestTheOrphanSweepDoesNotWaitOutTheDeleteOfAStrandedWarmPod(t *testing.T) {
	t.Parallel()
	const bootTimeout, bound = 2 * time.Minute, 10 * time.Second
	g := newWarmRig(t, 1, withOptions(func(o *Options) { o.BootTimeout = bootTimeout }))
	guest := g.strandedGuest()
	var asked atomic.Int32
	g.dyn.PrependReactor("delete", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if a.(k8stesting.DeleteAction).GetName() != guest.Name {
			return false, nil, nil
		}
		// The API server takes the delete and the warm pod stays, as while its pod's finalizers run.
		asked.Add(1)
		return true, nil, nil
	})
	g.eventually("the runtime's store to hold the stranded warm pod as the API server does", func() bool {
		cached, found, _ := g.r.sandboxes.GetStore().GetByKey(testNamespace + "/" + guest.Name)
		s := g.sandbox(guest.Name)
		return found && s != nil && cached.(*unstructured.Unstructured).GetResourceVersion() == s.ResourceVersion
	})
	swept := make(chan error, 1)
	go func() { swept <- g.r.ReconcileOrphans(g.ctx, nil, 0) }()
	select {
	case err := <-swept:
		if err != nil {
			t.Fatalf("the orphan sweep: %v", err)
		}
	case <-time.After(bound):
		g.stop()
		err := <-swept
		t.Fatalf("the orphan sweep still waited on the delete of stranded warm pod %s after %s (boot timeout %s), and answered %v once stopped; want it to ask for the delete and go on",
			guest.Name, bound, bootTimeout, err)
	}
	if asked.Load() != 1 || g.adoptionOf(testTree, guest.UID) {
		t.Fatalf("after the sweep: %d deletes asked for the stranded warm pod, adoption recorded %t; want one delete asked for and no adoption",
			asked.Load(), g.adoptionOf(testTree, guest.UID))
	}
}
