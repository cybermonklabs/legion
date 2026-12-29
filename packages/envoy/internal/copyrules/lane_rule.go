package copyrules

import (
	"bytes"
	"strings"

	"github.com/sjawhar/envoy/listenerwire/native"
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

// The names of the headers the lane rule reads, as NATS writes them: the message id a writer stores
// under, and the four a direct get's answer adds.
const (
	HeaderMsgID     = "Nats-Msg-Id"
	HeaderStream    = "Nats-Stream"
	HeaderSubject   = "Nats-Subject"
	HeaderSequence  = "Nats-Sequence"
	HeaderTimeStamp = "Nats-Time-Stamp"
)

// LaneRefusals is every reason LaneMessageRefusal gives.
func LaneRefusals() []string {
	return []string{LaneRefusedHeaderBlock, LaneRefusedDirectGet, LaneRefusedMessageID}
}

var directGetHeaders = [...]string{HeaderStream, HeaderSubject, HeaderSequence, HeaderTimeStamp}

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
	msgIDName := []byte(HeaderMsgID)
	if bytes.Count(headerBlock, msgIDName) > 1 {
		return LaneRefusedHeaderBlock
	}
	var msgID []byte
	directGet := false
	rest := headerBlock
	for status := true; ; status = false {
		end := bytes.IndexByte(rest, '\n')
		if end <= 0 || rest[end-1] != '\r' || bytes.IndexByte(rest[:end-1], '\r') >= 0 {
			return LaneRefusedHeaderBlock
		}
		line := rest[:end-1]
		rest = rest[end+1:]
		if status {
			if !bytes.Equal(line, []byte("NATS/1.0")) {
				return LaneRefusedHeaderBlock
			}
			continue
		}
		if len(line) == 0 {
			if len(rest) != 0 {
				return LaneRefusedHeaderBlock
			}
			break
		}
		name, value, ok := bytes.Cut(line, []byte(":"))
		if !ok {
			return LaneRefusedHeaderBlock
		}
		if bytes.Equal(name, msgIDName) {
			msgID = bytes.TrimLeft(value, " ")
		} else if bytes.Contains(line, msgIDName) {
			return LaneRefusedHeaderBlock
		}
		for _, header := range directGetHeaders {
			if bytes.Equal(name, []byte(header)) {
				directGet = true
			}
		}
	}
	if directGet {
		return LaneRefusedDirectGet
	}
	if !native.LaneMessageIDAllowed(subject, string(msgID)) {
		return LaneRefusedMessageID
	}
	return ""
}
