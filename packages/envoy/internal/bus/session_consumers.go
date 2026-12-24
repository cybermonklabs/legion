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

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsversion"
)

// The settings of every session consumer (SessionConsumers).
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

// InactiveThresholdFor is the inactive threshold a listener running these windows gives every
// session consumer it creates, passing it at the connection (ConnectSessionConsumers), in place of
// SessionConsumerInactiveThreshold: the threshold that stands above the sweep's worst bound, so
// the server never removes a consumer the sweep would have deleted itself.
//
// The inequality it keeps is threshold > recordLife + reapInterval + sweepInterval, and each
// term is a window the sweep waits out. A listener that dies with its sessions stops their pulls
// at once, so the server's clock starts there, while another listener deletes a consumer only
// once the session's record has left the envoy_sessions bucket: recordLife after that session's
// last registration, which is how long the record can stand (the caller passes the larger of
// session.GoneHorizon and the bucket's MaxAge, since either can be the one that drops it last);
// then up to one reapInterval, the session reaper's period, before the pass that drops it runs;
// then up to one sweepInterval, since each way the record leaves is acted on within one interval
// of the sweep: the reaper's delete takes the consumer with the record, or keeps the name of a
// consumer whose delete failed for the next interval's delete by that name, and a record the
// bucket's MaxAge drops arms the next pass of the sweep, which lists and deletes the consumer.
// The margin above them is inactiveThresholdMargin.
//
// Why the inequality matters is what the two deletes differ in: the sweep records the consumer's
// ack floor on the session's resume lane before it deletes (SessionResumeSubject), and the
// server's own removal records nothing, so a session whose consumer the server removed and that
// comes back by id is created again at the stream's end and loses every message stored while it
// was away.
//
// It is total: an argument that is zero or negative counts as zero, and the result is never
// below SessionConsumerInactiveThreshold, so no configuration makes the threshold smaller than
// that floor.
func InactiveThresholdFor(recordLife, reapInterval, sweepInterval time.Duration) time.Duration {
	bound := max(recordLife, 0) + max(reapInterval, 0) + max(sweepInterval, 0)
	return max(SessionConsumerInactiveThreshold, bound+inactiveThresholdMargin)
}

const sessionConsumerPrefix = consumernames.SessionFixedPrefix

// ErrConsumerNotGranted is wrapped, with the server's refusal (ErrPublishDenied), by a consumer API
// call of this package (consumerRequest) the connection's NATS user may not make: a hub whose grant
// predates session consumers refuses their info, create and delete, and the adoption check's read
// of a candidate (ConsumerAdoptable) the same way. The listener refuses such a session's
// registration 503 no_grant and writes nothing - no interest row, no session entry - logging one
// WARN for the episode and then answering for ten minutes without a further server call.
var ErrConsumerNotGranted = errors.New("bus: the NATS user may not manage session consumers")

// ErrConsumerLimitReached is wrapped by the create of a session consumer the server refused
// because the stream already holds as many consumers as its max_consumers allows
// (jetstream.ErrMaximumConsumersLimit, JSErrCodeMaximumConsumersLimit). The cause is the stream's
// own setting, not this connection's grant and not the session: every session whose consumer
// exists keeps receiving, and only a session whose consumer has to be created is refused, until
// an operator raises max_consumers. The listener refuses such a registration 503 consumer_limit
// and writes nothing - no interest row, no session entry.
var ErrConsumerLimitReached = errors.New("bus: the stream holds as many consumers as its max_consumers allows")

// ErrConsumerWriteUnconfirmed is wrapped, with the server's answer, by a session consumer's create
// or update (upsert) that the hub answered 503 err_code 10008, "JetStream system temporarily
// unavailable". That answer does not say the write was not made: every server takes the JetStream
// API on a plain subscription (nats-server v2.15.3 server/jetstream_api.go setJetStreamExportSubs,
// sysSubscribe of $JS.API.>, with no queue group), so a member that knows no meta leader answers
// so at once (jsConsumerCreateRequest) while the meta leader takes the same request and may apply
// it. A caller counts such a write as one that may have landed, as it counts one whose answer was
// lost.
var ErrConsumerWriteUnconfirmed = errors.New("bus: the hub answered a session consumer write that JetStream is temporarily unavailable, which leaves open whether the write was made")

const clusterNotAvailable jetstream.ErrorCode = 10008

// ErrSessionConsumerNotFound is returned by a call on a session consumer the stream does not hold:
// never created, deleted, or removed by the server after SessionConsumerInactiveThreshold.
var ErrSessionConsumerNotFound = errors.New("bus: no session consumer")

// ErrNoSessionConsumerName is returned for a session id no consumer can be named after
// (SessionConsumerName).
var ErrNoSessionConsumerName = errors.New("bus: a session id no consumer can be named after")

// ErrNoStreamID is returned for a stream that carries no StreamIDMetadataKey metadata (StreamID).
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

// SessionConsumers manages the stream's session consumers, one durable pull consumer per session
// (SessionConsumerName), and pulls their messages, on a connection of its own (ConnectSessionConsumers).
//
// Each consumer's info, create and delete are requests the bus confirms as a role forward's
// publish is confirmed (requestConfirmed), so a call the NATS user may not make returns
// ErrConsumerNotGranted as soon as the server refuses it; the jetstream package's own requests
// wait out their whole timeout for an answer a refused request never gets. The configuration and
// the answers are the jetstream package's types. A pull (SessionPull) sends its own pull
// requests, so starting one costs no API call.
//
// Every request it sends goes through requestConfirmed or its gated form (requestGated): a
// consumer's info, create, update and delete, the consumer list, the stream read and each
// stored-message read. A request made while the connection is down, nats.go reconnecting it or
// having closed it, answers ErrRequestLostWithConnection at once, unsent, and so does a pull
// started then: the wait for the connection is the caller's (ConnectSessionConsumers says why). A
// request that fails while the connection is still not connected fails as ErrReconnecting, `bus:
// NATS is reconnecting`, and one whose reply a drop cuts off as ErrRequestLostWithConnection. The
// listener answers either unanswered error as a bus that did not answer (cmd/listener
// sessionDelivery.refused), not as a consumer it could not make.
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
	resetFault                 func(consumer string) error
	updateFault                func(consumer string) error
	deleteAnswerFault          func(consumer string) error
	deleteSendFault            func(consumer string) error
	infoFault                  func(consumer string) error
	recordFault                func(sessionID string) error
	pauseHold                  func(consumer string)
	fences                     chan struct{}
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

	// repairs is the fixed mode's repair claims (consumer_repairs.go): the claims' memory of this
	// instance, and the creation time of each session consumer it last read, which a pull of that
	// consumer carries (SessionPull).
	repairs *consumerRepairs
}

