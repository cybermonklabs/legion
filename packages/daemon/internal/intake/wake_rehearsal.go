//go:build legion_stagefault

package intake

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
)

const (
	holdWakeFault      = "hold-wake"
	termWakeFault      = "term-wake"
	maxDeliverOneFault = "max-deliver-one"
)

var wakeFaults = []string{holdWakeFault, termWakeFault, maxDeliverOneFault}

const holdHeartbeatCap = 10 * time.Second

const unlimitedDeliveries = -1

type wakeHolds struct {
	file      string
	clock     Clock
	heartbeat time.Duration
	logger    *slog.Logger
	js        jetstream.JetStream
	life      context.Context
	end       context.CancelFunc
	readers   map[string]struct{}
	rejected  *RecentKeys[faultLine]

	mu     sync.Mutex
	held   map[string]uint64
	passed map[string]uint64
	spent  map[faultLine]bool
}

type heldWake struct {
	consumer string
	seq      uint64
}

type faultLine struct {
	fault    string
	consumer string
}

func newWakeHolds(spec ConsumerSpec, js jetstream.JetStream) *wakeHolds {
	if spec.OwnerFaultsFile == "" {
		return nil
	}
	readers := make(map[string]struct{}, len(spec.wakeReaders))
	for _, name := range spec.wakeReaders {
		readers[name] = struct{}{}
	}
	life, end := context.WithCancel(context.Background())
	return &wakeHolds{
		file: spec.OwnerFaultsFile, clock: spec.Clock, heartbeat: max(min(holdHeartbeatCap, spec.AckWait/3), time.Nanosecond),
		logger: spec.Logger, js: js, life: life, end: end, held: map[string]uint64{}, passed: map[string]uint64{}, spent: map[faultLine]bool{},
		readers:  readers,
		rejected: NewRecentKeys[faultLine](256),
	}
}

func (h *wakeHolds) close() {
	if h != nil {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.end()
	}
}

