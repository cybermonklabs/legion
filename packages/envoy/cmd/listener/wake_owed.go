package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	owedWakeSweep = time.Minute
	// A daemon that reaches a listener lands its entry within a minute (agenthistory's failureMax).
	owedWakeOverdue       = 24 * time.Hour
	owedOverdueSweeps     = 60
	owedWakesPerTarget    = 64
	owedWakesHeld         = 4096
	owedWakeHints         = 4096
	owedWakeWriteAttempts = 4
)

const (
	owedWakesMetric        = "envoy_listener_owed_wakes_total"
	owedWakesOverdueMetric = "envoy_listener_owed_wakes_overdue"
)

const (
	owedOutcomeKept      = "kept"
	owedOutcomePublished = "published"
)

func newOwedWakesCounter(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(owedWakesMetric,
		"Legion wakes this listener kept owed, by outcome: kept (its project lane not yet known, or every report slot taken; in the Legion agent registry, or in memory while the registry is not open) or published (its project copy stored once its project resolved)")
	for _, outcome := range []string{owedOutcomeKept, owedOutcomePublished} {
		counter.Declare([2]string{"outcome", outcome})
	}
	return counter
}

func newOwedWakesOverdueGauge(met *metrics.Registry) *metrics.Gauge {
	return met.NewGauge(owedWakesOverdueMetric,
		"Owed Legion wakes older than a day that this listener's last sweep of the Legion agent registry found: no entry has named their session's project, so the session is no Legion agent, which nothing the listener reads confirms, or its daemon has not written its entry; each stays owed")
}

var errNoOwedWakes = errors.New("this listener keeps no owed wakes")

func newPrivateWakeLanes(projects []string) (map[string]string, error) {
	lanes := make(map[string]string, len(projects))
	for _, project := range projects {
		token, err := listenerwire.LegionProjectToken(project)
		if err != nil {
			return nil, err
		}
		lane, err := listenerwire.ProjectWakeSubject(project, true)
		if err != nil {
			return nil, err
		}
		lanes[token] = lane
	}
	return lanes, nil
}

func (h *legionHandoff) routed(p wakeProject) wakeProject {
	if h == nil {
		return p
	}
	if lane, private := h.privateWakes[p.token]; private && p.lane != "" {
		p.lane = lane
	}
	if p.pending() {
		p.owed = h
	}
	return p
}

func (h *legionHandoff) agentStore() *legionagents.Store {
	if h == nil || h.agents == nil {
		return nil
	}
	return h.agents.store()
}

type owedWakes struct {
	Wakes []owedWake `json:"wakes"`
}

type owedWake struct {
	Envelope contracts.Envelope `json:"envelope"`
	OwedAt   int64              `json:"owed_at"`
	Shared   bool               `json:"shared,omitempty"`
}

func (w owedWake) report() (wakeReport, error) {
	var report wakeReport
	if err := json.Unmarshal([]byte(w.Envelope.Payload), &report); err != nil {
		return wakeReport{}, fmt.Errorf("read the report of owed wake %s: %w", w.Envelope.DedupeKey, err)
	}
	return report, nil
}

func owedWakeKey(report wakeReport) string {
	target := "role " + report.Role
	if report.Session != "" {
		target = "session " + report.Session
	}
	// A session id need not be a key token.
	sum := sha256.Sum256([]byte(target))
	return legionagents.OwedPrefix + hex.EncodeToString(sum[:16])
}

func sameOwed(a, b wakeReport) bool {
	// The daemon acts on a session or a role once, whichever of its reports it reads, and each
	// report's own shared copy is stored all the same.
	return a.Kind == b.Kind && a.Session == b.Session && a.Role == b.Role && a.Topic == b.Topic
}

func (h *legionHandoff) readOwed(ctx context.Context, store *legionagents.Store, key string) (owedWakes, uint64, error) {
	value, revision, err := store.Owed(ctx, key)
	if err != nil || revision == 0 {
		return owedWakes{}, revision, err
	}
	var record owedWakes
	if err := json.Unmarshal(value, &record); err != nil {
		h.logger.Warn("listener passed over an owed legion wake record that does not decode; the next write replaces it",
			slog.String("key", key), slog.String("error", err.Error()))
		return owedWakes{}, revision, nil
	}
	return record, revision, nil
}

func (h *legionHandoff) owe(ctx context.Context, item contracts.Envelope, shared bool) error {
	// The handoff's own clock, which settleWake judges overdue by, not the caller's.
	owed := owedWake{Envelope: item, OwedAt: h.clk().Now().UnixMilli(), Shared: shared}
	report, err := owed.report()
	if err != nil {
		return err
	}
	store := h.agentStore()
	if store == nil {
		h.hold(owed, report)
		return nil
	}
	recorded, err := h.record(ctx, store, owed, report)
	if recorded {
		h.owedWakes.Inc([2]string{"outcome", owedOutcomeKept})
	}
	return err
}

