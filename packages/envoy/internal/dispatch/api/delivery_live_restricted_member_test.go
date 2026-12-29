package api

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type namedLiveView struct {
	sub  string
	view DeliveryLiveView
}

func deploymentDeliveryViews(now time.Time) []namedLiveView {
	return []namedLiveView{
		{sub: "timeline", view: timelineRange(now.Add(-48*time.Hour), now, "")},
		{sub: "measures", view: measuresRange(now.Add(-48*time.Hour), now, "")},
		{sub: "pipeline", view: livePipelineView(&now)},
	}
}

func (c *socketClient) freshness(t *testing.T, what string) DeliveryLiveFreshness {
	t.Helper()
	frame := c.next(t, what)
	fresh, ok := frame.(DeliveryLiveFreshness)
	if !ok {
		t.Fatalf("frame = %+v, want %s", frame, what)
	}
	return fresh
}

func TestLimitedMemberIsRefusedDeliveryLiveViewsAndGetsNoFreshnessFrame(t *testing.T) {
	t.Parallel()
	const alice, bob = "alice@example.com", "bob@example.com"
	const replay = `{"v":1,"kind":"replay","text":"allowed"}`
	database := storetest.Open(t)
	seedPeople(t, database, alice, bob)
	clock := clocktest.New(noonToday())
	source := agentstream.NewMemory()
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, clock: clock, agentStream: source,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	hub := rig.hubOnClock(clock)
	issue := createPlainIssue(t, rig.handler, "OPEN")
	seedMember(t, database, rig.served.deps, bob, "full", "OPEN")
	if _, err := store.RecordSessionUse(t.Context(), database.Pool, store.SessionUse{
		Session: plannerSessionID, Person: bob, Project: "OPEN", Projects: []string{"OPEN"}, Broker: true,
	}); err != nil {
		t.Fatal(err)
	}
	source.SetReplay(plannerSessionID, agentstream.Frame(replay))
	seedHubSettings(t, database)
	nameLegionDaemon(t, rig.handler, "OPEN", "http://legion-open.internal:13370")
	seedLegionObservation(t, database, "OPEN", issue, legion.FieldPhase, `"admitted"`, clock.Now().Add(-time.Hour))
	pr := hubPR(1, clock.Now().Add(-time.Hour))
	pr.IssueKey = &issue
	upsertPR(t, database, pr)
	views := deploymentDeliveryViews(clock.Now())

	full := rig.dialBuild(t, "dev", asUser(alice))
	for i, item := range views {
		full.send(t, deliverySubscribe(item.sub, item.view))
		full.snapshot(t, item.sub)
		if i > 0 {
			full.freshness(t, "the full member's verdict after "+item.sub)
		}
		hub.settleConnected(t)
	}

	// GET /ws/live refuses a member who is limited already.
	limited := rig.dialBuild(t, "dev", asUser(bob))
	seedMember(t, database, rig.served.deps, bob, "restricted", "")
	rig.served.socketAccess.Invalidate()
	for _, item := range views {
		limited.send(t, deliverySubscribe(item.sub, item.view))
		limited.refusal(t, item.sub, apicode.RestrictedMember.V1Name())
	}

	since := eventHead(t, database)
	subscribeEvents(t, limited, "events", &since)
	publicEvent := seedEvents(t, database, issue, 1, 0)
	if got := nextEventID(t, limited, "events"); got != publicEvent {
		t.Fatalf("limited events frame = %d, want %d", got, publicEvent)
	}

	limited.subscribeAgent(t, "agent", plannerSessionID)
	limited.agentFrame(t, "agent", "responder")
	if got := limited.agentFrame(t, "agent", "replay"); got != replay {
		t.Fatalf("limited agent replay = %s, want %s", got, replay)
	}

	limited.send(t, deliverySubscribe("board", legionView("OPEN")))
	limited.snapshot(t, "board")
	limited.send(t, deliverySubscribe("issue", legionIssueSubscription(issue)))
	limited.snapshot(t, "issue")
	hub.settlePastQuiet(t)

	if err := delivery.RecordReconcileError(t.Context(), database.Pool, "GitHub answered 502"); err != nil {
		t.Fatalf("record reconcile error: %v", err)
	}
	full.freshness(t, "the full member's verdict after the reconcile error")
	hub.waitFreshnessHeard(t, "the hub to hear the reconcile error", func(heard deliveryFreshnessHeard) bool {
		return heard.lastError != nil && *heard.lastError == "GitHub answered 502"
	})
	sendMarker(t, limited)
}

