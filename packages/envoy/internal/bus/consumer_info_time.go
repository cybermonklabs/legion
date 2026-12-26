package bus

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
)

func (c *Client) ConsumerInfoWithTime(stream, consumer string, opts ...nats.JSOpt) (*nats.ConsumerInfo, time.Time, error) {
	return stampedRead(c, func(js nats.JetStreamContext) (*nats.ConsumerInfo, error) {
		return js.ConsumerInfo(stream, consumer, opts...)
	})
}

func (c *Client) StreamInfoTime(stream string, opts ...nats.JSOpt) (time.Time, error) {
	_, at, err := stampedRead(c, func(js nats.JetStreamContext) (*nats.StreamInfo, error) {
		return js.StreamInfo(stream, opts...)
	})
	return at, err
}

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
