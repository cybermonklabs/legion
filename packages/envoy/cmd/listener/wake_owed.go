package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/owedwakes"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	owedWakeSweep  = time.Minute
	owedRetryFirst = time.Minute
	owedRetryMax   = time.Hour
	owedFullSweeps = 60
	// owedRecordBytes is the most a part of a target's owed wakes takes while it holds more than one.
	// The bucket sets no max value size, so the server's max payload, 1 MiB by default, bounds a
	// part; a wake no part has room for opens the next.
	owedRecordBytes       = 32 << 10
	owedWakesHeld         = 4096
	owedWakeHints         = 4096
	owedWakeWriteAttempts = 4
)

const (
	owedWakesMetric              = "envoy_listener_owed_wakes_total"
	owedWakesGaugeMetric         = "envoy_listener_owed_wakes"
	owedRetriesMetric            = "envoy_listener_owed_wake_retries_total"
	wakesLostMetric              = "envoy_listener_wakes_lost_total"
	wakeLostExpiredUnresolved    = "lost_expired_unresolved"
	wakeLostExpiredNoRegistryKey = "lost_expired_no_registry_key"
	wakeLostExpiredUnstored      = "lost_expired_unstored"
)

const (
	owedOutcomeKept      = "kept"
	owedOutcomePublished = "published"
)

func newOwedWakesCounter(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(owedWakesMetric,
		"Legion wakes this listener kept owed, by outcome: kept (its project lane not yet known, or its publish not yet done; in the owed-wake bucket, or in memory while that bucket is not open) or published (a sweep found its project copy stored, by the report's own later attempt among others, or stored it, once its project resolved; counted by the listener whose write of the record took)")
	for _, outcome := range []string{owedOutcomeKept, owedOutcomePublished} {
		counter.Declare([2]string{"outcome", outcome})
	}
	return counter
}

func newOwedRetriesCounter(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter(owedRetriesMetric,
		"Owed Legion wakes this listener tried again: each wake a sweep or a landing settled, a sweep only at the wake's own retry time")
}

func newWakesLostCounter(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(wakesLostMetric,
		"Legion wakes this listener lost past the notification stream's maximum age, so the stream holds none of their copies any more, by reason: lost_expired_unresolved (no registry entry named its session's project), lost_expired_no_registry_key (its session id is none the registry can key, and no record proved the session no Legion agent's) or lost_expired_unstored (its project resolved, and a copy it lacked could not be stored, such as a private lane its NATS user may not publish); each is counted by the listener whose write of the record took")
	for _, reason := range []string{wakeLostExpiredUnresolved, wakeLostExpiredNoRegistryKey, wakeLostExpiredUnstored} {
		counter.Declare([2]string{"reason", reason})
	}
	return counter
}

func newOwedWakesGauge(met *metrics.Registry) *metrics.Gauge {
	return met.NewGauge(owedWakesGaugeMetric,
		"Legion wakes owed at this listener's last full sweep, or at its last sweep while the owed-wake bucket is not open: those the bucket holds, which every listener counts alike, so read the largest value across listeners and not the sum, and those this listener holds in memory")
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
		p.lane, p.private = lane, true
	}
	if p.lane != "" || p.pending() {
		p.handoff = h
	}
	return p
}

func (h *legionHandoff) owedRecords() *owedwakes.Store {
	if h == nil {
		return nil
	}
	return h.owedStore.Load()
}

func (h *legionHandoff) openOwedRecords(ctx context.Context) *owedwakes.Store {
	if store := h.owedRecords(); store != nil || h.openOwed == nil {
		return store
	}
	store, err := h.openOwed(ctx)
	if err != nil {
		h.logger.Warn("listener could not open the "+bus.OwedWakeBucket+" bucket, so it holds its owed legion wakes in memory, each with its shared copy stored; the next sweep tries again",
			slog.String("error", err.Error()))
		return nil
	}
	h.owedStore.CompareAndSwap(nil, store)
	return h.owedRecords()
}

func owedWakeOpener(client *bus.Client, replicas int, log *slog.Logger) func(context.Context) (*owedwakes.Store, error) {
	return func(ctx context.Context) (*owedwakes.Store, error) {
		bound, err := readOwedWakeBound(ctx, client)
		if err != nil {
			return nil, fmt.Errorf("read the notification stream's maximum age: %w", err)
		}
		// A record lives as long as the stream keeps a wake, and the longest wait between a wake's
		// retries more: a record is written only when it changes, so a wake's last retry past the
		// stream's age must still find it.
		return owedwakes.Open(ctx, client.Conn, replicas, bound+owedRetryMax, log)
	}
}

