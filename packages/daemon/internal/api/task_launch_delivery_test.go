package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

type taskDeliveryAuthority struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	launch   claim.TaskLaunch
	proof    claim.TaskLaunchProof
	session  string
	released bool
}

func (a *taskDeliveryAuthority) TaskLaunchEligible(_ context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (bool, error) {
	return !a.released && launch == a.launch && session == a.session && proof == a.proof, nil
}

func TestTaskDeliveryNeedsDurableProcessAndSessionCustody(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newPauseHarness(t)
	seedIssueAt(t, h.harness, "LEGION-208", phase.Testing)
	worker := newLiveClaim(t, h.harness, "LEGION-208", claim.RoleTester)
	m := machineOf(t, worker)
	if err := m.Handle(ctx, supervise.StreamTurnEnd{Claim: worker.token}); err != nil {
		t.Fatal(err)
	}
	take, err := h.store.ReserveTaskTake(ctx, worker.issue, "check", 1)
	if err != nil {
		t.Fatal(err)
	}
	const attempt, delivery = "209db86a-35ed-4f17-a283-25dc38cccd76", "task-check"
	if err := h.store.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatal(err)
	}
	launch := claim.TaskLaunch{Issue: worker.issue, Task: "check", Attempt: attempt, Launch: 1}
	reserved, err := h.store.ReserveTaskLaunch(ctx, launch, take.TeamRun, worker.token)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.RecordTaskSession(ctx, reserved, worker.session); err != nil {
		t.Fatal(err)
	}
	authority := &taskDeliveryAuthority{launch: launch, proof: reserved.TaskLaunchProof, session: worker.session}
	options := h.pauseOptions(h.svc)
	options.Dispatch = authority
	release := &fakeProjectRelease{}
	options.ProjectRelease = release
	h.harness.serveWith(options)
	if err := m.Handle(ctx, supervise.RequestDeliver{Claim: worker.token, ID: delivery, Task: "Inspect the test output.",
		Phase: phase.Testing, Generation: issueGeneration(t, h.harness, worker.issue), TaskLaunch: &launch, TaskLaunchProof: reserved.TaskLaunchProof}); err != nil {
		t.Fatal(err)
	}
	c := m.View().Claim
	if c.Pending == nil || c.Pending.ID != delivery {
		t.Fatalf("claim holds %+v before delivery, want the exact pending task", c.Pending)
	}
	check := claim.TaskDeliveryRequest{BootCaller: claim.BootCaller{BootToken: h.bootToken(worker.token)}, Generation: c.Generation,
		DeliveryID: delivery, TaskLaunch: launch}
	assertDelivery := func(wantPush int, wantPull string) {
		t.Helper()
		response := h.requestUnsettled(http.MethodPost, "/legion/v1/claims/task", check, nil)
		if response.Code != wantPush {
			t.Errorf("stream authority = %d %s, want %d", response.Code, response.Body, wantPush)
		}
		if got := worker.task(t); got.DeliveryID != wantPull {
			t.Errorf("pulled task = %+v, want delivery %q", got, wantPull)
		}
	}
	assertDelivery(http.StatusConflict, "")
	if err := h.store.BindTaskProcess(ctx, reserved, c.Generation); err != nil {
		t.Fatal(err)
	}
	assertDelivery(http.StatusOK, delivery)
	seedIssueAt(t, h.harness, "LEGION-210", phase.Testing)
	if _, err := h.store.Pool().Exec(ctx, `update issues set stopped_by = key where key = 'LEGION-210'`); err != nil {
		t.Fatal(err)
	}
	assertDelivery(http.StatusOK, delivery)
	if _, err := h.store.Pool().Exec(ctx, `update issues set stopped_by = key where key = $1`, worker.issue); err != nil {
		t.Fatal(err)
	}
	assertDelivery(http.StatusConflict, "")
	if _, err := h.store.Pool().Exec(ctx, `update issues set stopped_by = '' where key = $1`, worker.issue); err != nil {
		t.Fatal(err)
	}
	assertDelivery(http.StatusOK, delivery)
	authority.released = true
	assertDelivery(http.StatusConflict, "")
	authority.released = false
	if _, started, err := release.Start(ctx, time.Minute, false); err != nil || !started {
		t.Fatalf("start the project release: started %t, %v", started, err)
	}
	assertDelivery(http.StatusConflict, "")
	release.progress(func(r *ProjectReleaseResponse) {
		finished := fakeReleaseStarted.Add(time.Minute)
		r.FinishedAt = &finished
	})
	assertDelivery(http.StatusOK, delivery)
	if _, err := h.svc.Pause(ctx, store.PauseActor{Kind: store.PauseByOperator}, "hold a queued task before it reaches the worker"); err != nil {
		t.Fatal(err)
	}
	assertDelivery(http.StatusConflict, "")
}
