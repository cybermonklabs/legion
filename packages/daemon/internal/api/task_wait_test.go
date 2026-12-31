package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	nativeWaitIssue        = "LEGION-208"
	nativeWaitTask         = "check"
	nativeWaitAttempt      = "209db86a-35ed-4f17-a283-25dc38cccd76"
	nativeWaitOtherAttempt = "6f0e3c52-8a4b-4d0e-9b8e-2c1d7a5f4e31"
)

// taskWaitAuthority is the Dispatch side of the native wait gate. It shows the attempts the test
// sets and keeps each declaration that reaches it.
type taskWaitAuthority struct {
	*taskDeliveryAuthority
	mu       sync.Mutex
	attempts []dispatch.WorkflowAttempt
	declared []report.TaskWaitDeclaration
}

func (a *taskWaitAuthority) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return dispatch.WorkflowSnapshot{Issue: issue, Attempts: slices.Clone(a.attempts)}, nil
}

func (a *taskWaitAuthority) DeclareTaskWait(_ context.Context, _, id string, in report.TaskWaitDeclaration) (report.TaskWait, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.declared = append(a.declared, in)
	return report.TaskWait{ID: id, Task: in.Task, Attempt: in.Attempt, Launch: in.Launch, Session: in.Session,
		WaitingOn: in.WaitingOn, WakeAt: in.WakeAt, DeclaredAt: time.Now().UTC().Truncate(time.Microsecond), Current: true}, nil
}

func (a *taskWaitAuthority) EndTaskWait(context.Context, string, string, report.TaskWaitProof) (report.TaskWait, error) {
	return report.TaskWait{}, errors.New("no test in this file ends a task wait")
}

func (a *taskWaitAuthority) show(attempts ...dispatch.WorkflowAttempt) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.attempts = attempts
}

func (a *taskWaitAuthority) declarations() []report.TaskWaitDeclaration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.declared)
}

type nativeWaitWorker struct {
	h          *pauseHarness
	worker     liveClaim
	machine    *supervise.Machine
	launch     claim.TaskLaunch
	proof      report.TaskWaitProof
	generation uint64
	authority  *taskWaitAuthority
}

// newNativeWaitWorker starts a tester claim whose process holds launch 1 of one native attempt
// and has confirmed that launch's task, as TestClaimOwedFollowsNativeTaskLaunch sets it up.
func newNativeWaitWorker(t *testing.T) *nativeWaitWorker {
	t.Helper()
	ctx := t.Context()
	h := newPauseHarness(t)
	seedIssueAt(t, h.harness, nativeWaitIssue, phase.Admitted)
	worker := newLiveClaim(t, h.harness, nativeWaitIssue, claim.RoleTester)
	machine := machineOf(t, worker)
	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: worker.token}); err != nil {
		t.Fatal(err)
	}
	take, err := h.store.ReserveTaskTake(ctx, nativeWaitIssue, nativeWaitTask, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.RecordTaskTake(ctx, take, nativeWaitAttempt); err != nil {
		t.Fatal(err)
	}
	launch := claim.TaskLaunch{Issue: nativeWaitIssue, Task: nativeWaitTask, Attempt: nativeWaitAttempt, Launch: 1}
	saved, err := h.store.ReserveTaskLaunch(ctx, launch, take.TeamRun, worker.token)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.RecordTaskSession(ctx, saved, worker.session); err != nil {
		t.Fatal(err)
	}
	generation := machine.Claim().Generation
	if err := h.store.BindTaskProcess(ctx, saved, generation); err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: worker.token, ID: saved.BindingID, Task: "Inspect the test output.",
		PlanTask: nativeWaitTask, TaskLaunch: &launch, TaskLaunchProof: saved.TaskLaunchProof}); err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: worker.token, DeliveryID: saved.BindingID}); err != nil {
		t.Fatal(err)
	}
	authority := &taskWaitAuthority{taskDeliveryAuthority: &taskDeliveryAuthority{launch: launch, proof: saved.TaskLaunchProof, session: worker.session}}
	authority.show(nativeWaitAttemptOf(nativeWaitAttempt, saved.TeamRun, true, dispatch.WorkflowLaunch{Number: 1, Session: worker.session}))
	options := h.pauseOptions(h.svc)
	options.Dispatch = authority
	h.harness.serveWith(options)
	return &nativeWaitWorker{h: h, worker: worker, machine: machine, launch: launch, generation: generation, authority: authority,
		proof: report.TaskWaitProof{Task: nativeWaitTask, Attempt: nativeWaitAttempt, Launch: 1, Session: worker.session,
			TeamRun: saved.TeamRun, BindingID: saved.BindingID}}
}

