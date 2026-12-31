package bus

import (
	"fmt"
	"strings"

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

var rootReplies = strings.TrimSuffix(nats.InboxPrefix, ".")

func (c *Client) lineFits(msg *nats.Msg, reply replyShape) error {
	return lineFitsUnder(c.replyPrefix(), msg, reply)
}

func lineFitsUnder(prefix string, msg *nats.Msg, reply replyShape) error {
	total := MessageBytes(msg)
	replyBytes := 0
	if reply != noReply {
		replyBytes = len(prefix) + int(reply)
	}
	return protocolLineFits(msg.Subject, replyBytes, total-len(msg.Data), total)
}

// answeredAtRoot reports whether msg, which a stream answers, takes that answer under nats.go's own
// root: its subject leaves no room in the protocol line for the prefix of WithStoreReplies. That
// prefix names an account for what a consumer delivers. An answer to a request crosses from another
// account at any address that the client hears.
func (c *Client) answeredAtRoot(msg *nats.Msg, reply replyShape) bool {
	return c.storeReplies.prefixOf != nil && c.lineFits(msg, reply) != nil
}

func (c *Client) publishFits(msg *nats.Msg, reply replyShape) error {
	if c.answeredAtRoot(msg, reply) {
		return lineFitsUnder(rootReplies, msg, reply)
	}
	return c.lineFits(msg, reply)
}

func (c *Client) answerInbox(conn *nats.Conn, msg *nats.Msg) string {
	if c.answeredAtRoot(msg, inboxReply) {
		return nats.NewInbox()
	}
	return conn.NewInbox()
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
