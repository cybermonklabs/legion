package sandbox

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func fencedResume(t *testing.T, g *rig, r *Runtime, loc runtime.Locator, fence *runtime.RoundFence) error {
	t.Helper()
	spec := testerResume(t)
	spec.RoundFence = fence
	_, err := r.Resume(g.ctx, &loc, spec)
	return err
}

func TestALaunchCarriesOutOnlyTheRoundItsFenceNames(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fence   func(recorded string) *runtime.RoundFence
		mark    func(t *testing.T, g *rig, r *Runtime, loc runtime.Locator)
		refused bool
	}{
		"its own mark": {
			fence: func(recorded string) *runtime.RoundFence {
				return &runtime.RoundFence{PodUID: recorded, Operation: firstOperation}
			},
			mark: func(t *testing.T, g *rig, r *Runtime, loc runtime.Locator) {
				markedWith(t, g, r, loc.Sandbox.PodUID, firstOperation)
			},
		},
		"the same pod under another operation": {
			fence: func(recorded string) *runtime.RoundFence {
				return &runtime.RoundFence{PodUID: recorded, Operation: secondOperation}
			},
			mark: func(t *testing.T, g *rig, r *Runtime, loc runtime.Locator) {
				markedWith(t, g, r, loc.Sandbox.PodUID, firstOperation)
			},
			refused: true,
		},
		"a mark that names no operation": {
			fence: func(recorded string) *runtime.RoundFence {
				return &runtime.RoundFence{PodUID: recorded, Operation: firstOperation}
			},
			mark: func(t *testing.T, g *rig, r *Runtime, loc runtime.Locator) {
				g.connectEveryRole(loc.Sandbox.Name)
				if _, err := r.ReplaceIssuePod(g.ctx, testTree, loc.Sandbox.PodUID, stillDue); err != nil {
					t.Fatalf("the round that records no operation: %v", err)
				}
			},
			refused: true,
		},
		"a fence that saw no mark, over a Sandbox that now records one": {
			fence: func(string) *runtime.RoundFence { return &runtime.RoundFence{} },
			mark: func(t *testing.T, g *rig, r *Runtime, loc runtime.Locator) {
				markedWith(t, g, r, loc.Sandbox.PodUID, firstOperation)
			},
			refused: true,
		},
		"a fence that saw no mark, over a Sandbox that records none": {
			fence: func(string) *runtime.RoundFence { return &runtime.RoundFence{} },
			mark:  func(*testing.T, *rig, *Runtime, runtime.Locator) {},
		},
		"no fence at all": {
			fence: func(string) *runtime.RoundFence { return nil },
			mark: func(t *testing.T, g *rig, r *Runtime, loc runtime.Locator) {
				markedWith(t, g, r, loc.Sandbox.PodUID, firstOperation)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			sandboxName, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
			tc.mark(t, g, g.r, loc)
			g.clearActions()
			err := fencedResume(t, g, g.r, loc, tc.fence(recorded))
			var awaiting *runtime.AwaitingPodRound
			if !tc.refused {
				if err != nil {
					t.Fatalf("the launch under a fence that holds = %v, want it carried out", err)
				}
				return
			}
			if !errors.As(err, &awaiting) {
				t.Fatalf("the launch under a fence that does not hold = %v, want it refused with a wait for its pod's round", err)
			}
			if wrote := g.writes(); len(wrote) > 0 {
				t.Fatalf("the refused launch wrote %v, want nothing", wrote)
			}
			if evicted := evictionsOf(g); len(evicted) > 0 {
				t.Fatalf("the refused launch asked to evict %v, want nothing", evicted)
			}
			if pod := g.pod(sandboxName); pod == nil || string(pod.UID) != recorded {
				t.Fatalf("the refused launch left the pod %v, want %s untouched", pod, recorded)
			}
		})
	}
}

