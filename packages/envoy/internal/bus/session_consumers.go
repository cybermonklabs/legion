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
	// still holds on its own agent subject, or at the stream's first sequence if its interest row
	// was stopped (create).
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
	pending                    map[string]heldStart
	starts                     *startStore
	createFault                func(consumer string) error
	updateFault                func(consumer string) error
	deleteAnswerFault          func(consumer string) error
	deleteSendFault            func(consumer string) error
	infoFault                  func(consumer string) error
	recordFault                func(sessionID string) error
	flushEnded                 func(SessionPullFlushEnd)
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
	consumers := sessionConsumersOn(client, inactiveThreshold, logger)
	if consumers.fresh == nil {
		consumers.starts = newStartStore(consumers)
	}
	return consumers, nil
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

func (s *SessionConsumers) Close() {
	s.starts.close()
	s.client.Close()
	s.starts.awaitEnd()
}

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
	name, filters, err := sessionConsumerTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	for attempt := 0; ; attempt++ {
		info, err := s.info(ctx, name)
		if errors.Is(err, ErrSessionConsumerNotFound) {
			start := s.startFor(name, startSeq, 0, wasStopped)
			start.accepted = start.caller && start.seq > 0
			created, err := s.create(ctx, sessionID, name, filters, start)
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
		return s.updateFound(ctx, sessionID, name, info, filters)
	}
}

func (s *SessionConsumers) startFor(name string, startSeq, kept uint64, wasStopped bool) consumerStart {
	if held, ok := s.startInMemory(name); ok {
		return held.start(wasStopped)
	}
	if kept > 0 {
		return heldStart{seq: kept}.start(wasStopped)
	}
	return consumerStart{seq: startSeq, caller: true, afterStop: wasStopped}
}

type heldStart struct {
	seq     uint64
	atMost  uint64
	lastSeq uint64
	save    uint64
}

func (h heldStart) start(wasStopped bool) consumerStart {
	return consumerStart{seq: h.seq, atMost: h.atMost, afterStop: wasStopped, held: &h}
}

func (s *SessionConsumers) updateFound(ctx context.Context, sessionID, name string, info *jetstream.ConsumerInfo, filters []string) (SessionConsumerStart, error) {
	s.setPendingStart(name, 0)
	changed, err := s.update(ctx, sessionID, name, info, filters)
	return SessionConsumerStart{Name: name, CreatedAt: info.Created, StartSeq: info.Config.OptStartSeq, AckFloor: ackFloor(info), Updated: changed}.withPrior(info), err
}

func (s *SessionConsumers) Prepare(ctx context.Context, sessionID string, subjects []string, startSeq, kept uint64, wasStopped bool) (SessionConsumerStart, *SessionConsumerCreate, error) {
	if s.fresh != nil {
		start, err := s.freshEnsure(ctx, sessionID, subjects, startSeq, wasStopped)
		return start, nil, err
	}
	name, filters, err := sessionConsumerTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, nil, err
	}
	info, err := s.info(ctx, name)
	if errors.Is(err, ErrSessionConsumerNotFound) {
		create, err := s.planCreate(ctx, sessionID, name, filters, s.startFor(name, startSeq, kept, wasStopped))
		return SessionConsumerStart{}, create, err
	}
	if err != nil {
		return SessionConsumerStart{}, nil, err
	}
	start, err := s.updateFound(ctx, sessionID, name, info, filters)
	return start, nil, err
}

