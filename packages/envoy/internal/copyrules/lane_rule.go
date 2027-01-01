package copyrules

import (
	"bytes"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// The reasons LaneMessageRefusal gives, the first that applies to a message being its answer.
const (
	// LaneRefusedHeaderBlock is a raw header block not in the form JetStream reads: a line that does
	// not end in CRLF or holds a bare CR, a status line other than NATS/1.0, a header line with no
	// colon, no empty line or bytes past it, or the bytes of Nats-Msg-Id anywhere but as the name of
	// one line.
	LaneRefusedHeaderBlock = "lane_header_block"
	// LaneRefusedDirectGet is a header block that holds a header of a direct get's answer.
	LaneRefusedDirectGet = "lane_direct_get"
	// LaneRefusedMessageID is a Nats-Msg-Id in no form a writer of the lane writes, or none.
	LaneRefusedMessageID = "lane_message_id"
)

// LaneRefusals is every reason LaneMessageRefusal gives.
func LaneRefusals() []string {
	return []string{LaneRefusedHeaderBlock, LaneRefusedDirectGet, LaneRefusedMessageID}
}

var directGetHeaders = [...]string{native.HeaderNatsStream, native.HeaderNatsSubject, native.HeaderNatsSequence, native.HeaderNatsTimeStamp}

// OnEnvoyLane reads a lane subject as native.LaneMessageIDAllowed reads one.
func OnEnvoyLane(subject string) bool {
	return underLane(subject, native.BrokerWakePrefix) || underLane(subject, native.NoticePrefix)
}

func underLane(subject, prefix string) bool {
	return len(subject) > len(prefix) && strings.HasPrefix(subject, prefix)
}

// LaneMessageRefusal is the lanes' readers' rule on a stored message, given as the subject it is
// stored under and its raw header block: "" where a reader applies it, and otherwise why it is
// refused. It judges by the subject a message is stored under, never by its envelope's topic: the
// stream stores on a lane, through the server's own client and with no grant able to refuse it, the
// answer of a JetStream API request whose reply subject is that lane, so a reader applies there only
// its writer's own message.
//
// It reads the block as stored, never as nats.go decodes it, and applies only a block whose one
// Nats-Msg-Id the stream reads as it does. The server stores a block with bytes past its first empty
// line, and a direct get's answer puts its own headers after those bytes, where nats.go's decoder,
// which stops at that line, never reads them. The server's search for a header's name misses a
// field behind a bare LF, and can miss one written after the name's bytes elsewhere in the block.
func LaneMessageRefusal(subject string, headerBlock []byte) string {
	if !OnEnvoyLane(subject) {
		return ""
	}
	if len(headerBlock) == 0 {
		return LaneRefusedMessageID
	}
	msgIDName := []byte(native.HeaderNatsMsgID)
	lines, whole := HeaderLines(headerBlock)
	if !whole || bytes.Count(headerBlock, msgIDName) > 1 {
		return LaneRefusedHeaderBlock
	}
	var msgID []byte
	directGet := false
	for _, line := range lines {
		if bytes.Equal(line.Name, msgIDName) {
			msgID = bytes.TrimLeft(line.Value, " ")
		} else if bytes.Contains(line.Name, msgIDName) || bytes.Contains(line.Value, msgIDName) {
			return LaneRefusedHeaderBlock
		}
		directGet = directGet || slices.Contains(directGetHeaders[:], string(line.Name))
	}
	if directGet {
		return LaneRefusedDirectGet
	}
	if !native.LaneMessageIDAllowed(subject, string(msgID)) {
		return LaneRefusedMessageID
	}
	return ""
}
