package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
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

func transcriptModel(fields map[string]any) (contracts.Envelope, string) {
	body := listenerwire.MessageBody{Message: strings.Repeat("x", transcriptCalibration)}
	if source, ok := fields["source"].(string); ok {
		body.Source = source
	}
	if sender, ok := fields["source_session"].(string); ok {
		body.SourceSession = sender
	}
	key := fields["idempotency_key"].(string)
	message := listenerMessage(body, contracts.ExpectsReplyUnset)
	delivery, _ := fields["controller_delivery"].(string)
	if target, ok := fields["target_session"].(string); ok {
		item := contracts.AgentSendEnvelope(target, key, message)
		item.Role, _ = fields["role"].(string)
		item.ControllerDelivery = delivery
		item = item.ForBroker()
		return item, bus.KeyedMsgID(item, contracts.LegacyAgentSubject(target))
	}
	item := contracts.MessageEnvelope(message, fields["topic"].(string), bus.PublishDedupePrefix+key)
	item.ControllerDelivery = delivery
	if post, ok := fields["dispatch_post"].(listenerwire.DispatchPost); ok {
		item.SourceEventID = bus.DispatchPostEventID(post)
	}
	item = item.ForBroker()
	return item, bus.KeyedMsgID(item, item.Topic)
}

func transcriptAdmissionOverhead(t *testing.T, fields map[string]any) int {
	t.Helper()
	item, msgID := transcriptModel(fields)
	data := transcriptMarshal(t, item)
	return storedBytes(natsgo.Header{natsgo.MsgIdHdr: {msgID}}, data) - transcriptCalibration
}

func transcriptEnvelopeOverhead(t *testing.T, fields map[string]any) int {
	t.Helper()
	item, _ := transcriptModel(fields)
	return len(transcriptMarshal(t, item)) - transcriptCalibration
}

func transcriptStampedOverhead(t *testing.T, calibrated bus.StoredMessage, calibration map[string]any) int {
	t.Helper()
	var copied contracts.Envelope
	if err := json.Unmarshal(calibrated.Data, &copied); err != nil {
		t.Fatalf("decode the calibration's copy on %s: %v", calibrated.Subject, err)
	}
	item, _ := transcriptModel(calibration)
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

type transcriptRouteCase struct {
	route    transcriptRoute
	dispatch bool
	lane     string
	bounds   []transcriptRouteBound
	fields   func(label string) map[string]any
}

func (c transcriptRouteCase) post(t *testing.T, label, message string) limitedAnswer {
	t.Helper()
	fields := c.fields(label)
	fields["message"] = message
	return c.route.send(t, fields, c.dispatch)
}

func (c transcriptRouteCase) transcribe(t *testing.T, size transcriptSize) {
	t.Helper()
	c.route.answer("the input", c.post(t, "the input", c.route.text(size, c.bounds...)))
	c.route.answer("the next message", c.post(t, "the next message", "the next message"))
	c.route.record(t)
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
		fields["controller_delivery"] = contracts.ControllerDeliveryDeliberate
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

func transcriptPublishBounds(t *testing.T, route transcriptRoute, calibration map[string]any, kind, lane string, live, stored bool) []transcriptRouteBound {
	t.Helper()
	bounds := []transcriptRouteBound{transcriptBodyBound(t, calibration)}
	if kind == "unanswered" {
		return bounds
	}
	var calibrated bus.StoredMessage
	if stored {
		calibrated = route.last(t, lane)
	}
	switch {
	case calibration["source"] == "dispatch":
		bounds = append(bounds, transcriptRouteBound{"admission of a copy for a session", transcriptCap, transcriptAdmissionOverhead(t, calibration)})
	default:
		bounds = append(bounds, transcriptRouteBound{"admission's measure of the envelope", transcriptCap, transcriptEnvelopeOverhead(t, calibration)})
		if stored {
			bounds = append(bounds, transcriptRouteBound{"the role send's measure of the stamped envelope", transcriptCap, transcriptStampedOverhead(t, calibrated, calibration)})
		}
	}
	if !stored {
		return bounds
	}
	if live {
		bounds = append(bounds, transcriptRouteBound{"the relay frame its holder reads", route.maxPayload, transcriptFrameOverhead(route.in, calibrated.Data, lane)})
		if calibration["source"] == "dispatch" {
			bounds = append(bounds, transcriptRouteBound{"the forward of a copy for a session", transcriptCap, transcriptStoredBytes(calibrated) - transcriptCalibration})
		}
		return bounds
	}
	return append(bounds, transcriptRouteBound{"the kept lane", route.maxPayload, transcriptStoredBytes(calibrated) - transcriptCalibration})
}

func transcriptPublishLane(role, kind string, live bool) string {
	if live {
		return contracts.LegacyAgentSubject(transcriptHolder)
	}
	return transcriptKeptLane(role, kind == "dispatch kept for a time")
}

func transcriptPublishCase(t *testing.T, in *transcriptInput, kind string) transcriptRouteCase {
	t.Helper()
	const role = "corpus-route"
	topic := contracts.RoleTopicPrefix + role
	kind, arm, _ := strings.Cut(kind, " with ")
	calibration, dispatch := transcriptPublishFields(in, kind, topic, "the calibration")
	c := transcriptRouteCase{route: newTranscriptRoute(t, in, "/v1/messages/publish", dispatch), dispatch: dispatch}
	c.fields = func(label string) map[string]any {
		fields, _ := transcriptPublishFields(in, kind, topic, label)
		return fields
	}
	c.route.holdDrain(t, role)
	live := arm == "a live holder"
	if live {
		claimRole(t, c.route.rig.deps, transcriptHolder, role)
	}
	stored := c.route.calibrate(t, calibration, dispatch)
	if stored {
		c.lane = transcriptPublishLane(role, kind, live)
	}
	c.bounds = transcriptPublishBounds(t, c.route, calibration, kind, c.lane, live, stored)
	return c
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
		transcriptPublishCase(t, in, kind).transcribe(t, size)
	})
}

