package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/sessionpath"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	pathProblemTryAgain     = "try_again"
	pathProblemOldPathEnded = "old_path_ended"

	handedOverCallBudget = 5 * time.Second
	handedOverRetry      = 20 * time.Second

	sideAnswerHolds = time.Minute
)

var (
	errServedElsewhere = errors.New("the session is not on the path that this listener serves")
	errNothingStands   = errors.New("no consumer stands that serves the registration as it is")
)

type sideNotKnownError struct{ lack sessionpath.Lack }

func (e *sideNotKnownError) Error() string { return e.lack.String() }

type sessionAsked struct {
	told        sessionpath.Told
	install     string
	ended       bool
	knownBefore bool
	tookStay    uint64
	lastPass    *passPlace
}

type passPlace struct {
	created time.Time
	next    uint64
}

func (p *passPlace) take(outcome sessionDeliveryOutcome) {
	if p != nil && outcome.relayed() {
		*p = passPlace{created: outcome.consumerCreatedAt, next: max(outcome.consumerStart, outcome.ackFloor+1)}
	}
}

func (p *passPlace) owedOf(found bus.SessionConsumerStart, asked uint64) uint64 {
	if p == nil || p.next == 0 || found.CreatedAt.Equal(p.created) {
		return 0
	}
	if next := max(p.next, asked); found.StartSeq > next {
		return next
	}
	return 0
}

func askedBy(caller ciphertoken.Caller, admitted bool, sessionID string) sessionAsked {
	if !admitted || caller.Session != sessionID {
		return sessionAsked{}
	}
	return sessionAsked{
		told: sessionpath.Told{
			Path: caller.StoredPath, Moved: caller.StoredPathPlace,
			TryAgain: caller.PathProblem == pathProblemTryAgain, OldOnly: caller.OnlyPath == "legacy",
		},
		install: caller.PathInstall,
		ended:   caller.PathProblem == pathProblemOldPathEnded,
	}
}

func (m *sessionDelivery) askSide(ctx context.Context, sessionID string, told *sessionpath.Told) sessionpath.Answer {
	if m == nil || m.paths == nil {
		return sessionpath.Answer{Side: sessionpath.Old}
	}
	answer := m.paths.Ask(ctx, sessionID, told)
	m.heardSide(sessionID, answer)
	return answer
}

func (m *sessionDelivery) lastSide(sessionID string, told *sessionpath.Told) sessionpath.Answer {
	if m == nil || m.paths == nil {
		return sessionpath.Answer{Side: sessionpath.Old}
	}
	return m.paths.Last(sessionID, told)
}

func (m *sessionDelivery) refreshSide(ctx context.Context, sessionID string) {
	m.askSide(ctx, sessionID, nil)
}

func (m *sessionDelivery) hasMoved(sessionID string) bool {
	return m.lastSide(sessionID, nil).HandedOver
}

func (m *sessionDelivery) lookAtMoves() *sessionpath.Look {
	if m.paths == nil {
		return nil
	}
	return m.paths.LookNow()
}

func (m *sessionDelivery) sideAtTerm(ctx context.Context, look *sessionpath.Look, sessionID string) sessionpath.Side {
	if look == nil {
		return sessionpath.Old
	}
	answer := look.Last(ctx, sessionID)
	m.heardSide(sessionID, answer)
	return answer.Side
}

func (m *sessionDelivery) heardSide(sessionID string, answer sessionpath.Answer) {
	if answer.Side == sessionpath.Old {
		m.settleReturn(sessionID)
	}
	if answer.Side != sessionpath.NotOld {
		return
	}
	if m.relay != nil {
		m.relay.pathChanged(sessionID)
	}
	if m.configuredNoGrant() {
		return
	}
	if answer.Delete || m.createFailureOf(sessionID).start > 0 || m.consumers.HoldsStart(sessionID) || answer.Word && m.untold(sessionID) != "" {
		m.handedOver.begin(sessionID, m.settleHandedOver)
	}
}

func (m *sessionDelivery) startFollowingPaths(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		if m.paths != nil {
			_ = m.paths.Run(ctx, m.pathMoved)
		}
		for _, work := range []*sessionWork{&m.handedOver, &m.returned} {
			work.work.CloseAdmission()
			work.work.Wait()
		}
	}()
	return done
}

