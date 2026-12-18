package api

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// handlerFailedLine is the message of the ERROR line writeHandlerError writes for a failure it
// cannot name, written out here rather than taken from the code under test.
const handlerFailedLine = "dispatch: API handler failed"

// testRowRefusal is the trigger's message, which must never reach the handler's log.
const testRowRefusal = "the test database refuses this row"

// refuseInserts makes the database refuse every insert into table for which when holds (every
// insert when it is empty), raising testRowRefusal, as a step whose write the database refused,
// until the test calls the allow it answers, which drops the refusal's trigger and function.
func refuseInserts(t *testing.T, database *store.Store, table, when string) (allow func()) {
	t.Helper()
	condition := ""
	if when != "" {
		condition = " when (" + when + ")"
	}
	for _, statement := range []string{
		`create function refuse_test_row() returns trigger language plpgsql as $$
		begin raise exception '` + testRowRefusal + `'; end $$`,
		`create trigger refuse_test_row before insert on ` + table + `
		  for each row` + condition + ` execute function refuse_test_row()`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("make the database refuse %s's rows: %v", table, err)
		}
	}
	return func() {
		t.Helper()
		for _, statement := range []string{`drop trigger refuse_test_row on ` + table, `drop function refuse_test_row()`} {
			if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
				t.Fatalf("let the database take %s's rows again: %v", table, err)
			}
		}
	}
}

// A request that fails in a step keyed by its caller is answered 500 INTERNAL, and its ERROR line
// records the database's SQLSTATE without its message or the caller: no person's email and no
// session id a credential proved, each of which a request header carries
// (CodeQL go/clear-text-logging). The steps are recording the person a header names
// (peoplestore.PgPeopleStore.Record), reading the session generation a cookie's person holds
// (peoplestore.PgSessionStore.CurrentSessionGeneration), and following an ask as the session a
// broker-issued token proved, both on the follow route (asks.Follow) and as the follow an ask that
// session opens queues (asks.PlanFollowNewAsk, PlannedFollow.Queue).
func TestAStepKeyedByItsCallerLogsItsFailureWithoutTheCaller(t *testing.T) {
	// Not parallel: each step swaps the default logger with logtest.SetDefault.
	for _, step := range []struct {
		name string
		// fail sends the request whose step fails, answering the response, the caller the line
		// must not name and the database SQLSTATE it must carry.
		fail func(t *testing.T) (response *httptest.ResponseRecorder, caller, sqlstate string)
	}{
		{"recording the person a header names", func(t *testing.T) (*httptest.ResponseRecorder, string, string) {
			handler, database := newTestHandlerWithStore(t)
			const person = "carol@example.com"
			refuseInserts(t, database, "people", "new.email = '"+person+"'")
			return dispatchRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, person), person, "P0001"
		}},
		{"reading a cookie's session generation", func(t *testing.T) (*httptest.ResponseRecorder, string, string) {
			database := storetest.Open(t)
			_, _, _, request, _ := newCookieServerOn(t, database, 0)
			if _, err := database.Pool.Exec(context.Background(), `alter table user_sessions rename column generation to generation_moved`); err != nil {
				t.Fatalf("make the session generation unreadable: %v", err)
			}
			return request(http.MethodGet, "/api/v1/whoami", nil), "alice@d.example", "42703"
		}},
		{"following an ask as a broker-proven session", func(t *testing.T) (*httptest.ResponseRecorder, string, string) {
			rig := newBrokerTokenRig(t)
			caller := newBrokerCaller(t)
			const token = "a-token-whose-session-follows"
			rig.broker.Says(token, personScopedTokenAnswer(caller.jkt))
			issue := createInteractionIssue(t, rig.handler, "TEST", "Followers", "A spec")
			askID := openAskAs(t, rig.handler, issue.Key, "s1", "Ship it?")
			refuseInserts(t, rig.database, "ask_followers", "")
			path := "/api/v1/asks/" + askID + "/followers/" + brokerTestSession
			return rig.serve(caller.presenting(t, http.MethodPut, path, token, nil)), brokerTestSession, "P0001"
		}},
		{"opening an ask as a broker-proven session", func(t *testing.T) (*httptest.ResponseRecorder, string, string) {
			rig := newBrokerTokenRig(t)
			caller := newBrokerCaller(t)
			const token = "a-token-whose-session-asks"
			rig.broker.Says(token, personScopedTokenAnswer(caller.jkt))
			issue := createInteractionIssue(t, rig.handler, "TEST", "Asks", "A spec")
			refuseInserts(t, rig.database, "ask_followers", "")
			return rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", token, map[string]any{
				"question": "Ship it?",
				"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
			})), brokerTestSession, "P0001"
		}},
	} {
		t.Run(step.name, func(t *testing.T) {
			logged := &logtest.Recorder{}
			logtest.SetDefault(t, logged)
			response, caller, sqlstate := step.fail(t)
			if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), `"code":"INTERNAL"`) {
				t.Fatalf("status=%d body=%s, want 500 INTERNAL", response.Code, response.Body.String())
			}
			failed := 0
			for _, record := range logged.Records() {
				if record.Message != handlerFailedLine {
					continue
				}
				failed++
				if record.Level != slog.LevelError {
					t.Errorf("handler failure logged at %s, want ERROR", record.Level)
				}
				var gotSQLState string
				var types []string
				record.Attrs(func(attribute slog.Attr) bool {
					for _, hidden := range []string{caller, testRowRefusal} {
						if strings.Contains(attribute.Value.String(), hidden) {
							t.Errorf("handler failure holds %q in %s: %s", hidden, attribute.Key, attribute.Value)
						}
					}
					if attribute.Key == "error" && attribute.Value.Kind() == slog.KindGroup {
						for _, field := range attribute.Value.Group() {
							switch field.Key {
							case "sqlstate":
								gotSQLState = field.Value.String()
							case "types":
								types, _ = field.Value.Any().([]string)
							}
						}
					}
					return true
				})
				if gotSQLState != sqlstate || !slices.Contains(types, "*pgconn.PgError") {
					t.Errorf("handler failure has SQLSTATE %q and types %q, want SQLSTATE %q and a PostgreSQL error",
						gotSQLState, types, sqlstate)
				}
			}
			if failed != 1 {
				t.Errorf("logged %d handler failures, want one", failed)
			}
		})
	}
}
