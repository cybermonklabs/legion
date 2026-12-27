package sandbox

import (
	"slices"
	"testing"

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
	disconnectLauncher(t, g, rootToken)

	mark, err := g.r.ReplaceIssuePod(g.ctx, testTree, recorded, stillDue)
	if err == nil {
		t.Fatalf("the round over a pod whose architect's launcher is gone = %s, nil; want it failed, so the round stays open and tries again", mark)
	}
	if mark != runtime.Marked {
		t.Fatalf("the round answered %s with its error, want %s: the mark landed before the stop", mark, runtime.Marked)
	}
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