func (m *sessionDelivery) pathMoved(sessionID string) {
	m.registrations.mark(sessionID)
	if m.sessions != nil {
		if entry, _ := m.sessions.Lookup(sessionID); entry.ServedElsewhere() {
			m.paths.Hear(sessionID, true)
		}
	}
	answer := m.lastSide(sessionID, nil)
	if m.relay != nil {
		m.relay.cameBack(sessionID, true)
	}
	if answer.Side != sessionpath.NotOld && m.relay != nil {
		m.relay.pathChanged(sessionID)
	}
	m.heardSide(sessionID, answer)
}

func (m *sessionDelivery) untold(sessionID string) (admission string) {
	if m.sessions == nil {
		return ""
	}
	if entry, _ := m.sessions.Lookup(sessionID); !entry.ServedElsewhere() {
		return entry.AdmissionToken
	}
	return ""
}

func (m *sessionDelivery) followMarks() {
	m.sessions.OnChange(func(change session.Change) {
		if change.Entry != nil {
			m.heardByAnother(change.SessionID, change.Previous)
		}
	})
	held, _ := m.sessions.List(session.IncludeUnresponsive())
	for _, each := range held {
		m.heardByAnother(each.SessionID, nil)
	}
}

func (m *sessionDelivery) heardByAnother(sessionID string, previous *session.SessionEntry) {
	if m.paths == nil {
		return
	}
	entry, _ := m.sessions.Lookup(sessionID)
	elsewhere := entry.ServedElsewhere()
	if !elsewhere && previous != nil && previous.AdmissionToken == entry.AdmissionToken {
		return
	}
	if m.paths.Hear(sessionID, elsewhere) {
		m.pathMoved(sessionID)
	}
}

func readTransfers(client *bus.Client, edge bool) bus.JetStreamAPI {
	if edge {
		return bus.TransferReadsOnOwnInbox(client)
	}
	return bus.TransferReads(client)
}

// prepareFor is bus.SessionConsumers.PrepareAt by the session's side. stands says that the side is not
// known, so start is that of the consumer as it stands, and nothing may be written for the session. A
// start that the session's record promises (promised) is a place, whatever the record of its move says.
func (m *sessionDelivery) prepareFor(ctx context.Context, d *listenerDeps, sessionID string, topics, filter []string, startSeq uint64, promised, wasStopped bool, asked sessionAsked, stay uint64) (start bus.SessionConsumerStart, create *bus.SessionConsumerCreate, stands bool, err error) {
	side := m.askSide(ctx, sessionID, &asked.told)
	switch side.Side {
	case sessionpath.NotOld:
		return bus.SessionConsumerStart{}, nil, false, errServedElsewhere
	case sessionpath.Old:
		if side.Back.Stay != stay || asked.tookStay != stay && !tookReturn(d, sessionID, stay) {
			return bus.SessionConsumerStart{}, nil, false, &sideNotKnownError{lack: sessionpath.LacksRead}
		}
	case sessionpath.NotKnown:
		start, err := m.standing(ctx, d, sessionID, topics, filter)
		if errors.Is(err, errNothingStands) {
			err = &sideNotKnownError{lack: side.Lack}
		}
		return start, nil, err == nil, err
	}
	unplaced := bus.AtOwnStart
	switch {
	case promised:
	case side.NoPlace:
		unplaced = bus.AtOldestKept
	case side.Unread && asked.knownBefore:
		unplaced = bus.NotCreated
	}
	start, create, err = m.consumers.PrepareAt(ctx, sessionID, filter, startSeq, wasStopped, unplaced)
	if errors.Is(err, bus.ErrPlaceUnknown) {
		err = &sideNotKnownError{lack: sessionpath.LacksRead}
	}
	return start, create, false, err
}

// startsElsewhere refuses a registration that waits for a create sent before it: the session can have moved
// since, and this listener must not tell it then that its consumer starts here.
func (m *sessionDelivery) startsElsewhere(ctx context.Context, d *listenerDeps, sessionID string, topics []string, asked sessionAsked) *deliveryRefusal {
	switch side := m.askSide(ctx, sessionID, &asked.told); {
	case side.Side == sessionpath.NotOld:
		return asked.refusal(sessionID, errServedElsewhere)
	case side.Side == sessionpath.NotKnown && !registeredAs(d, sessionID, topics):
		return asked.refusal(sessionID, &sideNotKnownError{lack: side.Lack})
	}
	return nil
}