func TestOpenDeliveryLiveViewsEndWhenReaderBecomesLimited(t *testing.T) {
	t.Parallel()
	const alice, bob = "alice@example.com", "bob@example.com"
	database := storetest.Open(t)
	seedPeople(t, database, alice, bob)
	notices := newNoticeHub(database)
	clock := clocktest.New(noonToday())
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, clock: clock,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	hub := rig.hubOnClock(clock)
	issue := createPlainIssue(t, rig.handler, "OPEN")
	seedMember(t, database, rig.served.deps, bob, "full", "OPEN")
	seedHubSettings(t, database)
	nameLegionDaemon(t, rig.handler, "OPEN", "http://legion-open.internal:13370")
	seedLegionObservation(t, database, "OPEN", issue, legion.FieldPhase, `"admitted"`, clock.Now().Add(-time.Hour))
	first := hubPR(1, clock.Now().Add(-2*time.Hour))
	first.IssueKey = &issue
	upsertPR(t, database, first)
	notices.run(t)

	full := rig.dialBuild(t, "dev", asUser(alice))
	turning := rig.dialBuild(t, "dev", asUser(bob))
	for i, item := range deploymentDeliveryViews(clock.Now()) {
		full.send(t, deliverySubscribe(item.sub, item.view))
		full.snapshot(t, item.sub)
		if i > 0 {
			full.freshness(t, "the full member's verdict after "+item.sub)
		}
		hub.settleConnected(t)
		hub.settlePastQuiet(t)
		turning.send(t, deliverySubscribe(item.sub, item.view))
		turning.snapshot(t, item.sub)
		turning.freshness(t, "bob's verdict after "+item.sub)
	}
	turning.send(t, deliverySubscribe("board", legionView("OPEN")))
	turning.snapshot(t, "board")
	turning.freshness(t, "bob's verdict after the board")
	hub.settlePastQuiet(t)

	epoch := rig.served.socketAccess.Epoch()
	accessWrite(t, database, "make bob restricted", func(tx pgx.Tx) error {
		_, err := access.SetMemberKind(t.Context(), tx, bob, model.MemberRestricted)
		return err
	})
	testwait.Receive(t, "the access notice for bob becoming restricted", epoch)
	turning.refusals(t, apicode.RestrictedMember.V1Name(), "timeline", "measures", "pipeline")

	second := hubPR(2, clock.Now().Add(-time.Hour))
	second.IssueKey = &issue
	upsertPR(t, database, second)
	hub.passQuiet(t)
	for sent := false; !sent; {
		delta, ok := full.next(t, "the full member's timeline delta after bob became restricted").(DeliveryLiveDelta)
		sent = ok && delta.Sub == "timeline" && slices.Contains(liveUpsertIDs(t, delta, "prs"), "acme/widgets#2")
	}

	if err := delivery.RecordReconcileError(t.Context(), database.Pool, "GitHub answered 503"); err != nil {
		t.Fatalf("record reconcile error after bob became restricted: %v", err)
	}
	hub.waitFreshnessHeard(t, "the hub to hear the second reconcile error", func(heard deliveryFreshnessHeard) bool {
		return heard.lastError != nil && *heard.lastError == "GitHub answered 503"
	})
	hub.settlePastQuiet(t)

	now := clock.Now()
	seedLegionObservation(t, database, "OPEN", issue, legion.FieldPhase, `"implementing"`, now)
	notifyChannel(t, database, legion.StateChannel, "OPEN")
	hub.clock.AwaitArmedAt(t, "the hub's timer for the board's recompute, due a quiet after the notification's mark", now.Add(viewQuiet))
	hub.clock.Advance(viewQuiet)
	turning.delta(t, "board")
	sendMarker(t, turning)
}

