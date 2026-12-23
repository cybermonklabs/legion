package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func heldAttemptRead(t *testing.T, world *writeReceiptWorld) map[string]any {
	t.Helper()
	r := bearerRequest(t, world.handler, http.MethodGet, "/api/v1/messages/"+world.message.ID+"?session=s1", nil)
	if r.Code != http.StatusOK {
		t.Fatalf("read attempt: %d %s", r.Code, r.Body.String())
	}
	body := decodeBody[map[string]any](t, r)
	return body["message"].(map[string]any)["deliveries"].([]any)[0].(map[string]any)
}

func TestAttemptHeldWriteReadClear(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	path := fmt.Sprintf("/api/v1/messages/%s/deliveries/1/held-reports", world.message.ID)
	for _, reason := range []string{"record_unsaved", "behind_undecided", "undecided_input", ""} {
		input := map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}, "held": reason != ""}
		if reason != "" {
			input["reason"] = reason
		}
		r := bearerRequest(t, world.handler, http.MethodPost, path, input)
		if r.Code != http.StatusOK {
			t.Fatalf("held %q: %d %s", reason, r.Code, r.Body.String())
		}
		for _, got := range []map[string]any{decodeBody[map[string]any](t, r), heldAttemptRead(t, world)} {
			if reason == "" {
				if _, present := got["held_reason"]; !present {
					t.Fatalf("cleared held_reason is absent, want JSON null: %+v", got)
				}
				if _, present := got["held_at"]; !present {
					t.Fatalf("cleared held_at is absent, want JSON null: %+v", got)
				}
				if got["held_reason"] != nil || got["held_at"] != nil {
					t.Fatalf("hold not cleared: %+v", got)
				}
			} else if got["held_reason"] != reason || got["held_at"] == nil {
				t.Fatalf("held state not readable: %+v", got)
			}
			if got["write_receipt"] != "pending" || got["state"] != "sent" {
				t.Fatalf("hold changed delivery evidence: %+v", got)
			}
		}
	}
	for _, reason := range []*string{new("record_unsaved"), new("behind_undecided"), new("undecided_input"), nil} {
		var cut time.Time
		if err := world.database.Pool.QueryRow(t.Context(), `select created_at from events
			where type = 'message.delivery' and payload->>'message_id' = $1
			and payload->>'held_reason' is not distinct from $2::text order by id desc limit 1`,
			world.message.ID, reason).Scan(&cut); err != nil {
			t.Fatal(err)
		}
		rows, err := world.server.loadMessageDeliveries(asof.WithCut(t.Context(), asof.CutAt(cut)), world.database.Pool, []string{world.message.ID})
		if err != nil {
			t.Fatalf("read held state at %v: %v", cut, err)
		}
		attempts := rows[world.message.ID]
		if len(attempts) != 1 || deref(attempts[0].HeldReason) != deref(reason) || (attempts[0].HeldAt == nil) != (reason == nil) {
			t.Fatalf("held state at %v = %+v, want reason %v", cut, attempts, reason)
		}
	}
}

func TestAttemptHeldRefusesAnotherSessionWithoutChanges(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	before := heldAttemptRead(t, world)
	r := bearerRequest(t, world.handler, http.MethodPost, fmt.Sprintf("/api/v1/messages/%s/deliveries/1/held-reports", world.message.ID), map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s2"}, "held": true, "reason": "record_unsaved",
	})
	if r.Code != http.StatusForbidden || decodeBody[map[string]any](t, r)["code"] != "HELD_FORBIDDEN" {
		t.Fatalf("another session's hold: %d %s", r.Code, r.Body.String())
	}
	if after := heldAttemptRead(t, world); !reflect.DeepEqual(before, after) {
		t.Fatalf("refused hold changed attempt: before=%+v after=%+v", before, after)
	}
}

