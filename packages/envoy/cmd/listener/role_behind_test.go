//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolelease"
)

type cameBackRig struct {
	*sidesRig
	sender string
	older  contracts.Envelope
}

func (r *sidesRig) lastInLog(t *testing.T) uint64 {
	t.Helper()
	info, err := r.harness.client.JS().StreamInfo(bus.Stream, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatal(err)
	}
	return info.State.LastSeq
}

func (r *sidesRig) comesBack(t *testing.T, place uint64) {
	t.Helper()
	r.moves(t, placedAt(onListener(), rolelease.Place{Number: place, At: time.Now()}))
	r.awaitWayBack(t)
}

func (r *sidesRig) awaitWayBack(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the listener to read that it serves the group again", func() bool {
		return r.deps.sides.of(sidesRole).listener() && r.deps.sides.place(sidesRole).Number != 0
	})
}

// newCameBackRig has a group that went to the role service and came back, a live holder, and one message that the
// mover put into the role's default lane. The lane is held until the test calls gives.
func newCameBackRig(t *testing.T) (rig *cameBackRig, gives func()) {
	t.Helper()
	rig = &cameBackRig{sidesRig: newSidesRig(t, onListener(sidesSmall), onListener())}
	holder := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.sender = rig.register(t, sidesOther, "epoch-1", "INFRA")
	rig.takes(t, holder, sidesHolder, sidesRole)
	rig.awaitHandoverIdle(t, sidesRole)
	rig.moves(t, onService())
	rig.comesBack(t, rig.lastInLog(t))
	release, held := rig.deps.delivery.roleKeepDrains.hold(testwait.Context(t), sidesRole)
	if !held {
		t.Fatal("UNKNOWN: the role's lanes are not held")
	}
	gives = sync.OnceFunc(release)
	t.Cleanup(gives)
	rig.older = rig.keepAtListener(t, "older")
	return rig, gives
}

func (r *cameBackRig) requireHolderGets(t *testing.T, want int) {
	t.Helper()
	got := r.storedFor(t, sidesHolder)
	if len(got) != want || want > 0 && got[0].EventID != r.older.EventID {
		t.Errorf("the holder gets %+v, want %d messages and first the older one, %s", got, want, r.older.EventID)
	}
}

func TestAfterAWayBackANewerMessageOfARoleComesAfterTheOlderOnesThatWait(t *testing.T) {
	t.Parallel()
	const newer = "the newer text"
	publish := func(t *testing.T, rig *cameBackRig, fields map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		sent := map[string]any{"topic": contracts.RoleTopicPrefix + sidesRole, "source_session": sidesOther, "message": newer, "idempotency_key": "newer"}
		for name, value := range fields {
			sent[name] = value
		}
		body, err := json.Marshal(sent)
		if err != nil {
			t.Fatal(err)
		}
		return rig.call(t, http.MethodPost, rig.sender, "/v1/messages/publish", string(body))
	}
	for _, row := range []struct {
		name string
		send func(t *testing.T, rig *cameBackRig)
	}{
		{"a send", func(t *testing.T, rig *cameBackRig) {
			requireStatus(t, publish(t, rig, nil), http.StatusOK, "the newer send")
		}},
		{"a send with a time of its own to be kept", func(t *testing.T, rig *cameBackRig) {
			requireStatus(t, publish(t, rig, map[string]any{"keep_for": "2h"}), http.StatusOK, "the newer send")
		}},
		{"a send that is not to be kept", func(t *testing.T, rig *cameBackRig) {
			requireStatus(t, publish(t, rig, map[string]any{"keep": false}), http.StatusOK, "the newer send")
		}},
		{"a send of Dispatch for the role", func(t *testing.T, rig *cameBackRig) {
			answer := inventoryMessageCall(t, rig.mux, "send", map[string]any{
				"target_session": sidesHolder, "source": "dispatch", "role": sidesRole, "message": newer, "idempotency_key": "newer",
			}, true, listenerListedSubject)
			requireStatus(t, answer, http.StatusAccepted, "the newer send of Dispatch")
		}},
		{"a message that a program publishes on the role's topic", func(t *testing.T, rig *cameBackRig) {
			delivery := rig.harness.config
			delivery.sides, delivery.roleLaneElsewhere, delivery.roleKeepDrains = rig.deps.sides, rig.deps.delivery.roleLaneElsewhere, rig.deps.delivery.roleKeepDrains
			delivery.forwardRole = rig.deps.delivery.forwardRole
			lane, conn := wireTestRoleForwarder(t, delivery), rig.harness.client.Connection()
			if _, err := conn.Subscribe(contracts.RoleTopicPrefix+">", coreTestHandler(t, lane)); err != nil {
				t.Fatal(err)
			}
			if err := conn.Flush(); err != nil {
				t.Fatal(err)
			}
			item := passEnvelope(sidesRole, "agent", sidesOther, "newer", newer)
			if err := rig.admin.Publish(contracts.RoleTopicPrefix+sidesRole, marshalListenerEnvelope(t, item)); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, gives := newCameBackRig(t)
			row.send(t, rig)
			testwait.Eventually(t, "the newer message to lie in the role's default lane", func() bool {
				return len(storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(sidesRole))) == 2
			})
			rig.requireHolderGets(t, 0)
			gives()
			sweepOnce(testwait.Context(t), *rig.deps.delivery)
			rig.awaitHandoverIdle(t, sidesRole)
			rig.requireHolderGets(t, 2)
			requireStatus(t, publish(t, rig, map[string]any{"message": "after them", "idempotency_key": "after"}), http.StatusOK, "a send once the lane is empty")
			if copies := len(storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(sidesRole))); copies != 2 {
				t.Errorf("the lane holds %d messages, want the two from before: it was seen empty", copies)
			}
		})
	}
}

