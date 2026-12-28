package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTaskPlanCancellationReplaysTheFirstAnswer(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newTaskWorkflowRig(t)
			keep := map[string]any{"id": "keep", "role": "implementer"}
			drop := map[string]any{"id": "drop", "role": "implementer"}
			rig.setPlan(t, keep, drop)
			// A plan event is a row no issue owns (plan_recorded_test.go), so it is found by the
			// issue its payload names.
			planEvents := func() []recordedEvent[model.PlanRecordedEventPayload] {
				t.Helper()
				awaitBackgroundWrites(t, rig.served)
				return planEventsOf(t, rig.database, rig.issue.Key)
			}
			planned := len(planEvents())
			plan := uuid.NewString()
			const reason = "The work is outside this issue's scope."
			removal := map[string]any{"source": "default", "generation": 2, "tasks": []any{keep},
				"cancellations": []map[string]string{{"task": "drop", "reason": reason}}}
			put := func(body map[string]any) *httptest.ResponseRecorder {
				route := apiRoute{routeRow: routeRow{Method: http.MethodPut, Pattern: "/api/" + version + "/issues/" + rig.issue.Key + "/plans/" + plan}}
				return rig.serve(rig.request(t, route, tourRequest{As: rig.daemon, Body: body}, ""))
			}
			first := wantStatus(t, "remove the task with its reason", put(removal), http.StatusOK).Body.String()
			before := planEvents()
			if len(before) != planned+1 {
				t.Fatalf("the removal left %d plan events about the issue, want the %d before it and its own", len(before), planned)
			}
			for _, event := range before {
				if event.IssueKey != nil || event.Seq != 0 || event.Notify {
					t.Errorf("plan event %d has issue_key %v, seq %d and notify %t, want a row no issue owns, seq 0, waking nobody",
						event.ID, event.IssueKey, event.Seq, event.Notify)
				}
			}
			if removed := before[planned].Record; removed.ID != plan || removed.Generation != 2 || len(removed.Tasks) != 1 ||
				removed.Tasks[0].ID != "keep" || len(removed.Changed) == 0 {
				t.Errorf("the removal's plan event records plan %s generation %d with %d tasks, changing %v; want plan %s generation 2 holding keep alone",
					removed.ID, removed.Generation, len(removed.Tasks), removed.Changed, plan)
			}
			assertReplay := func() {
				t.Helper()
				again := put(removal)
				if again.Code != http.StatusOK || again.Body.String() != first {
					t.Errorf("an identical cancellation replay answered %d %s, want 200 %s", again.Code, again.Body.String(), first)
				}
			}
			assertReplay()
			for _, cancellations := range []any{[]map[string]string{{"task": "drop", "reason": "A different reason."}}, nil} {
				changed := map[string]any{"source": "default", "generation": 2, "tasks": []any{keep}}
				if cancellations != nil {
					changed["cancellations"] = cancellations
				}
				answer := put(changed)
				if answer.Code != http.StatusBadRequest || decodeBody[errorBody](t, answer).Code != apicode.PlanInput.Name() {
					t.Errorf("a replay with cancellations %v answered %d %s, want 400 PLAN_INPUT", cancellations, answer.Code, answer.Body.String())
				}
			}
			var stored string
			if err := rig.database.Pool.QueryRow(t.Context(), `select cancel_reason from workflow_task_slots
				where issue_key = $1 and task_id = 'drop' and cancelled`, rig.issue.Key).Scan(&stored); err != nil || stored != reason {
				t.Fatalf("the removed slot holds reason %q (%v), want %q", stored, err, reason)
			}
			if after := planEvents(); len(after) != len(before) {
				t.Errorf("replays left %d plan events, want the original %d", len(after), len(before))
			}
			document := uploadVersionsTo(t, rig.handler, rig.issue.Key, "plan.md", ":::plan_task{#keep}\nKeep the work.\n:::\n")
			wantStatus(t, "select a new document version under the same plan id", put(map[string]any{
				"source": "owner", "generation": 2, "artifact_id": document, "version": 1, "tasks": []any{keep},
			}), http.StatusOK)
			assertReplay()
		})
	}
}
