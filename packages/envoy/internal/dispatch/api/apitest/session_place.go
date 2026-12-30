package apitest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PlaceSessionSQL stores the session $1 as Dispatch does where a broker's token first proves it: with its project $2 and
// its person $3, "" for none. This row alone decides who may know of the session. A file or a message takes its own keys
// from it, so a test places a session before it writes anything of it.
const PlaceSessionSQL = `insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys)
	values ($1, $2, true, nullif($3::text, ''), array[$2::text])`

// PlaceSession runs PlaceSessionSQL.
func PlaceSession(t testing.TB, database *store.Store, session, project, person string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), PlaceSessionSQL, session, project, person); err != nil {
		t.Fatalf("place %s in %s: %v", session, project, err)
	}
}

// EndSessionFill records that each session that ever used Dispatch has its row, so that an id without one is unknown.
func EndSessionFill(t testing.TB, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `insert into key_fills (table_name, done_at) values ('agent_sessions', now())
		on conflict (table_name) do update set done_at = excluded.done_at`); err != nil {
		t.Fatalf("record the end of the fill of the stored sessions: %v", err)
	}
}