func (h *legionHandoff) hold(owed owedWake, report wakeReport) {
	h.owedMu.Lock()
	defer h.owedMu.Unlock()
	attrs := owedWakeAttrs(report, owed.Envelope)
	switch {
	case slices.ContainsFunc(h.heldOwed, func(held owedWake) bool {
		heldReport, err := held.report()
		return err == nil && sameOwed(heldReport, report)
	}):
		return
	case len(h.heldOwed) >= owedWakesHeld:
		h.logger.Warn("legion wake not held owed: the listener holds the most owed wakes it keeps while the legion agent registry is not open, so its copy on notifications.legion.wake is its record", attrs...)
		return
	}
	h.heldOwed = append(h.heldOwed, owed)
	h.owedWakes.Inc([2]string{"outcome", owedOutcomeKept})
	h.logger.Warn("legion wake held owed in memory: the legion agent registry is not open, so the next sweep that finds it open records it", attrs...)
}

func (h *legionHandoff) recordHeld(ctx context.Context, store *legionagents.Store) {
	h.owedMu.Lock()
	held := h.heldOwed
	h.heldOwed = nil
	h.owedMu.Unlock()
	var left []owedWake
	for _, owed := range held {
		report, err := owed.report()
		if err == nil {
			_, err = h.record(ctx, store, owed, report)
		}
		if err != nil {
			h.logger.Warn("listener could not record a wake it held owed; the next sweep tries again", slog.String("dedupe_key", owed.Envelope.DedupeKey), slog.String("error", err.Error()))
			left = append(left, owed)
		}
	}
	if len(left) > 0 {
		h.owedMu.Lock()
		h.heldOwed = append(left, h.heldOwed...)
		h.owedMu.Unlock()
	}
}

func (h *legionHandoff) record(ctx context.Context, store *legionagents.Store, owed owedWake, report wakeReport) (bool, error) {
	key := owedWakeKey(report)
	for attempt := 1; ; attempt++ {
		record, revision, err := h.readOwed(ctx, store, key)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(record.Wakes, func(held owedWake) bool {
			heldReport, err := held.report()
			return err == nil && sameOwed(heldReport, report)
		}) {
			return false, nil
		}
		if len(record.Wakes) >= owedWakesPerTarget {
			h.logger.Warn("legion wake not kept owed: its target holds the most owed wakes a record keeps, so its copy on notifications.legion.wake is its record",
				owedWakeAttrs(report, owed.Envelope)...)
			return false, nil
		}
		record.Wakes = append(record.Wakes, owed)
		value, err := json.Marshal(record)
		if err != nil {
			return false, fmt.Errorf("encode owed wakes %s: %w", key, err)
		}
		if _, err = store.PutOwed(ctx, key, value, revision); err == nil {
			return true, nil
		}
		if !bus.IsCASConflict(err) || attempt == owedWakeWriteAttempts {
			return false, err
		}
	}
}

func owedWakeAttrs(report wakeReport, item contracts.Envelope) []slog.Attr {
	return []slog.Attr{slog.String("kind", report.Kind), slog.String("role", report.Role), slog.String("session", report.Session),
		slog.String("topic", report.Topic), slog.String("dedupe_key", item.DedupeKey)}
}

func (h *legionHandoff) settleOwed(ctx context.Context, store *legionagents.Store, key string, value []byte, revision uint64) (overdue int) {
	var record owedWakes
	if err := json.Unmarshal(value, &record); err != nil {
		h.logger.Warn("listener deletes an owed legion wake record that does not decode",
			slog.String("key", key), slog.String("error", err.Error()))
	}
	kept := make([]owedWake, 0, len(record.Wakes))
	changed := len(record.Wakes) == 0
	for _, owed := range record.Wakes {
		settled, moved := h.settleWake(ctx, &owed)
		changed = changed || settled || moved
		if !settled {
			kept = append(kept, owed)
			if h.overdue(owed) {
				overdue++
			}
		}
	}
	if !changed {
		return overdue
	}
	var err error
	if len(kept) == 0 {
		err = store.DeleteOwed(ctx, key, revision)
	} else {
		record.Wakes = kept
		var encoded []byte
		if encoded, err = json.Marshal(record); err == nil {
			_, err = store.PutOwed(ctx, key, encoded, revision)
		}
	}
	// A write another listener overtook is left to the next pass: each copy published here is stored
	// once, by its message id.
	if err != nil && !bus.IsCASConflict(err) {
		h.logger.Warn("listener could not write back an owed legion wake record; the next pass settles it again",
			slog.String("key", key), slog.String("error", err.Error()))
	}
	return overdue
}

