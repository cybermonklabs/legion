package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestANativeWaitReadsTheGenerationItsDeclarationReturnedAfterItsProcessIsReplaced(t *testing.T) {
	t.Parallel()
	w := newNativeWaitWorker(t)
	serving := w.machine.Claim().ServingRun()
	response := w.declare(w.worker.secret)
	if response.Code != http.StatusOK {
		t.Fatalf("declare the wait = %d %s, want 200", response.Code, response.Body)
	}
	var declared WaitResponse
	decodeInto(t, response, &declared)
	if declared.Wait == nil || declared.Wait.Generation == 0 || declared.Wait.Generation != serving {
		t.Fatalf("the declaration answered %+v, want the claim's serving run %d", declared.Wait, serving)
	}
	standing := report.TaskWait{ID: declared.Wait.ID, Task: w.launch.Task, Attempt: nativeWaitAttempt, Launch: w.launch.Launch,
		Session: w.worker.session, WaitingOn: declared.Wait.WaitingOn, WakeAt: declared.Wait.WakeAt,
		DeclaredAt: declared.Wait.DeclaredAt, Current: true}
	w.authority.mu.Lock()
	w.authority.rest.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: standing.ID, Current: true, TaskWait: &standing}}}
	w.authority.mu.Unlock()
	opts := w.h.pauseOptions(w.h.svc)
	opts.Dispatch, opts.State = w.authority, fakeSource{state: State{Issues: map[string]Issue{
		nativeWaitIssue: {Key: nativeWaitIssue, Status: "in_progress"},
	}}}
	opts.StateTransactions = w.h.store.Pool()
	w.h.harness.serveWith(opts)

	if _, err := w.h.store.Pool().Exec(t.Context(), `update task_agent_launches set process_generation = greatest(process_generation, $5) + 1
		where issue = $1 and task_key = $2 and attempt = $3::uuid and launch = $4`,
		nativeWaitIssue, w.launch.Task, nativeWaitAttempt, w.launch.Launch, int64(declared.Wait.Generation)); err != nil {
		t.Fatal(err)
	}
	replaced, found, err := store.TaskWaitLaunch(t.Context(), w.h.store.Pool(), nativeWaitIssue, w.launch.Task, nativeWaitAttempt, w.launch.Launch)
	if err != nil || !found || replaced.ProcessGeneration == declared.Wait.Generation || replaced.Session != w.worker.session {
		t.Fatalf("the launch after its process was replaced = %+v, %t, %v; want the same session at a process generation other than the declared %d",
			replaced, found, err, declared.Wait.Generation)
	}
	if got := w.machine.Claim().ServingRun(); got != serving {
		t.Fatalf("the replacement moved the claim's serving run from %d to %d, want it kept", serving, got)
	}

	response = w.h.operator(http.MethodGet, "/legion/v1/issues/"+nativeWaitIssue+"/record", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("read the issue record = %d %s, want 200", response.Code, response.Body)
	}
	var read Issue
	decodeInto(t, response, &read)
	var shown []*WaitView
	for _, wait := range read.Waits {
		if wait.ID == declared.Wait.ID {
			shown = append(shown, wait)
		}
	}
	if read.TaskWaitsUnavailable || len(shown) != 1 {
		t.Fatalf("the issue record shows %+v (incomplete %t), want the declared wait %s once", read.Waits, read.TaskWaitsUnavailable, declared.Wait.ID)
	}
	got := shown[0]
	if got.Generation != declared.Wait.Generation || got.Claim != declared.Wait.Claim || got.TaskAttempt != declared.Wait.TaskAttempt ||
		got.TaskLaunch != declared.Wait.TaskLaunch || got.Kind != "task" {
		t.Fatalf("the issue record shows the wait as %+v, want generation %d, claim %s, attempt %s and launch %d as its declaration answered, "+
			"not the replaced process generation %d", got, declared.Wait.Generation, declared.Wait.Claim, declared.Wait.TaskAttempt,
			declared.Wait.TaskLaunch, replaced.ProcessGeneration)
	}
}
