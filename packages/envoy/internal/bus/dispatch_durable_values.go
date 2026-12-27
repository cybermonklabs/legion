package bus

import (
	"context"
	"time"

	"github.com/nats-io/nats.go"
)

type DispatchConsumerConfig struct {
	Durable            string
	Name               string
	Description        string
	DeliverPolicy      int
	OptStartSeq        uint64
	OptStartTime       *time.Time
	AckPolicy          int
	AckWait            time.Duration
	MaxDeliver         int
	BackOff            []time.Duration
	FilterSubject      string
	FilterSubjects     []string
	ReplayPolicy       int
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

func (c DispatchConsumerConfig) transport() nats.ConsumerConfig {
	return nats.ConsumerConfig{Durable: c.Durable, Name: c.Name, Description: c.Description,
		DeliverPolicy: nats.DeliverPolicy(c.DeliverPolicy), OptStartSeq: c.OptStartSeq, OptStartTime: c.OptStartTime,
		AckPolicy: nats.AckPolicy(c.AckPolicy), AckWait: c.AckWait, MaxDeliver: c.MaxDeliver, BackOff: c.BackOff,
		FilterSubject: c.FilterSubject, FilterSubjects: c.FilterSubjects, ReplayPolicy: nats.ReplayPolicy(c.ReplayPolicy),
		RateLimit: c.RateLimit, SampleFrequency: c.SampleFrequency, MaxWaiting: c.MaxWaiting, MaxAckPending: c.MaxAckPending,
		FlowControl: c.FlowControl, Heartbeat: c.Heartbeat, HeadersOnly: c.HeadersOnly, MaxRequestBatch: c.MaxRequestBatch,
		MaxRequestExpires: c.MaxRequestExpires, MaxRequestMaxBytes: c.MaxRequestMaxBytes, DeliverSubject: c.DeliverSubject,
		DeliverGroup: c.DeliverGroup, InactiveThreshold: c.InactiveThreshold, Replicas: c.Replicas, MemoryStorage: c.MemoryStorage,
		Metadata: c.Metadata}
}

func dispatchConsumerConfig(c nats.ConsumerConfig) DispatchConsumerConfig {
	return DispatchConsumerConfig{Durable: c.Durable, Name: c.Name, Description: c.Description,
		DeliverPolicy: int(c.DeliverPolicy), OptStartSeq: c.OptStartSeq, OptStartTime: c.OptStartTime,
		AckPolicy: int(c.AckPolicy), AckWait: c.AckWait, MaxDeliver: c.MaxDeliver, BackOff: c.BackOff,
		FilterSubject: c.FilterSubject, FilterSubjects: c.FilterSubjects, ReplayPolicy: int(c.ReplayPolicy),
		RateLimit: c.RateLimit, SampleFrequency: c.SampleFrequency, MaxWaiting: c.MaxWaiting, MaxAckPending: c.MaxAckPending,
		FlowControl: c.FlowControl, Heartbeat: c.Heartbeat, HeadersOnly: c.HeadersOnly, MaxRequestBatch: c.MaxRequestBatch,
		MaxRequestExpires: c.MaxRequestExpires, MaxRequestMaxBytes: c.MaxRequestMaxBytes, DeliverSubject: c.DeliverSubject,
		DeliverGroup: c.DeliverGroup, InactiveThreshold: c.InactiveThreshold, Replicas: c.Replicas, MemoryStorage: c.MemoryStorage,
		Metadata: c.Metadata}
}

type DispatchConsumerInfo struct {
	Stream         string
	Name           string
	Created        time.Time
	Config         DispatchConsumerConfig
	Delivered      nats.SequenceInfo
	AckFloor       nats.SequenceInfo
	NumAckPending  int
	NumRedelivered int
	NumWaiting     int
	NumPending     uint64
	PushBound      bool
}

func dispatchConsumerInfo(info *nats.ConsumerInfo, err error) (*DispatchConsumerInfo, error) {
	if info == nil {
		return nil, err
	}
	return &DispatchConsumerInfo{Stream: info.Stream, Name: info.Name, Created: info.Created, Config: dispatchConsumerConfig(info.Config),
		Delivered: info.Delivered, AckFloor: info.AckFloor, NumAckPending: info.NumAckPending,
		NumRedelivered: info.NumRedelivered, NumWaiting: info.NumWaiting, NumPending: info.NumPending, PushBound: info.PushBound}, err
}

type DispatchMessage struct {
	Subject string
	Data    []byte
	Header  map[string][]string
	msg     *nats.Msg
}

func (m DispatchMessage) Metadata() (*nats.MsgMetadata, error)   { return m.msg.Metadata() }
func (m DispatchMessage) Ack() error                             { return m.msg.Ack() }
func (m DispatchMessage) AckSync(ctx context.Context) error      { return m.msg.AckSync(nats.Context(ctx)) }
func (m DispatchMessage) Nak() error                             { return m.msg.Nak() }
func (m DispatchMessage) NakWithDelay(delay time.Duration) error { return m.msg.NakWithDelay(delay) }
func (m DispatchMessage) InProgress() error                      { return m.msg.InProgress() }

type DispatchSubscription struct{ sub *nats.Subscription }

func (s *DispatchSubscription) IsValid() bool { return s.sub.IsValid() }

func (s *DispatchSubscription) Closed() <-chan struct{} {
	status := s.sub.StatusChanged(nats.SubscriptionClosed)
	closed := make(chan struct{})
	go func() {
		<-status
		close(closed)
	}()
	return closed
}

func (s *DispatchSubscription) Unsubscribe() error { return s.sub.Unsubscribe() }

func (d *DispatchDurable) BindMessages(filter, inbox string, deliver func(DispatchMessage)) (*DispatchSubscription, error) {
	sub, err := d.Bind(filter, inbox, func(message *nats.Msg) {
		deliver(DispatchMessage{Subject: message.Subject, Data: message.Data, Header: message.Header, msg: message})
	})
	if err != nil {
		return nil, err
	}
	return &DispatchSubscription{sub: sub}, nil
}

func (d *DispatchDurable) DrainMessages(sub *DispatchSubscription) (*DispatchSubscription, error) {
	var original *nats.Subscription
	if sub != nil {
		original = sub.sub
	}
	draining, err := d.Drain(original)
	if draining == nil {
		return nil, err
	}
	return &DispatchSubscription{sub: draining}, err
}
