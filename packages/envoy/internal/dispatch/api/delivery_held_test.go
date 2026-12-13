package api

import (
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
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
	for _, reason := range []string{"record_unsaved", "behind_undecided", ""} {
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
	for _, reason := range []*string{new("record_unsaved"), new("behind_undecided"), nil} {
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
	for _, count := range []int{17, 0} {
		input := map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}, "count": count}
		if count != 0 {
			input["reason"] = "record_unsaved"
		}
		r := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/sessions/s1/held-reports", input)
		if r.Code != http.StatusOK {
			t.Fatalf("held count %d: %d %s", count, r.Code, r.Body.String())
		}
		for _, got := range []map[string]any{decodeBody[map[string]any](t, r), heldAgentRead(t, world)} {
			if _, present := got["held_reason"]; !present {
				t.Fatalf("session held_reason is absent, want JSON null: %+v", got)
			}
			if got["held_count"] != float64(count) || (count == 0 && got["held_reason"] != nil) || (count != 0 && got["held_reason"] != "record_unsaved") {
				t.Fatalf("session hold not readable: %+v", got)
			}
		}
	}
	before := heldAgentRead(t, world)
	wrong := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/sessions/s1/held-reports", map[string]any{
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
	r := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/sessions/s1/held-reports", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s2"}, "count": 17, "reason": "record_unsaved",
	})
	if r.Code != http.StatusForbidden || decodeBody[map[string]any](t, r)["code"] != "HELD_FORBIDDEN" {
		t.Fatalf("another session's count: %d %s", r.Code, r.Body.String())
	}
	if after := heldAgentRead(t, world); !reflect.DeepEqual(before, after) {
		t.Fatalf("refused count changed session: before=%+v after=%+v", before, after)
	}
}
