package main

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

// productionCheckCounters names the bucket writes the production check measures: the interest
// reaper's stops, row deletes and chunk collection (store.WithReaperCounters), and the known-session
// sweep's touches and chunk collection (session.WithKnownSessionCounters). Each counts a write as it
// is sent, and a key the bucket handle refuses before sending takes no count (kvchunk.Sent).
//
// Beside them are the registrations by the path they take and the writes of the paths that write
// the session, interest and known-session buckets on a request's or a reap's behalf, each
// labelled by its term where one counter holds several: Registrations by path ("full",
// "unchanged"), FullRegistrationWrites by bucket ("sessions", "interests", "known_sessions"),
// RecordWrites by term ("clean_stop", "unsubscribe", "interest_admin_delete", "role_claim",
// "edge_prune"), EdgeSessionWrites by kind ("renewal", "gap_mark_set", "gap_mark_clear"), and
// KnownSessionReapWrites and SessionConsumerRepairRewrites with no label. A write path is handed
// one series of them (sentSeries, or the counter itself where it carries no label), so each sent
// attempt belongs to exactly one path.
type productionCheckCounters struct {
	InterestReaperStopped       *metrics.Counter
	InterestReaperDeleted       *metrics.Counter
	InterestChunksCollected     *metrics.Counter
	KnownSessionRefreshes       *metrics.Counter
	KnownSessionChunksCollected *metrics.Counter

	Registrations                 *metrics.Counter
	FullRegistrationWrites        *metrics.Counter
	RecordWrites                  *metrics.Counter
	EdgeSessionWrites             *metrics.Counter
	KnownSessionReapWrites        *metrics.Counter
	SessionConsumerRepairRewrites *metrics.Counter
}

// newProductionCheckCounters registers the eleven counters on met, once at the listener's start, so
// each has its TYPE line on /metrics, with no sample, before any write moves it.
func newProductionCheckCounters(met *metrics.Registry) productionCheckCounters {
	return productionCheckCounters{
		InterestReaperStopped:       met.NewCounter("envoy_interest_reaper_stopped_total", "Bucket writes sent to stop interest rows."),
		InterestReaperDeleted:       met.NewCounter("envoy_interest_reaper_deleted_total", "Bucket writes sent to delete reaped interest rows and their chunks."),
		InterestChunksCollected:     met.NewCounter("envoy_interest_chunks_collected_total", "Chunk deletes sent by the interest collection."),
		KnownSessionRefreshes:       met.NewCounter("envoy_known_session_refreshes_total", "Bucket writes sent to touch known-session records."),
		KnownSessionChunksCollected: met.NewCounter("envoy_known_session_chunks_collected_total", "Chunk deletes sent by the known-session collection."),

		Registrations:                 met.NewCounter("envoy_listener_registrations_total", "Registrations by the path that wrote the session entry (path): unchanged, the one entry write of a heartbeat that changed nothing, counted as it is sent, or full; a heartbeat whose unchanged write is followed by a full-path fallback counts once on each series."),
		FullRegistrationWrites:        met.NewCounter("envoy_listener_full_registration_writes_total", "Bucket writes a full registration sent, by bucket: sessions, interests or known_sessions."),
		RecordWrites:                  met.NewCounter("envoy_listener_record_writes_total", "Interest and known-session bucket writes sent by a clean stop, an unsubscribe, an interest admin delete, a role claim or an edge prune, by term."),
		EdgeSessionWrites:             met.NewCounter("envoy_edge_session_writes_total", "Session entry writes an edge listener sent, by kind: renewal, gap_mark_set or gap_mark_clear."),
		KnownSessionReapWrites:        met.NewCounter("envoy_known_session_reap_writes_total", "Bucket writes sent to record a reaped session's last heartbeat in its known-session record."),
		SessionConsumerRepairRewrites: met.NewCounter("envoy_session_consumer_repair_rewrites_total", "Compare-and-swaps sent to write a session's entry back unchanged, so the listener that answers it registers it in full."),
	}
}

// reaper maps the listener's production-check counters onto store.WithReaperCounters.
func (c productionCheckCounters) reaper() store.ReaperCounters {
	return store.ReaperCounters{
		Stopped:         c.InterestReaperStopped,
		Deleted:         c.InterestReaperDeleted,
		ChunksCollected: c.InterestChunksCollected,
	}
}

// knownSessions maps the listener's production-check counters onto session.WithKnownSessionCounters.
func (c productionCheckCounters) knownSessions() session.KnownSessionCounters {
	return session.KnownSessionCounters{
		Refreshes:       c.KnownSessionRefreshes,
		ChunksCollected: c.KnownSessionChunksCollected,
	}
}

// sentSeries is the one series of counter whose label name has value, as a write path counts its
// sends (bus.Sent, kvchunk.Sent): kvchunk and bus call Inc with no label, and each Inc moves that
// series. A label an Inc passes is added after it.
func sentSeries(counter *metrics.Counter, name, value string) bus.Sent {
	return labelledSent{counter: counter, label: [2]string{name, value}}
}

// labelledSent is sentSeries' series: counter, moved under label.
type labelledSent struct {
	counter *metrics.Counter
	label   [2]string
}

// Inc moves the series by one.
func (s labelledSent) Inc(labels ...[2]string) {
	if len(labels) == 0 {
		s.counter.Inc(s.label)
		return
	}
	s.counter.Inc(append([][2]string{s.label}, labels...)...)
}

// answeredSends holds the bucket writes a call sends, each to be counted once its answer comes:
// every write before the last, answered before the next one was sent, and the last one unless
// the call ended with that answer lost.
type answeredSends struct{ sends atomic.Int64 }

func (s *answeredSends) Inc(...[2]string) { s.sends.Add(1) }

// answered moves series once for each write whose answer came, err being the call's.
func (s *answeredSends) answered(series bus.Sent, err error) {
	sends := s.sends.Load()
	if sends > 0 && (errors.Is(err, nats.ErrTimeout) || errors.Is(err, context.DeadlineExceeded)) {
		sends--
	}
	for range sends {
		series.Inc()
	}
}
