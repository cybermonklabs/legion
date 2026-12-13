// The answers of the publishes the bus makes through nats.go's jetstream package (sendStored,
// window.sendJetStream), named as the legacy JetStream context named the same outcome, so every
// reader of a stored send's error, in the bus and outside it, reads what it read before the sends
// moved: the server's refusal as the *nats.APIError it was (streamFull, duplicateInProcess,
// IsCASConflict, storeRefusal), and nats.go's own outcomes as its legacy values, with the legacy
// text. A bucket call's answer is named otherwise (legacyAnswer): it keeps the jetstream package's
// error and its text beside the legacy values, where a publish's answer is the legacy value alone,
// since that answer reaches the listener's and Dispatch's replies and lines as text.

package bus

import (
	"errors"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// storedSendAnswer is err, the answer of a publish through the jetstream handle's PublishMsg
// (sendStored), as the legacy context's PublishMsg gave the same outcome: a publish nothing
// answered but the server's no-responders status is nats.ErrNoStreamResponse.
func storedSendAnswer(err error) error {
	return legacyPublishAnswer(err, nats.ErrNoStreamResponse)
}

// windowSendAnswer is err, the answer of a publish through the jetstream handle's PublishMsgAsync,
// its call or its future (window.sendJetStream, window.acknowledged), as the legacy context's
// PublishMsgAsync gave the same outcome: a no-responders status is nats.ErrNoResponders, which the
// legacy context answered asynchronously in place of nats.ErrNoStreamResponse (nats.go v1.55.0
// js.go:932-958).
func windowSendAnswer(err error) error {
	return legacyPublishAnswer(err, nats.ErrNoResponders)
}

// legacyPublishAnswer is err with the jetstream package's values put back as the legacy ones:
//   - the stream's refusal, a *jetstream.APIError (which PublishMsg wraps in "nats: %w"), as the
//     *nats.APIError of the same status, code and description, which the legacy context answered
//     alone;
//   - the server's no-responders status as noResponders;
//   - an acknowledgement nats.go cannot read, an asynchronous publish's acknowledgement wait run
//     out, and an asynchronous publish refused for too many pending, as nats.ErrInvalidJSAck,
//     nats.ErrAsyncPublishTimeout and nats.ErrTooManyStalledMsgs.
//
// Every other error is nats.go's core answer, the same through either package (a context's end,
// nats.ErrConnectionClosed, nats.ErrDisconnected, nats.ErrMaxPayload, a refusal while it
// reconnects), and is returned as it is.
func legacyPublishAnswer(err, noResponders error) error {
	var refused *jetstream.APIError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &refused):
		return &nats.APIError{Code: refused.Code, ErrorCode: nats.ErrorCode(refused.ErrorCode), Description: refused.Description}
	case errors.Is(err, jetstream.ErrNoStreamResponse):
		return noResponders
	case errors.Is(err, jetstream.ErrInvalidJSAck):
		return nats.ErrInvalidJSAck
	case errors.Is(err, jetstream.ErrAsyncPublishTimeout):
		return nats.ErrAsyncPublishTimeout
	case errors.Is(err, jetstream.ErrTooManyStalledMsgs):
		return nats.ErrTooManyStalledMsgs
	}
	return err
}
