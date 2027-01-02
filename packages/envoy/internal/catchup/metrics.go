package catchup

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/oldmail"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	outcomeNoPlace     = "no_place"
	outcomeNoRequestID = "no_request_id"
	outcomeNotSent     = "not_sent"
	outcomeBadMail     = "bad_mail"

	outcomePage            = "page"
	outcomePageWaitsForRow = "page_waits_for_row"
	outcomePageWaitsForOld = "page_waits_for_old"
	outcomeHandedOn        = "handed_on"
	outcomeGapsFull        = "gaps_full"
	outcomeNoKnownEnd      = "no_known_end"
	outcomeStored          = "stored"
	outcomeTooHigh         = "too_high"
	outcomeBusy            = "busy"

	outcomeNoReplyAddress = "no_reply_address"

	outcomeNoGroup        = "no_group"
	outcomeEndUnavailable = "end_unavailable"
)

var callOutcomes = map[string][]string{
	native.SessionCallVerbList: {
		native.SessionListStatusStored, native.SessionListStatusChanged, native.SessionListStatusNoList, native.SessionListStatusEnded,
		native.SessionCallRefusalListTooLarge, outcomeNoPlace, outcomeNoGroup, outcomeEndUnavailable,
	},
	native.SessionCallVerbMail: {
		outcomePage, outcomePageWaitsForRow, outcomePageWaitsForOld, outcomeHandedOn, outcomeGapsFull, outcomeNoKnownEnd,
		native.SessionCallRefusalOtherMailbox, native.SessionCallRefusalNoList,
	},
	native.SessionCallVerbReceipt: {outcomeStored, outcomeTooHigh, native.SessionCallRefusalOtherMailbox},
	native.SessionCallVerbRefuse: {
		native.SessionRefuseStatusRefused, native.SessionRefuseStatusNotHere, outcomeTooHigh, native.SessionCallRefusalOtherMailbox,
	},
	native.SessionCallVerbRead: {
		native.SessionReadPageStatusPage, native.SessionReadPageStatusRefused, native.SessionReadPageStatusOtherLog,
		native.SessionReadOneStatusMessage, native.SessionReadOneStatusTooLarge, native.SessionReadOneStatusEnded, native.SessionReadOneStatusNotForYou,
		outcomeBusy, outcomeNoKnownEnd, native.SessionCallRefusalOtherMailbox,
	},
	verbReport:    {calls.StatusReport, calls.StatusNotKnownHere, outcomeNoReplyAddress},
	verbGiveAgain: {"marked", "nothing", "replaced", "old_path", "not_replaced", calls.StatusNotKnownHere, outcomeNoReplyAddress},
	verbSetPlace:  {"set", "right", "not_there", calls.StatusNotKnownHere, outcomeNoReplyAddress},
	verbMoveEnd:   {native.MoveEndStatusEnded, native.MoveEndStatusCounted, native.MoveEndStatusChanged, native.MoveEndStatusLaterStay, outcomeNoReplyAddress},
}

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
	calls          *metrics.Counter
	copies         *metrics.FixedCounter
	leftOut        *metrics.FixedCounter
	texts          *metrics.FixedHistogram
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
	s.registry.NewFloatGaugeFunc("envoy_catchup_oldest_owed_seconds", "How long the oldest copy had waited, at this replica's last look, that a session is owed whose host could take it. A copy counts from the second look at it on. 0 where none waits.", func() float64 { return s.owed.oldest(s.clock.Now()).Seconds() })
	duty := metrics.Label{Name: "duty", Values: []string{dutyRenewal, dutyLists, dutyLooks, dutyBacklog}}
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
		calls:   newCallCounter(s.registry),
		copies: s.registry.NewFixedCounter("envoy_catchup_copies_total", "Copies of mail by what became of them. confirmed and refused count a copy once, repeated each time that a page has it again, read_later each time that a text is read more than a minute after the log stored its message.", metrics.Label{Name: "what", Values: []string{
			string(calls.Confirmed), string(calls.Rejected), string(calls.Repeated), string(calls.Expired), string(calls.ReadLater),
		}}),
		leftOut: s.registry.NewFixedCounter("envoy_catchup_stored_left_out_total", "Stored messages of a topic that a page of read passed over, by why.", metrics.Label{Name: "why", Values: []string{
			string(calls.LeftWithheld), string(calls.LeftForged), string(calls.LeftUnreadable),
		}}),
		texts: s.registry.NewFixedHistogram("envoy_catchup_text_seconds", "Time of one read of a message by its number, by the kind of call that asked. mail also has the copies that every other call looks at, the operator's and the move tool's too, and those that a look at waiting mail reads.", metrics.DefaultBuckets, metrics.Label{Name: "call", Values: []string{
			native.SessionCallVerbMail, native.SessionCallVerbRead,
		}}),
		callsDropped:   s.registry.NewFixedCounter("envoy_catchup_calls_dropped_total", "Calls of sessions, other than heartbeats, of the operator and of the move tool, that the NATS client dropped, since the replica did not take them fast enough."),
		answersRefused: s.registry.NewFixedCounter("envoy_catchup_answers_refused_total", "Answers that the NATS server refused after the replica had sent them."),
		writes:         s.registry.NewFixedHistogram("envoy_catchup_write_seconds", "Time of a write of a presence until the store confirmed or refused it, or 3 seconds passed.", metrics.DefaultBuckets),
		recordTries: s.registry.NewFixedGauge("envoy_catchup_own_record_try_timestamp_seconds", "When this replica itself last tried to write the read service's record of itself, by outcome, and 0 where it never did. other_faster is a write of this replica that the store refused, since another was stored in between; held_back is a try that it left on purpose.", metrics.Label{Name: "outcome", Values: []string{
			recordWritten, recordOtherFaster, recordHeldBack, recordFailed,
		}}),
		cases: s.registry.NewFixedCounter("envoy_catchup_cases_total", "What the replica has found that an operator has to know, by case.", metrics.Label{Name: "case", Values: []string{
			string(lists.ListForeign), string(lists.ListPassedOver), string(lists.ListNumberTooHigh), string(lists.NumberWentBack),
			string(calls.BuildRefused), string(lists.StoreSettings), string(calls.MoveUnknown), string(calls.ReplacedUnread), string(calls.LeftOutStays), string(lists.ValueTooLarge),
			string(lists.ListOld), string(lists.HandoverOld),
			string(calls.CopyBesideChain), string(calls.CopyDamaged), string(calls.CopyTooYoung),
			string(calls.ServerNotAsked), string(calls.NewestNotThere), string(calls.PlaceWrong), string(oldmail.ReaderSilent),
		}}),
		lists: s.registry.NewFixedCounter("envoy_catchup_lists_total", "Lists of sessions that the replica wrote or compared by itself.", metrics.Label{Name: "what", Values: []string{
			string(lists.Renewed), string(lists.HandedOver), string(lists.Repaired), string(lists.TakenOver), string(lists.Compared),
		}}),
		dutyHeld:    s.registry.NewFixedGauge("envoy_catchup_duty_held", "1 while this replica is the one that does the duty for all sessions.", duty),
		dutyLastRun: s.registry.NewFixedGauge("envoy_catchup_duty_last_run_timestamp_seconds", "When this replica last ended a run of the duty, and 0 where it never did.", duty),
		uncompared:  s.registry.NewFixedGauge("envoy_catchup_lists_uncompared", "Sessions whose list the replica could not compare with the log yet, or whose name it could not give back to the session that replaced them, although it has tried all. 0 while it does not hold the duty lists."),
	}
}