// ConnectSessionConsumers opens SessionConsumers on a Client of its own, named
// "envoy-session-consumers" unless options name it: it connects as Connect does, as the NATS user,
// through the proxy and under the remote-NATS rule the environment names, reconnects forever, and
// dials a replacement for a connection nats.go gave up on. A pull (Pull) in progress when that
// client's connection is lost -- nats.go reporting it dropped, a reconnect in place, a close, or
// a connection dialled to replace a closed one -- ends with ErrSessionPullReconnected, and its
// caller pulls again (SessionPull.take). A disconnect alone ends the pull, at nats.go's report of
// it (connWatch.lostRequest), rather than at the reconnect that follows or with
// ErrSessionPullStalled once it has heard nothing for twice sessionPullHeartbeat.
//
// Every consumer this handle creates or updates carries inactiveThreshold, and
// SessionConsumerInactiveThreshold when that is zero or negative: the listener passes the
// threshold its own session windows derive (InactiveThresholdFor), so a deployment whose session
// records outlive the default windows keeps each consumer until its own sweep can delete it and
// record the resume floor. It is a parameter rather than a connect option because it is this
// constructor's setting alone, where a ConnectOption is every program's; taking it here means no
// consumer is created before the deployment's threshold is in hand, and nothing writes that
// field while a create reads it.
//
// logger is where every create on this handle writes what it did to its start (create): the
// INFO line of a caller's start it lowered to the session's resume record, and the WARN line of
// a start past the stream's end it created at the stream's first sequence instead; and where
// every resume record it writes logs the WARN line of a floor past the stream's end it recorded
// at the sequence before the stream's first (recordResumeFloorAt). A nil logger stands for the
// client's own (WithLogger, else where slog.Default() points at each line). The listener passes
// its own JSON logger (cmd/listener connectSessionDelivery, logging.Logger.Slog), so those lines
// carry its machine_id as its other session-consumer lines do, and it never sets the default
// instead (store.WithLogger says why). It is a parameter for the reason inactiveThreshold is: no
// create or record runs before the logger is set, and nothing writes the field while either reads
// it.
//
// Its client answers a request made while its connection is down, nats.go reconnecting it or having
// closed it, with ErrRequestLostWithConnection at once, unsent, rather than waiting for the
// reconnect or dialling a replacement first (withLossAtOnce, connForRequest): every caller of a
// SessionConsumers call holds something - a session's lock, the shared stream read, a relay's
// restart turn - that a wait for the connection made inside the call would hold for the whole
// outage. The wait is the caller's, made once it has let go of what it holds (Reconnected, which
// dials a closed connection's replacement).
//
// A server that can skip a message on a consumer filtering on a wildcard and a literal at the same
// token is refused, naming its version and the fixed releases (natsversion.ConnectedRefusal, which
// decides on a version the connection reports and waits out one that reports none): every session
// consumer filters on its agent subject in both forms, notifications.agent.<session> beside
// notifications.agent.*.<session>, and on such a server it would lose the session's old-form
// messages behind other sessions' traffic with no error. The listener calls this at its start and
// ends the process on the error, so it refuses to start against such a server.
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
		// The server refuses a pull whose heartbeat is above half its expiry, so a test build's
		// shorter L shortens the heartbeat with it.
		pullHeartbeat: min(sessionPullHeartbeat, pullExpires/2),
		pullClock:     client.pullClock,
		fences:        make(chan struct{}, sessionFenceLimit),
		logger:        cmp.Or(logger, client.log()),
	}
	s.repairs = newConsumerRepairs(client, s.logger)
	if client.consumerNames == consumernames.ModeFresh {
		s.fresh = newFreshSessions(s)
	}
	return s
}

// Close closes the connection; a pull in progress ends.
func (s *SessionConsumers) Close() { s.client.Close() }

// SetCreateFault makes every consumer create call fault(consumer name) first and fail, unsent,
// with the error it returns; nil removes it. It is a seam for tests, which fail the create of a
// past-end repair after its delete, or of a registration; nothing else sets it.
func (s *SessionConsumers) SetCreateFault(fault func(consumer string) error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.createFault = fault
}

// SetResetFault makes every consumer RESET call fault(consumer name) first and fail, unsent, with
// the error it returns; nil removes it. It is a seam for tests, which fail a restart's or a
// hand-over's RESET; nothing else sets it.
func (s *SessionConsumers) SetResetFault(fault func(consumer string) error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.resetFault = fault
}

// SetUpdateFault makes every consumer update call fault(consumer name) first and fail, unsent,
// with the error it returns; nil removes it. It is a seam for tests, which deny a filter repair's
// update as a hub's grant denies it (ErrConsumerNotGranted around ErrPublishDenied,
// consumerRequest); nothing else sets it.
func (s *SessionConsumers) SetUpdateFault(fault func(consumer string) error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.updateFault = fault
}

// ForceReconnect has nats.go reconnect the connection in place, as it does when the server drops
// it: every pull in progress ends (ErrSessionPullReconnected, SessionPull.take) and its caller
// pulls again. It is a seam for tests, which measure what a relay does with a lost pull; nothing
// else calls it.
func (s *SessionConsumers) ForceReconnect() error { return s.client.Conn.ForceReconnect() }

// CloseConnection closes the client's connection as nats.go closes one it gives up on, with the
// client still running, so the client's recovery and its callers' waits (Reconnected) dial its
// replacement. It is a seam for tests, which put a session consumer call under or in front of a
// closed connection; nothing else calls it.
func (s *SessionConsumers) CloseConnection() { s.client.Connection().Close() }

// SetDeleteAnswerFault makes every consumer delete the server answered call fault(consumer name)
// and, when it returns an error, return that error in place of the answer, as a delete whose
// answer was lost after the server applied it does; nil removes it. SetDeleteSendFault makes every
// consumer delete call fault(consumer name) first and, when it returns an error, return that error
// unsent, as a delete that never reached the server does; nil removes it. SetInfoFault makes every
// consumer info read call fault(consumer name) first and fail, unsent, with the error it returns;
// nil removes it. They are seams for tests, which lose a past-end repair's delete answer, with the
// delete applied or not, and fail the read back of it; nothing else sets them.
func (s *SessionConsumers) SetDeleteAnswerFault(fault func(consumer string) error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.deleteAnswerFault = fault
}

// SetDeleteSendFault: see SetDeleteAnswerFault.
func (s *SessionConsumers) SetDeleteSendFault(fault func(consumer string) error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.deleteSendFault = fault
}

// SetInfoFault: see SetDeleteAnswerFault.
func (s *SessionConsumers) SetInfoFault(fault func(consumer string) error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.infoFault = fault
}

