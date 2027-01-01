package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestAnUnreadableInterestRecordIsAnsweredAsUnreadable(t *testing.T) {
	t.Parallel()
	const (
		readable   = "ses_interest_answer_readable"
		unreadable = "ses_interest_answer_unreadable"
		topic      = "notifications.role.reviewer"
	)
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(client.Close)
	logs := &lockedBuffer{}
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1),
		store.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	for _, id := range []string{readable, unreadable} {
		if err := sessions.Put(id, session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Dir: "/test/" + id, Title: id}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	waitForSessions(t, sessions)
	if _, err := registry.Upsert(store.Interest{SessionID: readable, MachineID: "test-machine", Dir: "/test/" + readable}, []string{contracts.LegacyAgentSubject(readable), topic}); err != nil {
		t.Fatalf("write %s's interest record: %v", readable, err)
	}
	if _, _, err := registry.SetRole(readable, "test-machine", "reviewer", false); err != nil {
		t.Fatalf("claim reviewer for %s: %v", readable, err)
	}
	waitForRegistry(t, registry)
	interestBucket, err := client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	if _, err := interestBucket.Put(unreadable, []byte("not a json interest record")); err != nil {
		t.Fatalf("write %s's unreadable interest record: %v", unreadable, err)
	}

	state := &listenerDeps{client: client, registry: registry, sessions: sessions}
	get := func(handler http.HandlerFunc, path string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		return recorder
	}

	for _, route := range []struct {
		path    string
		handler http.HandlerFunc
	}{
		{"/v1/registry/" + unreadable, sessionEntryHandler(state)},
		{"/v1/interests/" + unreadable, adminInterestsHandler(clock.Real(), registry, sessions, nil, nil, logging.New("test"), productionCheckCounters{}, nil, nil)},
	} {
		t.Run(route.path, func(t *testing.T) {
			before := len(logs.String())
			recorder := get(route.handler, route.path)
			if recorder.Code != http.StatusInternalServerError {
				t.Fatalf("status %d, body %s; want 500", recorder.Code, recorder.Body.String())
			}
			if got := recorder.Header().Get("Retry-After"); got != "" {
				t.Fatalf("Retry-After = %q, want none: a retry reads the same record", got)
			}
			var refusal listenerwire.APIError
			if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("decode the refusal %s: %v", recorder.Body.String(), err)
			}
			head := "envoy: the interest record of session " + unreadable + " is unreadable: malformed interest record: invalid character "
			if !strings.HasPrefix(refusal.Error, head) {
				t.Fatalf("the refusal reads %q, want it to begin %q", refusal.Error, head)
			}
			warnings := warnLinesNaming(logs.String()[before:], unreadable)
			if len(warnings) != 1 {
				t.Fatalf("the route logged %d WARN lines naming %s, want 1: %v", len(warnings), unreadable, warnings)
			}
			if message, _ := warnings[0]["error"].(string); !strings.HasPrefix(message, "invalid character ") {
				t.Fatalf("the WARN line %v does not carry the decode failure", warnings[0])
			}
		})
	}

	before := len(logs.String())
	recorder := get(sessionsHandler(clock.Real(), registry, sessions, nil, nil), "/v1/sessions")
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /v1/sessions: status %d, body %s; want 200", recorder.Code, recorder.Body.String())
	}
	var rows []listenerwire.SessionInfo
	if err := json.Unmarshal(recorder.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode GET /v1/sessions %s: %v", recorder.Body.String(), err)
	}
	byID := map[string]listenerwire.SessionInfo{}
	for _, row := range rows {
		byID[row.SessionID] = row
	}
	if row, ok := byID[unreadable]; !ok || len(row.Topics) != 0 || len(row.Roles) != 0 || row.Title != unreadable {
		t.Fatalf("GET /v1/sessions row for %s = %+v (listed %v), want it listed by title with no topics and roles", unreadable, row, ok)
	}
	if row := byID[readable]; !slices.Contains(row.Topics, topic) || !slices.Contains(row.Roles, "reviewer") {
		t.Fatalf("GET /v1/sessions row for %s = %+v, want its topics to include %s and its roles reviewer", readable, row, topic)
	}

	if warnings := warnLinesNaming(logs.String()[before:], unreadable); len(warnings) != 0 {
		t.Fatalf("GET /v1/sessions logged %d WARN lines naming %s, want none: the listing reads the interest copy, never the record: %v", len(warnings), unreadable, warnings)
	}
}

func warnLinesNaming(logs string, sessionID string) []map[string]any {
	var found []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["level"] == "WARN" && record["session_id"] == sessionID {
			found = append(found, record)
		}
	}
	return found
}
