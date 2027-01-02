//go:build legion_stagefault

package intake

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
)

const (
	holdWakeFault      = "hold-wake"
	termWakeFault      = "term-wake"
	maxDeliverOneFault = "max-deliver-one"
	holdAllWakesFault  = "hold-all-wakes"
	answerWakeFault    = "answer-wake"
)

var wakeFaults = []string{holdWakeFault, termWakeFault, maxDeliverOneFault}

// firstHeldWake names, in a cue line, the oldest wake of the reader that a hold-all-wakes line holds.
const firstHeldWake = "first"

// cueAnswers are the answers that a cue line `answer-wake <reader> <wake> <answer> [<time>]` can name.
var cueAnswers = []string{"+ACK", "+OK", "empty", "+NXT", "+TERM", "-NAK", "+WPI"}

// rawAnswers are the payloads that the daemon publishes itself on a wake's reply subject:
// jetstream.Msg sends no +OK, empty payload or +NXT, and after its Nak it refuses the
// acknowledgement that ends the hold.
var rawAnswers = map[string][]byte{"+OK": []byte("+OK"), "empty": {}, "+NXT": []byte("+NXT"), "-NAK": []byte("-NAK")}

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
	// kept are the wakes that hold-all-wakes lines hold; a wake is true once the daemon sent it -NAK.
	kept map[heldWake]bool
	// bound is the wake that a first cue answers, until the daemon sees the cue's line gone.
	bound map[wakeCue]uint64
}

type heldWake struct {
	consumer string
	seq      uint64
}

type faultLine struct {
	fault    string
	consumer string
}

// wakeCue is a line `answer-wake <reader> <wake> <answer> [<time>]`. Its seq is the stream sequence
// that <wake> names, or 0 where <wake> is first. Where notBefore is set (RFC 3339 <time>, in UTC),
// the cue names no wake before that time.
type wakeCue struct {
	consumer  string
	seq       uint64
	answer    string
	notBefore time.Time
}