func (m *sessionDelivery) standing(ctx context.Context, d *listenerDeps, sessionID string, topics, filter []string) (bus.SessionConsumerStart, error) {
	if !registeredAs(d, sessionID, topics) {
		return bus.SessionConsumerStart{}, errNothingStands
	}
	start, serves, err := m.consumers.Standing(ctx, sessionID, filter)
	if errors.Is(err, bus.ErrSessionConsumerNotFound) || err == nil && !serves {
		return bus.SessionConsumerStart{}, errNothingStands
	}
	return start, err
}

func registeredAs(d *listenerDeps, sessionID string, topics []string) bool {
	if d == nil {
		return false
	}
	entry, state := d.sessions.Lookup(sessionID)
	row, _, found := d.registry.CachedWithRevision(sessionID)
	return state != session.Gone && entry.Delivery == session.DeliveryConsumer && found && !row.Stopped && sameTopics(row, topics)
}

func sameTopics(row store.Interest, topics []string) bool {
	stored, asked := slices.Clone(row.Topics), slices.Clone(topics)
	slices.Sort(stored)
	slices.Sort(asked)
	return slices.Equal(slices.Compact(stored), slices.Compact(asked))
}

func (asked sessionAsked) refusal(sessionID string, err error) *deliveryRefusal {
	var notKnown *sideNotKnownError
	switch {
	case errors.Is(err, errServedElsewhere) && asked.install != "":
		return &deliveryRefusal{status: http.StatusConflict, Error: asked.install, Reason: refusal.PathTooOld}
	case errors.Is(err, errServedElsewhere) && asked.ended:
		return &deliveryRefusal{
			status: http.StatusConflict,
			Error:  fmt.Sprintf("the mail path of %s has ended, and the session gets no other one: start a new session in its place", sessionID),
			Reason: refusal.PathEnded,
		}
	case errors.Is(err, errServedElsewhere):
		return &deliveryRefusal{
			status: http.StatusServiceUnavailable,
			Error:  fmt.Sprintf("%s moves to another path, or is on one, and this listener does not serve it there: try again", sessionID),
			Reason: refusal.PathElsewhere,
		}
	case errors.As(err, &notKnown):
		return &deliveryRefusal{
			status: http.StatusServiceUnavailable,
			Error:  fmt.Sprintf("%s, so this listener makes nothing new for %s: try again", notKnown.lack, sessionID),
			Reason: refusal.PathUnknown,
		}
	}
	return nil
}

func (m *sessionDelivery) countRefusedPath(sessionID string, refused *deliveryRefusal) {
	if m != nil && m.paths != nil && refused != nil && (refused.Reason == refusal.PathElsewhere || refused.Reason == refusal.PathTooOld) {
		m.paths.Refused(sessionID)
	}
}

type sessionWork struct {
	mu   sync.Mutex
	ctx  context.Context
	work inflight
	busy map[string]chan struct{}
}

func (w *sessionWork) begin(sessionID string, settle func(ctx context.Context, sessionID string, asked <-chan struct{}) (again bool)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if asked, busy := w.busy[sessionID]; busy || w.ctx == nil {
		select {
		case asked <- struct{}{}:
		default:
		}
		return
	}
	asked := make(chan struct{}, 1)
	started := w.work.TryGo(func() {
		for settle(w.ctx, sessionID, asked) || w.askedAgain(sessionID) {
		}
	})
	if !started {
		return
	}
	if w.busy == nil {
		w.busy = map[string]chan struct{}{}
	}
	w.busy[sessionID] = asked
}

func (w *sessionWork) askedAgain(sessionID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	select {
	case <-w.busy[sessionID]:
		if w.ctx.Err() == nil {
			return true
		}
	default:
	}
	delete(w.busy, sessionID)
	return false
}

