package githubevents

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/topology"
)

const (
	ciRequestWait      = 5 * time.Second
	ciPullWait         = time.Second
	ciConsumerInactive = 2 * time.Minute
)

// consumeCI gives each broker its own ephemeral pull consumer. A shared durable would divide
// deliveries between brokers, leaving each broker's cache unaware of changes the other read.
func (r *Reader) consumeCI(ctx context.Context, nc *nats.Conn) {
	js, err := nc.JetStream(nats.MaxWait(ciRequestWait))
	if err != nil {
		r.log.Error(connectionMessage, "event", "ci_context_failed", "error", natsconn.ConnectionClass(err))
		return
	}
	var sub *nats.Subscription
	var last uint64
	defer func() {
		r.ciSub.Store(nil)
		if sub != nil {
			_ = sub.Unsubscribe()
		}
	}()
	for ctx.Err() == nil {
		if !nc.IsConnected() {
			if !ciRetry(ctx) {
				return
			}
			continue
		}
		if sub == nil {
			sub, last, err = r.openCI(js)
			if err != nil {
				r.log.Warn(connectionMessage, "event", "ci_consumer_failed", "error", natsconn.ConnectionClass(err))
				if !ciRetry(ctx) {
					return
				}
				continue
			}
			r.ciSub.Store(sub)
		}
		link := r.currentLink()
		if r.ciNeedsCatchUp(link) {
			info, infoErr := sub.ConsumerInfo()
			if infoErr == nil && info.NumPending == 0 && info.NumAckPending == 0 {
				if ciAtTail(js, last) {
					r.ciCaughtUp(link)
				} else {
					r.invalidateCI()
				}
			} else if errors.Is(infoErr, nats.ErrConsumerNotFound) || errors.Is(infoErr, nats.ErrStreamNotFound) {
				r.invalidateCI()
				_ = sub.Unsubscribe()
				r.ciSub.Store(nil)
				sub = nil
				continue
			}
		}
		messages, fetchErr := sub.Fetch(1, nats.MaxWait(ciPullWait))
		if fetchErr != nil {
			if errors.Is(fetchErr, nats.ErrTimeout) {
				// A deleted final delivery has no later message whose sequence could expose
				// the gap. The stream retains its last sequence after deleting that message.
				if !ciAtTail(js, last) {
					r.invalidateCI()
				}
				continue
			}
			if errors.Is(fetchErr, nats.ErrFetchDisconnected) || !nc.IsConnected() {
				continue
			}
			r.invalidateCI()
			r.log.Warn(connectionMessage, "event", "ci_pull_failed", "error", natsconn.ConnectionClass(fetchErr))
			_ = sub.Unsubscribe()
			r.ciSub.Store(nil)
			sub = nil
			if !ciRetry(ctx) {
				return
			}
			continue
		}
		for _, msg := range messages {
			metadata, metaErr := msg.Metadata()
			if metaErr != nil {
				r.invalidateCI()
				continue
			}
			if metadata.Sequence.Stream > last+1 {
				r.invalidateCI()
			}
			r.handle(msg)
			// GitHub's event is already recorded. The server may apply its acknowledgement
			// even when the acknowledgement's reply is lost during a disconnect.
			last = max(last, metadata.Sequence.Stream)
			ackCtx, cancel := context.WithTimeout(ctx, ciRequestWait)
			ackErr := msg.AckSync(nats.Context(ackCtx))
			cancel()
			if ackErr != nil {
				r.invalidateCI()
				continue
			}
		}
	}
}

// ciAtTail refuses freshness when the stream tail is unread, was deleted, or cannot be read.
// A later delivery can advance last past a gap; without one, freshness stays held.
func ciAtTail(js nats.JetStreamContext, last uint64) bool {
	stream, err := js.StreamInfo(topology.CIEventsStream)
	return err == nil && stream.State.LastSeq == last
}

// openCI reads the stream tail before creating the consumer and starts at the next sequence.
// A delivery written during the create is therefore consumed rather than skipped.
func (r *Reader) openCI(js nats.JetStreamContext) (*nats.Subscription, uint64, error) {
	stream, err := js.StreamInfo(topology.CIEventsStream)
	if err != nil {
		return nil, 0, err
	}
	last := stream.State.LastSeq
	info, err := js.AddConsumer(topology.CIEventsStream, &nats.ConsumerConfig{
		DeliverPolicy:     nats.DeliverByStartSequencePolicy,
		OptStartSeq:       last + 1,
		AckPolicy:         nats.AckExplicitPolicy,
		FilterSubject:     topology.CIEventsSubjects,
		MaxAckPending:     1,
		InactiveThreshold: ciConsumerInactive,
	})
	if err != nil {
		return nil, 0, err
	}
	// Bind rather than have the subscription create the consumer: Unsubscribe then closes only
	// its inbox. The server removes this ephemeral consumer when its inactivity threshold ends.
	sub, err := js.PullSubscribe(topology.CIEventsSubjects, "", nats.Bind(topology.CIEventsStream, info.Name))
	if err != nil {
		return nil, 0, err
	}
	if err := sub.SetPendingLimits(pendingLimitMessages, pendingLimitBytes); err != nil {
		_ = sub.Unsubscribe()
		return nil, 0, err
	}
	return sub, last, nil
}

func ciRetry(ctx context.Context) bool {
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