func (s *SessionConsumers) UpdateFilter(ctx context.Context, sessionID string, subjects []string) error {
	if s.fresh != nil {
		return s.freshUpdateFilter(ctx, sessionID, subjects)
	}
	name, filters, err := sessionConsumerTarget(sessionID, subjects)
	if err != nil {
		return err
	}
	info, err := s.info(ctx, name)
	if err != nil {
		return err
	}
	_, err = s.update(ctx, sessionID, name, info, filters)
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
	name, filters, err := sessionConsumerTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	stream := s.joinStreamRead()
	info, err := s.info(ctx, name)
	var judged *judgedEnd
	if err == nil && mayKeepAtFloor(info, dropRequests) {
		start, kept, past, keepErr := s.keepAtFloor(ctx, sessionID, name, info, filters, stream)
		if keepErr != nil || kept {
			if kept {
				s.starts.endedWell(sessionID, info.Config.OptStartSeq)
			}
			return start, keepErr
		}
		judged = past
	}
	var from consumerStart
	var passedOver map[string]uint64
	redeliver := false
	var prior *jetstream.ConsumerInfo
	switch {
	case err == nil:
		startSeq := ackFloor(info) + 1
		redeliver = info.NumAckPending > 0
		prior = info
		passedOver, err = s.passedOverBy(ctx, name, info, filters, startSeq)
		if err != nil {
			return SessionConsumerStart{}, err
		}
		held, err := s.saveStart(ctx, sessionID, name, info, startSeq, stream, judged)
		if err != nil {
			return SessionConsumerStart{}, err
		}
		from = consumerStart{seq: held.seq, atMost: held.atMost, judged: judged, deleted: true}
		var release context.CancelFunc
		ctx, release = untilOwnDeadline(ctx, s.client.ownClock())
		defer release()
		if _, err := s.delete(ctx, name); err != nil {
			if errors.Is(err, errDeleteUnanswered) {
				s.starts.doubt(sessionID)
				s.reportUnansweredDelete(ctx, sessionID, name, passedOver)
			}
			return SessionConsumerStart{}, err
		}
		s.reportNarrowed(sessionID, passedOver)
	case errors.Is(err, ErrSessionConsumerNotFound):
		held, ok := s.startInMemory(name)
		if !ok {
			return SessionConsumerStart{}, err
		}
		from = held.start(false)
	default:
		return SessionConsumerStart{}, err
	}
	start, err := s.create(ctx, sessionID, name, filters, from)
	if err != nil {
		if errors.Is(err, jetstream.ErrConsumerExists) {
			s.starts.doubt(sessionID)
		}
		return SessionConsumerStart{}, err
	}
	s.setPendingStart(name, 0)
	s.starts.endedWell(sessionID, start.StartSeq)
	start.Redeliver = redeliver
	if prior != nil {
		start = start.withPrior(prior)
	}
	return start, nil
}

func (s *SessionConsumers) saveStart(ctx context.Context, sessionID, name string, info *jetstream.ConsumerInfo, startSeq uint64, stream *streamRead, judged *judgedEnd) (heldStart, error) {
	var state sessionStreamState
	past := judged != nil
	if past {
		state = judged.read
	} else {
		var err error
		if state, err = stream.wait(ctx); err != nil {
			return heldStart{}, err
		}
		if state, past, err = s.pastStreamEnd(ctx, sessionID, state, startSeq); err != nil {
			return heldStart{}, err
		}
	}
	saved := savedStart{Start: startSeq, StreamID: state.id, LastSeq: state.lastSeq}
	if past {
		saved.Start = state.firstStart()
	}
	held := heldStart{seq: startSeq, atMost: saved.Start, lastSeq: state.lastSeq}
	s.holdStart(name, held)
	var err error
	held.atMost, held.save, err = s.starts.save(ctx, sessionID, info.Created, saved)
	s.holdStart(name, held)
	return held, err
}

func untilOwnDeadline(ctx context.Context, clk clock.Clock) (context.Context, context.CancelFunc) {
	own, cancel := context.WithCancel(context.WithoutCancel(ctx))
	if deadline, ok := ctx.Deadline(); ok {
		own, _ = clk.WithDeadline(own, deadline)
	}
	stop := context.AfterFunc(ctx, func() {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			cancel()
		}
	})
	return own, func() {
		stop()
		cancel()
	}
}

