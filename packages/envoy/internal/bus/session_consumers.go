package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsversion"
)

const (
	// SessionConsumerAckWait is how long the server waits for a pulled message's ack, or its next
	// InProgress, before it delivers the message again.
	SessionConsumerAckWait = 60 * time.Second
	// SessionConsumerMaxAckPending is how many of a session's messages can be delivered and not yet
	// acked at once; the server delivers no more until one is.
	SessionConsumerMaxAckPending = 1024
	// SessionConsumerInactiveThreshold is how long a session consumer outlives its last pull
	// before the server removes it: the backstop for a consumer no listener deletes, not the
	// bound on how long one holds a slot of the stream's consumer cap (streamMaxConsumers). A
	// listener deletes a session's consumer when the session's registration ends and when its
	// sweep finds a session gone (SessionConsumers.Delete), and this threshold covers only the
	// consumer neither of those reached.
	//
	// It is no bound because nats-server restarts its clock at every consumer leader election:
	// v2.15.1 returns from deleteNotActive and reschedules nothing while the consumer is not the
	// leader (server/consumer.go:2241-2244), and arms the timer at the whole threshold in
	// setLeader (:1880-1883), so on a replicated hub consumers created five days earlier were
	// still listed.
	//
	// One hour is the floor of the threshold and the value every consumer carries until a
	// listener opens its connection with the one its own windows derive (InactiveThresholdFor,
	// ConnectSessionConsumers). It is the first term of that derivation's inequality: the server
	// must not remove a consumer before the sweep that records its resume floor can delete it,
	// and the sweep waits at least until the session's record leaves the envoy_sessions bucket,
	// which is session.GoneHorizon (internal/session), one hour, after that session's last
	// registration. A deployment running the default windows derives a threshold above this
	// floor, since the reaper's pass and the sweep's own period come on top of the horizon; one
	// that derives nothing keeps the hour, under which the server may remove a consumer the
	// sweep would have recorded, and such a session comes back at the first message the stream
	// still holds on any of its own subjects (SessionOwnSubjects), or at the stream's first
	// sequence if its interest row was stopped (create).
	SessionConsumerInactiveThreshold = 1 * time.Hour
)

const inactiveThresholdMargin = 15 * time.Minute

const pastEndWait = time.Second

const (
	pastEndRereadFirst = 50 * time.Millisecond
	pastEndRereadMost  = 200 * time.Millisecond
)

func InactiveThresholdFor(recordLife, reapInterval, sweepInterval time.Duration) time.Duration {
	bound := max(recordLife, 0) + max(reapInterval, 0) + max(sweepInterval, 0)
	return max(SessionConsumerInactiveThreshold, bound+inactiveThresholdMargin)
}

const sessionConsumerPrefix = consumernames.SessionFixedPrefix

var ErrConsumerNotGranted = errors.New("bus: the NATS user may not manage session consumers")

var ErrConsumerLimitReached = errors.New("bus: the stream holds as many consumers as its max_consumers allows")

var ErrConsumerWriteUnconfirmed = errors.New("bus: the hub answered a session consumer write that JetStream is temporarily unavailable, which leaves open whether the write was made")

const clusterNotAvailable jetstream.ErrorCode = 10008

var ErrSessionConsumerNotFound = errors.New("bus: no session consumer")

var ErrNoSessionConsumerName = errors.New("bus: a session id no consumer can be named after")

var ErrNoStreamID = fmt.Errorf("bus: %s carries no %s metadata", Stream, StreamIDMetadataKey)

func SessionConsumerName(sessionID string) (string, bool) {
	if !consumerNameToken(sessionID) {
		return "", false
	}
	return sessionConsumerPrefix + sessionID, true
}

