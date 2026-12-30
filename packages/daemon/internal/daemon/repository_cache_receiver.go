package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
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

type repositoryCacheCatchup struct {
	conn       *nats.Conn
	mu         sync.Mutex
	generation uint64
	pending    bool
	changed    chan struct{}
}

func (c *repositoryCacheCatchup) set(generation uint64, pending bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generation != generation || c.pending != pending {
		c.generation, c.pending = generation, pending
		close(c.changed)
		c.changed = make(chan struct{})
	}
}

func (c *repositoryCacheCatchup) wait(ctx context.Context) {
	if c == nil {
		return
	}
	var timer *time.Timer
	for c.conn.IsConnected() {
		c.mu.Lock()
		if !c.pending && c.generation == c.conn.Stats().Reconnects {
			c.mu.Unlock()
			return
		}
		changed := c.changed
		c.mu.Unlock()
		if timer == nil {
			timer = time.NewTimer(repositoryCacheCatchupLimit)
			defer timer.Stop()
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			return
		case <-changed:
		}
	}
}

type repositoryCacheReceiver struct {
	workflow    *workflowRuntime
	js          jetstream.JetStream
	gate        *repositoryCacheCatchup
	log         *slog.Logger
	name        string
	dialOverlap func(string) (*nats.Conn, error)

	bootFrom        time.Time
	bootCovered     bool
	streamCreated   time.Time
	consumerCreated time.Time
	coveredThrough  uint64
	coveredAt       time.Time
	seen            repositoryCacheDeliveries
	lastFailure     string
}

func (w *workflowRuntime) watchRepositoryCache(ctx context.Context, js jetstream.JetStream, project string, dialOverlap func(string) (*nats.Conn, error)) {
	if w.roleFiles == nil && w.defaultBranches == nil {
		return
	}
	logger := w.log
	if logger == nil {
		logger = slog.Default()
	}
	gate := &repositoryCacheCatchup{conn: js.Conn(), changed: make(chan struct{}), pending: true}
	if w.roleFiles != nil {
		w.roleFiles.replay.Store(gate)
	}
	if w.defaultBranches != nil {
		w.defaultBranches.mu.Lock()
		w.defaultBranches.log = logger
		w.defaultBranches.mu.Unlock()
		w.defaultBranches.replay.Store(gate)
	}
	r := &repositoryCacheReceiver{workflow: w, js: js, gate: gate, log: logger,
		name:        consumernames.DaemonConsumerName(project, consumernames.DaemonRepositoryCache),
		dialOverlap: dialOverlap, bootFrom: time.Now().Add(-repositoryCacheEventWindow)}
	generation := js.Conn().Stats().Reconnects
	consumer := r.recover(ctx, generation)
	life := w.life
	if life == nil {
		life = ctx
	}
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
			err = r.record(message, true)
		}
		if err != nil && ctx.Err() == nil {
			r.unverified(generation, err)
			consumer = nil
		}
	}
}

func (r *repositoryCacheReceiver) recover(parent context.Context, generation uint64) jetstream.Consumer {
	previousStream := r.streamCreated
	announce := r.coveredAt.IsZero() || r.lastFailure != ""
	r.gate.mu.Lock()
	announce = announce || r.gate.generation != generation
	r.gate.mu.Unlock()
	if r.lastFailure == "" {
		r.gate.set(generation, true)
	}
	ctx, cancel := context.WithTimeout(parent, repositoryCacheCatchupLimit)
	defer cancel()
	consumer, err := r.catchUp(ctx, generation)
	if err == nil && (!r.js.Conn().IsConnected() || r.js.Conn().Stats().Reconnects != generation) {
		err = errors.New("the NATS connection changed during catch-up")
	}
	if err != nil {
		r.unverified(generation, err)
		return nil
	}
	r.gate.set(generation, false)
	if announce || !previousStream.Equal(r.streamCreated) {
		info := consumer.CachedInfo()
		r.log.Info("repository cache catch-up verified", "consumer", r.name, "stream_created", r.streamCreated,
			"ack_floor", info.AckFloor.Stream, "pending", info.NumPending, "ack_pending", info.NumAckPending)
	}
	r.lastFailure = ""
	return consumer
}

func (r *repositoryCacheReceiver) unverified(generation uint64, err error) {
	r.gate.set(generation, false)
	if failure := err.Error(); failure != r.lastFailure {
		r.log.Warn("repository cache catch-up unverified", "consumer", r.name, "error", err)
		r.lastFailure = failure
	}
}