func TestAfterAWayBackAnEdgeListenerHoldsASendForTheOlderMessageAndSendsBeforeItsTimeEnds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		ends func(t *testing.T, rig *cameBackRig, edge *sidesRig, gives func())
		gets int
	}{
		{"the older message goes out", func(t *testing.T, rig *cameBackRig, _ *sidesRig, gives func()) {
			gives()
			sweepOnce(testwait.Context(t), *rig.deps.delivery)
			rig.awaitHandoverIdle(t, sidesRole)
		}, 2},
		{"the older message waits on", func(t *testing.T, _ *cameBackRig, edge *sidesRig, _ func()) {
			edge.deps.clk().(interface{ Advance(time.Duration) }).Advance(publishDeliveryWindow - edgeOlderWait)
		}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, gives := newCameBackRig(t)
			edge := rig.edgeBeside(t, "INFRA")
			edge.awaitWayBack(t)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- edge.publish(t, rig.sender, sidesOther, sidesRole, "newer") }()
			testwait.Idle(t, 5*publishRetryPause, "several looks of the edge listener at the older message")
			rig.requireHolderGets(t, 0)
			row.ends(t, rig, edge, gives)
			requireStatus(t, testwait.Receive(t, "the edge listener to answer the send", answered), http.StatusOK, "the newer send at the edge listener")
			if got := rig.storedFor(t, sidesHolder); len(got) != row.gets || row.gets == 2 && got[0].EventID != rig.older.EventID {
				t.Errorf("the holder gets %+v, want %d messages and the older one, %s, first if it went out", got, row.gets, rig.older.EventID)
			}
		})
	}
}

func TestTheListenerGivesTheLanesOutAsSoonAsItReadsThatAGroupCameBack(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onListener())
	holder := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.register(t, sidesOther, "epoch-1", "INFRA")
	rig.takes(t, holder, sidesHolder, sidesRole)
	rig.awaitHandoverIdle(t, sidesRole)
	ctx, stop := context.WithCancel(testwait.Context(t))
	sweeps, walks := startKeptRoleSweep(ctx, *rig.deps.delivery), startKeptRoleWalks(ctx, *rig.deps.delivery, 1000*time.Hour, 0)
	t.Cleanup(func() { stop(); <-sweeps; <-walks })
	rig.moves(t, onService())
	testwait.Eventually(t, "the listener to read that the service serves the group", func() bool { return rig.deps.sides.of(sidesRole).service() })
	place := rig.lastInLog(t)
	item := passEnvelope(sidesRole, "agent", sidesOther, "carried", "what the mover brought back")
	if _, err := rig.harness.client.JS().Publish(bus.KeptRoleSubject(sidesRole), marshalListenerEnvelope(t, item)); err != nil {
		t.Fatal(err)
	}
	rig.comesBack(t, place)
	testwait.Eventually(t, "the holder to get the message without a walk that comes due", func() bool { return len(rig.storedFor(t, sidesHolder)) == 1 })
}
