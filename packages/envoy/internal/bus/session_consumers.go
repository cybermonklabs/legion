package bus

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/eventline"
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
	// SessionConsumerCallTimeout is how long one call on a session consumer waits for the server's
	// answer. The server weighs every two filters of a consumer at each write of it, whichever
	// setting the write changes, so a write of the longest filter list takes seconds.
	// nats-server takes about 3.1 seconds for the longest list that the tests hold, 4,806 filters.
	//
	// With a wait of 2 seconds, each restart of such a session that has a message awaiting an
	// acknowledgement would fail on its second update, and the session would receive nothing. The
	// same still happens while nats-server takes longer than about 5 seconds for one update: each
	// restart fails, and the relay tries again until an update is answered in its time. The
	// session's messages wait in the stream meanwhile, unacknowledged, so this holds them back and
	// loses none that the stream still keeps.
	SessionConsumerCallTimeout = 5 * time.Second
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

// ErrSessionConsumerCreating refuses the create of a session's consumer while an earlier one that
// brought no answer can still be made (SessionConsumers.CreateUnderWay). Nothing was sent.
var ErrSessionConsumerCreating = errors.New("bus: an earlier create of the session consumer brought no answer and can still be made, so no second one is sent")

const unansweredCreateSettles = 60 * time.Second

const clusterNotAvailable jetstream.ErrorCode = 10008

var ErrSessionConsumerNotFound = errors.New("bus: no session consumer")

// ErrSessionConsumerUnsettled is an ErrSessionConsumerNotFound that does not say that the session has no
// consumer: another process changed the session's record while the consumer that it named was read, or
// the record could not be read again to tell.
var ErrSessionConsumerUnsettled = fmt.Errorf("%w, by a record that is not settled", ErrSessionConsumerNotFound)

var ErrNoSessionConsumerName = errors.New("bus: a session id no consumer can be named after")

// UnconfirmedCreateError is the error of a restart that has a new consumer for its session and cannot
// use its start: it adopted the consumer and could not give it the restart's filter, or OnItsStream
// refused the start. The consumer exists whatever the cause, so the caller keeps what Start says of it,
// and pulls nothing on Start: the next restart reads the consumer and the stream again.
type UnconfirmedCreateError struct {
	Start SessionConsumerStart
	cause error
}

func (e *UnconfirmedCreateError) Error() string {
	return fmt.Sprintf("bus: created session consumer %s, and its start is unconfirmed: %v", e.Start.Name, e.cause)
}

func (e *UnconfirmedCreateError) Unwrap() error { return e.cause }

// ErrStreamUnconfirmed is an UnconfirmedCreateError's cause where the start names no stream, as that of
// a consumer whose create was never answered does, or where the consumer starts past the end of the
// stream that it stands on, which is not the one the start names.
var ErrStreamUnconfirmed = errors.New("bus: a created session consumer's stream is not the one its start names")

var ErrNoStreamID = errors.New("bus: the stream carries no " + StreamIDMetadataKey + " metadata")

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

// nats-server can still make a filter update that got no answer, so the listener remembers that
// update's list for the consumer, and until it forgets the list the next registration, filter write
// or restart that keeps the consumer sends its own update, even where the consumer already shows
// its plan. nats-server starts on the updates of all connections in the order it received them, but
// it checks several at a time and makes each one when its check ends, so it can make a short list
// before a longer one that it received first.
//
// The reads of the stream's state are shared (streamState): a hub that does not answer is asked for
// four stream reads a second for all sessions together, which share them.
type SessionConsumers struct {
	sessionTestHooks
	consumersPullObserver

	client                     *Client
	ackWait                    time.Duration
	inactiveThreshold          time.Duration
	maxAckPending              int
	pullExpires, pullHeartbeat time.Duration
	pullStall                  time.Duration
	pullClock                  clock.Clock
	logger                     *slog.Logger
	pendingMu                  sync.Mutex
	pending                    map[string]uint64
	restartRecords             map[string]restartRecord
	pendingPastEnd             map[string]bool
	untoldGaps                 map[string]bool
	creating                   map[string]sentCreate
	pendingRead                map[string]ConsumerRead
	promised                   func(ctx context.Context, sessionID string, read ConsumerRead) (uint64, error)
	unansweredFilters          map[string]unansweredFilter
	handedOut                  map[string]handedOut
	stays                      map[string]uint64
	returned                   func(sessionID string) SessionReturn
	narrowed                   func(sessionID string, dropped []string, confirmed bool)
	owed                       func(ctx context.Context, sessionID, streamID string, from uint64) (uint64, error)

	streamMu      sync.Mutex
	streamNext    *streamRead
	streamReading bool
	pastEndWait   time.Duration
	endsMu        sync.Mutex
	ends          map[endOf]sessionEnd

	fresh *freshSessions
}