// Until the relay settles a Send its attempt names no session, and the session its committed
// delivery intent names may report the attempt held, as it may accept it: the report is taken
// and records that session on the attempt, while another session's is refused and changes
// nothing. Control: on an attempt whose intent names another session, the same report from s1 is
// refused as the route refused every report on an unsettled attempt before it read the intent.
func TestAnUnsettledAttemptTakesAHeldReportOnlyFromTheSessionItsIntentNames(t *testing.T) {
	t.Parallel()
	live, sent := true, []map[string]any{}
	listener := httptest.NewServer(sessionListenerHandler(t, &live, &sent))
	testcleanup.Add(t, listener.Close)
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	unsettled := func() string {
		t.Helper()
		created := postAgentMessage(t, handler, "s1", map[string]any{"body": "Hold this one.", "delivery": "steer"}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create direct Send: %d %s", created.Code, created.Body.String())
		}
		id := decodeBody[model.Message](t, created).ID
		if attempt := readMessageDelivery(t, database, id, 1); attempt.SessionID != "" || attempt.State != model.DeliveryStatePending {
			t.Fatalf("a Send no relay took = %+v, want a pending attempt that names no session", attempt)
		}
		return id
	}
	report := func(id, session string) *httptest.ResponseRecorder {
		t.Helper()
		return bearerRequest(t, handler, http.MethodPost, fmt.Sprintf("/api/v1/messages/%s/deliveries/1/held-reports", id),
			map[string]any{"actor": map[string]any{"kind": "session", "id": session}, "held": true, "reason": "record_unsaved"})
	}
	refused := func(id, session string) {
		t.Helper()
		before := readMessageDelivery(t, database, id, 1)
		if r := report(id, session); r.Code != http.StatusForbidden || decodeBody[map[string]any](t, r)["code"] != "HELD_FORBIDDEN" {
			t.Fatalf("%s's hold of an unsettled attempt: %d %s, want 403 HELD_FORBIDDEN", session, r.Code, r.Body.String())
		}
		if after := readMessageDelivery(t, database, id, 1); !reflect.DeepEqual(before, after) {
			t.Fatalf("a refused hold changed the attempt: before=%+v after=%+v", before, after)
		}
	}

	id := unsettled()
	refused(id, "s2")
	r := report(id, "s1")
	if r.Code != http.StatusOK {
		t.Fatalf("the intent's session's hold: %d %s", r.Code, r.Body.String())
	}
	for _, got := range []model.MessageDelivery{decodeBody[model.MessageDelivery](t, r), readMessageDelivery(t, database, id, 1)} {
		if got.SessionID != "s1" || deref(got.HeldReason) != "record_unsaved" || got.HeldAt == nil || got.State != model.DeliveryStatePending {
			t.Fatalf("the intent's session's hold = %+v, want record_unsaved on the pending attempt, which names s1", got)
		}
	}

	control := unsettled()
	seedExec(t, database, "the control's intent naming s2", `update delivery_intents set addressee = 's2'
		where post_kind = 'message' and post_id = $1`, control)
	refused(control, "s1")
}

func TestAttemptHeldRefusesSessionOnlyReasonsWithoutChanges(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	reportAttemptHeld(t, world, 1, "record_unsaved")
	response := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/agents/s1/held-reports", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "count": 3, "reason": "output_unsaved",
	})
	if response.Code != http.StatusOK {
		t.Fatalf("session output hold: %d %s", response.Code, response.Body.String())
	}
	snapshot := func() string {
		var state string
		if err := world.database.Pool.QueryRow(t.Context(), `select jsonb_build_object(
			'delivery', (select to_jsonb(d) from message_deliveries d where message_id = $1),
			'session', (select to_jsonb(h) from session_holds h where session_id = 's1'),
			'events', (select count(*) from events))::text`, world.message.ID).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := snapshot()
	for _, sessionOnly := range []string{"output_unsaved", "output_and_messages"} {
		for _, version := range []string{"v1", "v2"} {
			for _, held := range []bool{true, false} {
				path := fmt.Sprintf("/api/%s/messages/%s/deliveries/1/held-reports", version, world.message.ID)
				response := bearerRequest(t, world.handler, http.MethodPost, path, map[string]any{
					"actor": map[string]any{"kind": "session", "id": "s1"}, "held": held, "reason": sessionOnly,
				})
				if response.Code != http.StatusBadRequest || decodeBody[map[string]any](t, response)["code"] != "HELD_INPUT" {
					t.Fatalf("%s %s held=%v: %d %s, want 400 HELD_INPUT", sessionOnly, version, held, response.Code, response.Body.String())
				}
				if after := snapshot(); after != before {
					t.Fatalf("refused attempt reason %s changed state:\nbefore: %s\nafter:  %s", sessionOnly, before, after)
				}
			}
		}
	}
	for _, reason := range []string{"", "record_unsaved", "behind_undecided", "undecided_input"} {
		reportAttemptHeld(t, world, 1, "record_unsaved")
		response := bearerRequest(t, world.handler, http.MethodPost, fmt.Sprintf("/api/v1/messages/%s/deliveries/1/held-reports", world.message.ID), map[string]any{
			"actor": map[string]any{"kind": "session", "id": "s1"}, "held": false, "reason": reason,
		})
		if response.Code != http.StatusOK {
			t.Fatalf("existing clear reason %q: %d %s", reason, response.Code, response.Body.String())
		}
		if got := world.read(t); got.HeldReason != nil || got.HeldAt != nil || deref(got.WriteReceipt) != "pending" {
			t.Fatalf("existing clear reason %q changed its meaning: %+v", reason, got)
		}
	}
}

