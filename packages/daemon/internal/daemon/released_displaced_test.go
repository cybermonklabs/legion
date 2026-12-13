package daemon

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const gonePodSweepLogMsg = "supervise: the pod this issue's claims record is not there, and no update round is open over it; nothing is decided of this issue"

func TestABootedDaemonRelaunchesAnIdleClaimAfterAnUnchargedEnd(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"displaced", "outside"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			r := newPauseDaemonRig(t, nil)
			issue := r.issue(1)
			c := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
			r.seed(r.root(issue, phase.Implementing), c)
			r.boot()

			observation := runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone, At: r.clock.Now()}
			if end == "displaced" {
				observation.Displaced = true
			} else {
				observation.EndReading = runtime.PodEndNotOurs
			}
			if err := r.machine(c.Token).Handle(r.ctx, supervise.RuntimeObservation{Observation: observation}); err != nil {
				t.Fatal(err)
			}
			if got := r.claim(c.Token); got.State == supervise.StateSuspended {
				t.Fatalf("idle claim after an uncharged end = %s by %s, want its ordinary relaunch", got.State, got.SuspendedBy)
			}
			r.awaitLaunch(c.Token, 1)
			got := r.claim(c.Token)
			if got.Session != c.Session || got.SessionFile != c.SessionFile ||
				got.Budgets.LaunchFailures != 0 || got.Budgets.Deaths != 0 {
				t.Fatalf("relaunched claim = %+v, want the same session and no failure charge", got)
			}
		})
	}
}

func TestABootedDaemonKeepsUnchargedEndRecoveryAndHeldSuspensions(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issueTask, issueCut, issueHeld := r.issue(1), r.issue(2), r.issue(3)
	cTask := r.running(issueTask, claim.RoleImplementer, supervise.StateReady)
	cTask.Pending = &supervise.Delivery{ID: "outbox:101", Task: "finish pending work", Phase: phase.Implementing, Generation: 1}
	cCut := r.running(issueCut, claim.RoleImplementer, supervise.StateWorking)
	cCut.LastTurnStart = r.clock.Now().Add(-time.Minute)
	cCut.Pending = &supervise.Delivery{ID: "outbox:102", Task: "mid-turn task", Phase: phase.Implementing,
		Generation: 1, ConfirmedAt: cCut.LastTurnStart}
	cHeld := r.running(issueHeld, claim.RoleImplementer, supervise.StateWorking)
	cHeld.LastTurnStart = r.clock.Now().Add(-time.Minute)
	r.seed(r.root(issueTask, phase.Implementing), cTask)
	r.seed(r.root(issueCut, phase.Implementing), cCut)
	r.seed(r.root(issueHeld, phase.Implementing), cHeld)
	r.boot()
	r.controllerUp()
	if err := r.machine(cHeld.Token).Handle(r.ctx, supervise.RequestSuspend{
		Claim: cHeld.Token, By: supervise.SuspendedByController, Reason: "controller holds this worker",
	}); !errors.Is(err, supervise.ErrSuspendHeld) {
		t.Fatalf("controller suspend of %s = %v, want ErrSuspendHeld", cHeld.Token, err)
	}
	ctrl := r.claim(r.controller())
	if ctrl.Locator == nil {
		t.Fatal("controller has no process after registration")
	}
	ctrlLaunches := len(r.rt.launchesOf(ctrl.Token))
	for _, c := range []supervise.Claim{cTask, cCut, ctrl} {
		r.handle(c.Token, supervise.RuntimeObservation{Observation: runtime.Observation{
			Locator: *c.Locator, Kind: runtime.Gone, At: r.clock.Now(), Displaced: true,
		}})
	}
	r.handle(cHeld.Token, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *cHeld.Locator, Kind: runtime.Gone, At: r.clock.Now(), EndReading: runtime.PodEndNotOurs,
	}})

	held := r.awaitState(cHeld.Token, supervise.StateSuspended, "held controller suspension ends")
	if held.SuspendedBy != supervise.SuspendedByController || held.Locator != nil || held.SuspensionHeld {
		t.Fatalf("held claim = %+v, want its controller suspension settled with no process", held)
	}
	if got := len(r.rt.launchesOf(cHeld.Token)); got != 0 {
		t.Fatalf("held claim launched %d times, want 0", got)
	}
	r.awaitLaunch(cTask.Token, 1)
	r.awaitLaunch(cCut.Token, 1)
	r.awaitLaunch(ctrl.Token, ctrlLaunches+1)
	for _, c := range []supervise.Claim{cTask, cCut, cHeld, ctrl} {
		got := r.claim(c.Token)
		if got.Session != c.Session || got.SessionFile != c.SessionFile ||
			got.Budgets.LaunchFailures != 0 || got.Budgets.Deaths != 0 {
			t.Fatalf("claim after its uncharged end = %+v, want its recorded session and no failure charge", got)
		}
	}
	if got := r.claim(cCut.Token); got.Pending == nil || !got.Pending.Interrupted ||
		!got.Pending.ConfirmedAt.IsZero() || got.Pending.ID == cCut.Pending.ID {
		t.Fatalf("cut-off turn pending = %+v, want the task taken back unconfirmed and interrupted", got.Pending)
	}
}

