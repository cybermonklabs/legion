package bus

import (
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const inboxNUIDBytes = 22

type replyShape int

const (
	noReply    replyShape = 0
	asyncReply replyShape = replyShape(len(".ABCDEF.ABCDEF"))
	inboxReply replyShape = replyShape(len(".") + inboxNUIDBytes)
	muxReply   replyShape = inboxReply + replyShape(len(".ABCDEFGH"))
)

func (c *Client) lineFits(msg *nats.Msg, reply replyShape) error {
	return lineFits(c.inboxPrefix, msg, reply)
}

// RequestLineFits refuses a request of msg on conn whose subject makes the protocol line longer than a server
// reads: the server ends the connection of a client that sends one.
func RequestLineFits(conn *nats.Conn, msg *nats.Msg) error {
	return lineFits(conn.Opts.InboxPrefix, msg, muxReply)
}

func lineFits(inboxPrefix string, msg *nats.Msg, reply replyShape) error {
	replyBytes := 0
	if reply != noReply {
		replyBytes = inboxPrefixBytes(inboxPrefix) + int(reply)
	}
	total := MessageBytes(msg)
	return protocolLineFits(msg.Subject, replyBytes, total-len(msg.Data), total)
}

func inboxPrefixBytes(prefix string) int {
	if prefix == "" {
		return len(nats.InboxPrefix) - len(".")
	}
	return len(prefix)
}

func protocolLineFits(subject string, replyBytes, headerBytes, totalBytes int) error {
	if limit := protocolLineLimit(replyBytes, headerBytes, totalBytes); len(subject) > limit {
		return fmt.Errorf("%w: a subject of %d bytes, past %d", ErrTooLarge, len(subject), limit)
	}
	return nil
}

func protocolLineLimit(replyBytes, headerBytes, totalBytes int) int {
	rest := len(" ") + decimalDigits(totalBytes)
	if replyBytes > 0 {
		rest += replyBytes + len(" ")
	}
	if headerBytes > 0 {
		rest += decimalDigits(headerBytes) + len(" ")
	}
	return min(maxSubjectBytes, native.NatsMaxControlLineBytes-rest)
}

func decimalDigits(n int) int {
	digits := 1
	for ; n >= 10; n /= 10 {
		digits++
	}
	return digits
}
