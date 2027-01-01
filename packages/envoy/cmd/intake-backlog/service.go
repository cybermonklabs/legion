package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
)

var errConflict = errors.New("checkpoint generation changed")

const (
	pollNativeEvery             = 30 * time.Second
	maxPending                  = 64 * pullBatchSize
	countPullers                = 6
	staleReadiness              = 3 * checkpointInterval
	firstCheckpointWriteTimeout = 30 * time.Second
)

type checkpointObject struct {
	object *storage.ObjectHandle
}

func (s checkpointObject) load(ctx context.Context) (checkpoint, int64, error) {
	attrs, err := s.object.Attrs(ctx)
	if err != nil {
		return checkpoint{}, 0, fmt.Errorf("read checkpoint metadata: %w", err)
	}
	if attrs.Generation <= 0 {
		return checkpoint{}, 0, errors.New("checkpoint metadata did not name a generation")
	}
	reader, err := s.object.Generation(attrs.Generation).NewReader(ctx)
	if err != nil {
		return checkpoint{}, 0, fmt.Errorf("read checkpoint generation: %w", err)
	}
	defer reader.Close()
	body, err := io.ReadAll(io.LimitReader(reader, maxCheckpointBytes+1))
	if err != nil {
		return checkpoint{}, 0, fmt.Errorf("read checkpoint body: %w", err)
	}
	state, err := decodeCheckpoint(body, attrs.Created)
	if err != nil {
		return checkpoint{}, 0, fmt.Errorf("decode checkpoint: %w", err)
	}
	for l := range laneCount {
		state.Lanes[l].NativeOK = false
	}
	return state, attrs.Generation, nil
}

func (s checkpointObject) replace(ctx context.Context, generation int64, body []byte) (int64, error) {
	if generation <= 0 {
		return 0, errors.New("checkpoint replacement requires a loaded generation")
	}
	writing, cancel := context.WithCancel(ctx)
	defer cancel()
	writer := s.object.If(storage.Conditions{GenerationMatch: generation}).NewWriter(writing)
	writer.ContentType = "application/json"
	writer.ChunkSize = 0
	if _, err := writer.Write(body); err != nil {
		cancel()
		_ = writer.Close()
		return 0, checkpointWriteError(err)
	}
	if err := writer.Close(); err != nil {
		return 0, checkpointWriteError(err)
	}
	attrs := writer.Attrs()
	if attrs == nil || attrs.Generation <= 0 || attrs.Generation == generation {
		return 0, errors.New("checkpoint write did not confirm a new generation")
	}
	return attrs.Generation, nil
}

func checkpointWriteError(err error) error {
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) && apiErr.Code == http.StatusPreconditionFailed {
		return errConflict
	}
	return fmt.Errorf("replace checkpoint: %w", err)
}

type checkpointWriter interface {
	replace(context.Context, int64, []byte) (int64, error)
}

type evaluator struct {
	store             checkpointWriter
	generation        int64
	checkpointWritten bool
	state             checkpoint
	ack               func(context.Context, []string) error
	emit              func(reading) error
	logger            *slog.Logger
	countPending      bool
	relayRequired     bool
	relayAt           time.Time
	lateUntil         time.Time
}

