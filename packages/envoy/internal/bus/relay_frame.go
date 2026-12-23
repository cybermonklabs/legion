package bus

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

// A stored message reaches a session in consumer mode as a relay frame: cmd/listener's relay
// (sessionRelays.publishFrame) publishes the stored bytes, unchanged, on the session's relay
// subject (DeliverSubject) under headers of its own (RelayFrameHeader), and with none of the
// stored message's own headers, its Nats-Msg-Id among them. NATS takes the frame only whole, its
// data and those headers within the server's max payload, so an envelope the stream holds with
// less room than the relay's headers take reaches no session whole: the relay sends the session
// a notice in its place. These are the names of the relay's headers.
const (
	// RelayHeaderSubject is the subject the stream stored the message on, or the session's agent
	// subject (contracts.LegacyAgentSubject) for a copy on one of the session's own per-session
	// forms (contracts.PerSessionFormOf), the one subject every deployed client takes as its own.
	RelayHeaderSubject = "Envoy-Subject"
	// RelayHeaderStreamSeq is the message's stream sequence, in decimal.
	RelayHeaderStreamSeq = "Envoy-Stream-Seq"
	// RelayHeaderStreamID is the stream's identity (StreamIDMetadataKey).
	RelayHeaderStreamID = "Envoy-Stream-Id"
	// RelayHeaderDelivered is how many times the consumer has delivered the message, 1 the first.
	RelayHeaderDelivered = "Envoy-Delivered"
	// RelayHeaderStoredAt is when the stream stored the message, RFC 3339 with nanoseconds, UTC.
	RelayHeaderStoredAt = "Envoy-Stored-At"
	// RelayHeaderGap is "true" on the first frame after a restart of the consumer that started below
	// the stream's first sequence: messages the session had not taken are gone. An edge listener
	// sets it too on the first frame after GitHub events it withheld while it could read no fresh
	// repository answer for the session's projects, and names that gap in RelayHeaderGapReason.
	RelayHeaderGap = "Envoy-Gap"
	// RelayHeaderGapReason names a gap that is not the stream's own loss, beside RelayHeaderGap:
	// the name of RelayGapRepositoryWithheld for the edge's withheld GitHub events (cmd/listener's
	// sessionRelays.edgeWithholds). A gap mark with no reason is the stream's retention gap.
	RelayHeaderGapReason = "Envoy-Gap-Reason"
)

// RelayGapReason is the reason a frame's gap mark (RelayHeaderGap) names: the stream's retention
// gap, which writes no reason, or a reason RelayHeaderGapReason carries by its name (Name). The
// relay names a gap by no other value: cmd/listener's relayNATS and publishFrame and
// RelayFrameHeader all take this type, and RelayFrameHeader writes the name of the reason it is
// given, so every reason the relay can write is one below RelayGapReasonCount, and the room the
// listener's checks reserve for a frame's headers (relayFrameHeaderBase) counts the longest name
// among them.
type RelayGapReason uint8

const (
	// RelayGapRetention is the stream's retention gap: messages the session had not taken are gone.
	RelayGapRetention RelayGapReason = iota
	// RelayGapRepositoryWithheld is a gap of GitHub events the edge withheld because no fresh
	// repository answer could say they were the session's.
	RelayGapRepositoryWithheld
	// RelayGapReasonCount is how many reasons there are: every one is below it.
	RelayGapReasonCount
)

// relayGapReasonNames is what RelayHeaderGapReason carries for each reason, "" for the retention
// gap, which writes none.
var relayGapReasonNames = [RelayGapReasonCount]string{RelayGapRepositoryWithheld: "repository_withheld"}

// Name is what RelayHeaderGapReason carries for the reason, "" for the retention gap, which writes
// none.
func (r RelayGapReason) Name() string { return relayGapReasonNames[r] }

// RelayFrameHeader is the header of the frame, naming subject (RelayHeaderSubject), of a message at
// stream sequence seq of the stream streamID, delivered for the delivered-th time and stored at
// storedAt, gap marking it the first after a gap that gapReason names when it is not the stream's
// retention gap. It is the one writer of a relay frame's headers: cmd/listener's relay frames every
// message under it (sessionRelays.publishFrame), and the room the listener's checks reserve for
// those headers is its largest block (relayFrameHeaderBase), so its largest is
// RelayFrameHeaderBytes(subject). Each call returns a header of its own, which the caller holds.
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

// relayFrameHeaderBase is the most bytes the relay's headers take beside the subject they name:
// the block RelayFrameHeader writes, as nats.go counts it (MessageBytes), for no subject and the
// largest of every other value (largestRelayFrameHeader). Each header line is its name, ": ", its
// value and CRLF, so a subject adds its own length to the block and nothing else, which
// RelayFrameHeaderBytes adds. It is counted once, when the package starts, from the writer that
// frames every message, so no send counts it again and no hand count of the protocol can fall
// behind what the relay writes. cmd/listener's TestTheRelayFrameHeaderBoundIsTheRelaysLargestHeader
// holds it to the protocol's bytes counted by hand, and each value it writes at its largest to the
// bytes that value takes, so a header the relay adds, drops or lengthens fails that test until its
// count is changed too, and so does a largest value here that is not the relay's largest.
var relayFrameHeaderBase = largestRelayFrameHeader()

// largestRelayFrameHeader is the bytes of RelayFrameHeader's largest block for no subject: the
// highest stream sequence and delivery count a uint64 holds, a stream identity of StreamIDBytes,
// a stored time in RFC 3339 with nanoseconds in UTC at its widest for a four-digit year (30 bytes,
// no zero trimmed), and a gap marked with the longest name of every reason below
// RelayGapReasonCount.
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

// StreamIDBytes is the length of every stream identity this package writes (StreamIDMetadataKey):
// 16 bytes in hex, from id.New for a stream it creates and deployedStreamID for one it finds
// without an identity. A relay frame carries it in its Envoy-Stream-Id header, and
// RelayFrameHeaderBytes reserves this much for it. A start keeps an identity the stream already
// holds whatever its length (identifiedMetadata), so a stream given a longer one by hand makes
// frames whose headers pass the reserve by the difference, and the relay sends the notice of a
// message that leaves less room than that (cmd/listener's publishTooLargeNotice).
const StreamIDBytes = 32

// RelayFrameHeaderBytes is the most bytes the headers of the relay frame of a message stored on
// subject take (relayFrameHeaderBase): the room against the server's max payload that the
// listener's own checks of a message leave beside its envelope, so a message they accept reaches a
// session whole. Those checks are TooLargeToPublish, the publish of an envelope on its own topic
// (publishJetStream, by ownTopicTooLarge), and a role send's forward to a live holder
// (RelayFrameTooLarge). Every other stored write is held to the
// stream's bound alone: a publish window's sends (Dispatch's outbox), PublishStoredAck and
// PublishStoredAs (a role's kept copy, a delivery exception), the raw stored writes, and the
// forwards no sender waits on - the kept lane's walk, which hands on a copy the stream already
// holds, and the role lane's delivery of a role message it took from its core-NATS subscription,
// whose publisher waits for no answer (cmd/listener's startRoleLane). A message they store with
// less room than this reaches a session as the relay's notice in its place.
func RelayFrameHeaderBytes(subject string) int {
	return relayFrameHeaderBase + len(subject)
}
