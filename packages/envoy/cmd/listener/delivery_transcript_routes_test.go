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
	rig  *senderLimitRig
	in   *transcriptInput
	path string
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
	return transcriptRoute{rig: rig, in: in, path: path}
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

func transcriptText(size transcriptSize, overhead int) string {
	return strings.Repeat("x", size.target(transcriptCap)-overhead)
}

// transcriptModel builds the envelope and message ID that the route builds from fields, with the
// calibration's text, so the input is sized by the bytes the route measures. The publish route names
// a keyed message by its idempotency key, a UUID four bytes longer than a hex ID, in both the dedupe
// key and the message ID. The send route builds the session's envelope on the target's agent
// subject, so topic does not apply to it; the envelope names the role and the message ID is keyed
// to that subject.
func transcriptModel(fields map[string]any, topic string) (contracts.Envelope, string) {
	body := listenerwire.MessageBody{Message: strings.Repeat("x", transcriptCalibration)}
	if source, ok := fields["source"].(string); ok {
		body.Source = source
	}
	if sender, ok := fields["source_session"].(string); ok {
		body.SourceSession = sender
	}
	key, _ := fields["idempotency_key"].(string)
	message := listenerMessage(body, contracts.ExpectsReplyUnset)
	if target, ok := fields["target_session"].(string); ok {
		item := contracts.AgentSendEnvelope(target, key, message)
		item.Role, _ = fields["role"].(string)
		if key == "" {
			return item, bus.StoredMsgID(item)
		}
		return item, bus.KeyedMsgID(item, contracts.LegacyAgentSubject(target))
	}
	dedupe := bus.PublishDedupePrefix + transcriptID(body.Message)
	if key != "" {
		dedupe = bus.PublishDedupePrefix + key
	}
	item := contracts.MessageEnvelope(message, topic, dedupe)
	if post, ok := fields["dispatch_post"].(listenerwire.DispatchPost); ok {
		item.SourceEventID = bus.DispatchPostEventID(post)
	}
	if key == "" {
		return item, bus.StoredMsgID(item)
	}
	return item, bus.KeyedMsgID(item, item.Topic)
}

func transcriptAdmissionOverhead(t *testing.T, fields map[string]any, topic string) int {
	t.Helper()
	item, msgID := transcriptModel(fields, topic)
	return storedBytes(natsgo.Header{natsgo.MsgIdHdr: {msgID}}, transcriptMarshal(t, item)) - transcriptCalibration
}

func transcriptAdmissionFrameOverhead(t *testing.T, in *transcriptInput, fields map[string]any, topic string) int {
	t.Helper()
	item, _ := transcriptModel(fields, topic)
	return len(transcriptMarshal(t, item)) + transcriptRelayFrameHeaderBytes(in, topic) - transcriptCalibration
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

// transcriptPublishOverhead is the bytes beside the text that the publish route measures for an
// input of size: the message it admits, or, with the path's bytes, the copy it forwards to a live
// holder or keeps on the role's lane.
func transcriptPublishOverhead(t *testing.T, route transcriptRoute, calibration map[string]any, role, kind string, live, stored bool, size transcriptSize) int {
	t.Helper()
	topic := contracts.RoleTopicPrefix + role
	switch {
	case !size.path:
		return transcriptAdmissionOverhead(t, calibration, topic)
	case live && stored:
		// The publish route forwards the holder's copy on the holder's subject. The copy carries what
		// the topic's message lacks: the sender's stamp, the role forward's dedupe key prefix and the
		// holder's epoch.
		subject := contracts.LegacyAgentSubject(transcriptHolder)
		return len(route.last(t, subject).Data) + transcriptRelayFrameHeaderBytes(route.in, subject) - transcriptCalibration
	case !stored:
		return transcriptAdmissionFrameOverhead(t, route.in, calibration, topic)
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
		overhead := transcriptPublishOverhead(t, route, calibration, role, kind, live, stored, size)
		fields, _ := transcriptPublishFields(in, kind, topic, "the input")
		fields["message"] = transcriptText(size, overhead)
		route.answer("the input", route.send(t, fields, dispatch))
		next, _ := transcriptPublishFields(in, kind, topic, "the next message")
		next["message"] = "the next message"
		route.answer("the next message", route.send(t, next, dispatch))
		route.record(t)
	})
}

