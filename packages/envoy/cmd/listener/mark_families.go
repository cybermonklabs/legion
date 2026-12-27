package main

// mark_families.go holds the two private mark families (bus.PrivateNativeSubjects) out of every
// session's stored interests and consumer filter against what an older listener still writes. Its
// registration can commit a session's consumer filter and interest row and then fail its session
// write (registerPass, api.go), which no session-row event reports, so the cleanup runs on its own
// timer rather than on session events. The relay's wire guard (sessionRelays.withholdPrivateFrame)
// keeps each frame private meanwhile; the cleanup ends what an older write left behind.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
)

const (
	markFamilyCleanupEvery    = 30 * time.Second
	markFamiliesPrivateMetric = "envoy_listener_mark_families_private"
	markFamilyWithheldMetric  = "envoy_listener_mark_family_withheld_total"
)

var markFamilies = bus.PrivateNativeSubjects()

func reachesMarkFamily(topic string) bool {
	return slices.ContainsFunc(markFamilies, func(family string) bool { return bus.SubjectsOverlap(topic, family) })
}

func interestReachesMarkFamily(item store.Interest) bool {
	return slices.ContainsFunc(item.Topics, reachesMarkFamily)
}

// filterReachesMarkFamily counts a consumer with no filter at all, since it delivers every stored
// subject.
func filterReachesMarkFamily(config jetstream.ConsumerConfig) bool {
	if config.FilterSubject == "" && len(config.FilterSubjects) == 0 {
		return true
	}
	return reachesMarkFamily(config.FilterSubject) || slices.ContainsFunc(config.FilterSubjects, reachesMarkFamily)
}

func newMarkFamilyWithheldCounter(met *metrics.Registry) *metrics.Counter {
	withheld := met.NewCounter(markFamilyWithheldMetric,
		"Deliveries of a message stored on a private mark family's subject that a session's relay acknowledged on that session's consumer and sent the session nothing of, neither the message nor a notice of it")
	withheld.Declare()
	return withheld
}

// owedRefilters are the sessions whose consumer filter this listener owes a confirmed repair: each
// session whose row the cleanup cleans, whatever its machine, and each whose relay withheld a
// private frame. An obligation outlives its row's cleaning, so a later pass completes it with no
// heartbeat or registration, unless the row is missing: the repair then waits for the session's next
// registration. Each carries a sequence, so a repair discharges only the obligation it read, and one
// owed again while that repair ran stays for the next pass. The mutex is held for no store or consumer
// call.
type owedRefilters struct {
	mu   sync.Mutex
	seq  uint64
	owed map[string]uint64
}

func (o *owedRefilters) owe(sessionID string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.seq++
	if o.owed == nil {
		o.owed = map[string]uint64{}
	}
	o.owed[sessionID] = o.seq
}

func (o *owedRefilters) snapshot() map[string]uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return maps.Clone(o.owed)
}

func (o *owedRefilters) discharge(sessionID string, seq uint64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.owed[sessionID] == seq {
		delete(o.owed, sessionID)
	}
}

func (o *owedRefilters) empty() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.owed) == 0
}

// markFamilyCleanup removes from every stored interest row the topics that reach a private mark
// family and repairs the consumer filters it owes. Only a listener holding the session-consumer
// grant (sessionDelivery.holdsConsumerGrant) writes: a listener without it, the one beside Dispatch
// among them, only observes its own view through private.
type markFamilyCleanup struct {
	d      *listenerDeps
	owed   *owedRefilters
	clock  clock.Clock
	logger *logging.Logger
}

func (c *markFamilyCleanup) start(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.run(ctx)
	}()
	return done
}

func (c *markFamilyCleanup) run(ctx context.Context) {
	for c.d.registry.WaitForCacheReady(ctx) != nil {
		if !c.wait(ctx) {
			return
		}
	}
	for {
		c.pass(ctx)
		if !c.wait(ctx) {
			return
		}
	}
}

func (c *markFamilyCleanup) wait(ctx context.Context) bool {
	timer := c.clock.NewTimer(markFamilyCleanupEvery)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C():
		return true
	}
}

