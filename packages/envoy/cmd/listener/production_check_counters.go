package main

import (
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

// productionCheckCounters names the bucket writes the production check measures: the interest
// reaper's stops, row deletes and chunk collection (store.WithReaperCounters), and the known-session
// sweep's touches and chunk collection (session.WithKnownSessionCounters). Each counts a write as it
// is sent, and a key the bucket handle refuses before sending takes no count (kvchunk.Sent).
type productionCheckCounters struct {
	InterestReaperStopped       *metrics.Counter
	InterestReaperDeleted       *metrics.Counter
	InterestChunksCollected     *metrics.Counter
	KnownSessionRefreshes       *metrics.Counter
	KnownSessionChunksCollected *metrics.Counter
}

// newProductionCheckCounters registers the five counters on met, once at the listener's start, so
// each has its TYPE line on /metrics, with no sample, before any write moves it.
func newProductionCheckCounters(met *metrics.Registry) productionCheckCounters {
	return productionCheckCounters{
		InterestReaperStopped:       met.NewCounter("envoy_interest_reaper_stopped_total", "Bucket writes sent to stop interest rows."),
		InterestReaperDeleted:       met.NewCounter("envoy_interest_reaper_deleted_total", "Bucket writes sent to delete reaped interest rows and their chunks."),
		InterestChunksCollected:     met.NewCounter("envoy_interest_chunks_collected_total", "Chunk deletes sent by the interest collection."),
		KnownSessionRefreshes:       met.NewCounter("envoy_known_session_refreshes_total", "Bucket writes sent to touch known-session records."),
		KnownSessionChunksCollected: met.NewCounter("envoy_known_session_chunks_collected_total", "Chunk deletes sent by the known-session collection."),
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
