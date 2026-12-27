package api

import (
	"slices"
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

func TestLimitedMemberIsRefusedDeliveryLiveViewsAndGetsNoFreshnessFrame(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const alice = "alice@example.com"
	const bob = "bob@example.com"
	seedPeople(t, database, alice, bob)
	clock := clocktest.New(noonToday())
	source := agentstream.NewMemory()
	const replay = `{"v":1,"kind":"replay","text":"allowed"}`
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, clock: clock, agentStream: source,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	hub := rig.hubOnClock(clock)
	issue := createPlainIssue(t, rig.handler, "OPEN")
	seedMember(t, database, rig.served.deps, bob, "restricted", "OPEN")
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

	at := clock.Now()
	views := []struct {
		sub  string
		view DeliveryLiveView
	}{
		{sub: "timeline", view: timelineRange(clock.Now().Add(-48*time.Hour), clock.Now(), "")},
		{sub: "measures", view: measuresRange(clock.Now().Add(-48*time.Hour), clock.Now(), "")},
		{sub: "pipeline", view: livePipelineView(&at)},
	}

	full := rig.dialBuild(t, "dev", asUser(alice))
	for i, item := range views {
		full.send(t, deliverySubscribe(item.sub, item.view))
		full.snapshot(t, item.sub)
		if i > 0 {
			full.next(t, "alice initial verdict after "+item.sub)
		}
		hub.settleConnected(t)
	}

	limited := rig.dialBuild(t, "dev", asUser(bob))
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
	frame := full.next(t, "full member freshness frame")
	if _, ok := frame.(DeliveryLiveFreshness); !ok {
		t.Fatalf("full member frame = %+v, want DeliveryLiveFreshness", frame)
	}
	hub.waitFreshnessHeard(t, "hub heard reconcile error", func(heard deliveryFreshnessHeard) bool {
		return heard.lastError != nil && *heard.lastError == "GitHub answered 502"
	})
	sendMarker(t, limited)
}

func TestOpenDeliveryLiveViewsEndWhenReaderBecomesLimited(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const alice = "alice@example.com"
	const bob = "bob@example.com"
	seedPeople(t, database, alice, bob)
	notices := newNoticeHub(database)
	clock := clocktest.New(noonToday())
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, clock: clock,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	hub := rig.hubOnClock(clock)
	issue := createPlainIssue(t, rig.handler, "OPEN")
	accessWrite(t, database, "grant bob OPEN", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, rig.served.deps.Events, "OPEN", access.PrincipalPerson, bob, model.BrowserActor(alice))
		return err
	})
	seedHubSettings(t, database)
	nameLegionDaemon(t, rig.handler, "OPEN", "http://legion-open.internal:13370")
	seedLegionObservation(t, database, "OPEN", issue, legion.FieldPhase, `"admitted"`, clock.Now().Add(-time.Hour))
	pr := hubPR(1, clock.Now().Add(-2*time.Hour))
	pr.IssueKey = &issue
	upsertPR(t, database, pr)
	notices.run(t)

	at := clock.Now()
	views := []struct {
		sub  string
		view DeliveryLiveView
	}{
		{sub: "timeline", view: timelineRange(clock.Now().Add(-48*time.Hour), clock.Now(), "")},
		{sub: "measures", view: measuresRange(clock.Now().Add(-48*time.Hour), clock.Now(), "")},
		{sub: "pipeline", view: livePipelineView(&at)},
	}

	full := rig.dialBuild(t, "dev", asUser(alice))
	turning := rig.dialBuild(t, "dev", asUser(bob))
	for i, item := range views {
		full.send(t, deliverySubscribe(item.sub, item.view))
		full.snapshot(t, item.sub)
		if i > 0 {
			full.next(t, "alice verdict after "+item.sub)
		}
		hub.settleConnected(t)
		hub.settlePastQuiet(t)
		turning.send(t, deliverySubscribe(item.sub, item.view))
		turning.snapshot(t, item.sub)
		turning.next(t, "bob verdict after "+item.sub)
	}
	turning.send(t, deliverySubscribe("board", legionView("OPEN")))
	turning.snapshot(t, "board")
	turning.next(t, "bob verdict after board")
	hub.settlePastQuiet(t)

	epoch := rig.served.socketAccess.Epoch()
	accessWrite(t, database, "make bob restricted", func(tx pgx.Tx) error {
		_, err := access.SetMemberKind(t.Context(), tx, bob, model.MemberRestricted, noWaitRestriction)
		return err
	})
	testwait.Receive(t, "access notice for bob becoming restricted", epoch)
	turning.refusals(t, apicode.RestrictedMember.V1Name(), "timeline", "measures", "pipeline")

	second := hubPR(2, clock.Now().Add(-time.Hour))
	second.IssueKey = &issue
	upsertPR(t, database, second)
	hub.passQuiet(t)
	var sawDelta bool
	for !sawDelta {
		frame := full.next(t, "full member delta after bob became restricted")
		switch got := frame.(type) {
		case DeliveryLiveFreshness:
		case DeliveryLiveDelta:
			if got.Sub == "timeline" && slices.Contains(liveUpsertIDs(t, got, "prs"), "acme/widgets#2") {
				sawDelta = true
			}
		}
	}

	if err := delivery.RecordReconcileError(t.Context(), database.Pool, "GitHub answered 503"); err != nil {
		t.Fatalf("record reconcile error after bob became restricted: %v", err)
	}
	hub.waitFreshnessHeard(t, "hub heard 503 error", func(heard deliveryFreshnessHeard) bool {
		return heard.lastError != nil && *heard.lastError == "GitHub answered 503"
	})

	obsAt := clock.Now()
	seedLegionObservation(t, database, "OPEN", issue, legion.FieldPhase, `"implementing"`, obsAt)
	notifyChannel(t, database, legion.StateChannel, "OPEN")
	clock.AwaitArmedAt(t, "hub timer for bob's legion board recompute", obsAt.Add(viewQuiet))
	clock.Advance(viewQuiet)
	for {
		frame := turning.next(t, "bob legion board update after becoming restricted")
		if _, ok := frame.(DeliveryLiveFreshness); ok {
			t.Fatalf("limited member received a delivery freshness frame: %+v", frame)
		}
		switch got := frame.(type) {
		case DeliveryLiveSnapshot:
			if got.Sub == "board" {
				sendMarker(t, turning)
				return
			}
		case DeliveryLiveDelta:
			if got.Sub == "board" {
				sendMarker(t, turning)
				return
			}
		default:
			t.Fatalf("unexpected frame for limited member: %+v", frame)
		}
	}
}