func ConnectSessionConsumers(urls []string, inactiveThreshold time.Duration, logger *slog.Logger, options ...ConnectOption) (*SessionConsumers, error) {
	client, err := Connect(urls, append([]ConnectOption{WithName("envoy-session-consumers"), withLossAtOnce()}, options...)...)
	if err != nil {
		return nil, err
	}
	if err := natsversion.ConnectedListenerRefusal(context.Background(), client.Connection()); err != nil {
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

// PullExpires is how long the server holds a pull request.
func (s *SessionConsumers) PullExpires() time.Duration { return s.pullExpires }

func (s *SessionConsumers) SetAckWait(wait time.Duration) { s.ackWait = wait }

func (s *SessionConsumers) SetPullStall(stall time.Duration) { s.pullStall = stall }

func (s *SessionConsumers) SetMaxAckPending(n int) { s.maxAckPending = n }

// MaxAckPending is how many of a session's messages can be delivered and not yet acknowledged at once.
func (s *SessionConsumers) MaxAckPending() int { return s.maxAckPending }

func (s *SessionConsumers) Drain(timeout time.Duration) error { return s.client.Drain(timeout) }

func (s *SessionConsumers) Publish(ctx context.Context, msg *nats.Msg, bound ConsumerBound) error {
	if err := s.client.checkSend(msg); err != nil {
		return err
	}
	if err := s.client.ensureConnWithContext(ctx); err != nil {
		return err
	}
	if bound != nil && bound() <= 0 {
		return ErrSessionConsumerBound
	}
	return s.client.refused(s.client.Connection().PublishMsg(msg), msg)
}

func (s *SessionConsumers) NewInbox() string { return s.client.Connection().NewInbox() }

func (s *SessionConsumers) SubscribeReplies(subject string, handler nats.MsgHandler) error {
	_, err := s.client.SubscribeAccepted(context.Background(), s.client.Connection, subject, func() (*nats.Subscription, error) {
		return s.client.SubscribeCore(subject, handler)
	})
	return err
}

// ReadDelivered returns once every message the server had delivered to the connection when it was
// called has been read and handed to its subscription's handler, and that handler has returned:
// a reply to a relay frame that reached the connection while its process was not scheduled is
// then handled, not left behind a decision made on the process's clock. A flush's round trip has
// the client read everything the server sent before its PONG, and a barrier (nats.Conn.Barrier)
// waits for every asynchronous subscription of the connection to handle what it had queued
// before it. A connection that is not connected skips the flush, since nothing more reaches it
// until it is back, and still waits for what it holds. A link that drops while the flush waits
// does the same: nats.go answers that flush nats.ErrConnectionClosed, since its read loop clears
// the pending flushes at the drop (processOpErr in v1.55.0), and reconnects the same connection,
// whose subscriptions still hold what it read before the drop, so the read goes on to the barrier.
// A flush that failed otherwise, or once ctx had ended, is the read's answer. A closed connection's
// barrier answers nats.ErrConnectionClosed, which is returned.
//
// It returns ctx's error once ctx ends, whatever nats.go is doing then. Each step of the read (the
// status read, the flush's PING and the barrier's queueing) waits for nats.go's connection lock,
// which nats.go holds through a reconnect's dial and handshake, so the read runs on a goroutine of
// its own and is waited for within ctx (Bounded): a relay's pause or hand-back (cmd/listener
// readReplies) waits no longer than the bound it gives the read. A read left running ends once
// nats.go lets the lock go, at its flush, which then finds ctx ended, or at its wait for the
// barrier, and changes nothing. ctx must carry a deadline: nats.go refuses a flush under a ctx
// with none (nats.ErrNoDeadlineContext), and the read then answers that error.
func (s *SessionConsumers) ReadDelivered(ctx context.Context) error {
	_, _, err := Bounded(ctx, nil, func() (struct{}, error) { return struct{}{}, s.readDelivered(ctx) })
	return err
}

func (s *SessionConsumers) readDelivered(ctx context.Context) error {
	conn := s.client.Connection()
	if conn.IsConnected() {
		err := conn.FlushWithContext(ctx)
		if err != nil && (ctx.Err() != nil || !errors.Is(err, nats.ErrConnectionClosed)) {
			return err
		}
	}
	handled := make(chan struct{})
	if err := conn.Barrier(func() { close(handled) }); err != nil {
		return err
	}
	s.afterBarrierQueuedForTest()
	select {
	case <-handled:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Flush waits for the connection's server to process the messages sent before it. It returns ctx's
// error once ctx ends, also while nats.go holds its connection lock through a reconnect's dial and
// handshake, since the flush runs on a goroutine of its own and is waited for within ctx (Bounded).
// ctx must carry a deadline: nats.go refuses a flush under a ctx with none
// (nats.ErrNoDeadlineContext), and Flush then answers that error.
func (s *SessionConsumers) Flush(ctx context.Context) error {
	_, _, err := Bounded(ctx, nil, func() (struct{}, error) { return struct{}{}, s.client.Connection().FlushWithContext(ctx) })
	return err
}

// SessionConsumerStart is the consumer that a call leaves a session with. Created says that the call
// made it, as the answer to the call's own create showed. With Adopted, only a read of the consumer
// showed it, so another call can have made it, and a filter update of that call that got no answer can
// still change it.
//
// HandedOut is the last sequence that an earlier consumer of the same name can have handed out, and 0
// where this one has no word of any. So it is after a clamped start too: the stream then holds other
// messages at those sequences.
type SessionConsumerStart struct {
	Name           string
	CreatedAt      time.Time
	Created        bool
	MadeAgain      bool
	Adopted        bool
	Updated        bool
	StartSeq       uint64
	Gap            bool
	Clamped        bool
	StreamID       string
	AckFloor       uint64
	Redeliver      bool
	FirstSeq       uint64
	Requeued       int
	Unsettled      bool
	LastSeq        uint64
	PriorDelivered uint64
	PriorCreated   time.Time
	PriorSent      uint64
	HandedOut      uint64
	LostDelivered  uint64
	Position       SessionPosition
	Unplaced       bool
	Steps          []SessionConsumerStep

	readFloor uint64
}

// GapFloor is the floor that Gap was judged from. Where a restart keeps a consumer that was made again
// meanwhile, it is the floor of the consumer before that one, whose messages the session was owed: the
// one that the restart read first or, after a gain, the one on the list. AckFloor is the new consumer's
// own. Everywhere else the two are the same, also once OnItsStream has moved such a start to another
// stream, where the first consumer's floor names other messages.
func (start SessionConsumerStart) GapFloor() uint64 {
	if start.MadeAgain {
		return start.readFloor
	}
	return start.AckFloor
}

func (start SessionConsumerStart) withPrior(info *jetstream.ConsumerInfo) SessionConsumerStart {
	start.PriorDelivered, start.PriorCreated, start.PriorSent = info.Delivered.Stream, info.Created, info.Delivered.Consumer
	start.Position = sessionPositionOf(start.StreamID, info)
	return start
}

// HandedOutBefore reports whether msg can have been handed out before the delivery that it is. An acknowledgement of an
// earlier one can then still be on its way, and the server takes it for the message, also where that delivery was of an
// earlier consumer of the same name.
func (start SessionConsumerStart) HandedOutBefore(msg SessionMessage) bool {
	return msg.Delivered > 1 || msg.StreamSeq <= start.HandedOut
}

// handedOutMetadataKey is where the create of a consumer keeps HandedOut, so that each later start of it reads it too.
const handedOutMetadataKey = "envoy.handed_out"

func handedOutBefore(info *jetstream.ConsumerInfo) uint64 {
	through, _ := strconv.ParseUint(info.Config.Metadata[handedOutMetadataKey], 10, 64)
	return through
}

// handedOut is what a consumer, or an earlier one of its name, can have handed out by the time it is deleted: the
// messages up to last. Where waits is set, a pull waited and no message did, so that pull can be handed each one that is
// stored until then. stay is the number of the stay that this consumer serves.
type handedOut struct {
	last  uint64
	waits bool
	stay  uint64
}

func handedOutOfConsumer(info *jetstream.ConsumerInfo) handedOut {
	return handedOut{last: max(info.Delivered.Stream, handedOutBefore(info)), waits: info.NumWaiting > 0 && info.NumPending == 0, stay: ConsumerStay(info)}
}

// through is the last sequence of those messages where the server names end as the stream's last. It can be past end:
// NATS can name an old end, before a message that was handed out.
func (h handedOut) through(end uint64) uint64 {
	if h.waits {
		return max(h.last, end)
	}
	return h.last
}

func (s *SessionConsumers) Ensure(ctx context.Context, sessionID string, subjects []string, startSeq uint64) (SessionConsumerStart, error) {
	return s.ensureNoting(ctx, sessionID, subjects, startSeq, false)
}

// EnsureNoLater is Ensure for a session that is owed every message from startSeq on. A consumer that
// it finds with a later start, such as one that a relay's restart made, is made again at startSeq,
// and is left alone while a create is under way (ErrSessionConsumerCreating). A startSeq of 0 keeps
// each consumer, and one from before the session's stay counts as the first message of the stay
// (SetReturns). The fresh naming mode gives each consumer a name of its own, so there it is Ensure.
func (s *SessionConsumers) EnsureNoLater(ctx context.Context, sessionID string, subjects []string, startSeq uint64) (SessionConsumerStart, error) {
	return s.ensureNoting(ctx, sessionID, subjects, startSeq, startSeq > 0)
}

func (s *SessionConsumers) ensureNoting(ctx context.Context, sessionID string, subjects []string, startSeq uint64, noLater bool) (SessionConsumerStart, error) {
	ctx, taken := withConsumerSteps(ctx)
	start, err := s.ensure(ctx, sessionID, subjects, startSeq, AtOwnStart, noLater)
	start.Steps = taken.steps
	return start, err
}

// EnsurePlaced is Ensure for a session whose place can be lost: it creates a missing consumer only at a
// place that the session's note or this process holds, and else answers ErrPlaceUnknown.
func (s *SessionConsumers) EnsurePlaced(ctx context.Context, sessionID string, subjects []string) (SessionConsumerStart, error) {
	ctx, taken := withConsumerSteps(ctx)
	start, err := s.ensure(ctx, sessionID, subjects, 0, NotCreated, false)
	start.Steps = taken.steps
	return start, err
}

func (s *SessionConsumers) ensure(ctx context.Context, sessionID string, subjects []string, startSeq uint64, unplaced Unplaced, noLater bool) (SessionConsumerStart, error) {
	if s.fresh != nil {
		return s.freshEnsure(ctx, sessionID, subjects, startSeq, false, s.returnOf(sessionID).placeWithout(unplaced, NotCreated))
	}
	name, filters, err := sessionConsumerTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	back := s.beginStay(sessionID)
	for attempt := 0; ; attempt++ {
		info, err := s.infoOfStay(ctx, sessionID, name, back)
		if errors.Is(err, ErrSessionConsumerNotFound) {
			start, err := s.startFor(ctx, sessionID, name, startSeq, false)
			s.stepMissing(ctx, name)
			if err != nil {
				return SessionConsumerStart{}, err
			}
			start.unplaced = back.placeWithout(unplaced, NotCreated)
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
		stepFound(ctx, info)
		if noLater && back.Stay != 0 && info.Config.OptStartSeq > startSeq {
			state, err := s.streamState(ctx)
			if err != nil {
				return SessionConsumerStart{}, err
			}
			startSeq = back.NotBefore(state.id, startSeq)
		}
		if !noLater || info.Config.OptStartSeq <= startSeq {
			return s.updateFound(ctx, sessionID, name, info, filters)
		}
		if _, underWay := s.createUnderWay(name); underWay {
			return SessionConsumerStart{}, fmt.Errorf("%w: %s", ErrSessionConsumerCreating, name)
		}
		s.logger.Info("session consumer starts later than the session is owed, so it is made again",
			slog.String("session_id", sessionID),
			slog.String("consumer", name),
			slog.Uint64("found_start", info.Config.OptStartSeq),
			slog.Uint64("asked_start", startSeq))
		again, err := s.makeAgain(ctx, sessionID, name, filters, info, ConsumerRead{Created: info.Created, At: info.TimeStamp}, recreateStartsLater, consumerStart{seq: startSeq})
		if attempt == 0 && (movedSinceRead(err) || errors.Is(err, jetstream.ErrConsumerExists)) {
			continue
		}
		return again, err
	}
}

func (s *SessionConsumers) startFor(ctx context.Context, sessionID, name string, startSeq uint64, wasStopped bool) (consumerStart, error) {
	start := consumerStart{seq: startSeq, caller: true, afterStop: wasStopped}
	pending, ok, err := s.latestPendingStart(ctx, sessionID, name)
	if err != nil {
		return consumerStart{}, err
	}
	if ok {
		if pastEnd := s.isPendingPastEnd(name); pastEnd || start.seq == 0 || pending <= start.seq {
			start.seq, start.caller, start.pastEnd = pending, false, pastEnd
		}
	}
	return start, nil
}

// A resume record from after the read that the pending start came from ends that start: another
// listener wrote it, and it knows what the session confirmed there. The record that the failed restart
// wrote itself can be later than that read too, and ends nothing.
func (s *SessionConsumers) latestPendingStart(ctx context.Context, sessionID, name string) (uint64, bool, error) {
	pending, ok := s.pendingStart(name)
	if !ok {
		return 0, false, nil
	}
	last, err := s.client.LastStoredMessage(ctx, SessionResumeSubject(sessionID))
	if errors.Is(err, nats.ErrMsgNotFound) {
		return pending, true, nil
	}
	var record SessionResumeRecord
	if err == nil {
		err = json.Unmarshal(last.Data, &record)
	}
	if err != nil {
		return 0, false, fmt.Errorf("bus: read the resume record of session %q: %w", sessionID, err)
	}
	s.pendingMu.Lock()
	read, own := s.pendingRead[name], s.restartRecords[name]
	s.pendingMu.Unlock()
	if last.Time.After(read.At) && (record.Restart == "" || record.Restart != own.mark) {
		s.setPendingStart(name, 0)
		return 0, false, nil
	}
	return pending, true, nil
}

func (s *SessionConsumers) updateFound(ctx context.Context, sessionID, name string, info *jetstream.ConsumerInfo, filters []string) (SessionConsumerStart, error) {
	landed := s.isPendingPastEnd(name) && s.forgetFormerEnd(sessionID, info.Created)
	s.setPendingStart(name, 0)
	s.takeBackRestartRecord(ctx, sessionID, name)
	updated, err := s.update(ctx, sessionID, name, info, filters)
	return SessionConsumerStart{Name: name, CreatedAt: info.Created, StartSeq: info.Config.OptStartSeq, AckFloor: ackFloor(info), Updated: updated.info != nil, Clamped: landed}.withPrior(info), err
}

// PrepareAt sets the filter of the session's consumer, or plans the create of one that is missing, for the
// caller to send. unplaced is the caller's rule for a session that has no consumer and no place. A
// consumer whose create failed without a place, and that the stream holds all the same, answers Unplaced
// once: no caller has told its session of the gap.
func (s *SessionConsumers) PrepareAt(ctx context.Context, sessionID string, subjects []string, startSeq uint64, wasStopped bool, unplaced Unplaced) (SessionConsumerStart, *SessionConsumerCreate, error) {
	ctx, taken := withConsumerSteps(ctx)
	start, create, err := s.prepareAt(ctx, sessionID, subjects, startSeq, wasStopped, unplaced)
	start.Steps = taken.steps
	if err == nil && create == nil && s.untoldGap(sessionID) {
		start.Unplaced = true
		s.setUntoldGap(sessionID, false)
	}
	return start, create, err
}

func (s *SessionConsumers) prepareAt(ctx context.Context, sessionID string, subjects []string, startSeq uint64, wasStopped bool, unplaced Unplaced) (SessionConsumerStart, *SessionConsumerCreate, error) {
	if s.fresh != nil {
		start, err := s.freshEnsure(ctx, sessionID, subjects, startSeq, wasStopped, s.returnOf(sessionID).placeWithout(unplaced, AtOldestKept))
		return start, nil, err
	}
	name, filters, err := sessionConsumerTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, nil, err
	}
	back := s.beginStay(sessionID)
	info, err := s.infoOfStay(ctx, sessionID, name, back)
	if errors.Is(err, ErrSessionConsumerNotFound) {
		start, err := s.startFor(ctx, sessionID, name, startSeq, wasStopped)
		s.stepMissing(ctx, name)
		if err != nil {
			return SessionConsumerStart{}, nil, err
		}
		start.unplaced = back.placeWithout(unplaced, AtOldestKept)
		create, err := s.planCreate(ctx, sessionID, name, filters, start)
		return SessionConsumerStart{}, create, err
	}
	if err != nil {
		return SessionConsumerStart{}, nil, err
	}
	stepFound(ctx, info)
	start, err := s.updateFound(ctx, sessionID, name, info, filters)
	return start, nil, err
}

func (s *SessionConsumers) UpdateFilter(ctx context.Context, sessionID string, subjects []string) ([]SessionConsumerStep, error) {
	ctx, taken := withConsumerSteps(ctx)
	err := s.updateFilter(ctx, sessionID, subjects)
	return taken.steps, err
}

func (s *SessionConsumers) updateFilter(ctx context.Context, sessionID string, subjects []string) error {
	if s.fresh != nil {
		return s.freshUpdateFilter(ctx, sessionID, subjects)
	}
	name, filters, err := sessionConsumerTarget(sessionID, subjects)
	if err != nil {
		return err
	}
	info, err := s.infoOfStay(ctx, sessionID, name, s.beginStay(sessionID))
	if err != nil {
		return err
	}
	stepFound(ctx, info)
	_, err = s.update(ctx, sessionID, name, info, filters)
	return err
}

// RestartAtFloor readies the session's consumer for a relay's next pull, which is delivered every
// message that awaits an acknowledgement again, in stream order, before any new one. It keeps the
// consumer and has the server put those messages back by a short AckWait, since a create at an old
// sequence, and a CONSUMER.RESET, make nats-server count the messages pending from there: the count
// can read each later block of the stream while writes to the stream wait for its lock. It deletes
// the consumer and creates it at the sequence after its ack floor where the stream lost messages that
// the consumer was past, where the server answers an update that the consumer is gone, and where a
// message awaits an acknowledgement while a pull request waits, which would take what is put back,
// or while the filter changes. It deletes only the consumer that it read: where another call made
// the consumer again meanwhile, it starts over from that one, unless the server had answered that the
// consumer is gone (below). After a create that brought no answer it
// also makes the consumer again where that starts later than the session's record promises (SetPromised).
// While such a create is under way it deletes no consumer, and it keeps only one that starts no later
// than that create (ErrSessionConsumerCreating).
// While NATS names an end of the stream before the consumer's position and nothing tells an old answer
// from a loss, it keeps the consumer and answers Unsettled, and the caller asks again (SettleEnd).
//
// It sets the consumer's AckWait to requeueAckWait, waits requeueWait, and sets AckWait back. The
// short AckWait can stay on the consumer in three ways: the listener crashes between the two
// updates, the second update fails or gets no answer in its time, or nats-server makes an
// unanswered first update after it answered the second.
//
// With fixed names another process can make the consumer again under
// the same name. The answer to the filter's update and to the one that sets AckWait back holds the
// consumer's creation time, so where that differs from the one first read, the restart goes on with
// the consumer that the answer describes: the floor it read is another consumer's. Where the server
// answers the first of the two updates of AckWait that the consumer is gone, the restart makes its own
// from the floor it read and deletes what another process made meanwhile. It starts no later than a
// registration was promised since that read (SetPromised). A single server that started
// again answers the first update of a consumer with a copy from its own start (nats-server's
// consumer.initialInfo): another creation time, and the settings from before the update. So an answer
// that lacks a setting that the update sent, or its mark in Description, names no other consumer, and
// the answer to the update that shortens AckWait tells only whether a pull request waits and whether the
// consumer is gone. A replacement starts after the floor first read, whatever floor an answer shows: an
// older filter from a third process can have let a waiting pull request pass a message before one that
// it confirmed.
//
// With fixed names, a restart that finds the consumer gone saves the start after its floor before
// it does anything that can fail: the next restart finds no consumer to read a floor from, and
// without a saved start it creates one only from a restart's mark (below). Where the stream it
// reads for its record, or the one its create reads after that, has another identity than the one
// at its first read, that start is a sequence of the old stream, so the consumer starts at the new
// stream's first message instead.
//
// In the fixed naming mode, a consumer it finds gone it creates at the start that a failed restart
// of this listener left pending, or, with none pending, at the floor plus 1 of a resume record that
// any restart marked for this stream and the session's present stay (SessionResumeRecord.Restart).
// The case it serves is a restart cut between its record and its create, on this listener or on
// another that held the session before, as a pod that stopped or lost its lease leaves it: the pod
// that holds the lease next then delivers from that floor at once rather than waiting for the
// session to register again. A mark that another listener's live restart wrote, or that a finished
// restart left because its put-back failed, names a floor of the same session, so a create from it
// can repeat messages the session already holds and loses none. A start from a mark is saved
// nowhere: where its create fails or is lost, the next restart reads the record again.
//
// The mark's floor is a sequence of the stream that the marking restart read beside it. A create
// from the mark names the mark and that stream in the consumer's metadata (restartMarkMetadataKey,
// restartMarkStreamMetadataKey), and a registration's create that read the mark names the mark.
// Where the stream that the create reads has another identity, the consumer starts at that stream's
// first message. Where the stream read after the create landed has another identity than the one
// the create was planned on, the stream was made again before the create reached the server: the
// restart reads the consumer again and makes it at the new stream's first message. So does every
// later restart that finds such a consumer, as where the restart that made it stopped before that
// read, and KeepListed keeps none.
//
// The listener that makes the consumer from another listener's mark leaves the mark in the record.
// The server deletes a consumer by its name alone, so until the marking restart is done, its delete
// can still remove the consumer made from the mark, and the mark is then the floor that the next
// restart or registration starts from. A restart whose last read before its delete finds the
// consumer gone since its first read and another one that names its own mark deletes nothing: it
// reads the consumer again and goes on with that one. The listener that wrote the mark puts the
// record back as it found it on its next keep or create of the session's consumer; another
// listener's next restart that makes the consumer again writes its own mark over it and then takes
// the record back empty; a deregistration's delete writes its own record over it, or over a later
// mark it reads once more, and over no later record without a mark. A record that a delete wrote, or
// none, leaves the consumer to the session's next registration, and the restart answers
// ErrSessionConsumerNotFound. A read of the record that fails fails the restart, which creates
// nothing, and its steps then say that it found the consumer gone, as they do where it creates the
// consumer from a mark.
//
// Two listeners can each send a create of the consumer while the other's has no answer: the guard
// against a second create (ErrSessionConsumerCreating) is each listener's own, and a listener that
// takes a session over can find no consumer while the server still makes the create of the one
// before it. Each such create starts no later than the floor plus 1 of the mark that both go back
// to, so whichever consumer the server keeps skips no message; one that replaces another after it
// delivered hands those messages again, and the session drops them by identity.
func (s *SessionConsumers) RestartAtFloor(ctx context.Context, sessionID string, subjects []string) (SessionConsumerStart, error) {
	return s.steppedRestart(ctx, sessionID, subjects, dropNothing)
}

// RestartAtFloorDroppingRequests is RestartAtFloor for a relay whose own pull ended: it also creates
// the consumer again where only a pull request waits on it.
func (s *SessionConsumers) RestartAtFloorDroppingRequests(ctx context.Context, sessionID string, subjects []string) (SessionConsumerStart, error) {
	return s.steppedRestart(ctx, sessionID, subjects, dropRequests)
}

// RestartAtFloorDroppingUnfollowed is RestartAtFloorDroppingRequests for a relay that found an
// unconfirmed message outside the session's filter: it also creates the consumer again where any
// message awaits an acknowledgement. The server does not filter the messages it puts back, so a
// kept consumer would deliver that one again at each restart, all the others with it.
func (s *SessionConsumers) RestartAtFloorDroppingUnfollowed(ctx context.Context, sessionID string, subjects []string) (SessionConsumerStart, error) {
	return s.steppedRestart(ctx, sessionID, subjects, dropUnfollowed)
}

type restartDrops uint8

const (
	dropNothing restartDrops = iota
	dropRequests
	dropUnfollowed
)

func (s *SessionConsumers) steppedRestart(ctx context.Context, sessionID string, subjects []string, drops restartDrops) (SessionConsumerStart, error) {
	ctx, taken := withConsumerSteps(ctx)
	start, err := s.restartAtFloor(ctx, sessionID, subjects, drops)
	start.Steps = taken.steps
	return start, err
}

type recreateCause string

const (
	recreateWaitingRequest recreateCause = "waiting_request"
	recreateFilterChanged  recreateCause = "filter_changed"
	recreatePastStreamEnd  recreateCause = "past_stream_end"
	recreateConsumerGone   recreateCause = "consumer_gone"
	recreateStartsLater    recreateCause = "starts_later"
)

func (s *SessionConsumers) recreateBeforeKeep(info *jetstream.ConsumerInfo, filters []string, drops restartDrops) recreateCause {
	if info.NumWaiting > 0 && (drops >= dropRequests || info.NumAckPending > 0) {
		return recreateWaitingRequest
	}
	next, _ := s.updated(info.Config, filters)
	if info.NumAckPending > 0 && (drops == dropUnfollowed || next.FilterSubject != info.Config.FilterSubject || !slices.Equal(next.FilterSubjects, info.Config.FilterSubjects)) {
		return recreateFilterChanged
	}
	return ""
}

func (s *SessionConsumers) logRecreate(sessionID string, info *jetstream.ConsumerInfo, floor uint64, cause recreateCause) {
	s.logger.Info("a relay restart makes the session's consumer again",
		slog.String("session_id", sessionID),
		slog.String("consumer", info.Name),
		slog.String("cause", string(cause)),
		slog.Int("unconfirmed", info.NumAckPending),
		slog.Int("waiting", info.NumWaiting),
		slog.Uint64("ack_floor", floor),
		slog.Uint64("delivered", info.Delivered.Stream))
}

const (
	requeueAckWait = 100 * time.Millisecond
	requeueWait    = 250 * time.Millisecond
)

const filterUpdateMark = "filter update "

type unansweredFilter struct {
	filters []string
	mark    string
}

func (u unansweredFilter) shownBy(config jetstream.ConsumerConfig) bool {
	if u.mark != "" {
		return config.Description == u.mark
	}
	return slices.Equal(config.FilterSubjects, u.filters)
}

func (s *SessionConsumers) filterUnanswered(name string) unansweredFilter {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	return s.unansweredFilters[name]
}

func (s *SessionConsumers) setFilterUnanswered(name string, sent unansweredFilter) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if sent.filters == nil {
		delete(s.unansweredFilters, name)
		return
	}
	if s.unansweredFilters == nil {
		s.unansweredFilters = map[string]unansweredFilter{}
	}
	s.unansweredFilters[name] = sent
}

func (s *SessionConsumers) settleFilter(name string, found jetstream.ConsumerConfig) (unanswered bool) {
	sent := s.filterUnanswered(name)
	if sent.filters == nil || !sent.shownBy(found) {
		return sent.filters != nil
	}
	s.setFilterUnanswered(name, unansweredFilter{})
	return false
}

type updateAnswer struct {
	info *jetstream.ConsumerInfo
	live bool
}

func answerTo(sent jetstream.ConsumerConfig, info *jetstream.ConsumerInfo) updateAnswer {
	return updateAnswer{info: info, live: info != nil && info.Config.Description == sent.Description && sameSettings(info.Config, sent)}
}

func (s *SessionConsumers) sendUpdate(ctx context.Context, name string, config jetstream.ConsumerConfig) (updateAnswer, error) {
	before := s.filterUnanswered(name)
	sent := unansweredFilter{filters: config.FilterSubjects, mark: before.mark}
	if before.filters != nil && !slices.Equal(before.filters, sent.filters) {
		sent.mark = filterUpdateMark + nuid.Next()
	}
	if sent.mark != "" {
		config.Description = sent.mark
	}
	s.setFilterUnanswered(name, sent)
	info, err := s.upsert(ctx, name, config, "update")
	switch {
	case err == nil:
		s.setFilterUnanswered(name, unansweredFilter{})
	case updateNotMade(err):
		s.setFilterUnanswered(name, before)
	}
	return answerTo(config, info), err
}

func updateNotMade(err error) bool {
	if errors.Is(err, ErrConsumerNotGranted) || errors.Is(err, ErrTooLarge) || RequestUnsent(err) {
		return true
	}
	var refused *jetstream.APIError
	return errors.As(err, &refused) && !errors.Is(err, ErrConsumerWriteUnconfirmed)
}

func keepFailed(startSeq uint64, err error) (SessionConsumerStart, recreateCause, *judgedEnd, error) {
	if errors.Is(err, jetstream.ErrConsumerDoesNotExist) || errors.Is(err, ErrSessionConsumerNotFound) {
		return SessionConsumerStart{StartSeq: startSeq}, recreateConsumerGone, nil, nil
	}
	return SessionConsumerStart{}, "", nil, err
}

func (s *SessionConsumers) requeueUnacked(ctx context.Context, name string, config jetstream.ConsumerConfig) (updateAnswer, error) {
	short, hooks := config, s.requeueHooksNow()
	short.AckWait = hooks.afterShortAckWait(requeueAckWait, config.AckWait)
	shortened, err := s.sendUpdate(ctx, name, short)
	err = hooks.afterShortUpdate(ctx, err)
	if err == nil && shortened.info.NumWaiting == 0 {
		err = hooks.aroundWait(ctx, func() error { return clock.Real().Sleep(ctx, requeueWait) })()
	}
	restore, cancel := clock.WithShownTimeout(s.client.ownClock(), context.WithoutCancel(ctx), SessionConsumerCallTimeout)
	defer cancel()
	if ctx.Err() != nil {
		current, readErr := s.info(restore, name)
		if readErr != nil {
			return updateAnswer{}, errors.Join(namedOn(ctx, s.client.Connection(), err), readErr)
		}
		ackWait := config.AckWait
		config = current.Config
		config.AckWait = ackWait
	}
	restored, restoreErr := s.sendUpdate(restore, name, config)
	if err := errors.Join(namedOn(ctx, s.client.Connection(), err), restoreErr); err != nil {
		return updateAnswer{}, err
	}
	restored.info.NumWaiting = max(shortened.info.NumWaiting, restored.info.NumWaiting)
	return restored, nil
}

// NotReturned is how many of the messages that the restart start had the server put back can still be
// missing, where came of them reached the relay. The server counts the messages that await an
// acknowledgement and does not say which they are, so an acknowledgement of an earlier delivery can be
// of one that came or of a missing one. It counts as of one that came, unless the counts say otherwise.
// The first message that the server names does not settle it: a replicated consumer's leader counts an
// acknowledgement at once, and names the first message by what its replicas have stored. A message that
// was delivered since the restart and is still on its way is not missing. The answer holds until a
// message delivered since then is acknowledged, so a relay asks before it hands on the first one.
func (s *SessionConsumers) NotReturned(ctx context.Context, start SessionConsumerStart, came int) (int, error) {
	info, err := s.standing(ctx, start.Name)
	if err != nil {
		return 0, err
	}
	missing := min(info.NumAckPending, start.Requeued-came)
	if info.Delivered.Stream == start.PriorDelivered {
		missing = min(missing, start.Requeued-int(info.Delivered.Consumer-start.PriorSent))
	}
	return max(missing, 0), nil
}

func (s *SessionConsumers) restartAtFloor(ctx context.Context, sessionID string, subjects []string, drops restartDrops) (SessionConsumerStart, error) {
	if s.fresh != nil {
		return s.freshRestartAtFloor(ctx, sessionID, subjects, drops)
	}
	lost := deliveredPositions{}
	start, err := s.restartFixedAtFloor(ctx, sessionID, subjects, drops, lost)
	if movedSinceRead(err) {
		return s.restartFixedAtFloor(ctx, sessionID, subjects, drops, lost)
	}
	return start, err
}

type deliveredPositions map[string]uint64

func (s *SessionConsumers) restartFixedAtFloor(ctx context.Context, sessionID string, subjects []string, drops restartDrops, lost deliveredPositions) (SessionConsumerStart, error) {
	name, filters, err := sessionConsumerTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	stream := s.joinStreamRead()
	back := s.beginStay(sessionID)
	info, err := s.info(ctx, name)
	if err == nil && !back.IsOf(ConsumerStay(info)) {
		return SessionConsumerStart{}, notOfThisStay(sessionID)
	}
	stepFound(ctx, info)
	pastEnd, landed := s.isPendingPastEnd(name), false
	if errors.Is(err, ErrSessionConsumerNotFound) {
		pending, ok := s.pendingStart(name)
		from := consumerStart{seq: pending, pastEnd: pastEnd, lost: lost}
		if !ok {
			record, mark, marked, readErr := s.restartMarkedRecord(ctx, sessionID, stream.wait, back)
			if readErr != nil {
				takeStep(ctx, SessionConsumerStep{Kind: ConsumerMissing})
				return SessionConsumerStart{}, readErr
			}
			if !marked {
				return SessionConsumerStart{}, err
			}
			s.setPendingRead(name, ConsumerRead{Created: record.Created, At: mark.stored})
			if handed := s.handedOutOf(name); record.HandedOut > handed.last {
				handed.last = record.HandedOut
				s.setHandedOut(name, handed)
			}
			from.seq, from.streamID, from.mark = record.Floor+1, record.StreamID, mark.mark
		}
		takeStep(ctx, SessionConsumerStep{Kind: ConsumerMissing, Open: ok})
		return s.createOwed(ctx, sessionID, name, filters, from)
	}
	if err != nil {
		return SessionConsumerStart{}, err
	}
	if s.forgetFormerEnd(sessionID, info.Created) {
		pastEnd, landed = false, pastEnd
	}
	onAnother, err := s.madeOnAnotherStream(ctx, info, stream)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	pastEnd = pastEnd || onAnother
	var creating error
	if sent, underWay := s.createUnderWay(name); underWay {
		creating = fmt.Errorf("%w: %s", ErrSessionConsumerCreating, name)
		if info.Config.OptStartSeq > sent.start.StartSeq {
			return SessionConsumerStart{}, creating
		}
	}
	read, floor := ConsumerRead{Created: info.Created, At: info.TimeStamp}, ackFloor(info)
	loses := func(delivered uint64) {
		if state, err := stream.wait(ctx); err == nil {
			lost[state.id] = max(lost[state.id], delivered)
		}
	}
	recreate := func(cause recreateCause, start consumerStart) (SessionConsumerStart, error) {
		if creating != nil {
			return SessionConsumerStart{}, creating
		}
		s.logRecreate(sessionID, info, floor, cause)
		start.lost = lost
		if len(lost) > 0 {
			if state, err := stream.wait(ctx); err == nil {
				start.handed = lost[state.id]
			}
		}
		made, err := s.makeAgain(ctx, sessionID, name, filters, info, read, cause, start)
		if errors.Is(err, errConsumerReplaced) {
			loses(info.Delivered.Stream)
		}
		made.Clamped = made.Clamped || landed
		return made, err
	}
	promised, err := s.promisedBefore(ctx, sessionID, name, info)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	if promised > 0 {
		return recreate(recreateStartsLater, consumerStart{seq: promised, pastEnd: onAnother})
	}
	var judged *judgedEnd
	cause := s.recreateBeforeKeep(info, filters, drops)
	if cause == "" && pastEnd {
		cause = recreatePastStreamEnd
	}
	if cause == "" {
		var start SessionConsumerStart
		found := *info
		start, cause, judged, err = s.keepAtFloor(ctx, sessionID, name, info, filters, stream)
		if !info.Created.Equal(found.Created) {
			loses(found.Delivered.Stream)
		}
		if err != nil || cause == "" {
			start.Clamped = landed
			start.LostDelivered = lost[start.StreamID]
			start.HandedOut = max(start.HandedOut, start.LostDelivered)
			return start, err
		}
		floor = start.StartSeq - 1
	}
	again := consumerStart{seq: floor + 1, judged: judged, pastEnd: pastEnd}
	if cause == recreateConsumerGone {
		if state, err := stream.wait(ctx); err == nil {
			again.streamID = state.id
		}
	}
	return recreate(cause, again)
}

var (
	errConsumerReplaced    = errors.New("bus: another call made the session's consumer again since this call read it")
	errMadeOnAnotherStream = errors.New("bus: the session's consumer was made from a restart's mark on a stream made again since its create was planned")
)

func movedSinceRead(err error) bool {
	return errors.Is(err, errResumeRecordMoved) || errors.Is(err, errConsumerReplaced) || errors.Is(err, errMadeOnAnotherStream)
}

func (s *SessionConsumers) madeOnAnotherStream(ctx context.Context, info *jetstream.ConsumerInfo, stream *streamRead) (bool, error) {
	if info.Config.Metadata[restartMarkStreamMetadataKey] == "" {
		return false, nil
	}
	state, err := stream.wait(ctx)
	if err != nil {
		return false, err
	}
	return standsOnAnotherStream(info, state.id), nil
}

func (s *SessionConsumers) makeAgain(ctx context.Context, sessionID, name string, filters []string, info *jetstream.ConsumerInfo, read ConsumerRead, cause recreateCause, start consumerStart) (SessionConsumerStart, error) {
	dropped := s.droppedFilterSubjects(info.Config, filters)
	if cause == recreateConsumerGone {
		s.stepRecreates(ctx, info, cause)
		s.setPendingStart(name, start.seq)
		s.setPendingRead(name, read)
	}
	handed := handedOutOfConsumer(info)
	handed.last = max(handed.last, start.handed)
	s.setHandedOut(name, handed)
	var err error
	if start.pastEnd, err = s.recordRestartFloor(ctx, sessionID, name, replacedConsumer{floor: start.seq - 1, created: read.Created, handed: handed}, start); err != nil {
		if cause == recreateConsumerGone && start.pastEnd {
			s.setPendingPastEnd(name)
		}
		return SessionConsumerStart{}, err
	}
	// The server deletes by name alone, so this read comes last before the delete.
	standing, err := s.info(ctx, name)
	gone := errors.Is(err, ErrSessionConsumerNotFound)
	switch {
	case gone && cause != recreateConsumerGone:
		s.stepRecreates(ctx, info, recreateConsumerGone)
	case gone:
	case err != nil:
		return SessionConsumerStart{}, err
	case cause != recreateConsumerGone && !standing.Created.Equal(info.Created), cause == recreateConsumerGone && madeFromMark(standing, s.heldRestartMark(name)):
		return SessionConsumerStart{}, fmt.Errorf("%w: %s", errConsumerReplaced, name)
	default:
		before := handed
		handed = handedOutOfConsumer(standing)
		handed.last = max(handed.last, before.last)
		if standing.Created.Equal(read.Created) {
			read.At = standing.TimeStamp
		} else {
			handed.waits = handed.waits || before.waits
		}
		if cause != recreateConsumerGone {
			info = standing
		}
	}
	s.setPendingStart(name, start.seq)
	s.setPendingRead(name, read)
	if start.pastEnd {
		s.setPendingPastEnd(name)
	}
	s.setHandedOut(name, handed)
	if !gone {
		_, err := s.delete(ctx, name)
		if cause != recreateConsumerGone && (err == nil || errors.Is(err, errDeleteUnanswered) && !neverServed(err)) {
			s.stepRecreates(ctx, info, cause)
		}
		if err != nil {
			if errors.Is(err, errDeleteUnanswered) {
				s.reportUnansweredDelete(ctx, sessionID, name, dropped)
			}
			return SessionConsumerStart{}, err
		}
	}
	s.reportNarrowed(sessionID, dropped)
	made, err := s.createOwed(ctx, sessionID, name, filters, start)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	return made.replacing(info), nil
}

// ConsumerRead names the consumer that a call read: its creation time, and the server's time at the
// read.
type ConsumerRead struct {
	Created time.Time
	At      time.Time
}

// SetPromised has each call that deleted a session's consumer ask promised, before it creates the
// consumer again, for the start that the session's record promises. promised answers 0 where no
// registration of the session came after read. The server deletes a consumer by its name alone, so
// such a delete can take the consumer of a registration that came after the call's last read of it. A
// restart that finds a consumer after a create that brought no answer asks too: a registration answered
// meanwhile named no consumer, and the one found can start later than that registration was told.
func (s *SessionConsumers) SetPromised(promised func(ctx context.Context, sessionID string, read ConsumerRead) (uint64, error)) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.promised = promised
}

func (s *SessionConsumers) owedSince(ctx context.Context, sessionID string, read ConsumerRead) (uint64, error) {
	s.pendingMu.Lock()
	ask := s.promised
	s.pendingMu.Unlock()
	if ask == nil {
		return 0, nil
	}
	owed, err := ask(ctx, sessionID, read)
	if err != nil {
		return 0, fmt.Errorf("bus: read the start that session %q is owed: %w", sessionID, err)
	}
	return owed, nil
}

func (s *SessionConsumers) promisedBefore(ctx context.Context, sessionID, name string, found *jetstream.ConsumerInfo) (uint64, error) {
	sent, ok := s.createSent(name)
	if !ok {
		return 0, nil
	}
	owed, err := s.owedSince(ctx, sessionID, ConsumerRead{Created: found.Created, At: sent.at})
	if err != nil || owed >= found.Config.OptStartSeq {
		return 0, err
	}
	return owed, nil
}

func (s *SessionConsumers) createOwed(ctx context.Context, sessionID, name string, filters []string, start consumerStart) (SessionConsumerStart, error) {
	if !start.pastEnd {
		s.pendingMu.Lock()
		read := s.pendingRead[name]
		s.pendingMu.Unlock()
		owed, err := s.owedSince(ctx, sessionID, read)
		if err != nil {
			return SessionConsumerStart{}, err
		}
		if owed > 0 && owed < start.seq {
			start.seq = owed
			if start.mark == "" {
				s.setPendingStart(name, owed)
				s.setPendingRead(name, read)
			}
		}
	}
	created, err := s.create(ctx, sessionID, name, filters, start)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	s.setPendingStart(name, 0)
	return created, nil
}

// OnTheConsumerNow reads the consumer of a start that KeepListed gave from a list, for a caller that
// knows of a call on the session's consumer since that list. Where the consumer was made again
// meanwhile, the start takes the facts of the new one, as a restart's does that finds another process's.
// known is false where the read fails or finds no consumer, and the start is then the list's.
func (s *SessionConsumers) OnTheConsumerNow(ctx context.Context, start SessionConsumerStart) (now SessionConsumerStart, known bool) {
	info, err := s.client.consumerInfo(ctx, start.Name)
	if err != nil {
		return start, false
	}
	if info.Created.Equal(start.CreatedAt) {
		return start, true
	}
	start.CreatedAt, start.MadeAgain, start.Redeliver = info.Created, true, info.NumAckPending > 0
	start.readFloor, start.LostDelivered = start.AckFloor, start.PriorDelivered
	start.HandedOut = max(start.HandedOut, handedOutBefore(info), start.LostDelivered)
	start.AckFloor = ackFloor(info)
	start.StartSeq = start.AckFloor + 1
	return start.withPrior(info), true
}

func unconfirmedCreate(start SessionConsumerStart, prior *jetstream.ConsumerInfo, cause error) error {
	return &UnconfirmedCreateError{Start: start.replacing(prior), cause: cause}
}

func (start SessionConsumerStart) replacing(prior *jetstream.ConsumerInfo) SessionConsumerStart {
	if prior == nil {
		return start
	}
	start.Redeliver = prior.NumAckPending > 0
	return start.withPrior(prior)
}

func (s *SessionConsumers) keepAtFloor(ctx context.Context, sessionID, name string, info *jetstream.ConsumerInfo, filters []string, stream *streamRead) (SessionConsumerStart, recreateCause, *judgedEnd, error) {
	state, err := stream.wait(ctx)
	if err != nil {
		return SessionConsumerStart{}, "", nil, err
	}
	startSeq := ackFloor(info) + 1
	judged, err := s.judgeEnd(ctx, endOf{sessionID: sessionID}, state, StreamPlace{Start: startSeq, Handed: max(startSeq-1, info.Delivered.Stream)})
	unsettled := errors.Is(err, ErrOldStreamEnd)
	if err != nil && !unsettled {
		return SessionConsumerStart{}, "", nil, err
	}
	state = judged.state
	if judged.lost {
		if judged.reached(startSeq) {
			return SessionConsumerStart{StartSeq: startSeq}, recreatePastStreamEnd, nil, nil
		}
		return SessionConsumerStart{StartSeq: startSeq}, recreatePastStreamEnd, &judgedEnd{seq: startSeq, read: state}, nil
	}
	read := *info
	updated, err := s.update(ctx, sessionID, name, info, filters)
	if err != nil {
		return keepFailed(startSeq, err)
	}
	again := madeAgain(ctx, info, updated)
	position, requeues := sessionPositionOf(state.id, info), 0
	if read.NumAckPending > 0 {
		config, _ := s.updated(info.Config, filters)
		restored, err := s.requeueUnacked(ctx, name, config)
		if err != nil {
			return keepFailed(startSeq, err)
		}
		again = madeAgain(ctx, info, restored) || again
		requeued := restored.info
		position, requeues = sessionPositionOf(state.id, requeued), requeued.NumAckPending
		info.Delivered, info.NumAckPending, info.NumWaiting = requeued.Delivered, requeued.NumAckPending, requeued.NumWaiting
		if info.NumWaiting > 0 {
			read.Delivered, read.NumAckPending = requeued.Delivered, requeued.NumAckPending
			return SessionConsumerStart{StartSeq: ackFloor(&read) + 1}, recreateWaitingRequest, nil, nil
		}
	}
	redeliver, readFloor := read.NumAckPending > 0, startSeq-1
	if again {
		startSeq, redeliver = ackFloor(info)+1, info.NumAckPending > 0
	}
	s.setPendingStart(name, 0)
	s.takeBackRestartRecord(ctx, sessionID, name)
	start := SessionConsumerStart{Name: name, CreatedAt: info.Created, MadeAgain: again, StartSeq: startSeq, Gap: readFloor+1 < state.firstSeq, StreamID: state.id, AckFloor: startSeq - 1, FirstSeq: state.firstSeq, LastSeq: state.lastSeq, Redeliver: redeliver, Requeued: requeues, Unsettled: unsettled, HandedOut: handedOutBefore(info), readFloor: readFloor}.withPrior(info)
	start.Position = position
	return start, "", nil, nil
}

func madeAgain(ctx context.Context, info *jetstream.ConsumerInfo, answer updateAnswer) bool {
	if !answer.live || answer.info.Created.Equal(info.Created) {
		return false
	}
	stepFound(ctx, answer.info)
	*info = *answer.info
	return true
}

type judgedEnd struct {
	seq  uint64
	read sessionStreamState
}

func (state sessionStreamState) firstStart() uint64 {
	return min(max(state.firstSeq, 1), state.lastSeq+1)
}

// SessionConsumerDelete is what Delete did to a session's consumer, in either naming mode. Owed is
// how many messages the consumer still held for its session, as read before the delete. In the fixed
// naming mode it is also set beside the error of a delete that brought no answer: the server may have
// made that delete, and the retry then finds no consumer to read it from.
type SessionConsumerDelete struct {
	Floor     uint64
	CreatedAt time.Time
	Deleted   bool
	Owed      uint64
	Steps     []SessionConsumerStep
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
// meanwhile creates it at the sequence after this floor where that session's record names CreatedAt,
// the consumer the floor was read from (cmd/listener registeredTarget). It is the consumer's ack
// floor (ackFloor) for a consumer this call deleted, the sequence before the pending start for a
// missing consumer whose start this call dropped (recordDroppedStart), and the floor of a record
// that a restart marked for this stream for a missing consumer with no pending start, which this
// call writes again as its own over that mark alone, reading the record again once where a later
// one came first, so a restart that reads the record after that write makes no consumer from the
// mark (RestartAtFloor); and where that floor is past the stream's end, which a consumer an earlier
// build created there holds and one a one-copy stream's whole loss left unreconciled holds too, it
// is recorded and answered as the sequence before the stream's first instead
// (recordDeregisteredFloor), which is the stream's first sequence minus one: 0 for a stream that
// has stored nothing or whose first sequence is still 1, and the stream's last sequence for a
// stream that age or a purge has emptied, whose first sequence is then its last plus one. The
// messages the stream holds at the sequences up to its last were stored after that consumer's
// start was fixed and were never handed to it, so the next create of the session starts at the
// stream's first sequence, as create's reset of a start past the end and the relay's restart do,
// and skips none of them. The session is then handed again what it was handed before at those
// sequences, which its plugin drops by identity.
//
// The floor is 0 where this call recorded nothing, which is each of: a session id that names no
// consumer; a consumer the stream no longer holds with neither a pending start nor a record that a
// restart marked for this stream behind it; a floor of 0 recorded for a consumer that had acked
// nothing; and the 0 a floor past the end records for a stream that has stored nothing, or for one
// whose first sequence is 1, as a stream that has aged nothing out has. Each of those is the same 0
// to the caller and means the same thing to it, since a create at the sequence after 0 is a create
// at the first sequence the stream holds. A caller reads 0 as "no floor to raise the record's own
// start to", which is what registeredTarget does with it. A delete whose resume record could not
// be read or published answers a floor of 0 with its error and deletes nothing: the listener tries
// the delete again by the consumer's name at its next sweep interval
// (cmd/listener/session_consumer_delete.go), so no consumer is deleted with its position
// unrecorded. A delete whose record landed and whose own call then failed answers that recorded
// floor with its error.
//
// Dropping the consumer's pending start (RestartAtFloor) goes before the delete, and that order
// is what makes the delete final: a pending start left standing would have the next registration
// or relay retry undo the delete, since both Ensure and the next restart create a consumer they
// find missing no later than that pending start, and nothing would delete that consumer again, the
// session's entry being gone already.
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
	ctx, taken := withConsumerSteps(ctx)
	deleted, err := s.deleteSteps(ctx, sessionID, listed)
	deleted.Steps = taken.steps
	return deleted, err
}

func (s *SessionConsumers) deleteSteps(ctx context.Context, sessionID string, listed *jetstream.ConsumerInfo) (SessionConsumerDelete, error) {
	s.beginStay(sessionID)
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
	stepFound(ctx, info)
	pastEnd := !s.forgetFormerEnd(sessionID, info.Created) && s.isPendingPastEnd(name)
	floor, err := s.recordDeregisteredFloor(ctx, sessionID, ackFloor(info), handedOutOfConsumer(info), info.Created, pastEnd)
	if err != nil {
		return SessionConsumerDelete{}, err
	}
	s.setPendingStart(name, 0)
	s.forgetRestartRecord(name)
	deleted, err := s.delete(ctx, name)
	answer := SessionConsumerDelete{Floor: floor, CreatedAt: info.Created, Deleted: deleted}
	if deleted || errors.Is(err, errDeleteUnanswered) {
		answer.Owed = owedBy(info)
	}
	if deleted {
		s.forgetEnd(endOf{sessionID: sessionID})
	}
	return answer, err
}

func owedBy(deleted *jetstream.ConsumerInfo) uint64 {
	if deleted == nil {
		return 0
	}
	return deleted.NumPending + uint64(deleted.NumAckPending)
}

func (s *SessionConsumers) recordDroppedStart(ctx context.Context, sessionID, name string) (uint64, error) {
	pending, ok, err := s.latestPendingStart(ctx, sessionID, name)
	if err != nil {
		return 0, err
	}
	if !ok {
		return s.recordOverRestartMark(ctx, sessionID, name)
	}
	floor, err := s.recordDeregisteredFloor(ctx, sessionID, pending-1, s.handedOutFor(sessionID, name), time.Time{}, s.isPendingPastEnd(name))
	if err != nil {
		return 0, err
	}
	s.setPendingStart(name, 0)
	s.forgetRestartRecord(name)
	return floor, nil
}

func (s *SessionConsumers) recordOverRestartMark(ctx context.Context, sessionID, name string) (uint64, error) {
	for attempt := 0; ; attempt++ {
		record, mark, marked, err := s.restartMarkedRecord(ctx, sessionID, s.streamState, s.returnOf(sessionID))
		if err != nil || !marked {
			return 0, err
		}
		recorded, err := s.recordFloorOver(ctx, sessionID, record.Floor, handedOut{last: record.HandedOut, stay: record.Stay}, record.Created, false, mark.at)
		if err == nil {
			s.forgetRestartRecord(name)
			return recorded, nil
		}
		if attempt > 0 || !preconditionLost(err) {
			return 0, err
		}
	}
}

func (s *SessionConsumers) pendingStart(name string) (uint64, bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	start, ok := s.pending[name]
	return start, ok
}

// setPendingStart keeps the start of a consumer that a restart deleted, for the create that is still to come. A start of
// 0 says that the consumer is there, or is not to be made again: then nothing is kept for its name.
func (s *SessionConsumers) setPendingStart(name string, start uint64) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.setPendingStartLocked(name, start)
}

func (s *SessionConsumers) setPendingStartLocked(name string, start uint64) {
	delete(s.pendingPastEnd, name)
	delete(s.pendingRead, name)
	if start == 0 {
		delete(s.pending, name)
		delete(s.handedOut, name)
		if s.creating[name].found {
			delete(s.creating, name)
		}
		return
	}
	if s.pending == nil {
		s.pending = map[string]uint64{}
	}
	s.pending[name] = start
}

func (s *SessionConsumers) setPendingRead(name string, read ConsumerRead) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.setPendingReadLocked(name, read)
}

