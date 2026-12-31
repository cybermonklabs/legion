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

type transcriptRouteBound struct {
	name            string
	limit, overhead int
}

func (route transcriptRoute) text(size transcriptSize, bounds ...transcriptRouteBound) string {
	first := bounds[0]
	for _, bound := range bounds[1:] {
		if bound.limit-bound.overhead < first.limit-first.overhead {
			first = bound
		}
	}
	route.in.add("the first bound the input meets: %s, %d bytes", first.name, first.limit)
	return strings.Repeat("x", size.target(first.limit)-first.overhead)
}

var transcriptRouteSizes = []transcriptSize{
	{"the max minus 1", false, -1},
	{"the max", false, 0},
	{"the max plus 1", false, 1},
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
	return storedBytes(natsgo.Header{natsgo.MsgIdHdr: {msgID}}, data) - transcriptCalibration
}

func transcriptEnvelopeOverhead(t *testing.T, fields map[string]any, topic string) int {
	t.Helper()
	item, _ := transcriptModel(fields, topic)
	return len(transcriptMarshal(t, item)) - transcriptCalibration
}

func transcriptStampedOverhead(t *testing.T, route transcriptRoute, calibration map[string]any, topic, lane string) int {
	t.Helper()
	var copied contracts.Envelope
	if err := json.Unmarshal(route.last(t, lane).Data, &copied); err != nil {
		t.Fatalf("decode the calibration's copy on %s: %v", lane, err)
	}
	item, _ := transcriptModel(calibration, topic)
	item.Sender = copied.Sender
	return len(transcriptMarshal(t, item)) - transcriptCalibration
}

func transcriptFrameOverhead(in *transcriptInput, data []byte, subject string) int {
	return len(data) + transcriptRelayFrameHeaderBytes(in, subject) - transcriptCalibration
}

func transcriptRelayFrameHeaderBytes(in *transcriptInput, subject string) int {
	n := bus.RelayFrameHeaderBytes(subject)
	in.add("relay frame header bytes %s: %d", subject, n)
	return n
}

func transcriptBodyBound(t *testing.T, calibration map[string]any) transcriptRouteBound {
	t.Helper()
	body, err := json.Marshal(calibration)
	if err != nil {
		t.Fatal(err)
	}
	return transcriptRouteBound{"the request body limit", apiBodyLimit, len(body) - len(calibration["message"].(string))}
}

