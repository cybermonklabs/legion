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
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	owedWakeSweep         = time.Minute
	owedRetryFirst        = time.Minute
	owedRetryMax          = time.Hour
	owedFullSweeps        = 60
	owedWakesPerTarget    = 64
	owedWakesHeld         = 4096
	owedWakeHints         = 4096
	owedWakeWriteAttempts = 4
)

const (
	owedWakesMetric           = "envoy_listener_owed_wakes_total"
	owedWakesGaugeMetric      = "envoy_listener_owed_wakes"
	wakesLostMetric           = "envoy_listener_wakes_lost_total"
	wakeLostExpiredUnresolved = "lost_expired_unresolved"
)

const (
	owedOutcomeKept      = "kept"
	owedOutcomePublished = "published"
)

func newOwedWakesCounter(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(owedWakesMetric,
		"Legion wakes this listener kept owed, by outcome: kept (its project lane not yet known, or its publish not yet done; in the Legion agent registry, or in memory while the registry is not open) or published (its project copy stored once its project resolved)")
	for _, outcome := range []string{owedOutcomeKept, owedOutcomePublished} {
		counter.Declare([2]string{"outcome", outcome})
	}
	return counter
}

func newWakesLostCounter(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(wakesLostMetric,
		"Legion wakes this listener lost, by reason: lost_expired_unresolved (owed past the notification stream's maximum age with no registry entry naming its session's project, so the stream holds none of its copies any more)")
	counter.Declare([2]string{"reason", wakeLostExpiredUnresolved})
	return counter
}

func newOwedWakesGauge(met *metrics.Registry) *metrics.Gauge {
	return met.NewGauge(owedWakesGaugeMetric,
		"Legion wakes owed at this listener's last full sweep: those the Legion agent registry holds, and those this listener holds in memory while the registry is not open")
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
	if p.lane != "" || p.pending() {
		p.handoff = h
	}
	return p
}

func (h *legionHandoff) agentStore() *legionagents.Store {
	if h == nil || h.agents == nil {
		return nil
	}
	return h.agents.store()
}

func readOwedWakeBound(ctx context.Context, client *bus.Client) (time.Duration, error) {
	info, err := client.JS().StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		return 0, err
	}
	return info.Config.MaxAge, nil
}

type owedWakes struct {
	Wakes []owedWake `json:"wakes"`
}

type owedWake struct {
	Key     string     `json:"key"`
	Report  wakeReport `json:"report"`
	TraceID string     `json:"trace_id,omitempty"`
	OwedAt  int64      `json:"owed_at"`
	Shared  bool       `json:"shared,omitempty"`
}

func owedWakeOf(item contracts.Envelope, shared bool, at time.Time) (owedWake, error) {
	owed := owedWake{Key: item.DedupeKey, TraceID: item.TraceID, OwedAt: at.UnixMilli(), Shared: shared}
	if err := json.Unmarshal([]byte(item.Payload), &owed.Report); err != nil {
		return owedWake{}, fmt.Errorf("read the report of wake %s: %w", item.DedupeKey, err)
	}
	return owed, nil
}

func (w owedWake) envelope(h *legionHandoff) (contracts.Envelope, bool) {
	// Built again from the report and the key, so a record's writer chooses no field a listener
	// stores.
	item, ok := wakeReportEnvelope(h.logger, w.Report, keyedEventID(w.Key), w.Key)
	if ok && w.TraceID != "" {
		item.TraceID = w.TraceID
	}
	return item, ok
}

