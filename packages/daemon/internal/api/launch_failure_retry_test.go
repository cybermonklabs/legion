package api

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestAPersonsRetryOfAPhaseWorkerHeldForItsFailedLaunchesLaunchesItAtOnce(t *testing.T) {
	t.Parallel()
	retry := func(t *testing.T, h *harness, token claim.Token) {
		t.Helper()
		if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil); recorder.Code != http.StatusAccepted {
			t.Fatalf("the operator's retry = %d, want 202; body %s", recorder.Code, recorder.Body)
		}
	}
	workflowRetry := func(t *testing.T, h *harness, token claim.Token) {
		t.Helper()
		m, ok := h.supervisor.Machine(token)
		if !ok {
			t.Fatalf("no machine holds %s", token)
		}
		if err := m.Handle(h.ctx, supervise.RequestRetry{Claim: token}); err != nil {
			t.Fatalf("the workflow's retry of %s: %v", token, err)
		}
	}
	storedRow := func(t *testing.T, h *harness, token claim.Token) (state string, exhausted bool) {
		t.Helper()
		if err := h.store.Pool().QueryRow(h.ctx, `select state, exhausted_at is not null from claims where token = $1`, string(token)).
			Scan(&state, &exhausted); err != nil {
			t.Fatalf("read the row of %s: %v", token, err)
		}
		return state, exhausted
	}
	exhaustedWithinTheHour := func(t *testing.T) (*harness, *phaseRestarter, claim.Token) {
		t.Helper()
		facts := &phaseRestarter{}
		h, token := exhaustedPhaseWorker(t, facts, claim.RoleImplementer)
		workingIssue(t, h, phase.Implementing)
		if exhausted := h.stored(token); exhausted.State != supervise.StateExhausted || len(exhausted.LaunchFailureTimes) != 3 {
			t.Fatalf("the worker is %s counting the failed launches %v, want exhausted at the harness's limit of three", exhausted.State, exhausted.LaunchFailureTimes)
		}
		if state, exhausted := storedRow(t, h, token); state != string(supervise.StateFailed) || !exhausted {
			t.Fatalf("the exhausted worker's row is %q with exhausted_at set %v, want failed, the state a daemon of the previous release reads, with exhausted_at set",
				state, exhausted)
		}
		return h, facts, token
	}
	wantLaunchedAtOnce := func(t *testing.T, h *harness, token claim.Token, spawns int) {
		t.Helper()
		startEnded(h, token)
		if got := len(h.runtime.CallsOf("Spawn")); got != spawns+1 {
			t.Fatalf("the worker was spawned %d times, want one more than the %d before the retry: a person's retry resets the hour", got, spawns)
		}
		after := h.stored(token)
		if after.State != supervise.StateLaunching || after.Locator == nil || len(after.LaunchFailureTimes) != 0 {
			t.Fatalf("the retried worker is %s over %+v counting the failed launches %v, want it launching a process with none counted",
				after.State, after.Locator, after.LaunchFailureTimes)
		}
		if state, exhausted := storedRow(t, h, token); state != string(supervise.StateLaunching) || exhausted {
			t.Fatalf("the retried worker's row is %q with exhausted_at set %v, want launching with exhausted_at cleared", state, exhausted)
		}
		m, _ := h.supervisor.Machine(token)
		if wake := m.View().WakeWaiting; wake != nil && wake.Kind == supervise.WakeLaunchHeld {
			t.Fatalf("the retried worker's view names the wake %+v, want no launch held", wake)
		}
	}

	t.Run("an exhausted worker's restarted phase launches it", func(t *testing.T) {
		h, facts, token := exhaustedWithinTheHour(t)
		spawns := len(h.runtime.CallsOf("Spawn"))

		retry(t, h, token)
		applied := facts.recorded()
		if len(applied) != 1 {
			t.Fatalf("the retry applied %d facts, want the phase's restart alone: %#v", len(applied), applied)
		}
		if fact, ok := applied[0].(intake.RestartPhase); !ok || fact.Issue != "LEGION-209" || fact.Role != claim.RoleImplementer {
			t.Fatalf("the retry applied %#v, want RestartPhase{LEGION-209, implementer}", applied[0])
		}
		if after := h.stored(token); after.State != supervise.StateExhausted || len(after.LaunchFailureTimes) != 0 {
			t.Fatalf("after the retry the worker is %s counting the failed launches %v, want it exhausted until the phase's start runs, counting none",
				after.State, after.LaunchFailureTimes)
		}

		workflowRetry(t, h, token)
		wantLaunchedAtOnce(t, h, token, spawns)
	})

	t.Run("a later failure a daemon of the previous release writes over the mark reads failed", func(t *testing.T) {
		h, _, token := exhaustedWithinTheHour(t)
		if _, err := h.store.Pool().Exec(h.ctx, `update claims set failed_at = failed_at + interval '1 minute', failure_cause = 'provider_error'
			where token = $1`, string(token)); err != nil {
			t.Fatal(err)
		}
		if read := h.stored(token); read.State != supervise.StateFailed {
			t.Fatalf("a failure written after the exhausted one, with exhausted_at left as it was, reads %s, want failed", read.State)
		}
	})

	t.Run("a worker the workflow's retry holds out of the pacing launches", func(t *testing.T) {
		h, facts, token := exhaustedWithinTheHour(t)
		spawns := len(h.runtime.CallsOf("Spawn"))
		workflowRetry(t, h, token)
		m, _ := h.supervisor.Machine(token)
		if held := h.stored(token); held.State != supervise.StateLaunching || held.Locator != nil {
			t.Fatalf("the workflow's retry left the worker %s over %+v, want it launching with no process: its hour of failed launches holds it", held.State, held.Locator)
		}
		if wake := m.View().WakeWaiting; wake == nil || wake.Kind != supervise.WakeLaunchHeld {
			t.Fatalf("the held worker's view names the wake %+v, want a %s wake", wake, supervise.WakeLaunchHeld)
		}
		if got := len(h.runtime.CallsOf("Spawn")); got != spawns {
			t.Fatalf("the workflow's retry spawned the held worker: %d spawns, want %d", got, spawns)
		}

		retry(t, h, token)
		if applied := facts.recorded(); len(applied) != 0 {
			t.Fatalf("the retry of a launching worker applied %#v, want nothing: its machine retries it", applied)
		}
		wantLaunchedAtOnce(t, h, token, spawns)
	})

	t.Run("a worker the workflow's retry holds, retried in a fresh session, launches in a new session", func(t *testing.T) {
		h, facts, token := exhaustedWithinTheHour(t)
		spawns := len(h.runtime.CallsOf("Spawn"))
		workflowRetry(t, h, token)
		resumes := len(h.runtime.CallsOf("Resume"))
		held := h.stored(token)

		if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", RetryRequest{FreshSession: true}); recorder.Code != http.StatusAccepted {
			t.Fatalf("the operator's fresh-session retry = %d, want 202; body %s", recorder.Code, recorder.Body)
		}
		if applied := facts.recorded(); len(applied) != 0 {
			t.Fatalf("the fresh-session retry of a launching worker applied %#v, want nothing: its machine retries it", applied)
		}
		wantLaunchedAtOnce(t, h, token, spawns)
		if got := len(h.runtime.CallsOf("Resume")); got != resumes {
			t.Fatalf("the fresh-session retry resumed the worker: %d resumes, want %d", got, resumes)
		}
		if after := h.stored(token); held.Session != "" && (after.Session == held.Session || after.Abandoned.Session != held.Session) {
			t.Fatalf("after the fresh-session retry the worker records session %q and abandoned %q, want %q left behind", after.Session, after.Abandoned.Session, held.Session)
		}
	})
}