func (s *SessionConsumers) setPendingReadLocked(name string, read ConsumerRead) {
	if s.pendingRead == nil {
		s.pendingRead = map[string]ConsumerRead{}
	}
	s.pendingRead[name] = read
}

func (s *SessionConsumers) setPendingPastEnd(name string) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.setPendingPastEndLocked(name)
}

func (s *SessionConsumers) setPendingPastEndLocked(name string) {
	if s.pendingPastEnd == nil {
		s.pendingPastEnd = map[string]bool{}
	}
	s.pendingPastEnd[name] = true
}

func (s *SessionConsumers) isPendingPastEnd(name string) bool {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	return s.pendingPastEnd[name]
}

func (s *SessionConsumers) setUntoldGap(sessionID string, untold bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if !untold {
		delete(s.untoldGaps, sessionID)
		return
	}
	if s.untoldGaps == nil {
		s.untoldGaps = map[string]bool{}
	}
	s.untoldGaps[sessionID] = true
}

func (s *SessionConsumers) untoldGap(sessionID string) bool {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	return s.untoldGaps[sessionID]
}

func (s *SessionConsumers) handedOutOf(name string) handedOut {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	return s.handedOut[name]
}

func (s *SessionConsumers) handedOutFor(sessionID, name string) handedOut {
	handed := s.handedOutOf(name)
	handed.stay = s.stayHeld(sessionID)
	return handed
}