func (w owedWake) keyed(record string) bool {
	if record != owedWakeKey(w.Report) {
		return false
	}
	switch w.Report.Kind {
	case wakeKindAgent:
		return w.Report.Session != "" && strings.HasPrefix(w.Key, "legion.wake.agent."+w.Report.Session+".")
	case wakeKindFollowed:
		return w.Report.Session != "" && w.Report.Topic != "" && strings.HasPrefix(w.Key, "legion.wake.followed."+w.Report.Session+"."+w.Report.Topic+".")
	case wakeKindRole:
		rest, ok := strings.CutPrefix(w.Key, "legion.wake.")
		return ok && w.Report.Role != "" && w.Report.Session == "" &&
			(strings.HasPrefix(rest, "role."+w.Report.Role+".") || (rest != "" && !strings.Contains(rest, ".")))
	}
	return false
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

func owedRetryAt(owedAt, after time.Time) time.Time {
	at, wait := owedAt.Add(owedRetryFirst), owedRetryFirst
	for wait < owedRetryMax && !at.After(after) {
		wait = min(2*wait, owedRetryMax)
		at = at.Add(wait)
	}
	if !at.After(after) {
		at = at.Add((after.Sub(at)/owedRetryMax + 1) * owedRetryMax)
	}
	return at
}

func owedRecordRetryAt(wakes []owedWake, after time.Time) time.Time {
	var next time.Time
	for _, owed := range wakes {
		if at := owedRetryAt(time.UnixMilli(owed.OwedAt), after); next.IsZero() || at.Before(next) {
			next = at
		}
	}
	return next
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
	owed, err := owedWakeOf(item, shared, h.clk().Now())
	if err != nil {
		return err
	}
	if store := h.agentStore(); store != nil {
		recorded, err := h.record(ctx, store, owed)
		if err == nil {
			if recorded {
				h.owedWakes.Inc([2]string{"outcome", owedOutcomeKept})
				h.retryAt(owedWakeKey(owed.Report), owedRetryAt(time.UnixMilli(owed.OwedAt), h.clk().Now()))
			}
			return nil
		}
		h.logger.Warn("listener could not record an owed legion wake in the registry, so it holds it in memory", append(owedWakeAttrs(owed), slog.String("error", err.Error()))...)
	}
	return h.hold(ctx, owed)
}

func (h *legionHandoff) hold(ctx context.Context, owed owedWake) error {
	// The shared copy is the record of a wake no registry holds, across a restart and past the most
	// held here: the daemons keep reading notifications.legion.wake, and the cut of the shared copy
	// must keep this one.
	if !owed.Shared {
		item, ok := owed.envelope(h)
		if !ok {
			return errWakeReportNotBuilt
		}
		if _, _, err := storeSharedCopy(ctx, h.clk(), h.client, item); err != nil {
			return err
		}
		owed.Shared = true
	}
	h.owedMu.Lock()
	defer h.owedMu.Unlock()
	switch {
	case slices.ContainsFunc(h.heldOwed, func(held owedWake) bool { return sameOwed(held.Report, owed.Report) }):
		return nil
	case len(h.heldOwed) >= owedWakesHeld:
		h.logger.Warn("legion wake not held owed: the listener holds the most owed wakes it keeps in memory, so its copy on notifications.legion.wake is its record", owedWakeAttrs(owed)...)
		return nil
	}
	h.heldOwed = append(h.heldOwed, owed)
	h.owedWakes.Inc([2]string{"outcome", owedOutcomeKept})
	h.logger.Warn("legion wake held owed in memory: the next sweep that can write the legion agent registry records it; its copy on notifications.legion.wake is its record until then", owedWakeAttrs(owed)...)
	return nil
}

func (h *legionHandoff) recordHeld(ctx context.Context, store *legionagents.Store) {
	h.owedMu.Lock()
	held := h.heldOwed
	h.heldOwed = nil
	h.owedMu.Unlock()
	var left []owedWake
	for _, owed := range held {
		if h.lostAt(owed) {
			continue
		}
		recorded, err := h.record(ctx, store, owed)
		if err != nil {
			h.logger.Warn("listener could not record a wake it held owed; the next sweep tries again", append(owedWakeAttrs(owed), slog.String("error", err.Error()))...)
			left = append(left, owed)
			continue
		}
		if recorded {
			h.retryAt(owedWakeKey(owed.Report), h.clk().Now())
		}
	}
	if len(left) > 0 {
		h.owedMu.Lock()
		h.heldOwed = append(left, h.heldOwed...)
		h.owedMu.Unlock()
	}
}

func (h *legionHandoff) record(ctx context.Context, store *legionagents.Store, owed owedWake) (bool, error) {
	key := owedWakeKey(owed.Report)
	for attempt := 1; ; attempt++ {
		record, revision, err := h.readOwed(ctx, store, key)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(record.Wakes, func(held owedWake) bool { return sameOwed(held.Report, owed.Report) }) {
			return false, nil
		}
		if len(record.Wakes) >= owedWakesPerTarget {
			h.logger.Warn("legion wake not kept owed: its target holds the most owed wakes a record keeps, so its copy on notifications.legion.wake is its record",
				owedWakeAttrs(owed)...)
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

func owedWakeAttrs(owed owedWake) []slog.Attr {
	return []slog.Attr{slog.String("kind", owed.Report.Kind), slog.String("role", owed.Report.Role), slog.String("session", owed.Report.Session),
		slog.String("topic", owed.Report.Topic), slog.String("dedupe_key", owed.Key)}
}

func (h *legionHandoff) lostAt(owed owedWake) bool {
	if h.owedBound <= 0 || h.clk().Now().Sub(time.UnixMilli(owed.OwedAt)) < h.owedBound {
		return false
	}
	h.wakesLost.Inc([2]string{"reason", wakeLostExpiredUnresolved})
	h.logger.Warn("legion wake lost: it was owed past the notification stream's maximum age, and no registry entry named its session's project",
		append(owedWakeAttrs(owed), slog.Duration("max_age", h.owedBound))...)
	return true
}

func (h *legionHandoff) retryAt(key string, at time.Time) {
	h.owedMu.Lock()
	defer h.owedMu.Unlock()
	if h.owedRetries == nil {
		h.owedRetries = make(map[string]time.Time)
	}
	if held, ok := h.owedRetries[key]; !ok || at.Before(held) {
		h.owedRetries[key] = at
	}
}

func (h *legionHandoff) settleOwed(ctx context.Context, store *legionagents.Store, key string, value []byte, revision uint64) int {
	var record owedWakes
	if err := json.Unmarshal(value, &record); err != nil {
		h.logger.Warn("listener deletes an owed legion wake record that does not decode",
			slog.String("key", key), slog.String("error", err.Error()))
	}
	kept := make([]owedWake, 0, len(record.Wakes))
	changed := len(record.Wakes) == 0
	var project *wakeProject
	for _, owed := range record.Wakes {
		if !owed.keyed(key) {
			h.logger.Warn("listener drops an owed legion wake that no listener keys so", append(owedWakeAttrs(owed), slog.String("record", key))...)
			changed = true
			continue
		}
		if project == nil {
			resolved := h.routed(roleWakeProject(owed.Report.Role))
			if owed.Report.Session != "" {
				resolved = agentWakeProject(ctx, h.clk(), h, owed.Report.Session, legionEntryRead{})
			}
			project = &resolved
		}
		settled, moved := h.settleWake(ctx, &owed, *project)
		changed = changed || settled || moved
		if !settled {
			kept = append(kept, owed)
		}
	}
	h.scheduleOwed(key, kept, h.clk().Now())
	if !changed {
		return len(kept)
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
	return len(kept)
}

func (h *legionHandoff) settleWake(ctx context.Context, owed *owedWake, project wakeProject) (settled, moved bool) {
	clk := h.clk()
	attrs := owedWakeAttrs(*owed)
	item, ok := owed.envelope(h)
	if !ok {
		return true, true
	}
	if !owed.Shared {
		twin, _, err := storeSharedCopy(ctx, clk, h.client, item)
		if err != nil {
			h.logger.Warn("listener could not store an owed legion wake's shared copy; the next pass tries again", append(attrs, slog.String("error", err.Error()))...)
			return false, false
		}
		item, owed.Shared, moved = twin, true, true
	}
	switch {
	case project.lane != "":
		if _, err := storeProjectCopy(ctx, clk, h.client, item, project.lane); err != nil {
			h.logger.Warn("listener could not store an owed legion wake's project copy; the next pass tries again", append(attrs, slog.String("error", err.Error()))...)
			return false, moved
		}
		h.owedWakes.Inc([2]string{"outcome", owedOutcomePublished})
		h.logger.Info("legion wake owed its project lane published", append(attrs, slog.String("subject", project.lane))...)
		return true, true
	case !project.pending():
		h.logger.Info("legion wake owed its project lane has none: its copy on notifications.legion.wake is its record", append(attrs, slog.String("cause", project.cause))...)
		return true, true
	case h.lostAt(*owed):
		return true, true
	}
	return false, moved
}

func (h *legionHandoff) sweepOwed(ctx context.Context, full bool) {
	if full && h.owedBound == 0 && h.client != nil {
		if bound, err := readOwedWakeBound(ctx, h.client); err != nil {
			h.logger.Warn("listener could not read the notification stream's maximum age, so it ends no owed wake until it can", slog.String("error", err.Error()))
		} else {
			h.owedBound = bound
		}
	}
	store := h.agentStore()
	if store == nil {
		return
	}
	h.recordHeld(ctx, store)
	now := h.clk().Now()
	if full {
		h.sweepEveryOwed(ctx, store, now)
		return
	}
	due := h.dueOwed(now)
	for _, key := range due {
		if ctx.Err() != nil {
			return
		}
		h.settleKey(ctx, store, key)
	}
}

func (h *legionHandoff) sweepEveryOwed(ctx context.Context, store *legionagents.Store, now time.Time) {
	type owedRecord struct {
		key      string
		value    []byte
		revision uint64
	}
	var records []owedRecord
	if err := store.EachOwed(ctx, func(key string, value []byte, revision uint64) error {
		records = append(records, owedRecord{key: key, value: slices.Clone(value), revision: revision})
		return nil
	}); err != nil {
		h.logger.Warn("listener could not list its owed legion wakes; the next full sweep lists them again", slog.String("error", err.Error()))
		return
	}
	owed := 0
	for _, record := range records {
		if ctx.Err() != nil {
			return
		}
		h.owedMu.Lock()
		at, scheduled := h.owedRetries[record.key]
		h.owedMu.Unlock()
		if scheduled && at.After(now) {
			var held owedWakes
			if json.Unmarshal(record.value, &held) == nil {
				owed += len(held.Wakes)
			}
			continue
		}
		owed += h.settleOwed(ctx, store, record.key, record.value, record.revision)
	}
	h.owedMu.Lock()
	owed += len(h.heldOwed)
	h.owedMu.Unlock()
	h.owedGauge.Set(int64(owed))
}

func (h *legionHandoff) settleKey(ctx context.Context, store *legionagents.Store, key string) {
	value, revision, err := store.Owed(ctx, key)
	if err != nil {
		h.logger.Warn("listener could not read an owed legion wake record; the next pass settles it", slog.String("key", key), slog.String("error", err.Error()))
		return
	}
	if revision == 0 {
		h.scheduleOwed(key, nil, time.Time{})
		return
	}
	h.settleOwed(ctx, store, key, value, revision)
}

func (h *legionHandoff) settleLanded(ctx context.Context, sessionID string) {
	if store := h.agentStore(); store != nil {
		h.settleKey(ctx, store, owedWakeKey(wakeReport{Session: sessionID}))
	}
}

func (h *legionHandoff) entriesLanded(entries ...legionagents.Entry) {
	if h == nil {
		return
	}
	for _, entry := range entries {
		select {
		case h.landed <- entry.SessionID:
		default: // a full queue leaves the session to its next retry
		}
	}
}

func (h *legionHandoff) scheduleOwed(key string, kept []owedWake, now time.Time) {
	h.owedMu.Lock()
	defer h.owedMu.Unlock()
	if len(kept) == 0 {
		delete(h.owedRetries, key)
		return
	}
	if h.owedRetries == nil {
		h.owedRetries = make(map[string]time.Time)
	}
	h.owedRetries[key] = owedRecordRetryAt(kept, now)
}

func (h *legionHandoff) dueOwed(now time.Time) []string {
	h.owedMu.Lock()
	defer h.owedMu.Unlock()
	var due []string
	for key, at := range h.owedRetries {
		if !at.After(now) {
			due = append(due, key)
		}
	}
	return due
}

func (h *legionHandoff) runOwedLandings(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case sessionID := <-h.landed:
			h.settleLanded(ctx, sessionID)
		}
	}
}

func (h *legionHandoff) runOwedSweeps(ctx context.Context, sweeps <-chan time.Time) {
	for swept := 1; ; swept++ {
		select {
		case <-ctx.Done():
			return
		case <-sweeps:
			h.sweepOwed(ctx, swept%owedFullSweeps == 0)
		}
	}
}

func startOwedWakes(ctx context.Context, h *legionHandoff, every time.Duration) <-chan struct{} {
	done := make(chan struct{})
	var running sync.WaitGroup
	running.Add(2)
	// Landings run apart from the sweeps, so an hourly full sweep holds back no landing.
	go func() {
		defer running.Done()
		h.runOwedLandings(ctx)
	}()
	go func() {
		defer running.Done()
		// In full, for the wakes a listener left owed when it stopped.
		h.sweepOwed(ctx, true)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		h.runOwedSweeps(ctx, ticker.C)
	}()
	go func() {
		running.Wait()
		close(done)
	}()
	return done
}
