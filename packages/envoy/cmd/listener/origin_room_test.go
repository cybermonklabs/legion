package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestACopyAtItsRoomNamesItsFirstSubjectAfterEachOfTwoReplacements has Dispatch store a message that leaves
// exactly native.OriginHeaderRoomBytes free, and a small copy behind it, for a session that is replaced
// twice before anybody reads them. Each copy that the listener stores on the way must name the subject that
// Dispatch published on, and the last session gets each message once and whole. The last session has the
// longest id, so its copy needs more of the room than the one before it.
func TestACopyAtItsRoomNamesItsFirstSubjectAfterEachOfTwoReplacements(t *testing.T) {
	t.Parallel()
	const a, b, c, role = "ses_room_a", "ses_room_b", "ses_room_c_with_the_longest_id", "room-twice"
	toA, toB, toC, lane := contracts.LegacyAgentSubject(a), contracts.LegacyAgentSubject(b), contracts.LegacyAgentSubject(c), bus.KeptRoleSubject(role)
	for _, row := range []struct {
		name, topic, on string
		msgID           func(contracts.Envelope) string
		copies          []string
	}{
		{"a message to the session", toA, toA, bus.StoredMsgID, []string{toB, toC}},
		{"a message kept for the session's role", contracts.RoleTopicPrefix + role, lane, func(item contracts.Envelope) string {
			return bus.KeptAttemptMsgID(item.DedupeKey, role, 0)
		}, []string{toA, lane, toB, lane, toC}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCopiesRig(t)
			client := rig.harness.client
			rig.register(t, a, nil)

			event := func(eventID, body string) contracts.Envelope {
				return fixedIDs(formsEnvelope(t, deliberateFrame(t, routed(t, issueEvent("ROOM", "comment.created", comment("ROOM-1", body)), row.topic, eventID))), eventID)
			}
			sentBytes := func(item contracts.Envelope) int {
				return storedBytes(natsgo.Header{natsgo.ExpectedStreamHdr: {bus.Stream}, natsgo.MsgIdHdr: {row.msgID(item)}}, marshalListenerEnvelope(t, item))
			}
			limit := int(client.PayloadLimit())
			whole, small := event("dispatch-41", ""), event("dispatch-42", "")
			whole = event(whole.EventID, strings.Repeat("m", limit-native.OriginHeaderRoomBytes-sentBytes(whole)))
			small.Payload = model.StandInFrame(whole.Payload)

			messages, first := []contracts.Envelope{whole, small}, map[string]*natsgo.RawStreamMsg{}
			for _, item := range messages {
				answer := client.WindowUntil(nil).PublishStoredAsync(row.on, item, row.msgID(item), nil)
				if err := testwait.Receive(t, "the stream's answer to Dispatch's send of "+item.EventID, answer); err != nil {
					t.Fatalf("store %s on %s: %v", item.EventID, row.on, err)
				}
				first[item.EventID] = rawCopy(t, client, row.on, item.EventID)
			}
			if stored := first[whole.EventID]; storedBytes(stored.Header, stored.Data)+native.OriginHeaderRoomBytes != limit {
				t.Fatalf("UNKNOWN: the first copy takes %d bytes of %d, want it to leave exactly %d free", storedBytes(stored.Header, stored.Data), limit, native.OriginHeaderRoomBytes)
			}

			rig.claim(t, a, role, false)
			rig.awaitHandoverIdle(t, role)
			replace := func(previous, successor string) {
				t.Helper()
				rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
				rig.register(t, successor, nil)
				rig.claimReplacing(t, successor, role, previous, "")
				rig.awaitHandoverIdle(t, role)
			}
			replace(a, b)
			last := startCopiesStandIn(t, rig.url, c, answerDone)
			replace(b, c)

			payloads, received := map[string]string{whole.EventID: whole.Payload, small.EventID: small.Payload}, copiesReceived{}
			for _, frame := range receiveFrames(t, last, len(messages)) {
				received[frame.item.EventID]++
				if want := payloads[frame.item.EventID]; frame.item.Payload != want {
					t.Errorf("%s received %s with a payload of %d bytes, want the %d that Dispatch sent", c, frame.item.EventID, len(frame.item.Payload), len(want))
				}
			}
			rig.throughHandover(t, last, c, role, received)
			if want := (copiesReceived{whole.EventID: 1, small.EventID: 1}); !maps.Equal(received, want) {
				t.Errorf("%s received, by event id, %v, want %v", c, received, want)
			}

			for _, item := range messages {
				original := first[item.EventID]
				var copies []*natsgo.RawStreamMsg
				for _, subject := range []string{toA, toB, toC, lane} {
					for _, held := range rig.stored(t, subject) {
						if held.item.EventID != item.EventID || held.seq == original.Sequence {
							continue
						}
						raw, err := client.JS().GetMsg(bus.Stream, held.seq)
						if err != nil {
							t.Fatalf("read the copy at %d on %s: %v", held.seq, subject, err)
						}
						copies = append(copies, raw)
					}
				}
				slices.SortFunc(copies, func(x, y *natsgo.RawStreamMsg) int { return cmp.Compare(x.Sequence, y.Sequence) })
				var on []string
				for _, stored := range copies {
					on = append(on, stored.Subject)
					taken := storedBytes(stored.Header, stored.Data)
					what := fmt.Sprintf("copy %d of %s, on %s, of %d bytes, %d more than Dispatch's,", len(on), item.EventID, stored.Subject, taken, taken-storedBytes(original.Header, original.Data))
					t.Logf("%s carries Envoy-Origin-Subject %q", what, stored.Header[originWire])
					requireOrigin(t, what, stored.Header[originWire], row.on)
					var copied contracts.Envelope
					if err := json.Unmarshal(stored.Data, &copied); err != nil || copied.Payload != item.Payload {
						t.Errorf("%s has a payload of %d bytes (%v), want the %d that Dispatch sent", what, len(copied.Payload), err, len(item.Payload))
					}
				}
				if !slices.Equal(on, row.copies) {
					t.Errorf("the listener stored copies of %s on %v, want one on each of %v", item.EventID, on, row.copies)
				}
			}
		})
	}
}

