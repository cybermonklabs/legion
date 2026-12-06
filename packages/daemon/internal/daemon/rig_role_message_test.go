// How the live-proof rig reads a plain role message the daemon published back out of the message
// the Envoy listener stored for the role's holder (RIG.md; roleMessageIn, which the tagged
// background-hold proof calls on what storedFor reads). The file carries no build tag, so the
// reading compiles in the ordinary `go test ./internal/daemon/`, beside rig_notices_test.go's
// noticeIn, and the tagged rig reads the same type: an untagged file cannot name a type a tagged
// one declares.
//
// noticeIn finds a structured notice, an object with a `kind`, and so cannot read a role message
// (record.RoleMessage), whose payload is the body alone: the outbox publishes that body as the
// message and as the payload both (outbox.roleMessage), and notify.HTTPPublisher carries a payload
// as the JSON text of its value, so the listener's envelope holds the body as a JSON string inside
// its `payload` text. A proof that counts a role's plain messages, and reads an absence from that
// count, reads them through this one reader, which the fixture-backed test of the listener's own
// stored message holds to that envelope.
package daemon

import "encoding/json"

// rigRoleMessage is one plain role message as the listener stored it for the role's holder: the
// topic it was published to (notify.RoleTopicPrefix and the role's claim token) and its body.
type rigRoleMessage struct {
	topic string
	body  string
}

// roleMessageIn reads a plain role message out of a stored envelope: the envelope's `topic`, and
// its `payload`, the JSON text of the body the daemon published, decoded to that body. It answers
// false for data that is no JSON, for an envelope with no payload, and for a payload that is not
// the JSON text of a string, which a structured notice's object is (noticeIn reads those).
func roleMessageIn(data []byte) (rigRoleMessage, bool) {
	var envelope struct {
		Topic   string  `json:"topic"`
		Payload *string `json:"payload"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil || envelope.Payload == nil {
		return rigRoleMessage{}, false
	}
	var body string
	if err := json.Unmarshal([]byte(*envelope.Payload), &body); err != nil {
		return rigRoleMessage{}, false
	}
	return rigRoleMessage{topic: envelope.Topic, body: body}, true
}