func (s *SessionConsumers) keepAtFloor(ctx context.Context, sessionID, name string, info *jetstream.ConsumerInfo, filters []string, stream *streamRead) (SessionConsumerStart, bool, *judgedEnd, error) {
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
	if _, err := s.update(ctx, sessionID, name, info, filters); err != nil {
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
// pending start, or the floor of a newer resume record where that is lower, for a missing consumer
// whose start this call dropped (recordDroppedStart); and
// where that floor is past the stream's end, which a consumer an earlier build created there holds
// and one a one-copy stream's whole loss left unreconciled holds too, it is recorded and answered
// as the sequence before the stream's first instead (recordResumeFloor), which is the stream's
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
	floor, err := s.recordResumeFloor(ctx, sessionID, ackFloor(info), math.MaxUint64, listed == nil)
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
	held, ok := s.startInMemory(name)
	if !ok {
		return 0, nil
	}
	state, err := s.streamState(ctx)
	if err != nil {
		return 0, err
	}
	atMost := uint64(math.MaxUint64)
	if held.atMost > 0 {
		atMost = held.atMost - 1
	}
	record, recorded, err := s.resumeRecordAtOnce(ctx, sessionID, state.id)
	if err != nil && ctx.Err() != nil {
		return 0, err
	}
	if recorded && record.sequence > held.lastSeq {
		atMost = min(atMost, record.Floor)
	}
	floor, err := s.recordResumeFloor(ctx, sessionID, held.seq-1, atMost, false)
	if err != nil {
		return 0, err
	}
	s.setPendingStart(name, 0)
	return floor, nil
}

func (s *SessionConsumers) resumeRecordAtOnce(ctx context.Context, sessionID, streamID string) (storedResumeRecord, bool, error) {
	ctx, cancel := s.client.ownClock().WithTimeout(ctx, savedStartAnswerWait)
	defer cancel()
	return s.resumeRecord(ctx, sessionID, streamID)
}

func (s *SessionConsumers) startInMemory(name string) (heldStart, bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	held, ok := s.pending[name]
	return held, ok
}

func (s *SessionConsumers) holdStart(name string, held heldStart) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.pending == nil {
		s.pending = map[string]heldStart{}
	}
	s.pending[name] = held
}

func (s *SessionConsumers) pendingStart(name string) (uint64, bool) {
	held, ok := s.startInMemory(name)
	return held.seq, ok
}

func (s *SessionConsumers) setPendingStart(name string, start uint64) {
	if start > 0 {
		s.holdStart(name, heldStart{seq: start, lastSeq: math.MaxUint64})
		return
	}
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	delete(s.pending, name)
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
	name, filters, err := sessionConsumerTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, false, err
	}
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

func sessionConsumerTarget(sessionID string, subjects []string) (string, []string, error) {
	name, err := sessionConsumerNameOf(sessionID)
	if err != nil {
		return "", nil, err
	}
	filters := SessionConsumerFilters(subjects)
	if len(filters) == 0 {
		return "", nil, fmt.Errorf("bus: no filter subject for the consumer of session %q", sessionID)
	}
	return name, filters, nil
}

func SessionConsumerFilters(subjects []string) []string {
	forms, _ := sessionConsumerForms(subjects, false)
	return ReduceFilterSubjects(forms)
}

type ReducedSessionFilter struct {
	Subject string
	Fed     []string
}

