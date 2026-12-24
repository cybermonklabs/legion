// The reads of a consumer's info and a stream's info that also return the time the server wrote
// on that same answer, its "ts", which nats.go's legacy ConsumerInfo and StreamInfo types leave out.

package bus

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
)

// ConsumerInfoWithTime is c.JS().ConsumerInfo(stream, consumer, opts...), the read of a durable
// such as the listener's own (cmd/listener listenerDurable), that also returns the time the server
// wrote on that same CONSUMER.INFO answer: its "ts", the server's clock when it gathered the info,
// which nats.ConsumerInfo has no field for. It sends the one headerless request that read sends,
// through a legacy JetStream context of the client's connection built as the client's own is
// (stampedRead): its request waits the client's JetStream wait, a nats.Context among opts bounds
// and cancels it, one made while nats.go reconnects the connection fails as ErrReconnecting
// (namedRequests), and one the connection's grant refuses ends at once with ErrPublishDenied
// (refusalReads).
//
// Its errors are that read's, nats.ErrConsumerNotFound among them. A not-found answer carries no
// time of a consumer's info: a caller that needs the server's time then reads the stream's
// (StreamInfoTime), never its own clock. A successful answer with no "ts" returns the zero time.
func (c *Client) ConsumerInfoWithTime(stream, consumer string, opts ...nats.JSOpt) (*nats.ConsumerInfo, time.Time, error) {
	return stampedRead(c, func(js nats.JetStreamContext) (*nats.ConsumerInfo, error) {
		info, err := js.ConsumerInfo(stream, consumer, opts...)
		eventline.APIError("Client.ConsumerInfoWithTime", "CONSUMER.INFO", err)
		return info, err
	})
}

// StreamInfoTime reads stream's info as c.JS().StreamInfo(stream, opts...) does, with one
// STREAM.INFO, and returns the time the server wrote on that answer (its "ts"): the server's clock
// when it answered, which nats.StreamInfo has no field for. It is the read of the server's time,
// for a caller that compares a time the server wrote, such as a consumer's creation, with the
// server's present rather than with its own clock, and for a durable read whose answer said not
// found (ConsumerInfoWithTime). Its request, bounds and errors are ConsumerInfoWithTime's, and a
// successful answer with no "ts" returns the zero time.
func (c *Client) StreamInfoTime(stream string, opts ...nats.JSOpt) (time.Time, error) {
	_, at, err := stampedRead(c, func(js nats.JetStreamContext) (*nats.StreamInfo, error) {
		info, err := js.StreamInfo(stream, opts...)
		eventline.APIError("Client.StreamInfoTime", "STREAM.INFO", err)
		return info, err
	})
	return at, err
}

// stampedRead runs read on a legacy JetStream context of c's connection built as c's own is
// (jetStreamOn's MaxWait, JetStreamOn's names, readsOwnRefusals), with a trace that keeps the bytes
// of the last answer nats.go received, and returns read's answer with the "ts" those bytes carry.
// The context is the call's own, so the trace hears no other call's answer. The bytes are read
// only once read has returned its answer with no error: nats.go hands them to the trace on the
// goroutine that then returns that answer, which reaches this one through the waits that carried
// it (Bounded, refusedBy), so the read of them follows the write. A read whose ctx ended or whose
// grant refused it first returns its error and leaves them unread.
func stampedRead[T any](c *Client, read func(nats.JetStreamContext) (T, error)) (T, time.Time, error) {
	var none T
	var answer []byte
	conn := c.Connection()
	js, err := JetStreamOn(conn, nats.MaxWait(c.jetStreamWait()), nats.ClientTrace{
		ResponseReceived: func(_ string, payload []byte, _ nats.Header) { answer = payload },
	})
	if err != nil {
		return none, time.Time{}, err
	}
	value, err := read(c.readsOwnRefusals(conn, js))
	if err != nil {
		return none, time.Time{}, err
	}
	var stamped struct {
		TimeStamp time.Time `json:"ts"`
	}
	if err := json.Unmarshal(answer, &stamped); err != nil {
		return none, time.Time{}, fmt.Errorf("bus: read the time the server wrote on its answer: %w", err)
	}
	return value, stamped.TimeStamp, nil
}
