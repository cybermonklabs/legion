package pause

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

type sandboxCall struct {
	pause          int64
	heldPods       bool
	stillPaused    bool
	heldController bool
}

type fakeSandboxes struct {
	svc *Service

	mu                     sync.Mutex
	suspends, restores     []sandboxCall
	suspendErr, restoreErr error
}

func (f *fakeSandboxes) call(pause int64) sandboxCall {
	_, paused := f.svc.Paused()
	_, controller := f.svc.ControllerPaused()
	return sandboxCall{pause: pause, heldPods: f.svc.HoldsSandboxes(), stillPaused: paused, heldController: controller}
}

func (f *fakeSandboxes) SuspendProject(_ context.Context, pause int64) ([]string, error) {
	call := f.call(pause)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.suspends = append(f.suspends, call)
	if f.suspendErr != nil {
		return nil, f.suspendErr
	}
	return []string{"legion-legion-legion-209"}, nil
}

func (f *fakeSandboxes) RestoreProject(_ context.Context, pause int64) ([]string, error) {
	call := f.call(pause)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restores = append(f.restores, call)
	if f.restoreErr != nil {
		return nil, f.restoreErr
	}
	return []string{"legion-legion-legion-209"}, nil
}

func (f *fakeSandboxes) calls() (suspends, restores []sandboxCall) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.suspends), slices.Clone(f.restores)
}

func (f *fakeSandboxes) fail(suspend, restore error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.suspendErr, f.restoreErr = suspend, restore
}

func withSandboxes(r *rig) *fakeSandboxes {
	sandboxes := &fakeSandboxes{svc: r.svc}
	r.svc.SetSandboxes(sandboxes)
	return sandboxes
}

func TestAPauseWithoutSuspendRunningSuspendsNoSandbox(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRig(t)
	seedClaims(t, r.st)
	registerController(t, r.st)
	sandboxes := withSandboxes(r)
	pause, err := r.svc.Pause(ctx, controller, "the model provider refuses every call")
	if err != nil {
		t.Fatalf("pause as the controller: %v", err)
	}
	if pause.SuspendRunning || r.svc.HoldsSandboxes() {
		t.Fatalf("the pause is %+v and holds the Sandboxes %t, want a pause that holds none", pause, r.svc.HoldsSandboxes())
	}
	if _, held := r.svc.ControllerPaused(); held {
		t.Fatal("the controller's own pause without suspendRunning holds the controller")
	}
	r.clock.Advance(time.Minute)
	if _, _, err := r.svc.Resume(ctx, controller); err != nil {
		t.Fatalf("resume as the controller: %v", err)
	}
	if suspends, restores := sandboxes.calls(); len(suspends)+len(restores) != 0 {
		t.Fatalf("the pause and its resume asked the runtime to suspend %+v and restore %+v, want neither", suspends, restores)
	}
}

func TestAPauseThatSuspendsRunningHoldsThePodsAcrossARestartAndItsResumeRestoresThemFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRig(t)
	seedClaims(t, r.st)
	registerController(t, r.st)
	sandboxes := withSandboxes(r)
	pause, err := r.svc.PauseSuspendingRunning(ctx, controller, "an agent sends to a broken hub")
	if err != nil {
		t.Fatalf("pause suspending running, as the controller: %v", err)
	}
	if !pause.SuspendRunning {
		t.Fatalf("the pause is %+v, want one that suspended running", pause)
	}
	suspends, _ := sandboxes.calls()
	if len(suspends) != 1 || suspends[0].pause != pause.ID {
		t.Fatalf("the runtime was asked to suspend %+v, want once for pause %d", suspends, pause.ID)
	}
	if !suspends[0].heldPods || !suspends[0].heldController {
		t.Fatalf("at the suspension the service held the pods %t and the controller %t, want both held first, so that nothing starts a pod again",
			suspends[0].heldPods, suspends[0].heldController)
	}

	restarted := rigOn(t, r.st, r.clock)
	if restarted.svc.HoldsSandboxes() {
		t.Fatal("a service that has read no pause holds the Sandboxes")
	}
	if _, found, err := restarted.svc.Load(ctx); err != nil || !found {
		t.Fatalf("load the open pause after a restart: found %t, %v", found, err)
	}
	if _, held := restarted.svc.ControllerPaused(); !restarted.svc.HoldsSandboxes() || !held {
		t.Fatalf("after a restart the service holds the Sandboxes %t and the controller %t, want both held", restarted.svc.HoldsSandboxes(), held)
	}
	after := withSandboxes(restarted)
	restarted.clock.Advance(time.Hour)
	ended, _, err := restarted.svc.Resume(ctx, operator)
	if err != nil {
		t.Fatalf("resume after the restart: %v", err)
	}
	if ended.ID != pause.ID {
		t.Fatalf("the resume ended pause %d, want %d", ended.ID, pause.ID)
	}
	_, restores := after.calls()
	if len(restores) != 1 || restores[0].pause != pause.ID || !restores[0].stillPaused || !restores[0].heldPods {
		t.Fatalf("the runtime was asked to restore %+v, want once for pause %d while the pause still stood", restores, pause.ID)
	}
	if _, paused := restarted.svc.Paused(); paused || restarted.svc.HoldsSandboxes() {
		t.Fatalf("after the resume the service is paused %t and holds the Sandboxes %t, want neither", paused, restarted.svc.HoldsSandboxes())
	}
	if _, held := restarted.svc.ControllerPaused(); held {
		t.Fatal("after the resume the service holds the controller")
	}
}