// pass removes the reaching topics through Registry.Remove, which keeps a row's other topics, its
// Stopped flag and its UpdatedAt where the row is stopped; a registration's write would clear
// Stopped. Each obligation is recorded before its removal is tried, so a removal that fails after
// its write landed still has its consumer repaired. A failed removal or repair leaves its work to
// the next pass.
func (c *markFamilyCleanup) pass(ctx context.Context) {
	items, err := c.d.registry.List()
	if err != nil {
		return
	}
	if !slices.ContainsFunc(items, interestReachesMarkFamily) && c.owed.empty() {
		return
	}
	grantCtx, cancel := context.WithTimeout(ctx, listenerSendRequestBudget)
	holds, err := c.d.consumers.holdsConsumerGrant(grantCtx)
	cancel()
	if err != nil {
		c.logger.Warn("listener could not learn whether it holds the session-consumer grant, so it leaves the interests of the private mark families to its next pass",
			slog.String("error", err.Error()))
		return
	}
	if !holds {
		return
	}
	sent := sentSeries(c.d.checkCounters.RecordWrites, "term", "mark_family_prune")
	for _, item := range items {
		reaching := slices.DeleteFunc(slices.Clone(item.Topics), func(topic string) bool { return !reachesMarkFamily(topic) })
		if len(reaching) == 0 {
			continue
		}
		c.owed.owe(item.SessionID)
		removeCtx, cancel := context.WithTimeout(ctx, listenerSendRequestBudget)
		removal, err := c.d.registry.Remove(removeCtx, item.SessionID, reaching, store.RoleReleaseAuthority{}, sent)
		if err == nil && !item.Stopped {
			recordFollowedTopics(removeCtx, c.d, item.SessionID, sent, c.logger)
		}
		cancel()
		if err != nil {
			c.logger.Warn("listener could not remove a session's interests in a private mark family; its next pass tries again",
				slog.String("session_id", item.SessionID), slog.Any("topics", reaching), slog.String("error", err.Error()))
			continue
		}
		c.logger.Info("listener removed a session's interests in a private mark family, which an older listener stored",
			slog.String("session_id", item.SessionID), slog.Any("topics", removal.Removed), slog.Bool("stopped", item.Stopped))
	}
	for sessionID, seq := range c.owed.snapshot() {
		repairCtx, cancel := context.WithTimeout(ctx, listenerSendRequestBudget)
		err := repairMarkFamilyFilter(repairCtx, c.d, sessionID)
		cancel()
		if err != nil {
			c.logger.Warn("listener could not confirm a session consumer's filter free of the private mark families; its next pass repairs it again",
				slog.String("session_id", sessionID), slog.String("error", err.Error()))
			continue
		}
		c.owed.discharge(sessionID, seq)
	}
}

// repairMarkFamilyFilter writes sessionID's consumer filter from its stored row, which
// storedRowFilter's private-family reduction leaves free of both families, through
// storedFilterWrite's lock and revision fence, never refollow, which hides a refused or unconfirmed
// write. storedFilterWrite answers nil for a write whose answer was lost where the fence could not
// prove it, so only the read after it confirms: a consumer the stream does not hold, or one whose
// filter reaches neither family.
func repairMarkFamilyFilter(ctx context.Context, d *listenerDeps, sessionID string) error {
	if err := d.consumers.storedFilterWrite(ctx, d.registry, d.sessions, sessionID, filterAfterMarkCleanup); err != nil {
		return err
	}
	info, err := d.consumers.consumers.Info(ctx, sessionID)
	switch {
	case errors.Is(err, bus.ErrSessionConsumerNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("read %s's session consumer: %w", sessionID, err)
	case filterReachesMarkFamily(info.Config):
		return fmt.Errorf("%s's session consumer filters on %q and %q, which reach a private mark family", sessionID, info.Config.FilterSubject, info.Config.FilterSubjects)
	}
	return nil
}

// private is envoy_listener_mark_families_private, read from this listener's own copy of the
// interests and its own obligations at each scrape, with no NATS call, so a lost watch or a newly
// observed dirty row lowers it before the next pass.
func (c *markFamilyCleanup) private() int64 {
	registry := c.d.registry
	if registry.Servable() != nil || registry.WatchErr() != nil || !c.owed.empty() {
		return 0
	}
	items, err := registry.List()
	if err != nil || slices.ContainsFunc(items, interestReachesMarkFamily) {
		return 0
	}
	return 1
}