// faultFile is one read of OWNER_FAULTS_FILE: its lines `<fault> <reader>`, and its cue lines in
// the file's order.
type faultFile struct {
	lines map[faultLine]bool
	cues  []wakeCue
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
		kept: map[heldWake]bool{}, bound: map[wakeCue]uint64{},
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
	var file faultFile
	if h.life.Err() == nil {
		file = h.read(message)
	}
	if kept, taken := h.takeAll(wake, file); kept {
		if !taken {
			return false
		}
		logMessage(h.logger, slog.LevelWarn, "intake: a hold-all-wakes line of OWNER_FAULTS_FILE holds a message until a cue line answers it or no line holds it", message,
			"consumer", metadata.Consumer, "file", h.file, "heartbeat", h.heartbeat)
		logged := new(bool)
		if h.answerKept(message, metadata, wake, file, logged, ack, term, settle) {
			return true
		}
		go h.keepAll(message, metadata, wake, logged, ack, term, settle)
		return false
	}
	fault, taken := h.take(wake, file.lines)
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
	if h.held[metadata.Consumer] == metadata.Sequence.Stream {
		return true
	}
	_, kept := h.kept[heldWake{metadata.Consumer, metadata.Sequence.Stream}]
	return kept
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

// takeAll keeps a wake that a hold-all-wakes line of its reader takes: a wake newer than every
// wake of that reader that the daemon chose to acknowledge, and not one that a hold-wake line holds.
// kept reports that a hold-all-wakes line holds the wake, and taken that it took it now.
func (h *wakeHolds) takeAll(wake heldWake, file faultFile) (kept, taken bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, kept := h.kept[wake]; kept {
		return true, false
	}
	if seq, holding := h.held[wake.consumer]; holding && seq == wake.seq {
		return false, false
	}
	if wake.seq <= h.passed[wake.consumer] || h.life.Err() != nil || !file.lines[faultLine{holdAllWakesFault, wake.consumer}] {
		return false, false
	}
	h.kept[wake] = false
	return true, true
}

func (h *wakeHolds) keepAll(message jetstream.Msg, metadata *jetstream.MsgMetadata, wake heldWake, logged *bool, ack, term func() bool, settle func()) {
	for h.life.Err() == nil {
		wait, cancel := h.clock.WithTimeout(h.life, h.heartbeat)
		<-wait.Done()
		cancel()
		if h.life.Err() != nil {
			continue
		}
		if h.answerKept(message, metadata, wake, h.read(message), logged, ack, term, settle) {
			return
		}
	}
}

// answerKept answers a kept wake at its delivery and at each heartbeat, and reports whether the
// hold ended. A cue line that names the wake gives its answer. Otherwise a hold-all-wakes line of
// its reader keeps it in progress, and with no such line the daemon acknowledges it. After -NAK the
// daemon sends the wake nothing more but the answer that ends the hold. Where an answer is not
// sent, the daemon tries again at the next heartbeat.
func (h *wakeHolds) answerKept(message jetstream.Msg, metadata *jetstream.MsgMetadata, wake heldWake, file faultFile, logged *bool, ack, term func() bool, settle func()) bool {
	h.mu.Lock()
	answer := h.cueFor(message, wake, file)
	naked := h.kept[wake]
	h.mu.Unlock()
	holding := file.lines[faultLine{holdAllWakesFault, wake.consumer}]
	switch {
	case answer == "-NAK" && naked, answer == "" && holding && naked:
		return false
	case answer == "+WPI", answer == "" && holding:
		if err := message.InProgress(); err != nil && !*logged {
			*logged = true
			logMessage(h.logger, slog.LevelWarn, "intake: could not report a held message in progress", message, "consumer", metadata.Consumer, "error", err)
		}
		return false
	case answer == "-NAK":
		h.nak(message, metadata, wake, file)
		return false
	}
	var sent bool
	switch answer {
	case "", "+ACK":
		sent = ack()
	case "+TERM":
		sent = term()
	default:
		sent = h.reply(message, metadata, answer, settle)
	}
	if !sent {
		return false
	}
	h.releaseKept(wake)
	if answer == "" {
		logMessage(h.logger, slog.LevelInfo, "intake: no line of OWNER_FAULTS_FILE holds the held message any more, and it is acknowledged", message, "consumer", metadata.Consumer)
	} else {
		logMessage(h.logger, slog.LevelWarn, "intake: a cue line of OWNER_FAULTS_FILE answers a held message, and the hold ends", message,
			"consumer", metadata.Consumer, "answer", answer, "file", h.file)
	}
	return true
}

// cueFor is the answer that a cue line names for a kept wake, or "" where none does. A cue names
// a wake by its stream sequence, or as first: the reader's oldest kept wake. A cue with a time names
// no wake before that time, so the daemon gives its answer at the first heartbeat at or after it. A
// first cue stays bound to the wake it named until the daemon sees its line gone, so it answers one
// wake each time the line comes. The caller holds h.mu.
func (h *wakeHolds) cueFor(message jetstream.Msg, wake heldWake, file faultFile) string {
	now := h.clock.Now()
	for _, cue := range file.cues {
		if now.Before(cue.notBefore) {
			continue
		}
		switch {
		case cue.consumer != wake.consumer:
		case cue.seq == wake.seq:
			return cue.answer
		case cue.seq != 0:
		default:
			seq, bound := h.bound[cue]
			if !bound && h.oldestKept(wake.consumer) == wake.seq {
				seq, bound = wake.seq, true
				h.bound[cue] = seq
				go h.awaitCue(message, cue)
			}
			if bound && seq == wake.seq {
				return cue.answer
			}
		}
	}
	return ""
}

// oldestKept is the stream sequence of the oldest kept wake of consumer, or 0. The caller holds h.mu.
func (h *wakeHolds) oldestKept(consumer string) uint64 {
	var oldest uint64
	for wake := range h.kept {
		if wake.consumer == consumer && (oldest == 0 || wake.seq < oldest) {
			oldest = wake.seq
		}
	}
	return oldest
}

func (h *wakeHolds) awaitCue(message jetstream.Msg, cue wakeCue) {
	for h.life.Err() == nil {
		wait, cancel := h.clock.WithTimeout(h.life, h.heartbeat)
		<-wait.Done()
		cancel()
		if h.life.Err() != nil || slices.Contains(h.read(message).cues, cue) {
			continue
		}
		h.mu.Lock()
		delete(h.bound, cue)
		h.mu.Unlock()
		logMessage(h.logger, slog.LevelInfo, "intake: a first cue line left OWNER_FAULTS_FILE, and it answers a wake again when it comes back", message,
			"consumer", cue.consumer, "answer", cue.answer)
		return
	}
}

// nak sends -NAK for a kept wake. Where a max-deliver-one line of its reader is in the file, it
// first sets the reader's delivery limit to 1, as that line does for the wake it fails, and the
// daemon lifts the limit when the line goes.
func (h *wakeHolds) nak(message jetstream.Msg, metadata *jetstream.MsgMetadata, wake heldWake, file faultFile) {
	limit := faultLine{maxDeliverOneFault, wake.consumer}
	if file.lines[limit] && h.claim(limit) {
		if err := h.limitDeliveries(metadata.Stream, wake.consumer, 1); err != nil {
			logMessage(h.logger, slog.LevelError, "intake: a max-deliver-one line of OWNER_FAULTS_FILE could not set its reader's delivery limit before a -NAK cue; the daemon tries again at the next heartbeat", message,
				"consumer", wake.consumer, "file", h.file, "error", err)
			h.unspend(limit)
			return
		}
		logMessage(h.logger, slog.LevelWarn, "intake: a max-deliver-one line of OWNER_FAULTS_FILE set its reader's delivery limit to 1 before a -NAK cue", message,
			"consumer", wake.consumer, "file", h.file)
		go h.await(message, metadata.Stream, limit)
	}
	if err := h.send(message, rawAnswers["-NAK"]); err != nil {
		logMessage(h.logger, slog.LevelError, "intake: the -NAK of a cue line was not sent; the daemon tries again at the next heartbeat", message,
			"consumer", wake.consumer, "error", err)
		return
	}
	eventline.NewDurableAck(metadata.Consumer, message.Subject(), metadata, eventline.AckNak).Write()
	logMessage(h.logger, slog.LevelWarn, "intake: a cue line of OWNER_FAULTS_FILE sent -NAK for a held message, and the daemon holds it with no other answer until no line holds it", message,
		"consumer", wake.consumer, "file", h.file)
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, kept := h.kept[wake]; kept {
		h.kept[wake] = true
	}
}

// reply answers a kept wake with the payload of +OK, empty or +NXT, each of which settles it.
func (h *wakeHolds) reply(message jetstream.Msg, metadata *jetstream.MsgMetadata, answer string, settle func()) bool {
	if err := h.send(message, rawAnswers[answer]); err != nil {
		logMessage(h.logger, slog.LevelError, "intake: the answer of a cue line was not sent; the daemon tries again at the next heartbeat", message,
			"consumer", metadata.Consumer, "answer", answer, "error", err)
		return false
	}
	eventline.NewDurableAck(metadata.Consumer, message.Subject(), metadata, eventline.AckAck).Write()
	settle()
	return true
}

// send publishes payload on the reply subject that JetStream gave the delivery,
// $JS.ACK.<stream>.<reader>.<delivery count>.<stream sequence>.<consumer sequence>.<time>.<pending>.
// A +NXT so sent names no reply subject, so no next message goes to it.
func (h *wakeHolds) send(message jetstream.Msg, payload []byte) error {
	return h.js.Conn().Publish(message.Reply(), payload)
}

func (h *wakeHolds) releaseKept(wake heldWake) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.kept, wake)
	h.passed[wake.consumer] = max(h.passed[wake.consumer], wake.seq)
}

// claim marks line spent, and reports whether it was not spent before.
func (h *wakeHolds) claim(line faultLine) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.spent[line] {
		return false
	}
	h.spent[line] = true
	return true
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
