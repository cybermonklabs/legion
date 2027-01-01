package main

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
)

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

func newProductionCheckCounters(met *metrics.Registry) productionCheckCounters {
	return productionCheckCounters{
		InterestReaperStopped:       met.NewCounter("envoy_interest_reaper_stopped_total", "Bucket writes sent to stop interest rows."),
		InterestReaperDeleted:       met.NewCounter("envoy_interest_reaper_deleted_total", "Bucket writes sent to delete reaped interest rows and their chunks."),
		InterestChunksCollected:     met.NewCounter("envoy_interest_chunks_collected_total", "Chunk deletes sent by the interest collection."),
		KnownSessionRefreshes:       met.NewCounter("envoy_known_session_refreshes_total", "Bucket writes sent to touch known-session records."),
		KnownSessionChunksCollected: met.NewCounter("envoy_known_session_chunks_collected_total", "Chunk deletes sent by the known-session collection."),

		Registrations:                 met.NewCounter("envoy_listener_registrations_total", "Registrations by the path that wrote the session entry (path): unchanged, the one entry write of a heartbeat that changed nothing, counted once as its first send goes out, or full; a heartbeat whose unchanged write is followed by a full-path fallback counts once on each series."),
		FullRegistrationWrites:        met.NewCounter("envoy_listener_full_registration_writes_total", "Bucket writes a full registration sent, by bucket: sessions, interests or known_sessions."),
		RecordWrites:                  met.NewCounter("envoy_listener_record_writes_total", "Interest and known-session bucket writes sent by a clean stop, an unsubscribe, an interest admin delete, a role claim, an edge prune or a registration refused for a private project's topic, by term."),
		EdgeSessionWrites:             met.NewCounter("envoy_edge_session_writes_total", "Session entry writes an edge listener sent, by kind: renewal, gap_mark_set, gap_mark_clear or elsewhere_mark."),
		KnownSessionReapWrites:        met.NewCounter("envoy_known_session_reap_writes_total", "Bucket writes sent to record a reaped session's last heartbeat in its known-session record."),
		SessionConsumerRepairRewrites: met.NewCounter("envoy_session_consumer_repair_rewrites_total", "Compare-and-swaps sent to write a session's entry back unchanged, so the listener that answers it registers it in full."),
	}
}

func (c productionCheckCounters) reaper() store.ReaperCounters {
	return store.ReaperCounters{
		Stopped:         c.InterestReaperStopped,
		Deleted:         c.InterestReaperDeleted,
		ChunksCollected: c.InterestChunksCollected,
	}
}

func (c productionCheckCounters) knownSessions() session.KnownSessionCounters {
	return session.KnownSessionCounters{
		Refreshes:       c.KnownSessionRefreshes,
		ChunksCollected: c.KnownSessionChunksCollected,
	}
}

func sentSeries(counter *metrics.Counter, name, value string) bus.Sent {
	return labelledSent{counter: counter, label: [2]string{name, value}}
}

type labelledSent struct {
	counter *metrics.Counter
	label   [2]string
}

func (s labelledSent) Inc(labels ...[2]string) {
	if len(labels) == 0 {
		s.counter.Inc(s.label)
		return
	}
	s.counter.Inc(append([][2]string{s.label}, labels...)...)
}
