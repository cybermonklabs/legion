package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
)

const (
	takeoverRecoveryRequestLimit        = 1024
	takeoverRecoveryFormerHolderLimit   = 200
	takeoverRecoveryScanBatchLimit      = 1024
	takeoverRecoveryScanRetryBatchLimit = takeoverRecoveryScanBatchLimit / 2
	takeoverRecoveryScanBatchesPerPass  = 2
	takeoverRecoveryScanReplies         = 1025
	takeoverRecoveryScanBytes           = 4 << 20
	takeoverRecoveryScanWait            = 2 * time.Second
	takeoverRecoveryScanInactive        = 30 * time.Second
)

// takeoverRecoveryRequestBudget is one scheduled sweep's shared allowance for requests that
// recover a record after its first hour. Callers take a slot before they send the request.
type takeoverRecoveryRequestBudget struct {
	mu       sync.Mutex
	requests int
}

func newTakeoverRecoveryRequestBudget() *takeoverRecoveryRequestBudget {
	return &takeoverRecoveryRequestBudget{}
}

func (b *takeoverRecoveryRequestBudget) take() bool {
	return b.takeMany(1)
}

func (b *takeoverRecoveryRequestBudget) takeMany(requests int) bool {
	if requests < 1 {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if requests > takeoverRecoveryRequestLimit-b.requests {
		return false
	}
	b.requests += requests
	return true
}

func (b *takeoverRecoveryRequestBudget) used() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.requests
}

func logTakeoverRecoveryBudget(cfg listenerDeliveryHandlerConfig, phase string, budget *takeoverRecoveryRequestBudget) {
	if cfg.logger == nil {
		return
	}
	cfg.logger.LogEvent(slog.LevelDebug, "listener takeover recovery budget",
		slog.String("phase", phase),
		slog.String("budget", fmt.Sprintf("%p", budget)),
		slog.Int("used", budget.used()))
}

// takeoverRecoverySweepState remembers records that still need a former-holder scan. It is owned
// by one kept-role sweep loop.
type takeoverRecoverySweepState struct {
	next    int
	records map[string]int
	pending map[string]struct{}
}

// nextBatches chooses up to two batches of former-holder subjects. A partial scan's unobserved
// subjects have the next turn in batches half the normal size, before ordinary rotation continues.
func (s *takeoverRecoverySweepState) nextBatches(subjects []string) [][]string {
	subjects = slices.Clone(subjects)
	slices.Sort(subjects)
	subjects = slices.Compact(subjects)
	if len(subjects) == 0 {
		s.next = 0
		s.pending = nil
		return nil
	}
	known := make(map[string]struct{}, len(subjects))
	for _, subject := range subjects {
		known[subject] = struct{}{}
	}
	retrySet := make(map[string]struct{}, len(s.pending))
	for subject := range s.pending {
		if _, ok := known[subject]; ok {
			retrySet[subject] = struct{}{}
		}
	}
	retry := slices.Collect(maps.Keys(retrySet))
	slices.Sort(retry)
	s.pending = nil
	batches := make([][]string, 0, takeoverRecoveryScanBatchesPerPass)
	for len(retry) > 0 && len(batches) < takeoverRecoveryScanBatchesPerPass {
		n := min(len(retry), takeoverRecoveryScanRetryBatchLimit)
		batches = append(batches, retry[:n])
		retry = retry[n:]
	}
	for _, subject := range retry {
		s.deferSubject(subject)
	}
	ordinary := make([]string, 0, len(subjects)-len(retrySet))
	for _, subject := range subjects {
		if _, retry := retrySet[subject]; !retry {
			ordinary = append(ordinary, subject)
		}
	}
	if len(ordinary) == 0 {
		s.next = 0
		return batches
	}
	if s.next >= len(ordinary) {
		s.next = 0
	}
	end := min(len(ordinary), s.next+(takeoverRecoveryScanBatchesPerPass-len(batches))*takeoverRecoveryScanBatchLimit)
	selected := ordinary[s.next:end]
	s.next = end
	if s.next == len(ordinary) {
		s.next = 0
	}
	for len(selected) != 0 {
		n := min(len(selected), takeoverRecoveryScanBatchLimit)
		batches = append(batches, selected[:n])
		selected = selected[n:]
	}
	return batches
}

func (s *takeoverRecoverySweepState) deferSubject(subject string) {
	if s.pending == nil {
		s.pending = make(map[string]struct{})
	}
	s.pending[subject] = struct{}{}
}

func (s *takeoverRecoverySweepState) deferUnobserved(subjects []string, present map[string]struct{}) {
	for _, subject := range subjects {
		if _, observed := present[subject]; !observed {
			s.deferSubject(subject)
		}
	}
}