func (s *SessionConsumers) setHandedOut(name string, handed handedOut) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.handedOut == nil {
		s.handedOut = map[string]handedOut{}
	}
	s.handedOut[name] = handed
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
	return s.standing(ctx, name)
}

// InfoByName reads the consumer called name and changes nothing: neither the session's record nor this
// listener's mark of an unanswered filter update. Under fresh names, Info can change both.
func (s *SessionConsumers) InfoByName(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	info, err := s.client.consumerInfo(ctx, name)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return nil, fmt.Errorf("%w: %s", ErrSessionConsumerNotFound, name)
	}
	return info, err
}

func (s *SessionConsumers) ProbeConsumerCalls(ctx context.Context) error {
	_, err := s.listConsumerPage(ctx, math.MaxInt32)
	return err
}

func (s *SessionConsumers) ConsumerCallAnswered() bool { return s.client.consumerAnswered.Load() }

const sessionConsumerListSubject = "$JS.API.CONSUMER.LIST." + Stream

type sessionConsumerPage struct{ consumerListPage }

func (p *sessionConsumerPage) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, &p.consumerListPage); err != nil || !bytes.Contains(data, []byte(`"counting"`)) {
		return err
	}
	var counts struct {
		Consumers []struct {
			Counting bool `json:"counting"`
		} `json:"consumers"`
	}
	if err := json.Unmarshal(data, &counts); err != nil {
		return err
	}
	for i, consumer := range counts.Consumers {
		if consumer.Counting {
			p.Consumers[i].NumPending = 0
		}
	}
	return nil
}

