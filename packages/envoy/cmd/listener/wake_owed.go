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
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/owedwakes"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	owedWakeSweep         = time.Minute
	owedRetryFirst        = time.Minute
	owedRetryMax          = time.Hour
	owedFullSweeps        = 60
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
	wakeLostUnrecorded           = "lost_unrecorded"
)

const (
	owedOutcomeKept      = "kept"
	owedOutcomePublished = "published"
	owedOutcomeCoalesced = "coalesced"
)

func newOwedWakesCounter(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(owedWakesMetric, "Legion wake obligations written, published, or coalesced with a newer wake for the same target, kind and topic")
	for _, outcome := range []string{owedOutcomeKept, owedOutcomePublished, owedOutcomeCoalesced} {
		counter.Declare([2]string{"outcome", outcome})
	}
	return counter
}

func newOwedRetriesCounter(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter(owedRetriesMetric, "Owed Legion wakes a listener retried, at the recorded retry time or when their registry entry landed")
}

func newWakesLostCounter(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(wakesLostMetric, "Legion wakes lost without a stored route or owed record, or whose owed deadline passed before every copy was acknowledged; a copy the broker stores after that deadline is still delivered once")
	for _, reason := range []string{wakeLostExpiredUnresolved, wakeLostExpiredNoRegistryKey, wakeLostExpiredUnstored, wakeLostUnrecorded} {
		counter.Declare([2]string{"reason", reason})
	}
	return counter
}

func newOwedWakesGauge(met *metrics.Registry) *metrics.Gauge {
	return met.NewGauge(owedWakesGaugeMetric, "Legion wake obligations in the bucket at the last full sweep: use the largest value across listeners, not the sum")
}

var errOwedStoreClosed = errors.New("the envoy_owed_wakes bucket is not open")
var errOwedWakeExpired = errors.New("the owed wake reached the notification stream's maximum age")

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

const (
	privateWakeUnlistedMetric = "envoy_listener_private_wake_projects_unlisted"
	privateWakeUnlistedLine   = "listener keeps a private project's Legion wakes owed on no lane: " + config.PrivateWakeProjectsEnvVar + " leaves the project out"
	privateWakeReleasedLine   = "listener no longer holds a project's Legion wakes for privacy: the private-projects bucket no longer names it"
)

// watchPrivateProjects has h hold the wakes of each project that private reads as private and
// ENVOY_PRIVATE_WAKE_PROJECTS leaves out (wakeStore.route), from private's first read on, and
// serves how many there are. Call it before that read.
//
// The hold follows the list private's last answered read gave, however old: a read that fails
// keeps the projects it named held. Before any read has answered, no project is held for the
// bucket: every project's privacy is unknown then, and holding them all would stop every public
// wake while the bucket cannot be read, which envoy_private_projects_unknown reports.
func (h *legionHandoff) watchPrivateProjects(private *privateProjects, met *metrics.Registry) {
	private.changed = h.privateProjectsRead
	met.NewGaugeFunc(privateWakeUnlistedMetric,
		"Projects the private-projects bucket names private that "+config.PrivateWakeProjectsEnvVar+" leaves out: this listener stores none of their Legion wakes, which stay owed in "+bus.OwedWakeBucket+" until the setting names the project; above 0 is an alert",
		func() int64 { return int64(len(h.unlistedPrivate())) })
}

// privateProjectsRead takes each list of private projects a read of the bucket answers, and logs
// one line for each project it starts or stops holding, not one for each wake.
func (h *legionHandoff) privateProjectsRead(projects []string) {
	unlisted := make(map[string]string)
	for _, project := range projects {
		token, err := listenerwire.LegionProjectToken(project)
		if err == nil && h.privateWakes[token] == "" {
			unlisted[token] = project
		}
	}
	h.unlistedMu.Lock()
	defer h.unlistedMu.Unlock()
	was := h.unlistedPrivate()
	h.unlisted.Store(&unlisted)
	for _, token := range slices.Sorted(maps.Keys(unlisted)) {
		if _, held := was[token]; !held {
			h.logger.Warn(privateWakeUnlistedLine, slog.String("project", unlisted[token]),
				slog.String("effect", "its wakes go on neither "+bus.LegionWakeTopic+" nor "+contracts.LegionWakeSubject(token)+", and stay owed in "+
					bus.OwedWakeBucket+" until "+config.PrivateWakeProjectsEnvVar+" names it or the stream's maximum age ends them; "+privateWakeUnlistedMetric+" counts it"))
		}
	}
	for _, token := range slices.Sorted(maps.Keys(was)) {
		if _, held := unlisted[token]; !held {
			h.logger.Info(privateWakeReleasedLine, slog.String("project", was[token]))
		}
	}
}

