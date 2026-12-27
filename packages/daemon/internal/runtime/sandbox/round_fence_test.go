package sandbox

import (
	"errors"
	"testing"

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