func SessionConsumerReduction(subjects []string) []ReducedSessionFilter {
	forms, fedBy := sessionConsumerForms(subjects, true)
	if len(forms) == 0 {
		return nil
	}
	reduced := reduceFilters(forms, fedBy)
	filters := make([]ReducedSessionFilter, len(reduced))
	for index, filter := range reduced {
		slices.Sort(filter.fed)
		fed := slices.Compact(filter.fed)
		names := make([]string, len(fed))
		for at, subject := range fed {
			names[at] = subjects[subject]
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

func (s *SessionConsumers) applySettings(config *jetstream.ConsumerConfig, filters []string) {
	config.AckPolicy = jetstream.AckExplicitPolicy
	config.AckWait = s.ackWait
	config.MaxAckPending = s.maxAckPending
	config.MaxDeliver = -1
	config.InactiveThreshold = s.inactiveThreshold
	config.FilterSubject = ""
	config.FilterSubjects = filters
}

func (s *SessionConsumers) update(ctx context.Context, sessionID, name string, info *jetstream.ConsumerInfo, filters []string) (bool, error) {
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
		pending, err := s.pendingOn(ctx, name, subject, from)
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
	seq, atMost uint64
	caller      bool
	accepted    bool
	afterStop   bool
	deleted     bool
	judged      *judgedEnd
	held        *heldStart
}

func (s *SessionConsumers) goesOnWithoutStore(sessionID string, start consumerStart, unknown int) bool {
	return start.accepted || start.held != nil && (unknown >= savedStartGivesWayAt || !s.starts.confirms(sessionID, start.held.save))
}

// create creates consumer name, of session sessionID, filtering on filters and starting at stream
// sequence start.seq, which start.caller says is the caller's own start (Ensure's startSeq)
// rather than a pending one a restart left (RestartAtFloor). A sequence of 0 starts it at the floor the
// session's resume record holds (SessionResumeSubject) plus one; when the stream holds no record
// of this stream's own identity, at the stream's first sequence if the session's stored interest
// row was stopped, otherwise at the first sequence the stream holds on the session's own agent
// subject in either form (firstOwnMessage); and when it holds none of those either, at the sequence
// after the stream's last, which delivers what the stream stores from then on, as DeliverNew does
// (Ensure).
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
// start is lowered only by a record stored after it was taken, since an older one stands below the
// floor of the consumer the restart deleted. A read of the record that fails, for a start of 0 or a
// caller's, fails the create (resumeFloor).
//
// Last, the lowest start that a relay restart of any listener saved for the session lowers the one
// so worked out, and none raises it (lowestSavedStart). The create after a restart's own delete
// reads none.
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
// the start: an INFO line for a start the record lowered, a caller's or one from memory, naming
// that start (asked_start), the record's floor (record_floor) and the stream's identity; an INFO
// line for a start that a saved one lowered, naming the start before both (asked_start) and the
// saved one (saved_start); and a WARN line for a start it clamped, naming the start before the clamp (asked_start), the last sequence of the
// read that settled it (stream_last_seq), the stream's identity and the start the consumer was
// created at, the stream's first sequence (consumer_start). A create that fails - the create fault
// (SetCreateFault), an error the server answered, a consumer another call created first
// (jetstream.ErrConsumerExists, which Ensure then updates) - writes none, so each line is one
// create the server confirmed.
//
// An agent subject is one session's alone and no message can be stored there before the session id
// exists, so that start reaches back no further than the session itself and hands it what was
// stored for it before it could register - a message published while its NATS connection was down,
// or one that raced its first registration - which is what sjawhar/legion#2720's sweep delivered
// before this release removed the sweep (dispatch://INFRA-771). A session whose consumer was
// deleted and whose resume record still matches the stream starts at that floor plus one and is
// handed nothing it had acked.
func (s *SessionConsumers) create(ctx context.Context, sessionID, name string, filters []string, start consumerStart) (SessionConsumerStart, error) {
	planned, err := s.planCreate(ctx, sessionID, name, filters, start)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	return planned.send(ctx)
}

type SessionConsumerCreate struct {
	Start SessionConsumerStart

	s            *SessionConsumers
	sessionID    string
	config       jetstream.ConsumerConfig
	lowered      bool
	saved        uint64
	asked, floor uint64
	recordStream string
	clamped      bool
	unclamped    uint64
	bound        sessionStreamState
}

func (s *SessionConsumers) planCreate(ctx context.Context, sessionID, name string, filters []string, start consumerStart) (*SessionConsumerCreate, error) {
	var state sessionStreamState
	var err error
	if start.judged != nil {
		state = start.judged.read
	} else if state, err = s.streamState(ctx); err != nil {
		return nil, err
	}
	reads := ctx
	if start.held != nil && !s.starts.confirms(sessionID, start.held.save) {
		var end context.CancelFunc
		reads, end = s.halfOfTheTimeLeft(ctx)
		defer end()
	}
	record, recorded, err := s.resumeRecordFor(ctx, reads, sessionID, state.id, start)
	if err != nil {
		return nil, err
	}
	floor, startSeq := record.Floor, start.seq
	asked, lowered := startSeq, false
	switch {
	case startSeq > 0:
		if recorded && floor+1 < startSeq && (start.held == nil || record.sequence > start.held.lastSeq) {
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
	if start.atMost > 0 {
		startSeq = min(startSeq, start.atMost)
	}
	saved, err := s.lowestSavedStart(ctx, reads, sessionID, state.id, start, record)
	if err != nil {
		return nil, err
	}
	if saved >= startSeq {
		saved = 0
	} else if saved > 0 {
		startSeq = saved
	}
	config := jetstream.ConsumerConfig{
		Durable:       name,
		DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:   startSeq,
	}
	s.applySettings(&config, filters)
	answer := SessionConsumerStart{Name: name, Created: true, StartSeq: startSeq, Gap: startSeq < bound.firstSeq, Clamped: clamped, StreamID: bound.id, AckFloor: startSeq - 1, LastSeq: bound.lastSeq}
	planned := &SessionConsumerCreate{Start: answer, s: s, sessionID: sessionID, config: config}
	planned.lowered, planned.asked, planned.floor, planned.recordStream = lowered, asked, floor, state.id
	planned.saved = saved
	planned.clamped, planned.unclamped, planned.bound = clamped, unclamped, bound
	return planned, nil
}

func (s *SessionConsumers) halfOfTheTimeLeft(ctx context.Context) (context.Context, context.CancelFunc) {
	clk := s.client.ownClock()
	if deadline, ok := ctx.Deadline(); ok {
		return clk.WithTimeout(ctx, deadline.Sub(clk.Now())/2)
	}
	return context.WithCancel(ctx)
}

func (s *SessionConsumers) resumeRecordFor(ctx, reads context.Context, sessionID, streamID string, start consumerStart) (storedResumeRecord, bool, error) {
	if start.held == nil {
		if start.seq > 0 && !start.caller {
			return storedResumeRecord{}, false, nil
		}
		return s.resumeRecord(ctx, sessionID, streamID)
	}
	record, recorded, err := s.resumeRecordAtOnce(reads, sessionID, streamID)
	if err == nil {
		return record, recorded, nil
	}
	if ctx.Err() != nil || !s.goesOnWithoutStore(sessionID, start, s.starts.countUnknown(ctx, sessionID)) {
		return storedResumeRecord{}, false, err
	}
	s.logger.Warn("a session consumer's create goes on from its start in memory: the session's resume record could not be read",
		slog.String("session_id", sessionID), slog.Uint64("start", start.seq), slog.String("error", err.Error()))
	return storedResumeRecord{}, false, nil
}

func (s *SessionConsumers) lowestSavedStart(ctx, reads context.Context, sessionID, streamID string, start consumerStart, record storedResumeRecord) (uint64, error) {
	if start.deleted {
		return 0, nil
	}
	starts, unknown, err := s.starts.read(reads, sessionID, streamID, start.accepted || start.held != nil)
	if err != nil {
		if ctx.Err() != nil || !s.goesOnWithoutStore(sessionID, start, unknown) {
			return 0, err
		}
		s.logger.Warn("a session consumer's create goes on without the saved starts of its session: the store of saved starts gave no usable answer",
			slog.String("session_id", sessionID), slog.Uint64("start", start.seq), slog.String("error", err.Error()))
		return 0, nil
	}
	var lowest uint64
	for _, saved := range starts {
		if record.ConsumerRead && record.sequence > saved.LastSeq {
			continue
		}
		if lowest == 0 || saved.Start < lowest {
			lowest = saved.Start
		}
	}
	return lowest, nil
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
	if c.saved > 0 {
		s.logger.Info("session consumer created at the start that a relay restart saved, below the start it would have had",
			slog.String("session_id", c.sessionID),
			slog.Uint64("asked_start", c.asked),
			slog.Uint64("saved_start", c.saved),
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

func (s *SessionConsumers) firstOwnMessage(ctx context.Context, sessionID string, none uint64) (uint64, error) {
	first := none
	for _, subject := range contracts.TopicForms(contracts.LegacyAgentSubject(sessionID)) {
		switch stored, err := s.client.NextStoredMessage(ctx, subject, 1); {
		case err == nil:
			first = min(first, stored.Sequence)
		case !errors.Is(err, nats.ErrMsgNotFound):
			return 0, err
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