func TestABootedDaemonReplaysAnIdleOutsideEndAsAnUnchargedRelaunch(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issueNoWork, issueWork, issueDied := r.issue(1), r.issue(2), r.issue(3)
	cNoWork := r.running(issueNoWork, claim.RoleImplementer, supervise.StateIdle)
	cNoWork.DeathCharged = true
	cNoWork.EndedWork = supervise.EndedWork{At: r.clock.Now().Add(-time.Minute), Cause: "its pod was ended from outside it",
		FromOutside: true, Generation: 1, Told: true}
	cWork := r.running(issueWork, claim.RoleImplementer, supervise.StateIdle)
	cWork.DeathCharged = true
	cWork.EndedWork = cNoWork.EndedWork
	cWork.Pending = &supervise.Delivery{ID: "outbox:201", Task: "resume after restart", Phase: phase.Implementing, Generation: 1}
	cDied := r.running(issueDied, claim.RoleImplementer, supervise.StateIdle)
	cDied.DeathCharged = true
	cDied.LastDeathCause = "gone: exited with status 1"
	cDied.EndedWork = supervise.EndedWork{At: r.clock.Now().Add(-time.Minute), Cause: "the process died",
		Died: true, Generation: 1, Told: true}
	r.seed(r.root(issueNoWork, phase.Implementing), cNoWork)
	r.seed(r.root(issueWork, phase.Implementing), cWork)
	r.seed(r.root(issueDied, phase.Implementing), cDied)

	r.boot()

	testwait.Eventually(t, "the idle outside end's replay to be decided", func() bool {
		return r.claim(cNoWork.Token).Released() || r.machine(cNoWork.Token).WaitingWake() != nil || len(r.rt.launchesOf(cNoWork.Token)) != 0
	})
	if got := r.claim(cNoWork.Token); got.Released() {
		t.Fatalf("replayed idle claim = %s by %s, want its ordinary uncharged relaunch", got.State, got.SuspendedBy)
	}
	for _, c := range []supervise.Claim{cNoWork, cWork, cDied} {
		r.awaitLaunch(c.Token, 1)
		got := r.claim(c.Token)
		wantFailures := 0
		if c.Token == cDied.Token {
			wantFailures = 1
		}
		if got.Session != c.Session || got.SessionFile != c.SessionFile ||
			got.Budgets.LaunchFailures != wantFailures || got.Budgets.Deaths != 0 {
			t.Fatalf("replayed claim = %+v, want its recorded session, %d launch failures and no death with work", got, wantFailures)
		}
	}
	if got := r.claim(cWork.Token); got.Pending == nil || got.Pending.Task != cWork.Pending.Task {
		t.Fatalf("replayed work claim pending = %+v, want its retained task", got.Pending)
	}
}