// SetFlushObserver has every pull started after it tell observe how the flush its Detach sends
// after the drain's UNSUB ended (SessionPullFlushEnd); nil removes it. It is a seam for tests,
// which observe how each flush ended and coordinate on it; nothing else sets it.
func (s *SessionConsumers) SetFlushObserver(observe func(SessionPullFlushEnd)) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.flushEnded = observe
}

// SetDrainObserver has every pull started after it call observe once, when its Detach has begun
// the drain of the pull's inbox subscription and before it waits for that drain under its
// caller's context (the flush that confirms it, and the drain's own end); nil removes it. It is a
// seam for tests, which end a first Detach's context once its drain has begun on a link they hold;
// nothing else sets it.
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

// SetAckWait makes every consumer this handle creates or updates use wait for its acknowledgement
// window, in place of SessionConsumerAckWait. It is a seam for tests that keep automatic
// redelivery beyond their deadline; nothing else sets it. It is set once, before the handle
// creates or updates any consumer; nothing reads the field while it is written.
func (s *SessionConsumers) SetAckWait(wait time.Duration) { s.ackWait = wait }

// SetBeforeNextPull has every pull started after it call hold(sessionID) before each pull request
// it sends after its first, once the request before it has ended (SessionPull.Next), so a test
// holds a relay with no pull request of it waiting at the server; nil removes it. It is a seam for
// tests, and nothing else sets it.
func (s *SessionConsumers) SetBeforeNextPull(hold func(sessionID string)) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.beforeNextPull = hold
}

// SetMaxAckPending makes every consumer this handle creates or updates deliver at most n of its
// session's messages before one is acked, in place of SessionConsumerMaxAckPending: an edge
// listener holds its sessions' frames in flight to what a relay socket buffers for a client
// (cmd/listener relayEdgeInFlight), so a client that reads promptly is never sent more at once
// than its socket holds. A consumer created with another bound is updated to n by the next ensure
// (updated compares it). It is set once, before the handle creates or updates any consumer;
// nothing reads the field while it is written.
func (s *SessionConsumers) SetMaxAckPending(n int) { s.maxAckPending = n }

// Drain drains the connection, letting acks already sent reach the server, within timeout.
func (s *SessionConsumers) Drain(timeout time.Duration) error { return s.client.Drain(timeout) }

// Publish publishes msg over core NATS on the connection: a relay frame on a session's
// DeliverSubject, which the stream does not store, so it travels on the connection the frame's
// message was pulled and is answered on. It waits for a connection nats.go is replacing until ctx
// ends, except under a ctx its caller marks as made under a lock (WithLockHeld), as the relay's
// probe of a paused session sends under the session's lock: there a connection that is down answers
// the loss at once, unsent (connForRequest), so the caller lets its lock go before it waits for the
// connection. An unmarked caller, the relay's delivery path, holds nothing across the wait, and its
// frame goes out on the connection that comes back.
//
// A frame whose headers and data together are past the server's max payload is refused before the
// wait for a connection (Client.checkSend), as ErrTooLarge naming its size and the bound
// (*MessageTooLargeError): a stored message that fits the limit alone can still make such a frame
// once the relay adds its headers, and every send of it is refused again. nats.go's own refusal,
// which a frame meets only when the client had not read the bound of the server it reached, is
// named the same way (Client.refused). A frame the connection dropped under after the wait is
// refused as ErrReconnecting (Reconnecting).
func (s *SessionConsumers) Publish(ctx context.Context, msg *nats.Msg) error {
	if err := s.client.checkSend(msg); err != nil {
		return err
	}
	admit := s.client.ensureConnWithContext
	if LockHeld(ctx) {
		admit = s.client.connForRequest
	}
	if err := admit(ctx); err != nil {
		return err
	}
	return s.client.refused(s.client.Connection().PublishMsg(msg), msg)
}

// NewInbox names a new inbox on the connection, under its inbox prefix (WithInboxPrefix): the
// subject a relay frame's receipts are answered on, which SubscribeReplies subscribes.
func (s *SessionConsumers) NewInbox() string { return s.client.Connection().NewInbox() }

// SubscribeReplies subscribes handler over core NATS to subject, typically a reply-inbox wildcard,
// on the connection, and keeps the subscription across a reconnect and on a connection dialled to
// replace a closed one (Client.SubscribeCore). It is the connection's one core subscription: a
// second call on another subject is refused with ErrSubscriptionHeld. It returns once the server
// holds the subscription: its flush waits up to the client's request wait, nats.go's 10 s for a
// client that set none (flushWithinRequestWait).
func (s *SessionConsumers) SubscribeReplies(subject string, handler nats.MsgHandler) error {
	if _, err := s.client.SubscribeCore(subject, handler); err != nil {
		return err
	}
	return s.client.flushWithinRequestWait(s.client.Connection(), "the reply subscription to "+subject)
}

// SessionConsumerStart is what Ensure or RestartAtFloor did to a session's consumer.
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

// Ensure makes sessionID's consumer carry the session consumer settings and the filters subjects
// reduce to (SessionConsumerFilters), and creates it when the stream holds none.
//
// An existing consumer's filters and settings are updated, changing nothing when both already
// match, and it keeps its position: the next stream sequence it examines. A newly followed subject
// starts there. The server moves that position only when the consumer looks for its next message,
// at each pull request and each message stored on one of its filters (nats-server v2.10.29 signals
// a consumer only for those), so a message stored on the new subject after the consumer last
// looked, and before the update, is delivered too.
//
// A missing consumer is created at the first of these the call has: the start a past-end repair of
// it (RestartAtFloor, repairPastEnd) on this SessionConsumers left pending, because that repair
// deleted the consumer, or may have, and did not confirm its create, so the session loses nothing it had not
// acked whatever startSeq is; then stream sequence startSeq, the caller's start, lowered to the
// floor the session's resume record holds plus one (SessionResumeSubject) when that is lower and
// the record names the stream's identity, so a session that comes back with a start past the
// floor its consumer's last delete recorded is handed everything stored since that floor; then,
// for a startSeq of 0, that record's floor plus one; then the first sequence the stream holds on
// the session's own agent subject (create); then the sequence after the stream's last, which
// delivers what the stream stores from then on, as DeliverNew does, and gives the consumer a
// start its ack floor reads no lower than the sequence before, unless the stream loses data
// (ackFloor, RestartAtFloor). Any of those past the sequence after the stream's last is clamped
// to the stream's first sequence, so no consumer is created past the stream's end, and a start
// the record lowered or the clamp moved is logged once the create is confirmed (create).
func (s *SessionConsumers) Ensure(ctx context.Context, sessionID string, subjects []string, startSeq uint64) (SessionConsumerStart, error) {
	return s.ensure(ctx, sessionID, subjects, startSeq, false)
}

