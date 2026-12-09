package main

import "github.com/sjawhar/envoy/internal/metrics"

// productionCheckCounters names the bucket writes the production check measures.
type productionCheckCounters struct {
	InterestReaperStopped       *metrics.Counter
	InterestReaperDeleted       *metrics.Counter
	InterestChunksCollected     *metrics.Counter
	KnownSessionRefreshes       *metrics.Counter
	KnownSessionChunksCollected *metrics.Counter
}

func newProductionCheckCounters(met *metrics.Registry) productionCheckCounters {
	return productionCheckCounters{
		InterestReaperStopped:       met.NewCounter("envoy_interest_reaper_stopped_total", "Bucket writes sent to stop interest rows."),
		InterestReaperDeleted:       met.NewCounter("envoy_interest_reaper_deleted_total", "Bucket writes sent to delete reaped interest rows and their chunks."),
		InterestChunksCollected:     met.NewCounter("envoy_interest_chunks_collected_total", "Chunk deletes sent by the interest collection."),
		KnownSessionRefreshes:       met.NewCounter("envoy_known_session_refreshes_total", "Bucket writes sent to touch known-session records."),
		KnownSessionChunksCollected: met.NewCounter("envoy_known_session_chunks_collected_total", "Chunk deletes sent by the known-session collection."),
	}
}
