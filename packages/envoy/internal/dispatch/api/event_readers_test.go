package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func liveEventsURL(server *httptest.Server) string {
	return "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/live?web_build=event-readers-test"
}

func dialEvents(t *testing.T, server *httptest.Server, database *store.Store, header http.Header) *socketClient {
	t.Helper()
	return openLiveSocketAt(t, gws.DefaultDialer, liveEventsURL(server), header).servedBy(database).read()
}

func eventsUntilIssue(t *testing.T, client *socketClient, last string) []json.RawMessage {
	t.Helper()
	var events []json.RawMessage
	for {
		frame, event := nextEvent(t, client, "events")
		if event.IssueKey != nil && *event.IssueKey == last && event.Type == "issue.created" {
			return events
		}
		events = append(events, frame.Event)
	}
}