func (e *evaluator) commit(ctx context.Context, now time.Time, pending []delivery, native *nativeRead) error {
	started := time.Now()
	if err := ctx.Err(); err != nil {
		return err
	}
	if now.UnixNano() < e.state.Last {
		return errors.New("clock is behind the durable checkpoint")
	}
	if !e.state.initial && now.UnixNano()-e.state.Last > int64(historyWindow) {
		for l := range laneCount {
			e.state.Lanes[l].BlindThrough = now.UnixNano()
		}
	}
	var dropped, missingPublication int
	var oldestPublication time.Time
	ids := make([]string, 0, len(pending))
	events := make([]countEvent, 0, len(pending))
	latestAcceptable := now.Add(checkpointInterval)
	add := func(member countMember) {
		if member.published.IsZero() {
			missingPublication++
		} else if oldestPublication.IsZero() || member.published.Before(oldestPublication) {
			oldestPublication = member.published
		}
		if member.event == nil || member.event.At > latestAcceptable.UnixNano() {
			dropped++
			return
		}
		event := *member.event
		event.late = !member.published.IsZero() && now.Sub(member.published) > countSettle
		events = append(events, event)
	}
	for _, d := range pending {
		ids = append(ids, d.ackID)
		switch {
		case !e.relayRequired:
			add(countMember{event: d.event, published: d.published})
		case d.batch == nil:
			add(countMember{})
		default:
			if !d.batch.observed.After(latestAcceptable) && d.batch.observed.After(e.relayAt) {
				e.relayAt = d.batch.observed
			}
			for _, member := range d.batch.members {
				add(member)
			}
		}
	}
	if dropped > 0 {
		for l := range laneCount {
			e.state.Lanes[l].BlindThrough = now.UnixNano()
		}
	}
	late, err := e.state.apply(now, events)
	if err != nil {
		return err
	}
	if late {
		e.lateUntil = now.Add(maxCountLag)
	}
	relayAge := now.Sub(e.relayAt)
	relayWaiting := e.relayRequired && relayAge > countSettle
	waiting := e.countPending || relayWaiting
	coverage := countCoverage{
		relayUnavailable: e.relayRequired && relayAge > countSettle+maxCountLag,
		delayed:          waiting || now.Before(e.lateUntil),
	}
	var results [laneCount]reading
	for l := range laneCount {
		if native != nil && !waiting {
			e.state.reconcile(l, now, native.samples[l])
		}
		results[l] = e.state.evaluate(l, now, coverage, e.relayRequired)
	}
	e.state.Last = now.UnixNano()
	e.state.initial = false
	encodeStarted := time.Now()
	body, err := json.Marshal(e.state)
	encodeTime := time.Since(encodeStarted)
	if err != nil {
		return fmt.Errorf("encode checkpoint: %w", err)
	}
	if len(body) > maxCheckpointBytes {
		return errors.New("checkpoint exceeds its size bound")
	}
	writeStarted := time.Now()
	timeout := checkpointInterval
	if !e.checkpointWritten {
		// A starting process can have to replace a full checkpoint over a fresh storage connection.
		timeout = firstCheckpointWriteTimeout
	}
	write, stopWrite := context.WithTimeout(ctx, timeout)
	generation, err := e.store.replace(write, e.generation, body)
	durableAt := time.Now()
	stopWrite()
	if err != nil {
		return err
	}
	e.generation = generation
	e.checkpointWritten = true
	if err := ctx.Err(); err != nil {
		return err
	}
	if dropped > 0 && e.logger != nil {
		e.logger.Warn("intake backlog count records rejected", "records", dropped)
	}
	for _, result := range results {
		if err := e.emit(result); err != nil {
			return fmt.Errorf("report checkpointed backlog state: %w", err)
		}
	}
	ackStarted := time.Now()
	var ackErr error
	if len(ids) > 0 {
		confirm, stopConfirm := context.WithTimeout(ctx, checkpointInterval)
		ackErr = e.ack(confirm, ids)
		stopConfirm()
	}
	ackFinished := time.Now()
	if e.logger != nil && (len(ids) != 0 || relayWaiting) {
		var age, durableAge time.Duration
		if !oldestPublication.IsZero() {
			age, durableAge = now.Sub(oldestPublication), durableAt.Sub(oldestPublication)
		}
		e.logger.Info("intake backlog checkpoint",
			"generation", generation, "tick_ns", now.UnixNano(), "durable_ns", durableAt.UnixNano(),
			"journal", len(e.state.Lanes[ci].Journal)+len(e.state.Lanes[other].Journal),
			"pending", len(events)+dropped, "parsed", len(events), "rejected", dropped, "ack_ids", len(ids),
			"ack_ok", ackErr == nil, "ack_started_ns", ackStarted.UnixNano(), "ack_report_ns", ackFinished.UnixNano(),
			"ack_ns", ackFinished.Sub(ackStarted).Nanoseconds(), "missing_publish_time", missingPublication,
			"max_publish_age_ns", age.Nanoseconds(), "max_publish_to_durable_ns", durableAge.Nanoseconds(),
			"compute_ns", encodeStarted.Sub(started).Nanoseconds(), "encode_ns", encodeTime.Nanoseconds(),
			"durable_write_ns", durableAt.Sub(writeStarted).Nanoseconds(),
			"capacity_waiting", e.countPending, "relay_waiting", relayWaiting)
	}
	if ackErr != nil {
		return fmt.Errorf("acknowledge checkpointed count records: %w", ackErr)
	}
	return nil
}

