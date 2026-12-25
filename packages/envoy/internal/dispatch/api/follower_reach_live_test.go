package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestLiveFollowerEventRequiresRegistrationProof(t *testing.T) {
	for _, configured := range []bool{true, false} {
		name := "missing listener"
		if configured {
			name = "proved listener"
		}
		t.Run(name, func(t *testing.T) {
			fixture := newFollowerReachFixture(t, false)
			handler, served := fixture.handler, fixture.server
			if !configured {
				handler, _, _, served = newRegisteredTestServer(t, testServerOptions{store: fixture.database})
				if served.deps.Envoy != nil {
					t.Fatal("the missing-listener case has an Envoy client")
				}
			}
			host := httptest.NewServer(handler)
			defer host.Close()
			endpoint := "ws" + strings.TrimPrefix(host.URL, "http") + "/ws/live?web_build=dev"
			after := eventHead(t, fixture.database)
			client := openLiveSocketAt(t, gws.DefaultDialer, endpoint, asUser(followerOwner)).servedBy(fixture.database).read()
			if start := subscribeEventsStart(t, client, "followers", &after); !start.ReplayComplete {
				t.Fatalf("initial event replay did not finish: %+v", start)
			}

			ctx := t.Context()
			tx, err := fixture.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			writer := model.Actor{Kind: "session", ID: privateFollower, Proven: true}
			event, err := served.appendEvent(ctx, tx, issueOwner("TEST-1").event("ask.follower_added", writer,
				model.AskFollowerEventPayload{AskID: fixture.askID, SessionID: privateFollower, By: writer}))
			if err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			served.publish(ctx, event)
			check := func(surface string, raw json.RawMessage) {
				t.Helper()
				var item followerProjectionEvent
				if err := json.Unmarshal(raw, &item); err != nil || item.ID != event.ID || item.Type != "ask.follower_added" {
					t.Fatalf("%s frame does not carry the test event %d: %s (%v)", surface, event.ID, raw, err)
				}
				if hasID := strings.Contains(string(raw), privateFollower); hasID != configured {
					t.Errorf("%s frame for event %d contains session %t, want %t: %s", surface, event.ID, hasID, configured, raw)
				}
			}
			check("live", eventFeedEvent(t, client, "followers").Event)
			replay := openLiveSocketAt(t, gws.DefaultDialer, endpoint, asUser(followerOwner)).servedBy(fixture.database).read()
			if start := subscribeEventsStart(t, replay, "followers", &after); !start.ReplayComplete {
				t.Fatalf("event replay did not finish: %+v", start)
			}
			check("replay", eventFeedEvent(t, replay, "followers").Event)
		})
	}
}
