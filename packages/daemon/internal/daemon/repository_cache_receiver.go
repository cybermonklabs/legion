package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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

func (c *repositoryCacheCatchup) lockLookup(ctx context.Context, cache *sync.Mutex) {
	if c == nil {
		cache.Lock()
		return
	}
	var timer *time.Timer
	for {
		c.mu.Lock()
		if !c.conn.IsConnected() || !c.pending && c.generation == c.conn.Stats().Reconnects {
			break
		}
		changed := c.changed
		c.mu.Unlock()
		if timer == nil {
			timer = time.NewTimer(repositoryCacheCatchupLimit)
			defer timer.Stop()
		}
		select {
		case <-ctx.Done():
		case <-timer.C:
		case <-changed:
			continue
		}
		c.mu.Lock()
		break
	}
	cache.Lock()
	c.mu.Unlock()
}

type repositoryCacheReceiver struct {
	workflow *workflowRuntime
	js       jetstream.JetStream
	gate     *repositoryCacheCatchup
	log      *slog.Logger
	name     string

	bootFrom        time.Time
	initialized     bool
	streamCreated   time.Time
	consumerCreated time.Time
	coveredThrough  uint64
	coveredConsumer uint64
	replayAcked     map[uint64]struct{}
	coveredAt       time.Time
	seen            repositoryCacheDeliveries
	lastFailure     string
}

func (w *workflowRuntime) watchRepositoryCache(ctx context.Context, js jetstream.JetStream, project string) {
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
		w.defaultBranches.replay.Store(gate)
	}
	r := &repositoryCacheReceiver{workflow: w, js: js, gate: gate, log: logger,
		name:     consumernames.DaemonConsumerName(project, consumernames.DaemonRepositoryCache),
		bootFrom: time.Now().Add(-repositoryCacheEventWindow)}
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
			err = r.record(ctx, message, true)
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
	previous := r.coveredThrough
	hadCoverage := !r.coveredAt.IsZero()
	lost := !r.streamCreated.IsZero() && (!sameStream || hadCoverage &&
		(observed.State.LastSeq < previous ||
			repositoryCacheHistoryGap(observed.State, previous, observed.State.LastSeq, r.replayAcked)))
	if lost {
		r.gate.set(generation, true)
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
	r.gate.set(generation, true)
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
	var lost *jetstream.StreamInfo
	if live && position.Stream > r.coveredThrough+1 {
		lost, err = r.verifyLiveCoverage(ctx, position.Stream-1)
		if err != nil {
			return err
		}
	}
	// A lookup must see both invalidations from a live gap or neither.
	if lost != nil {
		r.gate.mu.Lock()
		r.historyLost(lost, false)
	}
	if _, acked := r.replayAcked[position.Stream]; !acked && position.Stream > r.coveredThrough {
		r.workflow.repositoryCacheEvent(msg.Subject(), msg.Data(), &r.seen, !live || lost != nil)
	}
	if lost != nil {
		r.gate.mu.Unlock()
	}
	if err := msg.Ack(); err != nil {
		return err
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

func (r *repositoryCacheReceiver) historyLost(info *jetstream.StreamInfo, discardNotices bool) {
	r.log.Warn("repository cache retained history lost", "consumer", r.name, "covered_through", r.coveredThrough,
		"stream_first", info.State.FirstSeq, "stream_created", info.Created)
	if discardNotices {
		r.coveredThrough, r.coveredConsumer = 0, 0
		r.coveredAt, r.consumerCreated = time.Time{}, time.Time{}
		r.replayAcked = nil
		r.seen = repositoryCacheDeliveries{}
	}
	if files := r.workflow.roleFiles; files != nil {
		files.mu.Lock()
		if discardNotices {
			clear(files.pushes)
		}
		recovery := repositoryCacheEvent{until: files.now().Add(repositoryCacheEventWindow), recovery: true}
		for key, kept := range files.heads {
			previous := kept.lastKnownCommit()
			if previous != "" {
				recovery.previous = previous
				files.pushes[key] = recovery
			}
			files.expireHead(key, previous)
		}
		files.mu.Unlock()
	}
	if branches := r.workflow.defaultBranches; branches != nil {
		branches.mu.Lock()
		if discardNotices {
			clear(branches.events)
		}
		clear(branches.pending)
		now := branches.now()
		for key, kept := range branches.read {
			branches.events[defaultBranchEventKey{name: key}] = repositoryCacheEvent{
				until: now.Add(repositoryCacheEventWindow), previous: kept.repository.DefaultBranch, recovery: true,
			}
			kept.at, kept.recheckAt, kept.recoveryRead = time.Time{}, time.Time{}, false
			kept.recoveryRecheck = repositoryCacheRecoveryRecheck{}
			kept.recoveryPending = nil
			branches.read[key] = kept
		}
		branches.mu.Unlock()
	}
}

const repositoryCacheDeliveriesKept = 4096

type repositoryCacheDeliveries struct {
	ids   map[string]struct{}
	order []string
	next  int
}

func (d *repositoryCacheDeliveries) duplicate(id string) bool {
	if id == "" {
		return false
	}
	if _, ok := d.ids[id]; ok {
		return true
	}
	if d.ids == nil {
		d.ids = make(map[string]struct{}, repositoryCacheDeliveriesKept)
	}
	if len(d.order) < repositoryCacheDeliveriesKept {
		d.order = append(d.order, id)
	} else {
		delete(d.ids, d.order[d.next])
		d.order[d.next] = id
		d.next = (d.next + 1) % len(d.order)
	}
	d.ids[id] = struct{}{}
	return false
}
