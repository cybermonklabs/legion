package sandbox

import (
	"context"
	"errors"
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
			if corrected {
				next := nextGeneration(spec, spec.Generation+1)
				next.ResumeSessionFile = resumeSession
				if _, err := g.r.Resume(g.ctx, &old, next); !errors.Is(err, runtime.ErrAwaitingPodRound) {
					t.Fatalf("the launch for the corrected repository = %v, want a wait for its cache", err)
				}
				if pod := g.pod(old.Sandbox.Name); pod == nil || string(pod.UID) != old.Sandbox.PodUID {
					t.Fatalf("the waiting launch left the pod %v, want %s kept", pod, old.Sandbox.PodUID)
				}
				return
			}
			if got := g.resumeNext(old, &spec); got.Sandbox.PodUID == old.Sandbox.PodUID {
				t.Fatalf("the launch kept the old pod %s, want it replaced: the new pod reuses the checkout", old.Sandbox.PodUID)
			}
		})
	}
}