// transcriptSendFields are the fields of row 12's Dispatch role send to target, kept for two hours
// when kept.
func transcriptSendFields(in *transcriptInput, role, target, label string, kept bool) map[string]any {
	fields := map[string]any{"target_session": target, "source": "dispatch", "role": role, "idempotency_key": transcriptUUID(in.id(label + " key"))}
	if kept {
		fields["keep_for"] = "2h"
	}
	return fields
}

// TestTranscriptPublishOverheadSizesAnInputToTheByte holds rows 11 and 12's sizing to the bytes the
// routes measure. A Dispatch publish to a live holder, sized to the room a session copy leaves, is
// accepted, and one byte more is refused. A session's publish to a live holder, sized with the path's
// bytes to the frame its holder reads, is accepted, and one byte more is refused. A Dispatch role send
// to an unheld role with no keep time, sized to the room its session envelope leaves, gets the route's
// answer below the size limit (404: nothing holds or keeps the role), and one byte more is refused.
func TestTranscriptPublishOverheadSizesAnInputToTheByte(t *testing.T) {
	t.Parallel()
	// The inputs are recorded on a transcript of their own, which no golden file holds.
	tr := newDeliveryTranscript("route edges")
	type edge struct {
		kind  string
		size  transcriptSize
		under int
	}
	var edges []edge
	for _, kind := range []string{"dispatch publish", "session publish", "dispatch role send"} {
		under := http.StatusOK
		if kind == "dispatch role send" {
			under = http.StatusNotFound
		}
		for _, off := range []int{0, 1} {
			edges = append(edges, edge{kind: kind, under: under,
				size: transcriptSize{name: fmt.Sprintf("the max plus %d", off), path: kind == "session publish", off: off}})
		}
	}
	for index, edge := range edges {
		t.Run(edge.kind+" at "+edge.size.name, func(t *testing.T) {
			in := tr.input(index+1, "a "+edge.kind+" at "+edge.size.name)
			var route transcriptRoute
			var fields map[string]any
			dispatch := true
			if edge.kind == "dispatch role send" {
				const role, target = "corpus-send-role", "ses_corpus_target"
				route = newTranscriptRoute(t, in, "/v1/messages/send", true)
				route.holdDrain(t, role)
				route.rig.live(t, target, nil)
				calibration := transcriptSendFields(in, role, target, "the calibration", false)
				if route.calibrate(t, calibration, true) {
					t.Fatal("the calibration was stored, want the answer of a role nothing holds or keeps")
				}
				fields = transcriptSendFields(in, role, target, "the input", false)
				fields["message"] = transcriptText(edge.size, transcriptAdmissionOverhead(t, calibration, contracts.LegacyAgentSubject(target)))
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
				fields["message"] = transcriptText(edge.size, transcriptPublishOverhead(t, route, calibration, role, kind, true, true, edge.size))
			}
			answer := route.send(t, fields, dispatch)
			want := edge.under
			if edge.size.off > 0 {
				want = http.StatusRequestEntityTooLarge
			}
			if answer.status != want {
				t.Fatalf("an input of %d bytes: status %d, want %d: %s", len(fields["message"].(string)), answer.status, want, strings.TrimSpace(answer.raw))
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
		overhead := transcriptAdmissionOverhead(t, calibration, contracts.LegacyAgentSubject(target))
		if size.path && stored {
			overhead = transcriptStoredBytes(route.last(t, transcriptKeptLane(role, kept))) - transcriptCalibration
		}
		input := fieldsOf("the input")
		input["message"] = transcriptText(size, overhead)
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
			overhead = len(calibrated.Data) + transcriptRelayFrameHeaderBytes(in, subject) - transcriptCalibration
		}
		input := fieldsOf("the input")
		input["message"] = transcriptText(size, overhead)
		route.answer("the input", route.send(t, input, dispatch))
		next := fieldsOf("the next message")
		next["message"] = "the next message"
		route.answer("the next message", route.send(t, next, dispatch))
		route.record(t)
	})
}