func TestQueuedFreshnessFrameIsDroppedWhenReaderBecomesLimited(t *testing.T) {
	t.Parallel()
	const alice, bob = "alice@example.com", "bob@example.com"
	const replay = `{"v":1,"kind":"replay","text":"allowed"}`
	const liveAgent = `{"v":1,"kind":"message","text":"still allowed"}`
	const secretError = "GitHub answered 502"
	database := storetest.Open(t)
	seedPeople(t, database, alice, bob)
	notices := newNoticeHub(database)
	clock := clocktest.New(noonToday())
	source := agentstream.NewMemory()
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, clock: clock, agentStream: source,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	hub := rig.hubOnClock(clock)
	writer := newIdleWriterHold(t)
	rig.served.liveWriterBeforePick = func(socket *liveSocket, takesStream bool) {
		if socket.caller.ID == bob {
			writer.beforePick(socket, takesStream)
		}
	}
	issue := createPlainIssue(t, rig.handler, "OPEN")
	seedMember(t, database, rig.served.deps, bob, "full", "OPEN")
	if _, err := store.RecordSessionUse(t.Context(), database.Pool, store.SessionUse{
		Session: plannerSessionID, Person: bob, Project: "OPEN", Projects: []string{"OPEN"}, Broker: true,
	}); err != nil {
		t.Fatal(err)
	}
	source.SetReplay(plannerSessionID, agentstream.Frame(replay))
	seedHubSettings(t, database)
	nameLegionDaemon(t, rig.handler, "OPEN", "http://legion-open.internal:13370")
	seedLegionObservation(t, database, "OPEN", issue, legion.FieldPhase, `"admitted"`, clock.Now().Add(-time.Hour))
	pr := hubPR(1, clock.Now().Add(-2*time.Hour))
	pr.IssueKey = &issue
	upsertPR(t, database, pr)
	notices.run(t)

	full := rig.dialBuild(t, "dev", asUser(alice))
	full.send(t, deliverySubscribe("timeline", timelineRange(clock.Now().Add(-48*time.Hour), clock.Now(), "")))
	full.snapshot(t, "timeline")
	hub.settleConnected(t)
	hub.settlePastQuiet(t)

	writer.holdNext()
	turning := rig.dialBuild(t, "dev", asUser(bob))
	writer.waitHeld(t)
	var bobSocket *liveSocket
	for _, socket := range rig.sockets(t, 2) {
		if socket.caller.ID == bob {
			bobSocket = socket
			break
		}
	}
	if bobSocket == nil {
		t.Fatal("did not find bob's live socket")
	}

	turning.send(t, deliverySubscribe("board", legionView("OPEN")))
	hub.settlePastQuiet(t)
	waitUntil(t, "bob's initial board snapshot and verdict queued", func() bool {
		return len(bobSocket.queue) == 2
	})
	writer.holdNext()
	writer.release()
	turning.snapshot(t, "board")
	turning.freshness(t, "bob's initial verdict while still a full member")
	writer.waitHeld(t)

	since := eventHead(t, database)
	sendEventsSubscribe(t, turning, "events", &since)
	waitUntil(t, "bob's initial events_start queued", func() bool {
		return len(bobSocket.stream) == 1
	})
	writer.holdNext()
	writer.release()
	eventsStart(t, turning, "events")
	writer.waitHeld(t)

	turning.subscribeAgent(t, "agent", plannerSessionID)
	waitUntil(t, "bob's initial agent responder and replay queued", func() bool {
		return len(bobSocket.stream) == 2
	})
	writer.holdNext()
	writer.release()
	turning.agentFrame(t, "agent", "responder")
	if got := turning.agentFrame(t, "agent", "replay"); got != replay {
		t.Fatalf("bob's agent replay = %s, want %s", got, replay)
	}
	writer.waitHeld(t)

	if err := delivery.RecordReconcileError(t.Context(), database.Pool, secretError); err != nil {
		t.Fatalf("record reconcile error: %v", err)
	}
	gotFull := full.freshness(t, "the full member's verdict after the reconcile error")
	if gotFull.Freshness.LastError == nil || *gotFull.Freshness.LastError != secretError {
		t.Fatalf("full member freshness last_error = %v, want %q", gotFull.Freshness.LastError, secretError)
	}
	hub.waitFreshnessHeard(t, "the hub to hear the reconcile error", func(heard deliveryFreshnessHeard) bool {
		return heard.lastError != nil && *heard.lastError == secretError
	})
	waitUntil(t, "the freshness frame queued on bob's held socket", func() bool {
		return len(bobSocket.queue) == 1
	})

	epoch := rig.served.socketAccess.Epoch()
	accessWrite(t, database, "make bob restricted", func(tx pgx.Tx) error {
		_, err := access.SetMemberKind(t.Context(), tx, bob, model.MemberRestricted)
		return err
	})
	testwait.Receive(t, "the access notice for bob becoming restricted", epoch)
	waitUntil(t, "the hub to refresh bob's board subscription as restricted", func() bool {
		hub.hub.mu.Lock()
		defer hub.hub.mu.Unlock()
		if hub.hub.generation == nil {
			return false
		}
		sub := hub.hub.generation.conns[bobSocket]["board"]
		return sub != nil && callerIsRestricted(sub.caller)
	})
	hub.settle(t)
	if queued := len(bobSocket.queue); queued != 1 {
		t.Fatalf("bob's socket holds %d queued frames before release, want only the queued freshness frame", queued)
	}

	writer.release()
	sendMarker(t, turning)

	now := clock.Now()
	seedLegionObservation(t, database, "OPEN", issue, legion.FieldPhase, `"implementing"`, now)
	notifyChannel(t, database, legion.StateChannel, "OPEN")
	hub.clock.AwaitArmedAt(t, "the hub's timer for the board's recompute, due a quiet after the notification's mark", now.Add(viewQuiet))
	hub.clock.Advance(viewQuiet)
	turning.delta(t, "board")

	publicEvent := seedEvents(t, database, issue, 1, 0)
	if got := nextEventID(t, turning, "events"); got != publicEvent {
		t.Fatalf("restricted events frame = %d, want %d", got, publicEvent)
	}

	source.Publish(plannerSessionID, agentstream.Frame(liveAgent))
	if got := turning.agentFrame(t, "agent", "frame"); got != liveAgent {
		t.Fatalf("restricted live agent frame = %s, want %s", got, liveAgent)
	}
	sendMarker(t, turning)
}

