package envoybus

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// DeliverPolicy selects the first stored message a consumer receives.
type DeliverPolicy = int

const (
	DeliverAllPolicy             DeliverPolicy = iota
	DeliverLastPolicy            DeliverPolicy = iota
	DeliverNewPolicy             DeliverPolicy = iota
	DeliverByStartSequencePolicy DeliverPolicy = iota
	DeliverByStartTimePolicy     DeliverPolicy = iota
	DeliverLastPerSubjectPolicy  DeliverPolicy = iota
)

// AckPolicy selects how a durable settles delivered messages.
type AckPolicy = int

const (
	AckNonePolicy        AckPolicy = iota
	AckAllPolicy         AckPolicy = iota
	AckExplicitPolicy    AckPolicy = iota
	AckFlowControlPolicy AckPolicy = iota
)

// ReplayPolicy selects the pace of replayed messages.
type ReplayPolicy = int

const (
	ReplayInstantPolicy  ReplayPolicy = iota
	ReplayOriginalPolicy ReplayPolicy = iota
)

// ConsumerConfig holds a Dispatch durable's declaration, not a transport handle.
type ConsumerConfig struct {
	Durable            string
	Name               string
	Description        string
	DeliverPolicy      DeliverPolicy
	OptStartSeq        uint64
	OptStartTime       *time.Time
	AckPolicy          AckPolicy
	AckWait            time.Duration
	MaxDeliver         int
	BackOff            []time.Duration
	FilterSubject      string
	FilterSubjects     []string
	ReplayPolicy       ReplayPolicy
	RateLimit          uint64
	SampleFrequency    string
	MaxWaiting         int
	MaxAckPending      int
	FlowControl        bool
	Heartbeat          time.Duration
	HeadersOnly        bool
	MaxRequestBatch    int
	MaxRequestExpires  time.Duration
	MaxRequestMaxBytes int
	DeliverSubject     string
	DeliverGroup       string
	InactiveThreshold  time.Duration
	Replicas           int
	MemoryStorage      bool
	Metadata           map[string]string
}

// ConsumerSequence is a consumer's stream and delivery position.
type ConsumerSequence struct {
	Consumer uint64
	Stream   uint64
	Last     *time.Time
}

// ConsumerInfo holds a Dispatch durable's declaration and delivery progress.
type ConsumerInfo struct {
	Stream         string
	Name           string
	Created        time.Time
	Config         ConsumerConfig
	Delivered      ConsumerSequence
	AckFloor       ConsumerSequence
	NumAckPending  int
	NumRedelivered int
	NumWaiting     int
	NumPending     uint64
	PushBound      bool
}

// MessageSequence names the stream sequence and its consumer's delivery sequence.
type MessageSequence struct {
	Consumer uint64
	Stream   uint64
}

// MessageMetadata holds the broker's delivery position, time and redelivery count.
type MessageMetadata struct {
	Sequence     MessageSequence
	NumDelivered uint64
	NumPending   uint64
	Timestamp    time.Time
	Stream       string
	Consumer     string
	Domain       string
}

// DurableMessage is one consumer delivery and its own settlement capability.
type DurableMessage struct {
	Subject string
	Data    []byte
	Header  map[string][]string
	message bus.DispatchMessage
}

// Metadata reads this delivery's broker position and redelivery count.
func (m *DurableMessage) Metadata() (*MessageMetadata, error) {
	metadata, err := m.message.Metadata()
	if err != nil {
		return nil, err
	}
	return &MessageMetadata{Sequence: MessageSequence{Consumer: metadata.Sequence.Consumer, Stream: metadata.Sequence.Stream},
		NumDelivered: metadata.NumDelivered, NumPending: metadata.NumPending, Timestamp: metadata.Timestamp,
		Stream: metadata.Stream, Consumer: metadata.Consumer, Domain: metadata.Domain}, nil
}

// Ack settles this delivery without waiting for a broker acknowledgement.
func (m *DurableMessage) Ack() error { return m.message.Ack() }

