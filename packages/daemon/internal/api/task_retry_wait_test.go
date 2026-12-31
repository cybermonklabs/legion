package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type retryWaitAuthority struct {
	*taskWaitAuthority
	st    *store.Store
	wait  report.TaskWait
	ended []retryWaitEnd
}

type retryWaitEnd struct {
	id          string
	proof       report.TaskWaitProof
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

func (a *retryWaitAuthority) EndTaskWait(ctx context.Context, issue, id string, proof report.TaskWaitProof) (report.TaskWait, error) {
	launches, err := a.st.TaskLaunches(ctx, issue, proof.Task)
	if err != nil {
		return report.TaskWait{}, err
	}
	ended := slices.ContainsFunc(launches, func(l store.SavedTaskLaunch) bool { return l.Launch == proof.Launch && l.EndedAt != nil })
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ended = append(a.ended, retryWaitEnd{id: id, proof: proof, launchEnded: ended})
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
	deadline, err := record.NewOutboxRow(issue, record.WaitDue{ID: waitID}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if _, err := records.MarkProcessed(ctx, tx, "task-wait-deadline", waitID); err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, deadline)
	}); err != nil {
		t.Fatalf("record the deadline of the wait %s: %v", waitID, err)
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
	recorder := h.operator(http.MethodPost, claims+"/retry", nil)
	proof := saved.TaskWaitProof()
	proof.Session = worker.session
	want := []retryWaitEnd{{id: waitID, proof: proof}}
	if got := authority.ends(); recorder.Code != http.StatusAccepted || !slices.Equal(got, want) || !slices.Equal(woken, []string{issue}) {
		t.Fatalf("the retry of %s, whose launch 1 declared the wait %s, = %d %s; it ended the waits %+v and read the tasks of %v again; "+
			"want 202, the wait ended under launch 1's proof while that launch still stood, and %s read again",
			worker.token, waitID, recorder.Code, recorder.Body, got, woken, issue)
	}
}

type declaredRetryAuthority struct {
	*retryWaitAuthority
}

func (a *declaredRetryAuthority) DeclareTaskWait(ctx context.Context, issue, id string, in report.TaskWaitDeclaration) (report.TaskWait, error) {
	declared, err := a.taskWaitAuthority.DeclareTaskWait(ctx, issue, id, in)
	if err == nil {
		a.mu.Lock()
		a.wait = declared
		a.mu.Unlock()
	}
	return declared, err
}

func (a *declaredRetryAuthority) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	a.mu.Lock()
	declared := a.wait.ID != ""
	a.mu.Unlock()
	if !declared {
		return a.taskWaitAuthority.WorkflowSnapshot(ctx, issue)
	}
	return a.retryWaitAuthority.WorkflowSnapshot(ctx, issue)
}

func TestARetryRightAfterADeclaredTaskWaitEndsThatWaitAndGivesTheTaskBack(t *testing.T) {
	t.Parallel()
	w := newNativeWaitWorker(t)
	authority := &declaredRetryAuthority{retryWaitAuthority: &retryWaitAuthority{taskWaitAuthority: w.authority, st: w.h.store}}
	var mu sync.Mutex
	var woken []string
	options := w.h.pauseOptions(w.h.svc)
	options.Dispatch = authority
	options.WakeTaskIssue = func(_ context.Context, issue string) error {
		mu.Lock()
		defer mu.Unlock()
		woken = append(woken, issue)
		return nil
	}
	options.TaskRetryIssues, options.EndStoppedTaskLaunch = w.h.store.TaskRetryIssues, w.h.store.EndStoppedTaskLaunch
	w.h.serveWith(options)

	response := w.declare(w.worker.secret)
	if response.Code != http.StatusOK {
		t.Fatalf("declare the wait = %d %s, want 200", response.Code, response.Body)
	}
	var answer WaitResponse
	decodeInto(t, response, &answer)
	if answer.Wait == nil || answer.Wait.ID == "" {
		t.Fatalf("the declaration answered %+v, want the wait", answer)
	}
	claims := "/legion/v1/operator/claims/" + string(w.worker.token)
	if recorder := w.h.operator(http.MethodPost, claims+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("the operator's stop of %s = %d; body %s", w.worker.token, recorder.Code, recorder.Body)
	}
	recorder := w.h.operator(http.MethodPost, claims+"/retry", nil)
	want := []retryWaitEnd{{id: answer.Wait.ID, proof: w.proof}}
	mu.Lock()
	read := slices.Clone(woken)
	mu.Unlock()
	if got := authority.ends(); recorder.Code != http.StatusAccepted || !slices.Equal(got, want) || !slices.Equal(read, []string{nativeWaitIssue}) {
		t.Fatalf("the retry of %s right after its launch 1 declared the wait %s = %d %s; it ended the waits %+v and read the tasks of %v again; "+
			"want 202, the wait ended under launch 1's proof while that launch still stood, and %s read again: with the wait standing, "+
			"the reconcile gives the task no next launch until the deadline", w.worker.token, answer.Wait.ID, recorder.Code, recorder.Body,
			got, read, nativeWaitIssue)
	}
}
