package catchup

import (
	"encoding/json"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	outcomeNoPlace     = "no_place"
	outcomeNoRequestID = "no_request_id"
	outcomeNotSent     = "not_sent"
)

const (
	recordWritten     = "written"
	recordOtherFaster = "other_faster"
	recordHeldBack    = "held_back"
	recordFailed      = "failed"
)

type series struct {
	heartbeats     *metrics.FixedCounter
	dropped        *metrics.FixedCounter
	answersRefused *metrics.FixedCounter
	writes         *metrics.FixedHistogram
	recordTries    *metrics.FixedGauge
}

func newSeries(s *Service) series {
	s.registry.NewGaugeFunc("envoy_catchup_writes_under_way", "Writes of presences that the store has not confirmed yet.", func() int64 { return int64(len(s.places)) })
	s.registry.NewFloatGaugeFunc("envoy_catchup_own_record_timestamp_seconds", "When the read service's record of itself was last stored, as this replica read or wrote it, and 0 until it has done either.", s.timestamp(&s.recordedAt))
	s.registry.NewFloatGaugeFunc("envoy_catchup_own_record_since_timestamp_seconds", "From when presences are written without a break, as the read service's record of itself said when this replica last read it. 0 where it read none.", s.timestamp(&s.recordsSince))
	return series{
		heartbeats: s.registry.NewFixedCounter("envoy_catchup_heartbeats_total", "Heartbeats by what became of them.", metrics.Label{Name: "outcome", Values: []string{
			string(native.HeartbeatPresenceStands), string(native.HeartbeatPresenceEnded),
			string(native.HeartbeatRefusalUnavailable), string(native.HeartbeatRefusalBadRequest),
			outcomeNoPlace, outcomeNoRequestID, outcomeNotSent,
		}}),
		dropped:        s.registry.NewFixedCounter("envoy_catchup_heartbeats_dropped_total", "Heartbeats that the NATS client dropped, since the replica did not take them fast enough."),
		answersRefused: s.registry.NewFixedCounter("envoy_catchup_answers_refused_total", "Answers that the NATS server refused after the replica had sent them."),
		writes:         s.registry.NewFixedHistogram("envoy_catchup_write_seconds", "Time of a write of a presence until the store confirmed or refused it, or 3 seconds passed.", metrics.DefaultBuckets),
		recordTries: s.registry.NewFixedGauge("envoy_catchup_own_record_try_timestamp_seconds", "When this replica itself last tried to write the read service's record of itself, by outcome, and 0 where it never did. other_faster is a write of this replica that the store refused, since another was stored in between; held_back is a try that it left on purpose.", metrics.Label{Name: "outcome", Values: []string{
			recordWritten, recordOtherFaster, recordHeldBack, recordFailed,
		}}),
	}
}

func writeHealth(w http.ResponseWriter, status int, health listenerwire.Health) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(health)
}