// AckSync settles this delivery and waits for the broker within ctx.
func (m *DurableMessage) AckSync(ctx context.Context) error { return m.message.AckSync(ctx) }

// Nak returns this delivery for redelivery.
func (m *DurableMessage) Nak() error { return m.message.Nak() }

// NakWithDelay returns this delivery for redelivery after delay.
func (m *DurableMessage) NakWithDelay(delay time.Duration) error {
	return m.message.NakWithDelay(delay)
}

// InProgress extends this delivery's acknowledgement wait.
func (m *DurableMessage) InProgress() error { return m.message.InProgress() }

// PushConsumer manages one named Dispatch push durable on its publisher's connection.
type PushConsumer struct {
	consumer *bus.DispatchDurable
}

// DeliveryConsumer returns the GitHub delivery intake's durable capability.
func (p *Publisher) DeliveryConsumer() *PushConsumer {
	return &PushConsumer{consumer: p.client.DispatchDurable(bus.DispatchDeliveryDurable)}
}

// JobConsumer returns the background-job intake's durable capability.
func (p *Publisher) JobConsumer() *PushConsumer {
	return &PushConsumer{consumer: p.client.DispatchDurable(bus.DispatchJobDurable)}
}

// LegionStateConsumer returns the Legion-state intake's durable capability.
func (p *Publisher) LegionStateConsumer() *PushConsumer {
	return &PushConsumer{consumer: p.client.DispatchDurable(bus.DispatchLegionStateDurable)}
}

// NewInbox allocates a deliver subject under this consumer connection's reply prefix.
func (c *PushConsumer) NewInbox() string { return c.consumer.NewInbox() }

// Info reads this durable after waiting for a connection.
func (c *PushConsumer) Info(ctx context.Context) (*ConsumerInfo, error) {
	info, err := c.consumer.Info(ctx)
	return consumerInfo(info), err
}

// InfoWhileHeld reads this durable without waiting for admission while a caller holds its lease.
func (c *PushConsumer) InfoWhileHeld(ctx context.Context) (*ConsumerInfo, error) {
	info, err := c.consumer.InfoWhileHeld(ctx)
	return consumerInfo(info), err
}

// Create declares this named durable with the caller's resume and acknowledgement policy.
func (c *PushConsumer) Create(ctx context.Context, config ConsumerConfig) (*ConsumerInfo, error) {
	info, err := c.consumer.Create(ctx, bus.DispatchConsumerConfig(config))
	return consumerInfo(info), err
}

// Update changes this existing durable without recreating it or resetting its position.
func (c *PushConsumer) Update(ctx context.Context, config ConsumerConfig) (*ConsumerInfo, error) {
	info, err := c.consumer.Update(ctx, bus.DispatchConsumerConfig(config))
	return consumerInfo(info), err
}

// Delete removes this durable when the caller's takeover policy requires replacement.
func (c *PushConsumer) Delete(ctx context.Context) error { return c.consumer.Delete(ctx) }

// Bind attaches this durable to inbox and drops replies outside its own acknowledgement family
// before deliver runs. It creates no durable.
func (c *PushConsumer) Bind(filter, inbox string, deliver func(*DurableMessage)) (*DurableSubscription, error) {
	sub, err := c.consumer.BindMessages(filter, inbox, func(message bus.DispatchMessage) {
		deliver(&DurableMessage{Subject: message.Subject, Data: message.Data, Header: message.Header, message: message})
	})
	if err != nil {
		return nil, err
	}
	return &DurableSubscription{subscription: sub}, nil
}

// ReleaseFailed removes a binding attempt that did not attach.
func (c *PushConsumer) ReleaseFailed(filter string) { c.consumer.ReleaseFailed(filter) }