func heldAgentRead(t *testing.T, world *writeReceiptWorld) map[string]any {
	t.Helper()
	r := bearerRequest(t, world.handler, http.MethodGet, "/api/v1/agents", nil)
	if r.Code != http.StatusOK {
		t.Fatalf("read agents: %d %s", r.Code, r.Body.String())
	}
	for _, row := range decodeBody[[]map[string]any](t, r) {
		if row["session_id"] == "s1" {
			states := bearerRequest(t, world.handler, http.MethodGet, "/api/v1/agents/states?id=s1", nil)
			if states.Code != http.StatusOK {
				t.Fatalf("read agent states: %d %s", states.Code, states.Body.String())
			}
			items := decodeBody[struct {
				Items []map[string]any `json:"items"`
			}](t, states).Items
			if _, present := row["held_reason"]; !present {
				t.Fatalf("agent held_reason is absent, want JSON null: %+v", row)
			}
			if len(items) == 1 {
				if _, present := items[0]["held_reason"]; !present {
					t.Fatalf("agent-state held_reason is absent, want JSON null: %+v", items[0])
				}
			}
			if len(items) != 1 || items[0]["held_count"] != row["held_count"] || items[0]["held_reason"] != row["held_reason"] {
				t.Fatalf("live view state differs from agents: states=%+v agent=%+v", items, row)
			}
			return row
		}
	}
	t.Fatal("s1 absent from agents")
	return nil
}

func TestSessionHeldCountWriteReadClear(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	for _, report := range []struct {
		count  int
		reason string
	}{{17, "record_unsaved"}, {4, "behind_undecided"}, {1, "undecided_input"}, {17, "output_unsaved"}, {3, "output_and_messages"}, {2, "behind_undecided"}, {0, ""}} {
		count := report.count
		input := map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}, "count": count}
		if count != 0 {
			input["reason"] = report.reason
		}
		r := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/agents/s1/held-reports", input)
		if r.Code != http.StatusOK {
			t.Fatalf("held count %d: %d %s", count, r.Code, r.Body.String())
		}
		for _, got := range []map[string]any{decodeBody[map[string]any](t, r), heldAgentRead(t, world)} {
			if _, present := got["held_reason"]; !present {
				t.Fatalf("session held_reason is absent, want JSON null: %+v", got)
			}
			if got["held_count"] != float64(count) || (count == 0 && got["held_reason"] != nil) || (count != 0 && got["held_reason"] != report.reason) {
				t.Fatalf("session hold not readable: %+v", got)
			}
		}
	}
	before := heldAgentRead(t, world)
	wrong := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/agents/s1/held-reports", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "count": -1, "reason": "record_unsaved",
	})
	if wrong.Code != http.StatusBadRequest {
		t.Fatalf("negative held count: %d %s", wrong.Code, wrong.Body.String())
	}
	if after := heldAgentRead(t, world); !reflect.DeepEqual(before, after) {
		t.Fatalf("invalid count changed session: before=%+v after=%+v", before, after)
	}
}

