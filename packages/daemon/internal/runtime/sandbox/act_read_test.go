package sandbox

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func readAct(g *rig, pod string) (runtime.ActState, bool, error) {
	g.t.Helper()
	state, decided := runtime.ActUncertain, false
	err := g.r.ReadAct(g.ctx, testTree, runtime.PodAct(pod), func(_ context.Context, read runtime.ActState) error {
		state, decided = read, true
		return nil
	})
	return state, decided, err
}

func TestAReplacementsRecordIsReadUnderItsPodsTurnFromTheAPIServer(t *testing.T) {
	t.Parallel()
	t.Run("a launch holds the pod's launch turn", func(t *testing.T) {
		g := newRig(t, nil)
		loc := g.spawn(workerSpec(t))
		release, err := g.r.lockPod(g.ctx, loc.Sandbox.Name)
		if err != nil {
			t.Fatalf("take the pod's launch turn: %v", err)
		}
		defer release()
		if _, decided, err := readAct(g, loc.Sandbox.PodUID); !errors.Is(err, runtime.ErrTurnBusy) || decided {
			t.Fatalf("ReadAct under a held launch turn answered %v and decided=%t, want ErrTurnBusy and nothing decided", err, decided)
		}
	})
	t.Run("the stores' feeds fail, and the Sandbox was suspended over the pod since", func(t *testing.T) {
		g := newRig(t, nil, withBreakableFeeds())
		loc := g.spawn(workerSpec(t))
		g.refuseFeeds(errors.New("the api server refuses the watch"))
		testwait.Eventually(t, "the stores' feeds to fail", func() bool { return g.r.sandboxFeed.check() != nil && g.r.podFeed.check() != nil })
		if _, err := g.dyn.Resource(sandboxGVR).Namespace(testNamespace).Patch(g.ctx, loc.Sandbox.Name, types.MergePatchType,
			[]byte(`{"spec":{"operatingMode":"`+modeSuspended+`"}}`), metav1.PatchOptions{}); err != nil {
			t.Fatalf("suspend the Sandbox through the API: %v", err)
		}
		if s, _ := g.r.storedSandbox(loc.Sandbox.Name); s == nil || s.mode() != modeRunning {
			t.Fatalf("the Sandbox store holds %+v, want the Running copy it last heard, or this case proves nothing", s)
		}
		state, decided, err := readAct(g, loc.Sandbox.PodUID)
		if err != nil || !decided || state != runtime.ActMade {
			t.Fatalf("ReadAct answered %v, decided=%t, state %d; want the act made, as the API server holds the Sandbox Suspended", err, decided, state)
		}
	})
	t.Run("control: the pod runs as the Sandbox's own", func(t *testing.T) {
		g := newRig(t, nil)
		loc := g.spawn(workerSpec(t))
		state, decided, err := readAct(g, loc.Sandbox.PodUID)
		if err != nil || !decided || state != runtime.ActNotMade {
			t.Fatalf("ReadAct answered %v, decided=%t, state %d; want the act not made", err, decided, state)
		}
	})
}

func TestAVolumeActReadsSuspendedOnlyWhileItsSandboxIsSuspendedAndNotBeingDeleted(t *testing.T) {
	t.Parallel()
	name, err := issueSandboxName(testProject, testTree)
	if err != nil {
		t.Fatal(err)
	}
	labels := claimLabels(claim.RoleTester)
	deleting := func(u k8sruntime.Object) k8sruntime.Object {
		at := metav1.Now()
		u.(metav1.Object).SetDeletionTimestamp(&at)
		u.(metav1.Object).SetFinalizers([]string{metav1.FinalizerDeleteDependents})
		return u
	}
	for _, tc := range []struct {
		name    string
		objects []k8sruntime.Object
		want    runtime.ActState
	}{
		{name: "a suspended Sandbox", objects: []k8sruntime.Object{sandboxObject(t, name, "uid-sandbox", modeSuspended, labels)},
			want: runtime.ActSuspended},
		{name: "a suspended Sandbox being deleted", objects: []k8sruntime.Object{deleting(sandboxObject(t, name, "uid-sandbox", modeSuspended, labels))},
			want: runtime.ActUncertain},
		{name: "a running Sandbox whose pod is missing", objects: []k8sruntime.Object{sandboxObject(t, name, "uid-sandbox", modeRunning, labels)},
			want: runtime.ActUncertain},
		{name: "control: a running Sandbox with its live pod", objects: []k8sruntime.Object{sandboxObject(t, name, "uid-sandbox", modeRunning, labels),
			podObject(name, "uid-pod-live", "uid-sandbox", labels, runningStatus())}, want: runtime.ActNotMade},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, tc.objects, withoutController())
			state, decided := runtime.ActUncertain, false
			err := g.r.ReadAct(g.ctx, testTree, runtime.VolumeAct("uid-sandbox"), func(_ context.Context, read runtime.ActState) error {
				state, decided = read, true
				return nil
			})
			if err != nil || !decided || state != tc.want {
				t.Fatalf("ReadAct answered %v, decided=%t, state %d; want state %d", err, decided, state, tc.want)
			}
		})
	}
}
