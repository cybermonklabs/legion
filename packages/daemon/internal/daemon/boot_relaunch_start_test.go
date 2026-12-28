package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestABootWritesNoStartForALaunchItsOwnRelaunchTakesUp says a boot starts each task worker it owes
// exactly once. The previous daemon stopped inside the start of the tester's next task launch: the
// claim is written launching at a new generation and launch 2 is bound to that generation, but the
// runtime made no process. The boot's relaunch releases that launch to queued and starts nothing of
// its own; the boot's reconcile pass then starts it once, on the same task launch and binding, and a
// later pass starts nothing more. A tester whose process ended before the boot, left queued, gets the
// one start of its next launch from the same boot.
func TestABootWritesNoStartForALaunchItsOwnRelaunchTakesUp(t *testing.T) {
	t.Parallel()
	unfinished := newTaskReadyRig(t)
	dead := unfinished.m.Claim().Generation
	unfinished.die(false)
	stopping, stopDaemon := context.WithCancel(unfinished.ctx)
	defer stopDaemon()
	hooked := 0
	stopInTheStart := func(ctx context.Context) error {
		hooked++
		stopDaemon()
		return ctx.Err()
	}
	unfinished.issue.rt.OnResume, unfinished.issue.rt.OnSpawn = stopInTheStart, stopInTheStart
	err := unfinished.w.launchSelectedTask(stopping, unfinished.snapshot, unfinished.slot)
	testwait.Returns(t, "the tester's machine's decisions in flight to end", unfinished.m.Wait)
	unfinished.issue.rt.OnResume, unfinished.issue.rt.OnSpawn = nil, nil
	// The injection first: a stop that never landed in the runtime call leaves no unfinished launch,
	// and every check below would read a plain come-back as a clean pass.
	if hooked != 1 || !errors.Is(err, context.Canceled) {
		t.Fatalf("the daemon's stop in the tester's next start ran %d times and ended %v, want one stop inside the runtime call", hooked, err)
	}
	left, held := unfinished.persisted(), unfinished.latest()
	if left.State != supervise.StateLaunching || left.Locator != nil || left.Generation <= dead || len(left.BootTokenHash) == 0 ||
		held.Launch != 2 || held.ProcessGeneration != left.Generation || held.ProcessLocator != nil || held.Session != "" || held.EndedAt != nil {
		t.Fatalf("the stopped start left the claim %s at generation %d with locator %v and launch %+v, "+
			"want a launching claim past generation %d with no process and launch 2 bound to it", left.State, left.Generation, left.Locator, held, dead)
	}

	unfinished.restart()
	if c := unfinished.m.Claim(); !c.UnfinishedLaunch() {
		t.Fatalf("the boot restored the tester %s with locator %v, want the launch the previous daemon did not finish", c.State, c.Locator)
	}
	starts := unfinished.starts()
	unfinished.relaunchAtBoot(unfinished.worker)
	if state, _ := storedState(t, unfinished.st.Pool(), unfinished.worker); state != string(supervise.StateQueued) || unfinished.starts() != starts {
		t.Fatalf("after the boot's relaunch the store holds the claim %s after %d starts, want it released to queued and no start of the boot's own",
			state, unfinished.starts()-starts)
	}
	if released := unfinished.latest(); released.TaskLaunch != held.TaskLaunch || released.ProcessGeneration != 0 || released.ProcessLocator != nil || released.EndedAt != nil {
		t.Fatalf("the boot's relaunch left launch %+v, want launch %+v unbound and open for its one start", released, held.TaskLaunch)
	}
	unfinished.pass("the boot's reconcile pass")
	started, after := unfinished.latest(), unfinished.persisted()
	if got := unfinished.starts(); got != starts+1 {
		t.Fatalf("the boot made %d starts for the tester of %s, whose launch its own relaunch takes up; want its one start", got-starts, custodyTestIssue)
	}
	if started.TaskLaunch != held.TaskLaunch || started.BindingID != held.BindingID || started.ProcessGeneration != after.Generation ||
		after.Generation <= left.Generation || started.ProcessLocator == nil || after.Locator == nil {
		t.Fatalf("the boot's start left launch %+v and the claim at generation %d with locator %v, "+
			"want launch %+v under the same binding bound to the started process", started, after.Generation, after.Locator, held.TaskLaunch)
	}
	unfinished.pass("the reconcile pass after the boot's start")
	if got, latest := unfinished.starts(), unfinished.latest(); got != starts+1 || latest.TaskLaunch != held.TaskLaunch {
		t.Errorf("the next pass left %d starts in all for the tester of %s and launch %+v, want the boot's one start of launch %+v",
			got-starts, custodyTestIssue, latest.TaskLaunch, held.TaskLaunch)
	}

	stopped := newTaskReadyRig(t)
	stopped.die(false)
	stopped.restart()
	if c := stopped.m.Claim(); c.UnfinishedLaunch() || c.State != supervise.StateQueued {
		t.Fatalf("the boot restored the stopped tester %s with locator %v, want it queued", c.State, c.Locator)
	}
	before, stoppedStarts := stopped.latest(), stopped.starts()
	stopped.relaunchAtBoot()
	stopped.pass("the boot's reconcile pass")
	stopped.pass("the reconcile pass after the boot's start")
	if got := stopped.starts(); got != stoppedStarts+1 {
		t.Errorf("the boot made %d starts for the tester of %s, which a stop left queued; want the one start of its next launch", got-stoppedStarts, custodyTestIssue)
	}
	if l, c := stopped.latest(), stopped.persisted(); l.Launch != before.Launch+1 || l.ProcessGeneration != c.Generation || l.ProcessLocator == nil || c.Locator == nil {
		t.Errorf("the boot's start of the stopped tester left launch %+v and the claim at generation %d with locator %v, want launch %d bound to the started process",
			l, c.Generation, c.Locator, before.Launch+1)
	}
}

func storedState(t *testing.T, pool *store.Pool, token claim.Token) (string, string) {
	t.Helper()
	var state, session string
	if err := pool.QueryRow(context.Background(), `select state, session from claims where token = $1`, string(token)).Scan(&state, &session); err != nil {
		t.Fatalf("read the stored claim %s: %v", token, err)
	}
	return state, session
}

// relaunchAtBoot runs the supervisor's side of a boot over the rig's restored worker: the boot's
// relaunch of the launches the previous daemon left unfinished, as supervision.start hands them to
// launchUnfinished. It fails if the boot refused a relaunch.
func (f *taskReadyRig) relaunchAtBoot(unfinished ...claim.Token) {
	f.t.Helper()
	s := &supervision{log: quietLogger(), supervisor: f.issue.sup, runtime: f.issue.rt}
	if refused := s.launchUnfinished(f.ctx, waitingLaunches(unfinished)); len(refused) != 0 {
		f.t.Fatalf("the boot refused to relaunch %v", refused)
	}
	testwait.Returns(f.t, "the tester's machine's decisions in flight to end", f.m.Wait)
}