// unlistedPrivate answers the wake token of each project the bucket's last answered read named
// private and ENVOY_PRIVATE_WAKE_PROJECTS leaves out, to its project key.
func (h *legionHandoff) unlistedPrivate() map[string]string {
	if h == nil {
		return nil
	}
	if unlisted := h.unlisted.Load(); unlisted != nil {
		return *unlisted
	}
	return nil
}

func (h *legionHandoff) wakeStore() wakeStore {
	if h == nil {
		return wakeStore{}
	}
	return wakeStore{sharedOnly: h.sharedOnly, handoff: h}
}

func (h *legionHandoff) openOwedRecords(ctx context.Context, replicas int) error {
	bound, _, err := readOwedWakeBound(ctx, h.client)
	if err != nil {
		return err
	}
	store, err := owedwakes.Open(ctx, h.client.Conn, replicas, bound+owedRetryMax, h.logger.Slog())
	if err != nil {
		return err
	}
	h.owedStore = store
	h.owedBound.Store(int64(bound))
	return nil
}

func readOwedWakeBound(ctx context.Context, client *bus.Client) (bound, window time.Duration, err error) {
	info, err := client.JS().StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		return 0, 0, fmt.Errorf("read %s retention: %w", bus.Stream, err)
	}
	if info.Config.MaxAge <= 0 || info.Config.Duplicates < info.Config.MaxAge {
		return 0, 0, fmt.Errorf("%s needs a positive maximum age and a duplicate window covering it: maximum age %s, duplicate window %s",
			bus.Stream, info.Config.MaxAge, info.Config.Duplicates)
	}
	return info.Config.MaxAge, info.Config.Duplicates, nil
}

func (h *legionHandoff) bound() time.Duration { return time.Duration(h.owedBound.Load()) }

func (h *legionHandoff) refreshOwedBound(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, owedwakes.ReadTimeout)
	defer cancel()
	bound, _, err := readOwedWakeBound(ctx, h.client)
	if err == nil && bound != h.bound() {
		err = h.owedStore.SetMaxAge(ctx, bound+owedRetryMax)
		if err == nil {
			h.owedBound.Store(int64(bound))
		}
	}
	if err != nil {
		h.logger.Warn("listener could not refresh owed-wake retention", slog.String("bucket", bus.OwedWakeBucket), slog.String("error", err.Error()))
	}
}

type owedWake struct {
	Key      string     `json:"key"`
	Report   wakeReport `json:"report"`
	TraceID  string     `json:"trace_id,omitempty"`
	OwedAt   int64      `json:"owed_at"`
	NextAt   int64      `json:"next_at"`
	Stored   []string   `json:"stored,omitempty"`
	Resolved bool       `json:"resolved,omitempty"`
}

func (w owedWake) envelope(h *legionHandoff) (contracts.Envelope, bool) {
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

func owedWakeTarget(report wakeReport) string {
	if report.Session != "" {
		return owedDigest("session " + report.Session)
	}
	return owedDigest("role " + report.Role)
}

func owedWakeKey(report wakeReport) string {
	return owedWakeTarget(report) + "." + owedDigest(report.Kind+"\x00"+report.Topic)
}

func owedDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:16])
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

func (h *legionHandoff) retryAt(w owedWake, now time.Time) time.Time {
	first := time.UnixMilli(w.OwedAt)
	at := owedRetryAt(first, now)
	if bound := h.bound(); bound > 0 {
		if end := first.Add(bound); end.Before(at) {
			return end
		}
	}
	return at
}