func newCallCounter(registry *metrics.Registry) *metrics.Counter {
	counter := registry.NewCounter("envoy_catchup_calls_total", "Calls of sessions, other than heartbeats, of the operator and of the move tool, by what became of them. cause is why nothing could be decided; only the outcomes unavailable, end_unavailable and no_place have it.")
	for call, own := range callOutcomes {
		for _, outcome := range append(own, native.SessionCallRefusalUnavailable, native.SessionCallRefusalBadRequest, outcomeNoRequestID, outcomeNotSent) {
			causes := outcomeCauses[outcome]
			if causes == nil {
				causes = []lists.Cause{""}
			}
			for _, cause := range causes {
				counter.Declare(callLabels(call, outcome, cause)...)
			}
		}
	}
	return counter
}

func callLabels(call, outcome string, cause lists.Cause) [][2]string {
	labels := [][2]string{{"call", call}, {"outcome", outcome}}
	if cause != "" {
		labels = append(labels, [2]string{"cause", string(cause)})
	}
	return labels
}

func (s series) readTexts(took []time.Duration) {
	for _, d := range took {
		s.texts.Observe(d.Seconds(), native.SessionCallVerbRead)
	}
}

func (s series) countCall(call, outcome string, cause lists.Cause) {
	if outcomeCauses[outcome] == nil {
		cause = ""
	}
	s.calls.Inc(callLabels(call, outcome, cause)...)
}

func writeHealth(w http.ResponseWriter, status int, health listenerwire.Health) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(health)
}