// TestASendForARoleLeavesItsKeepRoomForTheOriginHeader has Dispatch ask the send route to keep two messages
// for a role. The one that leaves a byte less than native.OriginHeaderRoomBytes free is refused and stored
// nowhere. The one that leaves exactly that is stored whole, with the header that names the subject it was
// sent to.
func TestASendForARoleLeavesItsKeepRoomForTheOriginHeader(t *testing.T) {
	t.Parallel()
	const role, target, limit = "sized-send-keep", "ses_sized_target", sizedCap + native.OriginHeaderRoomBytes
	rig := newSenderLimitRig(t, bus.WithMaxPayloadCap(limit))
	useDispatchPrincipal(rig.deps, sizedPrincipal)
	rig.live(t, target, nil)
	client, to := rig.harness.client, contracts.LegacyAgentSubject(target)
	fields := map[string]any{"target_session": target, "source": "dispatch", "role": role, "keep_for": "2h", "controller_delivery": contracts.ControllerDeliveryDeliberate}
	send := func(length int) *httptest.ResponseRecorder {
		sent := maps.Clone(fields)
		sent["message"] = sizedPayload(length)
		return inventoryMessageCall(t, rig.mux, "send", sent, true, sizedPrincipal)
	}
	const calibration = 300
	data, header := inventoryEnvelopeBytes(t, "send", fields, sizedPayload(calibration))
	atRoom := calibration + limit - native.OriginHeaderRoomBytes - data - header

	before := inventoryStoredCount(t, client, ">")
	if refused := send(atRoom + 1); refused.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("a send one byte past the room is answered %d %.300s, want 413", refused.Code, refused.Body.String())
	} else {
		inventoryRequireSizeAnswer(t, refused, true, data+atRoom+1-calibration, header, to, limit)
	}
	if after := inventoryStoredCount(t, client, ">"); after != before {
		t.Errorf("the send one byte past the room stored %d messages, want none", after-before)
	}

	answer := send(atRoom)
	var sent, kept contracts.Envelope
	if err := json.Unmarshal(answer.Body.Bytes(), &sent); err != nil || answer.Code != http.StatusAccepted {
		t.Fatalf("a send that leaves the room is answered %d %.300s (%v), want 202", answer.Code, answer.Body.String(), err)
	}
	stored := rawCopy(t, client, bus.KeptRoleForSubject(2*time.Hour, role), sent.EventID)
	if err := json.Unmarshal(stored.Data, &kept); err != nil || kept.Payload != sizedPayload(atRoom) {
		t.Errorf("the send is kept with a payload of %d bytes (%v), want it whole at %d", len(kept.Payload), err, atRoom)
	}
	taken := storedBytes(stored.Header, stored.Data)
	t.Logf("the kept copy takes %d bytes, %d more than Dispatch's send counts", taken, taken-(data+atRoom-calibration+header))
	requireOrigin(t, "the kept copy", stored.Header[originWire], to)
	if lines := linesIn(rig.harness.logs.String(), originDroppedLine, nil); len(lines) != 0 {
		t.Errorf("the listener logged %v, want no line for a header left out", lines)
	}
	if got := counterValue(t, metricsBody(t, rig.harness), `envoy_origin_headers_dropped_total{path="keep",source="dispatch"}`); got > 0 {
		t.Errorf("the listener counts %d headers left out, want none", got)
	}
}