func (m *sessionDelivery) settleHandedOver(ctx context.Context, sessionID string, _ <-chan struct{}) (again bool) {
	err := m.settleHandedOverOnce(ctx, sessionID)
	if err == nil || ctx.Err() != nil {
		return false
	}
	m.logger.Warn("the listener could not finish with a session that another path serves; it tries again",
		slog.String("session_id", sessionID), slog.String("retry", handedOverRetry.String()), slog.String("error", err.Error()))
	return m.waitToRetry(ctx, nil)
}

func (m *sessionDelivery) waitToRetry(ctx context.Context, asked <-chan struct{}) (again bool) {
	timer := m.clk().NewTimer(handedOverRetry)
	defer timer.Stop()
	select {
	case <-timer.C():
		return true
	case <-asked:
		return true
	case <-ctx.Done():
		return false
	}
}

func (m *sessionDelivery) settleHandedOverOnce(ctx context.Context, sessionID string) error {
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, handedOverCallBudget)
	defer cancel()
	unlock, err := m.locks.lockWithin(ctx, sessionID)
	if err != nil {
		return err
	}
	defer unlock()
	locked := bus.WithLockHeld(ctx)
	answer := m.paths.Ask(locked, sessionID, nil)
	if answer.Side != sessionpath.NotOld {
		return nil
	}
	if !answer.Delete {
		var told error
		if admission := m.untold(sessionID); answer.Word && admission != "" {
			told = m.sessions.MarkServedElsewhere(locked, sessionID, admission, sentSeries(m.checkCounters.EdgeSessionWrites, "kind", "elsewhere_mark"))
		}
		noted, err := m.consumers.NoteStart(locked, sessionID, m.createFailureOf(sessionID).start)
		if noted {
			m.forgetCreateFailure(sessionID)
		}
		return errors.Join(told, err)
	}
	deleted, err := m.consumers.DeleteHandedOver(locked, sessionID)
	if err != nil {
		return err
	}
	m.forgetCreateFailure(sessionID)
	m.looks.forget(sessionID)
	m.registrations.mark(sessionID)
	if deleted {
		m.logger.Info("the listener deleted the consumer of a session that another path serves", slog.String("session_id", sessionID))
	}
	return nil
}

func (refused *deliveryRefusal) answer() listenerwire.DeliveryRefusal {
	answer := listenerwire.DeliveryRefusal{Error: refused.Error, Reason: refused.Reason.String()}
	if refused.status == http.StatusServiceUnavailable {
		answer.Code = refused.Reason.String()
	}
	return answer
}

func serveSessionMoves(met *metrics.Registry, paths *sessionpath.Records) {
	if paths == nil {
		return
	}
	seconds := func(of func(sessionpath.Measurements) time.Time) func() int64 {
		return func() int64 {
			at := of(paths.Measure())
			if at.IsZero() {
				return 0
			}
			return at.Unix()
		}
	}
	met.NewGaugeFunc("envoy_session_moves_oldest_unfinished_timestamp_seconds", "Since when the oldest record of a session's move that is open, says unknown, cannot be read or owes the end of the session's list on the new path has been so; 0 where none is", seconds(func(m sessionpath.Measurements) time.Time { return m.Oldest }))
	met.NewGaugeFunc("envoy_session_moves_last_way_back_timestamp_seconds", "When a session's move to the new path last went back to the old one; 0 where none did", seconds(func(m sessionpath.Measurements) time.Time { return m.WentBack }))
	met.NewGaugeFunc("envoy_session_moves_last_complete_scan_timestamp_seconds", "When the listener last read the records of sessions' moves completely; 0 before the first time", seconds(func(m sessionpath.Measurements) time.Time { return m.Complete }))
	met.NewGaugeFunc("envoy_session_moves_listener_start_timestamp_seconds", "When the listener began to read the records of sessions' moves", seconds(func(m sessionpath.Measurements) time.Time { return m.Started }))
	met.NewGaugeFunc("envoy_session_moves_bucket_missing", "1 while the hub answers that it has no bucket for the records of sessions' moves", func() int64 {
		if paths.Measure().NoBucket {
			return 1
		}
		return 0
	})
	met.NewGaugeFunc("envoy_session_moves_late_old_path_sessions", "Sessions of which a program asked this listener for the old path within the last 5 minutes, and more than 30 minutes after the session's move to the new path had ended", func() int64 { return int64(paths.Measure().AskLate) })
}