func TestAFailedSuspensionOrRestoreKeepsThePause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRig(t)
	seedClaims(t, r.st)
	sandboxes := withSandboxes(r)
	refused := errors.New("the API server refused the patch of Sandbox legion-legion-legion-209")
	sandboxes.fail(refused, nil)
	_, err := r.svc.PauseSuspendingRunning(ctx, operator, "an agent sends to a broken hub")
	var failed *SandboxesError
	if !errors.As(err, &failed) || !errors.Is(err, refused) || failed.Restore {
		t.Fatalf("the pause whose suspension failed = %v, want a suspension's SandboxesError that wraps the refusal", err)
	}
	open, found, readErr := r.svc.OpenPause(ctx)
	if readErr != nil || !found || open.ID != failed.Pause.ID || !open.SuspendRunning {
		t.Fatalf("after the failed suspension the open pause is %+v (found %t, %v), want pause %d standing", open, found, readErr, failed.Pause.ID)
	}
	if id, paused := r.svc.Paused(); !paused || id != open.ID || !r.svc.HoldsSandboxes() {
		t.Fatalf("after the failed suspension the service is paused at %d (%t) holding the Sandboxes %t, want pause %d held",
			id, paused, r.svc.HoldsSandboxes(), open.ID)
	}

	sandboxes.fail(nil, refused)
	r.clock.Advance(time.Minute)
	_, _, err = r.svc.Resume(ctx, operator)
	if !errors.As(err, &failed) || !errors.Is(err, refused) || !failed.Restore || failed.Pause.ID != open.ID {
		t.Fatalf("the resume whose restore failed = %v, want a restore's SandboxesError of pause %d that wraps the refusal", err, open.ID)
	}
	if still, found, readErr := r.svc.OpenPause(ctx); readErr != nil || !found || still.ID != open.ID {
		t.Fatalf("after the failed restore the open pause is %+v (found %t, %v), want pause %d standing", still, found, readErr, open.ID)
	}
	if _, paused := r.svc.Paused(); !paused || !r.svc.HoldsSandboxes() {
		t.Fatalf("after the failed restore the service is paused %t and holds the Sandboxes %t, want both", paused, r.svc.HoldsSandboxes())
	}

	sandboxes.fail(nil, nil)
	if _, _, err := r.svc.Resume(ctx, operator); err != nil {
		t.Fatalf("the resume after the restore came right: %v", err)
	}
	if _, restores := sandboxes.calls(); len(restores) != 2 {
		t.Fatalf("the runtime was asked to restore %d times, want the failed restore and its retry", len(restores))
	}
	if _, paused := r.svc.Paused(); paused || r.svc.HoldsSandboxes() {
		t.Fatalf("after the retried resume the service is paused %t and holds the Sandboxes %t, want neither", paused, r.svc.HoldsSandboxes())
	}
}

func TestAPauseThatSuspendsRunningOnADaemonWithNoSandboxesFailsAndStands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRig(t)
	seedClaims(t, r.st)
	_, err := r.svc.PauseSuspendingRunning(ctx, operator, "an agent sends to a broken hub")
	var failed *SandboxesError
	if !errors.As(err, &failed) || !errors.Is(err, ErrNoSandboxes) {
		t.Fatalf("the pause on a daemon with no Sandboxes = %v, want a SandboxesError that wraps ErrNoSandboxes", err)
	}
	if _, paused := r.svc.Paused(); !paused {
		t.Fatal("the pause does not stand after its suspension failed")
	}
	r.clock.Advance(time.Minute)
	if _, _, err := r.svc.Resume(ctx, operator); err != nil {
		t.Fatalf("the resume on a daemon with no Sandboxes: %v", err)
	}
}
