package api

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type taskOwedAuthority struct {
	*taskDeliveryAuthority
	waits []dispatch.WorkflowWait
}

func (a *taskOwedAuthority) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	return dispatch.WorkflowSnapshot{Issue: issue, People: &dispatch.WorkflowPeople{Waits: a.waits}}, nil
}

func TestClaimOwedFollowsNativeTaskLaunch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newPauseHarness(t, pauseCapable())
	const issue, task, attempt = "LEGION-208", "check", "209db86a-35ed-4f17-a283-25dc38cccd76"
	seedIssueAt(t, h.harness, issue, phase.Admitted)
	worker := newLiveClaim(t, h.harness, issue, claim.RoleTester)
	machine := machineOf(t, worker)
	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: worker.token}); err != nil {
		t.Fatal(err)
	}
	worker.owesNothing(t)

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
	generation := machine.Claim().Generation
	if err := h.store.BindTaskProcess(ctx, saved, generation); err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: worker.token, ID: saved.BindingID, Task: "Inspect the test output.",
		PlanTask: task, TaskLaunch: &launch, TaskLaunchProof: saved.TaskLaunchProof}); err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: worker.token, DeliveryID: saved.BindingID}); err != nil {
		t.Fatal(err)
	}
	if held, err := store.TaskDeliveryHeld(ctx, h.store.Pool(), launch, saved.TaskLaunchProof, worker.token, generation, worker.session); err != nil || !held {
		t.Fatalf("native launch custody = %t, error %v", held, err)
	}
	authority := &taskOwedAuthority{taskDeliveryAuthority: &taskDeliveryAuthority{launch: launch, proof: saved.TaskLaunchProof, session: worker.session}}
	options := h.pauseOptions(h.svc)
	options.Dispatch = authority
	h.harness.serveWith(options)
	wrong := OwedRequest{ClaimToken: worker.token, SessionID: "a-different-session", Secret: worker.secret}
	wantRefusal(t, askOwed(h.harness, wrong), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	resolver := &server{pool: h.store.Pool(), dispatch: authority}
	read := func() owedDecision {
		t.Helper()
		resolved, matched, err := resolver.nativeTaskOwed(ctx, machine.Claim())
		if err != nil || !matched || !resolved.answer.Owes || resolved.identity == (owedIdentity{}) {
			t.Fatalf("native owed identity = %+v, matched %t, error %v", resolved, matched, err)
		}
		if answer := worker.owed(t); !answer.Owes || answer.Work != resolved.answer.Work {
			t.Fatalf("authenticated claim holds native launch %+v but /claims/owed returned %+v", launch, answer)
		}
		return resolved
	}
	first := read()
	if repeated := read(); repeated.identity != first.identity {
		t.Fatalf("same launch changed identity from %+v to %+v", first.identity, repeated.identity)
	}
	wakeAt := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	standing := report.TaskWait{ID: "waiting-for-check", Task: task, Attempt: attempt, Launch: launch.Launch,
		Session: worker.session, Current: true, WaitingOn: "the external check", WakeAt: wakeAt}
	other := standing
	other.ID, other.Session = "other-session-wait", "different-session"
	authority.waits = []dispatch.WorkflowWait{{TaskWait: &other}, {TaskWait: &standing}}
	if answer := worker.owed(t); answer.Wait == nil || answer.Wait.ID != standing.ID || !answer.Wait.WakeAt.Equal(wakeAt) {
		t.Fatalf("owed did not name the exact current launch wait: %+v", answer.Wait)
	}
	if waiting := read(); waiting.identity != first.identity {
		t.Fatalf("declaring a wait changed the same launch identity from %+v to %+v", first.identity, waiting.identity)
	}
	authority.released = true
	worker.owesNothing(t)
	if resolved, matched, err := resolver.nativeTaskOwed(ctx, machine.Claim()); err != nil || !matched || resolved.identity != (owedIdentity{}) {
		t.Fatalf("ended Dispatch launch still had owed identity %+v, matched %t, error %v", resolved.identity, matched, err)
	}

	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: worker.token}); err != nil {
		t.Fatal(err)
	}
	if err := machine.DropTaskDelivery(ctx, launch); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.Pool().Exec(ctx, `update task_agent_launches set ended_at = now() where binding_id = $1`, saved.BindingID); err != nil {
		t.Fatal(err)
	}
	launch.Launch++
	replacement, err := h.store.ReserveTaskLaunch(ctx, launch, take.TeamRun, worker.token)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.RecordTaskSession(ctx, replacement, worker.session); err != nil {
		t.Fatal(err)
	}
	if err := h.store.BindTaskProcess(ctx, replacement, generation); err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: worker.token, ID: replacement.BindingID, Task: "Inspect the test output.",
		PlanTask: task, TaskLaunch: &launch, TaskLaunchProof: replacement.TaskLaunchProof}); err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: worker.token, DeliveryID: replacement.BindingID}); err != nil {
		t.Fatal(err)
	}
	authority.launch, authority.proof, authority.released = launch, replacement.TaskLaunchProof, false
	second := read()
	if second.answer.Work != first.answer.Work || second.identity == first.identity || second.identity.launch != 2 {
		t.Fatalf("replacement launch of the same work = %+v, first %+v", second, first)
	}
	if second.answer.Wait != nil || worker.owed(t).Wait != nil {
		t.Fatal("the replacement launch read the previous launch's standing wait")
	}
	t.Logf("the same work label kept its identity across reads and changed identity on launch %d", launch.Launch)
}

