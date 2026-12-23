package bus

import (
	"bytes"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// The reasons LaneMessageRefusal refuses a message stored on the broker's lane or the notice lane
// under, in the order it judges them, which the listener counts and logs its refusals by.
const (
	// LaneRefusedHeaderBlock is a raw header block with bytes past its first empty line.
	LaneRefusedHeaderBlock = "lane_header_block"
	// LaneRefusedDirectGet is a header block that holds a header of a direct get's answer.
	LaneRefusedDirectGet = "lane_direct_get"
	// LaneRefusedMessageID is a Nats-Msg-Id in no form a writer of the lane writes, or none.
	LaneRefusedMessageID = "lane_message_id"
)

// directGetHeaders are the headers nats-server adds to a direct get's answer after the stored
// message's own header block.
var directGetHeaders = [...]string{nats.JSStream, nats.JSSubject, nats.JSSequence, nats.JSTimeStamp}

// OnEnvoyLane reports whether subject lies on the broker's lane or the notice lane: under either
// lane's prefix with more after it, as native.LaneMessageIDAllowed reads a lane subject.
func OnEnvoyLane(subject string) bool {
	return underLane(subject, native.BrokerWakePrefix) || underLane(subject, native.NoticePrefix)
}

func underLane(subject, prefix string) bool {
	return len(subject) > len(prefix) && strings.HasPrefix(subject, prefix)
}

// LaneMessageRefusal is the lanes' readers' rule on stored, one message the notification stream
// holds as STREAM.MSG.GET read it: "" where a reader applies it, and otherwise why it is refused.
// It judges only a message stored under the broker's lane or the notice lane (OnEnvoyLane), by the
// subject it is stored under and never by its envelope's topic. The stream stores on a lane,
// through the server's own client and with no grant able to refuse it, the answer of a JetStream
// API request whose reply subject is that lane, so a reader applies there only its writer's own
// message: one whose raw header block ends at its first empty line (LaneRefusedHeaderBlock), holds
// none of a direct get's headers (LaneRefusedDirectGet), and carries as its Nats-Msg-Id a form of a
// writer of that lane (native.LaneMessageIDAllowed, LaneRefusedMessageID), judged in that order.
//
// The block is judged as stored (StoredMessage.HeaderBlock), never as nats.go decodes it:
// nats-server stores a block with bytes past its first empty line, and appends a direct get's
// headers after them, where nats.go's decoder, which stops at that line, never reads them. So the
// block is read line by line as that decoder reads it, a line ending at "\n" with one "\r" before
// it dropped, and refused unless its first empty line ends at its last byte. An empty block, or one
// nats.go cannot decode, carries no id.
func LaneMessageRefusal(stored StoredMessage) string {
	if !OnEnvoyLane(stored.Subject) {
		return ""
	}
	if headerBlockRunsPastItsEnd(stored.HeaderBlock) {
		return LaneRefusedHeaderBlock
	}
	if len(stored.HeaderBlock) == 0 {
		return LaneRefusedMessageID
	}
	header, err := nats.DecodeHeadersMsg(stored.HeaderBlock)
	if err != nil {
		return LaneRefusedMessageID
	}
	for _, name := range directGetHeaders {
		if _, held := header[name]; held {
			return LaneRefusedDirectGet
		}
	}
	if !native.LaneMessageIDAllowed(stored.Subject, header.Get(nats.MsgIdHdr)) {
		return LaneRefusedMessageID
	}
	return ""
}

// headerBlockRunsPastItsEnd reports whether block holds bytes past the first empty line after its
// status line, each line read as nats.go's decoder reads one (nextHeaderLine).
func headerBlockRunsPastItsEnd(block []byte) bool {
	rest := block
	for status := true; ; status = false {
		end := bytes.IndexByte(rest, '\n')
		if end < 0 {
			return false
		}
		line := rest[:end]
		if len(line) > 0 && line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}
		rest = rest[end+1:]
		if !status && len(line) == 0 {
			return len(rest) > 0
		}
	}
}