func (s *SessionConsumers) listConsumerPage(ctx context.Context, offset int) (consumerListPage, error) {
	var page sessionConsumerPage
	if err := s.client.consumerRequest(ctx, sessionConsumerListSubject, struct {
		Offset int `json:"offset"`
	}{offset}, &page); err != nil {
		return consumerListPage{}, err
	}
	if page.Error != nil {
		eventline.APIErrorCode("SessionConsumers.listConsumerPage", "CONSUMER.LIST", int(page.Error.ErrorCode))
		return consumerListPage{}, fmt.Errorf("bus: list the consumers of %s: %w", Stream, page.Error)
	}
	return page.consumerListPage, nil
}

func (s *SessionConsumers) ListSessionConsumers(ctx context.Context) (listed map[string]*jetstream.ConsumerInfo, complete bool, err error) {
	if s.fresh != nil {
		return s.freshList(ctx)
	}
	listed = map[string]*jetstream.ConsumerInfo{}
	complete, err = s.eachListedConsumer(ctx, func(info *jetstream.ConsumerInfo) {
		if sessionID, ok := strings.CutPrefix(info.Name, sessionConsumerPrefix); ok {
			listed[sessionID] = info
		}
	})
	if err != nil {
		return nil, false, err
	}
	return listed, complete, nil
}