func (route transcriptRoute) calibrate(t *testing.T, fields map[string]any, dispatch bool) bool {
	t.Helper()
	fields["message"] = strings.Repeat("x", transcriptCalibration)
	answer := route.send(t, fields, dispatch)
	route.answer("the calibration", answer)
	return answer.status < 300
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

func transcriptPublishBounds(t *testing.T, route transcriptRoute, calibration map[string]any, kind, topic, lane string, live, stored bool) []transcriptRouteBound {
	t.Helper()
	bounds := []transcriptRouteBound{transcriptBodyBound(t, calibration)}
	switch {
	case kind == "unanswered":
		return bounds
	case calibration["source"] == "dispatch":
		bounds = append(bounds, transcriptRouteBound{"admission of a copy for a session", transcriptCap, transcriptAdmissionOverhead(t, calibration, topic)})
	default:
		bounds = append(bounds, transcriptRouteBound{"admission's measure of the envelope", transcriptCap, transcriptEnvelopeOverhead(t, calibration, topic)})
		if stored {
			bounds = append(bounds, transcriptRouteBound{"the role send's measure of the stamped envelope", transcriptCap, transcriptStampedOverhead(t, route, calibration, topic, lane)})
		}
	}
	if !stored {
		return bounds
	}
	if live {
		return append(bounds, transcriptRouteBound{"the relay frame its holder reads", route.maxPayload, transcriptFrameOverhead(route.in, route.last(t, lane).Data, lane)})
	}
	return append(bounds, transcriptRouteBound{"the kept lane", route.maxPayload, transcriptStoredBytes(route.last(t, lane)) - transcriptCalibration})
}

func transcriptPublishLane(role, kind string, live bool) string {
	if live {
		return contracts.LegacyAgentSubject(transcriptHolder)
	}
	return transcriptKeptLane(role, kind == "dispatch kept for a time")
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptPublishRoute(t *testing.T) {
	var kinds []string
	for _, arm := range []string{"a live holder", "no holder"} {
		for _, kind := range []string{"session", "daemon", "dispatch", "dispatch kept for a time", "unanswered"} {
			kinds = append(kinds, kind+" with "+arm)
		}
	}
	runTranscriptCopyRow(t, "11", kinds, transcriptRouteSizes, nil, func(t *testing.T, in *transcriptInput, kind string, size transcriptSize) {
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
		bounds := transcriptPublishBounds(t, route, calibration, kind, topic, transcriptPublishLane(role, kind, live), live, stored)
		fields, _ := transcriptPublishFields(in, kind, topic, "the input")
		fields["message"] = route.text(size, bounds...)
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

func transcriptRoleSendBounds(t *testing.T, route transcriptRoute, calibration map[string]any, role, target string, kept, stored bool) []transcriptRouteBound {
	t.Helper()
	bounds := []transcriptRouteBound{
		transcriptBodyBound(t, calibration),
		{"admission of a copy for a session", transcriptCap, transcriptAdmissionOverhead(t, calibration, contracts.LegacyAgentSubject(target))},
	}
	if !stored {
		return bounds
	}
	return append(bounds, transcriptRouteBound{"the kept lane", route.maxPayload, transcriptStoredBytes(route.last(t, transcriptKeptLane(role, kept))) - transcriptCalibration})
}

// TestTranscriptRouteBoundSizesAnInputToTheByte holds rows 11, 12 and 12b's sizing to the bytes each
// route measures. Each input is sized to the first bound its request meets: the request body limit,
// admission, the role send's measure of the stamped envelope, the relay frame a holder or a session
// reads, or the kept lane. At that bound's max the route gives its own answer, and one byte past it
// that bound refuses the input with its exact text.
func TestTranscriptRouteBoundSizesAnInputToTheByte(t *testing.T) {
	t.Parallel()
	tr := newDeliveryTranscript("route edges")
	const publish, roleSend, directSend = "publish", "role send", "direct send"
	const accepted, kept, notKept, refusedFirst = "accepted", "kept", "not kept", "refused before any size check"
	const admission, frame, keptLane, body = "admission refusal", "frame refusal", "kept lane refusal", "body refusal"
	type routeEdge struct {
		route, kind string
		live        bool
		want        string
		off         int
	}
	edges := []routeEdge{
		{publish, "dispatch", true, accepted, 0},
		{publish, "dispatch", true, admission, 1},
		{publish, "dispatch", false, kept, 0},
		{publish, "dispatch", false, admission, 1},
		{publish, "session", true, accepted, 0},
		{publish, "session", true, frame, 1},
		{publish, "session", false, kept, 0},
		{publish, "session", false, keptLane, 1},
		{publish, "daemon", true, accepted, 0},
		{publish, "daemon", true, frame, 1},
		{publish, "unanswered", true, refusedFirst, 0},
		{publish, "unanswered", true, body, 1},
		{roleSend, "dispatch", false, notKept, 0},
		{roleSend, "dispatch", false, admission, 1},
		{directSend, "session", true, accepted, 0},
		{directSend, "session", true, frame, 1},
		{directSend, "dispatch", true, accepted, 0},
		{directSend, "dispatch", true, admission, 1},
	}
	for index, edge := range edges {
		size := transcriptRouteSizes[edge.off+1]
		name := edge.kind + " " + edge.route
		if edge.route == publish && edge.live {
			name += " to a live holder"
		} else if edge.route == publish {
			name += " with no holder"
		}
		t.Run(name+" at "+size.name, func(t *testing.T) {
			in := tr.input(index+1, "a "+name+" at "+size.name)
			var route transcriptRoute
			var fields map[string]any
			var bounds []transcriptRouteBound
			var subject string
			dispatch := edge.kind == "dispatch" || edge.kind == "unanswered"
			switch edge.route {
			case roleSend:
				const role, target = "corpus-send-role", "ses_corpus_target"
				route = newTranscriptRoute(t, in, "/v1/messages/send", true)
				route.holdDrain(t, role)
				route.rig.live(t, target, nil)
				calibration := transcriptSendFields(in, role, target, "the calibration", false)
				stored := route.calibrate(t, calibration, true)
				fields = transcriptSendFields(in, role, target, "the input", false)
				bounds = transcriptRoleSendBounds(t, route, calibration, role, target, false, stored)
			case directSend:
				const target = "ses_corpus_target"
				subject = contracts.LegacyAgentSubject(target)
				route = newTranscriptRoute(t, in, "/v1/messages/send", dispatch)
				route.rig.live(t, target, nil)
				calibration := transcriptDirectFields(in, target, "the calibration", dispatch)
				if !route.calibrate(t, calibration, dispatch) {
					t.Fatal("the calibration was refused")
				}
				fields = transcriptDirectFields(in, target, "the input", dispatch)
				bounds = transcriptDirectBounds(t, route, calibration, subject, dispatch)
			default:
				const role = "corpus-route"
				topic := contracts.RoleTopicPrefix + role
				calibration, _ := transcriptPublishFields(in, edge.kind, topic, "the calibration")
				route = newTranscriptRoute(t, in, "/v1/messages/publish", dispatch)
				route.holdDrain(t, role)
				if edge.live {
					claimRole(t, route.rig.deps, transcriptHolder, role)
				}
				stored := route.calibrate(t, calibration, dispatch)
				subject = transcriptPublishLane(role, edge.kind, edge.live)
				fields, _ = transcriptPublishFields(in, edge.kind, topic, "the input")
				bounds = transcriptPublishBounds(t, route, calibration, edge.kind, topic, subject, edge.live, stored)
			}
			text := route.text(size, bounds...)
			fields["message"] = text
			answer := route.send(t, fields, dispatch)
			past := &bus.MessageTooLargeError{Size: transcriptCap + 1, MaxPayload: transcriptCap}
			switch edge.want {
			case accepted, kept:
				status := http.StatusOK
				if edge.want == kept {
					status = http.StatusAccepted
				}
				answer.requireStatus(t, "an input at the max", status)
				var stored contracts.Envelope
				if err := json.Unmarshal(route.last(t, subject).Data, &stored); err != nil {
					t.Fatalf("decode the stored input: %v", err)
				}
				if stored.Payload != text {
					t.Fatalf("an input at the max: stored %d payload bytes on %s, want %d", len(stored.Payload), subject, len(text))
				}
				if edge.want == accepted && edge.route == publish && (answer.Holder != transcriptHolder || stored.EventID != answer.EventID || answer.Duplicate) {
					t.Fatalf("an input at the max: want a new delivery to %s stored as its event, got %s and stored event %s", transcriptHolder, answer.raw, stored.EventID)
				}
				return
			case notKept:
				requireTranscriptRoleNotKept(t, "an input at the max", answer)
				return
			case refusedFirst:
				answer.requireStatus(t, "an input at the max", http.StatusBadRequest)
				return
			case body:
				answer.requireStatus(t, "an input past the body limit", http.StatusRequestEntityTooLarge)
				if answer.Error != apiBodyTooLarge {
					t.Fatalf("an input past the body limit: error %q, want %q", answer.Error, apiBodyTooLarge)
				}
				return
			case admission:
				past.Room = native.OriginHeaderRoomBytes
				past.MaxPayload += past.Room
			case frame:
				past.MaxPayload = int64(route.maxPayload)
				past.Size = past.MaxPayload + 1
				past.Data = past.Size - int64(bus.RelayFrameHeaderBytes(subject))
			case keptLane:
				past.MaxPayload = int64(route.maxPayload)
				past.Size = past.MaxPayload + 1
			}
			answer.requireStatus(t, "an input past the "+edge.want, http.StatusRequestEntityTooLarge)
			if edge.want == keptLane {
				prefix, suffix := "keep the role corpus-route message on its kept lane under ", ":"+subject+": "+past.Error()
				if !strings.HasPrefix(answer.Error, prefix) || !strings.HasSuffix(answer.Error, suffix) {
					t.Fatalf("an input past the kept lane's limit: error %q, want %q<id>%q", answer.Error, prefix, suffix)
				}
				return
			}
			if answer.Error != past.Error() {
				t.Fatalf("an input past the %s: error %q, want %q", edge.want, answer.Error, past.Error())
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
	runTranscriptCopyRow(t, "12", kinds, transcriptRouteSizes, nil, func(t *testing.T, in *transcriptInput, kind string, size transcriptSize) {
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
		bounds := transcriptRoleSendBounds(t, route, calibration, role, target, kept, stored)
		input := fieldsOf("the input")
		input["message"] = route.text(size, bounds...)
		route.answer("the input", route.send(t, input, true))
		next := fieldsOf("the next message")
		next["message"] = "the next message"
		route.answer("the next message", route.send(t, next, true))
		route.record(t)
	})
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptSendRouteDirect(t *testing.T) {
	runTranscriptCopyRow(t, "12b", []string{"session", "dispatch"}, transcriptRouteSizes, nil, func(t *testing.T, in *transcriptInput, kind string, size transcriptSize) {
		const target = "ses_corpus_target"
		subject := contracts.LegacyAgentSubject(target)
		dispatch := kind == "dispatch"
		route := newTranscriptRoute(t, in, "/v1/messages/send", dispatch)
		route.rig.live(t, target, nil)
		fieldsOf := func(label string) map[string]any { return transcriptDirectFields(in, target, label, dispatch) }
		calibration := fieldsOf("the calibration")
		if !route.calibrate(t, calibration, dispatch) {
			t.Fatalf("the calibration of a direct send was refused")
		}
		input := fieldsOf("the input")
		input["message"] = route.text(size, transcriptDirectBounds(t, route, calibration, subject, dispatch)...)
		route.answer("the input", route.send(t, input, dispatch))
		next := fieldsOf("the next message")
		next["message"] = "the next message"
		route.answer("the next message", route.send(t, next, dispatch))
		route.record(t)
	})
}

func transcriptDirectFields(in *transcriptInput, target, label string, dispatch bool) map[string]any {
	fields := map[string]any{"target_session": target, "source": "agent", "source_session": transcriptSender, "idempotency_key": transcriptUUID(in.id(label + " key"))}
	if dispatch {
		fields["source"] = "dispatch"
		delete(fields, "source_session")
	}
	return fields
}

func transcriptDirectBounds(t *testing.T, route transcriptRoute, calibration map[string]any, subject string, dispatch bool) []transcriptRouteBound {
	t.Helper()
	calibrated := route.last(t, subject)
	admission := "admission's measure of the stored message"
	if dispatch {
		admission = "admission of a copy for a session"
	}
	return []transcriptRouteBound{
		transcriptBodyBound(t, calibration),
		{admission, transcriptCap, transcriptStoredBytes(calibrated) - transcriptCalibration},
		{"the relay frame the session reads", route.maxPayload, transcriptFrameOverhead(route.in, calibrated.Data, subject)},
	}
}
