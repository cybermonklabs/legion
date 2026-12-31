package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const transcriptDispatchPrincipal = "system:serviceaccount:dispatch:dispatch"

const transcriptCalibration = 300

func transcriptBaseHeader(msgID string, keep bus.Keep) natsgo.Header {
	header := natsgo.Header{}
	if msgID != "" {
		header.Set(natsgo.MsgIdHdr, msgID)
	}
	if keep.For > 0 {
		header.Set(bus.KeptKeepForHeader, keep.For.String())
		header.Set(bus.KeptKeepKeyHeader, keep.Key)
	}
	if !keep.Since.IsZero() {
		header.Set(bus.KeptSinceHeader, strconv.FormatInt(keep.Since.UnixMilli(), 10))
	}
	if keep.Receipts {
		header.Set(bus.KeptReceiptsHeader, "true")
	}
	if keep.Receipt.ID != "" {
		header.Set(bus.KeptReceiptIDHeader, keep.Receipt.ID)
		header.Set(bus.KeptReceiptKeyHeader, keep.Receipt.Key)
		header.Set(bus.KeptReceiptRoleHeader, keep.Receipt.Role)
	}
	return header
}

func transcriptStoredBytes(message bus.StoredMessage) int {
	return storedBytes(transcriptBaseHeader(message.MsgID, message.Keep), message.Data)
}

type transcriptRoute struct {
	rig        *senderLimitRig
	in         *transcriptInput
	path       string
	maxPayload int
}

func newTranscriptRoute(t *testing.T, in *transcriptInput, path string, dispatch bool) transcriptRoute {
	t.Helper()
	maxPayload := int64(transcriptCap)
	if dispatch {
		maxPayload += native.OriginHeaderRoomBytes
	}
	rig := newSenderLimitRig(t, bus.WithMaxPayloadCap(maxPayload))
	rig.deps.privateProjects = listedCopy()
	useDispatchPrincipal(rig.deps, transcriptDispatchPrincipal)
	rig.live(t, transcriptSender, nil)
	return transcriptRoute{rig: rig, in: in, path: path, maxPayload: int(maxPayload)}
}

func (route transcriptRoute) holdDrain(t *testing.T, role string) {
	t.Helper()
	release, held := route.rig.deps.delivery.roleKeepDrains.hold(testwait.Context(t), role)
	if !held {
		t.Fatalf("take role %s's drain guard", role)
	}
	t.Cleanup(release)
}

func (route transcriptRoute) send(t *testing.T, fields map[string]any, dispatch bool) limitedAnswer {
	t.Helper()
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	request := postJSON(route.path, string(body))
	if dispatch {
		request = request.WithContext(withVerifiedPrincipal(request.Context(), transcriptDispatchPrincipal))
	}
	return serveLimited(t, route.rig.mux, route.rig.harness.logs.String, request)
}

func (route transcriptRoute) answer(what string, answer limitedAnswer) {
	in := route.in
	var fields map[string]any
	_ = json.Unmarshal([]byte(answer.raw), &fields)
	if id, ok := fields["event_id"].(string); ok {
		in.label(id, what)
	}
	var shown []string
	for _, key := range []string{"holder", "kept", "kept_reason", "recipient", "duplicate", "error", "reason"} {
		if value, ok := fields[key]; ok {
			shown = append(shown, key+"="+in.text(fmt.Sprint(value)))
		}
	}
	in.add("%s: status %d, outcome %v, %s", what, answer.status, answer.line["outcome"], strings.Join(shown, " "))
}

func (route transcriptRoute) last(t *testing.T, subject string) bus.StoredMessage {
	t.Helper()
	stored, err := route.rig.harness.client.LastStoredMessage(testwait.Context(t), subject)
	if err != nil {
		t.Fatalf("read the last message on %s: %v", subject, err)
	}
	return stored
}

