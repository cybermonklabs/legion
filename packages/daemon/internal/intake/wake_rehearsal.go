//go:build legion_stagefault

package intake

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// A legion_stagefault build can hold a wake at its acknowledgement to age the
// oldest unacknowledged message. JetStream counts InProgress and Ack by stream
// sequence, so the original delivery can keep and settle a redelivered wake.
// A hold only takes a wake newer than all those already chosen for acknowledgement.
// That keeps a pending acknowledgement from settling the wake after the hold starts.
const holdWakeFault = "hold-wake"

const holdHeartbeatCap = 10 * time.Second

// A nil *wakeHolds acknowledges immediately.
type wakeHolds struct {
	file      string
	clock     Clock
	heartbeat time.Duration
	logger    *slog.Logger
	life      context.Context
	end       context.CancelFunc
	readers   map[string]struct{}
	rejected  *RecentKeys[string]

	mu sync.Mutex
	// held is the stream sequence that each held consumer holds, by the consumer's durable name.
	held map[string]uint64
	// passed is the newest stream sequence of each consumer that the daemon chose to acknowledge,
	// by the consumer's durable name.
	passed map[string]uint64
}

// heldWake is a message of a consumer: the consumer's durable name and the stream sequence.
type heldWake struct {
	consumer string
	seq      uint64
}

func newWakeHolds(spec ConsumerSpec) *wakeHolds {
	if spec.OwnerFaultsFile == "" {
		return nil
	}
	// The daemon's own wake readers, which normalizedSpec derives from the grant table.
	readers := make(map[string]struct{}, len(spec.wakeReaders))
	for _, name := range spec.wakeReaders {
		readers[name] = struct{}{}
	}
	life, end := context.WithCancel(context.Background())
	return &wakeHolds{
		file: spec.OwnerFaultsFile, clock: spec.Clock, heartbeat: max(min(holdHeartbeatCap, spec.AckWait/3), time.Nanosecond),
		logger: spec.Logger, life: life, end: end, held: map[string]uint64{}, passed: map[string]uint64{},
		readers:  readers,
		rejected: NewRecentKeys[string](256),
	}
}

// The server redelivers held wakes after close unless a keeper already started
// releasing one when close was called.
func (h *wakeHolds) close() {
	if h != nil {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.end()
	}
}

func (h *wakeHolds) acknowledge(message jetstream.Msg, metadata *jetstream.MsgMetadata, ack func() bool) bool {
	if h == nil {
		return ack()
	}
	wake := heldWake{metadata.Consumer, metadata.Sequence.Stream}
	named := h.life.Err() == nil && h.names(message, metadata)
	held, taken := h.take(wake, named)
	if taken {
		go h.keep(message, metadata, wake, ack)
		logMessage(h.logger, slog.LevelWarn, "intake: a hold-wake line of OWNER_FAULTS_FILE holds a message unacknowledged until the line goes", message,
			"consumer", metadata.Consumer, "file", h.file, "heartbeat", h.heartbeat)
	}
	if held {
		return false
	}
	return ack()
}

func (h *wakeHolds) holds(metadata *jetstream.MsgMetadata) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held[metadata.Consumer] == metadata.Sequence.Stream
}

func (h *wakeHolds) take(wake heldWake, named bool) (held, taken bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	seq, holding := h.held[wake.consumer]
	if holding && seq == wake.seq {
		return true, false
	}
	if !holding && named && wake.seq > h.passed[wake.consumer] && h.life.Err() == nil {
		h.held[wake.consumer] = wake.seq
		return true, true
	}
	h.passed[wake.consumer] = max(h.passed[wake.consumer], wake.seq)
	return false, false
}

func (h *wakeHolds) release(wake heldWake) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.held, wake.consumer)
	h.passed[wake.consumer] = max(h.passed[wake.consumer], wake.seq)
}

func (h *wakeHolds) keep(message jetstream.Msg, metadata *jetstream.MsgMetadata, wake heldWake, ack func() bool) {
	logged := false
	for h.life.Err() == nil {
		if err := message.InProgress(); err != nil && !logged {
			logged = true
			logMessage(h.logger, slog.LevelWarn, "intake: could not report a held message in progress", message, "consumer", metadata.Consumer, "error", err)
		}
		wait, cancel := h.clock.WithTimeout(h.life, h.heartbeat)
		<-wait.Done()
		cancel()
		if h.life.Err() != nil || h.names(message, metadata) {
			continue
		}
		if ack() {
			h.release(wake)
			logMessage(h.logger, slog.LevelInfo, "intake: the hold-wake line left OWNER_FAULTS_FILE, and the held message is acknowledged", message, "consumer", metadata.Consumer)
			return
		}
	}
}