func storedIDOf(client *bus.Client, logical string) string {
	if client.UsesKeyedMessageIDs() {
		return "envoy.storage.v1." + strings.Repeat("a", 64)
	}
	return logical
}

func TestAKeyedSendWithAProjectLeavesItsRoomForTheOriginHeader(t *testing.T) {
	t.Parallel()
	withAndWithoutAMessageIDKey(t, testAKeyedSendWithAProjectLeavesItsRoomForTheOriginHeader)
}

func testAKeyedSendWithAProjectLeavesItsRoomForTheOriginHeader(t *testing.T, options ...bus.ConnectOption) {
	const project, target, key, limit = "INFRA", "ses_room_project", "room-project-key", sizedCap + native.OriginHeaderRoomBytes
	rig := newSenderLimitRig(t, append(options, bus.WithMaxPayloadCap(limit))...)
	useDispatchPrincipal(rig.deps, sizedPrincipal)
	rig.live(t, target, nil)
	client := rig.harness.client
	agent, on := contracts.LegacyAgentSubject(target), formSubject(t, project, target)
	fields := map[string]any{"target_session": target, "source": "dispatch", "project": project, "idempotency_key": key, "controller_delivery": contracts.ControllerDeliveryDeliberate}
	send := func(length int) *httptest.ResponseRecorder {
		sent := maps.Clone(fields)
		sent["message"] = sizedPayload(length)
		return inventoryMessageCall(t, rig.mux, "send", sent, true, sizedPrincipal)
	}
	const calibration = 300
	sample := contracts.AgentSendEnvelope(target, key, listenerMessage(listenerwire.MessageBody{Source: "dispatch", Message: sizedPayload(calibration)}, contracts.ExpectsReplyUnset))
	sample.Topic, sample.ControllerDelivery = contracts.AgentSubject(project, target), contracts.ControllerDeliveryDeliberate
	data := len(marshalListenerEnvelope(t, sample.ForBroker()))
	header := inventoryMessageBytes(&natsgo.Msg{Header: natsgo.Header{natsgo.MsgIdHdr: []string{storedIDOf(client, bus.KeyedMsgID(sample, agent))}}})
	atRoom := calibration + limit - native.OriginHeaderRoomBytes - data - header

	before := inventoryStoredCount(t, client, ">")
	if refused := send(atRoom + 1); refused.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("a send one byte past the room is answered %d %.300s, want 413", refused.Code, refused.Body.String())
	} else {
		inventoryRequireSizeAnswer(t, refused, true, data+atRoom+1-calibration, header, sample.Topic, limit)
	}
	if after := inventoryStoredCount(t, client, ">"); after != before {
		t.Errorf("the send one byte past the room stored %d messages, want none", after-before)
	}

	answer := send(atRoom)
	var sent, storedItem contracts.Envelope
	if err := json.Unmarshal(answer.Body.Bytes(), &sent); err != nil || answer.Code != http.StatusOK {
		t.Fatalf("a send that leaves the room is answered %d %.300s (%v), want 200", answer.Code, answer.Body.String(), err)
	}
	stored := rawCopy(t, client, on, sent.EventID)
	if err := json.Unmarshal(stored.Data, &storedItem); err != nil || storedItem.Payload != sizedPayload(atRoom) {
		t.Errorf("the send is stored with a payload of %d bytes (%v), want it whole at %d", len(storedItem.Payload), err, atRoom)
	}
	if got, want := stored.Header.Get(natsgo.MsgIdHdr), bus.KeyedMsgID(storedItem, agent); client.UsesKeyedMessageIDs() != bus.KeyedMessageID(got) || !client.UsesKeyedMessageIDs() && got != want {
		t.Errorf("the copy's message id is %q, want %q", got, want)
	}
	if again, err := client.PublishStoredAck(testwait.Context(t), on, storedItem, bus.KeyedMsgID(storedItem, agent)); err != nil || !again.Duplicate || again.Sequence != stored.Sequence {
		t.Errorf("the same message under its own id is answered %+v (%v), want a duplicate of the copy at %d", again, err, stored.Sequence)
	}
	if taken := storedBytes(stored.Header, stored.Data); taken+native.OriginHeaderRoomBytes != limit {
		t.Errorf("the stored copy takes %d bytes of %d, want it to leave exactly %d free", taken, limit, native.OriginHeaderRoomBytes)
	}
}