func (s *SessionConsumers) eachListedConsumer(ctx context.Context, each func(*jetstream.ConsumerInfo)) (complete bool, err error) {
	listed, err := listConsumers(ctx, Stream, func(ctx context.Context, offset int) (consumerListPage, error) {
		page, err := s.listConsumerPage(ctx, offset)
		if err != nil {
			return page, err
		}
		if offset == 0 {
			complete = true
		}
		if len(page.Missing) > 0 || len(page.Offline) > 0 {
			complete = false
		}
		return page, nil
	})
	if err != nil {
		return false, err
	}
	for _, info := range listed {
		each(info)
	}
	return complete, nil
}

// KeepListed is RestartAtFloor of sessionID's consumer, as info (ListSessionConsumers) listed it,
// when that restart would send nothing: nothing it delivered awaits an ack, its filters and
// settings are already what subjects reduce to, no restart left it a pending start, no create that
// brought no answer is still to be compared with it (RestartAtFloor), no restart made it from a mark
// on another stream than the one there now, and its next sequence (ackFloor plus one) is not past
// the sequence after the stream's last. It then returns
// the start RestartAtFloor's keep returns (the sequence after the floor, that floor as the
// start's AckFloor, the stream's identity, gap and last sequence, from a stream read shared as
// streamState shares it, and info as the prior consumer) and true, with no consumer API call of its
// own. Where a planned renewal of its connection's login (natscred.Renewals) shut the cutover
// marker's gate, it first reads the marker once, and only on a connection that is up: the
// session-consumer connection answers a loss at once, as does a call under WithLockHeld.
// Otherwise it returns false and the caller restarts the consumer (RestartAtFloor), which creates
// it again where the stream lost messages that it was past. It also returns false while the session
// has an old end to settle (judgeEnd).
//
// The stream read begins after this call, and so after the list that read info, so it cannot trail
// the consumer as listed the way keepAtFloor's joined read can. It can still come from a server
// whose copy of the stream trails the consumer's; KeepListed then answers not kept, and the
// restart the caller makes reads the stream again until it catches up (judgeEnd) and keeps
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
	if err := s.client.markerUnreadAfterRenewal(ctx); err != nil {
		return SessionConsumerStart{}, false, err
	}
	name, filters, err := sessionConsumerTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, false, err
	}
	if info == nil || info.Name != name || info.NumAckPending != 0 || !s.beginStay(sessionID).IsOf(ConsumerStay(info)) {
		return SessionConsumerStart{}, false, nil
	}
	if _, changed := s.updated(info.Config, filters); changed || s.filterUnanswered(name).filters != nil {
		return SessionConsumerStart{}, false, nil
	}
	if _, pending := s.pendingStart(name); pending {
		return SessionConsumerStart{}, false, nil
	}
	if _, unanswered := s.createSent(name); unanswered {
		return SessionConsumerStart{}, false, nil
	}
	state, err := s.streamState(ctx)
	if err != nil {
		return SessionConsumerStart{}, false, err
	}
	startSeq := ackFloor(info) + 1
	if startSeq > state.lastSeq+1 || s.unsettledEnd(sessionID) || standsOnAnotherStream(info, state.id) {
		return SessionConsumerStart{}, false, nil
	}
	return SessionConsumerStart{Name: name, CreatedAt: info.Created, StartSeq: startSeq, Gap: startSeq < state.firstSeq, StreamID: state.id, AckFloor: startSeq - 1, FirstSeq: state.firstSeq, LastSeq: state.lastSeq, HandedOut: handedOutBefore(info)}.withPrior(info), true, nil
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

// StreamIDAndLastSequence is StreamIDAndSequences without the first sequence. The listener reads it to
// learn up to which message its copy of the session entries is new enough (cmd/listener storedEntries).
func (s *SessionConsumers) StreamIDAndLastSequence(ctx context.Context) (string, uint64, error) {
	id, _, last, err := s.StreamIDAndSequences(ctx)
	return id, last, err
}

// StreamPresence is what a reader of which stored messages the stream still holds reads of it
// (SessionConsumers.StreamPresence): its identity, the first sequence it still holds, and how many
// messages between that and its last sequence it no longer holds (num_deleted). Under limits retention the stream
// discards new messages when full and its age limit removes the oldest first, so only a DeleteMsg
// of a message inside the stream, or a purge of a subject, makes NumDeleted above 0. Under interest
// retention (ENVOY_NOTIFICATIONS_RETENTION=interest) the retention durable covers
// streamCarriedSubjects, so an acknowledgement removes no message of those, but one on an envoy
// lane that a deployment captures (streamFilterLanes) leaves with the acknowledgement of the last
// consumer that wants it.
type StreamPresence struct {
	StreamID   string
	FirstSeq   uint64
	NumDeleted uint64
}

// StreamPresence reads the stream's identity, first sequence and number of messages deleted from
// inside it from one stream read, the one every caller of streamState shares, for
// cmd/listener's presence observer. A stream with no identity still returns the rest with
// ErrNoStreamID.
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
	filters := SessionConsumerFilters(SessionOwnSubjects(sessionID), subjects)
	if len(filters) == 0 {
		return "", nil, fmt.Errorf("bus: no filter subject for the consumer of session %q", sessionID)
	}
	return name, filters, nil
}

// SessionConsumerFilters is the filter subjects of the consumer of a session whose own subjects are
// own (SessionOwnSubjects) and that follows follows. The follows and the session's agent subject,
// each in every form (contracts.TopicForms), and the private form of each that takes records
// (contracts.PrivateRecordFilter) are reduced to filters that do not overlap
// (ReduceFilterSubjects), and the per-session forms join them as they are, less any filter that
// another contains. A follow may overlap a form in part, which the server takes: it refuses only a
// filter that another contains, and delivers a message two filters match once.
func SessionConsumerFilters(own, follows []string) []string {
	joined := joinedSessionFilters(own, follows, false)
	filters := make([]string, len(joined))
	for index, filter := range joined {
		filters[index] = filter.subject
	}
	return filters
}

func joinedSessionFilters(own, follows []string, track bool) []filterSubject {
	var perSessionForms []string
	listed := slices.Clone(follows)
	for _, subject := range own {
		if strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
			listed = append(listed, subject)
		} else {
			perSessionForms = append(perSessionForms, subject)
		}
	}
	forms, fedBy := sessionConsumerForms(listed, track)
	joined := reduceFilters(forms, fedBy)
	for _, subject := range perSessionForms {
		form := filterSubject{subject: subject, tokens: strings.Split(subject, ".")}
		if slices.ContainsFunc(joined, func(filter filterSubject) bool { return TokensContain(filter.tokens, form.tokens) }) {
			continue
		}
		joined = append(slices.DeleteFunc(joined, func(filter filterSubject) bool { return TokensContain(form.tokens, filter.tokens) }), form)
	}
	slices.SortFunc(joined, func(a, b filterSubject) int { return strings.Compare(a.subject, b.subject) })
	return joined
}

type ReducedSessionFilter struct {
	Subject string
	Fed     []string
}

