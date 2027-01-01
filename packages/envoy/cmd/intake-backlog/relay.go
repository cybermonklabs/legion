package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	pubsubgrpc "cloud.google.com/go/pubsub/v2/apiv1"
	"google.golang.org/api/option"
	"google.golang.org/api/pubsub/v1"

	"github.com/sjawhar/envoy/internal/intake/backlog"
)

func relayBatchCount(members int) int {
	return max(1, (members+relayBatchSize-1)/relayBatchSize)
}

func forwardCounts(ctx context.Context, source countSubscription, topic string, pending []delivery, observed time.Time) error {
	count := relayBatchCount(len(pending))
	messages := make([]*pubsub.PubsubMessage, 0, count)
	for batch := range count {
		first := batch * relayBatchSize
		last := min(first+relayBatchSize, len(pending))
		encoded, err := json.Marshal(relayEnvelopeFor(pending[first:last], observed))
		if err != nil {
			return fmt.Errorf("encode count batch: %w", err)
		}
		messages = append(messages, &pubsub.PubsubMessage{Data: base64.StdEncoding.EncodeToString(encoded)})
	}
	response, err := source.service.Projects.Topics.Publish(topic, &pubsub.PublishRequest{Messages: messages}).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("publish count batches: %w", err)
	}
	if len(response.MessageIds) != len(messages) {
		return errors.New("Pub/Sub did not confirm every count batch")
	}
	confirmed := make(map[string]struct{}, len(messages))
	for _, id := range response.MessageIds {
		if _, repeated := confirmed[id]; id == "" || repeated {
			return errors.New("Pub/Sub returned an absent or repeated count batch identity")
		}
		confirmed[id] = struct{}{}
	}
	if len(pending) == 0 {
		return nil
	}
	ids := make([]string, 0, len(pending))
	for _, item := range pending {
		ids = append(ids, item.ackID)
	}
	if err := source.ack(ctx, ids); err != nil {
		return fmt.Errorf("acknowledge forwarded raw counts: %w", err)
	}
	return nil
}

type countRelay struct {
	source countSubscription
	topic  string
	logger *slog.Logger
	health *serviceHealth

	nextProgress atomic.Int64

	mu                  sync.Mutex
	stream              *liveRelayStream
	rawAcked            int64
	batches             int64
	postPullToAckNanos  int64
	streamReceived      int64
	streamReceivedBytes int64
	streamAcked         int64
	streamAckedBytes    int64
	peakStreamRecords   int64
	peakStreamBytes     int64
	streamHandoffNanos  int64
}

func (r *countRelay) reserveProgress(now time.Time) bool {
	previous := r.nextProgress.Load()
	return now.UnixNano() >= previous && r.nextProgress.CompareAndSwap(previous, now.Add(checkpointInterval).UnixNano())
}

func (r *countRelay) forward(ctx context.Context, group relayGroup, progressReserved bool) error {
	if group.idleStream != nil {
		ctx = group.idleStream.ctx
	}
	call, cancel := context.WithTimeout(ctx, checkpointInterval)
	err := forwardCounts(call, r.source, r.topic, group.pending, group.observed)
	cancel()
	if err != nil {
		if group.idleStream != nil && ctx.Err() != nil {
			return nil
		}
		return err
	}
	finished := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if group.idleStream != nil && (r.stream != group.idleStream || ctx.Err() != nil) {
		return nil
	}
	records := int64(len(group.pending))
	r.rawAcked += records
	r.batches += int64(relayBatchCount(len(group.pending)))
	r.postPullToAckNanos += records * finished.Sub(group.observed).Nanoseconds()
	if group.streamed {
		r.streamAcked += records
		r.streamAckedBytes += group.payloadBytes
	}
	now := time.Now()
	r.health.last.Store(now.UnixNano())
	if progressReserved || r.reserveProgress(now) {
		r.logger.Info(backlog.RelayProgressMessage, "raw_acked", r.rawAcked, "batches_confirmed", r.batches,
			"post_pull_to_ack_ns_sum", r.postPullToAckNanos, "stream_received", r.streamReceived,
			"stream_acked", r.streamAcked, "probe_acked", r.rawAcked-r.streamAcked,
			"stream_received_bytes", r.streamReceivedBytes, "stream_acked_bytes", r.streamAckedBytes,
			"stream_peak_outstanding", r.peakStreamRecords, "stream_peak_outstanding_bytes", r.peakStreamBytes,
			"stream_handoff_ns_sum", r.streamHandoffNanos)
	}
	return nil
}

func (r *countRelay) probeIdle(ctx context.Context) error {
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	for ctx.Err() == nil {
		r.mu.Lock()
		stream := r.stream
		r.mu.Unlock()
		if stream != nil && stream.ctx.Err() == nil && r.reserveProgress(time.Now()) {
			call, cancel := context.WithTimeout(ctx, checkpointInterval)
			pending, err := r.source.pull(call)
			cancel()
			if err != nil {
				return fmt.Errorf("probe idle raw count subscription: %w", err)
			}
			group := relayGroup{pending: pending, observed: time.Now()}
			if len(pending) == 0 {
				group.idleStream = stream
			}
			if err := r.forward(ctx, group, true); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-poll.C:
		}
	}
	return ctx.Err()
}

func relayService(ctx context.Context, cfg config, logger *slog.Logger, health *serviceHealth) error {
	startup, stop := context.WithTimeout(ctx, 20*time.Second)
	defer stop()
	source, err := openCountSubscription(startup, cfg)
	if err != nil {
		return err
	}
	stream, err := pubsubgrpc.NewSubscriptionAdminClient(startup, option.WithEndpoint(cfg.region+"-pubsub.googleapis.com:443"),
		option.WithScopes(pubsub.PubsubScope), option.WithGRPCConnectionPool(1))
	if err != nil {
		return fmt.Errorf("open raw count stream client: %w", err)
	}
	defer stream.Close()
	stop()
	relay := countRelay{source: source, topic: cfg.relayTopic, logger: logger, health: health}
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	results := make(chan error, countPullers+2)
	groups := make(chan relayGroup, countPullers)
	workers.Go(func() { results <- relay.readStream(ctx, stream, groups) })
	for range countPullers {
		workers.Go(func() { results <- relay.forwardStream(ctx, groups) })
	}
	workers.Go(func() { results <- relay.probeIdle(ctx) })
	err = <-results
	cancel()
	workers.Wait()
	return err
}
