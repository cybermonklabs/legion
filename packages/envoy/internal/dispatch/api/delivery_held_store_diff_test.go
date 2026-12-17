package api

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
)

// heldRowsDigest hashes, in one read, the rows of message_deliveries, session_holds and events
// that a held report must leave as they were: every attempt but the target's whole, the target's
// without held_reason and held_at, every session's hold but session's own, and every event up to
// lastEvent.
func heldRowsDigest(t *testing.T, world *writeReceiptWorld, session string, attempt int, lastEvent int64) string {
	t.Helper()
	var digest string
	if err := world.database.Pool.QueryRow(t.Context(), `select concat_ws(' ',
		(select md5(coalesce(string_agg(to_jsonb(d)::text, ',' order by d.message_id, d.attempt), '')) from message_deliveries d
			where not (d.message_id = $1 and d.attempt = $2)),
		(select md5(coalesce(string_agg((to_jsonb(d) - 'held_reason' - 'held_at')::text, ','), '')) from message_deliveries d
			where d.message_id = $1 and d.attempt = $2),
		(select md5(coalesce(string_agg(to_jsonb(h)::text, ',' order by h.session_id), '')) from session_holds h where h.session_id <> $3),
		(select md5(coalesce(string_agg(to_jsonb(e)::text, ',' order by e.id), '')) from events e where e.id <= $4))`,
		world.message.ID, attempt, session, lastEvent).Scan(&digest); err != nil {
		t.Fatal(err)
	}
	return digest
}

// eventTypesAfter is the type of each event stored after id, oldest first.
func eventTypesAfter(t *testing.T, world *writeReceiptWorld, id int64) []string {
	t.Helper()
	rows, err := world.database.Pool.Query(t.Context(), `select type from events where id > $1 order by id`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var types []string
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			t.Fatal(err)
		}
		types = append(types, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return types
}

// Every table of the database is fingerprinted before and after each held report, and only the
// stores M2 names change: the target attempt's held_reason and held_at, the reporting session's own
// session_holds row (its count and reason, the held-message count under output_and_messages among
// them), and the one event the change appends. Every other row of message_deliveries,
// session_holds and events is compared whole. Another session's hold and another message's held
// attempt stand beside the target, so a write that reaches past its target is seen. A report that
// changes nothing, and an attempt report of a session-only reason, which is refused 400 HELD_INPUT,
// change no table at all.
func TestAHeldReportWritesOnlyItsTargetsHeldFields(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	session := world.message.Deliveries[0].SessionID
	other := postAgentMessage(t, world.handler, session, map[string]any{"body": "Another held Send", "delivery": "steer"}, "alice")
	if other.Code != http.StatusCreated {
		t.Fatalf("create the second Send: %d %s", other.Code, other.Body.String())
	}
	otherID := decodeBody[struct {
		ID string `json:"id"`
	}](t, other).ID
	seedExec(t, world.database, "another message's held attempt beside the target",
		`update message_deliveries set held_reason = 'behind_undecided', held_at = now() where message_id = $1`, otherID)
	seedExec(t, world.database, "another session's hold beside the target's",
		`insert into session_holds (session_id, held_count, held_reason) values ('s2', 3, 'undecided_input')`)
	actor := map[string]any{"kind": "session", "id": session}
	attemptRoute := func(version string) string {
		return fmt.Sprintf("/api/%s/messages/%s/deliveries/1/held-reports", version, world.message.ID)
	}
	sessionRoute := func(version string) string { return fmt.Sprintf("/api/%s/agents/%s/held-reports", version, session) }
	const deliveries, holds, events = "message_deliveries", "session_holds", "events"
	for _, step := range []struct {
		name, route string
		body        map[string]any
		status      int
		// changed is every table the report may change, and appended the type of each event it
		// appends.
		changed  []string
		appended []string
	}{
		{"attempt held record_unsaved", attemptRoute("v1"), map[string]any{"held": true, "reason": "record_unsaved"}, http.StatusOK,
			[]string{deliveries, events}, []string{"message.delivery"}},
		{"the same hold again", attemptRoute("v2"), map[string]any{"held": true, "reason": "record_unsaved"}, http.StatusOK, nil, nil},
		{"attempt held behind_undecided", attemptRoute("v2"), map[string]any{"held": true, "reason": "behind_undecided"}, http.StatusOK,
			[]string{deliveries, events}, []string{"message.delivery"}},
		{"session-only reason on the attempt", attemptRoute("v1"), map[string]any{"held": true, "reason": "output_unsaved"}, http.StatusBadRequest, nil, nil},
		{"session count 4 behind_undecided", sessionRoute("v1"), map[string]any{"count": 4, "reason": "behind_undecided"}, http.StatusOK,
			[]string{holds, events}, []string{"session_held.updated"}},
		{"the same count again", sessionRoute("v2"), map[string]any{"count": 4, "reason": "behind_undecided"}, http.StatusOK, nil, nil},
		{"held-message count 2 under output_and_messages", sessionRoute("v2"), map[string]any{"count": 2, "reason": "output_and_messages"}, http.StatusOK,
			[]string{holds, events}, []string{"session_held.updated"}},
		{"session count 0", sessionRoute("v1"), map[string]any{"count": 0}, http.StatusOK,
			[]string{holds, events}, []string{"session_held.updated"}},
		{"attempt clear", attemptRoute("v1"), map[string]any{"held": false}, http.StatusOK,
			[]string{deliveries, events}, []string{"message.delivery"}},
	} {
		awaitBackgroundWrites(t, world.server)
		before := databaseFingerprint(t, world.database)
		last := lastEventID(t, world.database)
		kept := heldRowsDigest(t, world, session, 1, last)
		step.body["actor"] = actor
		response := bearerRequest(t, world.handler, http.MethodPost, step.route, step.body)
		if response.Code != step.status {
			t.Fatalf("%s: %d %s, want %d", step.name, response.Code, response.Body.String(), step.status)
		}
		awaitBackgroundWrites(t, world.server)
		after := databaseFingerprint(t, world.database)
		var changed []string
		for _, table := range slices.Sorted(maps.Keys(after)) {
			if before[table] != after[table] {
				changed = append(changed, table)
			}
		}
		if want := slices.Sorted(slices.Values(step.changed)); !slices.Equal(changed, want) {
			t.Errorf("%s changed tables %v, want exactly %v", step.name, changed, want)
		}
		if got := heldRowsDigest(t, world, session, 1, last); got != kept {
			t.Errorf("%s changed a row other than the target attempt's held fields, the session's own hold and its appended event", step.name)
		}
		if got := eventTypesAfter(t, world, last); !slices.Equal(got, step.appended) {
			t.Errorf("%s appended events %v, want %v", step.name, got, step.appended)
		}
	}
}