func (h *wakeHolds) acknowledge(message jetstream.Msg, metadata *jetstream.MsgMetadata, ack, term func() bool, settle func()) bool {
	if h == nil {
		return ack()
	}
	wake := heldWake{metadata.Consumer, metadata.Sequence.Stream}
	var lines map[faultLine]bool
	if h.life.Err() == nil {
		lines = h.lines(message)
	}
	fault, taken := h.take(wake, lines)
	switch fault {
	case holdWakeFault:
		if taken {
			go h.keep(message, metadata, wake, ack)
			logMessage(h.logger, slog.LevelWarn, "intake: a hold-wake line of OWNER_FAULTS_FILE holds a message unacknowledged until the line goes", message,
				"consumer", metadata.Consumer, "file", h.file, "heartbeat", h.heartbeat)
		}
		return false
	case termWakeFault:
		return h.terminate(message, metadata, wake, term)
	case maxDeliverOneFault:
		return h.failOnce(message, metadata, wake, ack, settle)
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

func (h *wakeHolds) take(wake heldWake, lines map[faultLine]bool) (fault string, taken bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	seq, holding := h.held[wake.consumer]
	if holding && seq == wake.seq {
		return holdWakeFault, false
	}
	if wake.seq > h.passed[wake.consumer] && h.life.Err() == nil {
		for _, fault := range wakeFaults {
			line := faultLine{fault, wake.consumer}
			switch {
			case !lines[line]:
			case fault == holdWakeFault:
				if !holding {
					h.held[wake.consumer] = wake.seq
					return fault, true
				}
			case !h.spent[line]:
				h.spent[line] = true
				return fault, true
			}
		}
	}
	h.passed[wake.consumer] = max(h.passed[wake.consumer], wake.seq)
	return "", false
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
		if h.life.Err() != nil || h.lines(message)[faultLine{holdWakeFault, metadata.Consumer}] {
			continue
		}
		if ack() {
			h.release(wake)
			logMessage(h.logger, slog.LevelInfo, "intake: the hold-wake line left OWNER_FAULTS_FILE, and the held message is acknowledged", message, "consumer", metadata.Consumer)
			return
		}
	}
}

func (h *wakeHolds) terminate(message jetstream.Msg, metadata *jetstream.MsgMetadata, wake heldWake, term func() bool) bool {
	logMessage(h.logger, slog.LevelWarn, "intake: a term-wake line of OWNER_FAULTS_FILE gives a message up and terminates it", message,
		"consumer", wake.consumer, "file", h.file)
	line := faultLine{termWakeFault, wake.consumer}
	if !term() {
		h.unspend(line)
		return false
	}
	h.spend(message, metadata.Stream, wake, line)
	return true
}

func (h *wakeHolds) failOnce(message jetstream.Msg, metadata *jetstream.MsgMetadata, wake heldWake, ack func() bool, settle func()) bool {
	line := faultLine{maxDeliverOneFault, wake.consumer}
	if err := h.limitDeliveries(metadata.Stream, wake.consumer, 1); err != nil {
		logMessage(h.logger, slog.LevelError, "intake: a max-deliver-one line of OWNER_FAULTS_FILE could not set its reader's delivery limit, so the message is acknowledged", message,
			"consumer", wake.consumer, "file", h.file, "error", err)
		h.unspend(line)
		h.mu.Lock()
		h.passed[wake.consumer] = max(h.passed[wake.consumer], wake.seq)
		h.mu.Unlock()
		return ack()
	}
	logMessage(h.logger, slog.LevelWarn, "intake: a max-deliver-one line of OWNER_FAULTS_FILE set its reader's delivery limit to 1 and fails a message once", message,
		"consumer", wake.consumer, "file", h.file)
	if err := message.Nak(); err != nil {
		logMessage(h.logger, slog.LevelError, "intake: the failure of a max-deliver-one message was not sent, so JetStream ends the message when its acknowledgement window passes", message,
			"consumer", wake.consumer, "error", err)
	} else {
		eventline.NewDurableAck(metadata.Consumer, message.Subject(), metadata, eventline.AckNak).Write()
	}
	settle()
	h.spend(message, metadata.Stream, wake, line)
	return true
}

func (h *wakeHolds) limitDeliveries(stream, consumer string, limit int) error {
	write, cancel := h.clock.WithTimeout(h.life, jetStreamTry)
	defer cancel()
	stored, err := h.js.Consumer(write, stream, consumer)
	eventline.APIError("wakeHolds.limitDeliveries", "CONSUMER.INFO", err)
	if err != nil {
		return err
	}
	config := stored.CachedInfo().Config
	config.MaxDeliver = limit
	_, err = h.js.UpdateConsumer(write, stream, config)
	eventline.APIError("wakeHolds.limitDeliveries", "CONSUMER.CREATE", err)
	return err
}

func (h *wakeHolds) unspend(line faultLine) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.spent, line)
}

func (h *wakeHolds) spend(message jetstream.Msg, stream string, wake heldWake, line faultLine) {
	h.mu.Lock()
	h.passed[wake.consumer] = max(h.passed[wake.consumer], wake.seq)
	h.mu.Unlock()
	go h.await(message, stream, line)
}

func (h *wakeHolds) await(message jetstream.Msg, stream string, line faultLine) {
	logged := false
	for h.life.Err() == nil {
		wait, cancel := h.clock.WithTimeout(h.life, h.heartbeat)
		<-wait.Done()
		cancel()
		if h.life.Err() != nil || h.lines(message)[line] {
			continue
		}
		if line.fault == maxDeliverOneFault {
			if err := h.limitDeliveries(stream, line.consumer, unlimitedDeliveries); err != nil {
				if !logged {
					logged = true
					logMessage(h.logger, slog.LevelError, "intake: the max-deliver-one line left OWNER_FAULTS_FILE, and its reader's delivery limit could not be lifted; the daemon tries again at each interval", message,
						"consumer", line.consumer, "error", err)
				}
				continue
			}
		}
		h.unspend(line)
		logMessage(h.logger, slog.LevelInfo, "intake: a fault line left OWNER_FAULTS_FILE, and it takes a wake again when it comes back", message,
			"fault", line.fault, "consumer", line.consumer)
		return
	}
}
