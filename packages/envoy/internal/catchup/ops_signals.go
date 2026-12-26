package catchup

import (
	"cmp"
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	StreamLostMessagesSeries = "envoy_catchup_stream_lost_messages"
	PeerInactiveSeries       = "envoy_catchup_notifications_peer_inactive_seconds"
	PeerLastReadSeries       = "envoy_catchup_notifications_peer_last_read_timestamp_seconds"
	ClockOffsetSeries        = "envoy_catchup_clock_offset_seconds"
	WitnessRoundTripSeries   = "envoy_catchup_witness_round_trip_seconds"
	peerSampleEvery          = 30 * time.Second
	peerSampleMaxAge         = 60 * time.Second
)

type operationsSignals struct {
	mu                sync.Mutex
	notificationsLost uint64
	mailboxesLost     uint64
	notificationsRead bool
	mailboxesRead     bool
	peerInactive      time.Duration
	peerAt            time.Time
	witnessRead       bool
	clockOffset       float64
	witnessRoundTrip  time.Duration
}

func (o *operationsSignals) register(registry *metrics.Registry) {
	registry.NewGaugeSetFunc(StreamLostMessagesSeries, "Lost messages reported by the stream's leader, by stream.", o.lostSamples)
	registry.NewGaugeSetFunc(PeerInactiveSeries, "Largest peer inactivity in seconds reported by ENVOY_NOTIFICATIONS' leader; absent before a successful read or once that read is over 60 seconds old.", func() []metrics.GaugeSample {
		return o.peerSamples(time.Now())
	})
	registry.NewGaugeSetFunc(PeerLastReadSeries, "Unix timestamp in seconds of the last successful ENVOY_NOTIFICATIONS leader read; cached scrapes do not advance it.", o.peerReadSamples)
	registry.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{Name: ClockOffsetSeries, Help: "Replica clock offset in seconds: the witness send/acknowledgement midpoint less its leader-read stored time in ENVOY_CONTROL."},
		{Name: WitnessRoundTripSeries, Help: "Seconds from sending the witness to receiving its acknowledgement, for the same witness as the clock offset."},
	}, o.witnessSamples)
}

func (o *operationsSignals) observeStream(stream string, status bus.StreamStatus, at time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	switch stream {
	case bus.Stream:
		o.notificationsLost, o.notificationsRead = status.LostMessages, true
		var inactive time.Duration
		for _, peer := range status.Peers {
			inactive = max(inactive, peer.Active)
		}
		o.peerInactive, o.peerAt = inactive, at
	case native.MailboxStream:
		o.mailboxesLost, o.mailboxesRead = status.LostMessages, true
	}
}

func (o *operationsSignals) lostSamples() []metrics.GaugeSample {
	o.mu.Lock()
	defer o.mu.Unlock()
	var samples []metrics.GaugeSample
	if o.notificationsRead {
		samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"stream", bus.Stream}}, FloatValue: float64(o.notificationsLost)})
	}
	if o.mailboxesRead {
		samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"stream", native.MailboxStream}}, FloatValue: float64(o.mailboxesLost)})
	}
	return samples
}

func (o *operationsSignals) peerSamples(at time.Time) []metrics.GaugeSample {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.peerAt.IsZero() || at.Sub(o.peerAt) > peerSampleMaxAge {
		return nil
	}
	return []metrics.GaugeSample{{FloatValue: o.peerInactive.Seconds()}}
}

func (o *operationsSignals) peerReadSamples() []metrics.GaugeSample {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.peerAt.IsZero() {
		return nil
	}
	return []metrics.GaugeSample{{FloatValue: float64(o.peerAt.UnixNano()) / float64(time.Second)}}
}

func (o *operationsSignals) witnessSamples() [][]metrics.GaugeSample {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.witnessRead {
		return nil
	}
	return [][]metrics.GaugeSample{
		{{FloatValue: o.clockOffset}},
		{{FloatValue: o.witnessRoundTrip.Seconds()}},
	}
}

func (s *Service) readStreamStatus(ctx context.Context, conn *bus.Client, stream string) (bus.StreamStatus, error) {
	status, err := conn.StreamStatus(ctx, stream, "")
	if err == nil && s.hooks.streamStatus != nil {
		status, err = s.hooks.streamStatus(ctx, stream, status)
	}
	if err == nil {
		s.operations.observeStream(stream, status, time.Now())
	}
	return status, err
}

func (s *Service) startOperationsSignals(ctx context.Context, conn *bus.Client) {
	ctx, cancel := serviceboot.FromStop(context.WithoutCancel(ctx), s.stop)
	if !s.goTracked(func() {
		defer cancel()
		ticker := time.NewTicker(cmp.Or(s.hooks.peerSampleEvery, peerSampleEvery))
		defer ticker.Stop()
		for {
			readCtx, done := context.WithTimeout(ctx, requestWait)
			_, err := s.readStreamStatus(readCtx, conn, bus.Stream)
			done()
			if err != nil && ctx.Err() == nil {
				s.logger.Warn("read notification peer activity", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}) {
		cancel()
	}
}

// The acknowledgement has no stored time; only the stream leader can supply it.
func (s *Service) observeWitness(ctx context.Context, conn *bus.Client, seq uint64, sent, acknowledged time.Time) error {
	message, err := conn.MessageAt(ctx, native.ControlStream, seq)
	if err != nil {
		return fmt.Errorf("read witness %d from %s for the clock offset: %w", seq, native.ControlStream, err)
	}
	roundTrip := acknowledged.Sub(sent)
	offset := sent.Add(roundTrip / 2).Sub(message.Time).Seconds()
	s.operations.mu.Lock()
	s.operations.clockOffset = offset
	s.operations.witnessRoundTrip = roundTrip
	s.operations.witnessRead = true
	s.operations.mu.Unlock()
	return nil
}
