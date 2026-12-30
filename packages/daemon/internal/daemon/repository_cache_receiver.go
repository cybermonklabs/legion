package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	repositoryCacheStream       = "ENVOY_NOTIFICATIONS"
	repositoryCacheCatchupLimit = 7 * time.Second
	repositoryCachePullWait     = 2 * time.Second
	repositoryCachePullBatch    = 128
)

type repositoryCacheReceiver struct {
	js    jetstream.JetStream
	log   *slog.Logger
	name  string
	learn func(subject string, data []byte)

	bootFrom        time.Time
	initialized     bool
	streamCreated   time.Time
	consumerCreated time.Time
	coveredThrough  uint64
	coveredConsumer uint64
	replayAcked     map[uint64]struct{}
	coveredAt       time.Time
	generation      uint64
	lastFailure     string
}

func (w *workflowRuntime) watchRetainedRepositoryCache(ctx context.Context, js jetstream.JetStream, project string) {
	if w.roleFiles == nil && w.defaultBranches == nil {
		return
	}
	logger := w.log
	if logger == nil {
		logger = slog.Default()
	}
	r := &repositoryCacheReceiver{js: js, log: logger, learn: w.repositoryCacheRetained,
		name:     consumernames.DaemonConsumerName(project, consumernames.DaemonRepositoryCache),
		bootFrom: time.Now().Add(-repositoryCacheEventWindow)}
	life := w.life
	if life == nil {
		life = ctx
	}
	generation := js.Conn().Stats().Reconnects
	consumer := r.recover(life, generation)
	go r.run(life, consumer, generation)
}

func (r *repositoryCacheReceiver) run(ctx context.Context, consumer jetstream.Consumer, generation uint64) {
	conn := r.js.Conn()
	changes := conn.StatusChanged(nats.CONNECTED, nats.CLOSED)
	for ctx.Err() == nil && !conn.IsClosed() {
		if !conn.IsConnected() {
			select {
			case <-ctx.Done():
				return
			case <-changes:
				continue
			}
		}
		if current := conn.Stats().Reconnects; consumer == nil || current != generation {
			generation = current
			consumer = r.recover(ctx, generation)
			if consumer == nil {
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second):
					continue
				}
			}
		}
		pull, cancel := context.WithTimeout(ctx, repositoryCachePullWait)
		message, err := consumer.Next(jetstream.FetchContext(pull))
		cancel()
		if conn.Stats().Reconnects != generation || !conn.IsConnected() {
			consumer = nil
			continue
		}
		if errors.Is(err, nats.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, jetstream.ErrNoMessages) {
			if time.Since(r.coveredAt) >= time.Minute {
				consumer = r.recover(ctx, generation)
			}
			continue
		}
		if err == nil {
			err = r.record(ctx, message, true)
		}
		if err != nil && ctx.Err() == nil {
			r.unverified(err)
			consumer = nil
		}
	}
}

func (r *repositoryCacheReceiver) recover(parent context.Context, generation uint64) jetstream.Consumer {
	previousStream := r.streamCreated
	announce := r.coveredAt.IsZero() || r.lastFailure != "" || r.generation != generation
	r.generation = generation
	ctx, cancel := context.WithTimeout(parent, repositoryCacheCatchupLimit)
	defer cancel()
	consumer, err := r.catchUp(ctx)
	if err == nil && (!r.js.Conn().IsConnected() || r.js.Conn().Stats().Reconnects != generation) {
		err = errors.New("the NATS connection changed during catch-up")
	}
	if err != nil {
		r.unverified(err)
		return nil
	}
	if announce || !previousStream.Equal(r.streamCreated) {
		info := consumer.CachedInfo()
		r.log.Info("repository cache catch-up verified", "consumer", r.name, "stream_created", r.streamCreated,
			"ack_floor", info.AckFloor.Stream, "pending", info.NumPending, "ack_pending", info.NumAckPending)
	}
	r.lastFailure = ""
	return consumer
}