// Drain ends this durable's binding while keeping already delivered messages available for settlement.
func (c *PushConsumer) Drain(sub *DurableSubscription) (*DurableSubscription, error) {
	var original *bus.DispatchSubscription
	if sub != nil {
		original = sub.subscription
	}
	draining, err := c.consumer.DrainMessages(original)
	if draining == nil {
		return nil, err
	}
	return &DurableSubscription{subscription: draining}, err
}

// MarkUnconfirmed marks a hand-back admitted by the caller until its returned function runs.
func (c *PushConsumer) MarkUnconfirmed() func() { return c.consumer.MarkUnconfirmed() }

// ConfirmMarked flushes admitted hand-backs within wait.
func (c *PushConsumer) ConfirmMarked(wait time.Duration) bool { return c.consumer.ConfirmMarked(wait) }

// ConfirmMarkedWithin flushes admitted hand-backs without waiting past ctx, including when a
// shown-clock deadline ends while the connection lock is held.
func (c *PushConsumer) ConfirmMarkedWithin(ctx context.Context, wait time.Duration) bool {
	return c.consumer.ConfirmMarkedWithin(ctx, wait)
}

// StreamBoundsWhileHeld reads the notification stream's first and last stored sequences without
// waiting for connection admission while the caller holds a fence.
func (c *PushConsumer) StreamBoundsWhileHeld(ctx context.Context) (uint64, uint64, error) {
	return c.consumer.StreamBoundsWhileHeld(ctx)
}

// AcknowledgedThrough applies the shared resume-position rule to this consumer's counters.
func (i *ConsumerInfo) AcknowledgedThrough() uint64 {
	return bus.AckFloor(bus.ConsumerPosition{AckFloorStream: i.AckFloor.Stream, AckFloorConsumer: i.AckFloor.Consumer,
		OptStartSeq: i.Config.OptStartSeq, DeliveredStream: i.Delivered.Stream, NumAckPending: i.NumAckPending})
}

// Reconnected waits until the connection named by a lost request is usable again.
func Reconnected(ctx context.Context, lost error) bool { return bus.Reconnected(ctx, lost) }

// MetadataGeneration reads a stream or consumer generation, with zero for an unset or invalid value.
func MetadataGeneration(metadata map[string]string, key string) int {
	return bus.MetadataGeneration(metadata, key)
}

// OwnMetadata copies writable metadata without the broker's reserved keys.
func OwnMetadata(metadata map[string]string, extra int) map[string]string {
	return bus.OwnMetadata(metadata, extra)
}

// Sever discards this consumer connection's outstanding writes after its caller loses its fence.
func (c *PushConsumer) Sever() { c.consumer.Sever() }

// ConnectionUp returns the bounded current-or-last-observed connection status.
func (c *PushConsumer) ConnectionUp() bool { return c.consumer.ConnectionUp() }

// ConnectionChanged reports the next connection event.
func (c *PushConsumer) ConnectionChanged() <-chan struct{} { return c.consumer.ConnectionChanged() }

// DurableSubscription is one Dispatch durable binding, not a general subscription.
type DurableSubscription struct {
	subscription *bus.DispatchSubscription
}

// IsValid reports whether this durable binding remains active.
func (s *DurableSubscription) IsValid() bool { return s.subscription.IsValid() }

// Closed reports when this durable binding ends.
func (s *DurableSubscription) Closed() <-chan struct{} { return s.subscription.Closed() }

// Unsubscribe detaches this binding without deleting its durable.
func (s *DurableSubscription) Unsubscribe() error { return s.subscription.Unsubscribe() }

func consumerInfo(info *bus.DispatchConsumerInfo) *ConsumerInfo {
	if info == nil {
		return nil
	}
	return &ConsumerInfo{Stream: info.Stream, Name: info.Name, Created: info.Created, Config: ConsumerConfig(info.Config),
		Delivered: ConsumerSequence(info.Delivered), AckFloor: ConsumerSequence(info.AckFloor), NumAckPending: info.NumAckPending,
		NumRedelivered: info.NumRedelivered, NumWaiting: info.NumWaiting, NumPending: info.NumPending, PushBound: info.PushBound}
}
