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
	"unicode"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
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

// inactiveThresholdMargin is what InactiveThresholdFor adds to the sweep's worst bound, so the
// threshold stands above that bound rather than level with it: 15 minutes, three intervals of the
// sweep's default period (cmd/listener defaultSessionConsumerSweepInterval, 5 minutes). The
// bound counts one interval, and a session needs more than one when a pass fails its call, when
// a pass spends its cap of 256 deletes on older consumers, when a delete fails and is tried again
// by name at the next interval, or when the listener is restarted between intervals; those three
// intervals are what the consumer must survive for its floor to be recorded.
const inactiveThresholdMargin = 15 * time.Minute

// pastEndWait bounds the pauses pastStreamEnd makes between rereads for a position one read put
// past the stream's end. An in-flight streamState call still waits for its answer under ctx; its
// shared request is bounded by the client's WithRequestWait, or sessionStreamReadWait (five
// seconds) when unset. A stream read reports the copy of the stream of the server that answers it,
// while a consumer's position comes from its leader's copy, and the copies apply the stream's
// entries each on their own, so the read can trail the position by the apply lag between them: a
// few hundred milliseconds under load. A stream that really lost its tail stays behind however
// long the wait. One second is past that lag, and pastEndWaitWithin leaves at least half of a
// caller's remaining time unspent on pauses.
const pastEndWait = time.Second

// pastEndRereadFirst and pastEndRereadMost pace pastStreamEnd's reads: the first comes at once,
// the second after pastEndRereadFirst, and each pause after that doubles up to pastEndRereadMost,
// so a wait of pastEndWait makes at most eight reads.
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

// sessionConsumerPrefix begins the name of every session consumer (SessionConsumerName): the
// family table's fixed name (consumernames.SessionFixedPrefix).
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

// clusterNotAvailable is nats-server's err_code for JSClusterNotAvailErr, the 503 "JetStream system
// temporarily unavailable" (server/jetstream_errors_generated.go).
const clusterNotAvailable jetstream.ErrorCode = 10008

// ErrSessionConsumerNotFound is returned by a call on a session consumer the stream does not hold:
// never created, deleted, or removed by the server after SessionConsumerInactiveThreshold.
var ErrSessionConsumerNotFound = errors.New("bus: no session consumer")

// ErrNoSessionConsumerName is returned for a session id no consumer can be named after
// (SessionConsumerName).
var ErrNoSessionConsumerName = errors.New("bus: a session id no consumer can be named after")

// ErrNoStreamID is returned for a stream that carries no StreamIDMetadataKey metadata (StreamID).
var ErrNoStreamID = fmt.Errorf("bus: %s carries no %s metadata", Stream, StreamIDMetadataKey)

// SessionConsumerName is the name of session sessionID's consumer on the stream, s-<sessionID>, and
// whether it has one: a session id that is empty or holds a `.`, `*`, `>`, whitespace, `/` or `\`
// would make no valid consumer name, or one that reaches into another API subject, so such a session
// gets no consumer.
func SessionConsumerName(sessionID string) (string, bool) {
	if !consumerNameToken(sessionID) {
		return "", false
	}
	return sessionConsumerPrefix + sessionID, true
}

