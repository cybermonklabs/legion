package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// legionIssueSubscription is a subscribe frame's view of one issue's Legion state.
func legionIssueSubscription(key string) DeliveryLiveView {
	return DeliveryLiveView{Kind: issueLegionKind, Issue: issueMember(key)}
}

// legionIssueSub is the sub every page of these tests holds its issue's view under.
const legionIssueSub = "i"

// listenerConnected is the note a hub makes once its listener holds its LISTEN.
func listenerConnected(note deliveryHubNote) bool { return note.what == "connected" }

// TestAnIssuesLegionLiveView checks that two Dispatch processes on the same database send
// the same issue view as the GET route. The controlled clocks advance only through pending
// recomputes; the five-second service bound is measured separately by legion-live.
func TestAnIssuesLegionLiveView(t *testing.T) {
	t.Parallel()
	handlerA, databaseA, _, serverA := newRegisteredTestServer(t, testServerOptions{})
	handlerB, _, _, serverB := newRegisteredTestServer(t, testServerOptions{store: storetest.SecondProcess(t, databaseA)})
	clockA, clockB := newStillHubClock(), newStillHubClock()
	serverA.deliveryHub.clock = clockA
	serverB.deliveryHub.clock = clockB
	a := newLegionLiveSite("A", handlerA, serverA, clockA.Advance)
	b := newLegionLiveSite("B", handlerB, serverB, clockB.Advance)
	var readings bytes.Buffer
	t.Cleanup(func() { t.Log(readings.String()) })
	if err := runLegionLive(testwait.Context(t), &readings, a, b); err != nil {
		t.Fatal(err)
	}
}

// TestAnIssuesLegionLiveViewOfAKeyDispatchDoesNotHoldIsRefusedAsTheRouteRefusesIt: a view of a key
// Dispatch holds no issue of is told what GET /api/v1/issues/{key}/legion answers it, NOT_FOUND in
// its words, once, and nothing after: once the hub owes nothing (requireNothingSent), the conn
// holds no frame.
func TestAnIssuesLegionLiveViewOfAKeyDispatchDoesNotHoldIsRefusedAsTheRouteRefusesIt(t *testing.T) {
	t.Parallel()
	rig := newHubRig(t, nil)
	seedLegionProjects(t, rig.handler, "LIVE")
	nameLegionDaemon(t, rig.handler, "LIVE", "http://legion-live.internal:13370")
	conn := newFakeLiveConn()
	rig.hub.Subscribe(conn, subscribeFrame(legionIssueSub, legionIssueSubscription("LIVE-999")))
	refusal := conn.refusal(t, legionIssueSub, "NOT_FOUND")
	rig.requireNothingSent(t, conn, "the refusal of a key Dispatch does not hold")
	routed := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/LIVE-999/legion", nil, "alice")
	var answer refusalAnswer
	if err := json.Unmarshal(routed.Body.Bytes(), &answer); err != nil || routed.Code != http.StatusNotFound || answer.Code != "NOT_FOUND" {
		t.Fatalf("GET /api/v1/issues/LIVE-999/legion: status=%d body=%s, want 404 NOT_FOUND", routed.Code, routed.Body.String())
	}
	if refusal.Message != answer.Error {
		t.Errorf("the refusal's message = %q, want the route's %q", refusal.Message, answer.Error)
	}
}

// TestAnIssuesLegionLiveViewOfAnIssueTheDaemonDoesNotRecordAnswersNullThenItsState: a view of an
// issue of a project with a daemon, which the daemon does not record yet, is answered a snapshot
// that is configured with a null state, and a delta with the state once a phase row and its notify
// land.
func TestAnIssuesLegionLiveViewOfAnIssueTheDaemonDoesNotRecordAnswersNullThenItsState(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	clock := newStillHubClock()
	served.deliveryHub.clock = clock
	site := newLegionLiveSite("A", handler, served, clock.Advance)
	seedLegionProjects(t, handler, "LIVE")
	nameLegionDaemon(t, handler, "LIVE", "http://legion-live.internal:13370")
	key := seedLegionIssue(t, database, "LIVE", 5, "An issue the daemon has not recorded", "a", nil, "")
	read := &wireLegionRead{At: time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC), OK: true}
	seedLegionRead(t, database, "LIVE", read.At, "")

	page, err := openMeasuredLegionPage(ctx, site, key, legionIssueBody{configured: true, read: read})
	if err != nil {
		t.Fatal(err)
	}
	// The listener must be subscribed and its initial recompute complete before the store.
	if err := site.connected(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if err := site.settle(ctx); err != nil {
		t.Fatal(err)
	}

	phased := read.At.Add(time.Minute)
	seedLegionObservation(t, database, "LIVE", key, legion.FieldPhase, `"planning"`, phased)
	from := site.mark()
	if err := site.announce(ctx, "LIVE"); err != nil {
		t.Fatal(err)
	}
	stored := time.Now()
	if err := site.notified(ctx, from, legion.StateChannel, "LIVE"); err != nil {
		t.Fatal(err)
	}
	if err := site.settle(ctx); err != nil {
		t.Fatal(err)
	}
	var readings bytes.Buffer
	t.Cleanup(func() { t.Log(readings.String()) })
	if err := page.delta(ctx, &readings, stored, legionIssueBody{configured: true, read: read, state: &legionIssueWant{
		phase: "planning", since: phased, roles: []wireLegionRole{}, blockedBy: []string{},
	}}, "state"); err != nil {
		t.Fatal(err)
	}
}