func readOwedWakeBound(ctx context.Context, client *bus.Client) (time.Duration, error) {
	info, err := client.JS().StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		return 0, err
	}
	return info.Config.MaxAge, nil
}

func (h *legionHandoff) bound() time.Duration { return time.Duration(h.owedBound.Load()) }

func (h *legionHandoff) pastBound(owed owedWake) bool {
	bound := h.bound()
	return bound > 0 && h.clk().Now().Sub(time.UnixMilli(owed.OwedAt)) >= bound
}

func lostReason(owed owedWake) owedEnd {
	// A session id the registry cannot key resolves no project ever, and no record proves it no
	// Legion agent's, so its loss gets a reason of its own.
	switch {
	case owed.Resolved:
		return owedLostUnstored
	case owed.Report.Session != "" && legionagents.ValidateSessionID(owed.Report.Session) != nil:
		return owedLostNoRegistryKey
	}
	return owedLostUnresolved
}

type owedWakes struct {
	// Part numbers this record among its target's: part 0 under owedWakeKey, each later part under
	// its own key, opened when no part before it has room.
	Part  int        `json:"part,omitempty"`
	Wakes []owedWake `json:"wakes"`
}

type owedWake struct {
	Key     string     `json:"key"`
	Report  wakeReport `json:"report"`
	TraceID string     `json:"trace_id,omitempty"`
	OwedAt  int64      `json:"owed_at"`
	Shared  bool       `json:"shared,omitempty"`
	// Private marks a wake owed once its project was known to go on its private lane alone, so no
	// retry stores its shared copy, though a registry read then fails.
	Private bool `json:"private,omitempty"`
	// Resolved marks a wake whose project resolved and a copy of which could not be stored, so its
	// end past the stream's age counts as lost_expired_unstored.
	Resolved bool `json:"resolved,omitempty"`
}

func owedWakeOf(item contracts.Envelope, shared, private bool, at time.Time) (owedWake, error) {
	owed := owedWake{Key: item.DedupeKey, TraceID: item.TraceID, OwedAt: at.UnixMilli(), Shared: shared, Private: private}
	if err := json.Unmarshal([]byte(item.Payload), &owed.Report); err != nil {
		return owedWake{}, fmt.Errorf("read the report of wake %s: %w", item.DedupeKey, err)
	}
	return owed, nil
}

func (w owedWake) envelope(h *legionHandoff) (contracts.Envelope, bool) {
	// Built again as the listener built it when it was owed: a record's writer chooses the report,
	// the key, whose form keyed checks, and the trace id, and no other field of the envelope.
	item, ok := wakeReportEnvelope(h.logger, w.Report, keyedEventID(w.Key), w.Key)
	if ok && w.TraceID != "" {
		item.TraceID = w.TraceID
	}
	return item, ok
}