// SessionConsumerReduction is SessionConsumerFilters, each filter with the follows whose forms it
// holds, or holds merged.
func SessionConsumerReduction(own, follows []string) []ReducedSessionFilter {
	joined := joinedSessionFilters(own, follows, true)
	if len(joined) == 0 {
		return nil
	}
	filters := make([]ReducedSessionFilter, len(joined))
	for index, filter := range joined {
		slices.Sort(filter.fed)
		names := make([]string, 0, len(filter.fed))
		for _, subject := range slices.Compact(filter.fed) {
			if subject < len(follows) {
				names = append(names, follows[subject])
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
		if private, ok := contracts.PrivateRecordFilter(subject); ok {
			forms = append(forms, private)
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

func (s *SessionConsumers) update(ctx context.Context, sessionID, name string, info *jetstream.ConsumerInfo, filters []string) (updateAnswer, error) {
	next, changed := s.updated(info.Config, filters)
	unanswered := s.settleFilter(name, info.Config)
	if !changed && !unanswered {
		return updateAnswer{}, nil
	}
	var updated updateAnswer
	send := s.aroundUpdateForTest(name, func() (info *jetstream.ConsumerInfo, err error) {
		updated, err = s.sendUpdate(ctx, name, next)
		return updated.info, err
	})
	if _, err := send(); err != nil {
		return updateAnswer{}, err
	}
	s.reportNarrowed(sessionID, s.droppedFilterSubjects(info.Config, filters))
	return updated, nil
}

// SetNarrowed reports which filter subjects lost coverage when a consumer changes. The old
// and new filters identify that change without reading the stream or creating a consumer.
func (s *SessionConsumers) SetNarrowed(narrowed func(sessionID string, dropped []string, confirmed bool)) {
	s.narrowed = narrowed
}

// SetOwed gives a new consumer the oldest message that its session is still owed: owed answers the first one from
// sequence from on in the stream at streamID, or 0. The consumer starts no later than that message, so what the
// stream still holds is sent and not told as lost. Only a create with no resume record of the stream asks, since such
// a record already says what the session has read. No consumer is made where owed fails: one that starts after a
// message never sends it.
func (s *SessionConsumers) SetOwed(owed func(ctx context.Context, sessionID, streamID string, from uint64) (uint64, error)) {
	s.owed = owed
}

func (s *SessionConsumers) startAtOwed(ctx context.Context, sessionID string, state sessionStreamState, startSeq uint64) (uint64, error) {
	if s.owed == nil || startSeq <= state.firstStart() {
		return startSeq, nil
	}
	oldest, err := s.owed(ctx, sessionID, state.id, state.firstSeq)
	if err != nil {
		return 0, fmt.Errorf("read what session %s is still owed: %w", sessionID, err)
	}
	if oldest == 0 {
		return startSeq, nil
	}
	return min(startSeq, oldest), nil
}

func (s *SessionConsumers) reportNarrowed(sessionID string, dropped []string) {
	s.reportNarrowedAs(sessionID, dropped, true)
}

func (s *SessionConsumers) reportNarrowedAs(sessionID string, dropped []string, confirmed bool) {
	if s.narrowed != nil && len(dropped) > 0 {
		s.narrowed(sessionID, dropped, confirmed)
	}
}

const deleteReadBackTimeout = 2 * time.Second

func (s *SessionConsumers) reportUnansweredDelete(ctx context.Context, sessionID, name string, dropped []string) {
	if len(dropped) == 0 {
		return
	}
	readCtx, cancel := context.WithTimeout(ctx, deleteReadBackTimeout)
	defer cancel()
	_, err := s.info(readCtx, name)
	switch {
	case errors.Is(err, ErrSessionConsumerNotFound):
		s.reportNarrowedAs(sessionID, dropped, true)
	case err != nil:
		s.reportNarrowedAs(sessionID, dropped, false)
	}
}

func (s *SessionConsumers) droppedFilterSubjects(config jetstream.ConsumerConfig, filters []string) []string {
	if s.narrowed == nil {
		return nil
	}
	kept := filterCoverage(filters)
	var dropped []string
	for _, subject := range filterSubjectsOf(config) {
		if kept(subject) {
			continue
		}
		namedOnly := contracts.GithubNamedOnlyFromWildcard(subject)
		if len(namedOnly) != 0 && !slices.ContainsFunc(contracts.GithubSessionTopics(subject), func(filter string) bool {
			return !kept(filter)
		}) {
			for _, part := range namedOnly {
				if !kept(part) {
					dropped = append(dropped, part)
				}
			}
			continue
		}
		dropped = append(dropped, subject)
	}
	slices.Sort(dropped)
	return slices.Compact(dropped)
}

func filterSubjectsOf(config jetstream.ConsumerConfig) []string {
	if config.FilterSubject == "" {
		return slices.Clone(config.FilterSubjects)
	}
	return append(slices.Clone(config.FilterSubjects), config.FilterSubject)
}

func filterCoverage(filters []string) func(subject string) bool {
	tokens := make([][]string, len(filters))
	for i, filter := range filters {
		tokens[i] = strings.Split(filter, ".")
	}
	return func(subject string) bool { return subjectCoveredByFilters(strings.Split(subject, "."), tokens) }
}

// A terminal > covers one or more tokens. Separate filters can cover the shortest
// length and the longer lengths, even when none contains the original pattern.
func subjectCoveredByFilters(subject []string, filters [][]string) bool {
	contains := func() bool {
		return slices.ContainsFunc(filters, func(filter []string) bool { return TokensContain(filter, subject) })
	}
	for !contains() {
		last := len(subject) - 1
		if subject[last] != ">" {
			return false
		}
		subject[last] = "*"
		if !contains() {
			return false
		}
		subject = append(subject, ">")
	}
	return true
}

func (s *SessionConsumers) updated(current jetstream.ConsumerConfig, filters []string) (jetstream.ConsumerConfig, bool) {
	if s.fresh != nil {
		create := s.freshConfig(current.Durable, current.Metadata[SessionIDMetadataKey], current.OptStartSeq, filters, stayIn(current.Metadata))
		if strings.HasPrefix(current.Description, filterUpdateMark) {
			create.Description = current.Description
		}
		return CorrectedConfig(current, create)
	}
	next := current
	s.applySettings(&next, filters)
	return next, !sameSettings(next, current)
}

func sameSettings(a, b jetstream.ConsumerConfig) bool {
	return a.AckWait == b.AckWait &&
		a.MaxAckPending == b.MaxAckPending &&
		a.MaxDeliver == b.MaxDeliver &&
		a.InactiveThreshold == b.InactiveThreshold &&
		a.FilterSubject == b.FilterSubject &&
		slices.Equal(a.FilterSubjects, b.FilterSubjects)
}

type consumerStart struct {
	seq       uint64
	caller    bool
	afterStop bool
	judged    *judgedEnd
	pastEnd   bool
	streamID  string
	mark      string
	unplaced  Unplaced
	lost      deliveredPositions
	handed    uint64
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
// start: the plugin drops repeat frames.
//
// A caller's start above 0 reads the same record, and is lowered to its floor plus one when that
// is lower and the record names the stream's own identity. A client's resume point only rises, so
// a session whose consumer was once created at a clamped start comes back with the same point
// past the stream's end, and without the record it would be clamped again, to the stream's first
// sequence, and handed again every message the stream holds on its filters, the ones it acked
// included; the record's floor is where the messages stored while it was away begin. A pending
// start is not lowered to the record: it is the floor of the consumer the restart deleted, which is
// newer than any record that leaves it pending (latestPendingStart). A read of the record that
// fails fails the create (resumeFloor). Where a start of 0 or a caller's finds no record of this
// stream and is not clamped, it is lowered to the oldest stored message that the session is still
// owed (SetOwed).
//
// Whatever its source, the start is never past the sequence after the stream's last: a start past
// the end of the read it was fixed from is held to later reads, made until one catches it up or
// the wait's bound has passed, and is set to the last read's first sequence (firstStart) only once
// the stream is known to have lost messages (judgeEnd). Until then the create fails with
// ErrOldStreamEnd and sends nothing. A stream of one copy lost them where its end is before the
// start. A stream of more copies lost them where it stored a message later than its first answer at
// a sequence before the start, or where the end that it names has not moved for two minutes. A
// restart's start that its keep check already judged that way (start.judged) is set to the first
// sequence of the read that judged it, with no wait of its own. The read that settled the start is the one the answer's Gap, StreamID
// and LastSeq come from. A start that is not past the stream's real end is clamped in one case
// only: a restart whose consumer is gone read another stream for its record than at its first read,
// so its start names a sequence of the old stream (recordRestartFloor). A clamped create reports the
// moved start as StartSeq, the sequence before it as AckFloor, and Clamped true, for which a
// registration is answered gap: true (cmd/listener consumerFor).
//
// The clamp's target is the stream's first sequence, as Kafka's earliest reset policy starts a
// consumer whose offset is out of range, because a client reports only sequences the server
// handed it: a start past the end says the stream's sequences went back since then, as when a
// one-copy stream lost every message, and the messages now at those sequences were stored after
// that and never handed to the session. Started at the stream's first sequence, the first message
// the consumer hands over is the first the stream holds on its filters, so none of them is
// skipped, and the session's plugin drops by identity any it was handed before. A session that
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
// created at, the stream's first sequence (consumer_start). A create that fails - an error the
// server answered, a consumer another call created first (jetstream.ErrConsumerExists, which Ensure
// then updates) - writes neither, so each line is one create the server confirmed.
//
// Each own subject is one session's alone and no message can be stored there before the session id
// exists, so that start reaches back no further than the session itself and hands it what was
// stored for it before it could register: a message published while its NATS connection was down,
// one that raced its first registration, or a copy on one of its per-session forms stored before
// anything reached its agent subject. A session whose consumer was deleted and whose resume record
// still matches the stream starts at that floor plus one and is handed nothing it had acked.
func (s *SessionConsumers) create(ctx context.Context, sessionID, name string, filters []string, start consumerStart) (SessionConsumerStart, error) {
	planned, err := s.planCreate(ctx, sessionID, name, filters, start)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	return planned.send(ctx)
}

type SessionConsumerCreate struct {
	Start SessionConsumerStart

	sent         *SentCreate
	s            *SessionConsumers
	sessionID    string
	config       jetstream.ConsumerConfig
	lowered      bool
	asked, floor uint64
	recordStream string
	markStream   string
	clamped      bool
	unclamped    uint64
	bound        sessionStreamState
	told         atomic.Bool
}

func (s *SessionConsumers) planCreate(ctx context.Context, sessionID, name string, filters []string, start consumerStart) (*SessionConsumerCreate, error) {
	var state sessionStreamState
	var err error
	if start.judged != nil {
		state = start.judged.read
	} else if state, err = s.streamState(ctx); err != nil {
		return nil, err
	}
	if start.streamID != "" && state.id != "" && state.id != start.streamID {
		start.pastEnd = true
	}
	back := s.returnOf(sessionID)
	var record SessionResumeRecord
	var recorded bool
	startSeq := start.seq
	asks := startSeq == 0 || start.caller
	if asks {
		if record, recorded, err = s.resumeRecordBy(ctx, sessionID, state.id, s.client.LastStoredMessage, back); err != nil {
			return nil, err
		}
	}
	handed := s.handedOutOf(name)
	if last := max(record.HandedOut, start.lost[state.id]); last > handed.last {
		handed.last = last
		s.setHandedOut(name, handed)
	}
	asked, lowered := startSeq, false
	noPlace := start.unplaced != AtOwnStart && !recorded && (startSeq == 0 || start.caller)
	switch {
	case noPlace && start.unplaced == NotCreated:
		return nil, fmt.Errorf("%w: %s", ErrPlaceUnknown, name)
	case noPlace:
		startSeq = state.firstStart()
	case recorded && record.ofReturn:
		startSeq = max(record.Floor+1, state.firstStart())
		lowered = startSeq < asked
	case startSeq > 0:
		if recorded && record.Floor+1 < startSeq {
			startSeq, lowered = record.Floor+1, true
		}
	case recorded:
		startSeq = record.Floor + 1
	case start.afterStop:
		startSeq = state.firstStart()
	default:
		if startSeq, err = s.firstOwnMessage(ctx, sessionID, state.lastSeq+1); err != nil {
			return nil, err
		}
	}
	startSeq = back.NotBefore(state.id, startSeq)
	unclamped := startSeq
	bound, clamped := state, true
	if !start.pastEnd && (start.judged == nil || start.judged.seq != startSeq) {
		if bound, clamped, err = s.pastStreamEnd(ctx, sessionID, state, startSeq); err != nil {
			return nil, err
		}
	}
	if clamped {
		startSeq = bound.firstStart()
	} else if asks && !recorded {
		if startSeq, err = s.startAtOwed(ctx, sessionID, bound, startSeq); err != nil {
			return nil, err
		}
	}
	config := jetstream.ConsumerConfig{
		Durable:       name,
		DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:   startSeq,
	}
	s.applySettings(&config, filters)
	answer := SessionConsumerStart{Name: name, StartSeq: startSeq, Gap: startSeq < bound.firstSeq, Clamped: clamped, StreamID: bound.id, AckFloor: startSeq - 1, FirstSeq: bound.firstSeq, LastSeq: bound.lastSeq, LostDelivered: start.lost[bound.id], Unplaced: noPlace}
	if through := handed.through(bound.lastSeq); !clamped && through >= startSeq {
		answer.HandedOut = through
		config.Metadata = map[string]string{handedOutMetadataKey: strconv.FormatUint(through, 10)}
	}
	config.Metadata = withStay(config.Metadata, back.Stay)
	var markStream string
	if start.mark != "" {
		markStream = state.id
		if clamped {
			markStream = bound.id
		}
	}
	if recorded && record.Restart != "" {
		start.mark = record.Restart
	}
	config.Metadata = withRestartMark(config.Metadata, start.mark, markStream)
	made := answer
	made.Created = true
	planned := &SessionConsumerCreate{Start: answer, sent: &SentCreate{Plan: made}, s: s, sessionID: sessionID, config: config, markStream: markStream}
	planned.lowered, planned.asked, planned.floor, planned.recordStream = lowered, asked, record.Floor, state.id
	planned.clamped, planned.unclamped, planned.bound = clamped, unclamped, bound
	return planned, nil
}

func (c *SessionConsumerCreate) Send(ctx context.Context) (SessionConsumerStart, error) {
	ctx, taken := withConsumerSteps(ctx)
	start, err := c.send(ctx)
	start.Steps = taken.steps
	if err == nil {
		c.s.setPendingStart(c.Start.Name, 0)
	}
	c.s.setUntoldGap(c.sessionID, err != nil && c.Start.Unplaced)
	return start, err
}

func (s *SessionConsumers) sendCreate(ctx context.Context, name string, start SessionConsumerStart, told *atomic.Bool, config jetstream.ConsumerConfig) (*jetstream.ConsumerInfo, error) {
	return s.aroundCreateForTest(name, func() (*jetstream.ConsumerInfo, error) {
		if s.fresh != nil {
			return s.upsert(ctx, name, config, "create")
		}
		began, ok := s.beginCreate(name, start, told, config.Metadata[restartMarkStreamMetadataKey] != "")
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrSessionConsumerCreating, name)
		}
		sent := new(atomic.Bool)
		info, err := s.upsert(context.WithValue(ctx, requestSentKey{}, sent), name, config, "create")
		if !sent.Load() || !createUnanswered(err) {
			s.settleCreate(name, began)
		}
		return info, err
	})()
}

type requestSentKey struct{}

func createUnanswered(err error) bool {
	var elapsed windowElapsed
	return sendUnanswered(err) || errors.Is(err, ErrPublishUnconfirmed) || errors.As(err, &elapsed)
}

type sentCreate struct {
	at       time.Time
	start    SessionConsumerStart
	told     *atomic.Bool
	found    bool
	fromMark bool
}

func (s *SessionConsumers) beginCreate(name string, start SessionConsumerStart, told *atomic.Bool, fromMark bool) (sent sentCreate, ok bool) {
	sent = sentCreate{at: s.client.ownClock().Now(), start: start, told: told, fromMark: fromMark}
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if earlier, ok := s.creating[name]; ok && !earlier.found {
		return sentCreate{}, false
	}
	if s.creating == nil {
		s.creating = map[string]sentCreate{}
	}
	s.creating[name] = sent
	return sent, true
}

func (s *SessionConsumers) createSent(name string) (sentCreate, bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	sent, ok := s.creating[name]
	return sent, ok
}

func (s *SessionConsumers) createUnderWay(name string) (sentCreate, bool) {
	sent, ok := s.createSent(name)
	return sent, ok && !sent.found
}

func (s *SessionConsumers) settleCreate(name string, sent sentCreate) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.creating[name].at.Equal(sent.at) {
		delete(s.creating, name)
	}
}

func (s *SessionConsumers) findCreate(name string, sent sentCreate, start uint64) {
	if start != sent.start.StartSeq && s.client.ownClock().Now().Sub(sent.at) < unansweredCreateSettles {
		return
	}
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.creating[name].at.Equal(sent.at) {
		sent.found = true
		s.creating[name] = sent
	}
}

func (s *SessionConsumers) loseCreate(name string, sent sentCreate) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if !s.creating[name].at.Equal(sent.at) {
		return
	}
	delete(s.creating, name)
	pending, ok := s.pending[name]
	if sent.fromMark || ok && pending <= sent.start.StartSeq {
		return
	}
	read, known := s.pendingRead[name]
	if !known {
		read = ConsumerRead{Created: sent.at, At: sent.at}
	}
	s.setPendingStartLocked(name, sent.start.StartSeq)
	s.setPendingReadLocked(name, read)
	if sent.start.Clamped && !sent.told.Load() {
		s.setPendingPastEndLocked(name)
	}
}

// CreateUnderWay reports whether a create of sessionID's consumer was sent and can still be made: it
// brought no answer, and no read of the consumer (Info) has settled it since. A second create of a
// consumer while the server still makes the first can leave the consumer hanging, so none is sent
// meanwhile (ErrSessionConsumerCreating).
//
// A create was sent once the NATS client took it without an error. nats.go returns an error only for a
// message that it did not write whole, which no server takes.
//
// A read settles the create where it finds a consumer with the create's own start, and each read does
// 60 s or more after the create was sent. One that finds no consumer then shows that the create was
// lost, and its start becomes the pending start at which the next RestartAtFloor or registration makes
// the consumer, unless an earlier one is pending already. The next create too answers Clamped where the
// lost one did and no answer told the session of that loss (LossTold). A consumer with another start is
// another call's, so it settles nothing before those 60 s have passed: to make it again would send a
// second create beside this one. A younger "not found" proves nothing:
// nats-server also answers it for a consumer that it is still making, for a create that its meta group
// has still to apply, and from a new meta leader that has still to catch up.
//
// In the fresh naming mode the answer is always false: no two creates there share a name, and the
// session's selection record holds the one under way. A nil SessionConsumers has sent none.
func (s *SessionConsumers) CreateUnderWay(sessionID string) bool {
	_, underWay := s.StartUnderWay(sessionID)
	return underWay
}

// StartUnderWay returns the start of the create of sessionID's consumer that is under way, and false
// when none is (CreateUnderWay). Its PriorCreated is the creation time of the consumer that the create
// replaces, and zero where this listener deleted none for it.
func (s *SessionConsumers) StartUnderWay(sessionID string) (SessionConsumerStart, bool) {
	name, ok := SessionConsumerName(sessionID)
	if !ok || s == nil || s.fresh != nil {
		return SessionConsumerStart{}, false
	}
	sent, underWay := s.createUnderWay(name)
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	sent.start.PriorCreated = s.pendingRead[name].Created
	return sent.start, underWay
}

// LossTold records that the answer 200 to a registration of sessionID has left while the create of its
// consumer is under way. Where that create starts after a loss (Clamped), the answer tells the session
// of the loss, or the session's record keeps it for a later notice. So where the create is lost, the
// one that replaces it does not answer Clamped for that loss. A refusal tells the session nothing, and
// neither does an answer that did not leave.
func (s *SessionConsumers) LossTold(sessionID string) {
	name, ok := SessionConsumerName(sessionID)
	if !ok || s == nil {
		return
	}
	if sent, underWay := s.createUnderWay(name); underWay {
		sent.told.Store(true)
	}
}

func (c *SessionConsumerCreate) send(ctx context.Context) (SessionConsumerStart, error) {
	s, name := c.s, c.Start.Name
	takeStep(ctx, c.SentStep())
	c.sent.Sends()
	info, err := s.sendCreate(ctx, name, c.Start, &c.told, c.config)
	c.sent.Answers(info, err)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	if c.markStream != "" {
		state, err := s.streamState(ctx)
		if err != nil {
			return SessionConsumerStart{}, fmt.Errorf("bus: read the stream that session consumer %s was made on from a restart's mark: %w", name, err)
		}
		if state.id != c.markStream {
			return SessionConsumerStart{}, fmt.Errorf("%w: %s planned on %q, the stream is %q", errMadeOnAnotherStream, name, c.markStream, state.id)
		}
	}
	s.forgetEnd(endOf{sessionID: c.sessionID})
	s.takeBackRestartRecord(ctx, c.sessionID, name)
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
	start.Created, start.CreatedAt = true, info.Created
	return start, nil
}

// SessionOwnSubjects is every filter subject that carries sessionID's own messages: its agent
// subject in either form and the four per-session forms under any project or repository. The two
// envoy lanes are among them whether or not the deployed stream captures them.
func SessionOwnSubjects(sessionID string) []string {
	return slices.Concat(contracts.TopicForms(contracts.LegacyAgentSubject(sessionID)), native.PerSessionFormFilters(sessionID))
}

func (s *SessionConsumers) firstOwnMessage(ctx context.Context, sessionID string, none uint64) (uint64, error) {
	ctx = WithStoredReadOwner(ctx, AgentReadOwner, sessionID)
	first := none
	for _, subject := range SessionOwnSubjects(sessionID) {
		info, err := s.client.filteredStreamInfo(ctx, subject, math.MaxInt32)
		if err != nil {
			return 0, fmt.Errorf("read %s: %w", subject, err)
		}
		if *info.Total == 0 {
			continue
		}
		switch stored, err := s.client.NextStoredMessage(ctx, subject, 1); {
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
	Counting bool                `json:"counting"`
	Error    *jetstream.APIError `json:"error"`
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
	info, err := s.standing(ctx, name)
	if errors.Is(err, ErrSessionConsumerNotFound) {
		s.setFilterUnanswered(name, unansweredFilter{})
	}
	return info, err
}

func (s *SessionConsumers) standing(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	return s.aroundInfoForTest(name, func() (*jetstream.ConsumerInfo, error) {
		return s.readInfo(ctx, name)
	})()
}

func (s *SessionConsumers) readInfo(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	sent, underWay := s.createUnderWay(name)
	watched, counting := WatchCounting(ctx)
	info, err := s.client.consumerInfo(watched, name)
	var refused *jetstream.APIError
	if !errors.As(err, &refused) {
		if err == nil && underWay {
			s.findCreate(name, sent, info.Config.OptStartSeq)
		}
		if err == nil && counting.Load() {
			info.NumPending = 0
		}
		return info, err
	}
	if refused.ErrorCode == jetstream.JSErrCodeConsumerNotFound {
		if underWay && s.client.ownClock().Now().Sub(sent.at) >= unansweredCreateSettles {
			s.loseCreate(name, sent)
		}
		return nil, fmt.Errorf("%w: %s", ErrSessionConsumerNotFound, name)
	}
	return nil, fmt.Errorf("bus: read session consumer %s: %w", name, refused)
}

type consumerConfigRequest struct {
	Stream string                    `json:"stream_name"`
	Config *jetstream.ConsumerConfig `json:"config"`
	Action string                    `json:"action"`
}

func (c *Client) upsertConsumer(ctx context.Context, name string, config jetstream.ConsumerConfig, action string) (*jetstream.ConsumerInfo, error) {
	request := consumerConfigRequest{Stream: Stream, Config: &config, Action: action}
	var response consumerResponse
	if err := c.consumerRequest(ctx, consumerAPI("CREATE", name), request, &response); err != nil {
		return nil, err
	}
	if response.Error != nil {
		eventline.APIErrorCode("Client.upsertConsumer", "CONSUMER.CREATE", int(response.Error.ErrorCode))
		return nil, response.Error
	}
	return &response.ConsumerInfo, nil
}

var (
	consumerReadRepeatsAfter = [...]time.Duration{2 * time.Second, 3 * time.Second}
	openConsumerReadRepeats  = make(chan struct{}, 2)
)

const consumerReadRepeatWait = 250 * time.Millisecond

type consumerRead struct {
	response consumerResponse
	err      error
}

func (c *Client) consumerInfo(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	reads := make(chan consumerRead, 1+len(consumerReadRepeatsAfter))
	ask := func() {
		var read consumerRead
		read.err = c.consumerRequest(ctx, consumerAPI("INFO", name), nil, &read.response)
		reads <- read
	}
	clk := c.ownClock()
	began := clk.Now()
	repeats := consumerReadRepeatsAfter[:]
	timer := clk.NewTimerAt(began.Add(repeats[0]))
	defer timer.Stop()
	var places chan<- struct{}
	endRepeat := func() {
		places = nil
		if repeats = repeats[1:]; len(repeats) > 0 {
			timer.ResetAt(began.Add(repeats[0]))
		} else {
			timer.Stop()
		}
	}
	go ask()
	for requests := 1; ; {
		select {
		case read := <-reads:
			if requests > 1 {
				c.log().Info("consumer read asked again, since no server had answered it",
					slog.String("consumer", name),
					slog.Int("requests", requests),
					slog.Int64("waited_ms", clk.Now().Sub(began).Milliseconds()),
					slog.Bool("answered", read.err == nil))
			}
			if read.err != nil {
				return nil, read.err
			}
			if read.response.Error != nil {
				eventline.APIErrorCode("Client.consumerInfo", "CONSUMER.INFO", int(read.response.Error.ErrorCode))
				return nil, read.response.Error
			}
			if counting, ok := ctx.Value(countingKey{}).(*atomic.Bool); ok {
				counting.Store(read.response.Counting)
			}
			return &read.response.ConsumerInfo, nil
		case <-timer.C():
			if places != nil {
				endRepeat()
				continue
			}
			places = openConsumerReadRepeats
			timer.ResetAt(began.Add(repeats[0] + consumerReadRepeatWait))
		case places <- struct{}{}:
			requests++
			go func() {
				defer func() { <-openConsumerReadRepeats }()
				ask()
			}()
			endRepeat()
		}
	}
}

var errDeleteUnanswered = errors.New("bus: the delete of a session consumer brought no answer")

func (s *SessionConsumers) delete(ctx context.Context, name string) (bool, error) {
	var response struct {
		Error *jetstream.APIError `json:"error"`
	}
	send := s.aroundDeleteForTest(name, func() error {
		return s.client.consumerRequest(ctx, consumerAPI("DELETE", name), nil, &response)
	})
	err := send()
	if errors.Is(err, ErrConsumerNotGranted) {
		return false, err
	}
	if err != nil {
		return false, fmt.Errorf("%w: %s: %w", errDeleteUnanswered, name, err)
	}
	if response.Error != nil {
		eventline.APIErrorCode("SessionConsumers.delete", "CONSUMER.DELETE", int(response.Error.ErrorCode))
		if response.Error.ErrorCode == jetstream.JSErrCodeConsumerNotFound {
			s.setFilterUnanswered(name, unansweredFilter{})
			return false, nil
		}
		return false, fmt.Errorf("bus: delete session consumer %s: %w", name, response.Error)
	}
	s.setFilterUnanswered(name, unansweredFilter{})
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