func (s *takeoverRecoverySweepState) nextRecord(subject string, records []bus.StoredTakeoverRecord) bus.StoredTakeoverRecord {
	if s.records == nil {
		s.records = make(map[string]int)
	}
	next := s.records[subject] % len(records)
	s.records[subject] = (next + 1) % len(records)
	return records[next]
}

// takeoverRecoveryScanNames returns the only consumer names recovery scans may create. The edge
// and Dispatch listeners do not hold the consumer grant and therefore create none.
func takeoverRecoveryScanNames(machine string, edge bool) []string {
	if edge {
		return nil
	}
	switch machine {
	case "gke", "envoy-hub":
		return []string{"takeover-recovery-" + machine + "-0", "takeover-recovery-" + machine + "-1"}
	default:
		return nil
	}
}

type takeoverRecoverySubjectScan struct {
	present         map[string]struct{}
	complete        bool
	capacityRefused bool
	maxConsumers    int
	consumerCount   int
}

func (s takeoverRecoverySubjectScan) has(subject string) bool {
	_, ok := s.present[subject]
	return ok
}

func takeoverRecoveryScanHasCapacity(stream *nats.StreamInfo) bool {
	return stream.Config.MaxConsumers <= 0 || stream.Config.MaxConsumers-stream.State.Consumers > 4
}

// takeoverRecoveryScanConsumerConfig returns the only configuration a recovery scan may create.
// The create-only request refuses a consumer an earlier or concurrent scan already owns.
func takeoverRecoveryScanConsumerConfig(name, attempt string, subjects []string) jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Name:               name,
		Durable:            name,
		DeliverPolicy:      jetstream.DeliverLastPerSubjectPolicy,
		AckPolicy:          jetstream.AckNonePolicy,
		FilterSubjects:     slices.Clone(subjects),
		HeadersOnly:        true,
		InactiveThreshold:  takeoverRecoveryScanInactive,
		MaxRequestBatch:    takeoverRecoveryScanReplies,
		MaxRequestMaxBytes: takeoverRecoveryScanBytes,
		MaxRequestExpires:  takeoverRecoveryScanWait,
		Metadata:           map[string]string{"takeover_recovery_attempt": attempt},
	}
}

func takeoverRecoveryScanConsumerMatches(info *jetstream.ConsumerInfo, created time.Time, name, attempt string, subjects []string) bool {
	if info == nil {
		return false
	}
	config := takeoverRecoveryScanConsumerConfig(name, attempt, subjects)
	return info.Stream == bus.Stream &&
		info.Name == name &&
		info.Created.Equal(created) &&
		info.Config.Name == config.Name &&
		info.Config.Durable == config.Durable &&
		info.Config.DeliverPolicy == config.DeliverPolicy &&
		info.Config.AckPolicy == config.AckPolicy &&
		info.Config.FilterSubject == "" &&
		slices.Equal(info.Config.FilterSubjects, config.FilterSubjects) &&
		info.Config.HeadersOnly == config.HeadersOnly &&
		info.Config.InactiveThreshold == config.InactiveThreshold &&
		info.Config.MaxRequestBatch == config.MaxRequestBatch &&
		info.Config.MaxRequestMaxBytes == config.MaxRequestMaxBytes &&
		info.Config.MaxRequestExpires == config.MaxRequestExpires &&
		info.Config.Metadata["takeover_recovery_attempt"] == config.Metadata["takeover_recovery_attempt"]
}

