//go:build testhooks

package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestZZRoomTrace is a scratch trace for INFRA-9487 Task A (not for delivery). It sweeps row 11's
// Dispatch publish with a live holder across the room boundary and prints the raw answers and the
// bytes of the test's model next to the item the publish handler builds from the same request.
func TestZZRoomTrace(t *testing.T) {
	tr := newDeliveryTranscript("zz-room-trace")
	const role = "corpus-route"
	topic := contracts.RoleTopicPrefix + role
	for off := -16; off <= 4; off++ {
		t.Run(fmt.Sprintf("off%+d", off), func(t *testing.T) {
			in := tr.input(off+16, fmt.Sprintf("dispatch with a live holder at max%+d", off))
			calibration, dispatch := transcriptPublishFields(in, "dispatch", topic, "the calibration")
			route := newTranscriptRoute(t, in, "/v1/messages/publish", dispatch)
			route.holdDrain(t, role)
			claimRole(t, route.rig.deps, transcriptHolder, role)
			stored := route.calibrate(t, calibration, dispatch)
			model := transcriptModel(calibration, topic)
			modelJSON := transcriptMarshal(t, model)
			modelHeader := storedBytes(natsgo.Header{natsgo.MsgIdHdr: {bus.StoredMsgID(model)}}, nil)
			overhead := transcriptAdmissionOverhead(t, calibration, topic)
			fields, _ := transcriptPublishFields(in, "dispatch", topic, "the input")
			fields["message"] = transcriptText(transcriptSize{off: off}, overhead)
			raw, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			var request listenerwire.PublishRequest
			if err := json.Unmarshal(raw, &request); err != nil {
				t.Fatal(err)
			}
			_, _, expects := validateMessageBody(request.MessageBody)
			item := contracts.MessageEnvelope(listenerMessage(request.MessageBody, expects), request.Topic, bus.PublishDedupePrefix+request.IdempotencyKey)
			if request.DispatchPost != nil {
				item.SourceEventID = bus.DispatchPostEventID(*request.DispatchPost)
			}
			item.ControllerDelivery = request.ControllerDelivery
			itemJSON, _ := json.Marshal(item.ForBroker())
			plainJSON, _ := json.Marshal(item)
			t.Logf("TRACE off=%+d handler item plain json=%d broker json=%d (room check encodes ForBroker)", off, len(plainJSON), len(itemJSON))
			msgID := bus.KeyedMsgID(item, item.Topic)
			measuredHeader := storedBytes(natsgo.Header{natsgo.MsgIdHdr: {msgID}}, nil)
			roomErr := route.rig.harness.client.SessionCopyTooLarge(item, msgID)
			answer := route.send(t, fields, dispatch)
			t.Logf("TRACE off=%+d calibrated=%v limit=%d overhead=%d body=%d status=%d raw=%s", off, stored, route.rig.harness.client.PayloadLimit(), overhead, len(request.Message), answer.status, strings.TrimSpace(answer.raw))
			t.Logf("TRACE off=%+d model: json=%d header=%d msgid=%q dedupe=%q | handler item: json=%d header=%d msgid=%q dedupe=%q | SessionCopyTooLarge=%v",
				off, len(modelJSON), modelHeader, bus.StoredMsgID(model), model.DedupeKey, len(itemJSON), measuredHeader, msgID, item.DedupeKey, roomErr)
			if off == 0 {
				short := item
				short.Payload = model.Payload
				shortJSON, _ := json.Marshal(short)
				t.Logf("TRACE model JSON: %s", modelJSON)
				t.Logf("TRACE item JSON (payload as the model's): %s", shortJSON)
			}
		})
	}
}