func (h *legionHandoff) overdue(owed owedWake) bool {
	return h.clk().Now().Sub(time.UnixMilli(owed.OwedAt)) >= owedWakeOverdue
}

func (h *legionHandoff) settleWake(ctx context.Context, owed *owedWake) (settled, moved bool) {
	clk := h.clk()
	report, err := owed.report()
	if err != nil {
		h.logger.Warn("listener drops an owed legion wake whose report does not decode", slog.String("error", err.Error()))
		return true, true
	}
	attrs := owedWakeAttrs(report, owed.Envelope)
	project := h.routed(roleWakeProject(report.Role))
	if report.Session != "" {
		project = agentWakeProject(ctx, clk, h, report.Session, legionEntryRead{})
	}
	if !owed.Shared {
		twin, _, err := storeSharedCopy(ctx, clk, h.client, owed.Envelope)
		if err != nil {
			h.logger.Warn("listener could not store an owed legion wake's shared copy; the next pass tries again", append(attrs, slog.String("error", err.Error()))...)
			return false, false
		}
		owed.Envelope, owed.Shared, moved = twin, true, true
	}
	switch {
	case project.lane != "":
		if _, err := storeProjectCopy(ctx, clk, h.client, owed.Envelope, project.lane); err != nil {
			h.logger.Warn("listener could not store an owed legion wake's project copy; the next pass tries again", append(attrs, slog.String("error", err.Error()))...)
			return false, moved
		}
		h.owedWakes.Inc([2]string{"outcome", owedOutcomePublished})
		h.logger.Info("legion wake owed its project lane published", append(attrs, slog.String("subject", project.lane))...)
		return true, true
	case !project.pending():
		h.logger.Info("legion wake owed its project lane has none: its copy on notifications.legion.wake is its record", append(attrs, slog.String("cause", project.cause))...)
		return true, true
	}
	return false, moved
}

type owedRecord struct {
	key      string
	value    []byte
	revision uint64
}

func (h *legionHandoff) overdueOnly(record owedRecord) (int, bool) {
	var held owedWakes
	if json.Unmarshal(record.value, &held) != nil || len(held.Wakes) == 0 {
		return 0, false
	}
	overdue := 0
	for _, owed := range held.Wakes {
		if h.overdue(owed) {
			overdue++
		}
	}
	return overdue, overdue == len(held.Wakes)
}

func (h *legionHandoff) sweepOwed(ctx context.Context, full bool) {
	store := h.agentStore()
	if store == nil {
		return
	}
	h.recordHeld(ctx, store)
	var records []owedRecord
	listErr := store.EachOwed(ctx, func(key string, value []byte, revision uint64) error {
		records = append(records, owedRecord{key: key, value: slices.Clone(value), revision: revision})
		return nil
	})
	if listErr != nil {
		h.logger.Warn("listener could not list its owed legion wakes; the next pass lists them again", slog.String("error", listErr.Error()))
	}
	overdue := 0
	for _, record := range records {
		if ctx.Err() != nil {
			return
		}
		if !full {
			if waiting, all := h.overdueOnly(record); all {
				overdue += waiting
				continue
			}
		}
		overdue += h.settleOwed(ctx, store, record.key, record.value, record.revision)
	}
	if listErr == nil {
		h.owedOverdue.Set(int64(overdue))
	}
}

func (h *legionHandoff) settleLanded(ctx context.Context, sessionID string) {
	store := h.agentStore()
	if store == nil {
		return
	}
	key := owedWakeKey(wakeReport{Session: sessionID})
	value, revision, err := store.Owed(ctx, key)
	if err != nil {
		h.logger.Warn("listener could not read the owed legion wakes of a session whose registry entry landed; the next pass settles them",
			slog.String("session", sessionID), slog.String("error", err.Error()))
		return
	}
	if revision != 0 {
		_ = h.settleOwed(ctx, store, key, value, revision)
	}
}

func (h *legionHandoff) entriesLanded(entries ...legionagents.Entry) {
	if h == nil {
		return
	}
	for _, entry := range entries {
		select {
		case h.landed <- entry.SessionID:
		default: // a full queue leaves the session to the next sweep
		}
	}
}

func (h *legionHandoff) runOwedWakes(ctx context.Context, sweeps <-chan time.Time) {
	for swept := 1; ; {
		select {
		case <-ctx.Done():
			return
		case sessionID := <-h.landed:
			h.settleLanded(ctx, sessionID)
		case <-sweeps:
			h.sweepOwed(ctx, swept%owedOverdueSweeps == 0)
			swept++
		}
	}
}

func startOwedWakes(ctx context.Context, h *legionHandoff, every time.Duration) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		// In full, for the wakes a listener left owed when it stopped.
		h.sweepOwed(ctx, true)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		h.runOwedWakes(ctx, ticker.C)
	}()
	return done
}
