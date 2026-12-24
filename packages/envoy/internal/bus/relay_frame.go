package bus

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	RelayHeaderSubject       = "Envoy-Subject"
	RelayHeaderStoredSubject = "Envoy-Stored-Subject"
	RelayHeaderStreamSeq     = "Envoy-Stream-Seq"
	RelayHeaderStreamID      = "Envoy-Stream-Id"
	RelayHeaderDelivered     = "Envoy-Delivered"
	RelayHeaderStoredAt      = "Envoy-Stored-At"
	RelayHeaderGap           = "Envoy-Gap"
	RelayHeaderGapReason     = "Envoy-Gap-Reason"
)

type RelayGapReason uint8

const (
	RelayGapRetention RelayGapReason = iota
	RelayGapRepositoryWithheld
	RelayGapReasonCount
)

var relayGapReasonNames = [RelayGapReasonCount]string{RelayGapRepositoryWithheld: "repository_withheld"}

func (r RelayGapReason) Name() string { return relayGapReasonNames[r] }

// JoinRelayGap is the reason one frame marks for a gap of reason next where it marks one of reason
// already (marked): the stream's retention gap over any other.
func JoinRelayGap(marked bool, reason, next RelayGapReason) RelayGapReason {
	if marked && reason == RelayGapRetention {
		return reason
	}
	return next
}

// RelayGapOf reads the gap mark of a relay frame's header: whether it marks a gap, and its reason.
func RelayGapOf(header nats.Header) (bool, RelayGapReason) {
	if header.Get(RelayHeaderGap) != "true" {
		return false, RelayGapRetention
	}
	if header.Get(RelayHeaderGapReason) == RelayGapRepositoryWithheld.Name() {
		return true, RelayGapRepositoryWithheld
	}
	return true, RelayGapRetention
}

// MarkRelayGap marks header with a gap of reason, as RelayFrameHeader writes one.
func MarkRelayGap(header nats.Header, reason RelayGapReason) {
	header.Set(RelayHeaderGap, "true")
	if name := reason.Name(); name != "" {
		header.Set(RelayHeaderGapReason, name)
	} else {
		header.Del(RelayHeaderGapReason)
	}
}

func RelayFrameHeader(subject string, seq uint64, streamID string, delivered uint64, storedAt time.Time, gap bool, gapReason RelayGapReason) nats.Header {
	header := nats.Header{}
	header.Set(RelayHeaderSubject, subject)
	header.Set(RelayHeaderStreamSeq, strconv.FormatUint(seq, 10))
	header.Set(RelayHeaderStreamID, streamID)
	header.Set(RelayHeaderDelivered, strconv.FormatUint(delivered, 10))
	header.Set(RelayHeaderStoredAt, storedAt.UTC().Format(time.RFC3339Nano))
	if gap {
		MarkRelayGap(header, gapReason)
	}
	return header
}

var relayFrameHeaderBase = largestRelayFrameHeader()

func largestRelayFrameHeader() int {
	longest := RelayGapRetention
	for reason := range RelayGapReasonCount {
		if len(reason.Name()) > len(longest.Name()) {
			longest = reason
		}
	}
	latest := time.Date(9999, time.December, 31, 23, 59, 59, 999_999_999, time.UTC)
	header := RelayFrameHeader("", math.MaxUint64, strings.Repeat("f", StreamIDBytes), math.MaxUint64, latest, true, longest)
	return MessageBytes(&nats.Msg{Header: header})
}

const StreamIDBytes = 32

// RelayFrameHeaderBytes is the largest header block the relay writes on a frame of a message stored
// on subject. A copy on a session's own per-session form is shown under the session's agent
// subject and names the subject it is stored on in RelayHeaderStoredSubject, so its block holds both.
func RelayFrameHeaderBytes(subject string) int {
	form, ok := contracts.PerSessionFormOf(subject)
	if !ok {
		return relayFrameHeaderBase + len(subject)
	}
	return relayFrameHeaderBase + len(contracts.LegacyAgentSubject(form.Session)) + len(RelayHeaderStoredSubject+": \r\n") + len(subject)
}
