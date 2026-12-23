package bus

import (
	"bytes"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	LaneRefusedHeaderBlock = "lane_header_block"
	LaneRefusedDirectGet   = "lane_direct_get"
	LaneRefusedMessageID   = "lane_message_id"
)

var directGetHeaders = [...]string{nats.JSStream, nats.JSSubject, nats.JSSequence, nats.JSTimeStamp}

func OnEnvoyLane(subject string) bool {
	return underLane(subject, native.BrokerWakePrefix) || underLane(subject, native.NoticePrefix)
}

func underLane(subject, prefix string) bool {
	return len(subject) > len(prefix) && strings.HasPrefix(subject, prefix)
}

func LaneMessageRefusal(stored StoredMessage) string {
	if !OnEnvoyLane(stored.Subject) {
		return ""
	}
	if len(stored.HeaderBlock) == 0 {
		return LaneRefusedMessageID
	}
	var msgID []byte
	directGet, msgIDSeen := false, false
	rest := stored.HeaderBlock
	// JetStream recognizes header keys only after CRLF and skips spaces, not tabs, before values.
	for status := true; ; status = false {
		end := bytes.IndexByte(rest, '\n')
		if end < 0 {
			return LaneRefusedMessageID
		}
		if end == 0 || rest[end-1] != '\r' || bytes.IndexByte(rest[:end-1], '\r') >= 0 {
			return LaneRefusedHeaderBlock
		}
		line := rest[:end-1]
		rest = rest[end+1:]
		if status {
			if !bytes.Equal(line, []byte("NATS/1.0")) {
				return LaneRefusedMessageID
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
			return LaneRefusedMessageID
		}
		if bytes.Equal(name, []byte(nats.MsgIdHdr)) {
			if msgIDSeen {
				return LaneRefusedHeaderBlock
			}
			msgIDSeen = true
			msgID = bytes.TrimLeft(value, " ")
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
	if !native.LaneMessageIDAllowed(stored.Subject, string(msgID)) {
		return LaneRefusedMessageID
	}
	return ""
}
