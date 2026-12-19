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

// A session-count write whose transaction rolls back at its commit appends no
// session_held.updated and leaves the session's hold and its reads as they were, for a new count,
// a new reason and a clear alike: the event commits with the count or not at all. A constraint
// trigger on session_holds refuses each write at the commit, after the route has appended its
// event in the same transaction. Once the trigger is dropped, the same report appends its one
// event, so the refusal is what kept the event out.
func TestARolledBackSessionCountAppendsNoEvent(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	report := func(count int, reason string) int {
		t.Helper()
		input := map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}, "count": count}
		if reason != "" {
			input["reason"] = reason
		}
		return bearerRequest(t, world.handler, http.MethodPost, "/api/v2/agents/s1/held-reports", input).Code
	}
	if status := report(2, "undecided_input"); status != http.StatusOK {
		t.Fatalf("the first count: %d", status)
	}
	shown := heldAgentRead(t, world)
	committed := sessionHeldEvents(t, world)
	seedExec(t, world.database, "refuse every session count at its commit", `
		create function refuse_session_hold() returns trigger language plpgsql as $$
		begin raise exception 'the session count cannot be committed'; end $$;
		create constraint trigger refuse_session_hold after insert or update or delete on session_holds
			deferrable initially deferred for each row execute function refuse_session_hold();`)
	for _, step := range []struct {
		count  int
		reason string
	}{{3, "undecided_input"}, {2, "behind_undecided"}, {0, ""}} {
		if status := report(step.count, step.reason); status != http.StatusInternalServerError {
			t.Fatalf("count %d %q under a refused commit: %d, want 500", step.count, step.reason, status)
		}
		if got := sessionHeldEvents(t, world); !reflect.DeepEqual(got, committed) {
			t.Errorf("a rolled-back count %d %q left session_held.updated %+v, want only %+v", step.count, step.reason, got, committed)
		}
		if got := heldAgentRead(t, world); !reflect.DeepEqual(got, shown) {
			t.Errorf("a rolled-back count %d %q changed the session's reads: %+v, want %+v", step.count, step.reason, got, shown)
		}
	}
	seedExec(t, world.database, "commit counts again", `drop trigger refuse_session_hold on session_holds`)
	if status := report(3, "undecided_input"); status != http.StatusOK {
		t.Fatalf("the count once committed: %d", status)
	}
	reason := "undecided_input"
	want := append(committed, model.SessionHeldEventPayload{SessionID: "s1", HeldCount: 3, HeldReason: &reason})
	if got := sessionHeldEvents(t, world); !reflect.DeepEqual(got, want) {
		t.Fatalf("session_held.updated payloads = %+v, want %+v", got, want)
	}
}