func (route transcriptRoute) record(t *testing.T) {
	t.Helper()
	awaitNoWakeInFlight(t, route.rig.deps.wakes)
	route.in.stream(t, route.rig.harness.client, 1)
	route.in.errorLines(route.rig.harness.logs.String())
	route.in.counters(t, route.rig.harness.metrics, []string{"test_"}, "reason", "kind")
}

func (route transcriptRoute) text(size transcriptSize, overhead int) string {
	limit := transcriptCap
	if size.path {
		limit = route.maxPayload
		route.in.add("the path's limit: %d bytes", limit)
	}
	return strings.Repeat("x", size.target(limit)-overhead)
}

func transcriptModel(fields map[string]any, topic string) (contracts.Envelope, string) {
	body := listenerwire.MessageBody{Message: strings.Repeat("x", transcriptCalibration)}
	if source, ok := fields["source"].(string); ok {
		body.Source = source
	}
	if sender, ok := fields["source_session"].(string); ok {
		body.SourceSession = sender
	}
	key := fields["idempotency_key"].(string)
	message := listenerMessage(body, contracts.ExpectsReplyUnset)
	if target, ok := fields["target_session"].(string); ok {
		item := contracts.AgentSendEnvelope(target, key, message)
		item.Role, _ = fields["role"].(string)
		return item, bus.KeyedMsgID(item, contracts.LegacyAgentSubject(target))
	}
	item := contracts.MessageEnvelope(message, topic, bus.PublishDedupePrefix+key)
	if post, ok := fields["dispatch_post"].(listenerwire.DispatchPost); ok {
		item.SourceEventID = bus.DispatchPostEventID(post)
	}
	return item, bus.KeyedMsgID(item, item.Topic)
}

func transcriptAdmissionOverhead(t *testing.T, fields map[string]any, topic string) int {
	t.Helper()
	item, msgID := transcriptModel(fields, topic)
	data := transcriptMarshal(t, item)
	if item.Source != "dispatch" && item.Role == "" && bus.RoleLane(item.Topic) {
		return len(data) - transcriptCalibration
	}
	return storedBytes(natsgo.Header{natsgo.MsgIdHdr: {msgID}}, data) - transcriptCalibration
}

func transcriptFrameOverhead(in *transcriptInput, data []byte, subject string) int {
	return len(data) + transcriptRelayFrameHeaderBytes(in, subject) - transcriptCalibration
}

func transcriptRelayFrameHeaderBytes(in *transcriptInput, subject string) int {
	n := bus.RelayFrameHeaderBytes(subject)
	in.add("relay frame header bytes %s: %d", subject, n)
	return n
}

func (route transcriptRoute) calibrate(t *testing.T, fields map[string]any, dispatch bool) bool {
	t.Helper()
	fields["message"] = strings.Repeat("x", transcriptCalibration)
	answer := route.send(t, fields, dispatch)
	route.answer("the calibration", answer)
	if answer.status >= 300 {
		route.in.add("the calibration stored nothing, so the input is sized by the route's own bound")
		return false
	}
	return true
}

func transcriptPublishFields(in *transcriptInput, kind, topic, label string) (map[string]any, bool) {
	fields := map[string]any{"topic": topic, "source": "agent", "idempotency_key": transcriptUUID(in.id(label + " key"))}
	switch kind {
	case "session":
		fields["source_session"] = transcriptSender
	case "daemon":
		fields["source_session"] = receiptDaemon
	case "dispatch", "dispatch kept for a time":
		fields["source"] = "dispatch"
		fields["dispatch_post"] = listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: transcriptUUID(in.id(label + " post"))}
		if kind == "dispatch kept for a time" {
			fields["keep_for"] = "2h"
		}
	case "unanswered":
		fields["source"] = "dispatch"
	}
	return fields, fields["source"] == "dispatch"
}

func transcriptUUID(id string) string {
	return id[:8] + "-" + id[8:12] + "-4" + id[13:16] + "-8" + id[17:20] + "-" + id[20:32]
}

func transcriptKeptLane(role string, kept bool) string {
	if kept {
		return bus.KeptRoleForSubject(2*time.Hour, role)
	}
	return bus.KeptRoleSubject(role)
}