func (r *repositoryCacheReceiver) catchUp(ctx context.Context, generation uint64) (jetstream.Consumer, error) {
	stream, err := r.js.Stream(ctx, repositoryCacheStream)
	if err != nil {
		return nil, fmt.Errorf("open notification stream: %w", err)
	}
	observed := stream.CachedInfo()
	sameStream := observed.Created.Equal(r.streamCreated)
	if !r.streamCreated.IsZero() && (!sameStream || !r.coveredAt.IsZero() &&
		(observed.State.FirstSeq > r.coveredThrough+1 || observed.State.LastSeq < r.coveredThrough)) {
		r.historyLost(observed)
	}
	r.streamCreated = observed.Created
	consumer, err := stream.Consumer(ctx, r.name)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		start := jetstream.ConsumerConfig{Durable: r.name, FilterSubject: listenerwire.GitHubRepositoryCacheSubject,
			AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Second, DeliverPolicy: jetstream.DeliverByStartTimePolicy, OptStartTime: &r.bootFrom}
		if r.bootCovered && (sameStream || observed.State.Msgs != 0) {
			start.DeliverPolicy, start.OptStartTime = jetstream.DeliverByStartSequencePolicy, nil
			start.OptStartSeq = max(r.coveredThrough+1, observed.State.FirstSeq)
		} else if r.bootCovered {
			from := time.Now().Add(-repositoryCacheEventWindow)
			start.OptStartTime = &from
		}
		consumer, err = stream.CreateConsumer(ctx, start)
		if err == nil {
			r.bootCovered = true
		}
	}
	if err != nil {
		return nil, fmt.Errorf("open repository cache durable: %w", err)
	}
	info := consumer.CachedInfo()
	if info.Config.FilterSubject != listenerwire.GitHubRepositoryCacheSubject || len(info.Config.FilterSubjects) != 0 || info.Config.AckPolicy != jetstream.AckExplicitPolicy {
		return nil, fmt.Errorf("repository cache durable %s lacks its exact filter or explicit acknowledgements", r.name)
	}
	r.gate.set(generation, true)
	if sameStream && !r.consumerCreated.IsZero() && !info.Created.Equal(r.consumerCreated) && info.Delivered.Stream > r.coveredThrough {
		r.historyLost(observed)
	}
	r.consumerCreated = info.Created
	if !r.bootCovered {
		if err := r.replayOverlap(ctx); err != nil {
			return nil, fmt.Errorf("read cold boot overlap: %w", err)
		}
		r.bootCovered = true
	}
	if err := r.drain(ctx, consumer, true); err != nil {
		return nil, fmt.Errorf("drain repository cache durable: %w", err)
	}
	latest, err := stream.Info(ctx)
	if err != nil {
		return nil, fmt.Errorf("confirm notification stream after catch-up: %w", err)
	}
	if !observed.Created.Equal(latest.Created) {
		return nil, errors.New("notification stream changed during catch-up")
	}
	r.coveredThrough, r.coveredAt = max(observed.State.LastSeq, consumer.CachedInfo().AckFloor.Stream), time.Now()
	return consumer, nil
}

func (r *repositoryCacheReceiver) replayOverlap(ctx context.Context) error {
	name := consumernames.FreshName(r.name)
	logical, suffix, _ := strings.Cut(name, "~")
	conn, err := r.dialOverlap(logical + "/" + suffix)
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		return err
	}
	consumer, err := js.CreateConsumer(ctx, repositoryCacheStream, jetstream.ConsumerConfig{
		Name: name, FilterSubject: listenerwire.GitHubRepositoryCacheSubject, AckPolicy: jetstream.AckNonePolicy, MemoryStorage: true,
		DeliverPolicy: jetstream.DeliverByStartTimePolicy, OptStartTime: &r.bootFrom, InactiveThreshold: repositoryCacheEventWindow,
	})
	if err != nil {
		return err
	}
	return r.drain(ctx, consumer, false)
}

func (r *repositoryCacheReceiver) drain(ctx context.Context, consumer jetstream.Consumer, ack bool) error {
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
				if err = r.record(msg, ack); err != nil {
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

func (r *repositoryCacheReceiver) record(msg jetstream.Msg, ack bool) error {
	metadata, err := msg.Metadata()
	if err != nil {
		return fmt.Errorf("read repository cache message position: %w", err)
	}
	r.workflow.repositoryCacheEvent(msg.Subject(), msg.Data(), metadata.Sequence.Stream, &r.seen)
	if ack {
		return msg.Ack()
	}
	return nil
}

func (r *repositoryCacheReceiver) historyLost(info *jetstream.StreamInfo) {
	r.log.Warn("repository cache retained history lost", "consumer", r.name, "covered_through", r.coveredThrough,
		"stream_first", info.State.FirstSeq, "stream_created", info.Created)
	r.coveredThrough, r.coveredAt, r.consumerCreated = 0, time.Time{}, time.Time{}
	r.seen = repositoryCacheDeliveries{}
	if files := r.workflow.roleFiles; files != nil {
		files.mu.Lock()
		clear(files.pushes)
		for key, kept := range files.heads {
			files.heads[key] = &repositoryRoleHead{confirmed: kept.confirmed}
		}
		files.mu.Unlock()
	}
	if branches := r.workflow.defaultBranches; branches != nil {
		branches.mu.Lock()
		clear(branches.events)
		clear(branches.pending)
		for key, kept := range branches.read {
			kept.at, kept.recheckAt, kept.event, kept.err = time.Time{}, time.Time{}, repositoryCacheEvent{}, nil
			branches.read[key] = kept
		}
		branches.mu.Unlock()
	}
}
