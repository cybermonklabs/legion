package catchup

import (
	"encoding/json"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/calls"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	outcomeNoPlace     = "no_place"
	outcomeNoRequestID = "no_request_id"
	outcomeNotSent     = "not_sent"
	outcomeBadMail     = "bad_mail"
)

const (
	recordWritten     = "written"
	recordOtherFaster = "other_faster"
	recordHeldBack    = "held_back"
	recordFailed      = "failed"
)

type series struct {
	heartbeats     *metrics.FixedCounter
	heartbeatMail  *metrics.FixedCounter
	dropped        *metrics.FixedCounter
	calls          *metrics.FixedCounter
	callsDropped   *metrics.FixedCounter
	answersRefused *metrics.FixedCounter
	writes         *metrics.FixedHistogram
	recordTries    *metrics.FixedGauge
	cases          *metrics.FixedCounter
	lists          *metrics.FixedCounter
	dutyHeld       *metrics.FixedGauge
	dutyLastRun    *metrics.FixedGauge
	uncompared     *metrics.FixedGauge
}

func newSeries(s *Service) series {
	s.registry.NewGaugeFunc("envoy_catchup_writes_under_way", "Writes of presences that the store has not confirmed yet.", func() int64 { return int64(len(s.places)) })
	s.registry.NewFloatGaugeFunc("envoy_catchup_own_record_timestamp_seconds", "When the read service's record of itself was last stored, as this replica read or wrote it, and 0 until it has done either.", s.timestamp(&s.recordedAt))
	s.registry.NewFloatGaugeFunc("envoy_catchup_own_record_since_timestamp_seconds", "From when presences are written without a break, as the read service's record of itself said when this replica last read it. 0 where it read none.", s.timestamp(&s.recordsSince))
	duty := metrics.Label{Name: "duty", Values: []string{dutyRenewal, dutyLists}}
	return series{
		heartbeats: s.registry.NewFixedCounter("envoy_catchup_heartbeats_total", "Heartbeats by what became of them.", metrics.Label{Name: "outcome", Values: []string{
			string(native.HeartbeatPresenceStands), string(native.HeartbeatPresenceEnded),
			string(native.HeartbeatRefusalUnavailable), string(native.HeartbeatRefusalBadRequest),
			outcomeNoPlace, outcomeNoRequestID, outcomeNotSent,
		}}),
		heartbeatMail: s.registry.NewFixedCounter("envoy_catchup_heartbeat_mail_total", "Heartbeats with a mail part whose presence is written, by what the answer says of the mail.", metrics.Label{Name: "outcome", Values: []string{
			native.HeartbeatMailStateKnown, native.HeartbeatMailStateUnknown, outcomeBadMail, outcomeNoPlace,
		}}),
		dropped: s.registry.NewFixedCounter("envoy_catchup_heartbeats_dropped_total", "Heartbeats that the NATS client dropped, since the replica did not take them fast enough."),
		calls: s.registry.NewFixedCounter("envoy_catchup_calls_total", "Calls of sessions, other than heartbeats, by what became of them.", metrics.Label{Name: "call", Values: []string{native.SessionCallVerbList}}, metrics.Label{Name: "outcome", Values: []string{
			native.SessionListStatusStored, native.SessionListStatusChanged, native.SessionListStatusNoList, native.SessionListStatusEnded,
			native.SessionCallRefusalUnavailable, native.SessionCallRefusalBadRequest, native.SessionCallRefusalListTooLarge,
			outcomeNoRequestID, outcomeNotSent,
		}}),
		callsDropped:   s.registry.NewFixedCounter("envoy_catchup_calls_dropped_total", "Calls of sessions, other than heartbeats, that the NATS client dropped, since the replica did not take them fast enough."),
		answersRefused: s.registry.NewFixedCounter("envoy_catchup_answers_refused_total", "Answers that the NATS server refused after the replica had sent them."),
		writes:         s.registry.NewFixedHistogram("envoy_catchup_write_seconds", "Time of a write of a presence until the store confirmed or refused it, or 3 seconds passed.", metrics.DefaultBuckets),
		recordTries: s.registry.NewFixedGauge("envoy_catchup_own_record_try_timestamp_seconds", "When this replica itself last tried to write the read service's record of itself, by outcome, and 0 where it never did. other_faster is a write of this replica that the store refused, since another was stored in between; held_back is a try that it left on purpose.", metrics.Label{Name: "outcome", Values: []string{
			recordWritten, recordOtherFaster, recordHeldBack, recordFailed,
		}}),
		cases: s.registry.NewFixedCounter("envoy_catchup_cases_total", "What the replica has found that an operator has to know, by case.", metrics.Label{Name: "case", Values: []string{
			string(lists.ListForeign), string(lists.ListPassedOver), string(lists.ListNumberTooHigh), string(lists.NumberWentBack),
			string(buildRefused), string(lists.StoreSettings), string(calls.MoveUnknown), string(calls.ReplacedUnread), string(lists.ValueTooLarge),
			string(lists.ListOld),
		}}),
		lists: s.registry.NewFixedCounter("envoy_catchup_lists_total", "Lists of sessions that the replica wrote or compared by itself.", metrics.Label{Name: "what", Values: []string{
			string(lists.Renewed), string(lists.Repaired), string(lists.TakenOver), string(lists.Compared),
		}}),
		dutyHeld:    s.registry.NewFixedGauge("envoy_catchup_duty_held", "1 while this replica is the one that does the duty for all sessions.", duty),
		dutyLastRun: s.registry.NewFixedGauge("envoy_catchup_duty_last_run_timestamp_seconds", "When this replica last ended a run of the duty, and 0 where it never did.", duty),
		uncompared:  s.registry.NewFixedGauge("envoy_catchup_lists_uncompared", "Sessions whose list the replica could not compare with the log yet, although it has tried all lists. 0 while it does not hold the duty lists."),
	}
}

func writeHealth(w http.ResponseWriter, status int, health listenerwire.Health) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(health)
}
