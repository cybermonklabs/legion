// The relay log records (docs/architecture.md, "Relay log records"): under ENVOY_RELAY_LOG=1, one
// INFO line at each point of a relay's life and at each bind of the machine's binding, which a
// reader outside the process, such as a load harness, joins by its ids. The normal and the
// observation build write them with this one writer. With the setting off the writer is nil,
// writes nothing, and keeps no registration start-cause tracking; delivery and move state remain.

package main

import (
	"log/slog"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

// relayLogRecord is the message of every relay log record; its event field says which.
const relayLogRecord = "session relay record"

// The events of the relay log records.
const (
	relayEventBind              = "bind"
	relayEventStart             = "relay_start"
	relayEventRunReplaced       = "run_replaced"
	relayEventConsumerRecreated = "consumer_recreated"
	relayEventForget            = "forget"
	relayEventEnd               = "relay_end"
)

// relayStartCause is what made a new relay: a gain of the binding, a registration, or a change of
// the session cache outside a gain. Where notices combine, a gain comes before a registration and
// a registration before a cache change (startCauseOf).
type relayStartCause string

const (
	relayStartBinding      relayStartCause = "binding"
	relayStartRegistration relayStartCause = "registration"
	relayStartCache        relayStartCause = "cache"
)

// startCauseOf is the cause of a relay a loop pass starts for a session's notice: binding where
// the pass applies a gain of the binding (sessionRelays.gaining), registration where the notice
// carries a registration or an edge role claim, or a registration of the session through this
// listener was under way since the loop last took its notices (relayRegistrations), and cache
// otherwise.
func startCauseOf(gaining bool, event relayEvent, registering bool) relayStartCause {
	switch {
	case gaining:
		return relayStartBinding
	case event&relayResume != 0 || registering:
		return relayStartRegistration
	}
	return relayStartCache
}

// relayRegistrations is, by session, the registrations through this listener under way: from the
// handler's start (registrationMove) until it answers. A registration's entry write can start the
// session's relay through the cache's watch before the registration tells the relay
// (sessionRelays.onChange), so a relay the loop starts for a session that a registration was under
// way for, since the loop last took its notices, is one the registration made. A nil
// relayRegistrations keeps none: relay logging is disabled or the delivery has no relay.
type relayRegistrations struct {
	mu sync.Mutex
	// open counts each session's registrations under way, and since holds each session one was
	// under way for since the last take.
	open  map[string]int
	since map[string]struct{}
}

// setLog installs the writer before registrations or ownership start. Start-cause tracking is
// needed only for its records; machine-move marks remain enabled independently.
func (m *sessionRelays) setLog(log *relayLog) {
	m.eventsMu.Lock()
	defer m.eventsMu.Unlock()
	m.log = log
	m.registrations = nil
	if log != nil {
		m.registrations = &relayRegistrations{}
	}
	m.delivery.registrationsUnderWay = m.registrations
}

// begin is a registration of sessionID under way.
func (r *relayRegistrations) begin(sessionID string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.open == nil {
		r.open = map[string]int{}
	}
	if r.since == nil {
		r.since = map[string]struct{}{}
	}
	r.open[sessionID]++
	r.since[sessionID] = struct{}{}
}

// end is a registration of sessionID that begin began, answered.
func (r *relayRegistrations) end(sessionID string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.open[sessionID]--; r.open[sessionID] <= 0 {
		delete(r.open, sessionID)
	}
}

// take is every session a registration was under way for since the last take, and starts the
// next window with those still under way. The loop takes it after its notices, so a notice the
// entry write of a registration made is in a pass whose take holds that registration.
func (r *relayRegistrations) take() map[string]struct{} {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.since) == 0 {
		return nil
	}
	seen := r.since
	r.since = nil
	if len(r.open) > 0 {
		r.since = make(map[string]struct{}, len(r.open))
		for sessionID := range r.open {
			r.since[sessionID] = struct{}{}
		}
	}
	return seen
}

// runReplacedCause is why a new run took a relay over from its run: a registration of a new
// delivery epoch heard after the run last restarted, a registration that resumes a run that ended
// on its own, or one heard while the run was returning on its own (sessionRelays.apply).
type runReplacedCause string