func TestClaimOwedReadsAnImportedLaunchWithoutPendingDelivery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newPauseHarness(t, pauseCapable())
	const issue, importID = "LEGION-209", "9d774929-dd26-4dee-b6ea-32ea949b3da7"
	seedIssueAt(t, h.harness, issue, phase.Admitted)
	worker := newLiveClaim(t, h.harness, issue, claim.RoleTester)
	current := worker.claimNow(t)
	if current.Pending != nil && current.Pending.TaskLaunch != nil {
		t.Fatal("the retained worker unexpectedly has a native pending delivery")
	}
	if _, err := h.store.Pool().Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		values ($1, 'LEGION', $2, 1, '[]', '{}')`, issue, importID); err != nil {
		t.Fatal(err)
	}
	team, err := store.ReserveImportedTaskTeam(ctx, h.store.Pool(), issue)
	if err != nil {
		t.Fatal(err)
	}
	launch := claim.TaskLaunch{Issue: issue, Task: "converted-test", Attempt: "30c9fa7b-d4c0-4d4c-bc14-74650fd39aec", Launch: 4}
	proof := claim.TaskLaunchProof{TeamRun: team, BindingID: "295aa217-de4a-4dcc-b399-bbfec8774b3b"}
	if err := store.CompleteTaskWorkflowImport(ctx, h.store.Pool(), issue, importID, []byte(`{}`), []store.ImportedTaskProcess{{
		TaskLaunch: launch, TaskLaunchProof: proof, Claim: string(worker.token), Session: worker.session, Generation: current.Generation,
	}}); err != nil {
		t.Fatal(err)
	}
	if held, err := store.TaskDeliveryHeld(ctx, h.store.Pool(), launch, proof, worker.token, current.Generation, worker.session); err != nil || !held {
		t.Fatalf("imported launch custody = %t, error %v", held, err)
	}
	authority := &taskOwedAuthority{taskDeliveryAuthority: &taskDeliveryAuthority{launch: launch, proof: proof, session: worker.session}}
	options := h.pauseOptions(h.svc)
	options.Dispatch = authority
	h.harness.serveWith(options)
	worker.owes(t, "task converted-test of LEGION-209")
	resolved, matched, err := (&server{pool: h.store.Pool(), dispatch: authority}).nativeTaskOwed(ctx, current)
	if err != nil || !matched || !resolved.answer.Owes || resolved.identity.attempt != launch.Attempt || resolved.identity.launch != launch.Launch {
		t.Fatalf("retained launch identity = %+v, matched %t, error %v", resolved, matched, err)
	}
	t.Logf("exact imported attempt %s launch %d owed through durable custody without a native marker", launch.Attempt, launch.Launch)
}