// EnsureAfterStop is Ensure for a registration whose stored interest row was stopped.
// If no consumer exists and there is no pending start, caller's start or resume record for this
// stream, it starts at the stream's first sequence so the session receives its kept topics (create).
// In the fresh mode that is the first create of a session key with no selection record (freshFirst),
// held to the cutover boundary as every such create is; a key whose record saved a start is
// created at it, as Ensure creates it.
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
			created, err := s.create(ctx, sessionID, name, filters, s.startFor(name, startSeq, 0, wasStopped))
			if errors.Is(err, jetstream.ErrConsumerExists) && attempt == 0 {
				continue
			}
			if err == nil {
				s.setPendingStart(name, 0)
				s.ensureCreated(ctx, sessionID)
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
	start := consumerStart{seq: startSeq, caller: true, afterStop: wasStopped}
	if kept > 0 {
		start.seq, start.caller = kept, false
	}
	if pending, ok := s.pendingStart(name); ok {
		start.seq, start.caller = pending, false
	}
	return start
}

func (s *SessionConsumers) updateFound(ctx context.Context, sessionID, name string, info *jetstream.ConsumerInfo, filters []string) (SessionConsumerStart, error) {
	s.setPendingStart(name, 0)
	changed, err := s.update(ctx, sessionID, name, info, filters)
	return SessionConsumerStart{Name: name, CreatedAt: info.Created, StartSeq: info.Config.OptStartSeq, AckFloor: ackFloor(info), Updated: changed}.withPrior(info), err
}

// Prepare is Ensure for a registration that answers before the create of the session's consumer
// lands (cmd/listener's consumerFor). A consumer the stream holds is updated as Ensure updates it,
// and Prepare answers its start with no create. A missing consumer is not created: Prepare fixes
// its start from the same reads create makes, and answers the create unsent
// (SessionConsumerCreate), whose Start is the answer the create gives once the server confirms it,
// for the caller to answer and to send. kept is a start an earlier create fixed that did not land,
// 0 for none: it comes after a start a restart left pending and before startSeq, and reads no
// resume record (startFor), so the create is made at kept, moved only when it is past the stream's
// end, and its Gap says whether the messages from kept aged out meanwhile. In the fresh mode
// Prepare is Ensure, or EnsureAfterStop for wasStopped, and never answers a create.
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

// UpdateFilter makes the existing consumer of sessionID filter on what subjects reduce to, keeping
// its position (Ensure); it returns ErrSessionConsumerNotFound when the session has none.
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

// RestartAtFloor restarts sessionID's consumer at its ack floor, filtering on what subjects reduce
// to, so the consumer delivers again, in stream order and each as a first delivery, every message
// it delivered and was not acked for, and the ones acked out of order after them. It returns
// ErrSessionConsumerNotFound when the session has no consumer. fence is what the fence call
// (Fence) read, for a caller that ran it before it took the session's lock, and the zero
// SessionFence for one that ran none. The restart decides on its own read of the consumer, made
// under that lock, and sends at most one call that changes where the consumer is:
//
//   - A consumer with nothing awaiting an ack (NumAckPending 0) has nothing to deliver again, and
//     the sequence it examines next is already the one after its floor (ackFloor reads its last
//     delivery then), so it is kept: its filters and settings are updated in place, as Ensure
//     updates them, and the start returned is that next sequence, with Created unset.
//   - A consumer with messages awaiting an ack is reset to its ack floor (resetAtFloor): a RESET
//     with no sequence, which the server takes to its own ack floor plus one. It drops what the
//     consumer had queued for redelivery and knew of acks above the floor, and delivers again from
//     there in stream order, each message with a delivery count of 1, a message a lost pull
//     request took among them. The consumer keeps its name and its creation, so nothing is deleted
//     and no pull request waiting on it, another relay's live one among them, is ended. A message
//     the session never answered still awaits an ack once its ack wait has passed, since the
//     consumer carries MaxDeliver -1, no limit (applySettings), so such a consumer is reset and
//     never kept.
//   - A consumer whose next sequence (ackFloor plus one) is past the sequence after the stream's
//     last is repaired (repairPastEnd): no RESET moves an existing session consumer below the start
//     it was created at, so it is deleted and created again, under the repair claim keyed to it
//     (consumerRepairs), and that create clamps the start to the stream's first sequence. It is the
//     one restart that deletes a consumer while the server may report a pull request waiting on it.
//
// No restart reads the consumer's waiting pull requests to decide: a count of them cannot tell a
// request a lost connection left from another relay's live one. A request from the old socket
// that would take the next message is held off by the fence its caller set before the lock
// (Fence), which this read follows. fence also decides two of the listener's lines, through the
// session consumers' logger: gap 1's, when this read reports more waiting requests than the fence
// call's last read did, or a delivered stream sequence past that read's (the relay has started no
// pull of its own since), so a request reached the consumer that no fence step saw; and gap 2's,
// when it reports a pause end earlier than the one the fence step confirmed (noteAfterFence). A
// zero fence decides neither.
//
// Whether a consumer is past the end is read from stream reads that began after the consumer's
// info was read, made until one catches the next sequence up or the pause window pastEndWait
// bounds has passed (atFloor, pastStreamEnd), so no consumer is repaired for a stream read that
// trailed it: one that began before the info read, or one a server answered from a copy of the
// stream that trails the consumer's. The repair's own read under its claim reads the stream the
// same way, and its create takes that read's verdict and does not wait again (repairCalls).
//
// A consumer whose ack floor, as the server reports it (AckFloor.Stream), is above the stream's
// last sequence is past the end, whether or not anything it delivered awaits an ack: ackFloor
// reads no lower than that floor, so the consumer's next sequence is past the end, and its
// repair's create clamps that start to the stream's first sequence and writes the clamp's WARN
// line, whose asked_start is the floor ackFloor read plus one. Such a floor says the stream's
// sequences went back while the stream kept its identity, and the messages now at the sequences up
// to it are ones the consumer was never handed. nats-server v2.15.1 leaves a consumer in that
// state in two ways. One is a one-copy stream that lost every message, the consumer having
// delivered nothing before the loss: the server does not reconcile it (server/filestore.go
// v2.15.1, stateWithCopyLocked, lines 14324 and 14344-14373; ackFloor), so a consumer started at
// N + 1 on a stream of N messages still reports an ack floor of N in its stream sequence and 0 in
// its consumer sequence, a delivered stream sequence of N and OptStartSeq N + 1, and is handed none
// of the messages the stream stores after the loss below N + 1
// (TestRestartAtFloorRestartsAConsumerAWholeLossLeftUnreconciledAtTheStreamsFirstSequence). The
// other is a consumer an earlier build created past the stream's end, before create clamped every
// start, which that server reports with an ack floor of OptStartSeq - 1. A restore from a
// backup brings each consumer back at the backup's own floor, inside the restored stream, so it
// does not reach that state. A start at the stream's first sequence can hand the session again
// messages it was handed before the sequences went back, which its plugin's ledger drops within
// 72 hours (DELIVERY_DUPLICATE_WINDOW_MS) and 20,000 frames (DELIVERY_LEDGER_LIMIT).
//
// A repair makes the floor's next sequence the consumer's pending start until a create at it is
// confirmed. It is recorded before the delete, so a delete that failed, its answer lost while the
// server applied it, leaves it as surely as a create that failed after a delete that succeeded.
// The next RestartAtFloor that finds the consumer missing first reads the session's repair claims
// (consumerRepairs.beforeCreate): while one that is not done reserves a delete that may still land,
// it creates nothing and ends failed, and once that wait has run it takes the claim over and
// creates the consumer itself. With no such claim it creates the consumer at the pending start
// rather than returning ErrSessionConsumerNotFound, and so does an Ensure, which reads no claim
// (Ensure); a pending start past the stream's end is clamped there as any start is (create). A
// consumer still there (a delete the server never applied, a create it applied whose answer was
// lost) restarts from its own floor, as the restart before it did. A consumer missing with no
// pending start and no such claim (never created, or removed after
// SessionConsumerInactiveThreshold) is ErrSessionConsumerNotFound.
//
// The pending start is this SessionConsumers' own, in memory. Its rule holds only while every call
// for one session through it waits for the one before (the listener holds a lock per session
// around each): two at once could read and change the consumer between each other's info, delete
// and create. Another SessionConsumers knows nothing of it, whether a second listener's or the one
// a listener killed between a delete and its create opens when it starts again: while the consumer
// is missing its Ensure creates it at the start it is given, or, given none, at what the stream
// holds on the session's own agent subject, its restart reads the consumer as missing, and its
// calls are not ordered with this one's.
func (s *SessionConsumers) RestartAtFloor(ctx context.Context, sessionID string, subjects []string, fence SessionFence) (SessionConsumerStart, error) {
	if s.fresh != nil {
		return s.freshRestartAtFloor(ctx, sessionID, subjects, fence)
	}
	name, filters, err := sessionConsumerTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	for again := false; ; again = true {
		stream := s.joinStreamRead()
		info, err := s.info(ctx, name)
		switch {
		case err == nil:
			s.noteAfterFence(fence, name, info)
			start, settled, _, err := s.atFloor(ctx, sessionID, name, info, filters, stream)
			if err != nil || settled {
				return start, err
			}
			start, repaired, err := s.repairPastEnd(ctx, sessionID, name, info, filters)
			if err != nil || repaired {
				return start, err
			}
			if again {
				return SessionConsumerStart{}, fmt.Errorf("bus: session consumer %s stands past the stream's end again after a repair that found nothing to do", name)
			}
			// The repair found the claimed consumer replaced by another, or no longer past the
			// end: the restart decides once more, on the consumer that stands now, with no fence
			// of its own to judge it against.
			fence = SessionFence{}
		case errors.Is(err, ErrSessionConsumerNotFound):
			pending, ok := s.pendingStart(name)
			start, created, claimErr := s.repairs.beforeCreate(ctx, sessionID, s.repairCalls(sessionID, name, filters, pending, nil))
			switch {
			case claimErr != nil:
				s.logRepairFailed(sessionID, claimErr)
				return SessionConsumerStart{}, claimErr
			case created:
				return start, nil
			case !ok:
				return SessionConsumerStart{}, err
			}
			start, err = s.create(ctx, sessionID, name, filters, consumerStart{seq: pending})
			if err != nil {
				return SessionConsumerStart{}, err
			}
			s.setPendingStart(name, 0)
			return start, nil
		default:
			return SessionConsumerStart{}, err
		}
	}
}

