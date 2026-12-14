package api

import (
	"fmt"
	"net/http"
	"testing"
)

// An attempt that waited behind an input whose take is now durable is reported awaiting_take,
// which replaces its stale behind_undecided and keeps it held. No session is held for it: a
// session's report naming it is 400 HELD_INPUT and changes nothing.
func TestAwaitingTakeIsAnAttemptsHeldReasonAndNoSessions(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	reportAttemptHeld(t, world, 1, "behind_undecided")
	held := world.read(t)
	reportAttemptHeld(t, world, 1, "awaiting_take")
	got := world.read(t)
	if deref(got.HeldReason) != "awaiting_take" || got.HeldAt == nil || held.HeldAt == nil || !got.HeldAt.Equal(*held.HeldAt) {
		t.Fatalf("after the awaiting_take report = %+v, want awaiting_take held since %v", got, held.HeldAt)
	}
	if shown := heldAttemptRead(t, world); shown["held_reason"] != "awaiting_take" {
		t.Fatalf("message read = %+v", shown)
	}
	for _, version := range []string{"v1", "v2"} {
		response := bearerRequest(t, world.handler, http.MethodPost, fmt.Sprintf("/api/%s/agents/s1/held-reports", version), map[string]any{
			"actor": map[string]any{"kind": "session", "id": "s1"}, "count": 1, "reason": "awaiting_take",
		})
		if response.Code != http.StatusBadRequest || decodeBody[map[string]any](t, response)["code"] != "HELD_INPUT" {
			t.Fatalf("%s session awaiting_take: %d %s, want 400 HELD_INPUT", version, response.Code, response.Body.String())
		}
	}
	if agent := heldAgentRead(t, world); agent["held_count"] != float64(0) || agent["held_reason"] != nil {
		t.Fatalf("a refused session report changed the session's hold: %+v", agent)
	}
}
