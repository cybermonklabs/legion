package pause

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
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

func TestTheBootFinishesTheSuspensionOfTheOpenPause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRig(t)
	seedClaims(t, r.st)
	sandboxes := withSandboxes(r)
	// The daemon wrote the pause and stopped before each Sandbox was suspended.
	sandboxes.fail(errors.New("the daemon stopped before every patch"), nil)
	var failed *SandboxesError
	if _, err := r.svc.PauseSuspendingRunning(ctx, operator, "an agent sends to a broken hub"); !errors.As(err, &failed) {
		t.Fatalf("the pause whose suspension did not finish = %v, want a SandboxesError", err)
	}

	restarted := rigOn(t, r.st, r.clock)
	if _, found, err := restarted.svc.Load(ctx); err != nil || !found {
		t.Fatalf("load the open pause after a restart: found %t, %v", found, err)
	}
	after := withSandboxes(restarted)
	if err := restarted.svc.FinishSuspension(ctx); err != nil {
		t.Fatalf("finish the suspension at the boot: %v", err)
	}
	suspends, _ := after.calls()
	if len(suspends) != 1 || suspends[0].pause != failed.Pause.ID || !suspends[0].heldPods {
		t.Fatalf("at the boot the runtime was asked to suspend %+v, want once for pause %d with the pods held", suspends, failed.Pause.ID)
	}

	plain := newRig(t)
	seedClaims(t, plain.st)
	none := withSandboxes(plain)
	if err := plain.svc.FinishSuspension(ctx); err != nil {
		t.Fatalf("finish the suspension with no pause: %v", err)
	}
	if _, err := plain.svc.Pause(ctx, operator, "the model provider is down"); err != nil {
		t.Fatal(err)
	}
	if err := plain.svc.FinishSuspension(ctx); err != nil {
		t.Fatalf("finish the suspension of a pause without suspendRunning: %v", err)
	}
	if suspends, _ := none.calls(); len(suspends) != 0 {
		t.Fatalf("with no pause, then a pause without suspendRunning, the boot asked to suspend %+v, want nothing", suspends)
	}
}

func TestAFailedSuspensionIsTriedAgainAtEachRefreshUntilItSucceeds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRig(t)
	seedClaims(t, r.st)
	sandboxes := withSandboxes(r)
	sandboxes.fail(errors.New("the API server refused the patch"), nil)
	var failed *SandboxesError
	if _, err := r.svc.PauseSuspendingRunning(ctx, operator, "an agent sends to a broken hub"); !errors.As(err, &failed) {
		t.Fatalf("the pause whose suspension failed = %v, want a SandboxesError", err)
	}
	if err := r.svc.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	sandboxes.fail(nil, nil)
	if err := r.svc.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	suspends, _ := sandboxes.calls()
	if len(suspends) != 3 {
		t.Fatalf("the runtime was asked to suspend %d times, want the failed pause's, the refresh's that failed again, and the one that succeeded", len(suspends))
	}
	for _, call := range suspends {
		if call.pause != failed.Pause.ID || !call.heldPods {
			t.Fatalf("the runtime was asked to suspend %+v, want pause %d with the pods held", call, failed.Pause.ID)
		}
	}
}

func TestAResumeWhoseCommitNeverLandsSuspendsAgainTheSandboxesItRestored(t *testing.T) {
	ctx := context.Background()
	r := newFaultedRig(t)
	sandboxes := withSandboxes(r.rig)
	pause, err := r.svc.PauseSuspendingRunning(ctx, operator, "an agent sends to a broken hub")
	if err != nil {
		t.Fatalf("pause suspending running: %v", err)
	}
	r.clock.Advance(30 * time.Minute)
	fired := r.fault.Cut(resumeMatch, testdb.CutBeforeCommit)
	_, _, err = r.svc.Resume(ctx, operator)
	testdb.Met(t, fired)
	if err == nil {
		t.Fatal("the resume whose commit never landed = nil, want its failure")
	}
	if r.openPause(t) != pause.ID {
		t.Fatalf("the open pause after a resume that never landed = %d, want pause %d still", r.openPause(t), pause.ID)
	}
	suspends, restores := sandboxes.calls()
	if len(restores) != 1 || len(suspends) != 2 || suspends[1].pause != pause.ID || !suspends[1].heldPods || !suspends[1].stillPaused {
		t.Fatalf("the failed resume asked to restore %+v and to suspend %+v, want one restore, then a suspension for pause %d while it stood",
			restores, suspends, pause.ID)
	}
	if _, _, err := r.svc.Resume(ctx, operator); err != nil {
		t.Fatalf("the retry with no fault = %v, want nil", err)
	}
	if suspends, restores := sandboxes.calls(); len(restores) != 2 || len(suspends) != 2 {
		t.Fatalf("the retried resume asked to restore %d and to suspend %d times in all, want 2 and 2", len(restores), len(suspends))
	}
}
