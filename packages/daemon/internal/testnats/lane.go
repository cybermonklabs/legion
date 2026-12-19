package testnats

import (
	"encoding/json"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/laneaccept"
	"github.com/sjawhar/envoy/listenerwire"
)

// LaneMessage is data as Envoy's bus publishes it on subject. On a lane whose readers take only
// its publisher's messages (laneaccept.Covers: Dispatch's, GitHub's, a daemon's state lane), the
// bus publishes an envelope on its own topic under the Nats-Msg-Id it puts on it
// (laneaccept.MsgID), and the daemon's intake refuses any other message there: so an envelope
// naming another topic, such as a fixture's, goes as the bus would publish it on subject, with
// that topic, under that id. Data that is no envelope with an id, and data on any other subject,
// goes as it is, with no header, as a forger's copy would.
func LaneMessage(subject string, data []byte) *nats.Msg {
	message := &nats.Msg{Subject: subject, Data: data, Header: nats.Header{}}
	if !laneaccept.Covers(subject) {
		return message
	}
	var fields map[string]json.RawMessage
	var envelope listenerwire.Envelope
	if json.Unmarshal(data, &fields) != nil || fields == nil || json.Unmarshal(data, &envelope) != nil {
		return message
	}
	topic := envelope.Topic
	envelope.Topic = subject
	id := laneaccept.MsgID(envelope)
	if id == "" {
		return message
	}
	if topic != subject {
		// Neither write can fail: a string always encodes, and every other field is JSON that
		// decoded a line above.
		fields["topic"], _ = json.Marshal(subject)
		message.Data, _ = json.Marshal(fields)
	}
	message.Header.Set(nats.MsgIdHdr, id)
	return message
}

// LaneRepublish is LaneMessage under the republish of its id at n (laneaccept.RepublishMsgID),
// for a rig that publishes one envelope more than once and means each publish to be stored: the
// lane's readers take a republish as the publisher's, and the stream holds no other message under
// it, for a distinct positive n, so its duplicate window drops none of them. Data LaneMessage
// publishes with no id stays with none.
func LaneRepublish(subject string, data []byte, n uint64) *nats.Msg {
	message := LaneMessage(subject, data)
	if id := message.Header.Get(nats.MsgIdHdr); id != "" {
		message.Header.Set(nats.MsgIdHdr, laneaccept.RepublishMsgID(id, n))
	}
	return message
}
