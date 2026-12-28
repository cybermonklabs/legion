package sandbox

import (
	"context"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func disconnectLauncher(t *testing.T, g *rig, token claim.Token) {
	t.Helper()
	session := launcherSessionOf(g, token)
	if session == nil {
		t.Fatalf("%s has no launcher session to disconnect", token)
	}
	session.close()
	g.eventually("the runtime to lose "+string(token)+"'s launcher session", func() bool {
		return launcherSessionOf(g, token) == nil
	})
}

func TestARoundWhoseRolesLauncherIsGoneStaysOpenAndItsMarkEvictsNothing(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	architect := g.spawn(rootSpec(t))
	tester := g.spawn(workerSpec(t))
	name, recorded := architect.Sandbox.Name, architect.Sandbox.PodUID
	if tester.Sandbox.PodUID != recorded {
		t.Fatalf("the tester started in pod %s, want the architect's pod %s: this case needs two roles in one pod", tester.Sandbox.PodUID, recorded)
	}
	g.connectEveryRole(name)
	disconnectLauncher(t, g, rootToken)

	mark, err := g.r.ReplaceIssuePod(g.ctx, testTree, recorded, stillDue)
	if err == nil {
		t.Fatalf("the round over a pod whose architect's launcher is gone = %s, nil; want it failed, so the round stays open and tries again", mark)
	}
	if mark != runtime.Marked {
		t.Fatalf("the round answered %s with its error, want %s: the mark landed before the stop", mark, runtime.Marked)
	}
	markStored(g, g.r, name, roundDisplacedAnnotation, recorded)
	if evicted := evictionsOf(g); len(evicted) > 0 {
		t.Fatalf("the failed round asked to evict %v, want nothing", evicted)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != recorded || pod.DeletionTimestamp != nil {
		t.Fatalf("the failed round left the pod %+v, want %s untouched", pod, recorded)
	}

	g.clearActions()
	if _, err := g.r.Resume(g.ctx, &tester, testerResume(t)); err == nil {
		t.Fatal("the launch after the failed round replaced the pod, want it failed closed: a role of that pod was never stopped")
	}
	if evicted := evictionsOf(g); len(evicted) > 0 {
		t.Fatalf("the launch after the failed round asked to evict %v, want nothing: the mark alone evicts no pod whose role still runs", evicted)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != recorded {
		t.Fatalf("the launch after the failed round left the pod %+v, want %s standing", pod, recorded)
	}

	g.connectRunning(rootToken, architect.Sandbox.Generation)
	g.eventually("the architect's launcher to report its child again", func() bool {
		state, connected := g.r.launchers.state(rootToken, recorded)
		return connected && state.Child != nil
	})
	again, err := g.r.ReplaceIssuePod(g.ctx, testTree, recorded, stillDue)
	if err != nil || again != runtime.AlreadyMarked {
		t.Fatalf("the round again, once the architect's launcher is back = %s, %v; want %s with the roles stopped", again, err, runtime.AlreadyMarked)
	}
	g.clearActions()
	next, err := g.r.Resume(g.ctx, &tester, testerResume(t))
	if err != nil {
		t.Fatalf("the launch after the round that stopped every role: %v", err)
	}
	if evicted := evictionsOf(g); !slices.Equal(evicted, []types.UID{types.UID(recorded)}) {
		t.Fatalf("the launch asked to evict %v, want exactly the pod the round recorded, %s", evicted, recorded)
	}
	if next.Sandbox.PodUID == recorded {
		t.Fatalf("the tester resumed in the pod the round decided to replace, %s", recorded)
	}
}

func disconnectEveryLauncher(t *testing.T, g *rig, podUID string) {
	t.Helper()
	g.r.launchers.mu.Lock()
	var open []*launcherSession
	for _, session := range g.r.launchers.sessions {
		if session.podUID == podUID {
			open = append(open, session)
		}
	}
	g.r.launchers.mu.Unlock()
	if len(open) == 0 {
		t.Fatalf("no launcher of pod %s is connected, so this case proves nothing", podUID)
	}
	for _, session := range open {
		session.close()
	}
	g.eventually("the runtime to lose every launcher of the pod", func() bool {
		return len(g.r.launchers.connectedRoles(podUID)) == 0
	})
}

func TestARoundOverAPodThatCanRunNoRoleWaitsForNoLauncher(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*corev1.Pod){
		"its container has terminated": func(p *corev1.Pod) {
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{
				Name:  runtime.IssuePodContainer,
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "Error"}},
			}}
		},
		"the pod itself has ended": func(p *corev1.Pod) {
			p.Status.Phase = corev1.PodFailed
		},
		"the pod records an end of its own": func(p *corev1.Pod) {
			p.Status.Reason, p.Status.Message = "Evicted", "the node ran out of ephemeral-storage"
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			sandboxName, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
			disconnectEveryLauncher(t, g, recorded)
			g.editPod(sandboxName, "the pod's end to reach the store", end)
			mark, err := g.r.ReplaceIssuePod(g.ctx, testTree, recorded, stillDue)
			if err != nil || mark != runtime.Marked {
				t.Fatalf("the round over a pod that can run no role = %s, %v; want %s: no stop can reach a role there, and a wait would never end",
					mark, err, runtime.Marked)
			}
			if named := g.sandbox(sandboxName).Annotations[roundDisplacedAnnotation]; named != recorded {
				t.Fatalf("the Sandbox names %q for its round, want %s recorded", named, recorded)
			}
		})
	}
}

// TestARoundOverAControllerSandboxReplacesNothingAndAnswersItIsNoRoundsPod reads PodGone as "the
// pod this round names is not one a round may replace", which is what the answer means here: the
// controller's pod stands, and the round writes nothing over it. A round mark on a controller's
// Sandbox would be read by no launch, since a controller's launch is not covered by a round
// (roundCovers), so the pod would carry a decision nothing carries out.
func TestARoundOverAControllerSandboxReplacesNothingAndAnswersItIsNoRoundsPod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := controllerSpec(t)
	loc := g.spawn(spec)
	name := loc.Sandbox.Name
	g.clearActions()
	asked := 0
	mark, err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: spec.Claim, Locator: &loc}, func(context.Context) error {
		asked++
		return nil
	})
	if err != nil || mark != runtime.PodGone {
		t.Fatalf("the round over the controller's own Sandbox = %s, %v; want %s: its pod is no round's to replace", mark, err, runtime.PodGone)
	}
	if asked != 0 {
		t.Fatalf("the round asked %d times whether it was still due, want none: it decides nothing over a controller's pod", asked)
	}
	if s := g.sandbox(name); s.Annotations[roundDisplacedAnnotation] != "" || s.Annotations[displacedAnnotation] != "" {
		t.Fatalf("the round named %q for its round and %q displaced on the controller's Sandbox, want nothing written",
			s.Annotations[roundDisplacedAnnotation], s.Annotations[displacedAnnotation])
	}
	if wrote := sandboxWrites(g, name); len(wrote) > 0 {
		t.Fatalf("the round wrote %v to the controller's Sandbox, want nothing", wrote)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
		t.Fatalf("the round left the controller's pod %v, want %s untouched", pod, loc.Sandbox.PodUID)
	}
}
