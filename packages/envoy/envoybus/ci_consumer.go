package envoybus

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

// CIConsumerState is the CI durable's acknowledged, pending and configured read position.
type CIConsumerState struct {
	Exists             bool
	StreamAbsent       bool
	NumPending         uint64
	NumAckPending      int
	AckFloorStreamSeq  uint64
	DeliveredStreamSeq uint64
	Created            int64
	FilterSubject      string
	FilterSubjects     []string
	Config             ConsumerConfig
}

// CIConsumerInfo reads a CI durable on the notification stream.
func (p *Publisher) CIConsumerInfo(ctx context.Context, durable string) (CIConsumerState, error) {
	return p.CIConsumerInfoOn(ctx, Stream, durable)
}

// CIConsumerInfoOn reads a CI durable on the named evidence stream without changing it.
func (p *Publisher) CIConsumerInfoOn(ctx context.Context, stream, durable string) (CIConsumerState, error) {
	state, err := p.client.CIConsumerInfoOn(ctx, stream, durable)
	return CIConsumerState{Exists: state.Exists, StreamAbsent: state.StreamAbsent, NumPending: state.NumPending,
		NumAckPending: state.NumAckPending, AckFloorStreamSeq: state.AckFloorStreamSeq, DeliveredStreamSeq: state.DeliveredStreamSeq,
		Created: state.Created, FilterSubject: state.Config.FilterSubject, FilterSubjects: state.Config.FilterSubjects,
		Config: ConsumerConfig(bus.DispatchCIStateConfig(state))}, err
}