func (s *SessionConsumers) atFloor(ctx context.Context, sessionID, name string, info *jetstream.ConsumerInfo, filters []string, stream *streamRead) (SessionConsumerStart, bool, *judgedEnd, error) {
	state, past, err := s.judgeEnd(ctx, sessionID, info, stream)
	if err != nil || past != nil {
		return SessionConsumerStart{}, false, past, err
	}
	startSeq := ackFloor(info) + 1
	if info.NumAckPending != 0 {
		start, reset, err := s.resetAtFloor(ctx, sessionID, name, info, filters, state, startSeq)
		return start, reset, nil, err
	}
	if _, err := s.update(ctx, sessionID, name, info, filters); err != nil {
		return SessionConsumerStart{}, false, nil, err
	}
	s.setPendingStart(name, 0)
	return SessionConsumerStart{Name: name, CreatedAt: info.Created, StartSeq: startSeq, Gap: startSeq < state.firstSeq, StreamID: state.id, AckFloor: startSeq - 1, LastSeq: state.lastSeq}.withPrior(info), true, nil, nil
}

// resetAtFloor resets consumer name, read as info, with messages awaiting an ack, to its ack floor
// (RestartAtFloor): a RESET with no sequence, and then the update of its filters and settings
// where they differ, so the consumer delivers from the RESET's sequence on what filters reduce to.
// The start returned is the sequence the RESET answers, the server's ack floor plus one, with Gap
// and StreamID from state, the stream read that settled the consumer was not past the end, and the
// creation time info reads, since a RESET keeps the consumer and so its incarnation.
//
// A filter the update narrows passes over every message on a subject it drops from that sequence
// on, delivered and awaiting an ack or not (passedOverBy). They are counted from startSeq, the
// sequence after the floor ackFloor reads, before the RESET is sent, so a count that loses its
// connection returns before the consumer changes, and counted again from the RESET's sequence in
// the rare case where the server's floor differs from the one ackFloor read. The loss is reported
// once the update has landed.
func (s *SessionConsumers) resetAtFloor(ctx context.Context, sessionID, name string, info *jetstream.ConsumerInfo, filters []string, state sessionStreamState, startSeq uint64) (SessionConsumerStart, bool, error) {
	next, changed := s.updated(info.Config, filters)
	var passedOver map[string]uint64
	var err error
	if changed {
		if passedOver, err = s.passedOverBy(ctx, name, info, filters, startSeq); err != nil {
			return SessionConsumerStart{}, false, err
		}
	}
	_, seq, err := s.reset(ctx, sessionID, name)
	if err != nil {
		return SessionConsumerStart{}, false, err
	}
	if changed {
		if seq != startSeq {
			if passedOver, err = s.passedOverBy(ctx, name, info, filters, seq); err != nil {
				return SessionConsumerStart{}, false, err
			}
		}
		if _, err := s.upsert(ctx, name, next, "update"); err != nil {
			return SessionConsumerStart{}, false, err
		}
		s.reportNarrowed(sessionID, passedOver)
	}
	s.setPendingStart(name, 0)
	return SessionConsumerStart{Name: name, CreatedAt: info.Created, StartSeq: seq, Gap: seq < state.firstSeq, StreamID: state.id, AckFloor: seq - 1, LastSeq: state.lastSeq, Redeliver: true}.withPrior(info), true, nil
}

