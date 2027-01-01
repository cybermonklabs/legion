package bus

import (
	"context"
	"errors"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/synadia-io/orbit.go/jetstreamext"
)

const batchReplyTailBytes = len(".65535.fail.18446744073709551615.4.$FI")

const batchReply = inboxReply + replyShape(batchReplyTailBytes)

// orbitUnsent reports whether an error of orbit.go v0.4.0's fast publisher left the message it
// answers unsent: the batch closed, the subscription before the commit's publish refused, or
// nats.go refused the message's publish, which v0.4.0 wraps as a message's or the commit's failed
// publish. It compares with == on purpose: v0.4.0 returns nats.go's ErrConnectionClosed and
// ErrConnectionDraining bare only from that subscription and wraps every error after the publish,
// so only a bare one says the commit never went. A failed write of the message (writeFailed) comes
// after nats.go took the message, so it leaves the message handed off.
func orbitUnsent(err error) bool {
	if errors.Is(err, jetstreamext.ErrBatchClosed) || err == nats.ErrConnectionClosed || err == nats.ErrConnectionDraining {
		return true
	}
	if writeFailed(err) {
		return false
	}
	text := err.Error()
	return strings.Contains(text, "publish failed:") || strings.Contains(text, "commit failed:")
}

func orbitAnswerTimedOut(err error) bool {
	return err != nil && strings.Contains(err.Error(), "ack timeout")
}

// endBatchLocally ends an open batch and its acknowledgement subscription with no write on an event
// subject. orbit.go v0.4.0's CommitMsg publishes its message on that message's own subject before it
// reads its context, and on a cancelled one closes the batch and unsubscribes. Its Close publishes
// an empty message on the batch's first subject, which a server before 2.14 would store. A publish
// nats.go refuses leaves the batch open.
func endBatchLocally(publisher fastPublisher) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = publisher.CommitMsg(ctx, nats.NewMsg(jsAPI("STREAM.INFO", Stream)))
}