func (w owedWake) keyed(record string, part int) bool {
	if record != owedWakePartKey(w.Report, part) {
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

func owedWakeKey(report wakeReport) string { return owedWakePartKey(report, 0) }

func owedWakePartKey(report wakeReport, part int) string {
	target := "role " + report.Role
	if report.Session != "" {
		target = "session " + report.Session
	}
	if part > 0 {
		target += " part " + strconv.Itoa(part)
	}
	// A session id need not be a key token.
	sum := sha256.Sum256([]byte(target))
	return hex.EncodeToString(sum[:16])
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

func (h *legionHandoff) readOwed(ctx context.Context, store *owedwakes.Store, key string) (owedWakes, uint64, error) {
	value, revision, err := store.Get(ctx, key)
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

func (h *legionHandoff) owe(ctx context.Context, item contracts.Envelope, shared, private bool) error {
	// private says item's project goes on its private lane alone, so item gets no shared copy here.
	owed, err := owedWakeOf(item, shared, private, h.clk().Now())
	if err != nil {
		return err
	}
	if store := h.openOwedRecords(ctx); store != nil {
		key, recorded, err := h.record(ctx, store, owed)
		switch {
		case err == nil && recorded:
			h.owedWakes.Inc([2]string{"outcome", owedOutcomeKept})
			h.dueAt(key, owed.Key, owedRetryAt(time.UnixMilli(owed.OwedAt), h.clk().Now()))
			return nil
		case err == nil && private:
			return nil
		case err == nil:
			// The record holds a newer wake of this kind and topic, which stands for this one; this
			// wake's own shared copy is its record.
			_, err := h.shareFirst(ctx, owed)
			return err
		}
		h.logger.Warn("listener could not record an owed legion wake in the "+bus.OwedWakeBucket+" bucket, so it holds it in memory", append(owedWakeAttrs(owed), slog.String("error", err.Error()))...)
	}
	return h.hold(ctx, owed)
}

func (h *legionHandoff) shareFirst(ctx context.Context, owed owedWake) (owedWake, error) {
	if owed.Shared {
		return owed, nil
	}
	item, ok := owed.envelope(h)
	if !ok {
		return owed, errWakeReportNotBuilt
	}
	if _, _, err := storeSharedCopy(ctx, h.clk(), h.client, item); err != nil {
		return owed, err
	}
	owed.Shared = true
	return owed, nil
}

func (h *legionHandoff) hold(ctx context.Context, owed owedWake) error {
	// The shared copy is the record of a wake the bucket does not hold, across a restart and past the
	// most held here: the daemons keep reading notifications.legion.wake, and the cut of the shared
	// copy must keep this one. A private project's wake gets none, and only memory holds it.
	if !owed.Private {
		var err error
		if owed, err = h.shareFirst(ctx, owed); err != nil {
			return err
		}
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
	h.logger.Warn("legion wake held owed in memory: the next sweep that can write the "+bus.OwedWakeBucket+" bucket records it", owedWakeAttrs(owed)...)
	return nil
}

func (h *legionHandoff) recordHeld(ctx context.Context, store *owedwakes.Store) {
	h.owedMu.Lock()
	held := h.heldOwed
	h.heldOwed = nil
	h.owedMu.Unlock()
	var left []owedWake
	for _, owed := range held {
		if h.pastBound(owed) {
			h.countLost(owed, lostReason(owed))
			continue
		}
		key, recorded, err := h.record(ctx, store, owed)
		if err != nil {
			h.logger.Warn("listener could not record a wake it held owed; the next sweep tries again", append(owedWakeAttrs(owed), slog.String("error", err.Error()))...)
			left = append(left, owed)
			continue
		}
		if recorded {
			h.dueAt(key, owed.Key, h.clk().Now())
		}
	}
	if len(left) > 0 {
		h.owedMu.Lock()
		h.heldOwed = append(left, h.heldOwed...)
		h.owedMu.Unlock()
	}
}

type owedPart struct {
	key      string
	record   owedWakes
	revision uint64
}

type owedWrite struct {
	key      string
	value    []byte
	revision uint64
}

func (h *legionHandoff) readParts(ctx context.Context, store *owedwakes.Store, report wakeReport) ([]owedPart, error) {
	var parts []owedPart
	for part := 0; ; part++ {
		key := owedWakePartKey(report, part)
		record, revision, err := h.readOwed(ctx, store, key)
		if err != nil || revision == 0 {
			return parts, err
		}
		record.Part = part
		parts = append(parts, owedPart{key: key, record: record, revision: revision})
	}
}

func (p owedPart) holding(wakes []owedWake) (owedWrite, bool, error) {
	// It answers p's write holding wakes, and whether a part has room for them: it holds one wake, or
	// no more than owedRecordBytes.
	record := p.record
	record.Wakes = wakes
	value, err := json.Marshal(record)
	if err != nil {
		return owedWrite{}, false, fmt.Errorf("encode owed wakes %s: %w", p.key, err)
	}
	return owedWrite{key: p.key, value: value, revision: p.revision}, len(wakes) == 1 || len(value) <= owedRecordBytes, nil
}

func placeOwed(parts []owedPart, at, held int, owed owedWake) ([]owedWrite, error) {
	// The newest wake of a kind and topic stands for the older at held in parts[at]: the daemon acts on
	// its target once whichever it reads, and the newest lives longest in the stream. It takes the
	// older one's place where that part has room for it; else it goes where a wake of its own kind
	// and topic would, and a second write takes the older one out.
	if at >= 0 {
		wakes := slices.Clone(parts[at].record.Wakes)
		wakes[held] = owed
		if in, room, err := parts[at].holding(wakes); err != nil || room {
			return []owedWrite{in}, err
		}
	}
	in, err := addOwed(parts, at, owed)
	if err != nil || at < 0 {
		return []owedWrite{in}, err
	}
	out, _, err := parts[at].holding(slices.Delete(slices.Clone(parts[at].record.Wakes), held, held+1))
	return []owedWrite{in, out}, err
}

func addOwed(parts []owedPart, skip int, owed owedWake) (owedWrite, error) {
	// owed goes in the first part but parts[skip] with room for it, else in a part after the last.
	for i, part := range parts {
		if i == skip {
			continue
		}
		if in, room, err := part.holding(append(slices.Clip(part.record.Wakes), owed)); err != nil || room {
			return in, err
		}
	}
	next := owedPart{key: owedWakePartKey(owed.Report, len(parts)), record: owedWakes{Part: len(parts)}}
	in, _, err := next.holding([]owedWake{owed})
	return in, err
}

func (h *legionHandoff) record(ctx context.Context, store *owedwakes.Store, owed owedWake) (string, bool, error) {
	// It answers the key of the part that holds owed, and whether this call added it. No wake is
	// refused for space: one that no part has room for opens the next.
	for attempt := 1; ; attempt++ {
		parts, err := h.readParts(ctx, store, owed.Report)
		if err != nil {
			return "", false, err
		}
		at, held := -1, -1
		for i := range parts {
			if held = slices.IndexFunc(parts[i].record.Wakes, func(w owedWake) bool { return sameOwed(w.Report, owed.Report) }); held >= 0 {
				at = i
				break
			}
		}
		if at >= 0 && (parts[at].record.Wakes[held].Key == owed.Key || parts[at].record.Wakes[held].OwedAt >= owed.OwedAt) {
			return parts[at].key, false, nil
		}
		writes, err := placeOwed(parts, at, held, owed)
		if err != nil {
			return "", false, err
		}
		if _, err = store.Put(ctx, writes[0].key, writes[0].value, writes[0].revision); err != nil {
			if !bus.IsCASConflict(err) || attempt == owedWakeWriteAttempts {
				return "", false, err
			}
			continue
		}
		if len(writes) > 1 {
			// A write another listener overtook leaves the older wake owed beside the newer, and it
			// settles as any owed wake does.
			if _, err := store.Put(ctx, writes[1].key, writes[1].value, writes[1].revision); err != nil && !bus.IsCASConflict(err) {
				h.logger.Warn("listener could not take an older owed legion wake out of its record; it stays owed beside the newer",
					append(owedWakeAttrs(owed), slog.String("record", writes[1].key), slog.String("error", err.Error()))...)
			}
		}
		return writes[0].key, true, nil
	}
}

func owedWakeAttrs(owed owedWake) []slog.Attr {
	return []slog.Attr{slog.String("kind", owed.Report.Kind), slog.String("role", owed.Report.Role), slog.String("session", owed.Report.Session),
		slog.String("topic", owed.Report.Topic), slog.String("dedupe_key", owed.Key)}
}

func (h *legionHandoff) countLost(owed owedWake, end owedEnd) {
	reason := map[owedEnd]string{owedLostUnresolved: wakeLostExpiredUnresolved, owedLostNoRegistryKey: wakeLostExpiredNoRegistryKey, owedLostUnstored: wakeLostExpiredUnstored}[end]
	h.wakesLost.Inc([2]string{"reason", reason})
	h.logger.Warn("legion wake lost: it was owed past the notification stream's maximum age",
		append(owedWakeAttrs(owed), slog.String("reason", reason), slog.Duration("max_age", h.bound()))...)
}

func (h *legionHandoff) dueAt(key, wakeKey string, at time.Time) {
	h.owedMu.Lock()
	defer h.owedMu.Unlock()
	if h.owedDue == nil {
		h.owedDue = make(map[string]map[string]time.Time)
	}
	if h.owedDue[key] == nil {
		h.owedDue[key] = make(map[string]time.Time)
	}
	h.owedDue[key][wakeKey] = at
	if h.owedRetries == nil {
		h.owedRetries = make(map[string]time.Time)
	}
	if held, ok := h.owedRetries[key]; !ok || at.Before(held) {
		h.owedRetries[key] = at
	}
}

type owedEnd int

const (
	owedStays owedEnd = iota
	owedEnded
	owedPublished
	owedLostUnresolved
	owedLostNoRegistryKey
	owedLostUnstored
)

func (h *legionHandoff) settleOwed(ctx context.Context, store *owedwakes.Store, key string, value []byte, revision uint64, every bool) int {
	var record owedWakes
	undecoded := json.Unmarshal(value, &record)
	if undecoded != nil {
		h.logger.Warn("listener deletes an owed legion wake record that does not decode",
			slog.String("key", key), slog.String("error", undecoded.Error()))
	}
	now := h.clk().Now()
	h.owedMu.Lock()
	dues := maps.Clone(h.owedDue[key])
	h.owedMu.Unlock()
	kept := make([]owedWake, 0, len(record.Wakes))
	keptDue := make(map[string]time.Time, len(record.Wakes))
	// A part that decodes and holds no wake is one a later part of its target follows, kept so that a
	// read of the parts up to the first absent one reaches that later part; its age ends it.
	changed := undecoded != nil
	var target wakeReport
	targeted := false
	var project *wakeProject
	type ending struct {
		owed owedWake
		end  owedEnd
	}
	var endings []ending
	for _, owed := range record.Wakes {
		if !owed.keyed(key, record.Part) {
			h.logger.Warn("listener drops an owed legion wake that no listener keys so", append(owedWakeAttrs(owed), slog.String("record", key))...)
			changed = true
			continue
		}
		target, targeted = owed.Report, true
		if due, known := dues[owed.Key]; known && !every && due.After(now) {
			kept, keptDue[owed.Key] = append(kept, owed), due
			continue
		}
		// The stream holds no copy of a wake past its maximum age, so such a wake ends unpublished,
		// whatever its project now resolves to.
		if h.pastBound(owed) {
			endings, changed = append(endings, ending{owed, lostReason(owed)}), true
			continue
		}
		if project == nil {
			resolved := h.routed(roleWakeProject(owed.Report.Role))
			if owed.Report.Session != "" {
				resolved = agentWakeProject(ctx, h.clk(), h, owed.Report.Session, legionEntryRead{})
			}
			project = &resolved
		}
		h.owedRetried.Inc()
		end, moved := h.settleWake(ctx, &owed, *project)
		changed = changed || end != owedStays || moved
		if end == owedStays {
			kept, keptDue[owed.Key] = append(kept, owed), owedRetryAt(time.UnixMilli(owed.OwedAt), now)
		} else {
			endings = append(endings, ending{owed, end})
		}
	}
	h.scheduleOwed(key, keptDue)
	if !changed {
		return len(kept)
	}
	var err error
	if len(kept) == 0 && !(targeted && owedPartFollows(ctx, store, target, record.Part)) {
		err = store.Delete(ctx, key, revision)
	} else {
		record.Wakes = kept
		var encoded []byte
		if encoded, err = json.Marshal(record); err == nil {
			_, err = store.Put(ctx, key, encoded, revision)
		}
	}
	if err != nil {
		// A write another listener overtook is left to the next pass, and that listener counts what it
		// ended: each copy published here is stored once, by its message id.
		if !bus.IsCASConflict(err) {
			h.logger.Warn("listener could not write back an owed legion wake record; the next pass settles it again",
				slog.String("key", key), slog.String("error", err.Error()))
		}
		return len(kept)
	}
	for _, ended := range endings {
		switch ended.end {
		case owedPublished:
			h.owedWakes.Inc([2]string{"outcome", owedOutcomePublished})
		case owedLostUnresolved, owedLostNoRegistryKey, owedLostUnstored:
			h.countLost(ended.owed, ended.end)
		}
	}
	return len(kept)
}

func (h *legionHandoff) settleWake(ctx context.Context, owed *owedWake, project wakeProject) (end owedEnd, moved bool) {
	clk := h.clk()
	attrs := owedWakeAttrs(*owed)
	item, ok := owed.envelope(h)
	if !ok {
		return owedEnded, true
	}
	unstored := func(copy string, err error) (owedEnd, bool) {
		if project.lane != "" && !owed.Resolved {
			owed.Resolved, moved = true, true
		}
		h.logger.Warn("listener could not store an owed legion wake's "+copy+"; the next pass tries again", append(attrs, slog.String("error", err.Error()))...)
		return owedStays, moved
	}
	if !owed.Shared && !owed.Private && !project.private {
		twin, _, err := storeSharedCopy(ctx, clk, h.client, item)
		if err != nil {
			return unstored("shared copy", err)
		}
		item, owed.Shared, moved = twin, true, true
	}
	switch {
	case project.lane != "":
		if _, err := storeProjectCopy(ctx, clk, h.client, item, project.lane); err != nil {
			return unstored("project copy on "+project.lane, err)
		}
		h.logger.Info("legion wake owed its project lane published", append(attrs, slog.String("subject", project.lane))...)
		return owedPublished, true
	case !project.pending():
		h.logger.Info("legion wake owed its project lane has none: its copy on notifications.legion.wake is its record", append(attrs, slog.String("cause", project.cause))...)
		return owedEnded, true
	}
	return owedStays, moved
}

func (h *legionHandoff) sweepOwed(ctx context.Context, full bool) {
	if full && h.bound() == 0 && h.client != nil {
		if bound, err := readOwedWakeBound(ctx, h.client); err != nil {
			h.logger.Warn("listener could not read the notification stream's maximum age, so it ends no owed wake until it can", slog.String("error", err.Error()))
		} else {
			h.owedBound.Store(int64(bound))
		}
	}
	store := h.openOwedRecords(ctx)
	if store == nil {
		h.owedMu.Lock()
		held := len(h.heldOwed)
		h.owedMu.Unlock()
		h.owedGauge.Set(int64(held))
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
		h.settleKey(ctx, store, key, false)
	}
}

type owedRecord struct {
	key      string
	value    []byte
	revision uint64
}

func (h *legionHandoff) sweepEveryOwed(ctx context.Context, store *owedwakes.Store, now time.Time) {
	var records []owedRecord
	if err := store.Each(ctx, func(key string, value []byte, revision uint64) error {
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
		owed += h.settleOwed(ctx, store, record.key, record.value, record.revision, false)
	}
	h.owedMu.Lock()
	owed += len(h.heldOwed)
	h.owedMu.Unlock()
	h.owedGauge.Set(int64(owed))
}

func owedPartFollows(ctx context.Context, store *owedwakes.Store, report wakeReport, part int) bool {
	// A read that fails answers that a later part may live, so the part stays.
	_, revision, err := store.Get(ctx, owedWakePartKey(report, part+1))
	return err != nil || revision != 0
}

func (h *legionHandoff) settleKey(ctx context.Context, store *owedwakes.Store, key string, every bool) {
	value, revision, err := store.Get(ctx, key)
	if err != nil {
		h.logger.Warn("listener could not read an owed legion wake record; the next pass settles it", slog.String("key", key), slog.String("error", err.Error()))
		return
	}
	if revision == 0 {
		h.scheduleOwed(key, nil)
		return
	}
	h.settleOwed(ctx, store, key, value, revision, every)
}

func (h *legionHandoff) settleLanded(ctx context.Context, sessionID string) {
	// The session's entry landed, so each of its wakes resolves now, whatever its own retry time.
	store := h.openOwedRecords(ctx)
	if store == nil {
		return
	}
	var parts []owedRecord
	for part := 0; ; part++ {
		key := owedWakePartKey(wakeReport{Session: sessionID}, part)
		value, revision, err := store.Get(ctx, key)
		if err != nil {
			h.logger.Warn("listener could not read the owed legion wakes of a session whose registry entry landed; their retries settle them",
				slog.String("session", sessionID), slog.String("key", key), slog.String("error", err.Error()))
			break
		}
		if revision == 0 {
			h.scheduleOwed(key, nil)
			break
		}
		parts = append(parts, owedRecord{key: key, value: value, revision: revision})
	}
	// From the last part back, so that each part that empties finds none after it and is deleted.
	for _, part := range slices.Backward(parts) {
		h.settleOwed(ctx, store, part.key, part.value, part.revision, true)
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

func (h *legionHandoff) scheduleOwed(key string, dues map[string]time.Time) {
	h.owedMu.Lock()
	defer h.owedMu.Unlock()
	if len(dues) == 0 {
		delete(h.owedRetries, key)
		delete(h.owedDue, key)
		return
	}
	if h.owedRetries == nil {
		h.owedRetries = make(map[string]time.Time)
		h.owedDue = make(map[string]map[string]time.Time)
	}
	if h.owedDue == nil {
		h.owedDue = make(map[string]map[string]time.Time)
	}
	h.owedDue[key] = dues
	h.owedRetries[key] = slices.MinFunc(slices.Collect(maps.Values(dues)), time.Time.Compare)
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
			h.sweepTick(ctx, swept)
		}
	}
}

func (h *legionHandoff) sweepTick(ctx context.Context, swept int) {
	h.sweepOwed(ctx, swept%owedFullSweeps == 0)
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