// TestALegionBoardIsReadForAReaderWhoStaysOnItsView: two full members share a board's view, and the one it was first read
// for becomes limited without a notice. The other's page is still sent the board's next change. Control: let runDue keep
// the reader of the view's first read, and that page is sent nothing more.
func TestALegionBoardIsReadForAReaderWhoStaysOnItsView(t *testing.T) {
	t.Parallel()
	const turning = "full@example.com"
	world := newHeldLegionIssue(t)
	world.subscribe(t, model.BrowserActor(turning), legionView("SEEN"))
	page := world.subscribe(t, model.BrowserActor("alice"), legionView("SEEN"))
	world.rig.waitFor(t, 0, "the listener's first connection", listenerConnected)
	settleLegionHub(t, world.rig)
	world.rig.hub.mu.Lock()
	views := len(world.rig.hub.generation.views)
	world.rig.hub.mu.Unlock()
	if views != 1 {
		t.Fatalf("the two pages hold %d views, want one that they share", views)
	}
	sentTo(page)

	seedMember(t, world.rig.database, world.rig.deps, turning, "restricted", "SEEN")
	for minute := range 3 {
		world.touch(t, 5+minute)
	}
	if sent := sentTo(page); !strings.Contains(sent, `"roles":["architect"]`) {
		t.Errorf("the page of the member who stayed is sent %q, want the board with its architect at work", sent)
	}
}
