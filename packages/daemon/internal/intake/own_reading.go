package intake

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/natsconn"
)

const pinHeader = "Nats-Pin-Id"

type ownReading struct {
	beginning sync.Mutex
	end       context.CancelFunc
	closed    chan struct{}
	err       error
}

func consumeOwn(consumer jetstream.Consumer, js jetstream.JetStream, spec ConsumerSpec, take func(jetstream.Msg, *jetstream.MsgMetadata)) (*ownReading, error) {
	info := consumer.CachedInfo()
	stopped := fmt.Errorf("durable consumer %s stopped unexpectedly", info.Name)
	conn := js.Conn()
	own := natsconn.NewOwnDeliveries(info.Stream, info.Name, spec.Logger, spec.Clock)
	var renew chan struct{}
	var inHand sync.Mutex
	running, end := context.WithCancel(context.Background())
	begin := func(consumer jetstream.Consumer) (jetstream.ConsumeContext, error) {
		asked := make(chan struct{}, 1)
		renew = asked
		askForNew := func() {
			select {
			case asked <- struct{}{}:
			default:
			}
		}
		// arch: receives id=dispatch-daemon-issue-events at="Legion daemon"
		// arch: receives id=listener-daemon-wake at="Legion daemon"
		return consumer.Consume(func(message jetstream.Msg) {
			inHand.Lock()
			defer inHand.Unlock()
			if running.Err() != nil {
				return
			}
			if message.Headers().Get(pinHeader) != "" {
				askForNew()
			}
			if metadata, delivered := own.OfJetStream(message); delivered {
				take(message, metadata)
			}
		}, jetstream.PullMaxMessages(consumerFetchBatch), jetstream.AbortOnMissingResource(), jetstream.ConsumeErrHandler(func(_ jetstream.ConsumeContext, err error) {
			if errors.Is(err, jetstream.ErrNoHeartbeat) {
				askForNew()
			}
		}))
	}
	broke, changed := conn.StatusChanged(nats.RECONNECTING), conn.StatusChanged(nats.CONNECTED, nats.CLOSED)
	unwatch := func() {
		conn.RemoveStatusListener(broke)
		conn.RemoveStatusListener(changed)
	}
	consuming, err := begin(consumer)
	if err != nil {
		end()
		unwatch()
		return nil, err
	}
	reading := &ownReading{end: end, closed: make(chan struct{}), err: stopped}
	go func() {
		defer func() {
			end()
			inHand.Lock()
			defer inHand.Unlock()
			close(reading.closed)
		}()
		defer unwatch()
		for {
			closed := consuming.Closed()
			select {
			case <-running.Done():
				consuming.Stop()
				<-closed
				return
			case <-closed:
				if len(renew) == 0 {
					return
				}
			case <-broke:
				consuming.Drain()
			case <-renew:
				consuming.Drain()
			}
			var err error
			for {
				if !endedAndConnected(running, closed, conn, broke, changed) {
					return
				}
				if consumer, err = lookUpAgain(running, js, info.Name, spec.Logger); len(broke) == 0 {
					break
				}
			}
			reading.beginning.Lock()
			if running.Err() != nil {
				reading.beginning.Unlock()
				return
			}
			if err == nil {
				consuming, err = begin(consumer)
			}
			reading.beginning.Unlock()
			if err != nil {
				reading.err = fmt.Errorf("%w: %w", stopped, err)
				return
			}
		}
	}()
	return reading, nil
}

func endedAndConnected(ctx context.Context, closed <-chan struct{}, conn *nats.Conn, broke, changed <-chan nats.Status) bool {
	select {
	case <-ctx.Done():
		return false
	case <-closed:
	}
	for forget(broke); !conn.IsConnected(); forget(broke) {
		select {
		case <-ctx.Done():
			return false
		case <-changed:
			if conn.IsClosed() {
				return false
			}
		}
	}
	return true
}

func forget(reports <-chan nats.Status) {
	for len(reports) > 0 {
		<-reports
	}
}

func (r *ownReading) Stop() {
	r.beginning.Lock()
	defer r.beginning.Unlock()
	r.end()
}

func (r *ownReading) wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		r.Stop()
		<-r.closed
		return nil
	case <-r.closed:
		if ctx.Err() != nil {
			return nil
		}
		return r.err
	}
}

const (
	lookupWait     = 250 * time.Millisecond
	lookupWaitMost = 5 * time.Second
)

func lookUpAgain(ctx context.Context, js jetstream.JetStream, name string, logger *slog.Logger) (jetstream.Consumer, error) {
	for wait := lookupWait; ; wait = min(2*wait, lookupWaitMost) {
		consumer, err := js.Consumer(ctx, notificationStream, name)
		eventline.APIError("lookUpAgain", "CONSUMER.INFO", err)
		if err == nil || errors.Is(err, jetstream.ErrConsumerNotFound) || errors.Is(err, jetstream.ErrStreamNotFound) || errors.Is(err, nats.ErrConnectionClosed) {
			return consumer, err
		}
		logger.Warn("intake: the lookup of a durable consumer failed and is tried again", "consumer", name, "wait", wait, "error", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}