func consumerNameToken(s string) bool {
	return !strings.ContainsAny(s, `/\`) && native.ValidSubjectToken(s)
}

func sessionConsumerNameOf(sessionID string) (string, error) {
	name, ok := SessionConsumerName(sessionID)
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrNoSessionConsumerName, sessionID)
	}
	return name, nil
}

type SessionConsumers struct {
	client                     *Client
	ackWait                    time.Duration
	inactiveThreshold          time.Duration
	maxAckPending              int
	pullExpires, pullHeartbeat time.Duration
	pullClock                  clock.Clock
	logger                     *slog.Logger
	pendingMu                  sync.Mutex
	pending                    map[string]uint64
	createFault                func(consumer string) error
	updateFault                func(consumer string) error
	deleteAnswerFault          func(consumer string) error
	deleteSendFault            func(consumer string) error
	infoFault                  func(consumer string) error
	recordFault                func(sessionID string) error
	flushEnded                 func(SessionPullFlushEnd)
	ownFormLeftOut             func(sessionID string, leftOut []OwnFormLeftOut)
	drainBegun                 func()
	pullObserver               PullObserver
	beforeNextPull             func(sessionID string)
	narrowed                   func(sessionID string, passedOver map[string]uint64, confirmed bool)

	streamMu      sync.Mutex
	streamNext    *streamRead
	streamReading bool
	trailUntil    time.Time
	trailBy       uint64
	pastEndWait   time.Duration

	fresh *freshSessions
}

func ConnectSessionConsumers(urls []string, inactiveThreshold time.Duration, logger *slog.Logger, options ...ConnectOption) (*SessionConsumers, error) {
	client, err := Connect(urls, append([]ConnectOption{WithName("envoy-session-consumers"), withLossAtOnce()}, options...)...)
	if err != nil {
		return nil, err
	}
	if err := natsversion.ConnectedRefusal(context.Background(), client.Connection()); err != nil {
		client.Close()
		return nil, fmt.Errorf("bus: session consumers: %w", err)
	}
	return sessionConsumersOn(client, inactiveThreshold, logger), nil
}

func sessionConsumersOn(client *Client, inactiveThreshold time.Duration, logger *slog.Logger) *SessionConsumers {
	pullExpires := cmp.Or(max(client.pullExpires, 0), sessionPullExpires)
	s := &SessionConsumers{
		client:            client,
		ackWait:           SessionConsumerAckWait,
		maxAckPending:     SessionConsumerMaxAckPending,
		inactiveThreshold: cmp.Or(max(inactiveThreshold, 0), SessionConsumerInactiveThreshold),
		pullExpires:       pullExpires,
		pullHeartbeat:     min(sessionPullHeartbeat, pullExpires/2),
		pullClock:         client.pullClock,
		logger:            cmp.Or(logger, client.log()),
	}
	if client.consumerNames == consumernames.ModeFresh {
		s.fresh = newFreshSessions(s)
	}
	return s
}

func (s *SessionConsumers) Close() { s.client.Close() }

func (s *SessionConsumers) SetCreateFault(fault func(consumer string) error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.createFault = fault
}

func (s *SessionConsumers) SetUpdateFault(fault func(consumer string) error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.updateFault = fault
}

func (s *SessionConsumers) ForceReconnect() error { return s.client.Conn.ForceReconnect() }

func (s *SessionConsumers) CloseConnection() { s.client.Connection().Close() }

func (s *SessionConsumers) SetDeleteAnswerFault(fault func(consumer string) error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.deleteAnswerFault = fault
}

func (s *SessionConsumers) SetDeleteSendFault(fault func(consumer string) error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.deleteSendFault = fault
}

func (s *SessionConsumers) SetInfoFault(fault func(consumer string) error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.infoFault = fault
}

func (s *SessionConsumers) SetFlushObserver(observe func(SessionPullFlushEnd)) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.flushEnded = observe
}

// SetOwnFormLeftOutObserver has observe called with the own forms a consumer's filters leave out
// (OwnFormLeftOut) each time this process sends a create or an update of that consumer, once per
// sent write. A create planned by Prepare is the caller's to observe when it sends it
// (SessionConsumerCreate.OwnFormsLeftOut).
func (s *SessionConsumers) SetOwnFormLeftOutObserver(observe func(sessionID string, leftOut []OwnFormLeftOut)) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.ownFormLeftOut = observe
}

func (s *SessionConsumers) observeOwnFormsLeftOut(sessionID string, leftOut []OwnFormLeftOut) {
	if len(leftOut) == 0 {
		return
	}
	s.pendingMu.Lock()
	observe := s.ownFormLeftOut
	s.pendingMu.Unlock()
	if observe != nil {
		observe(sessionID, leftOut)
	}
}

func (s *SessionConsumers) SetDrainObserver(observe func()) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.drainBegun = observe
}

// SetPullObserver has every pull started after it tell observer of each pull request it sends
// (PullObserver), with the origin its Pull's context carried (WithPullOrigin); nil removes it. The
// listener's observation build sets one, and a test of the requests does; nothing else does, and a
// pull with no observer reads no origin and builds no request for one.
func (s *SessionConsumers) SetPullObserver(observer PullObserver) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.pullObserver = observer
}

func (s *SessionConsumers) SetAckWait(wait time.Duration) { s.ackWait = wait }

func (s *SessionConsumers) SetBeforeNextPull(hold func(sessionID string)) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.beforeNextPull = hold
}

func (s *SessionConsumers) SetMaxAckPending(n int) { s.maxAckPending = n }

func (s *SessionConsumers) Drain(timeout time.Duration) error { return s.client.Drain(timeout) }

func (s *SessionConsumers) Publish(ctx context.Context, msg *nats.Msg) error {
	if err := s.client.checkSend(msg); err != nil {
		return err
	}
	if err := s.client.ensureConnWithContext(ctx); err != nil {
		return err
	}
	return s.client.refused(s.client.Connection().PublishMsg(msg), msg)
}

func (s *SessionConsumers) NewInbox() string { return s.client.Connection().NewInbox() }

func (s *SessionConsumers) SubscribeReplies(subject string, handler nats.MsgHandler) error {
	if _, err := s.client.SubscribeCore(subject, handler); err != nil {
		return err
	}
	return s.client.flushWithinRequestWait(s.client.Connection(), "the reply subscription to "+subject)
}

type SessionConsumerStart struct {
	Name           string
	CreatedAt      time.Time
	Created        bool
	Updated        bool
	StartSeq       uint64
	Gap            bool
	Clamped        bool
	StreamID       string
	AckFloor       uint64
	Redeliver      bool
	LastSeq        uint64
	PriorDelivered uint64
	PriorCreated   time.Time
	PriorSent      uint64
}

func (start SessionConsumerStart) withPrior(info *jetstream.ConsumerInfo) SessionConsumerStart {
	start.PriorDelivered, start.PriorCreated, start.PriorSent = info.Delivered.Stream, info.Created, info.Delivered.Consumer
	return start
}

func (s *SessionConsumers) Ensure(ctx context.Context, sessionID string, subjects []string, startSeq uint64) (SessionConsumerStart, error) {
	return s.ensure(ctx, sessionID, subjects, startSeq, false)
}

func (s *SessionConsumers) EnsureAfterStop(ctx context.Context, sessionID string, subjects []string, startSeq uint64) (SessionConsumerStart, error) {
	return s.ensure(ctx, sessionID, subjects, startSeq, true)
}

func (s *SessionConsumers) ensure(ctx context.Context, sessionID string, subjects []string, startSeq uint64, wasStopped bool) (SessionConsumerStart, error) {
	if s.fresh != nil {
		return s.freshEnsure(ctx, sessionID, subjects, startSeq, wasStopped)
	}
	target, err := s.sessionConsumerTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	name := target.name
	for attempt := 0; ; attempt++ {
		info, err := s.info(ctx, name)
		if errors.Is(err, ErrSessionConsumerNotFound) {
			created, err := s.create(ctx, sessionID, name, target, s.startFor(name, startSeq, 0, wasStopped))
			if errors.Is(err, jetstream.ErrConsumerExists) && attempt == 0 {
				continue
			}
			if err == nil {
				s.setPendingStart(name, 0)
			}
			return created, err
		}
		if err != nil {
			return SessionConsumerStart{}, err
		}
		return s.updateFound(ctx, sessionID, name, info, target)
	}
}

func (s *SessionConsumers) startFor(name string, startSeq, kept uint64, wasStopped bool) consumerStart {
	start := consumerStart{seq: startSeq, caller: true, afterStop: wasStopped}
	if kept > 0 {
		start.seq, start.caller = kept, false
	}
	if pending, ok := s.pendingStart(name); ok {
		start.seq, start.caller = pending, false
	}
	return start
}

func (s *SessionConsumers) updateFound(ctx context.Context, sessionID, name string, info *jetstream.ConsumerInfo, target consumerTarget) (SessionConsumerStart, error) {
	s.setPendingStart(name, 0)
	changed, err := s.update(ctx, sessionID, name, info, target)
	return SessionConsumerStart{Name: name, CreatedAt: info.Created, StartSeq: info.Config.OptStartSeq, AckFloor: ackFloor(info), Updated: changed}.withPrior(info), err
}

func (s *SessionConsumers) Prepare(ctx context.Context, sessionID string, subjects []string, startSeq, kept uint64, wasStopped bool) (SessionConsumerStart, *SessionConsumerCreate, error) {
	if s.fresh != nil {
		start, err := s.freshEnsure(ctx, sessionID, subjects, startSeq, wasStopped)
		return start, nil, err
	}
	target, err := s.sessionConsumerTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, nil, err
	}
	name := target.name
	info, err := s.info(ctx, name)
	if errors.Is(err, ErrSessionConsumerNotFound) {
		create, err := s.planCreate(ctx, sessionID, name, target, s.startFor(name, startSeq, kept, wasStopped))
		return SessionConsumerStart{}, create, err
	}
	if err != nil {
		return SessionConsumerStart{}, nil, err
	}
	start, err := s.updateFound(ctx, sessionID, name, info, target)
	return start, nil, err
}

func (s *SessionConsumers) UpdateFilter(ctx context.Context, sessionID string, subjects []string) error {
	if s.fresh != nil {
		return s.freshUpdateFilter(ctx, sessionID, subjects)
	}
	target, err := s.sessionConsumerTarget(sessionID, subjects)
	if err != nil {
		return err
	}
	info, err := s.info(ctx, target.name)
	if err != nil {
		return err
	}
	_, err = s.update(ctx, sessionID, target.name, info, target)
	return err
}

func (s *SessionConsumers) RestartAtFloor(ctx context.Context, sessionID string, subjects []string) (SessionConsumerStart, error) {
	return s.restartAtFloor(ctx, sessionID, subjects, false)
}

func (s *SessionConsumers) RestartAtFloorDroppingRequests(ctx context.Context, sessionID string, subjects []string) (SessionConsumerStart, error) {
	return s.restartAtFloor(ctx, sessionID, subjects, true)
}

func mayKeepAtFloor(info *jetstream.ConsumerInfo, dropRequests bool) bool {
	return info.NumAckPending == 0 && (!dropRequests || info.NumWaiting == 0)
}

func (s *SessionConsumers) restartAtFloor(ctx context.Context, sessionID string, subjects []string, dropRequests bool) (SessionConsumerStart, error) {
	if s.fresh != nil {
		return s.freshRestartAtFloor(ctx, sessionID, subjects, dropRequests)
	}
	target, err := s.sessionConsumerTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	name, filters := target.name, target.filters
	stream := s.joinStreamRead()
	info, err := s.info(ctx, name)
	var judged *judgedEnd
	if err == nil && mayKeepAtFloor(info, dropRequests) {
		start, kept, past, keepErr := s.keepAtFloor(ctx, sessionID, name, info, target, stream)
		if keepErr != nil || kept {
			return start, keepErr
		}
		judged = past
	}
	var startSeq uint64
	var passedOver map[string]uint64
	redeliver := false
	var prior *jetstream.ConsumerInfo
	switch {
	case err == nil:
		startSeq = ackFloor(info) + 1
		redeliver = info.NumAckPending > 0
		prior = info
		passedOver, err = s.passedOverBy(ctx, name, info, filters, startSeq)
		if err != nil {
			return SessionConsumerStart{}, err
		}
		s.setPendingStart(name, startSeq)
		if _, err := s.delete(ctx, name); err != nil {
			if errors.Is(err, errDeleteUnanswered) {
				s.reportUnansweredDelete(ctx, sessionID, name, passedOver)
			}
			return SessionConsumerStart{}, err
		}
		s.reportNarrowed(sessionID, passedOver)
	case errors.Is(err, ErrSessionConsumerNotFound):
		pending, ok := s.pendingStart(name)
		if !ok {
			return SessionConsumerStart{}, err
		}
		startSeq = pending
	default:
		return SessionConsumerStart{}, err
	}
	start, err := s.create(ctx, sessionID, name, target, consumerStart{seq: startSeq, judged: judged})
	if err != nil {
		return SessionConsumerStart{}, err
	}
	s.setPendingStart(name, 0)
	start.Redeliver = redeliver
	if prior != nil {
		start = start.withPrior(prior)
	}
	return start, nil
}

func (s *SessionConsumers) keepAtFloor(ctx context.Context, sessionID, name string, info *jetstream.ConsumerInfo, target consumerTarget, stream *streamRead) (SessionConsumerStart, bool, *judgedEnd, error) {
	state, err := stream.wait(ctx)
	if err != nil {
		return SessionConsumerStart{}, false, nil, err
	}
	startSeq := ackFloor(info) + 1
	state, past, err := s.pastStreamEnd(ctx, sessionID, state, startSeq)
	if err != nil {
		return SessionConsumerStart{}, false, nil, err
	}
	if past {
		return SessionConsumerStart{}, false, &judgedEnd{seq: startSeq, read: state}, nil
	}
	if _, err := s.update(ctx, sessionID, name, info, target); err != nil {
		return SessionConsumerStart{}, false, nil, err
	}
	s.setPendingStart(name, 0)
	return SessionConsumerStart{Name: name, CreatedAt: info.Created, StartSeq: startSeq, Gap: startSeq < state.firstSeq, StreamID: state.id, AckFloor: startSeq - 1, LastSeq: state.lastSeq}.withPrior(info), true, nil, nil
}

type judgedEnd struct {
	seq  uint64
	read sessionStreamState
}

func (s *SessionConsumers) pastStreamEnd(ctx context.Context, sessionID string, read sessionStreamState, seq uint64) (sessionStreamState, bool, error) {
	if seq <= read.lastSeq+1 {
		return read, false, nil
	}
	clk := s.client.ownClock()
	began := clk.Now()
	end := began.Add(s.pastEndWaitWithin(ctx))
	pause := pastEndRereadFirst
	for {
		newer, err := s.streamState(ctx)
		if err != nil {
			return sessionStreamState{}, false, err
		}
		if seq <= newer.lastSeq+1 {
			s.logger.Info("session consumer position past one stream read, caught up by a later read",
				slog.String("session_id", sessionID),
				slog.Uint64("position", seq),
				slog.Uint64("stream_last_seq", read.lastSeq),
				slog.Uint64("caught_up_last_seq", newer.lastSeq),
				slog.Int64("waited_ms", clk.Now().Sub(began).Milliseconds()))
			return newer, false, nil
		}
		left := end.Sub(clk.Now())
		if left <= 0 {
			return newer, true, nil
		}
		if err := clk.Sleep(ctx, min(pause, left)); err != nil {
			return sessionStreamState{}, false, namedOn(ctx, s.client.Connection(), err)
		}
		pause = min(2*pause, pastEndRereadMost)
	}
}

func (s *SessionConsumers) pastEndWaitWithin(ctx context.Context) time.Duration {
	wait := cmp.Or(s.pastEndWait, pastEndWait)
	if deadline, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(deadline)/2)
	}
	return wait
}

func (state sessionStreamState) firstStart() uint64 {
	return min(max(state.firstSeq, 1), state.lastSeq+1)
}

// SessionConsumerDelete is what Delete did to a session's consumer, in either naming mode.
type SessionConsumerDelete struct {
	Floor   uint64
	Deleted bool
	Owed    uint64
}

// Delete removes sessionID's consumer, so it holds a slot of the stream's consumer cap
// (streamMaxConsumers) no longer: the listener deletes a session's consumer when the session's
// registration ends, when its sweep finds a session the registry no longer holds, and from the
// session reaper for each record that pass deleted (session.ReapSessions). listed is the
// consumer's info when the caller holds it already, as a sweep over the consumer list does
// (ListSessionConsumers), which saves this call the info read; nil leaves that read to this
// call. A session id that names no consumer (SessionConsumerName) is no error and costs no
// call, and nor is a consumer the stream does not hold. The answer also says whether the call
// deleted a consumer and what that consumer owed its session (SessionConsumerDelete).
//
// The floor answered is the one this call recorded on the session's resume lane, and it is the one
// floor anyone holds for the session from here on: the consumer it was read from is gone, so
// nothing moves it again, and the caller that gives the consumer back to a session that registered
// meanwhile creates it at the sequence after this floor (cmd/listener repairRegistered). It is the
// consumer's ack floor (ackFloor) for a consumer this call deleted, and the sequence before the
// pending start for a missing consumer whose start this call dropped (recordDroppedStart); and
// where that floor is past the stream's end, which a consumer an earlier build created there holds
// and one a one-copy stream's whole loss left unreconciled holds too, it is recorded and answered
// as the sequence before the stream's first instead (recordResumeFloorAt), which is the stream's
// first sequence minus one: 0 for a stream that has stored nothing or whose first sequence is still
// 1, and the stream's last sequence for a stream that age or a purge has emptied, whose first
// sequence is then its last plus one. The messages the stream holds at the sequences
// up to its last were stored after that consumer's start was fixed and were never handed to it, so
// the next create of the session starts at the stream's first sequence, as create's reset of a
// start past the end and the relay's restart do, and skips none of them. The session is then handed
// again what it was handed before at those sequences, which its plugin's ledger drops within 72
// hours (DELIVERY_DUPLICATE_WINDOW_MS) and 20,000 frames (DELIVERY_LEDGER_LIMIT,
// packages/envoy-client/src/delivery-ledger.ts).
//
// The floor is 0 where this call recorded nothing, which is each of: a session id that names no
// consumer; a consumer the stream no longer holds with no pending start behind it; a floor of 0
// recorded for a consumer that had acked nothing; and the 0 a floor past the end records for a
// stream that has stored nothing, or for one whose first sequence is 1, as a stream that has aged
// nothing out has. Each of those is the same 0 to the caller and means the same thing to it, since
// a create at the sequence after 0 is a create at the first sequence the stream holds. A caller
// reads 0 as "no floor to raise the record's own start to", which is what registeredTarget does
// with it. A delete whose resume record could not be published answers a floor of 0 with its error
// and deletes nothing: the listener tries the delete again by the consumer's name at its next sweep
// interval (cmd/listener/session_consumer_delete.go), so no consumer is deleted with its position
// unrecorded. A delete whose record landed and whose own call then failed answers that recorded
// floor with its error.
//
// Dropping the consumer's pending start (RestartAtFloor) goes before the delete, and that order
// is what makes the delete final: a pending start left standing would have the next registration
// or relay retry undo the delete, since both Ensure and the next restart create a consumer they
// find missing at that pending start, whatever the caller asked for, and nothing would delete
// that consumer again, the session's entry being gone already.
func (s *SessionConsumers) Delete(ctx context.Context, sessionID string, listed *jetstream.ConsumerInfo) (SessionConsumerDelete, error) {
	return s.deleteSession(ctx, sessionID, listed)
}

type consumerReplyWitness struct {
	context.Context
	replied atomic.Bool
}

type consumerReplyWitnessKey struct{}

func (w *consumerReplyWitness) Value(key any) any {
	if _, ok := key.(consumerReplyWitnessKey); ok {
		return w
	}
	return w.Context.Value(key)
}

func (s *SessionConsumers) DeleteAnswered(ctx context.Context, sessionID string, listed *jetstream.ConsumerInfo) (deleted SessionConsumerDelete, answered bool, err error) {
	w := &consumerReplyWitness{Context: ctx}
	deleted, err = s.deleteSession(w, sessionID, listed)
	return deleted, w.replied.Load(), err
}

func (s *SessionConsumers) deleteSession(ctx context.Context, sessionID string, listed *jetstream.ConsumerInfo) (SessionConsumerDelete, error) {
	if s.fresh != nil {
		return s.freshDelete(ctx, sessionID, listed)
	}
	name, ok := SessionConsumerName(sessionID)
	if !ok {
		return SessionConsumerDelete{}, nil
	}
	info := listed
	if info == nil {
		read, err := s.info(ctx, name)
		if errors.Is(err, ErrSessionConsumerNotFound) {
			floor, err := s.recordDroppedStart(ctx, sessionID, name)
			return SessionConsumerDelete{Floor: floor}, err
		}
		if err != nil {
			return SessionConsumerDelete{}, err
		}
		info = read
	}
	floor, err := s.recordResumeFloorAt(ctx, sessionID, ackFloor(info))
	if err != nil {
		return SessionConsumerDelete{}, err
	}
	s.setPendingStart(name, 0)
	deleted, err := s.delete(ctx, name)
	answer := SessionConsumerDelete{Floor: floor, Deleted: deleted}
	if deleted {
		answer.Owed = info.NumPending + uint64(info.NumAckPending)
	}
	return answer, err
}

func (s *SessionConsumers) recordDroppedStart(ctx context.Context, sessionID, name string) (uint64, error) {
	pending, ok := s.pendingStart(name)
	if !ok {
		return 0, nil
	}
	floor, err := s.recordResumeFloorAt(ctx, sessionID, pending-1)
	if err != nil {
		return 0, err
	}
	s.setPendingStart(name, 0)
	return floor, nil
}

func (s *SessionConsumers) pendingStart(name string) (uint64, bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	start, ok := s.pending[name]
	return start, ok
}

func (s *SessionConsumers) setPendingStart(name string, start uint64) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if start == 0 {
		delete(s.pending, name)
		return
	}
	if s.pending == nil {
		s.pending = map[string]uint64{}
	}
	s.pending[name] = start
}

type ConsumerPosition struct {
	AckFloorStream   uint64
	AckFloorConsumer uint64
	OptStartSeq      uint64
	DeliveredStream  uint64
	NumAckPending    int
}

func ackFloor(info *jetstream.ConsumerInfo) uint64 {
	return AckFloor(ConsumerPosition{
		AckFloorStream: info.AckFloor.Stream, AckFloorConsumer: info.AckFloor.Consumer,
		OptStartSeq: info.Config.OptStartSeq, DeliveredStream: info.Delivered.Stream,
		NumAckPending: info.NumAckPending,
	})
}

func AckFloor(p ConsumerPosition) uint64 {
	floor := p.AckFloorStream
	if floor == 0 && p.AckFloorConsumer == 0 && p.OptStartSeq > 0 && p.DeliveredStream+1 >= p.OptStartSeq {
		floor = p.OptStartSeq - 1
	}
	if p.NumAckPending == 0 {
		floor = max(floor, p.DeliveredStream)
	}
	return floor
}

func (s *SessionConsumers) Info(ctx context.Context, sessionID string) (*jetstream.ConsumerInfo, error) {
	if s.fresh != nil {
		return s.freshInfo(ctx, sessionID)
	}
	name, err := sessionConsumerNameOf(sessionID)
	if err != nil {
		return nil, err
	}
	return s.info(ctx, name)
}

func (s *SessionConsumers) ProbeConsumerCalls(ctx context.Context) error {
	_, err := s.listConsumerPage(ctx, math.MaxInt32)
	return err
}

func (s *SessionConsumers) ConsumerCallAnswered() bool { return s.client.consumerAnswered.Load() }

func (s *SessionConsumers) listConsumerPage(ctx context.Context, offset int) (consumerListPage, error) {
	var page consumerListPage
	if err := s.client.consumerRequest(ctx, "$JS.API.CONSUMER.LIST."+Stream, struct {
		Offset int `json:"offset"`
	}{offset}, &page); err != nil {
		return consumerListPage{}, err
	}
	if page.Error != nil {
		return consumerListPage{}, fmt.Errorf("bus: list the consumers of %s: %w", Stream, page.Error)
	}
	return page, nil
}

func (s *SessionConsumers) ListSessionConsumers(ctx context.Context) (map[string]*jetstream.ConsumerInfo, error) {
	if s.fresh != nil {
		return s.freshList(ctx)
	}
	listed := map[string]*jetstream.ConsumerInfo{}
	err := s.eachListedConsumer(ctx, func(info *jetstream.ConsumerInfo) {
		if sessionID, ok := strings.CutPrefix(info.Name, sessionConsumerPrefix); ok {
			listed[sessionID] = info
		}
	})
	if err != nil {
		return nil, err
	}
	return listed, nil
}

func (s *SessionConsumers) eachListedConsumer(ctx context.Context, each func(*jetstream.ConsumerInfo)) error {
	listed, err := listConsumers(ctx, Stream, s.listConsumerPage)
	if err != nil {
		return err
	}
	for _, info := range listed {
		each(info)
	}
	return nil
}

// KeepListed is RestartAtFloor of sessionID's consumer, as info (ListSessionConsumers) listed it,
// when that restart would send nothing: nothing it delivered awaits an ack, its filters and
// settings are already what subjects reduce to, no restart left it a pending start, and its next
// sequence (ackFloor plus one) is not past the sequence after the stream's last. It then returns
// the start RestartAtFloor's keep returns (the sequence after the floor, that floor as the
// start's AckFloor, the stream's identity, gap and last sequence, from a stream read shared as
// streamState shares it, and info as the prior consumer) and true, with no API call of its own.
// Otherwise it returns false and the caller restarts the consumer (RestartAtFloor), which creates
// a consumer past the stream's end again at that next sequence, and create clamps that start to
// the stream's first sequence.
//
// The stream read begins after this call, and so after the list that read info, so it cannot trail
// the consumer as listed the way keepAtFloor's joined read can. It can still come from a server
// whose copy of the stream trails the consumer's; KeepListed then answers not kept, and the
// restart the caller makes reads the stream again until it catches up (pastStreamEnd) and keeps
// the consumer there. The caller holds the session's lock, as for RestartAtFloor.
//
// A consumer whose ack floor, as the server reports it (AckFloor.Stream), is above the stream's
// last sequence, the stream's sequences having gone back (RestartAtFloor), needs no check of its
// own: ackFloor reads no lower than that floor, so the consumer's next sequence is past the
// sequence after the stream's last, and KeepListed answers not kept for it on that next sequence.
func (s *SessionConsumers) KeepListed(ctx context.Context, sessionID string, subjects []string, info *jetstream.ConsumerInfo) (SessionConsumerStart, bool, error) {
	if s.fresh != nil {
		return s.freshKeepListed(ctx, sessionID, subjects, info)
	}
	if err := s.client.MarkerUnread(); err != nil {
		return SessionConsumerStart{}, false, err
	}
	target, err := s.sessionConsumerTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, false, err
	}
	name, filters := target.name, target.filters
	if info == nil || info.Name != name || info.NumAckPending != 0 {
		return SessionConsumerStart{}, false, nil
	}
	if _, changed := s.updated(info.Config, filters); changed {
		return SessionConsumerStart{}, false, nil
	}
	if _, pending := s.pendingStart(name); pending {
		return SessionConsumerStart{}, false, nil
	}
	state, err := s.streamState(ctx)
	if err != nil {
		return SessionConsumerStart{}, false, err
	}
	startSeq := ackFloor(info) + 1
	if startSeq > state.lastSeq+1 {
		return SessionConsumerStart{}, false, nil
	}
	return SessionConsumerStart{Name: name, CreatedAt: info.Created, StartSeq: startSeq, Gap: startSeq < state.firstSeq, StreamID: state.id, AckFloor: startSeq - 1, LastSeq: state.lastSeq}.withPrior(info), true, nil
}

func (s *SessionConsumers) StreamID(ctx context.Context) (string, error) {
	id, _, _, err := s.StreamIDAndSequences(ctx)
	return id, err
}

// StreamIDAndSequences returns the stream's identity, as StreamID does, with the first sequence
// the stream still holds and the last sequence it stored, all from one read of the stream's state
// (streamState). A registration judges its resume point against both: a point below the first
// sequence is a gap it tells once, and a point above the last is a gap of a stream whose
// sequences went back (cmd/listener consumerFor). A stream that holds no message reports as its
// first sequence the one it stores next, its last sequence plus one, once it has stored any. A
// stream with no identity still returns its sequences with ErrNoStreamID.
func (s *SessionConsumers) StreamIDAndSequences(ctx context.Context) (string, uint64, uint64, error) {
	state, err := s.streamState(ctx)
	if err != nil {
		return "", 0, 0, err
	}
	id, err := state.streamID()
	return id, state.firstSeq, state.lastSeq, err
}

// StreamIDAndFirstSequence is StreamIDAndSequences without the last sequence.
func (s *SessionConsumers) StreamIDAndFirstSequence(ctx context.Context) (string, uint64, error) {
	id, first, _, err := s.StreamIDAndSequences(ctx)
	return id, first, err
}

// StreamIDAndLastSequence is StreamIDAndSequences without the first sequence, as
// Client.StreamIDAndLastSequence answers it: a registration reads it again after its consumer
// call, to hold a resume point past the stream's end to a read begun after that call
// (cmd/listener consumerFor).
func (s *SessionConsumers) StreamIDAndLastSequence(ctx context.Context) (string, uint64, error) {
	id, _, last, err := s.StreamIDAndSequences(ctx)
	return id, last, err
}

// StreamPresence is what a reader of which stored messages the stream still holds reads of it
// (SessionConsumers.StreamPresence): its identity, the first sequence it still holds, and how many
// messages between that and its last sequence it no longer holds (num_deleted). Under limits
// retention the stream discards new messages when full and its age limit removes the oldest first,
// so only a DeleteMsg of a message inside it makes NumDeleted above 0. Under interest retention
// (ENVOY_NOTIFICATIONS_RETENTION=interest) a CI copy also leaves from inside the stream, once every
// consumer that covers it has acknowledged it or with the last deleted consumer that wanted it.
// The server counts every hole inside the stream in NumDeleted, whatever made it.
type StreamPresence struct {
	StreamID   string
	FirstSeq   uint64
	NumDeleted uint64
}

// StreamPresence reads the stream's identity, first sequence and number of messages deleted from
// inside it from one stream read, the one every caller of streamState shares, for cmd/listener's
// presence observer. A stream with no identity still returns the rest with ErrNoStreamID.
func (s *SessionConsumers) StreamPresence(ctx context.Context) (StreamPresence, error) {
	state, err := s.streamState(ctx)
	if err != nil {
		return StreamPresence{}, err
	}
	id, err := state.streamID()
	return StreamPresence{StreamID: id, FirstSeq: state.firstSeq, NumDeleted: state.numDeleted}, err
}

// SessionConsumerFilters is the filter subjects of the consumer of a session whose own subjects are
// own (SessionOwnSubjects) and that follows follows, with no bound on their size. The follows, with
// each own subject that lies in no per-session form's lane, which is the session's agent subject,
// are each taken in every form (contracts.TopicForms) and reduced to filters that do not overlap
// (ReduceFilterSubjects). The own subjects in a form's lane join only after that reduction, and only
// inside their lanes: one that a filter contains is dropped, the filters inside a lane merge with
// the lane's own subjects there alone, and a filter that lies partly in a lane is split first, so
// that every filter lies wholly inside or wholly outside each lane. The split is over the subjects
// the stream captures (StreamSubjects); at a wildcard Dispatch family token, over the Dispatch
// families the contracts rows declare; and for a filter still partly in the merge-state lane that
// partly overlaps a filter of that lane, over the GitHub kinds the contracts declare
// (contracts.GithubTopicKinds) and the lane's own kind, whose part is cut to the lane's owner and
// repository. Each split set is read from where it is declared, so a capture, a family or a kind
// added later splits a filter too. So outside the four lanes the filters match what the reduction of
// the follows matches, but for three kinds of subject that no consumer is given or no publisher
// writes: one the stream does not capture; one of a Dispatch family or a GitHub kind no contracts row
// declares; and one of the merge-state kind under an owner and repository other than the lane's.
// Inside a lane they may match more, since the relay withholds another session's form there.
func SessionConsumerFilters(own, follows []string) []string {
	joined, _, _, _ := sessionConsumerFilterSubjects(own, follows, false, nil)
	return filterSubjectsOf(joined)
}

type ReducedSessionFilter struct {
	Subject string
	Fed     []string
}

// SessionConsumerReduction is SessionConsumerFilters, each filter with the follows whose forms it
// holds, or holds merged.
func SessionConsumerReduction(own, follows []string) []ReducedSessionFilter {
	reduced, _, listed, owned := sessionConsumerFilterSubjects(own, follows, true, nil)
	if len(reduced) == 0 {
		return nil
	}
	filters := make([]ReducedSessionFilter, len(reduced))
	for index, filter := range reduced {
		slices.Sort(filter.fed)
		fed := slices.Compact(filter.fed)
		names := make([]string, 0, len(fed))
		for _, subject := range fed {
			if subject >= owned {
				names = append(names, listed[subject])
			}
		}
		filters[index] = ReducedSessionFilter{Subject: filter.subject, Fed: names}
	}
	return filters
}

func sessionConsumerForms(subjects []string, track bool) ([]string, []int) {
	forms := make([]string, 0, 2*len(subjects))
	var fedBy []int
	if track {
		fedBy = make([]int, 0, 2*len(subjects))
	}
	for index, subject := range subjects {
		if IsTaskSubagentAgentTopic(subject) {
			if strings.ContainsAny(subject, "*>") {
				continue
			}
			if _, ok := contracts.TaskSubagentTopicOwner(subject); !ok {
				continue
			}
			if legacy, ok := contracts.LegacyTwin(subject); ok {
				subject = legacy
			}
			forms = append(forms, subject)
			if track {
				fedBy = append(fedBy, index)
			}
			continue
		}
		for _, form := range contracts.TopicForms(subject) {
			forms = append(forms, form)
			if track {
				fedBy = append(fedBy, index)
			}
		}
	}
	return forms, fedBy
}

// OwnFormLeftOut names the lane of a session's own form that its consumer's filters leave out, and
// the follows that overlap it. A consumer keeps a follow whose Dispatch family token is a wildcard
// unsplit where splitting it over the Dispatch families would push the consumer's create request
// past the server's max payload. That follow is wider than its split only inside Dispatch's form
// lane, where the relay withholds every other session's form, so outside the lanes the consumer
// still takes what main's reduction of its follows takes. The server refuses overlapping filters,
// and merging the follow with the session's own Dispatch form would widen outside the lane, so the
// consumer leaves out its own Dispatch form wherever the follow overlaps it; the follow still
// carries the own-form copies it covers.
type OwnFormLeftOut struct {
	Lane    string
	Follows []string
}

// OwnFormLaneDispatch is the lane OwnFormLeftOut names for Dispatch's form,
// notifications.dispatch.agent.<project>.<session id>.
const OwnFormLaneDispatch = "dispatch"

type consumerTarget struct {
	name    string
	filters []string
	leftOut []OwnFormLeftOut
}

func (s *SessionConsumers) sessionConsumerTarget(sessionID string, subjects []string) (consumerTarget, error) {
	name, err := sessionConsumerNameOf(sessionID)
	if err != nil {
		return consumerTarget{}, err
	}
	return s.boundedTarget(name, sessionID, subjects)
}

func (s *SessionConsumers) boundedTarget(name, sessionID string, subjects []string) (consumerTarget, error) {
	joined, leftOut, _, _ := sessionConsumerFilterSubjects(SessionOwnSubjects(sessionID), subjects, false, s.createFits(sessionID))
	if len(joined) == 0 {
		return consumerTarget{}, fmt.Errorf("bus: no filter subject for the consumer of session %q", sessionID)
	}
	return consumerTarget{name: name, filters: filterSubjectsOf(joined), leftOut: leftOut}, nil
}

// createFits reports whether a create request of the session's consumer with these filters is
// within the server's max payload; it is nil, no bound, while the client knows no max payload. It
// weighs the longest name the consumer can take (a fresh candidate's) and the largest start
// sequence, so an update, which sends the same config, fits too.
func (s *SessionConsumers) createFits(sessionID string) func([]string) bool {
	limit := s.client.payloadLimit()
	if limit <= 0 {
		return nil
	}
	name, _ := sessionConsumerNameOf(sessionID)
	name += "~" + strings.Repeat("0", consumernames.FreshSuffixLength)
	return func(filters []string) bool {
		return consumerCreateBytes(name, s.freshConfig(name, sessionID, math.MaxUint64, filters)) <= limit
	}
}

type consumerCreateRequest struct {
	Stream string                    `json:"stream_name"`
	Config *jetstream.ConsumerConfig `json:"config"`
	Action string                    `json:"action"`
}

func consumerCreateBytes(name string, config jetstream.ConsumerConfig) int64 {
	data, err := json.Marshal(consumerCreateRequest{Stream: Stream, Config: &config, Action: "create"})
	if err != nil {
		return math.MaxInt64
	}
	return int64(MessageBytes(&nats.Msg{Subject: consumerAPI("CREATE", name), Data: data}))
}

// sessionConsumerFilterSubjects is the filters of SessionConsumerFilters, and the own forms they
// leave out where fits, when not nil, refuses the split of the Dispatch families.
func sessionConsumerFilterSubjects(own, follows []string, track bool, fits func([]string) bool) ([]filterSubject, []OwnFormLeftOut, []string, int) {
	listed := make([]string, 0, len(own)+len(follows))
	var laned [len(sessionFormLanes)][]filterSubject
	for _, subject := range own {
		tokens := strings.Split(subject, ".")
		if lane, _ := formLaneOf(tokens); lane >= 0 {
			laned[lane] = append(laned[lane], filterSubject{subject: subject, tokens: tokens})
			continue
		}
		listed = append(listed, subject)
	}
	owned := len(listed)
	listed = append(listed, follows...)
	forms, fedBy := sessionConsumerForms(listed, track)
	reduced := reduceFilters(forms, fedBy)
	joined, _ := joinOwnForms(reduced, laned, true)
	if fits == nil || fits(filterSubjectsOf(joined)) {
		return joined, nil, listed, owned
	}
	unsplit, leftOut := joinOwnForms(reduced, laned, false)
	return unsplit, leftOut, listed, owned
}

func filterSubjectsOf(filters []filterSubject) []string {
	subjects := make([]string, len(filters))
	for index, filter := range filters {
		subjects[index] = filter.subject
	}
	return subjects
}

const (
	dispatchFormLane = iota
	mergeStateLane
)

var sessionFormLanes = [...][]string{
	dispatchFormLane: strings.Split(native.DispatchAgentPrefix+">", "."),
	mergeStateLane:   strings.Split(native.GithubMergeStatePrefix+">", "."),
	2:                strings.Split(native.BrokerWakePrefix+">", "."),
	3:                strings.Split(native.NoticePrefix+">", "."),
}

// formLaneOf is the per-session form's lane (sessionFormLanes) that tokens lie inside or partly in,
// and whether only partly; -1 where they contain or miss every lane.
func formLaneOf(tokens []string) (int, bool) {
	for lane, laneTokens := range sessionFormLanes {
		switch {
		case !tokensOverlap(tokens, laneTokens) || tokensContain(tokens, laneTokens):
		case tokensContain(laneTokens, tokens):
			return lane, false
		default:
			return lane, true
		}
	}
	return -1, false
}

func partlyOverlap(a, b []string) bool {
	return tokensOverlap(a, b) && !tokensContain(a, b) && !tokensContain(b, a)
}

// joinOwnForms joins laned, the own subjects in each form's lane, to reduced, the reduction of the
// follows. A filter that lies partly in a lane is split around it first (splitAroundFormLanes). A
// lane a filter contains takes none of its own subjects, which the filter holds. The filters inside
// a lane merge with its own subjects there alone, and every merge of two filters that begin with the
// lane's literal tokens stays inside the lane. A part still partly in the merge-state lane that
// partly overlaps a filter there is split at its GitHub kind (splitAtGithubKind), since a merge of
// the two would widen outside the lane; any other part still partly in a lane merges there, since
// nothing but a merge keeps it from overlapping the lane's own subjects. Without splitFamilies, a
// filter partly in Dispatch's form lane stays whole and the own forms it overlaps are left out.
func joinOwnForms(reduced []filterSubject, laned [len(sessionFormLanes)][]filterSubject, splitFamilies bool) ([]filterSubject, []OwnFormLeftOut) {
	for lane := range laned {
		laned[lane] = slices.Clone(laned[lane])
	}
	joined := make([]filterSubject, 0, len(reduced))
	var contained [len(sessionFormLanes)]bool
	var residual [len(sessionFormLanes)][]filterSubject
	var unsplit []filterSubject
	place := func(filter filterSubject) {
		lane, partly := formLaneOf(filter.tokens)
		switch {
		case lane < 0:
			for at, laneTokens := range sessionFormLanes {
				contained[at] = contained[at] || tokensContain(filter.tokens, laneTokens)
			}
			joined = append(joined, filter)
		case !partly:
			laned[lane] = append(laned[lane], filter)
		case lane == dispatchFormLane && !splitFamilies:
			unsplit = append(unsplit, filter)
		default:
			residual[lane] = append(residual[lane], filter)
		}
	}
	for _, filter := range reduced {
		if _, partly := formLaneOf(filter.tokens); !partly {
			place(filter)
			continue
		}
		for _, part := range splitAroundFormLanes(filter, splitFamilies) {
			place(part)
		}
	}
	for lane, filters := range residual {
		for _, filter := range filters {
			if !slices.ContainsFunc(laned[lane], func(member filterSubject) bool { return partlyOverlap(filter.tokens, member.tokens) }) {
				laned[lane] = append(laned[lane], filter)
				continue
			}
			for _, part := range splitAtGithubKind(filter) {
				if within, _ := formLaneOf(part.tokens); within < 0 {
					joined = append(joined, part)
					continue
				}
				tokens, _ := intersectTokens(part.tokens, sessionFormLanes[lane])
				laned[lane] = append(laned[lane], splitPart(tokens, part.fed))
			}
		}
	}
	var leftOut []OwnFormLeftOut
	if len(unsplit) > 0 {
		left := OwnFormLeftOut{Lane: OwnFormLaneDispatch}
		members := slices.Clone(laned[dispatchFormLane])
		for _, follow := range unsplit {
			overlaps := func(member filterSubject) bool { return tokensOverlap(member.tokens, follow.tokens) }
			if slices.ContainsFunc(members, overlaps) {
				left.Follows = append(left.Follows, follow.subject)
			}
			laned[dispatchFormLane] = slices.DeleteFunc(laned[dispatchFormLane], overlaps)
			joined = append(joined, follow)
		}
		if len(left.Follows) > 0 {
			leftOut = []OwnFormLeftOut{left}
		}
	}
	for lane, filters := range laned {
		if !contained[lane] {
			joined = append(joined, reduceFilterSet(filters)...)
		}
	}
	slices.SortFunc(joined, func(a, b filterSubject) int { return strings.Compare(a.subject, b.subject) })
	return joined, leftOut
}

func reduceFilterSet(filters []filterSubject) []filterSubject {
	for merged := true; merged; {
		slices.SortFunc(filters, func(a, b filterSubject) int { return strings.Compare(a.subject, b.subject) })
		filters = compactFilters(filters)
		filters, merged, _ = reduceFilterPairs(filters)
	}
	return filters
}

var streamSubjectTokens = func() [][]string {
	subjects := StreamSubjects()
	tokens := make([][]string, len(subjects))
	for index, subject := range subjects {
		tokens[index] = strings.Split(subject, ".")
	}
	return tokens
}()

var dispatchPrefixTokens = strings.Split(strings.TrimSuffix(DispatchTopicPrefix, "."), ".")

var dispatchFamilies = func() []string {
	var families []string
	for _, family := range contracts.SubjectProjectFamilies() {
		token, under := strings.CutPrefix(family, DispatchTopicPrefix)
		token, wildcard := strings.CutSuffix(token, ".>")
		if under && wildcard && !strings.Contains(token, ".") {
			families = append(families, token)
		}
	}
	return families
}()

var githubPrefixTokens = strings.Split(strings.TrimSuffix(contracts.GithubTopicPrefix, "."), ".")

var githubKindToken = len(githubPrefixTokens) + 2

var githubKinds = slices.Concat(contracts.GithubTopicKinds, []string{sessionFormLanes[mergeStateLane][githubKindToken]})

// splitAroundFormLanes splits filter, which lies partly in a per-session form's lane, into one part
// for each subject the stream captures that it overlaps (StreamSubjects), and, with splitFamilies, a
// part whose Dispatch family token is a wildcard into one for each Dispatch family the contracts rows
// declare (dispatchFamilies). Both sets are read from where they are declared, so a capture or a
// family added later splits the filter too. A subject in neither set, which no consumer can be given
// or no publisher writes, is in no part.
func splitAroundFormLanes(filter filterSubject, splitFamilies bool) []filterSubject {
	var parts []filterSubject
	family := len(dispatchPrefixTokens)
	for _, captured := range streamSubjectTokens {
		tokens, overlap := intersectTokens(filter.tokens, captured)
		switch {
		case !overlap:
		case splitFamilies && len(tokens) > family && tokens[family] == "*" && slices.Equal(tokens[:family], dispatchPrefixTokens):
			parts = appendAtToken(parts, tokens, family, dispatchFamilies, filter.fed)
		default:
			parts = append(parts, splitPart(tokens, filter.fed))
		}
	}
	return parts
}

// splitAtGithubKind splits a GitHub filter whose kind token is a wildcard into one part for each
// kind the contracts declare (contracts.GithubTopicKinds) and the merge-state lane's kind, read from
// where they are declared; where the token is ">", each kind's part is its five-token subject and its
// ".>" tail. A subject of an undeclared kind, which no publisher writes, is in no part.
func splitAtGithubKind(filter filterSubject) []filterSubject {
	if len(filter.tokens) <= githubKindToken || !slices.Equal(filter.tokens[:len(githubPrefixTokens)], githubPrefixTokens) {
		return []filterSubject{filter}
	}
	switch filter.tokens[githubKindToken] {
	case "*":
		return appendAtToken(nil, filter.tokens, githubKindToken, githubKinds, filter.fed)
	case ">":
		parts := make([]filterSubject, 0, 2*len(githubKinds))
		for _, kind := range githubKinds {
			subject := append(slices.Clone(filter.tokens[:githubKindToken]), kind)
			parts = append(parts, splitPart(subject, filter.fed), splitPart(append(slices.Clone(subject), ">"), filter.fed))
		}
		return parts
	}
	return []filterSubject{filter}
}

func appendAtToken(parts []filterSubject, tokens []string, at int, values []string, fed []int) []filterSubject {
	for _, value := range values {
		split := slices.Clone(tokens)
		split[at] = value
		parts = append(parts, splitPart(split, fed))
	}
	return parts
}

func splitPart(tokens []string, fed []int) filterSubject {
	return filterSubject{subject: strings.Join(tokens, "."), tokens: tokens, fed: slices.Clone(fed)}
}

// intersectTokens is the pattern that matches the subjects both a and b match, and whether any
// subject matches both.
func intersectTokens(a, b []string) ([]string, bool) {
	tokens := make([]string, 0, max(len(a), len(b)))
	for index := 0; ; index++ {
		switch {
		case index < len(a) && a[index] == ">":
			return append(tokens, b[index:]...), index < len(b)
		case index < len(b) && b[index] == ">":
			return append(tokens, a[index:]...), index < len(a)
		case index == len(a) || index == len(b):
			return tokens, len(a) == len(b)
		case a[index] == "*":
			tokens = append(tokens, b[index])
		case b[index] == "*" || a[index] == b[index]:
			tokens = append(tokens, a[index])
		default:
			return nil, false
		}
	}
}

func (s *SessionConsumers) applySettings(config *jetstream.ConsumerConfig, filters []string) {
	config.AckPolicy = jetstream.AckExplicitPolicy
	config.AckWait = s.ackWait
	config.MaxAckPending = s.maxAckPending
	config.MaxDeliver = -1
	config.InactiveThreshold = s.inactiveThreshold
	config.FilterSubject = ""
	config.FilterSubjects = filters
}

func (s *SessionConsumers) update(ctx context.Context, sessionID, name string, info *jetstream.ConsumerInfo, target consumerTarget) (bool, error) {
	filters := target.filters
	next, changed := s.updated(info.Config, filters)
	if !changed {
		return false, nil
	}
	passedOver, err := s.passedOverBy(ctx, name, info, filters, max(info.Delivered.Stream, ackFloor(info))+1)
	if err != nil {
		return false, err
	}
	s.pendingMu.Lock()
	fault := s.updateFault
	s.pendingMu.Unlock()
	if fault != nil {
		if err := fault(name); err != nil {
			return false, err
		}
	}
	if _, err := s.upsert(ctx, name, next, "update"); err != nil {
		return false, err
	}
	s.reportNarrowed(sessionID, passedOver)
	s.observeOwnFormsLeftOut(sessionID, target.leftOut)
	return true, nil
}

func (s *SessionConsumers) SetNarrowed(narrowed func(sessionID string, passedOver map[string]uint64, confirmed bool)) {
	s.narrowed = narrowed
}

func (s *SessionConsumers) reportNarrowed(sessionID string, passedOver map[string]uint64) {
	s.reportNarrowedAs(sessionID, passedOver, true)
}

func (s *SessionConsumers) reportNarrowedAs(sessionID string, passedOver map[string]uint64, confirmed bool) {
	if s.narrowed != nil && len(passedOver) > 0 {
		s.narrowed(sessionID, passedOver, confirmed)
	}
}

const deleteReadBackTimeout = 2 * time.Second

func (s *SessionConsumers) reportUnansweredDelete(ctx context.Context, sessionID, name string, passedOver map[string]uint64) {
	if s.narrowed == nil || len(passedOver) == 0 {
		return
	}
	readCtx, cancel := context.WithTimeout(ctx, deleteReadBackTimeout)
	defer cancel()
	_, err := s.info(readCtx, name)
	switch {
	case errors.Is(err, ErrSessionConsumerNotFound):
		s.reportNarrowedAs(sessionID, passedOver, true)
	case err != nil:
		s.reportNarrowedAs(sessionID, passedOver, false)
	}
}

func (s *SessionConsumers) passedOverBy(ctx context.Context, name string, info *jetstream.ConsumerInfo, filters []string, from uint64) (map[string]uint64, error) {
	if s.narrowed == nil {
		return nil, nil
	}
	kept := func(subject string) bool {
		return slices.ContainsFunc(filters, func(filter string) bool { return SubjectContains(filter, subject) })
	}
	passedOver := map[string]uint64{}
	for _, subject := range append(slices.Clone(info.Config.FilterSubjects), info.Config.FilterSubject) {
		if subject == "" || kept(subject) {
			continue
		}
		namedOnly := contracts.GithubNamedOnlyFromWildcard(subject)
		if len(namedOnly) != 0 && !slices.ContainsFunc(contracts.GithubSessionTopics(subject), func(filter string) bool {
			return !kept(filter)
		}) {
			for _, part := range namedOnly {
				if kept(part) {
					continue
				}
				pending, err := s.pendingOutsideFilters(ctx, name, part, filters, from)
				if err != nil {
					return nil, err
				}
				if pending > 0 {
					passedOver[part] = pending
				}
			}
			continue
		}
		pending, err := s.pendingOutsideFilters(ctx, name, subject, filters, from)
		if err != nil {
			return nil, err
		}
		if pending > 0 {
			passedOver[subject] = pending
		}
	}
	return passedOver, nil
}

func (s *SessionConsumers) pendingOutsideFilters(ctx context.Context, name, subject string, filters []string, from uint64) (uint64, error) {
	pending, err := s.pendingOn(ctx, name, subject, from)
	for _, filter := range filters {
		if err != nil || pending == 0 {
			break
		}
		if overlap := filterIntersection(subject, filter); overlap != "" {
			var retained uint64
			retained, err = s.pendingOn(ctx, name, overlap, from)
			pending -= min(pending, retained)
		}
	}
	return pending, err
}

func filterIntersection(a, b string) string {
	left, right := strings.Split(a, "."), strings.Split(b, ".")
	if !tokensOverlap(left, right) {
		return ""
	}
	for i := range left {
		switch {
		case left[i] == ">":
			return strings.Join(append(left[:i], right[i:]...), ".")
		case right[i] == ">":
			return strings.Join(left, ".")
		case left[i] == "*":
			left[i] = right[i]
		}
	}
	return strings.Join(left, ".")
}

const passedOverConsumerPrefix = "p-"

func (s *SessionConsumers) pendingOn(ctx context.Context, name, subject string, from uint64) (uint64, error) {
	counter := passedOverConsumerPrefix + strings.TrimPrefix(name, sessionConsumerPrefix)
	info, err := s.upsert(ctx, counter, jetstream.ConsumerConfig{
		Name:              counter,
		FilterSubject:     subject,
		DeliverPolicy:     jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:       max(from, 1),
		AckPolicy:         jetstream.AckNonePolicy,
		InactiveThreshold: time.Minute,
		MemoryStorage:     true,
	}, "create")
	if err != nil {
		if errors.Is(err, ErrRequestLostWithConnection) {
			return 0, err
		}
		s.logger.Warn("bus: the messages a session consumer's filter change passes over on a subject could not be counted",
			slog.String("consumer", name), slog.String("subject", subject), slog.String("error", err.Error()))
		return 0, nil
	}
	if _, err := s.delete(ctx, counter); err != nil {
		s.logger.Warn("bus: the consumer that counted a subject's messages was not deleted; the server removes it once it is idle",
			slog.String("consumer", counter), slog.String("error", err.Error()))
	}
	return info.NumPending, nil
}

func (s *SessionConsumers) updated(current jetstream.ConsumerConfig, filters []string) (jetstream.ConsumerConfig, bool) {
	if s.fresh != nil {
		create := s.freshConfig(current.Durable, current.Metadata[SessionIDMetadataKey], current.OptStartSeq, filters)
		return CorrectedConfig(current, create)
	}
	next := current
	s.applySettings(&next, filters)
	same := next.AckWait == current.AckWait &&
		next.MaxAckPending == current.MaxAckPending &&
		next.MaxDeliver == current.MaxDeliver &&
		next.InactiveThreshold == current.InactiveThreshold &&
		next.FilterSubject == current.FilterSubject &&
		slices.Equal(next.FilterSubjects, current.FilterSubjects)
	return next, !same
}

type consumerStart struct {
	seq       uint64
	caller    bool
	afterStop bool
	judged    *judgedEnd
}

// create creates consumer name, of session sessionID, filtering on filters and starting at stream
// sequence start.seq, which start.caller says is the caller's own start (Ensure's startSeq)
// rather than a pending one a restart left (RestartAtFloor). A sequence of 0 starts it at the floor the
// session's resume record holds (SessionResumeSubject) plus one; when the stream holds no record
// of this stream's own identity, at the stream's first sequence if the session's stored interest
// row was stopped, otherwise at the first sequence the stream holds on any of the session's own
// subjects (SessionOwnSubjects, firstOwnMessage); and when it holds none of those either, at the
// sequence after the stream's last, which delivers what the stream stores from then on, as
// DeliverNew does (Ensure).
//
// A stopped session starts at the stream's first sequence so it gets messages stored on its kept
// topics while it was away. A resume record and a message expire at the same age, so when the
// record expires, the stream no longer holds messages from before the session stopped. This rule
// can hand a session messages it already acknowledged if the server's inactivity threshold removed
// its consumer before the sweep recorded its floor and the reaper then stopped its interest row.
// This case can occur on a deployment that does not derive its threshold above the sweep's bound
// (SessionConsumerInactiveThreshold, InactiveThresholdFor). The cost is the same as for a clamped
// start: the plugin's delivery ledger drops repeat frames within 72 hours and 20,000 frames.
//
// A caller's start above 0 reads the same record, and is lowered to its floor plus one when that
// is lower and the record names the stream's own identity. A client's resume point only rises, so
// a session whose consumer was once created at a clamped start comes back with the same point
// past the stream's end, and without the record it would be clamped again, to the stream's first
// sequence, and handed again every message the stream holds on its filters, the ones it acked
// included; the record's floor is where the messages stored while it was away begin. A pending
// start reads no record: it is the floor of the consumer the restart deleted, which is newer than
// any record. A read of the record that fails, for a start of 0 or a caller's, fails the create
// (resumeFloor).
//
// Whatever its source, the start is never past the sequence after the stream's last: a start past
// the end of the read it was fixed from is held to later reads, made until one catches it up or
// the wait's bound has passed (pastStreamEnd), and is set to the last read's first sequence
// (firstStart) only when it is past that read's end too. A restart's start that its keep check
// already judged that way (start.judged) is set to the first sequence of the read that judged it,
// with no wait of its own. The read that settled the start is the one the answer's Gap, StreamID
// and LastSeq come from. A start that is not past the stream's real end is never moved. A clamped
// create reports the moved start as StartSeq, the sequence before it as AckFloor, and Clamped
// true, for which a registration is answered gap: true (cmd/listener consumerFor).
//
// The clamp's target is the stream's first sequence, as Kafka's earliest reset policy starts a
// consumer whose offset is out of range, because a client reports only sequences the server
// handed it: a start past the end says the stream's sequences went back since then, as when a
// one-copy stream lost every message, and the messages now at those sequences were stored after
// that and never handed to the session. Started at the stream's first sequence, the first message
// the consumer hands over is the first the stream holds on its filters, so none of them is
// skipped, and the session's plugin drops by identity, in its delivery ledger, any it was handed
// before, within 72 hours (DELIVERY_DUPLICATE_WINDOW_MS) and 20,000 frames
// (DELIVERY_LEDGER_LIMIT, packages/envoy-client/src/delivery-ledger.ts). A session that
// deregistered before such a loss comes back that way, with its resume point past the end and no
// record to lower it: a loss that cuts the stream below the record's floor removes the record
// too, since the stream stored it after that floor. A target of the sequence after the stream's
// last would skip every message stored between the loss and the session's next registration
// (cmd/listener TestASessionThatDeregisteredBeforeAWholeLossComesBackAtTheStreamsFirstSequence).
// A restart's start past the end comes from the same cause: a consumer whose ack floor, as the
// server reports it, is above the stream's last sequence is not kept, and its restart asks for the
// sequence after the floor ackFloor read, which this clamps to the stream's first sequence, its
// line's asked_start naming that sequence (RestartAtFloor).
//
// Once the server has confirmed the create (upsert), and only then, create logs what it did to
// the start: an INFO line for a caller's start the record lowered, naming the caller's start
// (asked_start), the record's floor (record_floor) and the stream's identity; and a WARN line for
// a start it clamped, naming the start before the clamp (asked_start), the last sequence of the
// read that settled it (stream_last_seq), the stream's identity and the start the consumer was
// created at, the stream's first sequence (consumer_start). A create that fails - the create fault
// (SetCreateFault), an error the server answered, a consumer another call created first
// (jetstream.ErrConsumerExists, which Ensure then updates) - writes neither, so each line is one
// create the server confirmed.
//
// Each own subject is one session's alone and no message can be stored there before the session id
// exists, so that start reaches back no further than the session itself and hands it what was
// stored for it before it could register: a message published while its NATS connection was down,
// one that raced its first registration, or a copy on one of its per-session forms stored before
// anything reached its agent subject. A session whose consumer was deleted and whose resume record
// still matches the stream starts at that floor plus one and is handed nothing it had acked.
func (s *SessionConsumers) create(ctx context.Context, sessionID, name string, target consumerTarget, start consumerStart) (SessionConsumerStart, error) {
	planned, err := s.planCreate(ctx, sessionID, name, target, start)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	created, err := planned.send(ctx)
	if err == nil {
		s.observeOwnFormsLeftOut(sessionID, planned.OwnFormsLeftOut)
	}
	return created, err
}

type SessionConsumerCreate struct {
	Start SessionConsumerStart
	// OwnFormsLeftOut is the own forms the planned consumer's filters leave out (OwnFormLeftOut),
	// for the caller that sends the create to observe.
	OwnFormsLeftOut []OwnFormLeftOut

	s            *SessionConsumers
	sessionID    string
	config       jetstream.ConsumerConfig
	lowered      bool
	asked, floor uint64
	recordStream string
	clamped      bool
	unclamped    uint64
	bound        sessionStreamState
}

func (s *SessionConsumers) planCreate(ctx context.Context, sessionID, name string, target consumerTarget, start consumerStart) (*SessionConsumerCreate, error) {
	var state sessionStreamState
	var err error
	if start.judged != nil {
		state = start.judged.read
	} else if state, err = s.streamState(ctx); err != nil {
		return nil, err
	}
	var floor uint64
	var recorded bool
	startSeq := start.seq
	if startSeq == 0 || start.caller {
		if floor, recorded, err = s.resumeFloor(ctx, sessionID, state.id); err != nil {
			return nil, err
		}
	}
	asked, lowered := startSeq, false
	switch {
	case startSeq > 0:
		if recorded && floor+1 < startSeq {
			startSeq, lowered = floor+1, true
		}
	case recorded:
		startSeq = floor + 1
	case start.afterStop:
		startSeq = state.firstStart()
	default:
		if startSeq, err = s.firstOwnMessage(ctx, sessionID, state.lastSeq+1); err != nil {
			return nil, err
		}
	}
	unclamped := startSeq
	bound, clamped := state, true
	if start.judged == nil || start.judged.seq != startSeq {
		if bound, clamped, err = s.pastStreamEnd(ctx, sessionID, state, startSeq); err != nil {
			return nil, err
		}
	}
	if clamped {
		startSeq = bound.firstStart()
	}
	config := jetstream.ConsumerConfig{
		Durable:       name,
		DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:   startSeq,
	}
	s.applySettings(&config, target.filters)
	answer := SessionConsumerStart{Name: name, Created: true, StartSeq: startSeq, Gap: startSeq < bound.firstSeq, Clamped: clamped, StreamID: bound.id, AckFloor: startSeq - 1, LastSeq: bound.lastSeq}
	planned := &SessionConsumerCreate{Start: answer, OwnFormsLeftOut: target.leftOut, s: s, sessionID: sessionID, config: config}
	planned.lowered, planned.asked, planned.floor, planned.recordStream = lowered, asked, floor, state.id
	planned.clamped, planned.unclamped, planned.bound = clamped, unclamped, bound
	return planned, nil
}

func (c *SessionConsumerCreate) Send(ctx context.Context) (SessionConsumerStart, error) {
	start, err := c.send(ctx)
	if err == nil {
		c.s.setPendingStart(c.Start.Name, 0)
	}
	return start, err
}

func (c *SessionConsumerCreate) send(ctx context.Context) (SessionConsumerStart, error) {
	s, name := c.s, c.Start.Name
	s.pendingMu.Lock()
	fault := s.createFault
	s.pendingMu.Unlock()
	if fault != nil {
		if err := fault(name); err != nil {
			return SessionConsumerStart{}, err
		}
	}
	info, err := s.upsert(ctx, name, c.config, "create")
	if err != nil {
		return SessionConsumerStart{}, err
	}
	if c.lowered {
		s.logger.Info("session consumer created at its resume record's floor, below the start the caller asked",
			slog.String("session_id", c.sessionID),
			slog.Uint64("asked_start", c.asked),
			slog.Uint64("record_floor", c.floor),
			slog.String("stream_id", c.recordStream))
	}
	if c.clamped {
		s.logger.Warn("session consumer start past the stream's end, created at the stream's first sequence",
			slog.String("session_id", c.sessionID),
			slog.Uint64("asked_start", c.unclamped),
			slog.Uint64("stream_last_seq", c.bound.lastSeq),
			slog.String("stream_id", c.bound.id),
			slog.Uint64("consumer_start", c.Start.StartSeq))
	}
	start := c.Start
	start.CreatedAt = info.Created
	return start, nil
}

// SessionOwnSubjects is every filter subject that carries sessionID's own messages: its agent
// subject in either form and the four per-session forms under any project or repository. Each form
// is written from its prefix, since its builder refuses the wildcards a filter holds, and the two
// envoy lanes are among them whether or not the deployed stream captures them.
func SessionOwnSubjects(sessionID string) []string {
	subjects := make([]string, 0, 6)
	subjects = append(subjects, contracts.TopicForms(contracts.LegacyAgentSubject(sessionID))...)
	return append(subjects,
		native.DispatchAgentPrefix+"*."+sessionID,
		native.GithubMergeStatePrefix+sessionID+".>",
		native.BrokerWakePrefix+sessionID,
		native.NoticePrefix+"*."+sessionID,
	)
}

func (s *SessionConsumers) firstOwnMessage(ctx context.Context, sessionID string, none uint64) (uint64, error) {
	return FirstOwnStored(sessionID, none, func(subject string) (StoredMessage, error) {
		return s.client.NextStoredMessage(ctx, subject, 1)
	})
}

// FirstOwnStored is the lowest of none and the sequences of the messages read answers for
// sessionID's own subjects (SessionOwnSubjects), each read once. A read that answers
// nats.ErrMsgNotFound adds no sequence; any other error ends it, wrapped with the subject read.
func FirstOwnStored(sessionID string, none uint64, read func(subject string) (StoredMessage, error)) (uint64, error) {
	first := none
	for _, subject := range SessionOwnSubjects(sessionID) {
		switch stored, err := read(subject); {
		case err == nil:
			first = min(first, stored.Sequence)
		case !errors.Is(err, nats.ErrMsgNotFound):
			return 0, fmt.Errorf("read %s: %w", subject, err)
		}
	}
	return first, nil
}

func consumerAPI(op, name string) string {
	return "$JS.API.CONSUMER." + op + "." + Stream + "." + name
}

type consumerResponse struct {
	jetstream.ConsumerInfo
	Error *jetstream.APIError `json:"error"`
}

func (s *SessionConsumers) upsert(ctx context.Context, name string, config jetstream.ConsumerConfig, action string) (*jetstream.ConsumerInfo, error) {
	info, err := s.client.upsertConsumer(ctx, name, config, action)
	var refused *jetstream.APIError
	if !errors.As(err, &refused) {
		return info, err
	}
	if errors.Is(refused, jetstream.ErrMaximumConsumersLimit) {
		return nil, fmt.Errorf("%w: %s session consumer %s: %w", ErrConsumerLimitReached, action, name, refused)
	}
	if refused.ErrorCode == clusterNotAvailable {
		return nil, fmt.Errorf("%w: %s session consumer %s: %w", ErrConsumerWriteUnconfirmed, action, name, refused)
	}
	return nil, fmt.Errorf("bus: %s session consumer %s: %w", action, name, refused)
}

func (s *SessionConsumers) info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	s.pendingMu.Lock()
	fault := s.infoFault
	s.pendingMu.Unlock()
	if fault != nil {
		if err := fault(name); err != nil {
			return nil, err
		}
	}
	info, err := s.client.consumerInfo(ctx, name)
	var refused *jetstream.APIError
	if !errors.As(err, &refused) {
		return info, err
	}
	if refused.ErrorCode == jetstream.JSErrCodeConsumerNotFound {
		return nil, fmt.Errorf("%w: %s", ErrSessionConsumerNotFound, name)
	}
	return nil, fmt.Errorf("bus: read session consumer %s: %w", name, refused)
}

func (c *Client) upsertConsumer(ctx context.Context, name string, config jetstream.ConsumerConfig, action string) (*jetstream.ConsumerInfo, error) {
	request := struct {
		Stream string                    `json:"stream_name"`
		Config *jetstream.ConsumerConfig `json:"config"`
		Action string                    `json:"action"`
	}{Stream: Stream, Config: &config, Action: action}
	var response consumerResponse
	if err := c.consumerRequest(ctx, consumerAPI("CREATE", name), request, &response); err != nil {
		return nil, err
	}
	if response.Error != nil {
		return nil, response.Error
	}
	return &response.ConsumerInfo, nil
}

func (c *Client) consumerInfo(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	var response consumerResponse
	if err := c.consumerRequest(ctx, consumerAPI("INFO", name), nil, &response); err != nil {
		return nil, err
	}
	if response.Error != nil {
		return nil, response.Error
	}
	return &response.ConsumerInfo, nil
}

var errDeleteUnanswered = errors.New("bus: the delete of a session consumer brought no answer")

func (s *SessionConsumers) delete(ctx context.Context, name string) (bool, error) {
	var response struct {
		Error *jetstream.APIError `json:"error"`
	}
	s.pendingMu.Lock()
	sendFault := s.deleteSendFault
	s.pendingMu.Unlock()
	var err error
	if sendFault != nil {
		err = sendFault(name)
	}
	if err == nil {
		err = s.client.consumerRequest(ctx, consumerAPI("DELETE", name), nil, &response)
		if err == nil {
			s.pendingMu.Lock()
			fault := s.deleteAnswerFault
			s.pendingMu.Unlock()
			if fault != nil {
				err = fault(name)
			}
		}
	}
	if errors.Is(err, ErrConsumerNotGranted) {
		return false, err
	}
	if err != nil {
		return false, fmt.Errorf("%w: %s: %w", errDeleteUnanswered, name, err)
	}
	if response.Error != nil {
		if response.Error.ErrorCode == jetstream.JSErrCodeConsumerNotFound {
			return false, nil
		}
		return false, fmt.Errorf("bus: delete session consumer %s: %w", name, response.Error)
	}
	return true, nil
}

func (c *Client) consumerRequest(ctx context.Context, subject string, request, response any) error {
	var data []byte
	if request != nil {
		var err error
		if data, err = json.Marshal(request); err != nil {
			return err
		}
	}
	reply, err := c.requestGated(ctx, &nats.Msg{Subject: subject, Data: data})
	if errors.Is(err, ErrPublishDenied) {
		return fmt.Errorf("%w: %w", ErrConsumerNotGranted, err)
	}
	if err != nil {
		return err
	}
	c.consumerAnswered.Store(true)
	if w, ok := ctx.Value(consumerReplyWitnessKey{}).(*consumerReplyWitness); ok {
		w.replied.Store(true)
	}
	if err := json.Unmarshal(reply.Data, response); err != nil {
		return fmt.Errorf("bus: read the answer of %s: %w", subject, err)
	}
	return nil
}
