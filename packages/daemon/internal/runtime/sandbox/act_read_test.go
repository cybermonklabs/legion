package sandbox

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func readAct(g *rig, pod string) (runtime.ActState, bool, error) {
	g.t.Helper()
	state, decided := runtime.ActUncertain, false
	err := g.r.ReadAct(g.ctx, testTree, "", runtime.PodAct(pod), func(_ context.Context, read runtime.ActState) error {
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

func TestAKeyedReplacementThatFailedToSuspendIsNotMade(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)), withWaitsToTheirSpan())
	shared := g.spawn(rootSpec(t))
	task := g.spawn(withTaskPlace(workerSpec(t), runtime.PlacePod, "test"))
	if shared.Sandbox.PodUID == task.Sandbox.PodUID {
		t.Fatal("the shared and task Sandbox hold the same pod")
	}
	refused := errors.New("test refuses suspension")
	g.dyn.PrependReactor("patch", "sandboxes", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if patch := action.(k8stesting.PatchAction); patch.GetName() == task.Sandbox.Name && modePatched(t, string(patch.GetPatch()), modeSuspended) {
			return true, nil, refused
		}
		return false, nil, nil
	})
	var recorded bool
	err := g.r.ReplaceIssuePod(g.ctx, testTree, task.Sandbox.Name, task.Sandbox.PodUID, func(context.Context) error {
		recorded = true
		return nil
	})
	if !recorded || !errors.Is(err, refused) {
		t.Fatalf("the round recorded its act = %t, replacement error = %v; want the record before suspension failed", recorded, err)
	}
	if s, pod := g.sandbox(task.Sandbox.Name), g.pod(task.Sandbox.Name); s == nil || s.mode() != modeRunning || pod == nil || string(pod.UID) != task.Sandbox.PodUID {
		t.Fatal("the refused suspension did not leave the original task pod running")
	}
	for _, act := range []runtime.RecordedAct{runtime.PodAct(task.Sandbox.PodUID), runtime.VolumeAct(string(g.sandbox(task.Sandbox.Name).UID))} {
		t.Run(string(act.Takes), func(t *testing.T) {
			var state runtime.ActState
			decided := false
			err := g.r.ReadAct(g.ctx, testTree, "", act, func(_ context.Context, read runtime.ActState) error {
				state, decided = read, true
				return nil
			})
			if err != nil || !decided || state != runtime.ActNotMade {
				t.Errorf("recovery of the task's %s act: state %d, decided %t, error %v; want ActNotMade", act.Takes, state, decided, err)
			}
			release, err := g.r.lockPod(g.ctx, task.Sandbox.Name)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			err = g.r.ReadAct(g.ctx, testTree, "", act, func(context.Context, runtime.ActState) error {
				t.Error("recovery decided while the task's turn was held")
				return nil
			})
			if !errors.Is(err, runtime.ErrTurnBusy) {
				t.Errorf("recovery under the task's held turn = %v, want ErrTurnBusy", err)
			}
		})
	}
}

func TestARoundRecoveryTakesTheRecordedSandboxTurnEvenWhenItsCacheIsEmpty(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withWaitsToTheirSpan())
	g.spawn(rootSpec(t))
	task := g.spawn(withTaskPlace(workerSpec(t), runtime.PlacePod, "test"))
	name, uid := task.Sandbox.Name, task.Sandbox.PodUID
	object, err := g.r.storedObject(name)
	if err != nil || object == nil {
		t.Fatalf("read the task Sandbox before removing its cached copy: %v", err)
	}
	if err := g.r.sandboxes.GetStore().Delete(object); err != nil {
		t.Fatal(err)
	}
	release, err := g.r.lockPod(g.ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	err = g.r.ReadAct(g.ctx, testTree, name, runtime.PodAct(uid), func(context.Context, runtime.ActState) error {
		t.Error("recovery decided the task's act while its recorded Sandbox turn was held")
		return nil
	})
	if !errors.Is(err, runtime.ErrTurnBusy) {
		t.Errorf("recovery with the recorded Sandbox turn held returned %v, want ErrTurnBusy", err)
	}
}

func TestAPriorReleasesSharedActReadsItsTargetAfterSandboxDeletion(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)), withWaitsToTheirSpan())
	loc := g.spawn(rootSpec(t))
	name := loc.Sandbox.Name
	acts := []runtime.RecordedAct{runtime.PodAct(loc.Sandbox.PodUID), runtime.VolumeAct(string(g.sandbox(name).UID))}
	read := func(act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
		return g.r.ReadSharedAct(g.ctx, testTree, act, decide)
	}
	check := func(when string, want runtime.ActState) {
		t.Helper()
		for _, act := range acts {
			var decided bool
			var state runtime.ActState
			err := read(act, func(_ context.Context, got runtime.ActState) error {
				decided, state = true, got
				return nil
			})
			if err != nil || !decided || state != want {
				t.Errorf("the prior release's shared %s act %s: decided=%t, state=%d, err=%v; want state %d", act.Takes, when, decided, state, err, want)
			}
		}
	}
	check("while its target is live", runtime.ActNotMade)
	if err := g.dyn.Tracker().Delete(sandboxGVR, testNamespace, name); err != nil {
		t.Fatal(err)
	}
	g.eventually("the deleted shared Sandbox to leave the informer cache", func() bool {
		object, err := g.r.storedObject(name)
		return err == nil && object == nil
	})
	check("after deleting its Sandbox", runtime.ActMade)

	release, err := g.r.lockPod(g.ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for _, act := range acts {
		err := read(act, func(context.Context, runtime.ActState) error {
			t.Errorf("the shared %s act decided while its launch turn was held", act.Takes)
			return nil
		})
		if !errors.Is(err, runtime.ErrTurnBusy) {
			t.Errorf("the shared %s act under a held launch turn returned %v; want ErrTurnBusy", act.Takes, err)
		}
	}
}