const (
	runReplacedNewEpoch        runReplacedCause = "new_epoch"
	runReplacedResumedAfterEnd runReplacedCause = "resumed_after_end"
	runReplacedReturning       runReplacedCause = "returning"
)

// relayForgetCause is why a run forgot its frames (sessionRelays.forget): a pause, the end of a
// pull that itself ended, a hand-over of a run that lost its session, or another return of the
// run's own pull.
type relayForgetCause string

const (
	relayForgetPause    relayForgetCause = "pause"
	relayForgetPullEnd  relayForgetCause = "pull_end"
	relayForgetHandOver relayForgetCause = "hand_over"
	relayForgetOther    relayForgetCause = "other"
)

// relayCauseOther is the cause a record names for a cause outside its event's fixed list
// (listedCause), as a fixed-label series counts a label outside its list.
const relayCauseOther = "other"

// The fixed lists each record's cause takes its value from (listedCause).
var (
	relayStartCauses  = []string{string(relayStartBinding), string(relayStartRegistration), string(relayStartCache)}
	runReplacedCauses = []string{string(runReplacedNewEpoch), string(runReplacedResumedAfterEnd), string(runReplacedReturning)}
	relayForgetCauses = []string{string(relayForgetPause), string(relayForgetPullEnd), string(relayForgetHandOver), string(relayForgetOther)}
)

// listedCause is cause where listed holds it, and relayCauseOther otherwise, so a record names
// only causes the docs list.
func listedCause(cause string, listed []string) string {
	if slices.Contains(listed, cause) {
		return cause
	}
	return relayCauseOther
}

// relayEndCause is the cause a relay_end record names for reason, the cancel cause that ended
// the relay (relayEndedBy), and other for any reason that ends no relay.
func relayEndCause(reason relayCancelReason) string {
	switch reason {
	case relayCancelNotOurs:
		return "not_ours"
	case relayCancelSessionGone:
		return "session_gone"
	case relayCancelBindingLost:
		return "binding_lost"
	case relayCancelListenerStopping:
		return "listener_stopping"
	}
	return relayCauseOther
}

// relayLog writes the relay log records. The logger stamps each with the process's machine id
// (logging.New), so a record carries one machine_id; the writer adds the process id, the lifetime
// of the process's one identity (metrics.ProcessIdentity), made at the process's start, so two
// processes of one machine write two. A nil relayLog, the setting off, writes nothing.
type relayLog struct {
	logger    *logging.Logger
	processID string
}

// newRelayLog is the writer of the relay log records on logger when enabled, ENVOY_RELAY_LOG=1,
// naming process's lifetime as its process id, and nil otherwise. It issues no record sequence
// number.
func newRelayLog(enabled bool, logger *logging.Logger, process *metrics.ProcessIdentity) *relayLog {
	if !enabled {
		return nil
	}
	return &relayLog{logger: logger, processID: process.Snapshot().Lifetime()}
}

// write writes one record of event with attrs after its event and process id.
func (l *relayLog) write(event string, attrs ...slog.Attr) {
	l.logger.Info(relayLogRecord, append([]slog.Attr{slog.String("event", event), slog.String("process_id", l.processID)}, attrs...)...)
}

// relayIDs is the ids every record of a relay carries after the process id: its session, its
// relay and the run the record is about.
func relayIDs(sessionID, relayID, runID string) []slog.Attr {
	return []slog.Attr{slog.String("session_id", sessionID), slog.String("relay_id", relayID), slog.String("run_id", runID)}
}

// bind writes the record of the successful bind e: its id, its branch, the holder evidence of the
// read that judged it where the durable's info answered, the deliver subject this process bound
// on, and the process's start and the read's time, both on the server's clock, with the read's
// source. It names no holder process: the answer names none.
func (l *relayLog) bind(e *bindEvidence) {
	if l == nil || e == nil {
		return
	}
	attrs := []slog.Attr{
		slog.String("bind_id", e.bindID),
		slog.String("branch", e.branch()),
	}
	if read := e.read; read != nil && read.found {
		attrs = append(attrs,
			slog.Bool("holder_push_bound", read.pushBound),
			slog.String("holder_deliver_subject", read.deliverSubject),
			slog.Time("holder_created", read.created))
	}
	attrs = append(attrs,
		slog.String("deliver_subject", e.deliverSubject),
		slog.Time("process_start", e.processStart))
	if read := e.read; read != nil {
		attrs = append(attrs, slog.Time("read_at", read.readAt), slog.String("read_at_source", read.source))
	}
	l.write(relayEventBind, attrs...)
}