func nativeWaitAttemptOf(id, team string, current bool, launches ...dispatch.WorkflowLaunch) dispatch.WorkflowAttempt {
	return dispatch.WorkflowAttempt{ID: id, TaskKey: nativeWaitTask, TeamRun: team, Current: current, Launches: launches}
}

func (w *nativeWaitWorker) declare(secret string) *httptest.ResponseRecorder {
	w.h.t.Helper()
	return w.h.request(http.MethodPost, "/legion/v1/claims/wait", WaitRequest{
		ClaimToken: w.worker.token, SessionID: w.worker.session, Secret: secret, WaitingOn: "the external check",
		WakeAt: time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	}, nil)
}

// taken declares a wait and requires that the daemon took it for this exact launch and sent
// Dispatch this launch's exact proof as the declaration numbered want.
func (w *nativeWaitWorker) taken(t *testing.T, when string, want int) {
	t.Helper()
	response := w.declare(w.worker.secret)
	if response.Code != http.StatusOK {
		t.Fatalf("a wait declared %s = %d %s, want 200", when, response.Code, response.Body)
	}
	var answer WaitResponse
	decodeInto(t, response, &answer)
	view := answer.Wait
	if view == nil || view.ID == "" || view.Kind != "task" || view.Issue != nativeWaitIssue || view.Claim != w.worker.token ||
		view.Task != nativeWaitTask || view.TaskAttempt != nativeWaitAttempt || view.TaskLaunch != w.launch.Launch {
		t.Fatalf("a wait declared %s = %+v, want a task wait of attempt %s launch %d", when, view, nativeWaitAttempt, w.launch.Launch)
	}
	declared := w.authority.declarations()
	if len(declared) != want || declared[want-1].TaskWaitProof != w.proof {
		t.Fatalf("a wait declared %s sent Dispatch %+v, want declaration %d with proof %+v", when, declared, want, w.proof)
	}
}

// refusedWait declares a wait with the claim's current secret and requires the daemon's 409
// WAIT_NOT_OPEN_PHASE with nothing sent to Dispatch.
func (w *nativeWaitWorker) refusedWait(t *testing.T, when string) {
	t.Helper()
	refused(t, w.declare(w.worker.secret), http.StatusConflict, "WAIT_NOT_OPEN_PHASE")
	if declared := w.authority.declarations(); len(declared) != 0 {
		t.Fatalf("a wait declared %s sent Dispatch %+v, want nothing", when, declared)
	}
}

func TestANativeTaskWaitIsTakenWhileItsProviderRetryIsPending(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	w := newNativeWaitWorker(t)
	w.taken(t, "with the launch's task confirmed", 1)

	if err := w.machine.Handle(ctx, supervise.StreamTurnEnd{Claim: w.worker.token}); err != nil {
		t.Fatal(err)
	}
	if err := w.machine.Handle(ctx, supervise.StreamPromptResult{Claim: w.worker.token, DeliveryID: w.proof.BindingID,
		AgentInvoked: true, Error: "overloaded_error", HTTPStatus: 529}); err != nil {
		t.Fatal(err)
	}
	pending := w.machine.Claim().Pending
	if pending == nil || pending.ID != w.proof.BindingID || !pending.ConfirmedAt.IsZero() || pending.ProviderErrorRetries != 1 ||
		pending.TaskLaunch == nil || *pending.TaskLaunch != w.launch {
		t.Fatalf("after the provider error the claim holds %+v, want launch %+v kept unconfirmed with one retry counted", pending, w.launch)
	}
	w.taken(t, "while the launch's provider retry is pending", 2)
}

