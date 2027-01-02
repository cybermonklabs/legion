package main

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func observeCustodyAsks(t *testing.T, client *bus.Client) *atomic.Int64 {
	t.Helper()
	asked := new(atomic.Int64)
	sub, err := client.Conn.Subscribe(bus.ControllerDeliveryServicePrefix+bus.ControllerHistoricalMailOperation, func(*nats.Msg) { asked.Add(1) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	return asked
}

// TestAClasslessEnvelopeOfDispatchsThatTheRoleServiceHandsOverTakesTheHistoricalRule hands over Dispatch
// envelopes that name no delivery class, as releases of Dispatch before the class wrote them. An event
// that the legacy rule of role copies classes is kept with its class. A copy for a controller that the
// rule cannot class is kept on the controller's lane, where the drain gives it to Dispatch's custody.
// A copy for a role that is no controller goes to its live holder as a deliberate copy, as Envoy
// delivered it before the class. None is answered 503, which the role service would retry until its
// message ends. A live send of Dispatch's with no class is still answered 503, with the code
// listenerwire.CodeControllerDeliveryClassRequired, so that Dispatch's outbox sends it again with a class.
func TestAClasslessEnvelopeOfDispatchsThatTheRoleServiceHandsOverTakesTheHistoricalRule(t *testing.T) {
	t.Parallel()
	t.Run("an event that the legacy rule classes is kept as routine", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		item := passEnvelope(passRole, "dispatch", "", "dispatch.event."+id.New(), "an issue's event")
		item.EventID, item.SourceEventID = "dispatch-4711", "4711"
		item.Payload = `{"id":4711,"type":"issue.updated","notify":true,"actor":{"kind":"user","id":"alice"},"payload":{}}`
		rig.send(t, passOf(t, passDispatch(), item)).require(t, "the classless event", http.StatusAccepted)
		kept := rig.keptCopies(t, passRole)
		if len(kept) != 1 || kept[0].EventID != item.EventID || kept[0].ControllerDelivery != contracts.ControllerDeliveryRoutine {
			t.Fatalf("the role's kept lane holds %+v, want the event once with the routine class", kept)
		}
	})
	t.Run("a copy for a controller that the rule cannot class goes to custody", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		asks := observeCustodyAsks(t, rig.harness.client)
		item := historicalRoleFixture(contracts.ControllerRoleToken("infra"))
		rig.send(t, passOf(t, passDispatch(), item)).require(t, "the unclassified copy", http.StatusAccepted)
		testwait.Eventually(t, "the drain to ask Dispatch's custody for the kept copy", func() bool { return asks.Load() > 0 })
	})
	t.Run("a copy for a role that is no controller goes to its live holder", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		rig.claimed(t, passHolder, passRole, "INFRA")
		item := passEvent(passRole)
		item.ControllerDelivery = ""
		rig.send(t, passOf(t, passDispatch(), item)).require(t, "the unclassified copy for the live holder", http.StatusOK)
		forwarded := rig.one(t, contracts.LegacyAgentSubject(passHolder))
		if forwarded.EventID != item.EventID || forwarded.DispatchDeliveryClass() != contracts.ControllerDeliveryDeliberate {
			t.Fatalf("the holder was sent %+v, want the event once as a deliberate copy", forwarded)
		}
		if kept := rig.keptCopies(t, passRole); len(kept) != 0 {
			t.Fatalf("the role's kept lane holds %+v, want nothing", kept)
		}
	})
	t.Run("a live send of Dispatch's with no class is answered 503", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		post := passPost(passRole)
		post.ControllerDelivery = ""
		answer := rig.routeAsDispatch(t, post).require(t, "the live classless post", http.StatusServiceUnavailable)
		if answer.retryAfterMS != 1000 || answer.refusal.Code != listenerwire.CodeControllerDeliveryClassRequired {
			t.Fatalf("the live classless post was answered %s with a retry after %d ms, want 1000 and the code %s",
				answer.body, answer.retryAfterMS, listenerwire.CodeControllerDeliveryClassRequired)
		}
	})
}