func TestSessionHeldRefusesAnotherSessionWithoutChanges(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	before := heldAgentRead(t, world)
	attempt := world.read(t)
	for _, reason := range []string{"record_unsaved", "output_unsaved"} {
		r := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/agents/s1/held-reports", map[string]any{
			"actor": map[string]any{"kind": "session", "id": "s2"}, "count": 17, "reason": reason,
		})
		if r.Code != http.StatusForbidden || decodeBody[map[string]any](t, r)["code"] != "HELD_FORBIDDEN" {
			t.Fatalf("another session's count: %d %s", r.Code, r.Body.String())
		}
		if after := heldAgentRead(t, world); !reflect.DeepEqual(before, after) {
			t.Fatalf("refused count changed session: before=%+v after=%+v", before, after)
		}
		if after := world.read(t); !reflect.DeepEqual(attempt, after) {
			t.Fatalf("refused count changed delivery: before=%+v after=%+v", attempt, after)
		}
	}
}

func TestSessionOutputDrainLeavesTheLegacyAttemptHeld(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "")
	reportAttemptHeld(t, world, 1, "record_unsaved")
	before := world.read(t)
	for _, report := range []struct {
		count  int
		reason string
	}{{1, "output_unsaved"}, {1, "record_unsaved"}, {0, ""}} {
		response := bearerRequest(t, world.handler, http.MethodPost, "/api/v2/agents/s1/held-reports", map[string]any{
			"actor": map[string]any{"kind": "session", "id": "s1"}, "count": report.count, "reason": report.reason,
		})
		if response.Code != http.StatusOK {
			t.Fatalf("session hold %q: %d %s", report.reason, response.Code, response.Body.String())
		}
		if after := world.read(t); !reflect.DeepEqual(before, after) {
			t.Fatalf("session hold %q changed the legacy attempt: before=%+v after=%+v", report.reason, before, after)
		}
	}
}

func TestWrittenReceiptRollbackKeepsAttemptAndSessionOutputHeld(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	reportAttemptHeld(t, world, 1, "record_unsaved")
	report := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/agents/s1/held-reports", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "count": 1, "reason": "output_unsaved",
	})
	if report.Code != http.StatusOK {
		t.Fatalf("report session output: %d %s", report.Code, report.Body.String())
	}
	before := world.read(t)
	session := heldAgentRead(t, world)
	seedExec(t, world.database, "refuse the settlement's receipt event", `
		create function refuse_held_receipt() returns trigger language plpgsql as $$
		begin raise exception 'the receipt event cannot be saved'; end $$;
		create trigger refuse_held_receipt before insert on events for each row
			when (new.type = 'message.delivery') execute function refuse_held_receipt();`)
	path := fmt.Sprintf("/api/v2/messages/%s/deliveries/1/write-receipts", world.message.ID)
	response := bearerRequest(t, world.handler, http.MethodPost, path, map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}})
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("refused receipt event: %d %s", response.Code, response.Body.String())
	}
	if after := world.read(t); !reflect.DeepEqual(before, after) {
		t.Fatalf("rolled-back receipt changed attempt: before=%+v after=%+v", before, after)
	}
	if after := heldAgentRead(t, world); !reflect.DeepEqual(session, after) {
		t.Fatalf("rolled-back receipt changed session output hold: before=%+v after=%+v", session, after)
	}
	seedExec(t, world.database, "allow the settlement's receipt event", `drop trigger refuse_held_receipt on events`)
	world.accept(t, "written")
	if got := world.read(t); got.HeldReason != nil || got.HeldAt != nil || deref(got.WriteReceipt) != "written" {
		t.Fatalf("committed native receipt did not clear only the attempt: %+v", got)
	}
	if after := heldAgentRead(t, world); after["held_count"] != session["held_count"] || after["held_reason"] != session["held_reason"] {
		t.Fatalf("committed receipt changed session output hold: before=%+v after=%+v", session, after)
	}
}
