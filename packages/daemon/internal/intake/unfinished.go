package intake

import (
	"context"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// unfinished is one durable consumer's record of the messages it was delivered and has not
// finished, and of the facts it applied, which the minute line reads (PrefixLag, TakeApplied).
// A message is recorded at its first delivery with that moment on the daemon's clock, and keeps
// it across a nak, so its age goes on through its attempts. It is forgotten when it finishes: it
// is applied, answered as already applied, acknowledged with no fact, or given up, the
// acknowledgement or termination of consumeConsumer. A message the consumer moved past without
// this process finishing it (a give-up by the failure sweep, a consumer made again past it) is
// forgotten once the ack floor passes it (PrefixLag).
type unfinished struct {
	mu        sync.Mutex
	stream    time.Time
	delivered map[uint64]time.Time
	applied   int
}

// openStream drops sequence numbers from the previous stream, not committed fact counts.
func (u *unfinished) openStream(stream time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.stream.Equal(stream) {
		u.stream = stream
		u.delivered = nil
	}
}

func (u *unfinished) streamCreated() time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.stream
}

// deliver records the delivery of the message at stream sequence seq at at, keeping the moment of
// its first delivery.
func (u *unfinished) deliver(stream time.Time, seq uint64, at time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.stream.Equal(stream) {
		return
	}
	if u.delivered == nil {
		u.delivered = make(map[uint64]time.Time)
	}
	if _, kept := u.delivered[seq]; !kept {
		u.delivered[seq] = at
	}
}

// finish forgets the message at stream sequence seq.
func (u *unfinished) finish(stream time.Time, seq uint64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.stream.Equal(stream) {
		delete(u.delivered, seq)
	}
}

// apply counts one message whose fact transaction committed with a new processed_events mark that
// it kept.
func (u *unfinished) apply() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.applied++
}

// takeApplied is the count of applied messages since the last take, which starts again at 0.
func (u *unfinished) takeApplied() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	applied := u.applied
	u.applied = 0
	return applied
}

// oldest forgets every message at or below floor, a sequence the consumer's ack floor has passed,
// and answers the age at now of the oldest message left, 0 where none is left.
func (u *unfinished) oldest(stream time.Time, floor uint64, now time.Time) time.Duration {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.stream.Equal(stream) {
		floor = 0
	}
	var age time.Duration
	for seq, at := range u.delivered {
		if seq <= floor {
			delete(u.delivered, seq)
			continue
		}
		age = max(age, now.Sub(at))
	}
	return age
}

// PrefixLag is, for each durable consumer by its name, the age at now in seconds of the oldest
// message delivered to it that has not finished and that lies after its ack floor, read fresh from
// JetStream (CONSUMER.INFO through a handle of its own, as Lag reads); 0 where none is. A message
// a nak sent back keeps the moment of its first delivery. A consumer whose info cannot be read
// answers from what this process recorded, with nothing forgotten.
func (c *Consumers) PrefixLag(ctx context.Context, now time.Time) map[string]float64 {
	lags := make(map[string]float64, 3)
	for _, d := range c.durables {
		c.mu.Lock()
		stream := d.progress.unfinished.streamCreated()
		opened := d.consumer.CachedInfo()
		c.mu.Unlock()
		var floor uint64
		read, cancel := context.WithTimeout(ctx, consumerLagBound)
		if info, err := c.prefixConsumerInfo(read, d.name, opened.Name); err == nil && info.Created.Equal(opened.Created) {
			floor = info.AckFloor.Stream
		}
		cancel()
		lags[d.name] = d.progress.unfinished.oldest(stream, floor, now).Seconds()
	}
	return lags
}

func (c *Consumers) prefixConsumerInfo(ctx context.Context, logical, physical string) (*jetstream.ConsumerInfo, error) {
	if names, fresh := c.names.(*durableNames); fresh {
		// A gauge reads the open physical consumer; it does not need to settle a selection.
		return (durableServer{d: names}).Info(ctx, physical)
	}
	return c.consumerInfo(ctx, logical)
}

// TakeApplied is, for each durable consumer by its name, the number of its messages whose fact
// transaction committed with a new processed_events mark it kept since the last take, which
// starts each count again at 0. A message answered as already applied, acknowledged with no fact,
// filtered, dropped as not stored or given up counts nothing, and neither does a fact whose
// transaction rolled back or whose mark its own transaction removed (an Unspent fact).
func (c *Consumers) TakeApplied() map[string]int {
	applied := make(map[string]int, 3)
	for _, d := range c.durables {
		applied[d.name] = d.progress.unfinished.takeApplied()
	}
	return applied
}
