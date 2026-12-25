package bus

import (
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// NotificationMessage is the message that a publish of body to subject under the message id msgID
// sends to Stream, every header of it included. Package publish sends it, and package nativeclient
// measures it before it charges a send, so the size measured is the size sent.
func NotificationMessage(subject, msgID string, body []byte) *nats.Msg {
	return &nats.Msg{
		Subject: subject,
		Header:  nats.Header{jetstream.MsgIDHeader: {msgID}, jetstream.ExpectedStreamHeader: {Stream}},
		Data:    body,
	}
}
