package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// sessionHeldEvents is every session_held.updated payload stored for session s1, oldest first.
func sessionHeldEvents(t *testing.T, world *writeReceiptWorld) []model.SessionHeldEventPayload {
	t.Helper()
	rows, err := world.database.Pool.Query(t.Context(), `select payload from events
		where type = 'session_held.updated' and payload->>'session_id' = 's1' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var payloads []model.SessionHeldEventPayload
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var payload model.SessionHeldEventPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatal(err)
		}
		payloads = append(payloads, payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return payloads
}

// A session's held report that changes its count or reason appends one session_held.updated
// carrying what the write left, which an open live view redraws its session line on. Control: a
// report that changes nothing appends no event, and neither does clearing a count already clear.
func TestASessionHeldReportAppendsAnEventOnlyWhereItChangesTheHold(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	report := func(count int, reason string) {
		t.Helper()
		input := map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}, "count": count}
		if reason != "" {
			input["reason"] = reason
		}
		if r := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/agents/s1/held-reports", input); r.Code != http.StatusOK {
			t.Fatalf("held count %d %q: %d %s", count, reason, r.Code, r.Body.String())
		}
	}
	reason := func(value string) *string { return &value }
	report(0, "")
	report(2, "undecided_input")
	report(2, "undecided_input")
	report(3, "undecided_input")
	report(3, "behind_undecided")
	report(3, "behind_undecided")
	report(0, "")
	report(0, "")
	want := []model.SessionHeldEventPayload{
		{SessionID: "s1", HeldCount: 2, HeldReason: reason("undecided_input")},
		{SessionID: "s1", HeldCount: 3, HeldReason: reason("undecided_input")},
		{SessionID: "s1", HeldCount: 3, HeldReason: reason("behind_undecided")},
		{SessionID: "s1", HeldCount: 0},
	}
	if got := sessionHeldEvents(t, world); !reflect.DeepEqual(got, want) {
		t.Fatalf("session_held.updated payloads = %+v, want %+v", got, want)
	}
	var quiet bool
	if err := world.database.Pool.QueryRow(t.Context(), `select bool_and(not notify) from events
		where type = 'session_held.updated'`).Scan(&quiet); err != nil || !quiet {
		t.Fatalf("a session_held.updated notifies (quiet=%v, %v), want none to", quiet, err)
	}
}
