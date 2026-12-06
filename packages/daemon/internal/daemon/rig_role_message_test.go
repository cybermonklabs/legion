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

import (
	"encoding/json"
	"os"
	"testing"
)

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

// The reader is held to the listener's own stored message rather than to a shape this package
// wrote: testdata/rig/stored-background-hold-message.json is the message the listener
// (legion-envoy-v34.21.0, the rig's pin when it ran) stored for the tester's holder in
// holder-told's first step, the daemon's notice of a hold its async job made. roleMessageIn finds
// its topic and its whole body. A structured notice's stored message,
// testdata/rig/stored-role-message.json, whose payload is an object's JSON text, is no plain role
// message, and neither is an envelope with no payload: a proof that counts a role's plain messages,
// and reads an absence from that count, counts neither. The body is written out whole rather than
// built from the daemon's own sentence, since background-hold.sh's control lays this file over the
// commit before the change, which has no such sentence to name.
func TestTheHoldMessageReaderFindsTheBodyInTheListenersStoredMessage(t *testing.T) {
	t.Parallel()
	const (
		topic = "notifications.role.legion-t389f64104-t389f64104-1-tester"
		body  = "Your background work (async-job) holds the implementer's implementing task of T389F64104-1 since 2026-12-06T19:31:03.95Z. " +
			"The daemon sends that task once this work is finished or stopped and a turn of yours has ended."
	)
	stored, err := os.ReadFile("testdata/rig/stored-background-hold-message.json")
	if err != nil {
		t.Fatal(err)
	}
	message, ok := roleMessageIn(stored)
	if !ok || message.topic != topic || message.body != body {
		t.Fatalf("roleMessageIn of the stored hold message = %+v, %v; want topic %s and body %q", message, ok, topic, body)
	}

	notice, err := os.ReadFile("testdata/rig/stored-role-message.json")
	if err != nil {
		t.Fatal(err)
	}
	if message, ok := roleMessageIn(notice); ok {
		t.Fatalf("roleMessageIn read a structured notice's stored message as the plain message %+v, want none", message)
	}
	var envelope map[string]any
	if err := json.Unmarshal(stored, &envelope); err != nil {
		t.Fatal(err)
	}
	delete(envelope, "payload")
	bare, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if message, ok := roleMessageIn(bare); ok {
		t.Fatalf("roleMessageIn read an envelope with no payload as the plain message %+v, want none", message)
	}
}
