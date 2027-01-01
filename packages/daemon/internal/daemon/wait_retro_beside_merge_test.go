package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/taskgraph"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
)

func TestAParallelRetrosWaitStandsBesideTheMergeAndItsDeadlineReachesItsOpenRun(t *testing.T) {
	t.Parallel()
	const (
		build        = "default/build"
		merger       = "generated/merger/1/default/build"
		buildAttempt = "4e7c2b1a-9d3f-4a6e-8b5c-2f1d0e9a7c63"
		waitingOn    = "the deploy of the merge to finish before the retro reads its numbers"
	)
	ctx := t.Context()
	facts := &factCollector{}
	r := launchGeneratedRetro(t, []intake.Handler{facts})
	r.client.launch = r.launch.TaskLaunch
	retro := r.snapshot.Attempts[0]
	retro.Launches = []dispatch.WorkflowLaunch{{Number: r.launch.Launch, Session: generatedRetroSession, Placement: r.client.placement}}
	besideMerge := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Revision: 5, Status: "in_progress", Open: true, Labeled: true,
		Plan: &dispatch.WorkflowPlan{ID: "selected-plan", Tasks: []dispatch.WorkflowTask{{ID: "build", Role: "implementer", Merges: new(true)}}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "build", Key: build, Role: "implementer", Attempt: buildAttempt, DeliveryReady: new(false)},
			{ID: merger, Key: merger, Role: "merger", Serves: new(build), Ready: true},
			{ID: generatedRetroTask, Key: generatedRetroTask, Role: "retro", Serves: new(build), TeamRun: r.team, Attempt: custodyTestAttempt},
		},
		Attempts: []dispatch.WorkflowAttempt{{ID: buildAttempt, Task: "build", TaskKey: build, Current: true, Decision: "pass", PassStands: true,
			Delivered: true, Report: &report.Receipt{ID: "build-result", Status: report.Accepted}}, retro},
		PullRequests: r.snapshot.PullRequests,
	}
	r.client.show(besideMerge)

	declaredAt := time.Now().UTC()
	wakeAt := declaredAt.Add(30 * time.Second).Truncate(time.Second)
	response := r.post("/legion/v1/claims/wait", api.WaitRequest{ClaimToken: r.spec.Claim, SessionID: generatedRetroSession, Secret: r.secret,
		WaitingOn: waitingOn, WakeAt: wakeAt.Format(time.RFC3339)}, http.StatusOK)
	var answer api.WaitResponse
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || answer.Wait == nil {
		t.Fatalf("decode the retro's declared wait from %s: %v", response.Body, err)
	}
	view := *answer.Wait
	if view.Kind != "task" || view.Issue != custodyTestIssue || view.Claim != r.spec.Claim || view.Task != generatedRetroTask ||
		view.TaskAttempt != custodyTestAttempt || view.TaskLaunch != r.launch.Launch || view.WaitingOn != waitingOn || !view.WakeAt.Equal(wakeAt) {
		t.Fatalf("the retro's wait 30 seconds ahead = %+v, want the task wait of launch %d of its own attempt %s until %s",
			view, r.launch.Launch, custodyTestAttempt, wakeAt)
	}
	proof := report.TaskWaitProof{Task: generatedRetroTask, Attempt: custodyTestAttempt, Launch: r.launch.Launch, Session: generatedRetroSession,
		TeamRun: r.team, BindingID: r.launch.BindingID}
	if declared, _ := r.client.waitWrites(); len(declared) != 1 || declared[0].TaskWaitProof != proof {
		t.Fatalf("the retro's wait reached Dispatch as %+v, want one declaration with its own launch proof %+v", declared, proof)
	}
	if slices.ContainsFunc(facts.facts, func(fact intake.Fact) bool { _, step := fact.(intake.WaitDeclared); return step }) {
		t.Fatalf("the retro's task wait applied a step wait fact: %+v", facts.facts)
	}

	decide := func(snapshot dispatch.WorkflowSnapshot) []taskgraph.Action {
		t.Helper()
		r.client.show(snapshot)
		current, err := r.client.WorkflowSnapshot(ctx, custodyTestIssue)
		if err != nil {
			t.Fatal(err)
		}
		inputs, _, reason := taskGraphInputs(current, taskIssueFacts{admitted: true}, r.team, time.Now())
		if reason != waitingOn {
			t.Fatalf("the standing wait of the issue reads %q, want the retro's %q", reason, waitingOn)
		}
		return taskgraph.Decide(inputs)
	}
	touchesRetro := func(actions []taskgraph.Action) bool {
		return slices.ContainsFunc(actions, func(action taskgraph.Action) bool { return action.Task == generatedRetroTask })
	}
	if actions := decide(besideMerge); !slices.Contains(actions, taskgraph.Action{Kind: taskgraph.Launch, Task: merger}) || touchesRetro(actions) {
		t.Fatalf("while the retro waits, the decisions beside the merge are %+v; want the merger launched and the retro left running", actions)
	}
	merged := besideMerge
	merged.Revision = 6
	merged.Tasks = slices.Clone(besideMerge.Tasks)
	merged.Tasks[0].DeliveryReady = new(true)
	merged.Tasks[1].Ready, merged.Tasks[1].Attempt, merged.Tasks[1].TeamRun = false, "merger-attempt", r.team
	merged.Attempts = append(slices.Clone(besideMerge.Attempts), dispatch.WorkflowAttempt{ID: "merger-attempt", Task: merger, TaskKey: merger,
		TeamRun: r.team, Current: true, Report: &report.Receipt{ID: "merge-result", Status: report.Accepted}})
	if actions := decide(merged); !slices.Contains(actions, taskgraph.Action{Kind: taskgraph.RequestClose}) || touchesRetro(actions) {
		t.Fatalf("while the retro waits, the decisions after the merge are %+v; want the issue's close requested and the retro left running", actions)
	}
	closed := merged
	closed.Revision, closed.Status, closed.Open = 7, "done", false
	if actions := decide(closed); touchesRetro(actions) {
		t.Fatalf("after the issue closed, the decisions are %+v; want the waiting retro kept", actions)
	}

	r.w.records = record.NewStore()
	current, err := r.client.WorkflowSnapshot(ctx, custodyTestIssue)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.w.scheduleTaskWaits(ctx, current, r.team); err != nil {
		t.Fatalf("schedule the retro's deadline: %v", err)
	}
	var due record.OutboxRow
	var timers int
	if err := r.st.Pool().QueryRow(ctx, `select count(*), max(id), max(created_at), max(next_at) from outbox
		where issue = $1 and kind = 'wait_due' and payload->>'id' = $2`, custodyTestIssue, view.ID).Scan(&timers, &due.ID, &due.CreatedAt, &due.NextAt); err != nil {
		t.Fatal(err)
	}
	if timers != 1 || !due.NextAt.Equal(wakeAt) {
		t.Fatalf("the retro's wait %s has %d timers, the last due %s; want one due at its time %s", view.ID, timers, due.NextAt, wakeAt)
	}
	row := mustOutboxRow(t, custodyTestIssue, record.WaitDue{ID: view.ID}, wakeAt)
	row.ID, row.CreatedAt = due.ID, due.CreatedAt
	var sent []notify.Message
	now := wakeAt.Add(-time.Second)
	runner := &outbox{pool: r.st.Pool(), records: record.NewStore(), now: func() time.Time { return now }, project: r.rig.project,
		dispatchProject: "LEGION", dispatch: r.client, log: quietLogger(),
		reportSender: func(_ context.Context, message notify.Message) error {
			sent = append(sent, message)
			return nil
		}}
	if err := runner.run(ctx, row); !errors.Is(err, wait.ErrWaiting) || len(sent) != 0 {
		t.Fatalf("a second before its time the retro's deadline returned %v and sent %+v, want it to wait and send nothing", err, sent)
	}
	now = wakeAt
	if err := runner.run(ctx, row); err != nil {
		t.Fatalf("deliver the retro's deadline after the issue closed: %v", err)
	}
	text := "The time of your wait " + view.ID + " came.\nYou waited on this: " + waitingOn +
		"\nContinue the work as it stands. If you must wait more, declare a new wait."
	if len(sent) != 1 || sent[0].Target != generatedRetroSession || sent[0].Text != text ||
		sent[0].IdempotencyKey != "legion-task-wait/"+view.ID {
		t.Fatalf("the retro's deadline sent %+v, want one message %q to its open session %s", sent, text, generatedRetroSession)
	}
	if _, ended := r.client.waitWrites(); len(ended) != 1 || ended[0] != (report.TaskWaitEnd{TaskWaitProof: proof, EndReason: "deadline"}) {
		t.Fatalf("the retro's deadline ended its wait in Dispatch with %+v, want once at its deadline with its launch proof %+v", ended, proof)
	}
	if err := runner.run(ctx, row); err != nil || len(sent) != 1 {
		t.Fatalf("replaying the retro's delivered deadline returned %v and sent %d messages, want no second message", err, len(sent))
	}
	if _, ended := r.client.waitWrites(); len(ended) != 1 {
		t.Fatalf("replaying the retro's delivered deadline ended its wait %d times, want once", len(ended))
	}
}