// repairPastEnd repairs consumer name of sessionID, read as info, whose next sequence is past the
// sequence after the stream's last (RestartAtFloor): it deletes the consumer and creates it
// again at that next sequence, which create clamps to the stream's first sequence, under the repair
// claim keyed to the consumer (consumerRepairs.repairPastEnd, repairCalls). It is the fixed mode's
// one restart that deletes a session consumer, so it deletes even while the server reports a pull
// request waiting on it, whose pull then ends once with the server's consumer-deleted answer. It
// answers the start and true once it created the consumer again; false with no error where the
// claim's read found the consumer replaced by another or no longer past the end; and the claim's
// ConsumerRepairError, which it logs, where it deleted nothing it had not claimed and ended failed.
//
// The consumer created again starts at the stream's first sequence and holds nothing on a subject
// its filter drops, so every message on it from that sequence on is passed over: counted before the
// claim, as an update's are (passedOverBy), from the first sequence a stream read just before the
// count reports. The loss is certain once the delete lands, so it is reported then, before the
// create: a create that fails leaves the next call to create the consumer at the pending start with
// the filter it is given, and that call reads no deleted consumer to count against.
func (s *SessionConsumers) repairPastEnd(ctx context.Context, sessionID, name string, info *jetstream.ConsumerInfo, filters []string) (SessionConsumerStart, bool, error) {
	startSeq := ackFloor(info) + 1
	state, err := s.streamState(ctx)
	if err != nil {
		return SessionConsumerStart{}, false, err
	}
	passedOver, err := s.passedOverBy(ctx, name, info, filters, state.firstStart())
	if err != nil {
		return SessionConsumerStart{}, false, err
	}
	start, repaired, err := s.repairs.repairPastEnd(ctx, sessionID, info, s.repairCalls(sessionID, name, filters, startSeq, passedOver))
	if err != nil {
		s.logRepairFailed(sessionID, err)
	}
	if repaired {
		start.Redeliver = info.NumAckPending > 0
		start = start.withPrior(info)
	}
	return start, repaired, err
}

type judgedEnd struct {
	seq  uint64
	read sessionStreamState
}