func (r *repositoryCacheReceiver) unverified(err error) {
	if failure := err.Error(); failure != r.lastFailure {
		r.log.Warn("repository cache catch-up unverified", "consumer", r.name, "error", err)
		r.lastFailure = failure
	}
}

func (r *repositoryCacheReceiver) catchUp(ctx context.Context) (jetstream.Consumer, error) {
	stream, err := r.js.Stream(ctx, repositoryCacheStream)
	if err != nil {
		return nil, fmt.Errorf("open notification stream: %w", err)
	}
	observed := stream.CachedInfo()
	sameStream := observed.Created.Equal(r.streamCreated)
	previous := r.coveredThrough
	hadCoverage := !r.coveredAt.IsZero()
	lost := !r.streamCreated.IsZero() && (!sameStream || hadCoverage &&
		(observed.State.LastSeq < previous ||
			repositoryCacheHistoryGap(observed.State, previous, observed.State.LastSeq, r.replayAcked)))
	if lost {
		r.historyLost(observed, true)
	}
	r.streamCreated = observed.Created
	consumer, err := stream.Consumer(ctx, r.name)
	missing := errors.Is(err, jetstream.ErrConsumerNotFound)
	if missing {
		start := jetstream.ConsumerConfig{Durable: r.name, FilterSubject: listenerwire.GitHubRepositoryCacheSubject,
			AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Second, DeliverPolicy: jetstream.DeliverByStartTimePolicy, OptStartTime: &r.bootFrom}
		if r.initialized {
			start.DeliverPolicy, start.OptStartTime = jetstream.DeliverByStartSequencePolicy, nil
			start.OptStartSeq = max(r.coveredThrough+1, observed.State.FirstSeq)
			for {
				if _, acked := r.replayAcked[start.OptStartSeq]; !acked {
					break
				}
				start.OptStartSeq++
			}
		}
		consumer, err = stream.CreateConsumer(ctx, start)
	}
	if err != nil {
		return nil, fmt.Errorf("open repository cache durable: %w", err)
	}
	info := consumer.CachedInfo()
	if info.Config.FilterSubject != listenerwire.GitHubRepositoryCacheSubject || len(info.Config.FilterSubjects) != 0 || info.Config.AckPolicy != jetstream.AckExplicitPolicy {
		return nil, fmt.Errorf("repository cache durable %s lacks its exact filter or explicit acknowledgements", r.name)
	}
	if !missing && sameStream && !r.consumerCreated.IsZero() && !info.Created.Equal(r.consumerCreated) && info.Delivered.Stream > r.coveredThrough {
		r.historyLost(observed, true)
		lost = true
	}
	r.consumerCreated = info.Created
	r.initialized = true
	if r.replayAcked == nil {
		r.replayAcked = make(map[uint64]struct{})
	}
	if err := r.drain(ctx, consumer); err != nil {
		return nil, fmt.Errorf("drain repository cache durable: %w", err)
	}
	latest, err := stream.Info(ctx)
	if err != nil {
		return nil, fmt.Errorf("confirm notification stream after catch-up: %w", err)
	}
	if hadCoverage && !lost && latest.State.NumDeleted != 0 {
		latest, err = stream.Info(ctx, jetstream.WithDeletedDetails(true))
		if err != nil {
			return nil, fmt.Errorf("read deleted notification sequences: %w", err)
		}
	}
	if !observed.Created.Equal(latest.Created) {
		return nil, errors.New("notification stream changed during catch-up")
	}
	info = consumer.CachedInfo()
	through := max(observed.State.LastSeq, info.AckFloor.Stream)
	if hadCoverage && !lost && through > previous {
		if latest.State.NumDeleted > len(latest.State.Deleted) {
			return nil, errors.New("notification stream omitted deleted sequences")
		}
		if repositoryCacheHistoryGap(latest.State, previous, through, r.replayAcked) {
			r.historyLost(latest, false)
		}
	}
	r.coveredThrough, r.coveredConsumer, r.coveredAt = through, info.Delivered.Consumer, time.Now()
	r.replayAcked = nil
	return consumer, nil
}