func TestAFenceReadsThePodThatStandsBesideTheMark(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		rebuild bool
		fence   func(gone string) *runtime.RoundFence
		refused bool
		cleared bool
	}{
		"its own mark over a pod that went, with none in its place": {
			fence: func(gone string) *runtime.RoundFence {
				return &runtime.RoundFence{PodUID: gone, Operation: firstOperation}
			},
		},
		"its own mark over a pod that went, with another standing": {
			rebuild: true,
			fence: func(gone string) *runtime.RoundFence {
				return &runtime.RoundFence{PodUID: gone, Operation: firstOperation}
			},
			refused: true,
		},
		"a fence that saw no mark, over a stale mark of a pod that went": {
			rebuild: true,
			fence:   func(string) *runtime.RoundFence { return &runtime.RoundFence{} },
			cleared: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			name, gone := loc.Sandbox.Name, loc.Sandbox.PodUID
			markedWith(t, g, g.r, gone, firstOperation)
			if !tc.rebuild {
				g.setHold(true)
			}
			if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
				t.Fatal(err)
			}
			standing := ""
			g.eventually("the store to lose the pod the round marked", func() bool {
				pod := g.r.storedPod(name)
				if pod == nil {
					return !tc.rebuild
				}
				standing = string(pod.UID)
				return tc.rebuild && standing != gone
			})
			if tc.rebuild && standing == "" {
				t.Fatal("no pod stands in place of the one that went, so this case proves nothing")
			}
			g.clearActions()
			err := fencedResume(t, g, g.r, loc, tc.fence(gone))
			var awaiting *runtime.AwaitingPodRound
			if tc.refused {
				if !errors.As(err, &awaiting) {
					t.Fatalf("the launch whose fence names a pod that went, while %s stands, = %v; want it refused with a wait", standing, err)
				}
				if wrote := g.writes(); len(wrote) > 0 {
					t.Fatalf("the refused launch wrote %v, want nothing", wrote)
				}
				return
			}
			if err != nil && errors.As(err, &awaiting) {
				t.Fatalf("the launch under a fence that holds = %v, want it carried out", err)
			}
			if tc.cleared {
				if mark := g.sandbox(name).Annotations[roundDisplacedAnnotation]; mark == gone {
					t.Fatalf("the Sandbox still names the pod that went, %s, for its round; want the stale mark cleared as a launch clears one", gone)
				}
			}
		})
	}
}

func TestAHalfSetFenceIsACallersMistake(t *testing.T) {
	t.Parallel()
	for name, fence := range map[string]*runtime.RoundFence{
		"a pod with no operation":  {PodUID: "uid-pod-12"},
		"an operation with no pod": {Operation: firstOperation},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			g.clearActions()
			err := fencedResume(t, g, g.r, loc, fence)
			var awaiting *runtime.AwaitingPodRound
			if err == nil || errors.As(err, &awaiting) {
				t.Fatalf("the launch under a fence that names one field = %v, want a caller's error at once, not a wait", err)
			}
			if wrote := g.writes(); len(wrote) > 0 {
				t.Fatalf("the launch under a half-set fence wrote %v, want nothing", wrote)
			}
		})
	}
}

// TestARoundsOwnCallerFindsItsRoundAgainAfterAFailedTry holds that a launch which carries out a
// round and fails before the replacement lands leaves the round as its caller made it: the caller's
// checked retry replays its mark, and its fenced launch carries the round out.
func TestARoundsOwnCallerFindsItsRoundAgainAfterAFailedTry(t *testing.T) {
	t.Parallel()
	for name, retry := range map[string]func(t *testing.T, g *rig, loc runtime.Locator, fence *runtime.RoundFence){
		"the checked retry replays its mark": func(t *testing.T, g *rig, loc runtime.Locator, _ *runtime.RoundFence) {
			replayed := false
			mark, err := g.r.ReplaceCheckedIssuePod(g.ctx, testTree, loc.Sandbox.PodUID, firstOperation, func(_ context.Context, write func() error, replay bool) error {
				replayed = replay
				return write()
			})
			if err != nil || mark != runtime.Marked || !replayed {
				t.Fatalf("the caller's checked retry after the failed launch = %s, %v, replay %t; want %s and a replay: the round is still its own", mark, err, replayed, runtime.Marked)
			}
		},
		"the fenced launch carries the round out": func(t *testing.T, g *rig, loc runtime.Locator, fence *runtime.RoundFence) {
			if err := fencedResume(t, g, g.r, loc, fence); err != nil {
				t.Fatalf("the retry under the caller's own fence after a failed try = %v, want the round carried out", err)
			}
			if evicted := evictionsOf(g); !slices.Equal(evicted, []types.UID{types.UID(loc.Sandbox.PodUID)}) {
				t.Fatalf("the retry asked to evict %v, want exactly the pod the round recorded, %s", evicted, loc.Sandbox.PodUID)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withTestBootTimeout())
			loc := g.spawn(workerSpec(t))
			sandboxName, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
			markedWith(t, g, g.r, recorded, firstOperation)
			var refusing atomic.Bool
			refusing.Store(true)
			g.kube.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if a.GetSubresource() != "eviction" || !refusing.Load() {
					return false, nil, nil
				}
				return true, nil, apierrors.NewTooManyRequests("the API server is handling too many requests", 0)
			})
			fence := &runtime.RoundFence{PodUID: recorded, Operation: firstOperation}
			var awaiting *runtime.AwaitingPodRound
			if err := fencedResume(t, g, g.r, loc, fence); err == nil || errors.As(err, &awaiting) {
				t.Fatalf("the launch whose eviction stays overloaded = %v, want it failed after it carried the round as far as the eviction, or this case proves nothing", err)
			}
			if pod := g.pod(sandboxName); pod == nil || string(pod.UID) != recorded {
				t.Fatalf("the failed launch left the pod %v, want %s standing: nothing was evicted", pod, recorded)
			}
			markStored(g, g.r, sandboxName, roundOperationAnnotation, g.sandbox(sandboxName).Annotations[roundOperationAnnotation])
			refusing.Store(false)
			g.clearActions()
			retry(t, g, loc, fence)
		})
	}
}