func writeOwed(ctx context.Context, store *owedwakes.Store, key string, record owedWake, revision uint64) (uint64, error) {
	value, err := json.Marshal(record)
	if err != nil {
		return 0, err
	}
	return store.Put(ctx, key, value, revision)
}

func (h *legionHandoff) owe(ctx context.Context, incoming owedWake) error {
	if h == nil || h.owedStore == nil {
		return errOwedStoreClosed
	}
	store := h.owedStore
	key := owedWakeKey(incoming.Report)
	if !incoming.keyed(key) {
		return fmt.Errorf("wake %q cannot be recorded under %s", incoming.Key, key)
	}
	now := h.clk().Now()
	incoming.OwedAt = now.UnixMilli()
	incoming.NextAt = h.retryAt(incoming, now).UnixMilli()
	for attempt := 1; ; attempt++ {
		value, revision, err := store.Get(ctx, key)
		if err != nil {
			return err
		}
		var current owedWake
		record, outcome := incoming, owedOutcomeKept
		if revision != 0 && json.Unmarshal(value, &current) == nil && current.keyed(key) {
			switch {
			case current.Key == incoming.Key:
				record = current
				for _, subject := range incoming.Stored {
					if !slices.Contains(record.Stored, subject) {
						record.Stored = append(record.Stored, subject)
					}
				}
				record.Resolved = record.Resolved || incoming.Resolved
				if len(record.Stored) == len(current.Stored) && record.Resolved == current.Resolved {
					h.scheduleOwed(key, time.UnixMilli(record.NextAt))
					return nil
				}
				outcome = ""
			case current.Report.At > incoming.Report.At:
				// The older report arrived after the newer report, so the existing wake represents both.
				record = current
				outcome = owedOutcomeCoalesced
			default:
				record.OwedAt = min(current.OwedAt, incoming.OwedAt)
				record.NextAt = min(current.NextAt, incoming.NextAt)
				outcome = owedOutcomeCoalesced
			}
		}
		if _, err := writeOwed(ctx, store, key, record, revision); err != nil {
			if bus.IsCASConflict(err) && attempt < owedWakeWriteAttempts {
				continue
			}
			return err
		}
		if outcome != "" {
			h.owedWakes.Inc([2]string{"outcome", outcome})
		}
		h.scheduleOwed(key, time.UnixMilli(record.NextAt))
		return nil
	}
}

func owedWakeAttrs(owed owedWake) []slog.Attr {
	return []slog.Attr{slog.String("kind", owed.Report.Kind), slog.String("role", owed.Report.Role), slog.String("session", owed.Report.Session),
		slog.String("topic", owed.Report.Topic), slog.String("dedupe_key", owed.Key)}
}

func (h *legionHandoff) countLost(owed owedWake) {
	reason := wakeLostExpiredUnresolved
	switch {
	case owed.Resolved:
		reason = wakeLostExpiredUnstored
	case owed.Report.Session != "" && legionagents.ValidateSessionID(owed.Report.Session) != nil:
		reason = wakeLostExpiredNoRegistryKey
	}
	h.wakesLost.Inc([2]string{"reason", reason})
	h.logger.Warn("legion wake lost: it was owed past the notification stream's maximum age",
		append(owedWakeAttrs(owed), slog.String("reason", reason), slog.Duration("max_age", h.bound()))...)
}

func (h *legionHandoff) deleteOwed(ctx context.Context, key string, revision uint64) bool {
	if err := h.owedStore.Delete(ctx, key, revision); !h.owedWriteOK(key, err) {
		return false
	}
	h.scheduleOwed(key, time.Time{})
	return true
}

func (h *legionHandoff) expireOwed(ctx context.Context, key string, revision uint64, wake owedWake) (stillOwed bool) {
	if !h.deleteOwed(ctx, key, revision) {
		return true
	}
	h.countLost(wake)
	return false
}

type owedRecord struct {
	key      string
	wake     owedWake
	revision uint64
}

