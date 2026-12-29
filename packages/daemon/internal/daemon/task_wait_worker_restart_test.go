package daemon

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAWorkerDownAtItsWaitsTimeIsWokenInItsSessionWithItsNextCheck(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	w := newAcceptedTaskWaits(t, "ci")
	worker := w.workers["ci"]
	old, found, err := w.mounted.store.ReadClaim(ctx, worker.launch.Claim)
	if err != nil || !found || old.Locator == nil || old.Session != worker.launch.Session || old.SessionFile == "" || !w.mounted.connected(old.Token) {
		t.Fatalf("the original assignment has no live process and saved session: %+v, found=%t, error=%v", old, found, err)
	}
	original := lastLaunch(t, w.runtime, old.Token)
	deadline := time.Now().UTC().Add(10 * time.Second).Truncate(time.Microsecond)
	due := w.declare("ci", "continuous integration at the reported head", deadline)
	w.watchSession.Store(&old.Session)
	live, err := w.runtime.Probe(ctx, *old.Locator)
	if err != nil || live.Kind != runtime.Alive {
		t.Fatalf("the runtime did not see the original process alive: %+v, %v", live, err)
	}
	if err := w.runtime.Stop(ctx, *old.Locator); err != nil {
		t.Fatal(err)
	}
	dead, err := w.runtime.Probe(ctx, *old.Locator)
	if err != nil || dead.Kind != runtime.Gone || !dead.At.Before(deadline) {
		t.Fatalf("the original process did not end before the deadline %s: %+v, %v", deadline, dead, err)
	}
	if err := worker.shim.conn.Close(); err != nil {
		t.Fatal(err)
	}
	w.runtime.Emit(dead)
	testwait.Eventually(t, "the daemon to record the original process end before the wake", func() bool {
		c, found, err := w.mounted.store.ReadClaim(ctx, old.Token)
		if err != nil {
			t.Fatal(err)
		}
		ended, launchFound, err := w.mounted.store.LatestTaskLaunch(ctx, w.issue, worker.launch.Task, worker.launch.Attempt)
		if err != nil {
			t.Fatal(err)
		}
		return found && c.State == supervise.StateQueued && c.Generation == old.Generation && c.Session == old.Session &&
			!c.ProcessEndedAt().IsZero() && !w.mounted.connected(old.Token) &&
			launchFound && ended.BindingID == worker.launch.BindingID && ended.Launch == worker.launch.Launch &&
			ended.ExecutionEndedAt != nil && ended.ExecutionEndedAt.Equal(dead.At.UTC().Truncate(time.Microsecond))
	})
	t.Logf("process %s ended at %s before wait %s's deadline %s, with session %s retained",
		old.Locator.Incarnation, dead.At, due.ID, deadline, old.Session)
	w.standing(due)
	w.noDelivery()
	w.held.release(w.issue)

	defer func() {
		if !t.Failed() {
			return
		}
		var timer string
		timerErr := w.pool.QueryRow(ctx, `select json_build_object('id', id, 'next_at', next_at, 'last_error', last_error)::text
			from outbox where issue = $1 and kind = 'wait_due' and payload->>'id' = $2`, w.issue, due.ID).Scan(&timer)
		saved, savedFound, savedErr := w.mounted.store.LatestTaskLaunch(ctx, w.issue, worker.launch.Task, worker.launch.Attempt)
		current, claimFound, claimErr := w.mounted.store.ReadClaim(ctx, old.Token)
		_, turning := current.OpenTurn()
		eligible, eligibleErr := w.client.TaskLaunchEligible(ctx, saved.TaskLaunch, due.Session, saved.TaskLaunchProof)
		view, viewErr := w.client.WorkflowSnapshot(ctx, w.issue)
		attempt, attemptFound := taskAttemptOf(view, due.Attempt)
		t.Logf("due wait %s: outbox=%s outbox_read=%v wait_current=%t", due.ID, timer, timerErr, w.read(due.ID).Current)
		t.Logf("local launch found=%t read=%v number=%d ended=%v process_ended=%v; claim found=%t read=%v state=%s generation=%d keeps_task=%t open_turn=%t can_resume=%t",
			savedFound, savedErr, saved.Launch, saved.EndedAt, saved.ExecutionEndedAt,
			claimFound, claimErr, current.State, current.Generation, current.EndKeptTask, turning, taskWaitCanResume(current, saved, due.ID))
		t.Logf("exact launch eligibility=%t read=%v; workflow read=%v attempt_found=%t launch_count=%d", eligible, eligibleErr, viewErr, attemptFound, len(attempt.Launches))
		for _, remote := range attempt.Launches {
			t.Logf("public launch %d same_session=%t retired=%t binding_visible=%t binding_matches=%t placement=%t route=%q",
				remote.Number, remote.Session == due.Session, remote.Retired, remote.BindingID != "",
				remote.BindingID == saved.BindingID, remote.Placement != nil, remote.ReportWriteRoute)
		}
	}()

	var resumed fake.Call
	testwait.WithinPolling(t, max(0, time.Until(deadline))+taskCutoverObservation, testwait.Poll,
		"the due wait to relaunch the exact stopped process's session", func() bool {
			for _, call := range w.runtime.Calls() {
				if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == old.Token && call.Spec.Generation > old.Generation {
					resumed = call
					return true
				}
			}
			return false
		})
	if resumed.Method != "Resume" || resumed.Spec.BootToken == "" || resumed.Spec.BootToken == original.BootToken ||
		(resumed.Spec.ResumeSessionID != old.Session && resumed.Spec.ResumeSessionFile != old.SessionFile) {
		t.Fatalf("the due wait launched via %s at generation %d with session %q, file %q, want a new process resuming session %s from %s",
			resumed.Method, resumed.Spec.Generation, resumed.Spec.ResumeSessionID, resumed.Spec.ResumeSessionFile, old.Session, old.SessionFile)
	}
	sh := dialShim(t, w.mounted.address, resumed.Spec.BootToken)
	session, secret := registerLaunch(t, w.d, resumed.Spec)
	if session != due.Session {
		t.Fatalf("wait %s's replacement registered %q, want its original session %q", due.ID, session, due.Session)
	}
	w.readyWorker(old.Token, session, secret, resumed.Spec.Generation)
	current, found, err := w.mounted.store.ReadClaim(ctx, old.Token)
	if err != nil || !found || current.Locator == nil || current.Locator.Incarnation == old.Locator.Incarnation ||
		current.Generation != resumed.Spec.Generation || current.Session != old.Session {
		t.Fatalf("the replacement did not keep session %s on a different process: %+v, found=%t, error=%v", old.Session, current, found, err)
	}
	w.watchReady.Store(true)

	got := testwait.ReceiveWithin(t, taskCutoverObservation, "the first input of the resumed session",
		"the original session registered on the replacement process", w.sent)
	want := fmt.Sprintf("The time of your wait %s came.\nYou waited on this: %s\nContinue the work as it stands. If you must wait more, declare a new wait.", due.ID, due.WaitingOn)
	if got.request.TargetSession != due.Session || got.request.Message != want || got.at.Before(deadline) ||
		got.request.IdempotencyKey == "" || got.request.Handoff == nil || *got.request.Handoff {
		t.Fatalf("first input of the resumed process = %+v at %s, want the exact prompt for wait %s addressed to %s at or after %s", got.request, got.at, due.ID, due.Session, deadline)
	}
	requireNoAdditionalWorkerPrompt(t, sh, "the deadline must be the resumed session's first input")
	w.ended(due)
	w.timerFinished(due)
	w.noDelivery()
	if calls := launchesOf(w.runtime, old.Token); len(calls) != 2 {
		t.Fatalf("the original and resumed processes have %d launches, want two", len(calls))
	}
}