func transcriptSendFields(in *transcriptInput, role, target, label string, kept bool) map[string]any {
	fields := map[string]any{"target_session": target, "source": "dispatch", "role": role, "idempotency_key": transcriptUUID(in.id(label + " key")),
		"controller_delivery": contracts.ControllerDeliveryDeliberate}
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

func transcriptRoleSendBounds(t *testing.T, route transcriptRoute, calibration map[string]any, lane string, stored bool) []transcriptRouteBound {
	t.Helper()
	bounds := []transcriptRouteBound{
		transcriptBodyBound(t, calibration),
		{"admission of a copy for a session", transcriptCap, transcriptAdmissionOverhead(t, calibration)},
	}
	if !stored {
		return bounds
	}
	return append(bounds, transcriptRouteBound{"the kept lane", route.maxPayload, transcriptStoredBytes(route.last(t, lane)) - transcriptCalibration})
}

func transcriptRoleSendCase(t *testing.T, in *transcriptInput, kind string) transcriptRouteCase {
	t.Helper()
	const role, target = "corpus-send-role", transcriptTarget
	const dispatch = true
	kind, arm, _ := strings.Cut(kind, " with ")
	kept := kind == "dispatch kept for a time"
	c := transcriptRouteCase{route: newTranscriptRoute(t, in, "/v1/messages/send", dispatch), dispatch: dispatch}
	c.fields = func(label string) map[string]any { return transcriptSendFields(in, role, target, label, kept) }
	c.route.holdDrain(t, role)
	c.route.rig.live(t, target, nil)
	if arm == "a live holder" {
		claimRole(t, c.route.rig.deps, transcriptHolder, role)
	}
	calibration := c.fields("the calibration")
	stored := c.route.calibrate(t, calibration, dispatch)
	if stored {
		c.lane = transcriptKeptLane(role, kept)
	}
	c.bounds = transcriptRoleSendBounds(t, c.route, calibration, c.lane, stored)
	return c
}

// TestTranscriptRouteBoundSizesAnInputToTheByte holds rows 11, 12 and 12b's sizing to the bytes each
// route measures. Each input is sized to the first bound its request meets: the request body limit,
// admission, the publish's measure of the stored message, the role send's measure of the stamped
// envelope, the forward of a Dispatch copy to its holder with the forward's headers, the relay frame a
// holder or a session reads, or the kept lane. At that bound's max the route gives its own answer, and
// one byte past it that bound refuses the input with its exact text.
func TestTranscriptRouteBoundSizesAnInputToTheByte(t *testing.T) {
	t.Parallel()
	tr := newDeliveryTranscript("route edges")
	const publish, roleSend, directSend = "publish", "role send", "direct send"
	const accepted, kept, notKept, refusedBySource = "accepted", "kept", "not kept", "refused by its source"
	const admission, forward, frame, keptLane, body = "admission refusal", "forward refusal", "frame refusal", "kept lane refusal", "body refusal"
	routeCases := map[string]func(*testing.T, *transcriptInput, string) transcriptRouteCase{
		publish:    transcriptPublishCase,
		roleSend:   transcriptRoleSendCase,
		directSend: transcriptDirectCase,
	}
	type routeEdge struct {
		route, kind, want string
		off               int
		holder            string
	}
	edges := []routeEdge{
		{publish, "session with a live holder", accepted, 0, transcriptHolder},
		{publish, "session with a live holder", frame, 1, ""},
		{publish, "daemon with a live holder", accepted, 0, transcriptHolder},
		{publish, "daemon with a live holder", frame, 1, ""},
		{publish, "dispatch with a live holder", accepted, 0, transcriptHolder},
		{publish, "dispatch with a live holder", forward, 1, ""},
		{publish, "dispatch kept for a time with a live holder", accepted, 0, transcriptHolder},
		{publish, "dispatch kept for a time with a live holder", forward, 1, ""},
		{publish, "unanswered with a live holder", refusedBySource, 0, ""},
		{publish, "unanswered with a live holder", body, 1, ""},
		{publish, "session with no holder", kept, 0, ""},
		{publish, "session with no holder", keptLane, 1, ""},
		{publish, "daemon with no holder", kept, 0, ""},
		{publish, "daemon with no holder", keptLane, 1, ""},
		{publish, "dispatch with no holder", kept, 0, ""},
		{publish, "dispatch with no holder", admission, 1, ""},
		{publish, "dispatch kept for a time with no holder", kept, 0, ""},
		{publish, "dispatch kept for a time with no holder", admission, 1, ""},
		{publish, "unanswered with no holder", refusedBySource, 0, ""},
		{publish, "unanswered with no holder", body, 1, ""},
		{roleSend, "dispatch with a live holder", kept, 0, transcriptHolder},
		{roleSend, "dispatch with a live holder", admission, 1, ""},
		{roleSend, "dispatch kept for a time with a live holder", kept, 0, transcriptHolder},
		{roleSend, "dispatch kept for a time with a live holder", admission, 1, ""},
		{roleSend, "dispatch with no holder", notKept, 0, ""},
		{roleSend, "dispatch with no holder", admission, 1, ""},
		{roleSend, "dispatch kept for a time with no holder", kept, 0, ""},
		{roleSend, "dispatch kept for a time with no holder", admission, 1, ""},
		{directSend, "session", accepted, 0, ""},
		{directSend, "session", frame, 1, ""},
		{directSend, "dispatch", accepted, 0, ""},
		{directSend, "dispatch", admission, 1, ""},
	}
	for index, edge := range edges {
		at := slices.IndexFunc(transcriptRouteSizes, func(size transcriptSize) bool { return size.off == edge.off })
		if at < 0 {
			t.Fatalf("no route size lies %d bytes past a bound's max", edge.off)
		}
		build, known := routeCases[edge.route]
		if !known {
			t.Fatalf("no route %q to build an edge on", edge.route)
		}
		size := transcriptRouteSizes[at]
		article := "a "
		if strings.IndexAny(edge.kind, "aeiou") == 0 {
			article = "an "
		}
		name := edge.route + " of " + article + edge.kind
		t.Run(name+" at "+size.name, func(t *testing.T) {
			in := tr.input(index+1, "a "+name+" at "+size.name)
			c := build(t, in, edge.kind)
			text := c.route.text(size, c.bounds...)
			answer := c.post(t, "the input", text)
			past := &bus.MessageTooLargeError{Size: transcriptCap + 1, MaxPayload: transcriptCap}
			switch edge.want {
			case accepted, kept:
				status := http.StatusOK
				if edge.want == kept {
					status = http.StatusAccepted
				}
				answer.requireStatus(t, "an input at the max", status)
				recipient := transcriptTarget
				if edge.route == publish {
					recipient = ""
				}
				if answer.Recipient != recipient {
					t.Fatalf("an input at the max: want recipient %q, got %s", recipient, answer.raw)
				}
				if answer.Duplicate {
					t.Fatalf("an input at the max: want a new event, got a duplicate: %s", answer.raw)
				}
				if edge.route != directSend && answer.Holder != edge.holder {
					t.Fatalf("an input at the max: want holder %q, got %s", edge.holder, answer.raw)
				}
				var stored contracts.Envelope
				if err := json.Unmarshal(c.route.last(t, c.lane).Data, &stored); err != nil {
					t.Fatalf("decode the stored input: %v", err)
				}
				if stored.Payload != text || stored.EventID != answer.EventID {
					t.Fatalf("an input at the max: stored event %s with %d payload bytes on %s, want event %s with %d", stored.EventID, len(stored.Payload), c.lane, answer.EventID, len(text))
				}
				return
			case notKept:
				requireTranscriptRoleNotKept(t, "an input at the max", answer)
				return
			case refusedBySource:
				answer.requireStatus(t, "an input at the max", http.StatusBadRequest)
				if want := publisherSourceRefusal("dispatch"); answer.Error != want {
					t.Fatalf("an input at the max: error %q, want %q", answer.Error, want)
				}
				return
			case body:
				answer.requireStatus(t, "an input past the body limit", http.StatusRequestEntityTooLarge)
				if answer.Error != apiBodyTooLarge {
					t.Fatalf("an input past the body limit: error %q, want %q", answer.Error, apiBodyTooLarge)
				}
				return
			case admission, forward:
				past.Room = native.OriginHeaderRoomBytes
				past.MaxPayload += past.Room
			case frame:
				past.MaxPayload = int64(c.route.maxPayload)
				past.Size = past.MaxPayload + 1
				past.Data = past.Size - int64(bus.RelayFrameHeaderBytes(c.lane))
			case keptLane:
				past.MaxPayload = int64(c.route.maxPayload)
				past.Size = past.MaxPayload + 1
			}
			answer.requireStatus(t, "an input past the "+edge.want, http.StatusRequestEntityTooLarge)
			if edge.want == keptLane {
				prefix, suffix := "keep the role corpus-route message on its kept lane under ", ":"+c.lane+": "+past.Error()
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
		transcriptRoleSendCase(t, in, kind).transcribe(t, size)
	})
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptSendRouteDirect(t *testing.T) {
	runTranscriptCopyRow(t, "12b", []string{"session", "dispatch"}, transcriptRouteSizes, nil, func(t *testing.T, in *transcriptInput, kind string, size transcriptSize) {
		transcriptDirectCase(t, in, kind).transcribe(t, size)
	})
}

func transcriptDirectFields(in *transcriptInput, target, label string, dispatch bool) map[string]any {
	fields := map[string]any{"target_session": target, "source": "agent", "source_session": transcriptSender, "idempotency_key": transcriptUUID(in.id(label + " key"))}
	if dispatch {
		fields["source"] = "dispatch"
		fields["controller_delivery"] = contracts.ControllerDeliveryDeliberate
		delete(fields, "source_session")
	}
	return fields
}

func transcriptDirectBounds(t *testing.T, route transcriptRoute, calibration map[string]any, subject string, dispatch bool) []transcriptRouteBound {
	t.Helper()
	calibrated := route.last(t, subject)
	measure := "the publish's measure of the stored message"
	if dispatch {
		measure = "admission of a copy for a session"
	}
	return []transcriptRouteBound{
		transcriptBodyBound(t, calibration),
		{measure, transcriptCap, transcriptStoredBytes(calibrated) - transcriptCalibration},
		{"the relay frame the session reads", route.maxPayload, transcriptFrameOverhead(route.in, calibrated.Data, subject)},
	}
}

func transcriptDirectCase(t *testing.T, in *transcriptInput, kind string) transcriptRouteCase {
	t.Helper()
	dispatch := kind == "dispatch"
	c := transcriptRouteCase{route: newTranscriptRoute(t, in, "/v1/messages/send", dispatch), dispatch: dispatch, lane: contracts.LegacyAgentSubject(transcriptTarget)}
	c.fields = func(label string) map[string]any {
		return transcriptDirectFields(in, transcriptTarget, label, dispatch)
	}
	c.route.rig.live(t, transcriptTarget, nil)
	calibration := c.fields("the calibration")
	if !c.route.calibrate(t, calibration, dispatch) {
		t.Fatal("the calibration of a direct send was refused")
	}
	c.bounds = transcriptDirectBounds(t, c.route, calibration, c.lane, dispatch)
	return c
}