type serviceHealth struct {
	last atomic.Int64
}

func (s *serviceHealth) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		last := s.last.Load()
		if last != 0 && time.Since(time.Unix(0, last)) > staleReadiness {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if time.Since(time.Unix(0, s.last.Load())) > staleReadiness {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

func pullCounts(ctx context.Context, pull func(context.Context) ([]delivery, error), batches chan<- []delivery) error {
	for ctx.Err() == nil {
		call, stop := context.WithTimeout(ctx, checkpointInterval)
		batch, err := pull(call)
		stop()
		if err != nil {
			return fmt.Errorf("pull count subscription: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case batches <- batch:
		}
		if len(batch) == 0 {
			timer := time.NewTimer(time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	return ctx.Err()
}

func (e *evaluator) run(ctx context.Context, source countSubscription, monitor monitorReader, health *serviceHealth) error {
	ctx, cancel := context.WithCancel(ctx)
	var pullers sync.WaitGroup
	defer func() {
		cancel()
		pullers.Wait()
	}()
	defer health.last.Store(0)
	batches := make(chan []delivery, 4)
	pullResult := make(chan error, countPullers)
	pull := source.pull
	if e.relayRequired {
		pull = source.pullBatches
	}
	for range countPullers {
		pullers.Go(func() {
			pullResult <- pullCounts(ctx, pull, batches)
		})
	}

	polls := make(chan nativeRead, 1)
	polling := false
	startPoll := func(now time.Time) {
		if polling {
			return
		}
		polling = true
		var from [laneCount]time.Time
		for l := range laneCount {
			from[l] = time.Unix(0, e.state.Lanes[l].NativeAt).UTC()
		}
		go func() {
			readCtx, stop := context.WithTimeout(ctx, checkpointInterval)
			defer stop()
			polls <- monitor.read(readCtx, now, from)
		}()
	}
	startPoll(time.Now())
	checkpoints := time.NewTicker(checkpointInterval)
	defer checkpoints.Stop()
	nativePolls := time.NewTicker(pollNativeEvery)
	defer nativePolls.Stop()
	var native *nativeRead
	var pending []delivery
	var lastPull time.Time
	var pendingMembers int
	stage := func(batch []delivery) {
		lastPull = time.Now()
		pending = append(pending, batch...)
		for _, item := range batch {
			if item.batch != nil {
				pendingMembers += len(item.batch.members)
			}
		}
	}
	hasRoom := func() bool {
		return len(pending) <= maxPending-pullBatchSize && pendingMembers < maxPending
	}
	for {
		in := batches
		if !hasRoom() {
			in = nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-pullResult:
			return err
		case batch := <-in:
			stage(batch)
		case <-nativePolls.C:
			startPoll(time.Now())
		case observations := <-polls:
			polling = false
			native = &observations
			if observations.failed {
				e.logger.Warn("intake backlog native measurement read failed")
			}
		case <-checkpoints.C:
		drain:
			for hasRoom() {
				select {
				case batch := <-batches:
					stage(batch)
				default:
					break drain
				}
			}
			e.countPending = len(batches) != 0
			now := time.Now()
			if now.Sub(lastPull) > staleReadiness {
				if lastPull.IsZero() {
					continue
				}
				return errors.New("count subscription stopped returning pull results")
			}
			if err := e.commit(ctx, now, pending, native); err != nil {
				return err
			}
			health.last.Store(time.Now().UnixNano())
			clear(pending)
			pending = pending[:0]
			pendingMembers = 0
			if !e.countPending {
				native = nil
			}
		}
	}
}
