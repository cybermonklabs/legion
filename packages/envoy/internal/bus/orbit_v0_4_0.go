package bus

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/synadia-io/orbit.go/jetstreamext"
)

const batchReplyTailBytes = len(".65535.fail.18446744073709551615.4.$FI")

const batchReply = inboxReply + replyShape(batchReplyTailBytes)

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

func endBatchLocally(publisher fastPublisher) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = publisher.CommitMsg(ctx, nats.NewMsg(jsAPI("STREAM.INFO", Stream)))
}

type writeReporter struct {
	jetstream.JetStream
	made  atomic.Bool
	once  sync.Once
	asked chan struct{}
}

func (j *writeReporter) Conn() *nats.Conn {
	if j.made.Load() {
		j.once.Do(func() { close(j.asked) })
	}
	return j.JetStream.Conn()
}

func (j *writeReporter) awaitFirstWrite(publisher fastPublisher, answered <-chan firstAnswer) (got firstAnswer, done bool) {
	select {
	case got = <-answered:
		return got, true
	case <-j.asked:
	}
	if publisher.IsClosed() {
		return <-answered, true
	}
	return firstAnswer{}, false
}

func (w *window) orbitAckTimeout() time.Duration {
	if w.client.customAcknowledgementClock() {
		return time.Hour
	}
	return publishAcknowledgementTimeout + time.Second
}