// judgeEnd is the past-end judgement of consumer info's next sequence, its ack floor plus one
// (ackFloor), against stream, a stream read joined before info was read, and the reads
// pastStreamEnd makes where that sequence is past stream's end: the stream read that settled it,
// and the verdict where the sequence is past the end of that read too, nil where it is not.
func (s *SessionConsumers) judgeEnd(ctx context.Context, sessionID string, info *jetstream.ConsumerInfo, stream *streamRead) (sessionStreamState, *judgedEnd, error) {
	state, err := stream.wait(ctx)
	if err != nil {
		return sessionStreamState{}, nil, err
	}
	next := ackFloor(info) + 1
	state, past, err := s.pastStreamEnd(ctx, sessionID, state, next)
	if err != nil || !past {
		return state, nil, err
	}
	return state, &judgedEnd{seq: next, read: state}, nil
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

// DeleteAnswered is Delete with a report of whether the server answered a consumer API
// request made by this operation. A not-found reply counts; a grant refusal or cleanup that
// needs no consumer request does not. answered is independent of the returned error.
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

// ConsumerPosition is what the floor rule reads of a consumer, as both NATS client APIs report it:
// the jetstream package's ConsumerInfo, which the session consumers read (ackFloor), and nats.go's
// legacy one, which Dispatch's delivery intakes read (internal/dispatch/delivery, takeOverStart).
// One rule over the plain fields, so the two cannot come to read one consumer differently.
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

// AckFloor is the stream sequence up to which a consumer at position p has every message it
// delivered acked.
// It is the floor the server reports (AckFloor.Stream), except in two cases. While the server
// reports no ack floor in either sequence (AckFloor.Stream == 0 and AckFloor.Consumer == 0) and the
// consumer's delivered stream sequence is at or above the sequence before its start
// (OptStartSeq - 1; every session consumer is created at a start sequence, Ensure), the floor is
// read as that sequence before the start; a floor that misses any of those three conditions is
// kept, even below that sequence. And while nothing the consumer delivered awaits an ack, the floor
// reads no lower than the last sequence it delivered.
//
// The OptStartSeq - 1 term is for nats-server v2.10.29, which reports both sequences of a
// consumer's ack floor as 0 until an ack moves them (a new consumer's stored state sets only its
// delivered sequence) and starts delivery at OptStartSeq, so while no ack has moved the floor the
// consumer's delivered stream sequence is at or above the sequence before its start. Read as it
// is, that floor would say the consumer has acked up to nothing, and a restart there would deliver
// the stream from its first message
// (docs/solutions/envoy/a-fresh-jetstream-consumer-reports-ack-floor-0-so-create-it-at-a-start-sequence-INFRA-594.md).
// Measured on nats-server v2.10.29, with this package's own tests run against it, a consumer with
// OptStartSeq 4 on a stream whose last sequence is 3 reports an ack floor of 0 in both sequences,
// with a delivered stream sequence of 3 while it is new, 4 with its first delivery unacked, and 5
// with a later delivery acked while the first is not; for the first two,
// TestRestartAtFloorNeverDeliversWhatTheStreamHeldBeforeTheConsumer reads the floor as 3.
// nats-server v2.15.1 reports the sequence before the start itself for a consumer that has acked
// nothing (the same test).
//
// After a one-copy stream lost data, the floor the server reports must be kept even below the
// sequence before the start. nats-server v2.15.1, recovering a one-copy consumer whose delivered
// sequence is past its stream's last sequence, reconciles it (server/consumer.go v2.15.1,
// reconcileStateWithStream, lines 1366-1374 and 6317-6372): it sets the stream sequence of the
// consumer's ack floor to the stream's last sequence, the consumer sequence of that floor to the
// consumer's delivered sequence before the loss (adflr = dseq - 1, lines 6324-6326), and its
// delivered sequences to its floor, while its configuration keeps OptStartSeq. The messages the
// stream stores next take the sequences after that last one, below the consumer's start, and the
// reconciled consumer delivers them; reading the floor up to the sequence before the start would
// put a restart past them, and the session would never be handed the ones still awaiting an ack.
//
// The conditions tell reconciled consumers from the v2.10.29 one, and a test pins each of the two
// that nats-server v2.15.1 reaches with a consumer that only that condition tells apart. One whose
// stream kept some of its messages has a stream floor above 0, so AckFloor.Stream == 0 fails
// (TestRestartAtFloorAfterTheEndWasLostRedeliversPastTheStartWhenTheConsumerHadDeliveredNothing;
// TestRestartAtFloorAfterAOneCopyStreamLostDataDeliversThePendingMessagesAgain too). One whose
// stream lost every message has a stream floor of 0 and, if it had delivered anything before the
// loss, a consumer floor above 0, so AckFloor.Consumer == 0 fails
// (TestRestartAtFloorAfterEveryMessageWasLostRedeliversPastTheStartWhenTheConsumerHadDelivered).
//
// The delivered condition guards a reconciled consumer with both floors at 0, one whose stream lost
// every message and that had delivered nothing before the loss: its delivered stream sequence, 0
// after the reconcile, stays below the sequence before a start past 1 until the consumer has been
// delivered that far. nats-server v2.15.1 does not persist that state, so no test on it reaches
// it. The reconciled state is all 0, and the consumer's file store treats a delivered sequence of
// 0 as state it has not loaded yet: writing the reconciled state reads the old state from disk,
// copies it back and writes that (server/filestore.go v2.15.1, stateWithCopyLocked, lines 14324
// and 14344-14373, reached from ForceUpdate through encodeState, lines 14128-14132 and
// 14015-14017), and the consumer applies that old state again when it becomes leader
// (server/consumer.go v2.15.1, lines 1805-1806). Measured with a cut as those tests make it, a
// consumer started at 21 on a stream of 20 messages that then lost every message, the server
// logging its reconcile, reports an ack floor of 20 in its stream sequence and 0 in its consumer
// sequence and a delivered stream sequence of 20, and does not deliver the messages the stream
// stores next at 1 and 2.
//
// That consumer is not reconciled on nats-server v2.15.1, then: it reports the floor it had before
// the loss, above the stream's last sequence, and this reads that floor as it is (neither case
// above reads below the floor the server reports), so the consumer's next sequence is past the
// stream's end. RestartAtFloor does not keep it but creates it again through create, which clamps
// that start to the stream's first sequence, and KeepListed answers not kept for it, so the session
// is handed the messages the stream stores after the loss
// (TestRestartAtFloorRestartsAConsumerAWholeLossLeftUnreconciledAtTheStreamsFirstSequence). The
// delivered condition stays for a server that does persist that reconcile: there it keeps such a
// consumer's floor at 0 until the consumer has been delivered messages up to OptStartSeq - 1, and
// past that, with the first of them still unacked, ConsumerInfo holds nothing that tells it from
// the v2.10.29 consumer, so its floor reads as the sequence before its start and a restart starts
// past those messages.
//
// The clause for a consumer with nothing awaiting an ack reads nothing unacked as acked because a
// session consumer carries MaxDeliver -1, no limit (applySettings), so a message awaits an ack
// until it is acked, however long ago its ack wait passed: a message delivered once and never
// answered still counts in NumAckPending and the server's floor stays below it, before a later
// message is acked and after, so a restart hands it to the session again.
// A limit would break that: the server drops a message that reached it from what awaits an ack,
// and this clause would then read that message as acked. A consumer of Dispatch's delivery intakes
// carries no MaxDeliver either (internal/dispatch/delivery, deliveryConsumerConfig and
// jobConsumerConfig), so the clause holds for them too.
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

// Info returns sessionID's consumer as the server reports it, or ErrSessionConsumerNotFound.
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

// ProbeConsumerCalls checks the session consumer grant with one CONSUMER.LIST request. The
// server clamps the offset to the consumer count, so it need not collect any consumer details.
// The session consumer grant gives CONSUMER.LIST and CONSUMER.INFO together
// (natsgrant.sessionConsumerCalls), so LIST probes the INFO permission Client.SessionReadFloor needs.
// Dispatch and host users hold none of these calls (natsgrant.Dispatch, natsgrant.Host). A
// grant refusal wraps ErrConsumerNotGranted and ErrPublishDenied, just as a consumer read does.
func (s *SessionConsumers) ProbeConsumerCalls(ctx context.Context) error {
	_, err := s.listConsumerPage(ctx, math.MaxInt32)
	return err
}

// ConsumerCallAnswered reports whether the server has answered a consumer API request on this
// handle's client (consumerRequest). An API error, such as consumer not found, counts: the reply
// proves the connection's user could publish that request. The record belongs to the client and
// stays true once set. A grant refusal (ErrConsumerNotGranted) or a request the marker gate keeps
// unsent (ErrMarkerUnread) records nothing.
//
// A Delete answered without a consumer API request proves nothing: an id the fixed naming rule
// refuses (SessionConsumerName), a key the fresh naming rule refuses (consumernames.CheckKey), or
// a fresh selection record with no current consumer leaves the record unchanged.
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

// ListSessionConsumers reads every session consumer the stream holds, by session id, with the
// paged consumer list ($JS.API.CONSUMER.LIST; nats-server v2.15.1 answers up to 256 consumers a
// page, JSApiListLimit, which a single server counts in answered records alone, beside the offline
// names it passed before the 256th), so a listener that starts relaying every session at once
// reads them in a few requests rather than one info each (KeepListed). A consumer a page reports
// missing or offline (eachListedConsumer) is not listed: a relay restarts such a session's consumer
// with its own read (RestartAtFloor), and the listener's sweep reaches it only at a pass whose list
// the server answers it in, which never comes for a consumer a server reports offline for a config
// it does not support (server/jetstream.go:1354-1367). A list whose consumers change under each
// of its reads fails (eachListedConsumer). A list the NATS user may not make is
// ErrConsumerNotGranted.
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
// when that restart would send nothing and no fence call is owed first: nothing it delivered
// awaits an ack, the listing reports no pull request waiting on it, its filters and settings are
// already what subjects reduce to, no restart left it a pending start, and its next sequence
// (ackFloor plus one) is not past the sequence after the stream's last. It then returns the start
// RestartAtFloor's keep returns (the sequence after the floor, that floor as the start's
// AckFloor, the stream's identity, gap and last sequence, from a stream read shared as
// streamState shares it, and info as the prior consumer) and true, with no API call of its own.
// Otherwise it returns false, and the caller runs the fence call with the listing as its first
// read (Fence) and then restarts the consumer (RestartAtFloor), which repairs a consumer past the
// stream's end.
//
// A listing that reports a waiting pull request is not kept: during a move between listeners
// that request can be the old relay's, or one a lost connection left, which would take the next
// message stored.
//
// The stream read begins after this call, and so after the list that read info, so it cannot trail
// the consumer as listed the way atFloor's joined read can. It can still come from a server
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
	if info == nil || info.Name != name || info.NumAckPending != 0 || info.NumWaiting != 0 {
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

// StreamID returns the stream's identity, its StreamIDMetadataKey metadata, which a relay frame
// carries and a session's resume point names, and ErrNoStreamID for a stream that carries none
// (sessionStreamState.streamID), as Client.StreamID does.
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

// SessionConsumerFilters is the filter set a session consumer asked to follow subjects carries:
// every form of each subject (contracts.TopicForms), reduced so no two overlap
// (ReduceFilterSubjects). The forms are there while readers take the old form of a name too: an
// issue's topic in either form, and the session's agent subject in the old form and under any
// project, so a producer can move to the new form without the session missing one message,
// whichever form the session registered. The two forms TopicForms gives a name never overlap: they
// differ in their token count, or in the token after the family's prefix (an issue's key against
// its project). An issue's topic under a wildcard project (notifications.dispatch.issue.*.KEY.>)
// would overlap its old form, so contracts.LegacyTwin gives it none and it stays one filter. It is
// the one computation of that set, which a caller comparing a consumer with the row it was built
// from reads too; SessionConsumerReduction is the same computation with the subjects that fed each
// filter.
func SessionConsumerFilters(subjects []string) []string {
	forms, _ := sessionConsumerForms(subjects, false)
	return ReduceFilterSubjects(forms)
}

// ReducedSessionFilter is one filter of the set SessionConsumerFilters gives, with the subjects
// whose forms fed it (SessionConsumerReduction).
type ReducedSessionFilter struct {
	Subject string
	Fed     []string
}

// SessionConsumerReduction is SessionConsumerFilters with the provenance of each filter: the same
// filters in the same order, each with the subjects that fed it (ReducedSessionFilter), from the
// one reduction (reduceFilters). A caller that weighs what each filter of the set reaches reads
// the set the consumer carries, and which of its subjects made each filter: cmd/listener's
// sessionConsumerFilter leaves out the wildcard topics that fed a filter reaching another session's
// private subjects, and no others.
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
	// The server refuses a pull that asks to wait longer than L, so a fence's pause, which lasts
	// past L from a read of the consumer (Fence), outlasts every request that waits when it applies.
	config.MaxRequestExpires = s.pullExpires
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

// SetNarrowed sets the hook a change of a consumer's filter calls when it passes messages over,
// whose new filter drops a subject no subject of it contains while the stream holds messages on
// that subject from the consumer's position on: an update, once the server took it, a restart's
// among them, which follows its RESET and counts from the RESET's sequence (resetAtFloor); the
// repair of a consumer past the stream's end, which deletes the consumer and creates it again,
// once its delete landed and before its create (repairPastEnd); and the fresh mode's repair of a
// current past the stream's end, which replaces it with a fresh one at the sequence after its
// floor, once the replacement is published (freshRestartAtFloor), whatever the predecessor's
// delete did after. Those messages were counted for the session at their publish and
// are never delivered to it. passedOver holds, for each such subject, how many messages the stream
// held on it from that position on (passedOverBy): an observation read just before the change, so
// a message stored on the subject, or delivered from it, between that read and the change makes
// the real loss differ from it by one each. confirmed is false only for a repair whose delete went
// unanswered and whose read back of the consumer failed too (reportUnansweredDelete): the loss is
// then reported as the delete may have made it, unconfirmed. Call it before the handle is used.
//
// A create where no consumer stands counts nothing, since nothing records the filter the consumer
// it replaces carried: the resume record of a deleted consumer holds its floor and the stream's
// identity alone (SessionResumeRecord), the server's own removal of an idle consumer
// (SessionConsumerInactiveThreshold) records nothing, and a restart's retry at a pending start
// reads no consumer. Such a create passes over at most the messages the stream holds on the
// subjects the replaced consumer carried and its filter does not contain, from its start (the
// resume floor plus one, the pending start, or the start its caller gave) to the stream's last
// sequence at the create; for a restart's retry, only on the subjects its filter drops beyond those
// the restart's own count read. The replacement the fresh mode's Step 0 publishes for a restart
// whose replace failed before its publish (the next restart's consumernames.Names.SelectExisting,
// or another call's Step 0) counts nothing either: that restart reported nothing, and the call
// whose Step 0 publishes it reads no predecessor. So does a replacement whose publish the store
// took with no answer: the replace returns the write's error, the restart reports nothing, and the
// next call reads the replacement as the current. Either passes over at most every message on the
// subjects the predecessor carried and its filter drops, from the saved start, the predecessor's
// floor plus one.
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
		next.MaxRequestExpires == current.MaxRequestExpires &&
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
// start reads no record: it is the floor of the consumer the restart deleted, which is newer than
// any record. A read of the record that fails, for a start of 0 or a caller's, fails the create
// (resumeFloor).
//
// Whatever its source, the start is never past the sequence after the stream's last: a start past
// the end of the read it was fixed from is held to later reads, made until one catches it up or
// the wait's bound has passed (pastStreamEnd), and is set to the last read's first sequence
// (firstStart) only when it is past that read's end too. A start a repair's read already judged
// that way (start.judged, judgeEnd) is set to the first sequence of the read that judged it,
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

// SessionConsumerCreate is the create of a session's missing consumer at a start already fixed,
// not yet sent (Prepare): the first half of create, its reads, is done, and Send is the second,
// the one consumer create call and the lines create logs once the server confirms it.
type SessionConsumerCreate struct {
	Start SessionConsumerStart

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

func (s *SessionConsumers) planCreate(ctx context.Context, sessionID, name string, filters []string, start consumerStart) (*SessionConsumerCreate, error) {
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
	s.applySettings(&config, filters)
	answer := SessionConsumerStart{Name: name, Created: true, StartSeq: startSeq, Gap: startSeq < bound.firstSeq, Clamped: clamped, StreamID: bound.id, AckFloor: startSeq - 1, LastSeq: bound.lastSeq}
	planned := &SessionConsumerCreate{Start: answer, s: s, sessionID: sessionID, config: config}
	planned.lowered, planned.asked, planned.floor, planned.recordStream = lowered, asked, floor, state.id
	planned.clamped, planned.unclamped, planned.bound = clamped, unclamped, bound
	return planned, nil
}

// Send sends the create at exactly the start it fixed (Start), within ctx, and answers Start with
// the server's CreatedAt once the server confirms it. A start a restart left pending is no longer
// pending once that create is confirmed, as after Ensure's. Its errors are create's: the create
// fault (SetCreateFault), the server's refusal (ErrConsumerLimitReached among them), a create
// answered 10008 (ErrConsumerWriteUnconfirmed), which may still have been made, and
// jetstream.ErrConsumerExists for a consumer another call created first. Send the same create
// again after one whose answer was lost is the same create: the server takes a create of a
// consumer it holds with this very configuration as made.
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
