package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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
			put := func(body map[string]any) *httptest.ResponseRecorder {
				route := apiRoute{routeRow: routeRow{Method: http.MethodPut, Pattern: "/api/" + version + "/issues/" + rig.issue.Key + "/plans/" + plan}}
				return rig.serve(rig.request(t, route, tourRequest{As: rig.daemon, Body: body}, ""))
			}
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

// An image that keeps answers in workflow_nodes.plan_cancellation_answers keeps every event its
// cancellation write committed, the plan event and each notice. A retry through either plan route
// answers with the original answer and observes each of those events, also after a later plan
// version is selected; a row that keeps no event_ids, as d4c493a1 wrote, replays its plan event.
// Control: this build's own write, which commits the plan event alone, replays that event alone, so
// the comparison tells one event from several.
func TestTaskPlanCancellationReplaysEveryEventItsWriteCommitted(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			replaysEveryEventItsWriteCommitted(t, version)
		})
	}
}

func replaysEveryEventItsWriteCommitted(t *testing.T, version string) {
	ctx := t.Context()
	rig := newTaskWorkflowRig(t)
	keep := map[string]any{"id": "keep", "role": "implementer"}
	drop := map[string]any{"id": "drop", "role": "implementer"}
	rig.setPlan(t, keep, drop)
	plan := uuid.NewString()
	removal := map[string]any{"source": "default", "generation": 2, "tasks": []any{keep},
		"cancellations": []map[string]string{{"task": "drop", "reason": "The work is outside this issue's scope."}}}
	put := func(body map[string]any) *httptest.ResponseRecorder {
		route := apiRoute{routeRow: routeRow{Method: http.MethodPut, Pattern: "/api/" + version + "/issues/" + rig.issue.Key + "/plans/" + plan}}
		return rig.serve(rig.request(t, route, tourRequest{As: rig.daemon, Body: body}, ""))
	}
	answerOf := func(response string) map[string]any {
		t.Helper()
		var fields map[string]any
		if err := json.Unmarshal([]byte(response), &fields); err != nil {
			t.Fatalf("decode the plan answer %s: %v", response, err)
		}
		delete(fields, "write_recipients")
		return fields
	}
	replay := func(what string, wantBody string, wantEvents []int64) {
		t.Helper()
		again := wantStatus(t, what, put(removal), http.StatusOK)
		if got, want := answerOf(again.Body.String()), answerOf(wantBody); !reflect.DeepEqual(got, want) {
			t.Errorf("%s answered %v, want the original %v", what, got, want)
		}
		var observed []int64
		if recipients := decodeBody[writeRecipientFields](t, again).Recipients; recipients != nil {
			observed = recipients.EventIDs
		}
		if !slices.Equal(observed, wantEvents) {
			t.Errorf("%s observed events %v, want %v", what, observed, wantEvents)
		}
	}
	first := wantStatus(t, "remove the task with its reason", put(removal), http.StatusOK).Body.String()
	var planVersion, planEvent int64
	var body, record []byte
	if err := rig.database.Pool.QueryRow(ctx, `select plan_version, request_body, answer, event_id
		from workflow_plan_cancellation_answers where plan_id = $1`, plan).Scan(&planVersion, &body, &record, &planEvent); err != nil {
		t.Fatalf("read the accepted cancellation: %v", err)
	}
	replay("replay this build's own cancellation", first, []int64{planEvent})

	rekeep := func(what string, statements ...func(pgx.Tx) error) {
		t.Helper()
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `delete from workflow_plan_cancellation_answers where plan_id = $1`, plan); err != nil {
			t.Fatalf("clear the row before %s: %v", what, err)
		}
		for _, statement := range statements {
			if err := statement(tx); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	rekeep("keep the cancellation as d4c493a1's table writer keeps one", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into workflow_plan_cancellation_answers (plan_id, plan_version, request_body, answer, event_id)
			values ($1, $2, $3, $4, $5)`, plan, planVersion, body, record, planEvent)
		return err
	})
	replay("replay the cancellation a row with no event_ids keeps", first, []int64{planEvent})

	var notice int64
	if err := rig.database.Pool.QueryRow(ctx, `select max(id) from events where issue_key = $1 and id < $2`, rig.issue.Key, planEvent).Scan(&notice); err != nil {
		t.Fatalf("read an earlier event of the issue: %v", err)
	}
	rekeep("keep the cancellation as a column writer keeps one with a notice", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update workflow_nodes
			set plan_cancellation_answers = plan_cancellation_answers ||
			    jsonb_build_object($2::bigint::text, jsonb_build_object('body', $3::jsonb, 'record', $4::jsonb,
			        'event_id', $5::bigint, 'event_ids', to_jsonb($6::bigint[])))
			where kind = 'plan' and id = $1`, plan, planVersion, body, record, planEvent, []int64{planEvent, notice})
		return err
	})
	replay("replay the cancellation the column writer kept", first, []int64{planEvent, notice})
	document := uploadVersionsTo(t, rig.handler, rig.issue.Key, "plan.md", ":::plan_task{#keep}\nKeep the work.\n:::\n")
	wantStatus(t, "select a new document version under the same plan id", put(map[string]any{
		"source": "owner", "generation": 2, "artifact_id": document, "version": 1, "tasks": []any{keep},
	}), http.StatusOK)
	replay("replay the cancellation after a later plan version", first, []int64{planEvent, notice})
}
