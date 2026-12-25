package sandbox

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestIssueKeepsVolumeIsFalseWhereTheNextLaunchReplacesTheVolume(t *testing.T) {
	t.Parallel()
	name := SandboxName(childToken)
	launched := func(t *testing.T) (*rig, time.Time) {
		t.Helper()
		g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)))
		g.spawn(childSpec(t))
		opened := g.sandbox(name).CreationTimestamp.Add(time.Second)
		if !g.r.IssueKeepsVolume(childIssue, opened) {
			t.Fatal("IssueKeepsVolume of the kept Sandbox = false before any change, want true")
		}
		return g, opened
	}
	for _, tc := range []struct {
		name string
		move func(*Options)
	}{
		{"keep_volume turned off", func(o *Options) {
			o.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()}
		}},
		{"issue_volume grown", func(o *Options) {
			keptVolumes(SandboxMicroVM)(o)
			o.IssueVolume = resource.MustParse("100Gi")
		}},
		{"microvm.storage_class moved", func(o *Options) {
			keptVolumes(SandboxMicroVM)(o)
			o.Sandbox.MicroVM.StorageClass = "another-microvm-class"
		}},
		{"canary_issues moved the issue to gVisor", func(o *Options) {
			keptVolumes(SandboxMicroVM, childIssue)(o)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, opened := launched(t)
			r := secondRuntime(t, g, tc.move)()
			if r.IssueKeepsVolume(childIssue, opened) {
				t.Fatalf("IssueKeepsVolume = true after %s, want false: the issue's next launch replaces the Sandbox and deletes its kept volume", tc.name)
			}
		})
	}
	t.Run("the reset mark on the Sandbox", func(t *testing.T) {
		g, opened := launched(t)
		object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
		if err != nil {
			t.Fatal(err)
		}
		marked := object.(*unstructured.Unstructured).DeepCopy()
		annotations := marked.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[volumeResetAnnotation] = initContainer + " exited 1 in pod uid-pod-failed"
		marked.SetAnnotations(annotations)
		if err := g.dyn.Tracker().Update(sandboxGVR, marked, testNamespace); err != nil {
			t.Fatal(err)
		}
		g.eventually("the Sandbox store to see the reset mark", func() bool {
			stored, err := g.r.storedSandbox(name)
			return err == nil && stored != nil && stored.Annotations[volumeResetAnnotation] != ""
		})
		if g.r.IssueKeepsVolume(childIssue, opened) {
			t.Fatal("IssueKeepsVolume = true for a Sandbox that carries the reset mark, want false: the issue's next launch resets the volume")
		}
	})
}

func TestPlacedRoundReadsItsOwnKeptVolumeAfterDisplacement(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)), withWaitsToTheirSpan())
	shared := g.spawn(rootSpec(t))
	task := g.spawn(withTaskPlace(workerSpec(t), runtime.PlacePod, "test"))
	opened := g.sandbox(task.Sandbox.Name).CreationTimestamp.Add(time.Second)
	if !g.r.IssueKeepsVolume(testTree, opened) {
		t.Fatal("the shared pod's volume is not kept")
	}
	if err := g.r.ReplaceIssuePod(g.ctx, testTree, task.Sandbox.PodUID, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	editStoredSandbox(t, g, task.Sandbox.Name, "marked for a volume reset", func(u *unstructured.Unstructured) {
		marks := u.GetAnnotations()
		marks[volumeResetAnnotation] = "workspace init failed"
		u.SetAnnotations(marks)
	}, func(u *unstructured.Unstructured) bool {
		return u.GetAnnotations()[roundDisplacedAnnotation] == task.Sandbox.PodUID && u.GetAnnotations()[volumeResetAnnotation] != ""
	})
	if !g.r.IssueKeepsVolumeOf(testTree, shared.Sandbox.PodUID, opened) {
		t.Error("the shared round does not report its kept volume")
	}
	if g.r.IssueKeepsVolumeOf(testTree, task.Sandbox.PodUID, opened) {
		t.Error("the displaced task round reports a kept volume despite its reset mark")
	}
}

