package bus

import (
	"errors"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/synadia-io/orbit.go/jetstreamext"
)

const batchReplyTailBytes = len(".65535.fail.18446744073709551615.4.$FI")

const batchReply = inboxReply + replyShape(batchReplyTailBytes)

func orbitUnsent(err error) bool {
	if errors.Is(err, jetstreamext.ErrBatchClosed) || err == nats.ErrConnectionClosed || err == nats.ErrConnectionDraining {
		return true
	}
	text := err.Error()
	return strings.Contains(text, "publish failed:") || strings.Contains(text, "commit failed:")
}

func orbitAnswerTimedOut(err error) bool {
	return err != nil && strings.Contains(err.Error(), "ack timeout")
}
