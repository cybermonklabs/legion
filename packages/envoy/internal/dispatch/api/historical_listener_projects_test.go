package api

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestTheStoredListenerAnswerHoldsNoSessionsProjects(t *testing.T) {
	t.Parallel()
	const raw = `[
		{"session_id":"ses-live","state":"live","machine_id":"m1","host":"h1","dir":"/work","port":8765,"title":"Live","capabilities":["btw"],"self_subscribed":true,"topics":["notifications.agent.ses-live"],"roles":["reviewer"],"updated_at":1700000000000,"last_seen":1700000000001,"delivery":"native","projects":["LISTA","LISTB"]},
		{"session_id":"ses-stalled","state":"unresponsive","machine_id":"m1","host":"h1","dir":"/work/2","port":8766,"title":"Stalled","capabilities":[],"self_subscribed":true,"topics":[],"roles":[],"updated_at":1700000000000,"last_seen":1700000000000,"delivery":"native","projects":["LISTA"]}
	]`
	url, _ := sessionsListener(t, raw)
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: url, clock: clocktest.Held()})
	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
	requireTaken(t, "list the agents from the listener's answer", listed, http.StatusOK)

	answered := sessionsOfListenerAnswer(t, database, raw)
	if want := []string{"ses-live with projects", "ses-stalled with projects"}; !slices.Equal(answered, want) {
		t.Fatalf("the listener's own answer reads %q, want %q", answered, want)
	}
	var stored string
	if err := database.Pool.QueryRow(context.Background(), `select sessions::text from route_roster where answered`).Scan(&stored); err != nil {
		t.Fatalf("read the stored listener answer: %v", err)
	}
	if held, want := sessionsOfListenerAnswer(t, database, stored), []string{"ses-live", "ses-stalled"}; !slices.Equal(held, want) {
		t.Errorf("the stored listener answer reads %q, want %q: no rule adds a listed project to its session's transcript restrictions, so storing one needs that rule first", held, want)
	}
	var projected int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from route_roster_session_projects, jsonb_object_keys(projects)`).Scan(&projected); err != nil || projected != 0 {
		t.Errorf("route_roster_session_projects names %d sessions (%v), want none", projected, err)
	}
}

func sessionsOfListenerAnswer(t *testing.T, database *store.Store, answer string) []string {
	t.Helper()
	var sessions []string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg((entry ->> 'session_id') || case when entry ? 'projects' then ' with projects' else '' end order by entry ->> 'session_id'), '{}')
		from jsonb_array_elements($1::jsonb) entry`, answer).Scan(&sessions); err != nil {
		t.Fatalf("read the sessions of a listener answer: %v", err)
	}
	return sessions
}