// consumerNameToken reports whether s can stand in a consumer's name as nats-server takes it: not
// empty, with no '.', '*', '>', path separator or white space. SessionConsumerName checks a
// session id by it, and Pull the consumer name a call answered.
func consumerNameToken(s string) bool {
	return s != "" && !strings.ContainsAny(s, `.*>/\`) && !strings.ContainsFunc(s, unicode.IsSpace)
}

// sessionConsumerNameOf is SessionConsumerName(sessionID), or ErrNoSessionConsumerName for a session
// that can have no consumer.
func sessionConsumerNameOf(sessionID string) (string, error) {
	name, ok := SessionConsumerName(sessionID)
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrNoSessionConsumerName, sessionID)
	}
	return name, nil
}

// SessionConsumers manages the stream's session consumers, one durable pull consumer per session
// (SessionConsumerName), and pulls their messages, on a connection of its own (ConnectSessionConsumers).
// It also makes the stream census's calls, which the same grant holds (census.go): the census
// durable's create, info and pull (MakeCensusConsumer, CensusInfo, OpenCensus), the whole consumer
// list (ListConsumers) and the read of whether a consumer is gone (ConsumerGone).
//
// Each consumer's info, create and delete are requests the bus confirms as a role forward's
// publish is confirmed (requestConfirmed), so a call the NATS user may not make returns
// ErrConsumerNotGranted as soon as the server refuses it; the jetstream package's own requests
// wait out their whole timeout for an answer a refused request never gets. The configuration and
// the answers are the jetstream package's types. A pull (SessionPull) sends its own pull
// requests, so starting one costs no API call.
//
// Every request it sends goes through requestConfirmed or its gated form (consumerRequest) but the
// census's pull: a consumer's info, create, update and delete, the consumer list, the stream read
// and each stored-message read. The session consumers' consumer calls are gated; the census's are
// not (consumerRequest). A request made while the connection is down, nats.go reconnecting it or
// having closed it, answers ErrRequestLostWithConnection at once, unsent, and so does a pull
// started then: the wait for the connection is the caller's (ConnectSessionConsumers says why). A
// request that fails while the connection is still not connected fails as ErrReconnecting, `bus:
// NATS is reconnecting`, and one whose reply a drop cuts off as ErrRequestLostWithConnection. The
// listener answers either unanswered error as a bus that did not answer (cmd/listener
// sessionDelivery.refused), not as a consumer it could not make. The census's open of its durable
// (OpenCensus, nats.go's own CONSUMER.INFO) and each of its fetches (CensusPull.Fetch, a
// CONSUMER.MSG.NEXT) go through nats.go's jetstream package instead, the one way nats.go gives a
// pinned pull, and name a refusal while nats.go reconnects with Reconnecting.
type SessionConsumers struct {
	client *Client
	// ackWait is SessionConsumerAckWait. The tests' helpers set it past the test binary's deadline,
	// so the ack wait delivers nothing again while a test runs, and a test that waits out a
	// redelivery shortens it.
	ackWait time.Duration
	// inactiveThreshold is the threshold the connection was opened with
	// (ConnectSessionConsumers), SessionConsumerInactiveThreshold where that was zero or negative,
	// and is shortened by a test that waits out the server's own removal of an idle consumer.
	inactiveThreshold time.Duration
	// maxAckPending is every consumer's MaxAckPending: SessionConsumerMaxAckPending, or the
	// smaller window an edge listener sets before it creates or updates any (SetMaxAckPending).
	maxAckPending int
	// pullExpires and pullHeartbeat are sessionPullExpires and sessionPullHeartbeat. A test of a
	// pull's later requests shortens them, and a test that needs each pull's one request waiting at
	// the server while it runs sets the expiry past the test binary's deadline.
	pullExpires, pullHeartbeat time.Duration
	// pullClock is the clock every pull it starts marks the server heard on, times its stall by
	// (SessionPull.take), measures how long ago it last heard the server on
	// (SessionPull.HeardServer) and reads the minute of its line for a dropped message on
	// (SessionPull.drop): the client's (WithPullClock), where nil, production's, is the real clock.
	// A test that holds a pull waiting across heartbeats, or moves past that minute, sets a fake it
	// moves itself, and a test of a program over this package a fake nothing moves, so how long the
	// machine takes decides nothing.
	pullClock clock.Clock
	// logger is the logger the connection was opened with (ConnectSessionConsumers), the client's
	// own where that was nil (sessionConsumersOn): where create and recordResumeFloorAt write
	// their lines.
	logger *slog.Logger
	// pendingMu guards pending, createFault, deleteAnswerFault, deleteSendFault, infoFault,
	// recordFault, flushEnded, drainBegun, pullObserver and beforeNextPull.
	pendingMu sync.Mutex
	// pending holds, by consumer name, the start of each consumer a restart (RestartAtFloor) read
	// the floor of and may have deleted, until a create at that start is confirmed: the position
	// the consumer must come back at, whichever call creates it next.
	pending map[string]uint64
	// createFault, when not nil, runs before each consumer create is sent, and an error it returns
	// fails the create unsent. It is nil outside tests (SetCreateFault).
	createFault func(consumer string) error
	// deleteAnswerFault, when not nil, runs after each consumer delete the server answered, and an
	// error it returns replaces that answer, as a request whose answer was lost after the server
	// applied it returns one. deleteSendFault, when not nil, runs before each consumer delete is
	// sent, and an error it returns fails the delete unsent, as a request that never reached the
	// server returns one. infoFault, when not nil, runs before each consumer info read is sent, and
	// an error it returns fails the read unsent. All three are nil outside tests
	// (SetDeleteAnswerFault, SetDeleteSendFault, SetInfoFault).
	deleteAnswerFault func(consumer string) error
	deleteSendFault   func(consumer string) error
	infoFault         func(consumer string) error
	// recordFault, when not nil, runs before each resume record of a session is published
	// (recordResumeFloorAt), and an error it returns fails that write unsent. It is nil outside
	// tests (session_resume_closed_test.go), which fail a delete's record while the consumer API
	// still answers.
	recordFault func(sessionID string) error
	// flushEnded, when not nil, is told how each pull started after it was set ended the flush
	// its Detach sends. drainBegun, when not nil, is called by each pull started after it was set
	// once its Detach has begun the drain and before it waits for it. Both are nil outside tests
	// (SetFlushObserver, SetDrainObserver).
	flushEnded func(SessionPullFlushEnd)
	drainBegun func()
	// pullObserver, when not nil, is told of each pull request every pull started after it was
	// set sends (SetPullObserver); nil outside the listener's observation build.
	pullObserver PullObserver
	// beforeNextPull, when not nil, is called by each pull started after it was set before each
	// pull request it sends after its first, once the request before it has ended, so no request
	// of that pull waits at the server while it runs. It is nil outside tests (SetBeforeNextPull).
	beforeNextPull func(sessionID string)
	// narrowed, when not nil, hears each change of a consumer's filter that drops a subject the
	// new filter does not contain while the stream holds messages on it from the consumer's
	// position on (SetNarrowed), with the count of them read on each such subject just before the
	// change: an observation, which a message stored on the subject or delivered from it between
	// the read and the change makes differ from the real loss by one. It is set before the handle
	// is used, and read without a lock.
	narrowed func(sessionID string, passedOver map[string]uint64, confirmed bool)

	// streamMu guards streamNext, streamReading, trailUntil and trailBy (streamState).
	streamMu sync.Mutex
	// streamNext is the stream read the streamState calls made since the last one began wait for;
	// nil when none waits. streamReading is set while a goroutine starts the reads
	// (readStreamStates).
	streamNext    *streamRead
	streamReading bool
	// trailUntil and trailBy make every stream read that answers before trailUntil on the client's
	// own clock report the stream's last sequence trailBy lower (trailed), as a server whose copy
	// of the stream trails the consumers' answers. Only tests set them (setTrailingReads).
	trailUntil time.Time
	trailBy    uint64
	// pastEndWait is pastStreamEnd's window (pastEndWaitWithin): time on the client's clock from the
	// first reread, after which no pause starts, though a read already in flight finishes within its
	// own bound. It is the constant pastEndWait where zero, and a test's own where it sets one.
	pastEndWait time.Duration

	// fresh is the fresh mode (session_fresh.go), set when the client was connected with
	// WithConsumerNames(consumernames.ModeFresh); nil in the fixed mode, which every method below
	// runs as it did before that setting.
	fresh *freshSessions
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

// sessionConsumersOn is SessionConsumers over client, whatever server it holds: the one
// constructor ConnectSessionConsumers calls once the server passed, and the seam a test reaches a
// refused server through.
func sessionConsumersOn(client *Client, inactiveThreshold time.Duration, logger *slog.Logger) *SessionConsumers {
	s := &SessionConsumers{
		client:            client,
		ackWait:           SessionConsumerAckWait,
		maxAckPending:     SessionConsumerMaxAckPending,
		inactiveThreshold: cmp.Or(max(inactiveThreshold, 0), SessionConsumerInactiveThreshold),
		pullExpires:       sessionPullExpires,
		pullHeartbeat:     sessionPullHeartbeat,
		pullClock:         client.pullClock,
		// A caller that names no logger gets the client's, so the consumers' lines and the
		// connection's go to one place: a caller that gave the client WithLogger gets that, and
		// one that gave it none gets the client's fallback, which writes where slog.Default()
		// points at each line.
		logger: cmp.Or(logger, client.log()),
	}
	if client.consumerNames == consumernames.ModeFresh {
		s.fresh = newFreshSessions(s)
	}
	return s
}

// Close closes the connection; a pull in progress ends.
func (s *SessionConsumers) Close() { s.client.Close() }

// SetCreateFault makes every consumer create call fault(consumer name) first and fail, unsent,
// with the error it returns; nil removes it. It is a seam for tests, which fail the create of a
// restart after its delete; nothing else sets it.
func (s *SessionConsumers) SetCreateFault(fault func(consumer string) error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.createFault = fault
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
// nil removes it. They are seams for tests, which lose a restart's delete answer, with the delete
// applied or not, and fail the read back of it; nothing else sets them.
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

// Publish publishes msg over core NATS on the connection, waiting for a connection nats.go is
// replacing until ctx ends: a relay frame on a session's DeliverSubject, which the stream does not
// store, so it travels on the connection the frame's message was pulled and is answered on.
//
// A frame whose headers and data together are past the server's max payload is refused before it
// is sent, as ErrTooLarge naming both sizes: a stored message that fits the limit alone can still
// make such a frame once the relay adds its headers, and every send of it is refused again. A
// frame the connection dropped under after the wait is refused as ErrReconnecting (Reconnecting).
func (s *SessionConsumers) Publish(ctx context.Context, msg *nats.Msg) error {
	if err := s.client.ensureConnWithContext(ctx); err != nil {
		return err
	}
	conn := s.client.Connection()
	err := conn.PublishMsg(msg)
	if errors.Is(err, nats.ErrMaxPayload) {
		// nats.go weighs the headers and the data against the limit; Size counts the subject
		// and the reply too.
		return fmt.Errorf("%w: a frame of %d bytes, headers included, against the server's max payload of %d bytes",
			ErrTooLarge, msg.Size()-len(msg.Subject)-len(msg.Reply), conn.MaxPayload())
	}
	return Reconnecting(err)
}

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
	// Name is the consumer's name, which a pull of it names (Pull): s-<session id> in the fixed
	// mode, the session's current session~<random> in the fresh mode (session_fresh.go).
	Name string
	// CreatedAt is when the server created the consumer the call left standing: the one it
	// created, as its create's answer reports it, or the one it found and kept or updated, as the
	// info it read reports it. It tells that consumer from any other of the same name, which
	// PriorCreated does not where the call created the consumer again: PriorCreated is then the
	// one it deleted. A relay takes a later registration's read of the consumer only where both
	// name the same one (cmd/listener relayConsumerFloor).
	CreatedAt time.Time
	// Created is set when the call created the consumer.
	Created bool
	// Updated is Ensure's report that it found the consumer and sent an update that changed it:
	// its filters, or one of the settings a session consumer carries (updated). An Ensure with
	// neither Created nor Updated set found the consumer already as it asked for and sent
	// nothing, so a caller repairing a consumer knows from the two whether it created it,
	// changed it, or left it standing (cmd/listener's repairRegistered logs which). A restart
	// (RestartAtFloor, KeepListed) reports neither: what it did to a consumer it kept is the
	// start it answers.
	Updated bool
	// StartSeq is the stream sequence the consumer starts at: the one a consumer the call created
	// starts at, and, for one it found and updated, the one it was created at (an update may not
	// change it, and a restart that recreated it reports where it started again). Every message at
	// or after it is the consumer's to deliver, so the listener records it on the session's entry
	// (session.SessionEntry.ConsumerStart). A consumer the call created never starts past the
	// stream's last sequence + 1 as the create read it: a start past that is created at the
	// stream's first sequence instead, and that clamped start is the one reported here (create).
	StartSeq uint64
	// Gap is set when StartSeq is below the stream's first sequence: messages the consumer would
	// have delivered from StartSeq have aged out of the stream or been discarded.
	Gap bool
	// Clamped is set when create moved a start past the sequence after the stream's last to the
	// stream's first sequence. An Ensure or a restart answers it only once the server confirmed the
	// create, when create writes the WARN line of that clamp; a create Prepare plans carries it on
	// its planned answer (SessionConsumerCreate.Start) before it is sent, and writes that line only
	// once the server confirms it.
	Clamped bool
	// StreamID is the stream's identity (StreamIDMetadataKey) as the call read it, when it created
	// the consumer; "" when the stream carries none.
	StreamID string
	// AckFloor is the stream sequence up to which the consumer had every message it delivered
	// acked when the call read it (ackFloor). For a consumer the call created it is StartSeq-1:
	// such a consumer has delivered nothing. For one the call found it is the consumer's own
	// floor, which is at or above StartSeq-1 unless the server lowered it after the stream lost
	// data (ackFloor), and says nothing about where the consumer was created: a session that has
	// acked for days is recreated from AckFloor+1 and not from StartSeq (the listener restores a
	// consumer a delete took, sessionDelivery.deleteConsumer). A restart that keeps the consumer
	// it found (RestartAtFloor's keepAtFloor, KeepListed) answers the sequence after that floor as
	// StartSeq, so there too AckFloor is StartSeq-1. Every start a relay runs from carries it
	// (cmd/listener relayPassedSet.prune).
	AckFloor uint64
	// Redeliver is the report of RestartAtFloor or RestartAtFloorDroppingRequests that it deleted
	// and created again a consumer whose delivered messages awaited an acknowledgement, so the
	// consumer it created delivers them again: what a paused relay's rewind does. A restart that
	// kept its consumer, one that recreated a consumer with nothing awaiting an acknowledgement (its
	// next sequence past the stream's end, or a waiting pull request the server still held for it),
	// one that created a consumer at the start a failed restart left pending, and every other call
	// report it unset.
	Redeliver bool
	// LastSeq is the stream's last sequence as the stream read the call settled its start from
	// read it: for a consumer the call created, the read its start was held to (pastStreamEnd),
	// which is create's own, made after any delete of a restart, or, for a restart whose keep check
	// judged the consumer's next sequence past the stream's end, that check's last read, made
	// before the delete (keepAtFloor, judgedEnd); for a restart that kept the consumer,
	// keepAtFloor's; and KeepListed's own. Every message stored at or below it was stored before
	// the start. It is 0 for an Ensure that found the consumer and updated it in place, which makes
	// no stream read: that answer marks no point in the stream.
	LastSeq uint64
	// PriorDelivered, PriorCreated and PriorSent are the consumer the call found, as the info it
	// read before it kept, updated or created the consumer again reports it: the last stream
	// sequence the consumer delivered (Delivered.Stream), when the server created it (Created), and
	// how many deliveries it made (Delivered.Consumer). A stream position alone does not prove a
	// delivery, since a consumer that delivered nothing reports the sequence before its start; the
	// creation time and the count of deliveries say whether it did. They are zero where the call
	// found no consumer: an Ensure that created a missing one, and a restart that created one at
	// the start a failed restart left pending.
	PriorDelivered uint64
	PriorCreated   time.Time
	PriorSent      uint64
}

// withPrior is start with the prior-consumer fields (PriorDelivered, PriorCreated, PriorSent)
// read from info, the consumer the call found before it kept, updated or created it again.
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
// A missing consumer is created at the first of these the call has: the start a restart of it
// (RestartAtFloor) on this SessionConsumers left pending, because that restart deleted the
// consumer, or may have, and did not confirm its create, so the session loses nothing it had not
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
			// A consumer that appeared since the info, created by another call, is updated instead.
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

// startFor is where a create of consumer name starts it, in this order: the start a restart of it
// left pending (RestartAtFloor), then kept, a start an earlier create fixed and did not land
// (Prepare), then the caller's startSeq. A pending or a kept start is no caller's own, so create
// reads no resume record for it.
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

// updateFound is Ensure's update of info, consumer name of sessionID that the stream holds, to
// filters. The consumer exists, so it holds its own position: the delete of a restart's call that
// failed never reached the server, or its create did. Its start is the sequence it was created
// at, which the caller records for the durable path (SessionConsumerStart). The update reads no
// stream, so the answer carries no LastSeq; the consumer as info read it is its prior one.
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

// RestartAtFloor restarts sessionID's consumer at its ack floor: it reads the stream sequence up to
// which the consumer has every message acked (ackFloor), deletes the consumer and creates it again
// starting at the sequence after it, filtering on what subjects reduce to, so the consumer delivers
// again, in stream order, every message it delivered and was not acked for, and the ones acked out
// of order after them. It returns ErrSessionConsumerNotFound when the session has no consumer.
// nats-server v2.10.29 has no consumer position reset (no CONSUMER.RESET API; an update refuses a changed deliver policy or start sequence), so the restart deletes and creates.
//
// A consumer with nothing awaiting an ack has nothing to deliver again, and the sequence it
// examines next is already the one after its floor (ackFloor reads its last delivery then), so it
// is kept: its filters and settings are updated in place, as Ensure updates them, and the start
// returned is that next sequence, with Created unset. No delete and no create are sent, so the
// session is never without a consumer, and the server writes no consumer to its store. A message
// the session never answered still awaits an ack once its ack wait has passed, since the consumer
// carries MaxDeliver -1, no limit (applySettings), so such a consumer is restarted and never kept
// (TestAMessageWhoseAckWaitPassedStillAwaitsAnAck). RestartAtFloor does not read the consumer's
// waiting pull requests: the server drops one whose reply subject has no interest left
// (RestartAtFloorDroppingRequests says when), and a pull its caller stopped (SessionPull.Stop) on
// the connection it was sent on leaves its requests none once the server has the unsubscribe. A
// pull lost with its connection can leave the server a request that the old connection's
// subscription still reaches, so the restart after such a pull is RestartAtFloorDroppingRequests.
//
// A consumer with nothing awaiting an ack whose next sequence (ackFloor plus one) is past the
// sequence after the stream's last is not kept but restarted: such a consumer skips every message
// the stream stores below its start. It is deleted and created again at that next sequence, as a
// consumer awaiting an ack is, and that create, like every create a restart sends, clamps a start
// past the end to the stream's first sequence and logs the clamp (create), so the first message the
// consumer hands over is the first the stream holds on its filters. Whether it is past the end is
// read from stream reads that began after the consumer's info was read, made until one catches
// the next sequence up or the pause window pastEndWait bounds has passed (keepAtFloor,
// pastStreamEnd), so no consumer is restarted for a stream read that trailed it: one that began
// before the info read, or one a server answered from a copy of the stream that trails the
// consumer's. The create that follows takes that verdict and does not wait again.
//
// A consumer whose ack floor, as the server reports it (AckFloor.Stream), is above the stream's
// last sequence is not kept either, whether or not anything it delivered awaits an ack: ackFloor
// reads no lower than that floor, so the consumer's next sequence is past the end. It is deleted
// and created again through create, which clamps that start to the stream's first sequence and
// writes the clamp's WARN line, whose asked_start is the floor ackFloor read plus one. Such a floor
// says the stream's sequences went back while the stream kept its identity, and the messages now
// at the sequences up to it are ones the consumer was never handed. nats-server v2.15.1 leaves a
// consumer in that state in two ways. One is a one-copy stream that lost every message, the
// consumer having delivered nothing before the loss: the server does not reconcile it
// (server/filestore.go v2.15.1, stateWithCopyLocked, lines 14324 and 14344-14373; ackFloor), so a
// consumer started at N + 1 on a stream of N messages still reports an ack floor of N in its stream
// sequence and 0 in its consumer sequence, a delivered stream sequence of N and OptStartSeq N + 1,
// and is handed none of the messages the stream stores after the loss below N + 1
// (TestRestartAtFloorRestartsAConsumerAWholeLossLeftUnreconciledAtTheStreamsFirstSequence). The
// other is a consumer an earlier build created past the stream's end, before create clamped every
// start, which that server reports with an ack floor of OptStartSeq - 1
// (TestAConsumerAnEarlierBuildLeftPastTheEndIsRestartedAtTheStreamsFirstSequence). A restore from a
// backup brings each consumer back at the backup's own floor, inside the restored stream, so it
// does not reach that state. A start at the stream's first sequence can hand the session again
// messages it was handed before the sequences went back, which its plugin's ledger drops within
// 72 hours (DELIVERY_DUPLICATE_WINDOW_MS) and 20,000 frames (DELIVERY_LEDGER_LIMIT).
//
// A restart that deletes makes the floor's next sequence the consumer's pending start until a
// create at it is confirmed. It is recorded before the delete, so a delete that failed, its answer
// lost while the server applied it, leaves it as surely as a create that failed after a delete that
// succeeded. The next RestartAtFloor that finds the consumer missing creates it at the pending
// start rather than returning ErrSessionConsumerNotFound, and so does an Ensure (Ensure); a pending
// start past the stream's end is clamped there as any start is (create). A consumer still there (a
// delete the server never applied, a create it applied whose answer was lost) restarts from its
// own floor, as the restart before it did: at the pending start or past it, or, where create
// clamped a pending start past the end, at the stream's first sequence or past it. A consumer
// missing with no pending start (never created, or removed after SessionConsumerInactiveThreshold)
// is ErrSessionConsumerNotFound, as before.
//
// The pending start is this SessionConsumers' own, in memory. Its rule holds only while every call
// for one session through it waits for the one before (the listener holds a lock per session
// around each): two at once could read and change the consumer between each other's info, delete
// and create. Another SessionConsumers knows nothing of it, whether a second listener's or the one
// a listener killed between a delete and its create opens when it starts again: while the consumer
// is missing its Ensure creates it at the start it is given, or, given none, at what the stream
// holds on the session's own agent subject, its restart reads the consumer as missing, and its
// calls are not ordered with this one's.
func (s *SessionConsumers) RestartAtFloor(ctx context.Context, sessionID string, subjects []string) (SessionConsumerStart, error) {
	return s.restartAtFloor(ctx, sessionID, subjects, false)
}

// RestartAtFloorDroppingRequests is RestartAtFloor for the restart that follows a pull of the
// consumer that itself ended, lost with its connection or failed (cmd/listener's
// sessionRelays.restart). It keeps the consumer only when nothing it delivered awaits an ack and
// the server reports no waiting pull request for it (NumWaiting 0, mayKeepAtFloor). Any other
// consumer it deletes and creates again at the sequence after its floor, as RestartAtFloor does
// for a consumer awaiting an ack, and in the fresh mode it replaces the current there
// (freshRestartAtFloor).
//
// nats-server keeps a waiting pull request while its account has interest on the request's reply
// subject, and hands the next message to the first such request in the consumer's queue; it drops
// one with no interest left, and one past its expiry (nats-server v2.15.1 server/consumer.go,
// nextWaiting and processWaiting). So before its expiry it drops a waiting pull request only once
// no subscription on its reply inbox is left, which for the connection the request was sent on
// comes when the server reads that connection's close. A proxy or load balancer that keeps the
// server's end of the old connection open puts that close off, so the request can stand until it
// expires (sessionPullExpires, 30 s). nats.go subscribes every subscription again on the new
// connection at a reconnect, so a detach (SessionPull.Detach) or an unsubscribe (SessionPull.Stop)
// on the connection that came back takes away only that new subscription, never the old
// connection's. A consumer kept with such a request waiting would hand the next message stored to
// that request, into an inbox nobody reads, and the session would be sent the message only once
// its ack wait (SessionConsumerAckWait) had passed.
//
// The server counts a consumer's waiting requests in its info after it has dropped each one with
// no interest left or past its expiry (nats-server v2.15.1 server/consumer.go,
// infoWithSnapAndReply calling processWaiting), so a NumWaiting above 0 at the restart's read is a
// request some subscription still reaches. The caller reads the consumer before it starts its next
// pull, so none of those requests is that pull's: after a reconnect it is the old connection's,
// which nothing on the client can take away. A consumer's delete takes its waiting pull requests
// with it: the server answers each with 409 Consumer Deleted and empties the queue (nats-server
// v2.15.1 server/consumer.go, stopWithFlags calling releaseAnyPendingRequests). The consumer
// created again starts with no waiting request, and so does the fresh mode's replacement, whose
// predecessor is deleted, its requests with it, once the replacement is published (consumernames
// Names.Replace). After a reconnect whose old connection the server has already closed, no request
// waits, and the consumer is kept as RestartAtFloor keeps it.
//
// A message the old pull took and nobody acked awaits an ack at the restart's read, so the
// consumer is created again at the floor, which delivers it again at once, as RestartAtFloor
// delivers one.
func (s *SessionConsumers) RestartAtFloorDroppingRequests(ctx context.Context, sessionID string, subjects []string) (SessionConsumerStart, error) {
	return s.restartAtFloor(ctx, sessionID, subjects, true)
}

// mayKeepAtFloor reports whether a restart at the floor may keep the consumer info reads
// (keepAtFloor) rather than create it again: nothing it delivered awaits an ack, and, for a
// restart that drops the waiting pull requests (RestartAtFloorDroppingRequests), the server
// reports none waiting for it.
func mayKeepAtFloor(info *jetstream.ConsumerInfo, dropRequests bool) bool {
	return info.NumAckPending == 0 && (!dropRequests || info.NumWaiting == 0)
}

// restartAtFloor is RestartAtFloor, and with dropRequests RestartAtFloorDroppingRequests: the two
// differ only in the consumer they may keep (mayKeepAtFloor).
func (s *SessionConsumers) restartAtFloor(ctx context.Context, sessionID string, subjects []string, dropRequests bool) (SessionConsumerStart, error) {
	if s.fresh != nil {
		return s.freshRestartAtFloor(ctx, sessionID, subjects, dropRequests)
	}
	name, filters, err := sessionConsumerTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	// The stream's state is read alongside the consumer's info, from a read the restarts at once
	// share (streamState); only a restart that can keep the consumer waits for it.
	stream := s.joinStreamRead()
	info, err := s.info(ctx, name)
	var judged *judgedEnd
	if err == nil && mayKeepAtFloor(info, dropRequests) {
		// A consumer keepAtFloor does not keep, its next sequence past the stream's end, is
		// restarted below at that sequence, as one awaiting an ack is, and its create takes the
		// keep check's verdict rather than waiting again.
		start, kept, past, keepErr := s.keepAtFloor(ctx, sessionID, name, info, filters, stream)
		if keepErr != nil || kept {
			return start, keepErr
		}
		judged = past
	}
	var startSeq uint64
	var passedOver map[string]uint64
	// redeliver is set when the consumer read had delivered messages awaiting an acknowledgement,
	// which the create below delivers again (SessionConsumerStart.Redeliver). prior is the
	// consumer the restart deletes, as info read it before the delete, and nil when it found none
	// (SessionConsumerStart.PriorDelivered).
	redeliver := false
	var prior *jetstream.ConsumerInfo
	switch {
	case err == nil:
		startSeq = ackFloor(info) + 1
		redeliver = info.NumAckPending > 0
		prior = info
		// The consumer created again at startSeq holds nothing on a subject its filter drops,
		// so every message on it from startSeq on, delivered and awaiting an ack or not, is
		// passed over: counted before the delete, as an update's are (passedOverBy). The loss is
		// certain once the delete lands, so it is reported then, before the create: a create that
		// fails leaves the next call to create the consumer at the pending start with the filter
		// it is given, and that call reads no deleted consumer to count against.
		passedOver, err = s.passedOverBy(ctx, name, info, filters, startSeq)
		if err != nil {
			return SessionConsumerStart{}, err
		}
		s.setPendingStart(name, startSeq)
		if _, err := s.delete(ctx, name); err != nil {
			// A delete with no answer may have landed: it is read back, and the loss reported
			// as for a landed delete when it did (reportUnansweredDelete). An answer the server
			// sent, a refusal included, is definite, and nothing was deleted.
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
	start, err := s.create(ctx, sessionID, name, filters, consumerStart{seq: startSeq, judged: judged})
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

// keepAtFloor is RestartAtFloor or RestartAtFloorDroppingRequests of consumer name, read as info,
// when that restart may keep it (mayKeepAtFloor): it updates the consumer's filters and settings
// in place, drops any pending start (the consumer exists, so it holds its own position), and
// returns the sequence the consumer examines next as the start, with the stream's identity, gap
// and last sequence as the stream read it held that sequence to reads them, and info as the prior
// consumer (SessionConsumerStart.LastSeq, PriorDelivered), and true.
//
// A consumer whose next sequence (ackFloor plus one) is past the sequence after the stream's last
// is not kept (RestartAtFloor): that sequence is held to stream, joined before the consumer's info
// was read, and to the reads pastStreamEnd makes where it is past that one's end. keepAtFloor then
// sends no update, leaves any pending start, and returns false with that verdict (judgedEnd), and
// RestartAtFloor deletes the consumer and creates it at that next sequence, which create clamps to
// the stream's first sequence without waiting again.
//
// On nats-server v2.15.1 the consumers that reach that check past the end are the two whose ack
// floor, as the server reports it, is above the stream's last sequence (RestartAtFloor): the one a
// one-copy stream's loss of every message left unreconciled, and one an earlier build created past
// the end, which that server reports with an ack floor of OptStartSeq - 1. A live consumer's
// delivered sequence never passes the last sequence of its own leader's copy of the stream, and
// the reconcile after a one-copy stream lost data pulls a consumer back to an ack floor inside the
// stream; a read from a copy that trails the leader's is what pastStreamEnd waits out. On
// nats-server v2.10.29, which has no such reconcile and reports an ack floor of 0 for a consumer
// that has acked nothing, a consumer with that floor of 0 whose start is past the end reaches the
// check too, through ackFloor's OptStartSeq - 1 term, as one an earlier build created there does.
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

// judgedEnd is pastStreamEnd's verdict that seq is past the end of read, the last read its wait
// made. A restart hands it from its keep check to its create (consumerStart.judged), so a consumer
// past the end costs that restart one wait, not two.
type judgedEnd struct {
	seq  uint64
	read sessionStreamState
}

// pastStreamEnd reports whether stream sequence seq, a position of session sessionID, is past the
// sequence after the stream's last, and returns the stream read that settled it: the read the
// caller then takes Gap and StreamID from, and whose first sequence (firstStart) a position past
// its end is moved to. read is the read the caller fixed seq against. A seq at or below the
// sequence after read's last is not past the end, and pastStreamEnd returns read and false with no
// call of its own.
//
// A seq past read's end is read against again, because read can trail it: in create, a message
// stored after read can be the first one on the session's agent subject (firstOwnMessage), which a
// start of 0 is then fixed to; in keepAtFloor, read was joined before the consumer's info was read
// (RestartAtFloor); and on every path, read is the copy of the stream of the server that answered
// it, while the position came from a consumer's leader's copy, which can be ahead (pastEndWait).
// So pastStreamEnd reads the stream again (streamState, each read beginning after the read before
// it answered): at once, then after pauses on the client's own clock (pastEndRereadFirst,
// pastEndRereadMost), until a read's end reaches seq or the pause window has passed
// (pastEndWaitWithin). An in-flight streamState call may outlast that window, within ctx; its
// shared request has its own bound (streamReadWait). It returns the last read, and true only when
// seq is past that read's end too: a stream that lost its tail stays past it, and a read that
// trailed catches up. Every later read that catches seq up is logged at INFO, including the immediate
// reread, naming the session (session_id), the position (position), the last sequence of the read
// the caller fixed it against (stream_last_seq) and of the read that caught it up
// (caught_up_last_seq), and how long the wait took (waited_ms, which can be zero). A read that
// fails returns its error, and ctx's end during a pause returns ctx's error, named as streamState
// names it.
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

// pastEndWaitWithin sets pastStreamEnd's pause window: the handle's pastEndWait, and at most half
// of what ctx has left, so pauses leave time for the caller's own work, such as a registration's
// create. It is not a bound on total elapsed time: an in-flight streamState call may outlast the
// window, within ctx, and its shared request is bounded by the client's WithRequestWait or
// sessionStreamReadWait (five seconds) when unset.
func (s *SessionConsumers) pastEndWaitWithin(ctx context.Context) time.Duration {
	wait := cmp.Or(s.pastEndWait, pastEndWait)
	if deadline, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(deadline)/2)
	}
	return wait
}

// firstStart is the stream's first sequence as state read it, as the start of a consumer created
// there (create's clamp): the first message the stream holds, so the first message the consumer
// hands over is the first the stream holds on its filters. A stream that has stored nothing
// reports a first sequence of 0, which no consumer starts at, so the start is then 1, the sequence
// the stream stores next; and it is never past the sequence after the stream's last, so a start
// this answers is never itself past the stream's end.
func (state sessionStreamState) firstStart() uint64 {
	return min(max(state.firstSeq, 1), state.lastSeq+1)
}

// SessionConsumerDelete is what Delete did to a session's consumer, in either naming mode.
type SessionConsumerDelete struct {
	// Floor is the floor the call recorded on the session's resume lane (Delete says which; the
	// fresh mode's is the one its record's delete recorded, consumernames.Deletion).
	Floor uint64
	// Deleted is set when the call deleted a consumer: the server answered the delete it sent
	// with no error. It is unset for a session id that names no consumer, for a consumer the
	// stream no longer held, whether the call's own read found it missing or the server answered
	// its delete that the consumer was not found (another listener deleted it after the caller
	// listed it), and for a call that failed before the server answered its delete. In the fresh
	// mode the write of the session's record that follows the delete can still fail the call.
	Deleted bool
	// Owed is how many of the session's messages the consumer it deleted still owed it, from the
	// info the call deleted on (the caller's listed info, or the call's own read): the messages
	// the consumer had yet to deliver (NumPending) and those it delivered that awaited an ack
	// (NumAckPending). It is 0 unless Deleted is set.
	Owed uint64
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

// consumerReplyWitness records replies to one operation without changing its context's
// deadline, cancellation or other values.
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

// deleteSession is the shared cleanup for Delete and DeleteAnswered.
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

// recordDroppedStart records the position a delete that found no consumer is about to drop, and
// then drops it, answering the floor it recorded (Delete). A consumer missing with a pending
// start behind it is one a restart (RestartAtFloor) deleted and did not create again, so that
// pending start - the sequence the restart would have created the consumer at - is the one
// position anyone holds for the session, and the record this writes holds the sequence before
// it, the floor that restart read, or the sequence before the stream's first where that floor is
// past the stream's end, as every record does (recordResumeFloorAt, SessionResumeSubject): a
// restart of a consumer past the end leaves such a pending start, and the next create of the
// session then starts at the stream's first sequence and skips none of the messages the stream
// holds, which were never handed to that consumer. Clearing the start with nothing recorded
// would leave the session's position nowhere, which is what the delete promises never to do, so
// a publish that failed returns its error and clears nothing, as it does for a consumer that is
// there. A missing consumer with no pending start has no position to record, is no error, and
// answers the floor of a call that recorded nothing: 0.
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

// pendingStart is consumer name's pending start (RestartAtFloor), and whether it has one.
func (s *SessionConsumers) pendingStart(name string) (uint64, bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	start, ok := s.pending[name]
	return start, ok
}

// setPendingStart records start as consumer name's pending start (RestartAtFloor), or drops the
// one it has when start is 0.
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

// ackFloor is AckFloor of info.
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
// (TestRestartAtFloorAfterEveryMessageWasLostRedeliversPastTheStartWhenTheConsumerHadDelivered;
// TestRestartAtFloorAfterAOneCopyStreamLostEveryMessageDeliversThePendingMessagesAgain too).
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
// until it is acked, however long ago its ack wait passed. Measured against nats-server v2.15.1 in
// TestAMessageWhoseAckWaitPassedStillAwaitsAnAck: a message delivered once and never answered,
// its ack wait passed three times over, still counts in NumAckPending and the server's floor stays
// below it, before a later message is acked and after, so a restart hands it to the session again.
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
	_, err := s.listConsumerPage(ctx, CallerSessionConsumers, true, math.MaxInt32)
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

// listConsumerPage asks for the page at offset of the stream's consumer list
// (consumerListPage) on the session consumers' client (consumerRequest): a raw request of caller,
// the fixed caller of the method that lists (session_consumers for the session consumers' list and
// probe, gated, census for ListConsumers, which is not), and what it returns one operation of that
// caller.
func (s *SessionConsumers) listConsumerPage(ctx context.Context, caller JetStreamCaller, gated bool, offset int) (page consumerListPage, err error) {
	defer func() { s.client.apiBank().operationReturned(caller, OperationAPI, err) }()
	if err := s.client.consumerRequest(ctx, caller, gated, "$JS.API.CONSUMER.LIST."+Stream, struct {
		Offset int `json:"offset"`
	}{offset}, &page); err != nil {
		return consumerListPage{}, err
	}
	if page.Error != nil {
		return consumerListPage{}, fmt.Errorf("bus: list the consumers of %s: %w", Stream, page.Error)
	}
	return page, nil
}

// consumerList reads the stream's consumer list as listConsumers reads it, from one read whose
// pages add up, each page asked by listConsumerPage under caller and gated: the consumers that
// read lists, each once, with the names its pages report missing and offline. The session
// consumers' list (eachListedConsumer) and the census's (ListConsumers) both read it here.
func (s *SessionConsumers) consumerList(ctx context.Context, caller JetStreamCaller, gated bool) (ConsumerList, error) {
	return listConsumers(ctx, Stream, func(ctx context.Context, offset int) (consumerListPage, error) {
		return s.listConsumerPage(ctx, caller, gated, offset)
	})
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
	err := s.eachListedConsumer(ctx, CallerSessionConsumers, true, func(info *jetstream.ConsumerInfo) {
		if sessionID, ok := strings.CutPrefix(info.Name, sessionConsumerPrefix); ok {
			listed[sessionID] = info
		}
	})
	if err != nil {
		return nil, err
	}
	return listed, nil
}

// eachListedConsumer hands each consumer of the stream to each, as the paged consumer list
// ($JS.API.CONSUMER.LIST) answers them, from one read of the list whose pages add up
// (listConsumers): each answered record whose name is not empty and that no page of the read names
// in Missing or Offline, once, in the order of the list. So each is handed neither a consumer the
// server could not read nor the stand-in of one whose peers are all offline, whose name is empty
// (consumerListPage), and no consumer twice, nor a read that misses one the stream held all
// through it. It hands nothing on from a read it throws away, and nothing at all when no read adds
// up in consumerListReads reads, which fails the list. A list the NATS user may not make is
// ErrConsumerNotGranted (consumerRequest). caller and gated are each page request's accounting
// caller and marker gate (listConsumerPage).
func (s *SessionConsumers) eachListedConsumer(ctx context.Context, caller JetStreamCaller, gated bool, each func(*jetstream.ConsumerInfo)) error {
	listed, err := s.consumerList(ctx, caller, gated)
	if err != nil {
		return err
	}
	for _, info := range listed.Consumers {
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

// sessionConsumerTarget names sessionID's consumer and reduces subjects to its filters
// (SessionConsumerFilters), refusing a session that can have no consumer and a filter set that is
// empty, which would deliver the whole stream.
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
	// Fed is the subjects, of those SessionConsumerReduction was handed, whose forms
	// (contracts.TopicForms) went into Subject, each once and in the order handed: the subject a
	// form is of, where Subject is that form as it came; and, where the reduction merged two
	// overlapping filters into their common prefix and `>`, every subject a form of which fed that
	// merge or a merge before it. A form another filter contains is dropped, and feeds nothing.
	Fed []string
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

// sessionConsumerForms is every form of each of subjects (contracts.TopicForms), in order, and,
// when track is set, beside each form the index in subjects of the subject it is a form of.
func sessionConsumerForms(subjects []string, track bool) ([]string, []int) {
	forms := make([]string, 0, 2*len(subjects))
	var fedBy []int
	if track {
		fedBy = make([]int, 0, 2*len(subjects))
	}
	for index, subject := range subjects {
		for _, form := range contracts.TopicForms(subject) {
			forms = append(forms, form)
			if track {
				fedBy = append(fedBy, index)
			}
		}
	}
	return forms, fedBy
}

// applySettings sets the session consumer settings and filters on config, leaving what an update
// may not change (its name, deliver policy and start sequence, ack policy) as it is.
func (s *SessionConsumers) applySettings(config *jetstream.ConsumerConfig, filters []string) {
	config.AckPolicy = jetstream.AckExplicitPolicy
	config.AckWait = s.ackWait
	config.MaxAckPending = s.maxAckPending
	// No limit: the server delivers a message until the session acks it, and what bounds how
	// often a message the session refuses comes back is the relay's nak ladder (cmd/listener
	// relayNakDelayFor, up to relayNakDelayMax). A limit would stop delivering a message the
	// session never took, and ackFloor would read it as acked.
	config.MaxDeliver = -1
	config.InactiveThreshold = s.inactiveThreshold
	config.FilterSubject = ""
	config.FilterSubjects = filters
}

// update sends consumer name's correction (updated) of its configuration, as info read it, when
// that changes anything, and reports whether it sent it. An update that drops a subject with
// messages waiting on it is reported to the narrowed hook (passedOverBy).
func (s *SessionConsumers) update(ctx context.Context, sessionID, name string, info *jetstream.ConsumerInfo, filters []string) (bool, error) {
	next, changed := s.updated(info.Config, filters)
	if !changed {
		return false, nil
	}
	// nats-server goes on from the consumer's position with the new filters, so a message the
	// consumer has not delivered on a subject they drop is never delivered.
	passedOver, err := s.passedOverBy(ctx, name, info, filters, max(info.Delivered.Stream, ackFloor(info))+1)
	if err != nil {
		return false, err
	}
	if _, err := s.upsert(ctx, name, next, "update"); err != nil {
		return false, err
	}
	s.reportNarrowed(sessionID, passedOver)
	return true, nil
}

// SetNarrowed sets the hook a change of a consumer's filter calls when it passes messages over,
// whose new filter drops a subject no subject of it contains while the stream holds messages on
// that subject from the consumer's position on: an update, once the server took it; a restart at
// the ack floor that deletes the consumer and creates it again, once its delete landed and before
// its create; and the fresh mode's restart, which replaces the consumer with a fresh one at the
// sequence after its floor, once the replacement is published (freshRestartAtFloor), whatever the
// predecessor's delete did after. Those messages were counted for the session at their publish and
// are never delivered to it. passedOver holds, for each such subject, how many messages the stream
// held on it from that position on (passedOverBy): an observation read just before the change, so
// a message stored on the subject, or delivered from it, between that read and the change makes
// the real loss differ from it by one each. confirmed is false only for a restart whose delete went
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

// reportNarrowed calls the narrowed hook with passedOver, confirmed, when it holds any subject.
func (s *SessionConsumers) reportNarrowed(sessionID string, passedOver map[string]uint64) {
	s.reportNarrowedAs(sessionID, passedOver, true)
}

// reportNarrowedAs calls the narrowed hook with passedOver and confirmed, when it holds any
// subject.
func (s *SessionConsumers) reportNarrowedAs(sessionID string, passedOver map[string]uint64, confirmed bool) {
	if s.narrowed != nil && len(passedOver) > 0 {
		s.narrowed(sessionID, passedOver, confirmed)
	}
}

// deleteReadBackTimeout bounds the read of a consumer whose delete went unanswered
// (reportUnansweredDelete), within the caller's own ctx: a read whose ctx has ended sends no
// request (publishConfirmed) and fails, so the loss is then reported unconfirmed rather than read
// past the caller's bound.
const deleteReadBackTimeout = 2 * time.Second

// reportUnansweredDelete reports the loss passedOver counted for a restart of consumer name whose
// delete went unanswered (errDeleteUnanswered), the server having applied it or not. It reads the
// consumer back: one the stream no longer holds was deleted, and the loss is reported as for a
// delete that answered; one still there was not, and nothing is reported, since the next restart
// counts it again from its own floor; and a read that fails too reports the loss unconfirmed, as
// the delete may have made it, rather than leave it silent, since the next call that finds the
// consumer missing creates it at the pending start and counts nothing.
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

// passedOverBy counts pending messages on each dropped filter. A GitHub wildcard that still
// covers every non-CI kind passes over only the CI part not kept by an explicit follow.
// A lost connection aborts the change so the caller counts again before changing the filter.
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
		ci := contracts.GithubCIOnlyFromWildcard(subject)
		if len(ci) != 0 && !slices.ContainsFunc(contracts.GithubTopicWithoutCI(subject), func(filter string) bool {
			return !kept(filter)
		}) {
			for _, part := range ci {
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

// The retained filters are disjoint, so a surviving CI message is subtracted at most once.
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

// A pair of overlapping NATS filters intersects at the more specific token of each pair.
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

// passedOverConsumerPrefix begins the name of the consumer pendingOn counts through, in place of
// sessionConsumerPrefix, so no list of session consumers (ListSessionConsumers) reads it as one: a
// name of one token, as the session-consumer grant takes (natsgrant, CONSUMER.CREATE.<stream>.*).
const passedOverConsumerPrefix = "p-"

// pendingOn is how many messages the stream holds on subject from stream sequence from on: it
// creates a consumer of its own on the stream, filtering on subject alone and starting at from,
// reads the count the server answers it has to deliver (NumPending), and deletes it. A connection
// loss is returned for the caller's unlocked retry; any other failure is logged and answered as 0,
// so the filter change goes on.
func (s *SessionConsumers) pendingOn(ctx context.Context, name, subject string, from uint64) (uint64, error) {
	counter := passedOverConsumerPrefix + strings.TrimPrefix(name, sessionConsumerPrefix)
	// No Replicas: the counter takes the stream's copies, since nats-server refuses a consumer with
	// fewer copies than an interest stream (server/consumer.go, v2.15.4).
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

// updated is the correction of current, a session consumer's configuration as the server answers
// it, to filters, and whether it changes anything an update sends. In the fixed mode it is current
// with the session consumer settings and filters applied, today's correction. In the fresh mode it
// is the whole configuration the family's create gives (freshConfig) at current's own start, with
// what no update changes kept (CorrectedConfig): so a consumer adopted with a max batch, headers
// only or any other setting an update changes, or one updated so since, delivers only as
// the family creates it. Its session is the one the consumer's own metadata names: every update of
// a fresh-mode current follows Names.Owns, which checks that pair, and KeepListed reads only
// whether the correction would change anything.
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

// consumerStart is where create starts a session's consumer: seq, the sequence asked for (0 for
// none); caller, whether seq is the caller's own start rather than a pending one a restart left;
// afterStop, whether the session's stored interest row was stopped (EnsureAfterStop); and judged,
// when not nil, a restart's verdict that seq is past the stream's end (keepAtFloor), which create
// takes in place of a wait of its own.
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
	// Start is what the create answers once the server confirms it: Created set, the start, its
	// gap, whether that start was clamped (Clamped), the stream's identity, the ack floor and the
	// stream's last sequence (LastSeq) create fixed from its reads. Only the server's CreatedAt is
	// left out, which Send's answer carries.
	Start SessionConsumerStart

	s         *SessionConsumers
	sessionID string
	config    jetstream.ConsumerConfig
	// lowered, asked, floor and recordStream are the INFO line of a caller's start the resume
	// record lowered; clamped, unclamped and bound the WARN line of a start moved from past the
	// stream's end (create).
	lowered      bool
	asked, floor uint64
	recordStream string
	clamped      bool
	unclamped    uint64
	bound        sessionStreamState
}

// planCreate is create's reads: it fixes the start of consumer name as create's doc says, and
// answers the create unsent.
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
		// A pending or a kept start read no record, so only a caller's start is lowered here.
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
	// bound is the stream read the start is held to: state, a later read pastStreamEnd made when
	// the start is past state's end, or the read a restart's keep check judged it past the end of.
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

// send is Send without the pending start's release, which create's callers make themselves.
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

// firstOwnMessage is the first sequence the stream holds on sessionID's own agent subject, in
// either form (contracts.TopicForms of contracts.LegacyAgentSubject: the old form, and the new
// one under any project), and none when it holds nothing there. It makes one stored-message read
// per form, which creates nothing on the server: a read's nats.ErrMsgNotFound is the stream
// holding nothing on that form, no failure, and a session nothing was ever sent to starts at none,
// the stream's end. Any other error is returned.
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

// consumerAPI is the JetStream API subject of operation op on consumer name of the stream.
func consumerAPI(op, name string) string {
	return "$JS.API.CONSUMER." + op + "." + Stream + "." + name
}

// consumerResponse is the JetStream API's answer to a consumer's create, update or info.
type consumerResponse struct {
	jetstream.ConsumerInfo
	Error *jetstream.APIError `json:"error"`
}

// upsert sends config to the server as consumer name's create or update (action): a raw request
// of the caller session_consumers, and what it returns one operation of that caller.
func (s *SessionConsumers) upsert(ctx context.Context, name string, config jetstream.ConsumerConfig, action string) (info *jetstream.ConsumerInfo, err error) {
	defer func() { s.client.apiBank().operationReturned(CallerSessionConsumers, OperationAPI, err) }()
	info, err = s.client.upsertConsumer(ctx, CallerSessionConsumers, name, config, action)
	var refused *jetstream.APIError
	if !errors.As(err, &refused) {
		return info, err
	}
	// The server refuses a create once the stream holds its max_consumers, and that refusal is the
	// session's whole delivery: it is surfaced as ErrConsumerLimitReached so the listener can name
	// the cause rather than report a consumer it could not create.
	if errors.Is(refused, jetstream.ErrMaximumConsumersLimit) {
		return nil, fmt.Errorf("%w: %s session consumer %s: %w", ErrConsumerLimitReached, action, name, refused)
	}
	if refused.ErrorCode == clusterNotAvailable {
		return nil, fmt.Errorf("%w: %s session consumer %s: %w", ErrConsumerWriteUnconfirmed, action, name, refused)
	}
	return nil, fmt.Errorf("bus: %s session consumer %s: %w", action, name, refused)
}

// info reads consumer name, or returns ErrSessionConsumerNotFound: a raw request of the caller
// session_consumers, and what it returns one operation of that caller.
func (s *SessionConsumers) info(ctx context.Context, name string) (consumer *jetstream.ConsumerInfo, err error) {
	defer func() { s.client.apiBank().operationReturned(CallerSessionConsumers, OperationAPI, err) }()
	s.pendingMu.Lock()
	fault := s.infoFault
	s.pendingMu.Unlock()
	if fault != nil {
		if err := fault(name); err != nil {
			return nil, err
		}
	}
	consumer, err = s.client.consumerInfo(ctx, CallerSessionConsumers, name)
	var refused *jetstream.APIError
	if !errors.As(err, &refused) {
		return consumer, err
	}
	if refused.ErrorCode == jetstream.JSErrCodeConsumerNotFound {
		return nil, fmt.Errorf("%w: %s", ErrSessionConsumerNotFound, name)
	}
	return nil, fmt.Errorf("bus: read session consumer %s: %w", name, refused)
}

// upsertConsumer sends config to the server as consumer name's create or update (action), a raw
// request of caller (consumerRequest, gated), and answers the consumer's info; the server's
// refusal is its *jetstream.APIError, unwrapped. Its caller counts its operation.
func (c *Client) upsertConsumer(ctx context.Context, caller JetStreamCaller, name string, config jetstream.ConsumerConfig, action string) (*jetstream.ConsumerInfo, error) {
	request := struct {
		Stream string                    `json:"stream_name"`
		Config *jetstream.ConsumerConfig `json:"config"`
		Action string                    `json:"action"`
	}{Stream: Stream, Config: &config, Action: action}
	var response consumerResponse
	if err := c.consumerRequest(ctx, caller, true, consumerAPI("CREATE", name), request, &response); err != nil {
		return nil, err
	}
	if response.Error != nil {
		return nil, response.Error
	}
	return &response.ConsumerInfo, nil
}

// consumerInfo reads consumer name, a raw request of caller (consumerRequest, gated); the server's
// refusal is its *jetstream.APIError, unwrapped. Its caller counts its operation.
func (c *Client) consumerInfo(ctx context.Context, caller JetStreamCaller, name string) (*jetstream.ConsumerInfo, error) {
	var response consumerResponse
	if err := c.consumerRequest(ctx, caller, true, consumerAPI("INFO", name), nil, &response); err != nil {
		return nil, err
	}
	if response.Error != nil {
		return nil, response.Error
	}
	return &response.ConsumerInfo, nil
}

// errDeleteUnanswered wraps the error of a consumer delete that brought no answer from the server
// (delete): a request that timed out, a connection lost, an answer that does not decode. The server
// may have applied such a delete; an answer it sent, its refusal under the grant included, is
// definite.
var errDeleteUnanswered = errors.New("bus: the delete of a session consumer brought no answer")

// delete deletes consumer name and reports whether the server deleted it; one the stream does not
// hold is no error, and reports false. An error with no answer from the server wraps
// errDeleteUnanswered. The delete is a raw request of the caller session_consumers, and what it
// returns one operation of that caller.
func (s *SessionConsumers) delete(ctx context.Context, name string) (deleted bool, err error) {
	defer func() { s.client.apiBank().operationReturned(CallerSessionConsumers, OperationAPI, err) }()
	var response struct {
		Error *jetstream.APIError `json:"error"`
	}
	s.pendingMu.Lock()
	sendFault := s.deleteSendFault
	s.pendingMu.Unlock()
	if sendFault != nil {
		err = sendFault(name)
	}
	if err == nil {
		err = s.client.consumerRequest(ctx, CallerSessionConsumers, true, consumerAPI("DELETE", name), nil, &response)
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

// consumerRequest sends request, JSON or nothing when nil, to a consumer API subject and decodes the
// answer into response: a raw request of caller, the fixed caller of the method that sends it
// (requestConfirmed), whose operation that method counts. It is every consumer API request of this
// package: the session consumers' and the adoption check's (ConsumerAdoptable), each gated, and the
// census's, which is not. A request the server refuses under the connection's grant is
// ErrConsumerNotGranted. When gated is set, on a client with a marker gate (GateOnMarker) a request
// the gate does not admit on the connection it would go out on is ErrMarkerUnread, unsent. The
// census reads and makes no consumer a selection record names: its own durable, which no naming
// family holds, and the stream's list and each consumer's info, which it only reads. A gated
// reply records the answered session-consumer call before decoding it
// (SessionConsumers.ConsumerCallAnswered).
func (c *Client) consumerRequest(ctx context.Context, caller JetStreamCaller, gated bool, subject string, request, response any) error {
	var data []byte
	if request != nil {
		var err error
		if data, err = json.Marshal(request); err != nil {
			return err
		}
	}
	reply, err := c.request(ctx, caller, &nats.Msg{Subject: subject, Data: data}, gated)
	if errors.Is(err, ErrPublishDenied) {
		return fmt.Errorf("%w: %w", ErrConsumerNotGranted, err)
	}
	if err != nil {
		return err
	}
	if gated {
		c.consumerAnswered.Store(true)
		if w, ok := ctx.Value(consumerReplyWitnessKey{}).(*consumerReplyWitness); ok {
			w.replied.Store(true)
		}
	}
	if err := json.Unmarshal(reply.Data, response); err != nil {
		return fmt.Errorf("bus: read the answer of %s: %w", subject, err)
	}
	return nil
}
