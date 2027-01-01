package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

type retryWaitAuthority struct {
	*taskWaitAuthority
	st      *store.Store
	wait    report.TaskWait
	ended   []retryWaitEnd
	refuses error
}

type retryWaitEnd struct {
	id          string
	end         report.TaskWaitEnd
	launchEnded bool
}

func (a *retryWaitAuthority) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := a.taskWaitAuthority.WorkflowSnapshot(ctx, issue)
	a.mu.Lock()
	defer a.mu.Unlock()
	wait := a.wait
	snapshot.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: wait.ID, TaskWait: &wait}}}
	return snapshot, err
}

func (a *retryWaitAuthority) EndTaskWait(ctx context.Context, issue, id string, end report.TaskWaitEnd) (report.TaskWait, error) {
	launches, err := a.st.TaskLaunches(ctx, issue, end.Task)
	if err != nil {
		return report.TaskWait{}, err
	}
	ended := slices.ContainsFunc(launches, func(l store.SavedTaskLaunch) bool { return l.Launch == end.Launch && l.EndedAt != nil })
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.refuses != nil {
		return report.TaskWait{}, a.refuses
	}
	a.ended = append(a.ended, retryWaitEnd{id: id, end: end, launchEnded: ended})
	a.wait.Current = false
	now := time.Now()
	a.wait.EndedAt = &now
	return a.wait, nil
}

func (a *retryWaitAuthority) ends() []retryWaitEnd {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.ended)
}

func TestARetryOfAStoppedTaskWorkerEndsTheWaitItsLaunchDeclaredBeforeItEndsTheLaunch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHarness(t)
	const issue, task, attempt, waitID = "LEGION-212", "check", "4f1d3c0e-6a2b-4c8e-9f7d-1b2a3c4d5e6f", "a-declared-wait"
	seedIssueAt(t, h, issue, phase.Admitted)
	worker := newLiveClaim(t, h, issue, claim.RoleTester)
	if err := machineOf(t, worker).Handle(ctx, supervise.StreamTurnEnd{Claim: worker.token}); err != nil {
		t.Fatal(err)
	}
	take, err := h.store.ReserveTaskTake(ctx, issue, task, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatal(err)
	}
	launch := claim.TaskLaunch{Issue: issue, Task: task, Attempt: attempt, Launch: 1}
	saved, err := h.store.ReserveTaskLaunch(ctx, launch, take.TeamRun, worker.token)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.RecordTaskSession(ctx, saved, worker.session); err != nil {
		t.Fatal(err)
	}
	if err := h.store.BindTaskProcess(ctx, saved, machineOf(t, worker).Claim().Generation); err != nil {
		t.Fatal(err)
	}
	if err := machineOf(t, worker).Handle(ctx, supervise.RequestDeliver{Claim: worker.token, ID: saved.BindingID, Task: "Inspect the test output.",
		PlanTask: task, TaskLaunch: &launch, TaskLaunchProof: saved.TaskLaunchProof}); err != nil {
		t.Fatal(err)
	}
	if err := machineOf(t, worker).Handle(ctx, supervise.StreamTurnStart{Claim: worker.token, DeliveryID: saved.BindingID}); err != nil {
		t.Fatal(err)
	}
	claims := "/legion/v1/operator/claims/" + string(worker.token)
	if recorder := h.operator(http.MethodPost, claims+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("the operator's stop of %s = %d; body %s", worker.token, recorder.Code, recorder.Body)
	}
	if stopped := machineOf(t, worker).Claim(); !stopped.StopHolds() || stopped.Pending == nil || stopped.Pending.TaskLaunch == nil {
		t.Fatalf("the premise does not stand: after the stop %s stands %s with the delivery %+v; want it stopped, holding launch 1",
			worker.token, stopped.State, stopped.Pending)
	}
	authority := &retryWaitAuthority{st: h.store,
		taskWaitAuthority: &taskWaitAuthority{taskDeliveryAuthority: &taskDeliveryAuthority{launch: launch, proof: saved.TaskLaunchProof, session: worker.session}},
		wait: report.TaskWait{ID: waitID, Task: task, Attempt: attempt, Launch: 1, Session: worker.session, WaitingOn: "the external check",
			WakeAt: time.Now().Add(time.Hour), Current: true}}
	var woken []string
	h.serveWith(Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime,
		Trees: h.store, Decisions: NewRouteDecisions(), Dispatch: authority,
		WakeTaskIssue: func(_ context.Context, woke string) error {
			woken = append(woken, woke)
			return nil
		},
		TaskRetryIssues:      h.store.TaskRetryIssues,
		EndStoppedTaskLaunch: h.store.EndStoppedTaskLaunch,
	})
	authority.mu.Lock()
	authority.refuses = errors.New("dispatch: the end of the wait timed out")
	authority.mu.Unlock()
	refused := h.operator(http.MethodPost, claims+"/retry", nil)
	launches, err := h.store.TaskLaunches(ctx, issue, task)
	if err != nil {
		t.Fatal(err)
	}
	standing := slices.ContainsFunc(launches, func(l store.SavedTaskLaunch) bool { return l.Launch == 1 && l.EndedAt == nil })
	if after := machineOf(t, worker).Claim(); refused.Code != http.StatusServiceUnavailable || !after.StopHolds() || !standing ||
		after.Session != worker.session || len(woken) != 0 {
		t.Fatalf("the retry of %s while Dispatch does not end the wait %s = %d %s; after it %s stands %s, holding its stop: %t, in the session %q, "+
			"launch 1 stands: %t, and the tasks of %v were read again; want 503, the stop held, launch 1 standing, the session %q and nothing read again",
			worker.token, waitID, refused.Code, refused.Body, worker.token, after.State, after.StopHolds(), after.Session, standing, woken, worker.session)
	}
	authority.mu.Lock()
	authority.refuses = nil
	authority.mu.Unlock()
	recorder := h.operator(http.MethodPost, claims+"/retry", nil)
	proof := saved.TaskWaitProof()
	proof.Session = worker.session
	want := []retryWaitEnd{{id: waitID, end: report.TaskWaitEnd{TaskWaitProof: proof}}}
	if got := authority.ends(); recorder.Code != http.StatusAccepted || !slices.Equal(got, want) || !slices.Equal(woken, []string{issue}) {
		t.Fatalf("the retry of %s, whose launch 1 declared the wait %s, = %d %s; it ended the waits %+v and read the tasks of %v again; "+
			"want 202, the wait ended under launch 1's proof and with no reason while that launch still stood, and %s read again",
			worker.token, waitID, recorder.Code, recorder.Body, got, woken, issue)
	}
}
