package envoybus

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

const (
	Stream                         string        = bus.Stream
	DispatchDeliveryDurable        string        = bus.DispatchDeliveryDurable
	DispatchJobDurable             string        = bus.DispatchJobDurable
	DispatchLegionStateDurable     string        = bus.DispatchLegionStateDurable
	DispatchCIDurable              string        = bus.DispatchCIDurable
	DispatchCICopiesPosition       string        = bus.DispatchCICopiesPosition
	DispatchCINotificationsDurable string        = bus.DispatchCINotificationsDurable
	CIStateBucket                  string        = bus.CIStateBucket
	ReplicasEnvVar                 string        = bus.ReplicasEnvVar
	AllowRemoteEnvVar              string        = bus.AllowRemoteEnvVar
	ConnLockWait                   time.Duration = bus.ConnLockWait
	RequestTimeout                 time.Duration = bus.RequestTimeout
)

// NotificationStreamState is the notification or CI stream's bounded progress read.
type NotificationStreamState struct {
	FirstSeq, LastSeq   uint64
	FirstTime, LastTime time.Time
	Epoch               int64
	Now                 time.Time
	MaxAge              time.Duration
}

// NotificationStreamInfo reads the notification stream's current progress.
func (p *Publisher) NotificationStreamInfo(ctx context.Context) (NotificationStreamState, error) {
	state, err := p.client.NotificationStreamInfo(ctx)
	return NotificationStreamState(state), err
}

// CIStreamInfo reads a CI evidence stream's current progress.
func (p *Publisher) CIStreamInfo(ctx context.Context, stream string) (NotificationStreamState, error) {
	state, err := p.client.CIStreamInfo(ctx, stream)
	return NotificationStreamState(state), err
}

// NotificationSequenceMissing asks the stream leader whether the exact notification sequence is absent.
func (p *Publisher) NotificationSequenceMissing(ctx context.Context, seq uint64) (bool, error) {
	return p.client.NotificationSequenceMissing(ctx, seq)
}

// NotificationStreamProgress reads the stream identity, last sequence and retention age.
func (p *Publisher) NotificationStreamProgress(ctx context.Context) (string, uint64, time.Duration, error) {
	return p.client.NotificationStreamProgress(ctx)
}

// DeliveryDurableProgress reads the delivery durable's acknowledged and pending positions.
func (p *Publisher) DeliveryDurableProgress(ctx context.Context) (bool, uint64, int, int, error) {
	return p.client.DeliveryDurableProgress(ctx)
}

// FirstStoredAfter reads the earliest publish time matching the supplied notification filters.
func (p *Publisher) FirstStoredAfter(ctx context.Context, seq uint64, filters []string) (time.Time, bool, error) {
	return p.client.FirstStoredAfter(ctx, seq, filters)
}

// StreamEpoch retains the stream-incarnation timestamp representation.
func StreamEpoch(created time.Time) int64 { return bus.StreamEpoch(created) }

// ParseNATSReplicas reads the deployment's replica setting.
func ParseNATSReplicas(raw string) (int, error) { return bus.ParseNATSReplicas(raw) }

// ListenerSpelling encodes a machine identity as one listener subject token.
func ListenerSpelling(machine string) string { return bus.ListenerSpelling(machine) }
