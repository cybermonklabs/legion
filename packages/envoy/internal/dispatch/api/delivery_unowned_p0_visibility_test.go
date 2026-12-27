package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestLiveDeliveryUnownedP0KeepsVisibleChildrenOfHiddenP0Parents(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	clock := clocktest.New(noonToday())
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, clock: clock, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	hub := rig.hubOnClock(clock)
	createTestProject(t, rig.handler, "OPEN", "VAULT")
	create := func(fields map[string]any) string {
		t.Helper()
		return requireCreatedIssue(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", fields, "alice")).Key
	}
	hiddenParent := create(map[string]any{"project": "VAULT", "title": "Private P0 parent", "priority": 0})
	hiddenDirect := create(map[string]any{"project": "VAULT", "title": "Private unowned P0", "priority": 0})
	visibleChild := create(map[string]any{"project": "OPEN", "title": "Public child inheriting P0", "parent": hiddenParent})
	hideSocketProject(t, rig)
	seedHubSettings(t, database)

	for _, reader := range []struct {
		login string
		want  map[string]bool
	}{
		{"bob", map[string]bool{visibleChild: true}},
		{"alice", map[string]bool{visibleChild: true, hiddenParent: true, hiddenDirect: true}},
	} {
		client := rig.dialBuild(t, "dev", asUser(reader.login))
		for _, kind := range []string{deliveryLiveTimeline, deliveryLiveMeasures} {
			client.send(t, deliverySubscribe(kind, presetView(kind, 7, "")))
			var body json.RawMessage
			for body == nil {
				switch frame := client.next(t, reader.login+" "+kind+" snapshot").(type) {
				case DeliveryLiveFreshness:
				case DeliveryLiveSnapshot:
					body = frame.Body
				default:
					t.Fatalf("%s's %s answer = %+v, want a snapshot", reader.login, kind, frame)
				}
			}
			if got := unownedP0Keys(t, body, kind); !maps.Equal(got, reader.want) {
				t.Errorf("%s's %s lists unowned P0 issues %v, want %v", reader.login, kind, got, reader.want)
			}
			hub.settleConnected(t)
			hub.settlePastQuiet(t)
		}
	}
}
