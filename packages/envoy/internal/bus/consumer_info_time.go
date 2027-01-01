package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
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
// (namedRequests), and one during which the server refused a publish to its subject ends at once as
// uncertain and goes out again as the one publish of a connection of its own, whose answer is the
// read's: ErrPublishDenied where the server refuses it there (refusalReads).
//
// Its errors are that read's, nats.ErrConsumerNotFound among them. A not-found answer carries no
// time of a consumer's info: a caller that needs the server's time then reads the stream's
// (StreamInfoTime), never its own clock. A successful answer with no "ts" returns the zero time.
func (c *Client) ConsumerInfoWithTime(stream, consumer string, opts ...nats.JSOpt) (*nats.ConsumerInfo, time.Time, error) {
	info, extra, err := stampedRead(c, func(js nats.JetStreamContext) (*nats.ConsumerInfo, error) {
		info, err := js.ConsumerInfo(stream, consumer, opts...)
		eventline.APIError("Client.ConsumerInfoWithTime", "CONSUMER.INFO", err)
		return info, err
	})
	return info, extra.TimeStamp, err
}

// ConsumerInfoCounted is the read that ConsumerInfoWithTime makes. In place of the time it returns
// whether the server was still counting the messages that wait for the consumer (WatchCounting).
func (c *Client) ConsumerInfoCounted(stream, consumer string, opts ...nats.JSOpt) (info *nats.ConsumerInfo, counting bool, err error) {
	info, extra, err := stampedRead(c, func(js nats.JetStreamContext) (*nats.ConsumerInfo, error) {
		info, err := js.ConsumerInfo(stream, consumer, opts...)
		eventline.APIError("Client.ConsumerInfoCounted", "CONSUMER.INFO", err)
		return info, err
	})
	return info, extra.Counting, err
}

type countingKey struct{}

// WatchCounting returns ctx with a flag for Client.ConsumerInfo and the reads built on it. The flag is
// set where the server was still counting the messages that wait for the consumer. Its answer then
// carries "counting": true, which nats.go has no field for, and its num_pending is an upper bound: 0 is
// exact, and every other value can be too high.
func WatchCounting(ctx context.Context) (context.Context, *atomic.Bool) {
	counting := new(atomic.Bool)
	return context.WithValue(ctx, countingKey{}, counting), counting
}

// StreamInfoTime reads stream's info as c.JS().StreamInfo(stream, opts...) does, with one
// STREAM.INFO, and returns the time the server wrote on that answer (its "ts"): the server's clock
// when it answered, which nats.StreamInfo has no field for. It is the read of the server's time,
// for a caller that compares a time the server wrote, such as a consumer's creation, with the
// server's present rather than with its own clock, and for a durable read whose answer said not
// found (ConsumerInfoWithTime). Its request, bounds and errors are ConsumerInfoWithTime's, and a
// successful answer with no "ts" returns the zero time.
func (c *Client) StreamInfoTime(stream string, opts ...nats.JSOpt) (time.Time, error) {
	_, extra, err := stampedRead(c, func(js nats.JetStreamContext) (*nats.StreamInfo, error) {
		info, err := js.StreamInfo(stream, opts...)
		eventline.APIError("Client.StreamInfoTime", "STREAM.INFO", err)
		return info, err
	})
	return extra.TimeStamp, err
}

type unreadFields struct {
	TimeStamp time.Time `json:"ts"`
	Counting  bool      `json:"counting"`
}

type repeatTrace struct {
	nats.ClientTrace
	repeat nats.ClientTrace
}

func repeatOptions(opts []nats.JSOpt) []nats.JSOpt {
	again := slices.Clone(opts)
	for i, opt := range again {
		if traced, ok := opt.(repeatTrace); ok {
			again[i] = traced.repeat
		}
	}
	return again
}

func stampedRead[T any](c *Client, read func(nats.JetStreamContext) (T, error)) (T, unreadFields, error) {
	var none T
	var mu sync.Mutex
	var answer, repeated []byte
	kept := func(into *[]byte) func(string, []byte, nats.Header) {
		return func(_ string, payload []byte, _ nats.Header) {
			mu.Lock()
			defer mu.Unlock()
			*into = payload
		}
	}
	conn := c.Connection()
	js, err := jetStreamOn(conn, 0, nats.MaxWait(c.jetStreamWait()), repeatTrace{
		ClientTrace: nats.ClientTrace{ResponseReceived: kept(&answer)},
		repeat:      nats.ClientTrace{ResponseReceived: kept(&repeated)},
	})
	if err != nil {
		return none, unreadFields{}, err
	}
	value, err := read(c.readsOwnRefusals(conn, js))
	if err != nil {
		return none, unreadFields{}, err
	}
	mu.Lock()
	payload := answer
	if repeated != nil {
		payload = repeated
	}
	mu.Unlock()
	var extra unreadFields
	if err := json.Unmarshal(payload, &extra); err != nil {
		return none, unreadFields{}, fmt.Errorf("bus: read the time the server wrote on its answer: %w", err)
	}
	return value, extra, nil
}