func bytesBesideOrigin(stored *natsgo.RawStreamMsg) int {
	header := maps.Clone(stored.Header)
	delete(header, originWire)
	delete(header, natsgo.ExpectedStreamHdr)
	return inventoryMessageBytes(&natsgo.Msg{Data: stored.Data, Header: header})
}

func TestARoleHoldersCopyLeavesRoomAfterWhatTheRouteAdds(t *testing.T) {
	t.Parallel()
	withAndWithoutAMessageIDKey(t, testARoleHoldersCopyLeavesRoomAfterWhatTheRouteAdds)
}

func testARoleHoldersCopyLeavesRoomAfterWhatTheRouteAdds(t *testing.T, options ...bus.ConnectOption) {
	for _, row := range []struct {
		name, route string
		fields      map[string]any
		added       func(contracts.Envelope, natsgo.Header) bool
	}{
		{"a send, its sender's stamp", "send", map[string]any{"source_session": "ses_room_sender"}, func(item contracts.Envelope, _ natsgo.Header) bool { return item.Sender != nil }},
		{"a send, its keep's headers", "send", map[string]any{"keep_for": "1h"}, func(_ contracts.Envelope, header natsgo.Header) bool { return header.Get(bus.KeptKeepForHeader) != "" }},
		{"a publish, its forward's key and headers", "publish", map[string]any{"keep_for": "1h"}, func(_ contracts.Envelope, header natsgo.Header) bool { return header.Get(bus.KeptKeepForHeader) != "" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role, target, limit = "holder-room", "ses_holder_room", sizedCap + native.OriginHeaderRoomBytes
			rig := newSenderLimitRig(t, append([]bus.ConnectOption{bus.WithMaxPayloadCap(limit)}, options...)...)
			useDispatchPrincipal(rig.deps, sizedPrincipal)
			rig.deps.confirmed = newConfirmedRecord(t)
			claimRoleFor(t, rig.deps.registry, rig.deps.sessions, target, role, nil)
			held, epoch, err := readRoleClaimHolder(t.Context(), *rig.deps.delivery, role)
			if err != nil || held != target || epoch == 0 {
				t.Fatalf("the role's claim names %q at epoch %d (%v), want %s at an epoch", held, epoch, err, target)
			}
			fields := map[string]any{"source": "dispatch", "controller_delivery": contracts.ControllerDeliveryDeliberate}
			if row.route == "send" {
				fields["target_session"], fields["role"] = target, role
			} else {
				fields["topic"] = contracts.RoleTopicPrefix + role
			}
			maps.Copy(fields, row.fields)
			send := func(length int, key string) *httptest.ResponseRecorder {
				request := maps.Clone(fields)
				request["message"], request["idempotency_key"] = sizedPayload(length), key
				return inventoryMessageCall(t, rig.mux, row.route, request, true, sizedPrincipal)
			}
			measuredCopy := func() int {
				t.Helper()
				stored := inventoryLastStored(t, rig.harness.client, contracts.LegacyAgentSubject(target))
				var item contracts.Envelope
				if err := json.Unmarshal(stored.Data, &item); err != nil || item.HolderEpoch == nil || uint64(*item.HolderEpoch) != epoch || !row.added(item, stored.Header) {
					t.Fatalf("the stored copy %s with headers %v (%v) lacks its holder's epoch %d or what this row adds", stored.Data, stored.Header, err, epoch)
				}
				return bytesBesideOrigin(stored)
			}
			const calibration = 300
			if answer := send(calibration, "calibration"); answer.Code != http.StatusOK {
				t.Fatalf("calibration: %d %s", answer.Code, answer.Body.String())
			}
			atRoom := calibration + limit - native.OriginHeaderRoomBytes - measuredCopy()
			before := inventoryStoredCount(t, rig.harness.client, ">")
			answer := send(atRoom+1, "one-too-big")
			if answer.Code != http.StatusRequestEntityTooLarge || !strings.Contains(answer.Body.String(), fmt.Sprintf("a message of %d bytes", limit-native.OriginHeaderRoomBytes+1)) {
				t.Fatalf("one byte past the room: %d %s", answer.Code, answer.Body.String())
			}
			if after := inventoryStoredCount(t, rig.harness.client, ">"); after != before {
				t.Fatalf("the refused %s stored %d messages", row.route, after-before)
			}
			if answer := send(atRoom, "fits-at-end"); answer.Code != http.StatusOK {
				t.Fatalf("exact room: %d %s", answer.Code, answer.Body.String())
			}
			if measured := measuredCopy(); measured != limit-native.OriginHeaderRoomBytes {
				t.Fatalf("the stored copy takes %d bytes, want %d and exactly 8 KiB free", measured, limit-native.OriginHeaderRoomBytes)
			}
		})
	}
}

