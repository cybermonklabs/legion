package censusstate

import "github.com/sjawhar/envoy/internal/metrics"

// The census series the store's snapshot serves (docs/architecture.md, "Delivery and traffic
// series" and "Reading the census").
const (
	UncountedSeries         = "envoy_stream_messages_uncounted_total"
	BaselineSequenceSeries  = "envoy_stream_census_baseline_sequence"
	BaselineTimestampSeries = "envoy_stream_census_baseline_timestamp_seconds"
)

// RegisterCensusSeries registers on r the three series of the census record: the committed
// uncounted total U, the baseline's sequence and the baseline's write time in seconds, each
// written at a scrape from one Snapshot (metrics.NewSnapshotCollector), so a scrape never pairs U
// with another record's baseline. A scrape whose snapshot may not be served, or whose incarnation
// holds no census record, writes the three series' HELP and TYPE lines and no sample, not a 0. The
// write time is the record's own, the writer's wall clock when it wrote the baseline, never the
// reader's clock or the stream's creation. A scrape sends no request.
func (s *Store) RegisterCensusSeries(r *metrics.Registry) {
	uncounted := metrics.NewSnapshotCounter(UncountedSeries,
		"U, the census record's committed count of stream sequences the stream removed before the census read them; a reading takes its largest value among the listeners that serve the newest envoy_stream_census_baseline_timestamp_seconds, never the sum")
	sequence := metrics.NewSnapshotGauge(BaselineSequenceSeries,
		"The stream sequence at which the committed census record's count starts, served with U from one snapshot")
	written := metrics.NewSnapshotGauge(BaselineTimestampSeries,
		"The UTC wall-clock time at which the census wrote the committed record's baseline, served with U from one snapshot")
	r.NewSnapshotCollector(func(samples *metrics.SnapshotSamples) {
		snapshot, ok := s.Snapshot()
		if !ok || snapshot.Frontier == nil {
			return
		}
		record := snapshot.Frontier
		samples.Uint(uncounted, record.Uncounted)
		samples.Uint(sequence, record.BaselineSequence)
		samples.Float(written, float64(record.BaselineWrittenAt.UnixNano())/1e9)
	}, uncounted, sequence, written)
}