func (h *legionHandoff) readOwedRecord(key string, value []byte, revision uint64) owedRecord {
	record := owedRecord{key: key, revision: revision}
	if err := json.Unmarshal(value, &record.wake); err != nil || !record.wake.keyed(key) {
		h.logger.Warn("listener deletes an invalid owed legion wake record", slog.String("key", key))
		record.wake = owedWake{}
	}
	return record
}

type owedPass struct {
	projects map[string]wakeProject
	landed   bool
}

func newOwedPass(landed bool) *owedPass {
	return &owedPass{projects: make(map[string]wakeProject), landed: landed}
}

// replayable reads the stream before each replay that publishes: a copy an earlier publisher stored
// without deleting the record is recognised only inside the duplicate window, and the window can
// change between two replays of one pass.
func (p *owedPass) replayable(ctx context.Context, h *legionHandoff, route wakeRoute, stored []string) error {
	if !slices.ContainsFunc(route.subjects[:route.n], func(subject string) bool { return !slices.Contains(stored, subject) }) {
		return nil
	}
	if err := h.windowCoversOwedWakes(ctx); err != nil {
		return fmt.Errorf("replay no owed wake: %w", err)
	}
	return nil
}

func (h *legionHandoff) windowCoversOwedWakes(ctx context.Context) error {
	return duplicateWindowCovers(ctx, h.client, h.bound())
}

// duplicateWindowCovers answers whether publishing a wake again under its message ID is recognised as
// a duplicate of any copy stored within bound.
func duplicateWindowCovers(ctx context.Context, client *bus.Client, bound time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, owedwakes.ReadTimeout)
	defer cancel()
	_, window, err := readOwedWakeBound(ctx, client)
	if err == nil && window < bound {
		err = fmt.Errorf("%s's duplicate window %s is shorter than an owed wake's life, %s", bus.Stream, window, bound)
	}
	return err
}

func (h *legionHandoff) settleOwed(ctx context.Context, record owedRecord, pass *owedPass) (stillOwed bool) {
	key, wake, revision := record.key, record.wake, record.revision
	store := h.owedStore
	now := h.clk().Now()
	if wake.Key == "" {
		return !h.deleteOwed(ctx, key, revision)
	}
	deadline := time.UnixMilli(wake.OwedAt).Add(h.bound())
	if !now.Before(deadline) {
		return h.expireOwed(ctx, key, revision, wake)
	}
	if !pass.landed && now.Before(time.UnixMilli(wake.NextAt)) {
		h.scheduleOwed(key, time.UnixMilli(wake.NextAt))
		return true
	}
	// Claim the retry before reading the registry, so simultaneous sweeps share the same lookup budget.
	wake.NextAt = h.retryAt(wake, now).UnixMilli()
	revision, err := writeOwed(ctx, store, key, wake, revision)
	if !h.owedWriteOK(key, err) {
		return true
	}
	h.scheduleOwed(key, time.UnixMilli(wake.NextAt))
	h.owedRetried.Inc()
	project := roleWakeProject(wake.Report.Role)
	if sessionID := wake.Report.Session; sessionID != "" {
		var found bool
		if project, found = pass.projects[sessionID]; !found {
			project = agentWakeProject(ctx, h.clk(), h, sessionID, legionEntryRead{})
			pass.projects[sessionID] = project
		}
	}
	resolvedInTime := project.token != "" && h.clk().Now().Before(deadline)
	route := h.wakeStore().route(project)
	item, built := wake.envelope(h)
	if !built {
		return !h.deleteOwed(ctx, key, revision)
	}
	nStored, resolved := len(wake.Stored), wake.Resolved
	err = pass.replayable(ctx, h, route, wake.Stored)
	if err == nil {
		_, err = storeWakeCopies(ctx, h.clk(), h.client, &item, route, wake.Report, &wake.Stored, deadline)
	}
	if len(wake.Stored) > nStored {
		// The window read before the publish cannot see a change the broker applied while the
		// publish was in flight; reading it again names the replay that may have stored a twin.
		if changed := h.windowCoversOwedWakes(ctx); changed != nil {
			h.logger.Error("the stream's duplicate window changed across an owed wake's replay, so the broker may hold a second copy",
				append(owedWakeAttrs(wake), slog.String("error", changed.Error()))...)
		}
	}
	if errors.Is(err, errOwedWakeExpired) {
		wake.Resolved = resolved || resolvedInTime
		return h.expireOwed(ctx, key, revision, wake)
	}
	wake.Resolved = resolved || project.token != ""
	if err == nil && route.final {
		if h.deleteOwed(ctx, key, revision) {
			h.owedWakes.Inc([2]string{"outcome", owedOutcomePublished})
			return false
		}
		return true
	}
	if err != nil {
		h.logger.Warn("listener could not store all copies of an owed legion wake", append(owedWakeAttrs(wake), slog.String("error", err.Error()))...)
	}
	if len(wake.Stored) != nStored || wake.Resolved != resolved {
		wake.TraceID, wake.Report.At = item.TraceID, item.IssuedAt
		_, err := writeOwed(ctx, store, key, wake, revision)
		h.owedWriteOK(key, err)
	}
	return true
}