func TestATaskWaitHasItsDeadlineRowWhenItsDeclarationAnswers(t *testing.T) {
	t.Parallel()
	w := newNativeWaitWorker(t)
	response := w.declare(w.worker.secret)
	if response.Code != http.StatusOK {
		t.Fatalf("declare the wait = %d %s, want 200", response.Code, response.Body)
	}
	var answer WaitResponse
	decodeInto(t, response, &answer)
	if answer.Wait == nil || answer.Wait.ID == "" {
		t.Fatalf("the declaration answered %+v, want the wait", answer)
	}
	var rows int
	var due *time.Time
	if err := w.h.store.Pool().QueryRow(t.Context(), `select count(*), max(o.next_at) from outbox o
		join processed_events e on e.source = 'task-wait-deadline' and e.event_id = o.payload->>'id'
		where o.issue = $1 and o.kind = 'wait_due' and o.payload->>'id' = $2`, nativeWaitIssue, answer.Wait.ID).Scan(&rows, &due); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || due == nil || !due.Equal(answer.Wait.WakeAt) {
		t.Fatalf("when its declaration answered, wait %s had %d deadline rows due at %v, want one at %s: "+
			"the daemon reads that row as its record that the wait stands", answer.Wait.ID, rows, due, answer.Wait.WakeAt)
	}
}

func TestANativeTaskWaitIsRefusedForAnEarlierLaunchOrGenerationOrAnotherAttempt(t *testing.T) {
	t.Parallel()
	t.Run("an earlier launch of the same attempt", func(t *testing.T) {
		t.Parallel()
		w := newNativeWaitWorker(t)
		w.authority.show(nativeWaitAttemptOf(nativeWaitAttempt, w.proof.TeamRun, true,
			dispatch.WorkflowLaunch{Number: 1, Session: w.worker.session}, dispatch.WorkflowLaunch{Number: 2, Session: w.worker.session}))
		w.refusedWait(t, "after Dispatch started launch 2")
	})
	t.Run("another attempt of the task is current", func(t *testing.T) {
		t.Parallel()
		w := newNativeWaitWorker(t)
		w.authority.show(
			nativeWaitAttemptOf(nativeWaitAttempt, w.proof.TeamRun, false, dispatch.WorkflowLaunch{Number: 1, Session: w.worker.session}),
			nativeWaitAttemptOf(nativeWaitOtherAttempt, w.proof.TeamRun, true, dispatch.WorkflowLaunch{Number: 1, Session: w.worker.session}))
		w.refusedWait(t, "while another attempt is current")
	})
	t.Run("a launch bound to an earlier process generation", func(t *testing.T) {
		t.Parallel()
		w := newNativeWaitWorker(t)
		earlier := w.worker.secret
		w.worker.secret = w.h.registered(w.h.relaunch(w.worker.token), w.worker.session).Secret
		if stored := w.h.stored(w.worker.token); stored.Generation != w.generation+1 || stored.Session != w.worker.session {
			t.Fatalf("after the relaunch the claim is at generation %d with session %q, want %d with %q",
				stored.Generation, stored.Session, w.generation+1, w.worker.session)
		}
		var bound uint64
		if err := w.h.store.Pool().QueryRow(t.Context(), `select process_generation from task_agent_launches
			where issue = $1 and attempt = $2::uuid and launch = $3`, nativeWaitIssue, nativeWaitAttempt, int64(w.launch.Launch)).Scan(&bound); err != nil || bound != w.generation {
			t.Fatalf("launch 1 is bound to process generation %d (%v), want %d", bound, err, w.generation)
		}
		response := w.declare(earlier)
		if response.Code != claim.InvalidSecret.Status {
			t.Fatalf("a wait declared with the earlier process's secret = %d %s, want %d", response.Code, response.Body, claim.InvalidSecret.Status)
		}
		w.refusedWait(t, "by the next process while launch 1 is bound to the earlier one")
	})
}
