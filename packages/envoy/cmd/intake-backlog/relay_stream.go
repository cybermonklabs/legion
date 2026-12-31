package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"time"

	pubsubgrpc "cloud.google.com/go/pubsub/v2/apiv1"
	"cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"github.com/google/uuid"
	"github.com/googleapis/gax-go/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	relayStreamLeaseSeconds = 60
	relayStreamCredit       = countPullers * pullBatchSize
	relayStreamBytes        = 8 << 20
	relayStreamMaxResponse  = 20 << 20
	relayStreamPingInterval = 30 * time.Second
	relayStreamResponseTime = relayStreamPingInterval + 15*time.Second
)

type relayGroup struct {
	pending      []delivery
	observed     time.Time
	streamed     bool
	payloadBytes int64
	idleStream   *liveRelayStream
}

type liveRelayStream struct {
	ctx context.Context
}

func (r *countRelay) readStream(ctx context.Context, client *pubsubgrpc.SubscriptionAdminClient, groups chan<- relayGroup) error {
	clientID := uuid.NewString()
	backoff := gax.Backoff{Initial: 200 * time.Millisecond, Max: 2 * time.Second, Multiplier: 2}
	for {
		err := r.receiveStream(ctx, client, clientID, groups)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch status.Code(err) {
		case codes.Unavailable, codes.Internal, codes.Aborted, codes.DeadlineExceeded:
		default:
			if !errors.Is(err, io.EOF) {
				return fmt.Errorf("stream raw count subscription: %w", err)
			}
		}
		r.logger.Warn("intake backlog relay stream disconnected", "error", err)
		if err := gax.Sleep(ctx, backoff.Pause()); err != nil {
			return err
		}
	}
}

func (r *countRelay) receiveStream(ctx context.Context, client *pubsubgrpc.SubscriptionAdminClient, clientID string, groups chan<- relayGroup) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	ctx = gax.InsertMetadataIntoOutgoingContext(ctx, "x-goog-request-params", "subscription="+url.QueryEscape(r.source.name))
	stream, err := client.StreamingPull(ctx, gax.WithGRPCOptions(grpc.MaxCallRecvMsgSize(relayStreamMaxResponse)))
	if err != nil {
		return err
	}
	if err := stream.Send(&pubsubpb.StreamingPullRequest{
		Subscription:             r.source.name,
		ClientId:                 clientID,
		StreamAckDeadlineSeconds: relayStreamLeaseSeconds,
		MaxOutstandingMessages:   relayStreamCredit,
		MaxOutstandingBytes:      relayStreamBytes,
		ProtocolVersion:          1,
	}); err != nil {
		if errors.Is(err, io.EOF) {
			if _, receiveErr := stream.Recv(); receiveErr != nil {
				return receiveErr
			}
		}
		return err
	}
	live := &liveRelayStream{ctx: ctx}
	started := false
	defer func() {
		r.mu.Lock()
		r.stream = nil
		r.mu.Unlock()
	}()
	watchdog := time.AfterFunc(relayStreamResponseTime, func() {
		cancel(status.Error(codes.DeadlineExceeded, "raw count stream stopped responding"))
	})
	defer watchdog.Stop()

	heartbeat := make(chan struct{})
	go func() {
		defer close(heartbeat)
		tick := time.NewTicker(relayStreamPingInterval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if err := stream.Send(&pubsubpb.StreamingPullRequest{}); err != nil {
					if !errors.Is(err, io.EOF) {
						cancel(err)
					}
					return
				}
			}
		}
	}()
	defer func() {
		cancel(nil)
		<-heartbeat
	}()

	for {
		response, err := stream.Recv()
		if err != nil {
			if cause := context.Cause(ctx); cause != nil {
				return cause
			}
			return err
		}
		watchdog.Reset(relayStreamResponseTime)
		if !started {
			r.mu.Lock()
			r.stream = live
			r.mu.Unlock()
			started = true
			r.logger.Info("intake backlog relay stream opened", "ack_deadline_s", relayStreamLeaseSeconds,
				"max_outstanding_messages", relayStreamCredit, "max_outstanding_bytes", relayStreamBytes)
		}
		messages := response.GetReceivedMessages()
		if len(messages) == 0 {
			continue
		}
		var bytes int64
		for _, item := range messages {
			bytes += int64(len(item.GetMessage().GetData()))
		}
		r.recordStreamDelivery(len(messages), bytes)

		observed := time.Now()
		pending := make([]delivery, 0, len(messages))
		for _, item := range messages {
			if item.GetAckId() == "" {
				return errors.New("raw count stream returned no acknowledgment identity")
			}
			d := delivery{ackID: item.GetAckId()}
			message := item.GetMessage()
			if published := message.GetPublishTime(); published.IsValid() {
				d.published = published.AsTime()
			}
			if err := r.source.readDelivery(&d, message.GetData(), false); err != nil {
				return err
			}
			pending = append(pending, d)
		}
		for len(pending) > 0 {
			n := min(len(pending), pullBatchSize)
			var size int64
			for _, item := range messages[:n] {
				size += int64(len(item.GetMessage().GetData()))
			}
			queued := time.Now()
			select {
			case <-ctx.Done():
				return context.Cause(ctx)
			case groups <- relayGroup{pending: pending[:n], observed: observed, streamed: true, payloadBytes: size}:
				r.mu.Lock()
				r.streamHandoffNanos += time.Since(queued).Nanoseconds()
				r.mu.Unlock()
			}
			pending, messages = pending[n:], messages[n:]
		}
	}
}

func (r *countRelay) recordStreamDelivery(records int, payloadBytes int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.streamReceived += int64(records)
	r.streamReceivedBytes += payloadBytes
	r.peakStreamRecords = max(r.peakStreamRecords, r.streamReceived-r.streamAcked)
	r.peakStreamBytes = max(r.peakStreamBytes, r.streamReceivedBytes-r.streamAckedBytes)
}

func (r *countRelay) forwardStream(ctx context.Context, groups <-chan relayGroup) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case group := <-groups:
			if err := r.forward(ctx, group, false); err != nil {
				return err
			}
		}
	}
}