func transcriptPublishOverhead(t *testing.T, route transcriptRoute, calibration map[string]any, role, kind string, live bool, size transcriptSize) int {
	t.Helper()
	topic := contracts.RoleTopicPrefix + role
	switch {
	case !size.path:
		return transcriptAdmissionOverhead(t, calibration, topic)
	case live:
		subject := contracts.LegacyAgentSubject(transcriptHolder)
		return transcriptFrameOverhead(route.in, route.last(t, subject).Data, subject)
	default:
		return transcriptStoredBytes(route.last(t, transcriptKeptLane(role, kind == "dispatch kept for a time"))) - transcriptCalibration
	}
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptPublishRoute(t *testing.T) {
	var kinds []string
	for _, arm := range []string{"a live holder", "no holder"} {
		for _, kind := range []string{"session", "daemon", "dispatch", "dispatch kept for a time", "unanswered"} {
			kinds = append(kinds, kind+" with "+arm)
		}
	}
	runTranscriptCopyRow(t, "11", kinds, transcriptSizes, nil, func(t *testing.T, in *transcriptInput, kind string, size transcriptSize) {
		const role = "corpus-route"
		topic := contracts.RoleTopicPrefix + role
		kind, arm, _ := strings.Cut(kind, " with ")
		calibration, dispatch := transcriptPublishFields(in, kind, topic, "the calibration")
		route := newTranscriptRoute(t, in, "/v1/messages/publish", dispatch)
		route.holdDrain(t, role)
		live := arm == "a live holder"
		if live {
			claimRole(t, route.rig.deps, transcriptHolder, role)
		}
		stored := route.calibrate(t, calibration, dispatch)
		size.path = size.path && stored
		overhead := transcriptPublishOverhead(t, route, calibration, role, kind, live, size)
		fields, _ := transcriptPublishFields(in, kind, topic, "the input")
		fields["message"] = route.text(size, overhead)
		route.answer("the input", route.send(t, fields, dispatch))
		next, _ := transcriptPublishFields(in, kind, topic, "the next message")
		next["message"] = "the next message"
		route.answer("the next message", route.send(t, next, dispatch))
		route.record(t)
	})
}

func transcriptSendFields(in *transcriptInput, role, target, label string, kept bool) map[string]any {
	fields := map[string]any{"target_session": target, "source": "dispatch", "role": role, "idempotency_key": transcriptUUID(in.id(label + " key"))}
	if kept {
		fields["keep_for"] = "2h"
	}
	return fields
}

func requireTranscriptRoleNotKept(t *testing.T, what string, answer limitedAnswer) {
	t.Helper()
	answer.requireStatus(t, what, http.StatusNotFound)
	var refusal listenerwire.RoleRefusal
	if err := json.Unmarshal([]byte(answer.raw), &refusal); err != nil {
		t.Fatalf("decode %s's role refusal: %v", what, err)
	}
	if refusal.Code != listenerwire.CodeRoleNotKept || refusal.Reason != roles.Unclaimed {
		t.Fatalf("%s: want an unclaimed role that kept nothing, got %s", what, answer.raw)
	}
}

// TestTranscriptPublishOverheadSizesAnInputToTheByte holds rows 11 and 12's sizing to the bytes the
// routes measure. Each input is sized to one limit, and the answer names the check that measured
// it: a Dispatch publish or role send at the room a session copy leaves is admitted and one byte
// more is refused there; a session's publish one byte past the envelope bound is refused there; a
// session's publish to a live holder at the frame its holder reads is accepted and one byte more is
// refused by the frame check; and a Dispatch publish sized to its path's limit, the server's max
// payload, is refused by the admission bound first.
func TestTranscriptPublishOverheadSizesAnInputToTheByte(t *testing.T) {
	t.Parallel()
	tr := newDeliveryTranscript("route edges")
	holderSubject := contracts.LegacyAgentSubject(transcriptHolder)
	const roleSend = "dispatch role send"
	const accepted, notKept, admission, frame = "accepted", "not kept", "admission refusal", "frame refusal"
	type routeEdge struct {
		kind, want string
		size       transcriptSize
	}
	at := func(off int, path bool) transcriptSize {
		name := fmt.Sprintf("the max plus %d", off)
		if path {
			name += " with the path's bytes"
		}
		return transcriptSize{name: name, path: path, off: off}
	}
	edges := []routeEdge{
		{"dispatch publish", accepted, at(0, false)},
		{"dispatch publish", admission, at(1, false)},
		{"dispatch publish", admission, at(0, true)},
		{"session publish", admission, at(1, false)},
		{"session publish", accepted, at(0, true)},
		{"session publish", frame, at(1, true)},
		{roleSend, notKept, at(0, false)},
		{roleSend, admission, at(1, false)},
		{"session publish", accepted, at(0, false)},
		{"session publish", accepted, at(-1, false)},
		{"daemon publish", accepted, at(0, false)},
	}
	for index, edge := range edges {
		t.Run(edge.kind+" at "+edge.size.name, func(t *testing.T) {
			in := tr.input(index+1, "a "+edge.kind+" at "+edge.size.name)
			var route transcriptRoute
			var fields map[string]any
			var text string
			var admitted int
			dispatch := true
			if edge.kind == roleSend {
				const role, target = "corpus-send-role", "ses_corpus_target"
				route = newTranscriptRoute(t, in, "/v1/messages/send", true)
				route.holdDrain(t, role)
				route.rig.live(t, target, nil)
				calibration := transcriptSendFields(in, role, target, "the calibration", false)
				calibration["message"] = strings.Repeat("x", transcriptCalibration)
				requireTranscriptRoleNotKept(t, "calibration", route.send(t, calibration, true))
				fields = transcriptSendFields(in, role, target, "the input", false)
				admitted = transcriptAdmissionOverhead(t, calibration, contracts.LegacyAgentSubject(target))
				text = route.text(edge.size, admitted)
			} else {
				const role = "corpus-route"
				topic := contracts.RoleTopicPrefix + role
				kind, _, _ := strings.Cut(edge.kind, " ")
				var calibration map[string]any
				calibration, dispatch = transcriptPublishFields(in, kind, topic, "the calibration")
				route = newTranscriptRoute(t, in, "/v1/messages/publish", dispatch)
				route.holdDrain(t, role)
				claimRole(t, route.rig.deps, transcriptHolder, role)
				if !route.calibrate(t, calibration, dispatch) {
					t.Fatal("the calibration was refused")
				}
				fields, _ = transcriptPublishFields(in, kind, topic, "the input")
				admitted = transcriptAdmissionOverhead(t, calibration, topic)
				const live = true
				text = route.text(edge.size, transcriptPublishOverhead(t, route, calibration, role, kind, live, edge.size))
			}
			fields["message"] = text
			answer := route.send(t, fields, dispatch)
			switch edge.want {
			case admission:
				answer.requireStatus(t, "an input past the admission bound", http.StatusRequestEntityTooLarge)
				want := &bus.MessageTooLargeError{Size: int64(len(text) + admitted), MaxPayload: transcriptCap}
				if dispatch {
					want.Room = native.OriginHeaderRoomBytes
					want.MaxPayload += want.Room
				}
				if answer.Error != want.Error() {
					t.Fatalf("an input past the admission bound: error %q, want %q", answer.Error, want.Error())
				}
			case frame:
				answer.requireStatus(t, "an input past the frame its holder reads", http.StatusRequestEntityTooLarge)
				want := &bus.MessageTooLargeError{Size: int64(route.maxPayload) + 1, MaxPayload: int64(route.maxPayload)}
				want.Data = want.Size - int64(bus.RelayFrameHeaderBytes(holderSubject))
				if answer.Error != want.Error() {
					t.Fatalf("an input past the frame its holder reads: error %q, want %q", answer.Error, want.Error())
				}
			case notKept:
				requireTranscriptRoleNotKept(t, "input at the limit", answer)
			default:
				answer.requireStatus(t, "input at the limit", http.StatusOK)
				if answer.Holder != transcriptHolder || answer.EventID == "" || answer.Duplicate {
					t.Fatalf("input at the limit: want a new delivery to %s, got %s", transcriptHolder, answer.raw)
				}
				var forwarded contracts.Envelope
				if err := json.Unmarshal(route.last(t, holderSubject).Data, &forwarded); err != nil {
					t.Fatalf("decode the forwarded input: %v", err)
				}
				if forwarded.EventID != answer.EventID || forwarded.Payload != text {
					t.Fatalf("input at the limit: stored event %s with %d payload bytes, want event %s with %d bytes",
						forwarded.EventID, len(forwarded.Payload), answer.EventID, len(text))
				}
			}
		})
	}
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptSendRouteRoleKeep(t *testing.T) {
	var kinds []string
	for _, arm := range []string{"a live holder", "no holder"} {
		for _, kind := range []string{"dispatch", "dispatch kept for a time"} {
			kinds = append(kinds, kind+" with "+arm)
		}
	}
	runTranscriptCopyRow(t, "12", kinds, transcriptSizes, nil, func(t *testing.T, in *transcriptInput, kind string, size transcriptSize) {
		const role, target = "corpus-send-role", "ses_corpus_target"
		route := newTranscriptRoute(t, in, "/v1/messages/send", true)
		route.holdDrain(t, role)
		route.rig.live(t, target, nil)
		kind, arm, _ := strings.Cut(kind, " with ")
		if arm == "a live holder" {
			claimRole(t, route.rig.deps, transcriptHolder, role)
		}
		kept := kind == "dispatch kept for a time"
		fieldsOf := func(label string) map[string]any { return transcriptSendFields(in, role, target, label, kept) }
		calibration := fieldsOf("the calibration")
		stored := route.calibrate(t, calibration, true)
		size.path = size.path && stored
		overhead := transcriptAdmissionOverhead(t, calibration, contracts.LegacyAgentSubject(target))
		if size.path {
			overhead = transcriptStoredBytes(route.last(t, transcriptKeptLane(role, kept))) - transcriptCalibration
		}
		input := fieldsOf("the input")
		input["message"] = route.text(size, overhead)
		route.answer("the input", route.send(t, input, true))
		next := fieldsOf("the next message")
		next["message"] = "the next message"
		route.answer("the next message", route.send(t, next, true))
		route.record(t)
	})
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptSendRouteDirect(t *testing.T) {
	runTranscriptCopyRow(t, "12b", []string{"session", "dispatch"}, transcriptSizes, nil, func(t *testing.T, in *transcriptInput, kind string, size transcriptSize) {
		const target = "ses_corpus_target"
		subject := contracts.LegacyAgentSubject(target)
		dispatch := kind == "dispatch"
		route := newTranscriptRoute(t, in, "/v1/messages/send", dispatch)
		route.rig.live(t, target, nil)
		fieldsOf := func(label string) map[string]any {
			fields := map[string]any{"target_session": target, "source": "agent", "source_session": transcriptSender, "idempotency_key": transcriptUUID(in.id(label + " key"))}
			if dispatch {
				fields["source"] = "dispatch"
				delete(fields, "source_session")
			}
			return fields
		}
		if !route.calibrate(t, fieldsOf("the calibration"), dispatch) {
			t.Fatalf("the calibration of a direct send was refused")
		}
		calibrated := route.last(t, subject)
		overhead := transcriptStoredBytes(calibrated) - transcriptCalibration
		if size.path {
			overhead = transcriptFrameOverhead(in, calibrated.Data, subject)
		}
		input := fieldsOf("the input")
		input["message"] = route.text(size, overhead)
		route.answer("the input", route.send(t, input, dispatch))
		next := fieldsOf("the next message")
		next["message"] = "the next message"
		route.answer("the next message", route.send(t, next, dispatch))
		route.record(t)
	})
}
