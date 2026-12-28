package api

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestLiveDeliveryUnownedP0KeepsVisibleChildrenOfHiddenP0Parents(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	clock := clocktest.New(noonToday())
	gate := storetest.NewStatementGate()
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, tracer: gate, clock: clock, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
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
	visibleTop := create(map[string]any{"project": "OPEN", "title": "Public P0 above a private issue", "priority": 0})
	hiddenMiddle := create(map[string]any{"project": "VAULT", "title": "Private issue inheriting P0", "parent": visibleTop})
	visibleBelow := create(map[string]any{"project": "OPEN", "title": "Public issue below the private one", "parent": hiddenMiddle})
	visible := map[string]bool{visibleChild: true, visibleTop: true, visibleBelow: true}
	hideSocketProject(t, rig)
	seedHubSettings(t, database)

	for _, reader := range []struct {
		login string
		want  map[string]bool
	}{
		{"bob", visible},
		{"alice", map[string]bool{
			visibleChild: true, visibleTop: true, visibleBelow: true, hiddenParent: true, hiddenDirect: true, hiddenMiddle: true,
		}},
	} {
		client := rig.dialBuild(t, "dev", asUser(reader.login))
		for _, kind := range []string{deliveryLiveTimeline, deliveryLiveMeasures} {
			client.send(t, deliverySubscribe(kind, presetView(kind, 7, "")))
			body := snapshotPastFreshness(t, client, reader.login+"'s "+kind).Body
			if got := unownedP0Keys(t, body, kind); !maps.Equal(got, reader.want) {
				t.Errorf("%s's %s lists unowned P0 issues %v, want %v", reader.login, kind, got, reader.want)
			}
			hub.settleConnected(t)
			hub.settlePastQuiet(t)
		}
	}

	client := rig.dialBuild(t, "dev", asUser("bob"))
	for _, kind := range []string{deliveryLiveTimeline, deliveryLiveMeasures} {
		gate.Arm(func(query pgx.TraceQueryStartData) bool {
			if len(query.Args) == 0 || !strings.Contains(query.SQL, "with ordinality k(key, ordinality)") {
				return false
			}
			keys, _ := query.Args[0].([]string)
			return slices.Contains(keys, hiddenDirect)
		}, func(_ context.Context, conn *pgx.Conn) { _ = conn.Close(context.Background()) })
		mark := hub.mark()
		client.send(t, deliverySubscribe(kind, presetView(kind, 14, "")))
		hub.waitFor(t, mark, "the "+kind+" whose filter fails to end", func(note deliveryHubNote) bool {
			return note.what == "recompute end" && strings.HasPrefix(note.view, kind+"|")
		})
		sendMarker(t, client)
		hub.clock.Advance(deliveryLiveRetry)
		if got := unownedP0Keys(t, snapshotPastFreshness(t, client, "the "+kind+" read again").Body, kind); !maps.Equal(got, visible) {
			t.Errorf("once its filter answers, bob's %s lists unowned P0 issues %v, want %v", kind, got, visible)
		}
		client.next(t, "the verdict after "+kind)
		hub.settlePastQuiet(t)
	}
}

func snapshotPastFreshness(t *testing.T, client *socketClient, what string) DeliveryLiveSnapshot {
	t.Helper()
	for {
		switch frame := client.next(t, what+" snapshot").(type) {
		case DeliveryLiveFreshness:
		case DeliveryLiveSnapshot:
			return frame
		default:
			t.Fatalf("%s answer = %+v, want a snapshot", what, frame)
		}
	}
}