func (h *legionHandoff) owedWriteOK(key string, err error) bool {
	if err == nil {
		return true
	}
	if !bus.IsCASConflict(err) {
		h.logger.Warn("listener could not write back an owed legion wake record", slog.String("key", key), slog.String("error", err.Error()))
	}
	return false
}

func (h *legionHandoff) sweepOwed(ctx context.Context, full bool) {
	if h.owedStore == nil {
		return
	}
	if full {
		h.refreshOwedBound(ctx)
		h.scanOwed(ctx, ">", newOwedPass(false))
		return
	}
	pass := newOwedPass(false)
	for _, key := range h.dueOwed(h.clk().Now()) {
		if ctx.Err() != nil {
			return
		}
		value, revision, err := h.owedStore.Get(ctx, key)
		if err != nil {
			h.logger.Warn("listener could not read an owed legion wake record", slog.String("key", key), slog.String("error", err.Error()))
		} else if revision == 0 {
			h.scheduleOwed(key, time.Time{})
		} else {
			h.settleOwed(ctx, h.readOwedRecord(key, value, revision), pass)
		}
	}
}

func (h *legionHandoff) scanOwed(ctx context.Context, filter string, pass *owedPass) {
	var records []owedRecord
	if err := h.owedStore.Each(ctx, filter, func(key string, value []byte, revision uint64) error {
		records = append(records, h.readOwedRecord(key, value, revision))
		return nil
	}); err != nil {
		h.logger.Warn("listener could not list owed legion wakes", slog.String("filter", filter), slog.String("error", err.Error()))
		return
	}
	count := 0
	for _, record := range records {
		if ctx.Err() != nil {
			return
		}
		if h.settleOwed(ctx, record, pass) {
			count++
		}
	}
	if !pass.landed {
		h.owedGauge.Set(int64(count))
	}
}

func (h *legionHandoff) settleLanded(ctx context.Context, sessionID string) {
	h.scanOwed(ctx, owedWakeTarget(wakeReport{Session: sessionID})+".*", newOwedPass(true))
}

func (h *legionHandoff) entriesLanded(entries ...legionagents.Entry) {
	if h == nil || h.landed == nil {
		return
	}
	for _, entry := range entries {
		select {
		case h.landed <- entry.SessionID:
		default:
		}
	}
}

func (h *legionHandoff) scheduleOwed(key string, at time.Time) {
	h.owedMu.Lock()
	defer h.owedMu.Unlock()
	if at.IsZero() {
		delete(h.owedRetries, key)
		return
	}
	if h.owedRetries == nil {
		h.owedRetries = make(map[string]time.Time)
	}
	h.owedRetries[key] = at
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
	running.Go(func() { h.runOwedLandings(ctx) })
	running.Go(func() {
		h.sweepOwed(ctx, true)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		h.runOwedSweeps(ctx, ticker.C)
	})
	go func() {
		running.Wait()
		close(done)
	}()
	return done
}
