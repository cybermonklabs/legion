package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestARetryOfAStoppedTaskWorkerWhileTheDaemonStopsIsRefusedAndChangesNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHarness(t)
	const issue, task, attempt = "LEGION-208", "check", "209db86a-35ed-4f17-a283-25dc38cccd76"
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
	stopped := machineOf(t, worker).Claim()
	if !supervise.RunsNothingState(stopped.State) || !stopped.StopHolds() || stopped.Pending == nil || stopped.Pending.TaskLaunch == nil ||
		*stopped.Pending.TaskLaunch != launch {
		t.Fatalf("the premise does not stand: after the stop %s stands %s with the stop mark %d at last start row %d and the delivery %+v; "+
			"want it stopped, holding launch %d", worker.token, stopped.State, stopped.StoppedStartRow, stopped.LastStartRow, stopped.Pending, launch.Launch)
	}
	stopping, beginStop := context.WithCancel(context.Background())
	beginStop()
	retries := &stoppingTaskRetries{}
	h.serveWith(Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime,
		Trees: h.store, Stopping: stopping, Decisions: NewRouteDecisions(),
		TaskRetries: retries,
	})
	recorder := h.operator(http.MethodPost, claims+"/retry", nil)
	after := machineOf(t, worker).Claim()
	launches, err := h.store.TaskLaunches(ctx, issue, task)
	if err != nil {
		t.Fatal(err)
	}
	var ended []uint64
	for _, l := range launches {
		if l.EndedAt != nil {
			ended = append(ended, l.Launch)
		}
	}
	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), "the daemon is stopping") {
		t.Fatalf("the retry of %s once the daemon's stop began = %d %s; the launches %v ended, the task retry ran for %v, and it stands %s "+
			"with the stop mark %d at last start row %d; want 503 saying the daemon is stopping", worker.token, recorder.Code, recorder.Body,
			ended, retries.retried, after.State, after.StoppedStartRow, after.LastStartRow)
	}
	if len(ended) != 0 || len(retries.retried) != 0 || after.State != stopped.State || after.StoppedStartRow != stopped.StoppedStartRow ||
		after.LastStartRow != stopped.LastStartRow || after.Pending == nil || after.Pending.ID != stopped.Pending.ID {
		t.Fatalf("the retry of %s refused once the daemon's stop began changed it: the launches %v ended, the task retry ran for %v, and it "+
			"stands %s with the stop mark %d at last start row %d and the delivery %+v; want it as the stop left it: %s with the stop mark %d at "+
			"last start row %d and the delivery %s", worker.token, ended, retries.retried, after.State, after.StoppedStartRow, after.LastStartRow,
			after.Pending, stopped.State, stopped.StoppedStartRow, stopped.LastStartRow, stopped.Pending.ID)
	}
}

type stoppingTaskRetries struct {
	retried []claim.Token
}

func (f *stoppingTaskRetries) HeldTask(_ context.Context, c supervise.Claim) (HeldTask, error) {
	if c.Pending == nil || c.Pending.TaskLaunch == nil {
		return HeldTask{}, nil
	}
	launch := *c.Pending.TaskLaunch
	return HeldTask{Launch: &launch, Issues: []string{launch.Issue}}, nil
}

func (f *stoppingTaskRetries) Retry(_ context.Context, _ *supervise.Machine, c supervise.Claim, _ HeldTask, _ bool, _ supervise.Asker) error {
	f.retried = append(f.retried, c.Token)
	return nil
}
