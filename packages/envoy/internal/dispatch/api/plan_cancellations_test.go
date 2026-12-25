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
			plan := uuid.NewString()
			const reason = "The work is outside this issue's scope."
			removal := map[string]any{"source": "default", "generation": 2, "tasks": []any{keep},
				"cancellations": []map[string]string{{"task": "drop", "reason": reason}}}
			putWithKey := func(body map[string]any, key string) *httptest.ResponseRecorder {
				route := apiRoute{routeRow: routeRow{Method: http.MethodPut, Pattern: "/api/" + version + "/issues/" + rig.issue.Key + "/plans/" + plan}}
				return rig.serve(rig.request(t, route, tourRequest{As: rig.daemon, Body: body, Key: key}, ""))
			}
			put := func(body map[string]any) *httptest.ResponseRecorder { return putWithKey(body, "") }
			first := wantStatus(t, "remove the task with its reason", put(removal), http.StatusOK).Body.String()
			before := rig.eventCount(t, rig.issue.Key, model.PlanRecordedEventType)
			assertReplay := func() {
				t.Helper()
				again := put(removal)
				if again.Code != http.StatusOK || again.Body.String() != first {
					t.Errorf("an identical cancellation replay answered %d %s, want 200 %s", again.Code, again.Body.String(), first)
				}
			}
			assertReplay()
			if version == "v2" {
				key := uuid.NewString()
				wantStatus(t, "write the exact cancellation with a request key", putWithKey(removal, key), http.StatusOK)
				keyed := wantStatus(t, "replay cancellation through its request key", putWithKey(removal, key), http.StatusOK)
				if !replayed(keyed) || keyed.Body.String() != first {
					t.Errorf("the ordinary keyed cancellation lost its original receipt: %v %s", keyed.Header(), keyed.Body)
				}
			}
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
			if after := rig.eventCount(t, rig.issue.Key, model.PlanRecordedEventType); after != before {
				t.Errorf("replays left %d plan events, want the original %d", after, before)
			}
			document := uploadVersionsTo(t, rig.handler, rig.issue.Key, "plan.md", ":::plan_task{#keep}\nKeep the work.\n:::\n")
			wantStatus(t, "select a new document version under the same plan id", put(map[string]any{
				"source": "owner", "generation": 2, "artifact_id": document, "version": 1, "tasks": []any{keep},
			}), http.StatusOK)
			assertReplay()
		})
	}
}