// relayStartRecord is a relay_start record as its relay's first successful consumer start
// committed it (sessionRelays.relayStarted): every value it carries is its own, so a later bind,
// the cancel of its run or a hold of its line changes none of them.
type relayStartRecord struct {
	sessionID, relayID, runID string
	cause                     relayStartCause
	lastSeq                   uint64
	// move is the start's move judgment: its kind is the move_kind every start record names, and
	// its bind the evidence of the bind whose gain made the relay, nil for a relay no gain made.
	move relayMoveJudgment
}

// relayMoveNone is the move_kind of a relay start that counted no move.
const relayMoveNone = "none"

// startMoveKind is the move_kind a relay_start record names for kind, the kind of its committed
// judgment: machine or binding for the move the start counted, and none for a start that counted
// none.
func startMoveKind(kind string) string {
	if kind == "" {
		return relayMoveNone
	}
	return kind
}

// relayStart writes r: its cause, the stream's last sequence the start read and the kind of the
// move its judgment counted, and for a start a gain made, the bind's id and the inputs and result
// of its move judgment.
func (l *relayLog) relayStart(r relayStartRecord) {
	if l == nil {
		return
	}
	attrs := append(relayIDs(r.sessionID, r.relayID, r.runID),
		slog.String("cause", listedCause(string(r.cause), relayStartCauses)),
		slog.Uint64("last_seq", r.lastSeq),
		slog.String("move_kind", startMoveKind(r.move.kind)))
	if bind := r.move.bind; bind != nil {
		attrs = append(attrs,
			slog.String("bind_id", bind.bindID),
			slog.Time("consumer_created", r.move.consumerCreated),
			slog.Uint64("consumer_delivered", r.move.consumerDelivered),
			slog.Bool("move_counted", r.move.kind != ""))
	}
	l.write(relayEventStart, attrs...)
}

// runReplaced writes the record of run runID taking the relay relayID over for cause.
func (l *relayLog) runReplaced(sessionID, relayID, runID string, cause runReplacedCause) {
	if l == nil {
		return
	}
	l.write(relayEventRunReplaced, append(relayIDs(sessionID, relayID, runID), slog.String("cause", listedCause(string(cause), runReplacedCauses)))...)
}

// consumerRecreated writes the record of a start of run runID that recreated the consumer: the
// stream's last sequence it read, and the relay's boundary after it.
func (l *relayLog) consumerRecreated(sessionID, relayID, runID string, lastSeq, boundary uint64) {
	if l == nil {
		return
	}
	l.write(relayEventConsumerRecreated, append(relayIDs(sessionID, relayID, runID),
		slog.Uint64("last_seq", lastSeq), slog.Uint64("boundary", boundary))...)
}

// forget writes the record of run runID forgetting frames for cause, with the stored sequences of
// their messages in order.
func (l *relayLog) forget(sessionID, relayID, runID string, cause relayForgetCause, frames map[string]*relayFrame) {
	if l == nil {
		return
	}
	seqs := make([]uint64, 0, len(frames))
	for _, frame := range frames {
		seqs = append(seqs, frame.streamSeq)
	}
	slices.Sort(seqs)
	l.write(relayEventForget, append(relayIDs(sessionID, relayID, runID),
		slog.String("cause", listedCause(string(cause), relayForgetCauses)), slog.Any("stream_seqs", seqs))...)
}

// relayEnd writes the record of the finisher ending the relay relayID, whose run was runID, for
// reason, and the open receipts its end counted.
func (l *relayLog) relayEnd(sessionID, relayID, runID string, reason relayCancelReason, open int) {
	if l == nil {
		return
	}
	l.write(relayEventEnd, append(relayIDs(sessionID, relayID, runID),
		slog.String("cause", relayEndCause(reason)), slog.Int("open_receipts", open))...)
}