// scanTakeoverRecoverySubjects observes the last header of every former-holder subject in subjects.
// It proves each absent subject with an exact stream query, never a query over the agent keyspace.
// A changed stream, consumer, or partial pull preserves positive headers but proves no subject absent.
func scanTakeoverRecoverySubjects(ctx context.Context, cfg listenerDeliveryHandlerConfig, budget *takeoverRecoveryRequestBudget, name, attempt string, subjects []string) (takeoverRecoverySubjectScan, error) {
	result := takeoverRecoverySubjectScan{present: make(map[string]struct{})}
	logTakeoverRecoveryBudget(cfg, "scan-entry", budget)
	if len(subjects) == 0 {
		result.complete = true
		return result, nil
	}
	if !budget.take() {
		return result, nil
	}
	js := cfg.client.JS()
	before, err := js.StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		return result, fmt.Errorf("read stream before recovery subject scan: %w", err)
	}
	if !takeoverRecoveryScanHasCapacity(before) {
		result.capacityRefused = true
		result.maxConsumers = before.Config.MaxConsumers
		result.consumerCount = before.State.Consumers
		return result, nil
	}
	streamID := before.Config.Metadata[bus.StreamIDMetadataKey]
	if streamID == "" {
		return result, nil
	}
	conn := cfg.client.Connection()
	if conn == nil {
		return result, errors.New("recovery subject scan has no NATS connection")
	}
	createJS, err := jetstream.New(conn)
	if err != nil {
		return result, fmt.Errorf("open recovery subject scan JetStream client: %w", err)
	}
	if !budget.take() {
		return result, nil
	}
	consumer, err := createJS.CreateConsumer(ctx, bus.Stream, takeoverRecoveryScanConsumerConfig(name, attempt, subjects))
	if err != nil {
		return result, fmt.Errorf("create recovery subject scan consumer %s: %w", name, err)
	}
	created := consumer.CachedInfo()
	if created == nil {
		return result, fmt.Errorf("create recovery subject scan consumer %s returned no information", name)
	}
	if created.NumPending != 0 {
		if !budget.take() {
			return result, nil
		}
		inbox := conn.NewRespInbox()
		replies, err := conn.SubscribeSync(inbox)
		if err != nil {
			return result, fmt.Errorf("subscribe to recovery subject scan replies: %w", err)
		}
		if err := conn.Flush(); err != nil {
			_ = replies.Unsubscribe()
			return result, fmt.Errorf("flush recovery subject scan reply subscription: %w", err)
		}
		defer replies.Unsubscribe()
		request, err := json.Marshal(struct {
			Batch    int  `json:"batch"`
			NoWait   bool `json:"no_wait"`
			MaxBytes int  `json:"max_bytes"`
		}{Batch: takeoverRecoveryScanReplies, NoWait: true, MaxBytes: takeoverRecoveryScanBytes})
		if err != nil {
			return result, err
		}
		if err := conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+name, inbox, request); err != nil {
			return result, fmt.Errorf("pull recovery subject scan: %w", err)
		}
		pullCtx, cancel := context.WithTimeout(ctx, takeoverRecoveryScanWait)
		defer cancel()
		for range takeoverRecoveryScanReplies {
			message, err := replies.NextMsgWithContext(pullCtx)
			if err != nil {
				if errors.Is(err, context.DeadlineExceeded) {
					break
				}
				return result, fmt.Errorf("read recovery subject scan reply: %w", err)
			}
			if message.Header.Get("Status") != "" {
				break
			}
			metadata, err := message.Metadata()
			if err != nil || metadata.Sequence.Stream > before.State.LastSeq {
				continue
			}
			result.present[message.Subject] = struct{}{}
		}
	}
	for _, subject := range subjects {
		if result.has(subject) {
			continue
		}
		if !budget.take() {
			return result, nil
		}
		info, err := js.StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: subject}, nats.Context(ctx))
		if err != nil {
			return result, fmt.Errorf("read recovery subject %s: %w", subject, err)
		}
		if info.Config.Metadata[bus.StreamIDMetadataKey] != streamID || info.State.Subjects[subject] != 0 {
			return result, nil
		}
	}
	logTakeoverRecoveryBudget(cfg, "scan-after-exact-subjects", budget)
	if !budget.take() {
		return result, nil
	}
	afterConsumer, err := consumer.Info(ctx)
	if err != nil {
		return result, fmt.Errorf("read recovery subject scan consumer: %w", err)
	}
	if !takeoverRecoveryScanConsumerMatches(afterConsumer, created.Created, name, attempt, subjects) || afterConsumer.NumPending != 0 {
		return result, nil
	}
	if !budget.take() {
		return result, nil
	}
	after, err := js.StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		return result, fmt.Errorf("read stream after recovery subject scan: %w", err)
	}
	if after.Config.Metadata[bus.StreamIDMetadataKey] != streamID {
		return result, nil
	}
	result.complete = true
	return result, nil
}

type takeoverRecoverySweepWork struct {
	budget  *takeoverRecoveryRequestBudget
	present map[string]struct{}
}

func (w *takeoverRecoverySweepWork) permits(subject string) bool {
	_, ok := w.present[subject]
	return ok
}

func (w *takeoverRecoverySweepWork) take() bool {
	return w.takeMany(1)
}

func (w *takeoverRecoverySweepWork) takeMany(requests int) bool {
	return w == nil || w.budget.takeMany(requests)
}

func takeoverNeedsScheduledRecovery(cfg listenerDeliveryHandlerConfig, stored bus.StoredTakeoverRecord) bool {
	if !cfg.takeoverRecovery || !stored.Record.Bound {
		return false
	}
	if _, handover := bus.TakeoverSuccessor(stored.Subject); handover {
		return false
	}
	claimedAt := time.UnixMilli(stored.Record.ClaimedAt)
	if stored.Record.ClaimedAt == 0 {
		claimedAt = stored.Written
	}
	return cfg.now().After(claimedAt.Add(roleKeepWindow))
}

