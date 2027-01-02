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
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolelease"
)

type cameBackRig struct {
	*sidesRig
	role   string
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

func newCameBackRig(t *testing.T, role string) (rig *cameBackRig, gives func()) {
	t.Helper()
	rig = &cameBackRig{role: role, sidesRig: newSidesRig(t, onListener(sidesSmall), onListener())}
	holder := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.sender = rig.register(t, sidesOther, "epoch-1", "INFRA")
	rig.takes(t, holder, sidesHolder, role)
	rig.awaitHandoverIdle(t, role)
	rig.moves(t, onService())
	rig.comesBack(t, rig.lastInLog(t))
	release, held := rig.deps.delivery.roleKeepDrains.hold(testwait.Context(t), role)
	if !held {
		t.Fatal("UNKNOWN: the role's lanes are not held")
	}
	gives = sync.OnceFunc(release)
	t.Cleanup(gives)
	rig.older = passEnvelope(role, "agent", sidesOther, "older", "a text that waits")
	if _, err := keepRoleMessage(*rig.deps.delivery, role, rig.older, bus.Keep{}); err != nil {
		t.Fatal(err)
	}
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
		sent := map[string]any{"topic": contracts.RoleTopicPrefix + rig.role, "source_session": sidesOther, "message": newer, "idempotency_key": "newer"}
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
			answer := inventoryMessageCall(t, rig.mux, "publish", map[string]any{
				"topic": contracts.RoleTopicPrefix + rig.role, "source_session": sidesOther, "message": newer, "idempotency_key": "newer", "keep_for": "2h",
			}, true, listenerListedSubject)
			requireStatus(t, answer, http.StatusOK, "the newer send")
		}},
		{"a send that is not to be kept", func(t *testing.T, rig *cameBackRig) {
			requireStatus(t, publish(t, rig, map[string]any{"keep": false}), http.StatusOK, "the newer send")
		}},
		{"a send of Dispatch for the role", func(t *testing.T, rig *cameBackRig) {
			answer := inventoryMessageCall(t, rig.mux, "send", map[string]any{
				"target_session": sidesHolder, "source": "dispatch", "role": rig.role, "message": newer, "idempotency_key": "newer",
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
			item := passEnvelope(rig.role, "agent", sidesOther, "newer", newer)
			if err := rig.admin.Publish(contracts.RoleTopicPrefix+rig.role, marshalListenerEnvelope(t, item)); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, gives := newCameBackRig(t, sidesPublic)
			row.send(t, rig)
			testwait.Eventually(t, "the newer message to lie in the role's default lane", func() bool {
				return len(storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(rig.role))) == 2
			})
			rig.requireHolderGets(t, 0)
			gives()
			sweepOnce(testwait.Context(t), *rig.deps.delivery)
			rig.awaitHandoverIdle(t, rig.role)
			rig.requireHolderGets(t, 2)
			requireStatus(t, publish(t, rig, map[string]any{"message": "after them", "idempotency_key": "after"}), http.StatusOK, "a send once the lane is empty")
			if copies := len(storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(rig.role))); copies != 2 {
				t.Errorf("the lane holds %d messages, want the two from before: it was seen empty", copies)
			}
		})
	}
}

func TestALaneThatWasEmptyAfterOneWayBackIsReadAgainAfterTheNextOne(t *testing.T) {
	t.Parallel()
	came := func(number uint64) keyAnswer {
		return keyAnswer{read: groupRead(roles.Group{Side: roles.GroupListener, Number: number, Place: rolelease.Place{Number: 40}})}
	}
	rig := newRouterRig(t, onSide(roles.GroupListener, 1), came(5))
	rig.lookAll(t)
	note, may := rig.olderMayWait(sidesRole)
	require.True(t, may)
	rig.emptied.Store(sidesRole, note)
	_, may = rig.olderMayWait(sidesRole)
	require.False(t, may)

	rig.says(bus.RoleGroupRest, came(9))
	rig.lookAll(t)
	_, may = rig.olderMayWait(sidesRole)
	require.True(t, may, "the log got nothing between the two ways back, so both have the same place")
}

func TestAfterAWayBackAMessageThatTheLogHoldsFromBeforeTheMoveIsStoredForItsHolderAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		first func(t *testing.T, rig *sidesRig, sender string) contracts.Envelope
		again func(t *testing.T, rig *sidesRig, sender string, first contracts.Envelope)
	}{
		{"the mover brings it back into the role's lane", func(t *testing.T, rig *sidesRig, _ string) contracts.Envelope {
			return rig.keepAtListener(t, "away")
		}, func(t *testing.T, rig *sidesRig, _ string, first contracts.Envelope) {
			if _, err := rig.deps.delivery.keepPublish(testwait.Context(t), bus.KeptRoleSubject(sidesRole), first, "the mover's copy of "+first.EventID, bus.Keep{}); err != nil {
				t.Fatal(err)
			}
		}},
		{"its sender sends it again", func(t *testing.T, rig *sidesRig, sender string) contracts.Envelope {
			requireStatus(t, rig.publish(t, sender, sidesOther, sidesRole, "away"), http.StatusOK, "the send before the move")
			return rig.storedFor(t, sidesHolder)[0]
		}, func(t *testing.T, rig *sidesRig, sender string, _ contracts.Envelope) {
			requireStatus(t, rig.publish(t, sender, sidesOther, sidesRole, "away"), http.StatusOK, "the send after the way back")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), onListener())
			holder, sender := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
			rig.takes(t, holder, sidesHolder, sidesRole)
			rig.awaitHandoverIdle(t, sidesRole)
			gives := func() {
				sweepOnce(testwait.Context(t), *rig.deps.delivery)
				rig.awaitHandoverIdle(t, sidesRole)
			}
			first := row.first(t, rig, sender)
			gives()
			before := rig.storedFor(t, sidesHolder)
			if len(before) != 1 || before[0].EventID != first.EventID {
				t.Fatalf("UNKNOWN: before the move the holder gets %+v, want %s alone", before, first.EventID)
			}
			rig.moves(t, onService())
			place := rig.lastInLog(t)
			rig.comesBack(t, place)
			row.again(t, rig, sender, first)
			gives()
			if got := rig.storedFor(t, sidesHolder); len(got) != 2 || got[1].DedupeKey != before[0].DedupeKey {
				t.Errorf("after the way back the holder gets %+v, want the message with the key %s once more", got, before[0].DedupeKey)
			}
			last, err := rig.harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(sidesHolder))
			if err != nil {
				t.Fatal(err)
			}
			if last.Sequence <= place {
				t.Errorf("the holder's newest message lies at %d, where the place says that it is done up to %d", last.Sequence, place)
			}
			gives()
			if got := rig.storedFor(t, sidesHolder); len(got) != 2 {
				t.Errorf("a second walk gives the holder %+v, want the two copies from before it", got)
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
			rig, gives := newCameBackRig(t, sidesRole)
			edge := rig.edgeBeside(t, "INFRA")
			edge.awaitWayBack(t)
			answered := make(chan *httptest.ResponseRecorder, 1)
			started := edge.harness.sessionClock.Now()
			go func() { answered <- edge.publish(t, rig.sender, sidesOther, sidesRole, "newer") }()
			edge.harness.sessionClock.AwaitArmedAt(t, "the edge send's delivery window", started.Add(publishDeliveryWindow))
			testwait.Span(t, 5*publishRetryPause, "the edge retries its older-message read at publishRetryPause while the lane stays held")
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
