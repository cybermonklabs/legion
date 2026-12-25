package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const todaysDispatchPrincipal = "system:serviceaccount:dispatch:dispatch"

const todaysCalibration = 300

func todaysBaseHeader(msgID string, keep bus.Keep) natsgo.Header {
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

func todaysStoredBytes(message bus.StoredMessage) int {
	return todaysBytes(todaysBaseHeader(message.MsgID, message.Keep), message.Data)
}

type todaysRoute struct {
	rig  *senderLimitRig
	in   *todaysInput
	path string
}

func newTodaysRoute(t *testing.T, in *todaysInput, path string) todaysRoute {
	t.Helper()
	rig := newSenderLimitRig(t, bus.WithMaxPayloadCap(todaysCap))
	useDispatchPrincipal(rig.deps, todaysDispatchPrincipal)
	rig.live(t, todaysSender, nil)
	return todaysRoute{rig: rig, in: in, path: path}
}

func (route todaysRoute) holdDrain(t *testing.T, role string) {
	t.Helper()
	release, held := route.rig.deps.delivery.roleKeepDrains.hold(testwait.Context(t), role)
	if !held {
		t.Fatalf("take role %s's drain guard", role)
	}
	t.Cleanup(release)
}

func (route todaysRoute) send(t *testing.T, fields map[string]any, dispatch bool) limitedAnswer {
	t.Helper()
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	request := postJSON(route.path, string(body))
	if dispatch {
		request = request.WithContext(withVerifiedPrincipal(request.Context(), todaysDispatchPrincipal))
	}
	return serveLimited(t, route.rig.mux, route.rig.harness.logs.String, request)
}

func (route todaysRoute) answer(what string, answer limitedAnswer) {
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

func (route todaysRoute) last(t *testing.T, subject string) bus.StoredMessage {
	t.Helper()
	stored, err := route.rig.harness.client.LastStoredMessage(testwait.Context(t), subject)
	if err != nil {
		t.Fatalf("read the last message on %s: %v", subject, err)
	}
	return stored
}

func (route todaysRoute) record(t *testing.T) {
	t.Helper()
	awaitNoWakeInFlight(t, route.rig.deps.wakes)
	route.in.stream(t, route.rig.harness.client, 1)
	route.in.errorLines(route.rig.harness.logs.String())
	route.in.counters(t, route.rig.harness.metrics, []string{"test_"}, "reason", "kind")
}

func todaysText(size todaysSize, overhead int) string {
	return strings.Repeat("x", size.target(todaysCap)-overhead)
}

func todaysModel(fields map[string]any, topic string) contracts.Envelope {
	body := listenerwire.MessageBody{Message: strings.Repeat("x", todaysCalibration)}
	if source, ok := fields["source"].(string); ok {
		body.Source = source
	}
	if sender, ok := fields["source_session"].(string); ok {
		body.SourceSession = sender
	}
	item := contracts.MessageEnvelope(listenerMessage(body, contracts.ExpectsReplyUnset), topic, bus.PublishDedupePrefix+todaysID(body.Message))
	if post, ok := fields["dispatch_post"].(listenerwire.DispatchPost); ok {
		item.SourceEventID = bus.DispatchPostEventID(post)
	}
	return item
}

func todaysAdmissionOverhead(t *testing.T, fields map[string]any, topic string) int {
	t.Helper()
	item := todaysModel(fields, topic)
	return todaysBytes(natsgo.Header{natsgo.MsgIdHdr: {bus.StoredMsgID(item)}}, todaysMarshal(t, item)) - todaysCalibration
}

func todaysAdmissionFrameOverhead(t *testing.T, in *todaysInput, fields map[string]any, topic string) int {
	t.Helper()
	return len(todaysMarshal(t, todaysModel(fields, topic))) + todaysRelayFrameHeaderBytes(in, topic) - todaysCalibration
}

func todaysRelayFrameHeaderBytes(in *todaysInput, subject string) int {
	n := bus.RelayFrameHeaderBytes(subject)
	in.add("relay frame header bytes %s: %d", subject, n)
	return n
}

func (route todaysRoute) calibrate(t *testing.T, fields map[string]any, dispatch bool) bool {
	t.Helper()
	fields["message"] = strings.Repeat("x", todaysCalibration)
	answer := route.send(t, fields, dispatch)
	route.answer("the calibration", answer)
	if answer.status >= 300 {
		route.in.add("the calibration stored nothing, so the input is sized by the route's own bound")
		return false
	}
	return true
}

func todaysPublishFields(in *todaysInput, kind, topic, label string) (map[string]any, bool) {
	fields := map[string]any{"topic": topic, "source": "agent", "idempotency_key": todaysUUID(in.id(label + " key"))}
	switch kind {
	case "session":
		fields["source_session"] = todaysSender
	case "daemon":
		fields["source_session"] = receiptDaemon
	case "dispatch", "dispatch kept for a time":
		fields["source"] = "dispatch"
		fields["dispatch_post"] = listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: todaysUUID(in.id(label + " post"))}
		if kind == "dispatch kept for a time" {
			fields["keep_for"] = "2h"
		}
	case "unanswered":
		fields["source"] = "dispatch"
	}
	return fields, fields["source"] == "dispatch"
}

func todaysUUID(id string) string {
	return id[:8] + "-" + id[8:12] + "-4" + id[13:16] + "-8" + id[17:20] + "-" + id[20:32]
}

func todaysKeptLane(role string, kept bool) string {
	if kept {
		return bus.KeptRoleForSubject(2*time.Hour, role)
	}
	return bus.KeptRoleSubject(role)
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestTodaysInputsPublishRoute(t *testing.T) {
	var kinds []string
	for _, arm := range []string{"a live holder", "no holder"} {
		for _, kind := range []string{"session", "daemon", "dispatch", "dispatch kept for a time", "unanswered"} {
			kinds = append(kinds, kind+" with "+arm)
		}
	}
	runTodaysCopyRow(t, "11", kinds, todaysSizes, nil, func(t *testing.T, in *todaysInput, kind string, size todaysSize) {
		const role = "corpus-route"
		route := newTodaysRoute(t, in, "/v1/messages/publish")
		route.holdDrain(t, role)
		topic := contracts.RoleTopicPrefix + role
		kind, arm, _ := strings.Cut(kind, " with ")
		live := arm == "a live holder"
		if live {
			claimRole(t, route.rig.deps, todaysHolder, role)
		}
		calibration, dispatch := todaysPublishFields(in, kind, topic, "the calibration")
		stored := route.calibrate(t, calibration, dispatch)
		overhead := todaysAdmissionOverhead(t, calibration, topic)
		switch {
		case !size.path:
		case live || !stored:
			overhead = todaysAdmissionFrameOverhead(t, in, calibration, topic)
		default:
			overhead = todaysStoredBytes(route.last(t, todaysKeptLane(role, kind == "dispatch kept for a time"))) - todaysCalibration
		}
		fields, _ := todaysPublishFields(in, kind, topic, "the input")
		fields["message"] = todaysText(size, overhead)
		route.answer("the input", route.send(t, fields, dispatch))
		next, _ := todaysPublishFields(in, kind, topic, "the next message")
		next["message"] = "the next message"
		route.answer("the next message", route.send(t, next, dispatch))
		route.record(t)
	})
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestTodaysInputsSendRouteRoleKeep(t *testing.T) {
	var kinds []string
	for _, arm := range []string{"a live holder", "no holder"} {
		for _, kind := range []string{"dispatch", "dispatch kept for a time"} {
			kinds = append(kinds, kind+" with "+arm)
		}
	}
	runTodaysCopyRow(t, "12", kinds, todaysSizes, nil, func(t *testing.T, in *todaysInput, kind string, size todaysSize) {
		const role, target = "corpus-send-role", "ses_corpus_target"
		route := newTodaysRoute(t, in, "/v1/messages/send")
		route.holdDrain(t, role)
		route.rig.live(t, target, nil)
		kind, arm, _ := strings.Cut(kind, " with ")
		if arm == "a live holder" {
			claimRole(t, route.rig.deps, todaysHolder, role)
		}
		kept := kind == "dispatch kept for a time"
		fieldsOf := func(label string) map[string]any {
			fields := map[string]any{"target_session": target, "source": "dispatch", "role": role, "idempotency_key": todaysUUID(in.id(label + " key"))}
			if kept {
				fields["keep_for"] = "2h"
			}
			return fields
		}
		calibration := fieldsOf("the calibration")
		stored := route.calibrate(t, calibration, true)
		overhead := todaysAdmissionOverhead(t, calibration, contracts.LegacyAgentSubject(target))
		if size.path && stored {
			overhead = todaysStoredBytes(route.last(t, todaysKeptLane(role, kept))) - todaysCalibration
		}
		input := fieldsOf("the input")
		input["message"] = todaysText(size, overhead)
		route.answer("the input", route.send(t, input, true))
		next := fieldsOf("the next message")
		next["message"] = "the next message"
		route.answer("the next message", route.send(t, next, true))
		route.record(t)
	})
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestTodaysInputsSendRouteDirect(t *testing.T) {
	runTodaysCopyRow(t, "12b", []string{"session", "dispatch"}, todaysSizes, nil, func(t *testing.T, in *todaysInput, kind string, size todaysSize) {
		const target = "ses_corpus_target"
		subject := contracts.LegacyAgentSubject(target)
		route := newTodaysRoute(t, in, "/v1/messages/send")
		route.rig.live(t, target, nil)
		dispatch := kind == "dispatch"
		fieldsOf := func(label string) map[string]any {
			fields := map[string]any{"target_session": target, "source": "agent", "source_session": todaysSender, "idempotency_key": todaysUUID(in.id(label + " key"))}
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
		overhead := todaysStoredBytes(calibrated) - todaysCalibration
		if size.path {
			overhead = len(calibrated.Data) + todaysRelayFrameHeaderBytes(in, subject) - todaysCalibration
		}
		input := fieldsOf("the input")
		input["message"] = todaysText(size, overhead)
		route.answer("the input", route.send(t, input, dispatch))
		next := fieldsOf("the next message")
		next["message"] = "the next message"
		route.answer("the next message", route.send(t, next, dispatch))
		route.record(t)
	})
}