// scheduleTakeoverRecovery scans former-holder subjects in bounded, rotating batches and returns
// only records whose subjects have a confirmed header. A completed empty scan finishes records at
// their confirmed absence; a partial or refused scan defers only unobserved subjects.
func scheduleTakeoverRecovery(ctx context.Context, cfg listenerDeliveryHandlerConfig, state *takeoverRecoverySweepState, records []bus.StoredTakeoverRecord) ([]bus.StoredTakeoverRecord, *takeoverRecoverySweepWork) {
	names := takeoverRecoveryScanNames(cfg.machineID, cfg.edge != nil)
	if len(names) == 0 {
		return claimDrainTakeoverRecords(cfg, records), nil
	}
	ordinary := make([]bus.StoredTakeoverRecord, 0, len(records))
	bySubject := map[string][]bus.StoredTakeoverRecord{}
	for _, stored := range records {
		if !takeoverNeedsScheduledRecovery(cfg, stored) {
			ordinary = append(ordinary, stored)
			continue
		}
		subject := contracts.LegacyAgentSubject(stored.Record.Previous)
		bySubject[subject] = append(bySubject[subject], stored)
	}
	if len(bySubject) == 0 {
		return ordinary, nil
	}
	subjects := slices.Collect(maps.Keys(bySubject))
	budget := newTakeoverRecoveryRequestBudget()
	work := &takeoverRecoverySweepWork{budget: budget, present: map[string]struct{}{}}
	capacityReported := false
	logTakeoverRecoveryBudget(cfg, "finish-entry", budget)
scanBatches:
	for batchIndex, batch := range state.nextBatches(subjects) {
		if batchIndex == len(names) {
			break
		}
		scan, err := scanTakeoverRecoverySubjects(ctx, cfg, budget, names[batchIndex], id.New(), batch)
		if scan.capacityRefused && !capacityReported {
			cfg.logger.LogEvent(slog.LevelWarn, "listener takeover recovery subject scan left records pending because the notification stream has too few free consumer slots",
				slog.Int("max_consumers", scan.maxConsumers),
				slog.Int("consumers", scan.consumerCount))
			capacityReported = true
		}
		if err != nil {
			state.deferUnobserved(batch, nil)
			cfg.logger.LogEvent(slog.LevelWarn, "listener takeover recovery subject scan did not complete",
				slog.String("consumer", names[batchIndex]),
				slog.String("error", err.Error()))
			continue
		}
		for subject := range scan.present {
			work.present[subject] = struct{}{}
		}
		if !scan.complete {
			state.deferUnobserved(batch, scan.present)
			continue
		}
		for subjectIndex, subject := range batch {
			if scan.has(subject) {
				continue
			}
			for _, stored := range bySubject[subject] {
				if !budget.take() {
					state.deferSubject(subject)
					for _, remaining := range batch[subjectIndex+1:] {
						if !scan.has(remaining) {
							state.deferSubject(remaining)
						}
					}
					break scanBatches
				}
				record := stored.Record
				record.Finished = true
				if _, err := writeTakeoverRecord(ctx, cfg, stored, record); err != nil && !errors.Is(err, bus.ErrTakeoverRecordMoved) {
					cfg.logger.LogEvent(slog.LevelWarn, "listener takeover recovery could not finish a record whose former-holder subject is absent",
						slog.String("role", record.Role),
						slog.String("previous_session_id", record.Previous),
						slog.String("record", stored.Subject),
						slog.String("error", err.Error()))
				}
			}
		}
	}
	logTakeoverRecoveryBudget(cfg, "finish-end", budget)
	present := slices.Collect(maps.Keys(work.present))
	slices.Sort(present)
	for _, subject := range present {
		ordinary = append(ordinary, state.nextRecord(subject, bySubject[subject]))
	}
	return ordinary, work
}

func claimDrainTakeoverRecords(cfg listenerDeliveryHandlerConfig, records []bus.StoredTakeoverRecord) []bus.StoredTakeoverRecord {
	return slices.DeleteFunc(records, func(stored bus.StoredTakeoverRecord) bool {
		return takeoverNeedsScheduledRecovery(cfg, stored)
	})
}

func scheduledTakeoverRecords(ctx context.Context, cfg listenerDeliveryHandlerConfig, state *takeoverRecoverySweepState, taken map[string][]bus.StoredTakeoverRecord) (map[string][]bus.StoredTakeoverRecord, *takeoverRecoverySweepWork) {
	var records []bus.StoredTakeoverRecord
	for _, roleRecords := range taken {
		records = append(records, roleRecords...)
	}
	records, work := scheduleTakeoverRecovery(ctx, cfg, state, records)
	scheduled := make(map[string][]bus.StoredTakeoverRecord)
	for _, stored := range records {
		scheduled[stored.Record.Role] = append(scheduled[stored.Record.Role], stored)
	}
	return scheduled, work
}
