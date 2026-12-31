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

func transcriptBytesWithoutOrigin(t *testing.T, message bus.StoredMessage) int {
	t.Helper()
	header, err := natsgo.DecodeHeadersMsg(message.HeaderBlock)
	if err != nil {
		t.Fatalf("decode the headers stored on %s: %v", message.Subject, err)
	}
	header.Del(native.HeaderOriginSubject)
	return storedBytes(header, message.Data)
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
	return storedBytes(natsgo.Header{natsgo.MsgIdHdr: {msgID}}, data) - transcriptCalibration
}

func transcriptStampedOverhead(t *testing.T, route transcriptRoute, calibration map[string]any, topic, lane string) int {
	t.Helper()
	var copied contracts.Envelope
	if err := json.Unmarshal(route.last(t, lane).Data, &copied); err != nil {
		t.Fatalf("decode the calibration's copy on %s: %v", lane, err)
	}
	item, _ := transcriptModel(calibration, topic)
	plain := len(transcriptMarshal(t, item))
	item.Sender = copied.Sender
	stamped := len(transcriptMarshal(t, item))
	route.in.add("the sender stamp the route measures: %d bytes", stamped-plain)
	return stamped - transcriptCalibration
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

func transcriptPublishOverhead(t *testing.T, route transcriptRoute, calibration map[string]any, topic, lane string, live bool, size transcriptSize) int {
	t.Helper()
	switch {
	case !size.path && calibration["source"] == "dispatch":
		return transcriptAdmissionOverhead(t, calibration, topic)
	case !size.path:
		return transcriptStampedOverhead(t, route, calibration, topic, lane)
	case live:
		return transcriptFrameOverhead(route.in, route.last(t, lane).Data, lane)
	default:
		return transcriptStoredBytes(route.last(t, lane)) - transcriptCalibration
	}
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
		overhead := transcriptPublishOverhead(t, route, calibration, topic, transcriptPublishLane(role, kind, live), live, size)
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

// TestTranscriptOverheadSizesAnInputToTheByte holds rows 11, 12 and 12b's sizing to the bytes each
// route measures. An input without the path's bytes meets the route's own bound at the max and is
// refused by that bound one byte past it: a Dispatch publish or role send by admission, a session's
// or the daemon's role publish by the measure of its stamped envelope, and a session's direct send
// by the relay frame admission sizes. A session's or the daemon's role publish at the max is then
// refused by its path, which adds bytes past that bound: the forward to a live holder, or the kept
// lane with no holder. An input with the path's bytes meets the frame a live holder reads, and a
// Dispatch input sized to its path's limit, the server's max payload, is refused by admission first.
func TestTranscriptOverheadSizesAnInputToTheByte(t *testing.T) {
	t.Parallel()
	tr := newDeliveryTranscript("route edges")
	const roleSend, directSend = "dispatch role send", "session direct send"
	const accepted, notKept, admission, stamp, forward, kept, frame = "accepted", "not kept", "admission refusal", "stamp refusal", "forward refusal", "kept lane refusal", "frame refusal"
	const live, noHolder = true, false
	type routeEdge struct {
		kind, want string
		live       bool
		size       transcriptSize
	}
	at := func(off int, path bool) transcriptSize {
		name := "the max"
		if off != 0 {
			name = fmt.Sprintf("the max plus %d", off)
		}
		if path {
			name += " with the path's bytes"
		}
		return transcriptSize{name: name, path: path, off: off}
	}
	edges := []routeEdge{
		{"dispatch publish", accepted, live, at(0, false)},
		{"dispatch publish", admission, live, at(1, false)},
		{"dispatch publish", admission, live, at(0, true)},
		{"session publish", forward, live, at(0, false)},
		{"session publish", stamp, live, at(1, false)},
		{"session publish", kept, noHolder, at(0, false)},
		{"session publish", stamp, noHolder, at(1, false)},
		{"daemon publish", forward, live, at(0, false)},
		{"daemon publish", stamp, live, at(1, false)},
		{"session publish", accepted, live, at(0, true)},
		{"session publish", frame, live, at(1, true)},
		{roleSend, notKept, noHolder, at(0, false)},
		{roleSend, admission, noHolder, at(1, false)},
		{directSend, accepted, live, at(0, false)},
		{directSend, frame, live, at(1, false)},
	}
	for index, edge := range edges {
		name := edge.kind
		if !edge.live && edge.kind != roleSend {
			name += " with no holder"
		}
		t.Run(name+" at "+edge.size.name, func(t *testing.T) {
			in := tr.input(index+1, "a "+name+" at "+edge.size.name)
			var route transcriptRoute
			var fields map[string]any
			var calibrated bus.StoredMessage
			var text, subject string
			admitted := 0
			dispatch := true
			switch edge.kind {
			case roleSend:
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
			case directSend:
				const target = "ses_corpus_target"
				dispatch = false
				subject = contracts.LegacyAgentSubject(target)
				route = newTranscriptRoute(t, in, "/v1/messages/send", false)
				route.rig.live(t, target, nil)
				if !route.calibrate(t, transcriptDirectFields(in, target, "the calibration", false), false) {
					t.Fatal("the calibration was refused")
				}
				fields = transcriptDirectFields(in, target, "the input", false)
				text = route.text(edge.size, transcriptDirectOverhead(in, route.last(t, subject), subject, false, edge.size))
			default:
				const role = "corpus-route"
				topic := contracts.RoleTopicPrefix + role
				kind, _, _ := strings.Cut(edge.kind, " ")
				var calibration map[string]any
				calibration, dispatch = transcriptPublishFields(in, kind, topic, "the calibration")
				route = newTranscriptRoute(t, in, "/v1/messages/publish", dispatch)
				route.holdDrain(t, role)
				if edge.live {
					claimRole(t, route.rig.deps, transcriptHolder, role)
				}
				if !route.calibrate(t, calibration, dispatch) {
					t.Fatal("the calibration was refused")
				}
				subject = transcriptPublishLane(role, kind, edge.live)
				calibrated = route.last(t, subject)
				fields, _ = transcriptPublishFields(in, kind, topic, "the input")
				if dispatch {
					admitted = transcriptAdmissionOverhead(t, calibration, topic)
				}
				text = route.text(edge.size, transcriptPublishOverhead(t, route, calibration, topic, subject, edge.live, edge.size))
			}
			fields["message"] = text
			answer := route.send(t, fields, dispatch)
			if edge.want != accepted && edge.want != notKept {
				answer.requireStatus(t, "an input past the "+edge.want, http.StatusRequestEntityTooLarge)
			}
			want := &bus.MessageTooLargeError{Size: int64(edge.size.target(transcriptCap)), MaxPayload: transcriptCap}
			switch edge.want {
			case admission:
				want.Room = native.OriginHeaderRoomBytes
				want.MaxPayload += want.Room
				if edge.size.path {
					want.Size = int64(len(text) + admitted)
				}
			case forward, kept:
				want.Size = int64(len(text) + transcriptBytesWithoutOrigin(t, calibrated) - transcriptCalibration)
			case frame:
				want.MaxPayload = int64(route.maxPayload)
				want.Size = want.MaxPayload + 1
				want.Data = want.Size - int64(bus.RelayFrameHeaderBytes(subject))
			}
			switch edge.want {
			case notKept:
				requireTranscriptRoleNotKept(t, "input at the limit", answer)
			case accepted:
				answer.requireStatus(t, "input at the limit", http.StatusOK)
				if edge.kind != directSend && (answer.Holder != transcriptHolder || answer.EventID == "" || answer.Duplicate) {
					t.Fatalf("input at the limit: want a new delivery to %s, got %s", transcriptHolder, answer.raw)
				}
				var stored contracts.Envelope
				if err := json.Unmarshal(route.last(t, subject).Data, &stored); err != nil {
					t.Fatalf("decode the stored input: %v", err)
				}
				if stored.Payload != text || (edge.kind != directSend && stored.EventID != answer.EventID) {
					t.Fatalf("input at the limit: stored event %s with %d payload bytes, want event %s with %d bytes",
						stored.EventID, len(stored.Payload), answer.EventID, len(text))
				}
			case kept:
				prefix, suffix := "keep the role corpus-route message on its kept lane under ", ":"+subject+": "+want.Error()
				if !strings.HasPrefix(answer.Error, prefix) || !strings.HasSuffix(answer.Error, suffix) {
					t.Fatalf("an input past the kept lane's limit: error %q, want %q<id>%q", answer.Error, prefix, suffix)
				}
			case stamp:
				failed, _ := bodySeriesValue(metricsBody(t, route.rig.harness), `test_messages_delivered{delivery_status="failed"}`)
				if answer.Error != want.Error() || failed != 1 {
					t.Fatalf("an input past the stamp refusal: error %q and %v failed role sends, want %q from the role send's own check, counted once", answer.Error, failed, want.Error())
				}
			default:
				if answer.Error != want.Error() {
					t.Fatalf("an input past the %s: error %q, want %q", edge.want, answer.Error, want.Error())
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
		fieldsOf := func(label string) map[string]any { return transcriptDirectFields(in, target, label, dispatch) }
		if !route.calibrate(t, fieldsOf("the calibration"), dispatch) {
			t.Fatalf("the calibration of a direct send was refused")
		}
		overhead := transcriptDirectOverhead(in, route.last(t, subject), subject, dispatch, size)
		input := fieldsOf("the input")
		input["message"] = route.text(size, overhead)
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

func transcriptDirectOverhead(in *transcriptInput, calibrated bus.StoredMessage, subject string, dispatch bool, size transcriptSize) int {
	stored := transcriptStoredBytes(calibrated) - transcriptCalibration
	switch {
	case size.path:
		return transcriptFrameOverhead(in, calibrated.Data, subject)
	case !dispatch:
		return max(stored, transcriptFrameOverhead(in, calibrated.Data, subject))
	default:
		return stored
	}
}
