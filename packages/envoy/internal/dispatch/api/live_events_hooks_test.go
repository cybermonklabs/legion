//go:build testhooks

package api

import (
	"net/http"
	"testing"

	gws "github.com/gorilla/websocket"
)

// TestTheDisconnectHookSendsTheEventFeedThroughItsResume: the live disconnect hook closes every
// socket with 1012, as a restart does, which drives a page through its reconnect without seeding
// thousands of events: the page reopens its socket and resubscribes from the last id it applied, and
// is sent what committed since.
func TestTheDisconnectHookSendsTheEventFeedThroughItsResume(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{testHooks: true}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")

	client := rig.dial(t, withBearer("agent-token"))
	subscribeEvents(t, client, "events", new(int64(0)))
	if _, project := nextEvent(t, client, "events"); project.Type != "project.created" {
		t.Fatalf("first replayed event = %+v, want project.created", project)
	}
	if _, replayed := nextEvent(t, client, "events"); replayed.Type != "issue.created" {
		t.Fatalf("second replayed event = %+v, want issue.created", replayed)
	}

	if disconnect := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/live/_test/disconnect", nil, "agent-token"); disconnect.Code != http.StatusOK {
		t.Fatalf("disconnect hook: status=%d body=%s", disconnect.Code, disconnect.Body.String())
	}
	if code, _ := client.closeCode(t); code != gws.CloseServiceRestart {
		t.Fatalf("the disconnect hook closed the socket with %d, want 1012", code)
	}
	// The close frame reaches the page before the handler's deferred teardown has ended its
	// subscriptions; the socket leaves the server's set only after that teardown, so wait for it.
	rig.sockets(t, 0)
	if subscribers := relaySubscribers(rig.served.eventRelay); subscribers != 0 {
		t.Fatalf("the relay holds %d subscriptions once the socket closed", subscribers)
	}

	// A page reopening after this close resumes from the last id it applied, not from 0.
	renameIssue(t, rig.handler, issue, "Renamed after disconnect")
	resumed := rig.dial(t, withBearer("agent-token"))
	if start := subscribeEvents(t, resumed, "events", new(int64(2))); start != 2 {
		t.Fatalf("the resumed subscription starts after %d, want 2", start)
	}
	if _, event := nextEvent(t, resumed, "events"); event.ID != 3 || event.Type != "issue.updated" {
		t.Fatalf("resumed replay after the disconnect = %+v, want event 3, the issue.updated", event)
	}
}
