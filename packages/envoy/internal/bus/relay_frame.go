package bus

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

const (
	RelayHeaderSubject      = "Envoy-Subject"
	RelayHeaderStreamSeq    = "Envoy-Stream-Seq"
	RelayHeaderStreamID     = "Envoy-Stream-Id"
	RelayHeaderDelivered    = "Envoy-Delivered"
	RelayHeaderStoredAt     = "Envoy-Stored-At"
	RelayHeaderGap          = "Envoy-Gap"
	RelayHeaderGapReason    = "Envoy-Gap-Reason"
	RelayHeaderGapStreamID  = "Envoy-Gap-Stream-Id"
	RelayHeaderGapStreamSeq = "Envoy-Gap-Stream-Seq"
)

type RelayGapReason uint8

const (
	RelayGapRetention RelayGapReason = iota
	RelayGapRepositoryWithheld
	RelayGapReasonCount
)

var relayGapReasonNames = [RelayGapReasonCount]string{RelayGapRepositoryWithheld: "repository_withheld"}

func (r RelayGapReason) Name() string { return relayGapReasonNames[r] }

func RelayFrameHeader(subject string, seq uint64, streamID string, delivered uint64, storedAt time.Time, gap bool, gapReason RelayGapReason) nats.Header {
	header := nats.Header{}
	header.Set(RelayHeaderSubject, subject)
	header.Set(RelayHeaderStreamSeq, strconv.FormatUint(seq, 10))
	header.Set(RelayHeaderStreamID, streamID)
	header.Set(RelayHeaderDelivered, strconv.FormatUint(delivered, 10))
	header.Set(RelayHeaderStoredAt, storedAt.UTC().Format(time.RFC3339Nano))
	if gap {
		header.Set(RelayHeaderGap, "true")
		if name := gapReason.Name(); name != "" {
			header.Set(RelayHeaderGapReason, name)
		}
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
	return MessageBytes(&nats.Msg{Header: RelayFrameHeader("", math.MaxUint64, strings.Repeat("f", StreamIDBytes), math.MaxUint64, latest, true, longest)})
}

const StreamIDBytes = 32

func RelayFrameHeaderBytes(subject string) int {
	return relayFrameHeaderBase + len(subject)
}
