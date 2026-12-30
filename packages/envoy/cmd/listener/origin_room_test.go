package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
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
				return fixedIDs(formsEnvelope(t, routed(t, issueEvent("ROOM", "comment.created", comment("ROOM-1", body)), row.topic, eventID)), eventID)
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
				answer := client.WindowUntil(nil).PublishStoredAsync(row.on, item, row.msgID(item))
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
	fields := map[string]any{"target_session": target, "source": "dispatch", "role": role, "keep_for": "2h"}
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

func TestAKeyedSendWithAProjectLeavesItsRoomForTheOriginHeader(t *testing.T) {
	t.Parallel()
	const project, target, key, limit = "INFRA", "ses_room_project", "room-project-key", sizedCap + native.OriginHeaderRoomBytes
	rig := newSenderLimitRig(t, bus.WithMaxPayloadCap(limit))
	useDispatchPrincipal(rig.deps, sizedPrincipal)
	rig.live(t, target, nil)
	client := rig.harness.client
	agent, on := contracts.LegacyAgentSubject(target), formSubject(t, project, target)
	fields := map[string]any{"target_session": target, "source": "dispatch", "project": project, "idempotency_key": key}
	send := func(length int) *httptest.ResponseRecorder {
		sent := maps.Clone(fields)
		sent["message"] = sizedPayload(length)
		return inventoryMessageCall(t, rig.mux, "send", sent, true, sizedPrincipal)
	}
	const calibration = 300
	sample := contracts.AgentSendEnvelope(target, key, listenerMessage(listenerwire.MessageBody{Source: "dispatch", Message: sizedPayload(calibration)}, contracts.ExpectsReplyUnset))
	sample.Topic = contracts.AgentSubject(project, target)
	data := len(marshalListenerEnvelope(t, sample))
	header := inventoryMessageBytes(&natsgo.Msg{Header: natsgo.Header{natsgo.MsgIdHdr: []string{bus.KeyedMsgID(sample, agent)}}})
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
	if got, want := stored.Header.Get(natsgo.MsgIdHdr), bus.KeyedMsgID(storedItem, agent); got != want {
		t.Errorf("the copy's message id is %q, want %q", got, want)
	}
	if taken := storedBytes(stored.Header, stored.Data); taken+native.OriginHeaderRoomBytes != limit {
		t.Errorf("the stored copy takes %d bytes of %d, want it to leave exactly %d free", taken, limit, native.OriginHeaderRoomBytes)
	}
}

func TestARoleHoldersCopyLeavesRoomAfterItsEpochAndForwardKey(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"send", "publish"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			const role, target, limit = "holder-room", "ses_holder_room", sizedCap + native.OriginHeaderRoomBytes
			rig := newSenderLimitRig(t, bus.WithMaxPayloadCap(limit))
			useDispatchPrincipal(rig.deps, sizedPrincipal)
			rig.deps.confirmed = newConfirmedRecord(t)
			claimRoleFor(t, rig.deps.registry, rig.deps.sessions, target, role, nil)
			roles, err := rig.harness.client.JS().KeyValue(bus.RoleClaimBucket)
			if err != nil {
				t.Fatal(err)
			}
			entry, err := roles.Get(role)
			if err != nil {
				t.Fatal(err)
			}
			var claim store.RoleClaim
			if err := json.Unmarshal(entry.Value(), &claim); err != nil {
				t.Fatal(err)
			}
			claim.GrantID = "9223372036854775807-" + strings.Repeat("a", 32)
			claim.BoundEpoch, claim.BoundGrantID = math.MaxInt64, claim.GrantID
			body, err := json.Marshal(claim)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := roles.Update(role, body, entry.Revision()); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the holder's widest epoch", func() bool {
				held, epoch, err := readRoleClaimHolder(t.Context(), *rig.deps.delivery, role)
				return err == nil && held == target && epoch == math.MaxInt64
			})
			fields := map[string]any{"source": "dispatch", "message": "calibration", "idempotency_key": "calibration"}
			if route == "send" {
				fields["target_session"], fields["role"] = target, role
			} else {
				fields["topic"], fields["keep_for"] = contracts.RoleTopicPrefix+role, "1h"
			}
			send := func(length int, key string) *httptest.ResponseRecorder {
				request := maps.Clone(fields)
				request["message"], request["idempotency_key"] = sizedPayload(length), key
				return inventoryMessageCall(t, rig.mux, route, request, true, sizedPrincipal)
			}
			const calibration = 300
			if answer := send(calibration, "calibration"); answer.Code != http.StatusOK {
				t.Fatalf("calibration: %d %s", answer.Code, answer.Body.String())
			}
			subject := contracts.LegacyAgentSubject(target)
			stored := inventoryLastStored(t, rig.harness.client, subject)
			var forwarded contracts.Envelope
			if err := json.Unmarshal(stored.Data, &forwarded); err != nil || forwarded.HolderEpoch == nil || *forwarded.HolderEpoch != math.MaxInt64 {
				t.Fatalf("calibration did not store the widest epoch: %s (%v)", stored.Data, err)
			}
			measured := inventoryMessageBytes(&natsgo.Msg{Data: stored.Data, Header: natsgo.Header{natsgo.MsgIdHdr: stored.Header.Values(natsgo.MsgIdHdr)}})
			atRoom := calibration + limit - native.OriginHeaderRoomBytes - measured
			before := inventoryStoredCount(t, rig.harness.client, ">")
			answer := send(atRoom+1, "one-too-big")
			if answer.Code != http.StatusRequestEntityTooLarge || !strings.Contains(answer.Body.String(), fmt.Sprintf("a message of %d bytes", limit-native.OriginHeaderRoomBytes+1)) {
				t.Fatalf("one byte past the room: %d %s", answer.Code, answer.Body.String())
			}
			if after := inventoryStoredCount(t, rig.harness.client, ">"); after != before {
				t.Fatalf("oversized %s stored %d messages", route, after-before)
			}
			if answer := send(atRoom, "fits-at-end"); answer.Code != http.StatusOK {
				t.Fatalf("exact room: %d %s", answer.Code, answer.Body.String())
			}
			stored = inventoryLastStored(t, rig.harness.client, subject)
			measured = inventoryMessageBytes(&natsgo.Msg{Data: stored.Data, Header: natsgo.Header{natsgo.MsgIdHdr: stored.Header.Values(natsgo.MsgIdHdr)}})
			if measured != limit-native.OriginHeaderRoomBytes {
				t.Fatalf("stored %s takes %d bytes, want %d and exactly 8 KiB free", route, measured, limit-native.OriginHeaderRoomBytes)
			}
		})
	}
}
