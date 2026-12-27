package envoybus

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// DispatchCIDurableConfig returns the CI intake's current declaration.
func DispatchCIDurableConfig() ConsumerConfig { return ConsumerConfig(bus.DispatchCIConfig()) }

// CIDurableDifferences lists differences between a deployed CI consumer and its declaration.
func CIDurableDifferences(deployed, wanted ConsumerConfig) []string {
	return bus.DispatchCIDifferences(bus.DispatchConsumerConfig(deployed), bus.DispatchConsumerConfig(wanted))
}

// CreateCIDurable creates the CI repair consumer without replacing an existing durable.
func (p *Publisher) CreateCIDurable(ctx context.Context, config ConsumerConfig) error {
	return p.client.CreateDispatchCIDurable(ctx, bus.DispatchConsumerConfig(config))
}

// UpdateCIDurable adds supported filters while retaining the existing consumer and position.
func (p *Publisher) UpdateCIDurable(ctx context.Context, config ConsumerConfig) (*ConsumerInfo, error) {
	info, err := p.client.UpdateDispatchCIDurable(ctx, bus.DispatchConsumerConfig(config))
	return consumerInfo(info), err
}

// CIMessage is one CI delivery and its own acknowledgement capability.
type CIMessage struct {
	Subject      string
	Data         []byte
	Header       map[string][]string
	StreamSeq    uint64
	ConsumerSeq  uint64
	Published    time.Time
	NumDelivered uint64
	message      bus.CIMessage
}

// Ack settles this CI delivery.
func (m CIMessage) Ack() error { return m.message.Ack() }

// Nak returns this CI delivery for redelivery.
func (m CIMessage) Nak() error { return m.message.Nak() }

// NakWithDelay returns this CI delivery after delay.
func (m CIMessage) NakWithDelay(delay time.Duration) error { return m.message.NakWithDelay(delay) }

// InProgress extends this CI delivery's acknowledgement wait.
func (m CIMessage) InProgress() error { return m.message.InProgress() }

// FetchCIFrom pulls a bounded batch from a CI evidence durable on this connection.
func (p *Publisher) FetchCIFrom(ctx context.Context, stream, durable string, max int, wait time.Duration) ([]CIMessage, error) {
	messages, err := p.client.FetchCIFrom(ctx, stream, durable, max, wait)
	if messages == nil {
		return nil, err
	}
	out := make([]CIMessage, len(messages))
	for i, message := range messages {
		out[i] = CIMessage{Subject: message.Subject, Data: message.Data, Header: message.Header, StreamSeq: message.StreamSeq,
			ConsumerSeq: message.ConsumerSeq, Published: message.Published, NumDelivered: message.NumDelivered, message: message}
	}
	return out, err
}
