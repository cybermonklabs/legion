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

// scanTakeoverRecoverySubjects asks the server for the last header of every subject in subjects.
// It creates at most one fixed-name consumer and leaves that consumer to the server's inactivity
// cleanup. A changed stream, consumer, or partial pull preserves positive headers but proves no
// subject absent.
func scanTakeoverRecoverySubjects(ctx context.Context, cfg listenerDeliveryHandlerConfig, budget *takeoverRecoveryRequestBudget, name, attempt string, subjects []string) (takeoverRecoverySubjectScan, error) {
	result := takeoverRecoverySubjectScan{present: make(map[string]struct{})}
	if len(subjects) == 0 {
		result.complete = true
		return result, nil
	}
	if !budget.take() {
		return result, nil
	}
	js := cfg.client.JS()
	before, err := js.StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: contracts.LegacyAgentSubject(">")}, nats.Context(ctx))
	if err != nil {
		return result, fmt.Errorf("read stream before recovery subject scan: %w", err)
	}
	if !takeoverRecoveryScanHasCapacity(before) {
		result.capacityRefused = true
		result.maxConsumers = before.Config.MaxConsumers
		result.consumerCount = before.State.Consumers
		return result, nil
	}
	expected := make(map[string]struct{}, len(subjects))
	for _, subject := range subjects {
		if before.State.Subjects[subject] > 0 {
			expected[subject] = struct{}{}
		}
	}
	if len(expected) == 0 {
		if !budget.take() {
			return result, nil
		}
		after, err := js.StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: contracts.LegacyAgentSubject(">")}, nats.Context(ctx))
		if err != nil {
			return result, fmt.Errorf("read stream after empty recovery subject scan: %w", err)
		}
		if before.Config.Metadata[bus.StreamIDMetadataKey] == after.Config.Metadata[bus.StreamIDMetadataKey] &&
			before.State.FirstSeq == after.State.FirstSeq && before.State.NumDeleted == after.State.NumDeleted {
			result.complete = true
			for _, subject := range subjects {
				if after.State.Subjects[subject] > 0 {
					result.complete = false
					break
				}
			}
		}
		return result, nil
	}
	if !budget.take() || !budget.take() {
		return result, nil
	}
	consumer, err := js.AddConsumer(bus.Stream, &nats.ConsumerConfig{
		Name:               name,
		Durable:            name,
		DeliverPolicy:      nats.DeliverLastPerSubjectPolicy,
		AckPolicy:          nats.AckNonePolicy,
		FilterSubjects:     subjects,
		HeadersOnly:        true,
		InactiveThreshold:  takeoverRecoveryScanInactive,
		MaxRequestBatch:    takeoverRecoveryScanReplies,
		MaxRequestMaxBytes: takeoverRecoveryScanBytes,
		MaxRequestExpires:  takeoverRecoveryScanWait,
		Metadata:           map[string]string{"takeover_recovery_attempt": attempt},
	})
	if err != nil {
		return result, fmt.Errorf("create recovery subject scan consumer %s: %w", name, err)
	}
	if consumer.Config.Metadata["takeover_recovery_attempt"] != attempt {
		return result, fmt.Errorf("recovery subject scan consumer %s belongs to another recovery attempt", name)
	}
	conn := cfg.client.Connection()
	if conn == nil {
		return result, errors.New("recovery subject scan has no NATS connection")
	}
	inbox := conn.NewRespInbox()
	replies, err := conn.SubscribeSync(inbox)
	if err != nil {
		return result, fmt.Errorf("subscribe to recovery subject scan replies: %w", err)
	}
	if err := conn.Flush(); err != nil {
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
	if !budget.take() {
		return result, nil
	}
	afterConsumer, err := js.ConsumerInfo(bus.Stream, name, nats.Context(ctx))
	if err != nil {
		return result, fmt.Errorf("read recovery subject scan consumer: %w", err)
	}
	if !budget.take() {
		return result, nil
	}
	after, err := js.StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: contracts.LegacyAgentSubject(">")}, nats.Context(ctx))
	if err != nil {
		return result, fmt.Errorf("read stream after recovery subject scan: %w", err)
	}
	if afterConsumer.Config.Metadata["takeover_recovery_attempt"] != attempt || afterConsumer.Created != consumer.Created {
		return result, nil
	}
	if before.Config.Metadata[bus.StreamIDMetadataKey] != after.Config.Metadata[bus.StreamIDMetadataKey] ||
		before.State.FirstSeq != after.State.FirstSeq || before.State.NumDeleted != after.State.NumDeleted {
		return result, nil
	}
	result.complete = afterConsumer.NumPending == 0
	for subject := range expected {
		if _, found := result.present[subject]; !found || after.State.Subjects[subject] == 0 {
			result.complete = false
			break
		}
	}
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
		for _, subject := range batch {
			if scan.has(subject) {
				continue
			}
			for _, stored := range bySubject[subject] {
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