func repositoryCacheHistoryGap(state jetstream.StreamState, previous, through uint64, replayed map[uint64]struct{}) bool {
	if state.FirstSeq > previous+1 {
		end := min(state.FirstSeq-1, through)
		missing := end - previous
		for sequence := range replayed {
			if previous < sequence && sequence <= end {
				missing--
			}
		}
		if missing != 0 {
			return true
		}
	}
	for _, sequence := range state.Deleted {
		if _, ok := replayed[sequence]; !ok && previous < sequence && sequence <= through {
			return true
		}
	}
	return false
}

func (r *repositoryCacheReceiver) drain(ctx context.Context, consumer jetstream.Consumer) error {
	for ctx.Err() == nil {
		info, err := consumer.Info(ctx)
		if err != nil {
			return err
		}
		waiting := info.NumPending + uint64(info.NumAckPending)
		if waiting == 0 {
			return nil
		}
		pull, cancel := context.WithTimeout(ctx, repositoryCachePullWait)
		batch, err := consumer.Fetch(int(min(waiting, repositoryCachePullBatch)), jetstream.FetchContext(pull))
		if err == nil {
			for msg := range batch.Messages() {
				if err = r.record(ctx, msg, false); err != nil {
					break
				}
			}
			if err == nil {
				err = batch.Error()
			}
		}
		cancel()
		if err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, nats.ErrTimeout) {
			return err
		}
	}
	return ctx.Err()
}

func (r *repositoryCacheReceiver) record(ctx context.Context, msg jetstream.Msg, live bool) error {
	metadata, err := msg.Metadata()
	if err != nil {
		return fmt.Errorf("read repository cache message position: %w", err)
	}
	position := metadata.Sequence
	if live && position.Consumer != r.coveredConsumer+1 {
		return fmt.Errorf("repository cache expected delivery %d after acknowledgement, got %d", r.coveredConsumer+1, position.Consumer)
	}
	if live && position.Stream > r.coveredThrough+1 {
		lost, err := r.verifyLiveCoverage(ctx, position.Stream-1)
		if err != nil {
			return err
		}
		if lost != nil {
			r.historyLost(lost, false)
		}
	}
	if err := msg.Ack(); err != nil {
		return err
	}
	if r.learn != nil {
		r.learn(msg.Subject(), msg.Data())
	}
	if live {
		r.coveredThrough = max(r.coveredThrough, position.Stream)
		r.coveredConsumer = position.Consumer
	} else {
		r.replayAcked[position.Stream] = struct{}{}
	}
	return nil
}

func (r *repositoryCacheReceiver) verifyLiveCoverage(parent context.Context, through uint64) (*jetstream.StreamInfo, error) {
	ctx, cancel := context.WithTimeout(parent, repositoryCacheCatchupLimit)
	defer cancel()
	stream, err := r.js.Stream(ctx, repositoryCacheStream)
	if err != nil {
		return nil, fmt.Errorf("check live repository cache sequence gap: %w", err)
	}
	info := stream.CachedInfo()
	if info.State.NumDeleted != 0 {
		info, err = stream.Info(ctx, jetstream.WithDeletedDetails(true))
		if err != nil {
			return nil, fmt.Errorf("read deleted notification sequences: %w", err)
		}
	}
	if !info.Created.Equal(r.streamCreated) {
		return nil, errors.New("notification stream changed during live delivery")
	}
	if info.State.NumDeleted > len(info.State.Deleted) {
		return nil, errors.New("notification stream omitted deleted sequences")
	}
	if repositoryCacheHistoryGap(info.State, r.coveredThrough, through, nil) {
		return info, nil
	}
	return nil, nil
}

func (r *repositoryCacheReceiver) historyLost(info *jetstream.StreamInfo, resetCoverage bool) {
	r.log.Warn("repository cache retained history lost", "consumer", r.name, "covered_through", r.coveredThrough,
		"stream_first", info.State.FirstSeq, "stream_created", info.Created)
	if resetCoverage {
		r.coveredThrough, r.coveredConsumer = 0, 0
		r.coveredAt, r.consumerCreated = time.Time{}, time.Time{}
		r.replayAcked = nil
	}
}