func TestAGoneTaskSandboxsRoundReportsNoKeptVolumeOfTheSharedPod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)), withWaitsToTheirSpan())
	g.spawn(rootSpec(t))
	task := g.spawn(withTaskPlace(workerSpec(t), runtime.PlacePod, "test"))
	opened := g.sandbox(task.Sandbox.Name).CreationTimestamp.Add(time.Second)
	if !g.r.IssueKeepsVolumeOf(testTree, task.Sandbox.PodUID, opened) {
		t.Fatal("the task's volume is not kept while its Sandbox is there")
	}
	if err := g.dyn.Tracker().Delete(sandboxGVR, testNamespace, task.Sandbox.Name); err != nil {
		t.Fatal(err)
	}
	g.eventually("the task's Sandbox gone from the runtime's store", func() bool {
		u, _ := g.r.storedObject(task.Sandbox.Name)
		return u == nil
	})
	if !g.r.IssueKeepsVolume(testTree, opened) {
		t.Fatal("the shared pod's volume is not kept")
	}
	if g.r.IssueKeepsVolumeOf(testTree, task.Sandbox.PodUID, opened) {
		t.Error("the round over the task pod whose Sandbox is gone reports a kept volume, the shared pod's")
	}
}

func TestPlacedRoundChecksCacheWhenItsOwnVolumeWillBeReset(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)), withWaitsToTheirSpan())
	shared := g.spawn(rootSpec(t))
	spec := withTaskPlace(workerSpec(t), runtime.PlacePod, "test")
	task := g.spawn(spec)
	g.advance(2 * time.Second)
	cacheStored(g, spec.Repository)
	if status, found := g.r.RepositoryCache(spec.Repository); !found || status.Ready {
		t.Fatalf("repository cache = %+v, found %t; want a cache that is not ready", status, found)
	}
	editStoredSandbox(t, g, task.Sandbox.Name, "marked for a volume reset", func(u *unstructured.Unstructured) {
		marks := u.GetAnnotations()
		marks[volumeResetAnnotation] = "workspace init failed"
		u.SetAnnotations(marks)
	}, func(u *unstructured.Unstructured) bool {
		return u.GetAnnotations()[volumeResetAnnotation] != ""
	})
	if err := g.r.IssueRepositoryCacheWaitOf(testTree, shared.Sandbox.PodUID, spec.Repository); err != nil {
		t.Errorf("the shared round waits for the cache despite reusing its checkout: %v", err)
	}
	if err := g.r.IssueRepositoryCacheWaitOf(testTree, task.Sandbox.PodUID, spec.Repository); err == nil {
		t.Error("the task round does not wait for the cache though its checkout will be reset")
	}
}

func TestARoundWaitsForACacheOnlyWhenTheKeptVolumeNeedsANewClone(t *testing.T) {
	t.Parallel()
	for _, corrected := range []bool{false, true} {
		name := "the replacement reuses the checkout on the kept volume"
		if corrected {
			name = "the replacement checks out a different repository"
		}
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)))
			spec := childSpec(t)
			old := g.spawn(spec)
			g.advance(2 * time.Second)
			if !g.r.IssueKeepsVolume(spec.Issue, *g.now.Load()) {
				t.Fatal("the original issue pod did not have a volume its next launch can keep")
			}
			if corrected {
				spec.Repository = ghrepo.MustParse("sjawhar/other-repo")
				if err := g.r.EnsureRepositoryCache(g.ctx, spec.Repository); err != nil {
					t.Fatal(err)
				}
			}
			cacheStored(g, spec.Repository)
			if status, found := g.r.RepositoryCache(spec.Repository); !found || status.Ready {
				t.Fatalf("replacement repository cache = %+v, found %t; want a cache that is not ready", status, found)
			}
			if wait := g.r.IssueRepositoryCacheWait(spec.Issue, spec.Repository); (wait != nil) != corrected {
				t.Fatalf("opening cache check = %v, repository corrected = %t", wait, corrected)
			}
			g.r.roundPodEnds = func(ctx context.Context, _ claim.Token, _ string, repo ghrepo.Repository) (bool, error) {
				return g.r.CheckIssueRepositoryCache(ctx, spec.Issue, repo) == nil, nil
			}
			got := g.resumeNext(old, &spec)
			if replaced := got.Sandbox.PodUID != old.Sandbox.PodUID; replaced == corrected {
				t.Fatalf("the launch replaced the old pod = %t, repository corrected = %t; want replacement only when it can reuse the checkout", replaced, corrected)
			}
		})
	}
}