type beforeSecondLeaderReadKV struct {
	natsgo.KeyValue
	leader bus.KeyValue
	key    string
	reads  *atomic.Int32
	before func()
}

func (kv beforeSecondLeaderReadKV) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if key == kv.key && kv.reads.Add(1) == 2 {
		kv.before()
	}
	return kv.leader.NewestFromLeader(ctx, key)
}

func TestASendsRoomCountsTheEpochItsHolderGainsWhileTheRouteReads(t *testing.T) {
	t.Parallel()
	const limit = sizedCap + native.OriginHeaderRoomBytes
	rig := newSenderLimitRig(t, bus.WithMaxPayloadCap(limit))
	useDispatchPrincipal(rig.deps, sizedPrincipal)
	client, registry, sessions := rig.harness.client, rig.deps.registry, rig.deps.sessions
	send := func(name string, length int) (string, *httptest.ResponseRecorder) {
		t.Helper()
		role, target := "gained-epoch-"+name, "ses_gained_epoch_"+name
		grantAsThePreviousBuild(t, client, role, target, holdingProcess)
		putRecord(t, client, target, session.SessionEntry{
			MachineID: "test-machine", SelfSubscribed: true, ClientInstanceID: holdingProcess,
			UpdatedAt: time.Now().Add(-(session.LiveWindow + 5*time.Minute)).UnixMilli(),
		})
		if held, epoch, err := readRoleClaimHolder(t.Context(), *rig.deps.delivery, role); err != nil || held != target || epoch != 0 {
			t.Fatalf("role %s's claim names %q at epoch %d (%v), want %s at none", role, held, epoch, err, target)
		}
		reads := &atomic.Int32{}
		var base bus.KeyValue
		swapRegistryRoleHandle(t, registry, func(current bus.KeyValue) bus.KeyValue {
			base = current
			return bus.NewKeyValue(beforeSecondLeaderReadKV{KeyValue: current.Legacy(), leader: current, key: role, reads: reads, before: func() {
				registerInstance(t, sessions, target, holdingProcess)
				if _, _, err := registry.SetRoleWithPrevious(testwait.Context(t), store.RoleClaimRequest{SessionID: target, MachineID: "test-machine", Role: role, ClientInstanceID: holdingProcess}); err != nil {
					t.Errorf("%s claims %s again: %v", target, role, err)
				}
			}}, current.WatchHandle(), current.Streams())
		})
		defer swapRegistryRoleHandle(t, registry, func(bus.KeyValue) bus.KeyValue { return base })
		answer := inventoryMessageCall(t, rig.mux, "send", map[string]any{
			"source": "dispatch", "target_session": target, "role": role, "keep_for": "1h", "controller_delivery": contracts.ControllerDeliveryDeliberate,
			"message": sizedPayload(length), "idempotency_key": "gained-epoch-key-" + name,
		}, true, sizedPrincipal)
		if reads.Load() < 2 {
			t.Fatalf("the send read %s's claim %d times, want again after it found its session not live: %d %.300s", role, reads.Load(), answer.Code, answer.Body.String())
		}
		return target, answer
	}
	taken := func(target string, answer *httptest.ResponseRecorder) int {
		t.Helper()
		if answer.Code != http.StatusOK {
			t.Fatalf("the send to %s is answered %d %.300s, want 200", target, answer.Code, answer.Body.String())
		}
		stored := inventoryLastStored(t, client, contracts.LegacyAgentSubject(target))
		var item contracts.Envelope
		if err := json.Unmarshal(stored.Data, &item); err != nil || item.HolderEpoch == nil {
			t.Fatalf("the copy stored for %s, %.300s (%v), names no epoch, want the one its holder gained", target, stored.Data, err)
		}
		return bytesBesideOrigin(stored)
	}
	const calibration = 300
	atRoom := calibration + limit - native.OriginHeaderRoomBytes - taken(send("a", calibration))
	target, answer := send("b", atRoom+1)
	if answer.Code != http.StatusRequestEntityTooLarge || !strings.Contains(answer.Body.String(), fmt.Sprintf("a message of %d bytes", limit-native.OriginHeaderRoomBytes+1)) {
		t.Errorf("a send one byte past the room is answered %d %.300s, want 413 with the epoch counted", answer.Code, answer.Body.String())
	}
	if stored := inventoryStoredCount(t, client, contracts.LegacyAgentSubject(target)); stored != 0 {
		t.Errorf("the send one byte past the room stored %d copies, want none", stored)
	}
	if got := taken(send("c", atRoom)); got != limit-native.OriginHeaderRoomBytes {
		t.Errorf("the stored copy takes %d bytes, want %d and exactly 8 KiB free", got, limit-native.OriginHeaderRoomBytes)
	}
}
