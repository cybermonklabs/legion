package main

import (
	"log/slog"
	"slices"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

const relayLogRecord = "session relay record"

const (
	relayEventBind              = "bind"
	relayEventStart             = "relay_start"
	relayEventRunReplaced       = "run_replaced"
	relayEventConsumerRecreated = "consumer_recreated"
	relayEventBoundaryRaised    = "boundary_raised"
	relayEventForget            = "forget"
	relayEventEnd               = "relay_end"
)

type relayStartCause string

const (
	relayStartBinding      relayStartCause = "binding"
	relayStartRegistration relayStartCause = "registration"
	relayStartCache        relayStartCause = "cache"
)

func startCauseOf(gaining bool, event relayEvent, registering bool) relayStartCause {
	switch {
	case gaining:
		return relayStartBinding
	case event&relayResume != 0 || registering:
		return relayStartRegistration
	}
	return relayStartCache
}

type relayRegistrations struct {
	mu    sync.Mutex
	open  map[string]int
	since map[string]struct{}
}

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

type runReplacedCause string

const (
	runReplacedNewEpoch        runReplacedCause = "new_epoch"
	runReplacedResumedAfterEnd runReplacedCause = "resumed_after_end"
	runReplacedReturning       runReplacedCause = "returning"
)

type relayForgetCause string

const (
	relayForgetPause    relayForgetCause = "pause"
	relayForgetPullEnd  relayForgetCause = "pull_end"
	relayForgetHandOver relayForgetCause = "hand_over"
	relayForgetOther    relayForgetCause = "other"
)

const relayCauseOther = "other"

var (
	relayStartCauses  = []string{string(relayStartBinding), string(relayStartRegistration), string(relayStartCache)}
	runReplacedCauses = []string{string(runReplacedNewEpoch), string(runReplacedResumedAfterEnd), string(runReplacedReturning)}
	relayForgetCauses = []string{string(relayForgetPause), string(relayForgetPullEnd), string(relayForgetHandOver), string(relayForgetOther)}
)

func listedCause(cause string, listed []string) string {
	if slices.Contains(listed, cause) {
		return cause
	}
	return relayCauseOther
}

func relayEndCause(reason relayCancelReason) string {
	switch reason {
	case relayCancelNotOurs:
		return "not_ours"
	case relayCancelSessionGone:
		return "session_gone"
	case relayCancelTermEnded:
		return "binding_lost"
	case relayCancelListenerStopping:
		return "listener_stopping"
	case relayCancelPathElsewhere:
		return "path_elsewhere"
	}
	return relayCauseOther
}

type relayLog struct {
	logger    *logging.Logger
	processID string
}

func newRelayLog(enabled bool, logger *logging.Logger, process *metrics.ProcessIdentity) *relayLog {
	if !enabled {
		return nil
	}
	return &relayLog{logger: logger, processID: process.Snapshot().Lifetime()}
}

func (l *relayLog) write(event string, attrs ...slog.Attr) {
	l.logger.Info(relayLogRecord, append([]slog.Attr{slog.String("event", event), slog.String("process_id", l.processID)}, attrs...)...)
}

func relayIDs(sessionID, relayID, runID string) []slog.Attr {
	return []slog.Attr{slog.String("session_id", sessionID), slog.String("relay_id", relayID), slog.String("run_id", runID)}
}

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
			slog.String("holder_deliver_subject", read.deliverSubject))
		if !read.created.IsZero() {
			attrs = append(attrs, slog.Time("holder_created", read.created))
		}
	}
	attrs = append(attrs,
		slog.String("deliver_subject", e.deliverSubject),
		slog.Time("process_start", e.processStart))
	if read := e.read; read != nil {
		attrs = append(attrs, slog.Time("read_at", read.readAt), slog.String("read_at_source", read.source))
	}
	l.write(relayEventBind, attrs...)
}

type relayStartRecord struct {
	sessionID, relayID, runID string
	cause                     relayStartCause
	lastSeq                   uint64
	move                      relayMoveJudgment
}

const relayMoveNone = "none"

func startMoveKind(kind string) string {
	if kind == "" {
		return relayMoveNone
	}
	return kind
}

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

func (l *relayLog) runReplaced(sessionID, relayID, runID string, cause runReplacedCause) {
	if l == nil {
		return
	}
	l.write(relayEventRunReplaced, append(relayIDs(sessionID, relayID, runID), slog.String("cause", listedCause(string(cause), runReplacedCauses)))...)
}

func (l *relayLog) consumersRecreated(recreations []relayRecreation) {
	if l == nil {
		return
	}
	for _, r := range recreations {
		l.boundaryRead(relayEventConsumerRecreated, r.sessionID, r.relayID, r.runID, r.lastSeq, r.boundary)
	}
}

func (l *relayLog) boundaryRaised(r relayStartRecord, boundary uint64) {
	if l == nil {
		return
	}
	l.boundaryRead(relayEventBoundaryRaised, r.sessionID, r.relayID, r.runID, r.lastSeq, boundary)
}

func (l *relayLog) boundaryRead(event, sessionID, relayID, runID string, lastSeq, boundary uint64) {
	l.write(event, append(relayIDs(sessionID, relayID, runID),
		slog.Uint64("last_seq", lastSeq), slog.Uint64("boundary", boundary))...)
}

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

func (l *relayLog) relayEnd(sessionID, relayID, runID string, reason relayCancelReason, open int) {
	if l == nil {
		return
	}
	l.write(relayEventEnd, append(relayIDs(sessionID, relayID, runID),
		slog.String("cause", relayEndCause(reason)), slog.Int("open_receipts", open))...)
}
