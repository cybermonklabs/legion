package bus

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/clock"
)

type subscriptionTransport uint8

const (
	jetStreamSubscription subscriptionTransport = iota
	coreSubscription
	subscriptionCount
)

// clientStopMode is how the client was stopped, which decides what a bind that ends after the stop
// does with what it bound (endBind).
type clientStopMode uint8

const (
	clientRunning clientStopMode = iota
	// clientDraining: Drain is taking the subscriptions it drains itself. A bind that ends now
	// installs for its next pass.
	clientDraining
	// clientDrainCollected: Drain has taken the last of those subscriptions, just before it drains
	// the connection. A bind that ends now drains what it bound.
	clientDrainCollected
	// clientClosed: Close stopped the client. A bind that ends now unsubscribes what it bound.
	clientClosed
)

type recoverableSubscription struct {
	transport subscriptionTransport
	subject   string
	queue     string
	handler   nats.MsgHandler
	opts      []nats.SubOpt
	active    *nats.Subscription
	// subscribed is the handle Subscribe returned: the one its own bind installed, when that bind
	// succeeded. DrainSubscription names the registration by it; a later restore's bind replaces
	// active and leaves it. When Subscribe's own bind failed (the server refused it, or a background
	// client has not connected yet) it stays nil, and the restore that binds the registration
	// installs only active, a handle no caller holds: the caller gives such a registration up with
	// ReleaseFailed, or its next Subscribe replaces it, never a DrainSubscription.
	subscribed *nats.Subscription
	// binding is set while a bind of this registration is in flight, and closed when it ends. A
	// registration has one bind at a time: a restore leaves one that has a bind in flight, and a
	// registration that replaces it waits for that bind first.
	binding chan struct{}
	// refused is set when the server refused the subscription the client last sent for this
	// registration on its current connection (onAsyncError), and cleared each time it is sent
	// again: by the bind of a registration or of a restore, and by nats.go itself on a reconnect in
	// place (countConnectionEvent). ResendRefusedCore clears it only once the server has accepted
	// what it sent. nats.go keeps a refused subscription valid, so without it a lane the server will
	// not deliver to would read as subscribed. Only the core registration is ever marked.
	refused bool
	tail    bool
	// sentOn and sentReconnects name the connection session the subscription was last sent on: the
	// connection and its reconnect count (nats.Conn.Stats) at that send. Each bind records them, and
	// so does each reconnect in place (countConnectionEvent), where nats.go sends every subscription
	// again. ResendRefusedCore answers only a refusal on that session. Once nats.go has reconnected,
	// and until countConnectionEvent runs, the mark it would read is the previous session's, of a
	// subscription nats.go has already sent again to the new server.
	sentOn         *nats.Conn
	sentReconnects uint64
	// pendingMsgs and pendingBytes, when set, are the pending limits of a core subscription,
	// applied on every bind: the role lane's are far above any backlog its handler can build
	// (ConnectRoleLane), so nats.go queues what the server delivers rather than dropping it as a
	// slow consumer, and the connection's buffer is still bounded. Zero keeps nats.go's defaults.
	pendingMsgs, pendingBytes int
}

// Client is a NATS connection that publishes notifications and holds at most one JetStream
// subscription and one core subscription, which it keeps across a reconnect and binds again on a
// connection it dials to replace a closed one. Subscribe and SubscribeCore enforce that: a call on
// the subject (and queue group) the transport already holds replaces its subscription, and any
// other is refused with ErrSubscriptionHeld, so a caller that needs two durables takes one Client
// per durable.
//
// A Client writes its lines through log, which a zero-value Client answers with followsDefault.
type Client struct {
	Conn *nats.Conn
	// severable is Conn with its dialer, stored beside Conn under mu at each write of Conn
	// (noteSeverable: install, ensureConnWithContext). Sever and clientOwning read it without mu,
	// which a caller can hold while it waits for nats.go's lock (ResendRefusedCore, Close,
	// onReconnect).
	severable atomic.Pointer[severableConnection]
	// js is the legacy JetStream context on Conn, which the retiring operations and JS() use.
	js nats.JetStreamContext
	// jetStream is the jetstream handle on Conn, made and replaced with js (jetStreamOn), which
	// the surviving operations send through: the stored send (sendStored) and a publish window's
	// sends (window.sendJetStream).
	jetStream jetstream.JetStream
	urls      []string
	name      string
	// logger is where the client writes its lines: the WithLogger option, or followsDefault, which
	// writes where slog.Default() points at each line.
	logger                      *slog.Logger
	connectionSettings          nats.Option
	dialer                      *socks5Dialer
	publishAcknowledgementClock AcknowledgementClock
	reconnectErrClock           func() time.Time
	// windowClock governs publish-window deadlines, the first connection wait,
	// a request's pre-send state read, and probe and confirmed-publish flushes
	// (WithWindowClock). Nil uses real time.
	windowClock clock.Clock
	// reconnectWaitTick, when not nil, runs at each pass of ensureConnWithContext's wait for a
	// reconnect, before the pass blocks; a connection event it causes is read before the wait looks
	// at its context, as one that wakes the wait would be. It is nil outside tests: a test sets it
	// (WithReconnectWaitTick, export_test.go) to know a publish is inside that wait, or to act at
	// the moment the wait ends.
	reconnectWaitTick func()
	beforeStoredSend  func(resend bool)
	// afterInstall, when not nil, runs once an install has set the connected flag and let go of
	// mu (afterInstallForTest). It is nil outside tests: a test sets it to deliver a connection
	// event in that moment.
	afterInstall func(*nats.Conn)
	// beforeRequestSend, when not nil, runs on a request's goroutine (requestConfirmed,
	// RequestCore, RequestOnConnection, RequestOnConnectionWithoutWait). It runs after any
	// default-policy connection wait (ensureConnWithContext) and after the connection watch is
	// taken, before the send begins. RequestOnConnectionWithoutWait skips admission but retains
	// the watch. It is nil outside tests: a test sets it to drop the connection in that window
	// and check that, under the default policy, a refused send waits for the connection and goes
	// out once.
	beforeRequestSend func()
	// beforeRequestFlush, when not nil, runs on the goroutine that flushes a Request's publish,
	// right before that flush begins, while the wait for the request's answer runs beside it
	// (window.request). It is nil outside tests: a test sets it (WithBeforeRequestFlush,
	// export_test.go) to hold the flush until the connection it would flush is gone, the
	// interleaving a flush begun after the connection turned reconnecting has.
	beforeRequestFlush func()
	// consumerNames is how the client's session consumers are named (WithConsumerNames): the
	// empty mode is consumernames.ModeFixed.
	consumerNames consumernames.Mode
	// consumerAnswered records that consumerRequest received a reply from requestGated with no
	// error. It stays true for this client's lifetime (SessionConsumers.ConsumerCallAnswered).
	consumerAnswered atomic.Bool
	// beforeRequestWait, when not nil, runs on a Request's wait for its answer each time the wait
	// is about to sleep, with the channel whose close is the loss the wait answers: the end of the
	// life its window pinned (window.request). It is nil outside tests: a test sets it
	// (WithBeforeRequestWait, export_test.go) to end that life only once the wait sleeps on a loss
	// it has not yet seen. Its cost in production is one nil check on each turn of the wait.
	beforeRequestWait func(loss <-chan struct{})
	// replyWaitBegins, when set, runs as a request this client builds itself begins its wait for
	// the reply, its publish and flush confirmed (requestConfirmedOn, RequestCore). It is nil
	// outside tests: a row sets it to know each request waits for its reply before it holds a
	// reconnect's handshake, or to keep each request there until the handshake is held.
	replyWaitBegins atomic.Pointer[func()]
	// beforeCoreSendFlush and afterCoreSendFlush, when not nil, run on the goroutine of a send of the
	// core subscription (sendCore), right before the flush that waits for the server's answer and
	// right after it returns. They are nil outside tests: a test sets them
	// (WithBeforeCoreSendFlush, WithAfterCoreSendFlush, export_test.go) to lose or replace the
	// connection while the send is open, the interleavings in which the answer comes from another
	// session of the connection than the one the send began in.
	beforeCoreSendFlush func()
	afterCoreSendFlush  func()
	// signalledRecordRead, when not nil, runs after each read of the record of refused publishes
	// that a refusal's signal woke in a send waiting on it (refusedByRecord), with what that read
	// found: the refusal it took, or nil when the refusal was another send's. refusedByRecord holds
	// no lock of its own when it calls it, but a reconnect hook's watch (watchRefused) calls
	// refusedByRecord with rewatchMu held (rewatch), so a signalledRecordRead that waits for its
	// test stops that run of the reconnect hooks.
	// It is nil outside tests: a test sets it, through the option export_test.go defines for it, to
	// know a waiting send read the record after a refusal was recorded and what it took there, so
	// it can tell a send the refusal's signal answered from one answered only once its own wait ran
	// out, and a refusal the send left alone from one it has not read yet.
	signalledRecordRead func(found error)
	// requestExpiry, when not nil, gives each Request the channel its timeout fires on, in place of
	// a timer at the request's deadline, or nil to keep that timer, and a func the request calls
	// once it has settled a flush that returned before its timeout fired, or nil (window.request).
	// It is nil outside tests: a test sets it (WithRequestExpiry, export_test.go) to choose which
	// of the request's timeout and its flush it settles first, so the order of the two is the
	// test's and not the scheduler's.
	requestExpiry func(deadline time.Time) (expired <-chan time.Time, flushSettled func())
	// watchWentOn, when not nil, runs on the goroutine of a connection watch (connWatch.lost,
	// connWatch.bound) each time a connection event it woke on left its request unlost, once it
	// has taken the channel it waits on next. It is nil outside tests: a test sets it
	// (WithWatchWentOn, export_test.go) to land the reconnect that follows a disconnect there,
	// the moment a watch that took its next channel only after its read of the connection missed.
	watchWentOn func()
	// afterPublishTransport, when not nil, runs once PublishTakesJetStream has decided a publish's
	// transport, with the topic and the decision, on the caller's goroutine. It is nil outside
	// tests: a test of a program that connects through this package sets it
	// (WithAfterPublishTransport) to land a read of the deployed subjects between a caller's one
	// decision and the send it makes on that decision (PublishAckOn).
	afterPublishTransport func(topic string, jetStream bool)
	// publishAttempt is WithPublishAttempt's callback, nil when the client set none
	// (reportPublishAttempt).
	publishAttempt func(subject string)
	// closedHook, when not nil, runs at the start of onClosed, before the recovery a close starts.
	// It is nil outside tests: a test sets it (WithClosedHook, export_test.go) to hold the work a
	// close sets off, so a caller that returned before that work ran is caught reading too early.
	// closeSettleBound, when above zero, replaces failedStartCloseBound in closeSettled; it is zero
	// outside tests (WithCloseSettleBound, export_test.go), so a test that holds a close can hold it
	// longer than the production bound without the bound ending the wait first.
	closedHook       func()
	closeSettleBound time.Duration
	mu               sync.Mutex

	// eventWork counts the goroutines the client's connection events start, each recovery
	// (recover, from onClosed and onReconnect) and the goroutine that works through the queued
	// reconnects (workThroughReconnects, from queueReconnect), so the close of a failed start can
	// wait for them and for every line they log (closeSettled).
	eventWork sync.WaitGroup
	// lastClosed is the last connection whose close onClosed has handled, lastClosedWritten the
	// channel that connection's writer closes once it has written that close's lines, and
	// closeWatch the close closeSettled waits for, all under mu (closeHandled). lastClosed keeps
	// that one closed connection from the collector until the next close replaces it.
	lastClosed        *nats.Conn
	lastClosedWritten <-chan struct{}
	closeWatch        *closeWatch

	// deniedPublishes holds, under mu, the server's refusals of publishes per subject it refused a
	// publish to, as the connection reported them (recordPublishDenial), queued in arrival order
	// for the sends of that subject to take one each (deniedPublish). nats.go keeps one last error
	// per connection, so a publish window that sent several denied subjects at once could name
	// only the violation that landed last and left every other denied send to its acknowledgement
	// timeout; and nats-server reports one violation per refused message, so a record of one
	// violation per subject would leave every send but one of a subject a window sent twice to
	// that same timeout. It belongs to the connection in Conn: a reconnect clears it
	// (clearPublishDenials, from countConnectionEvent under c.mu), and install, which runs only
	// from the constructor before any connection is the client's, finds it empty. A connection
	// ensureConnWithContext dials after a close does not clear it, and need not: a send takes only
	// a violation of its own subject recorded at or after its own send time (deniedPublish), so a
	// violation the closed connection left can answer a send on the new one only when that send's
	// clock was read before the replacement, and then it is a refusal of the same subject under
	// the same credentials. A record retention has spent and anything past publishDenialDepth are
	// dropped when the next one is recorded, and a read takes the violation it answers with out.
	deniedPublishes map[string][]publishViolation
	// bucketGrantMu protects grant episodes and in-flight probes. It is never held while
	// holding mu or calling NATS.
	bucketGrantMu       sync.Mutex
	bucketRefusalLogged map[bucketRequestKey]struct{}
	// hasBucketRefusalLog is set while bucketRefusalLogged holds a refusal of a request that is not
	// scheduled (bucketRequestKey.scheduled): any but a bucket's STREAM.INFO or STREAM.UPDATE, such
	// as a key's read or write or a watch's consumer create. An answered key request (refusedAfter)
	// and an answered watch create (watchRefused) read it, and build subjects to clear only while
	// it is set. A scheduled request's answer clears its own mark without reading it
	// (refusedByRecord). It is written under bucketGrantMu and read without it.
	hasBucketRefusalLog        atomic.Bool
	bucketRefusedUntil         map[bucketRequestKey]time.Time
	bucketKeeperLogged         map[bucketRequestKey]struct{}
	bucketProbes               map[bucketRequestKey]chan struct{}
	keptBuckets                []string // immutable after construction
	copiedBucketNoGrantBackoff time.Duration
	// refusal is the channel closed when the next refusal of a publish is recorded, which every send
	// waiting on an answer selects on beside it (refusalSignal): recordPublishDenial closes it and
	// puts a new one in its place, so a refused send is answered as the refusal arrives rather than
	// at the end of its own wait. It is atomic, apart from c.mu, since a send takes it with one load.
	refusal atomic.Pointer[chan struct{}]
	// streamNamesRefusalLogged records that this client has logged the server's refusal of
	// $JS.API.STREAM.NAMES when classifying a write no stream took (streamAssigned), so one client
	// logs a missing grant at most once.
	streamNamesRefusalLogged atomic.Bool
	// installing is the connection install ensures the stream on before it becomes Conn, whose
	// refusals are recorded as Conn's are (recordPublishDenial); nil outside that ensure. c.mu
	// guards it.
	installing *nats.Conn

	// subscriptionsMu guards subscriptions and stopMode. It is held to read and write them, never
	// across a bind's request to the server, so a reconnect's restore, the health reads and Drain
	// never wait out a request the reconnect lost.
	subscriptionsMu sync.Mutex
	subscriptions   [subscriptionCount]recoverableSubscription
	stopMode        clientStopMode
	// A canceled tail can clear its registration before its UNSUB has been written.
	tailReleases sync.WaitGroup

	reconnectHooksMu sync.Mutex
	reconnectHooks   []func(context.Context, *nats.Conn) error
	// disconnectHooks run on each disconnect of the client's connection (AddDisconnectHook), under
	// reconnectHooksMu as the reconnect hooks are.
	disconnectHooks []func()
	// drainHooks run once in Drain, after the delivery subscriptions and before the connection's
	// own drain (AddDrainHook), under reconnectHooksMu as the reconnect hooks are.
	drainHooks []func(context.Context)
	// rewatchMu holds a run of the reconnect hooks (rewatch), so two never run at once.
	rewatchMu sync.Mutex
	// connEvents counts the connection events the reconnect hooks follow, under mu: each connection
	// the client installs after its first, and each reconnect of the current one in place.
	// hookedEvents is the count the last run that succeeded began at. The hooks are due while the
	// two differ.
	connEvents   uint64
	hookedEvents uint64
	// hooksDueSince is when the oldest connection event the hooks have not covered was counted,
	// under mu, and the zero time while the hooks are current: a second event that lands while they
	// are already due keeps the first one's time, since the stall HookStall reports is how long the
	// state behind the hooks, a KV cache among it, has been off its buckets, not how long the last
	// event has waited. lastHookErr is the error of the last run that failed, so the stall is
	// reported with the reason for it.
	hooksDueSince time.Time
	lastHookErr   error
	// drainedReconnects is how many times c.Conn had reconnected in place when Drain stopped the
	// client, set under mu in the step that stops it, so a reconnect callback can tell a reconnect
	// before the drain from one during it (closeStopped). Once the client is stopped c.Conn never
	// changes (ensureConnWithContext), so the count needs no connection beside it.
	drainedReconnects uint64
	// awaitingConnection is true, under mu, from the constructor of a client that connects in the
	// background (WithConnectInBackground) until nats.go has connected its connection for the
	// first time (onConnect), and false for every other client.
	awaitingConnection bool
	// connChanged, under mu, is closed at the client's next connection event and cleared: a
	// connection installed, and a disconnect, reconnect or close of a connection the client dialled.
	// ConnectionChanged makes the next one when a caller takes it.
	connChanged chan struct{}

	// reconnectWaits counts the waits ensureConnWithContext makes for a connection nats.go is
	// reconnecting, one per pass of its loop that waits; a test reads it to bound them.
	reconnectWaits atomic.Uint64

	// connectedConn is the connection the client serves with while it is connected, and nil while
	// it is not. It is outside mu, and outside nats.go's own connection lock, so Connected
	// answers without waiting on either: nats.go holds its connection's lock across every
	// reconnect dial and the connect init after it, which a route that drops the process's
	// packets leaves hanging for the connect timeout, and nats.Conn.Status waits for that lock.
	//
	// The connection's own events are its only source: nothing asks a connection whether it is
	// connected, since that read waits on the lock above. Every connect, reconnect, disconnect and
	// close callback records what it reports for its connection (noteConnection, the state callback
	// of options), installed or not, and moves this field only for the connection the client has
	// installed. An install (markConnected) sets the field from what its connection's events have
	// reported so far, or from how the dial returned when they have reported nothing yet. Both
	// writers take connFlagMu, so an event lands wholly before an install or wholly after it: one
	// before is in the record the install reads, and one after moves the field itself. A late
	// callback of a connection the client has replaced records only into the record, which the next
	// install prunes. Readers take no lock: Connected and ConnectedConn load this field alone.
	connectedConn atomic.Pointer[nats.Conn]
	// maxPayload is the last server limit the client observed, read with no lock: for diagnostics,
	// and as the prefilter of the early envelope check (TooLargeToPublish), which reads nothing
	// more for a message within it, or for any message while it is 0. It can lag a reconnect or
	// an INFO update, so it refuses nothing itself: a message past it is refused only on an
	// answered read of the connection's advertised limit (advertisedMaxPayload), as the size check
	// before each send refuses only on its own (checkEnvelopePayload). Reading the cached limit
	// must not wait for a write.
	maxPayload atomic.Int64
	// connFlagMu orders the writers of connectedConn and maxPayload. installedConn is the
	// connection the client last made c.Conn; connReports keeps each connection's last state and
	// its last observed limit. No holder of connFlagMu calls into nats.go or takes mu.
	connFlagMu    sync.Mutex
	installedConn *nats.Conn
	connReports   map[*nats.Conn]connectionReport

	// reconnectQueue holds the connections whose connection event has still to be worked through
	// (onReconnect), oldest first, and reconnectRunning whether a goroutine of the client's is
	// working through it; both are under reconnectQueueMu. The work of a connection event -
	// restoring the subscriptions and running the reconnect hooks, which make requests of the
	// server - must not run on nats.go's callback goroutine: that goroutine runs every callback
	// of the connection one at a time, so a disconnect that lands during the work would wait
	// behind it and the connected flag would read up throughout (queueReconnect).
	reconnectQueueMu sync.Mutex
	reconnectQueue   []*nats.Conn
	reconnectRunning bool

	// streamConfig is the stream an owning client ensures on its first connect and on every
	// connection event after it (ensureStreamOn); nil for a client that owns no stream.
	streamConfig *nats.StreamConfig
	// deployedSubjects holds the read of the deployed stream's subjects the client keeps
	// (DeployedStreamCaptures, keepSubjects): the subjects that read answered, and when it started
	// among the client's reads; nil until the client has kept one.
	deployedSubjects atomic.Pointer[subjectsRead]
	// subjectsReadSeq numbers the client's reads of the deployed stream's subjects in the order they
	// start, an ensure's (ensureStream) among them, so a read that ends after one that started
	// after it keeps nothing over it (keepSubjects).
	subjectsReadSeq atomic.Uint64
	// beforeSubjectsKept, when not nil, runs once a read of the deployed stream's subjects has its
	// answer and before keepSubjects keeps it. It is nil outside tests: a test sets it to hold a
	// read there while a read that started after it ends.
	beforeSubjectsKept func()
	// subjectsRefused is set once the server refused a read of the deployed stream's subjects under
	// the NATS user's permissions (readDeployedSubjectsAs): the client then reads them no more.
	subjectsRefused atomic.Bool
	// subjectsRereading is the read of the deployed subjects a judgement has in flight
	// (startRereadLocked: a fresh judgement's, subjectsReadSince, or a publish transport's,
	// rereadForTransport), closed when it ends, and nil while none is; subjectsRereadSeq is that
	// read's number among the client's reads (subjectsReadSeq), subjectsRereadStarted is when it
	// started, and subjectsRereadAt is when the last such read ended, zero before the first. All
	// four are under subjectsRereadMu.
	subjectsRereadMu      sync.Mutex
	subjectsRereading     chan struct{}
	subjectsRereadSeq     uint64
	subjectsRereadStarted time.Time
	subjectsRereadAt      time.Time
	// slowConsumers counts the slow-consumer errors the client's connections reported
	// (SlowConsumers).
	slowConsumers atomic.Uint64
	// marker is the fixed mode's gate on the selection bucket's cutover marker (GateOnMarker), nil
	// on a client that has none: every client of the fresh mode, and one a test or a host's
	// listener connects.
	marker atomic.Pointer[markerGate]
	// coreQueues, set by ConnectRoleLane, are the queue groups the core subscription may be sent in,
	// in the order ResendRefusedCore tries them: the shared group first, then the machine's, as the
	// lane's start does. It is nil on any other client, whose core subscription keeps the queue group
	// it registered.
	coreQueues []string
	// streamMessageReads is WithStreamMessageReads: every KV handle opened on the client's
	// connection reads with a stream message get rather than a direct get (wrapKeyValue).
	streamMessageReads bool
	// withoutStreamSubjects is WithoutStreamSubjects: the client reads none of the deployed
	// stream's subjects (subjectsRefused is set from its start), and refuses a stored publish of
	// an envelope they would judge (publishStoredAck). It is set before the client connects and
	// never changed.
	withoutStreamSubjects bool
	// keeperStepGuard is withKeeperStepGuard's hang guard of each keeper step, zero for the
	// client's start's hang guard (ownStartGuard, keeperStep). It is set before the keeper starts
	// and never changed.
	keeperStepGuard time.Duration
	// startGuard is WithStartHangGuard's start's hang guard, zero or less for startHangGuard, read
	// through ownStartGuard. It is set before the client connects and never changed.
	startGuard time.Duration
	// bucketReadTimeout is WithBucketReadTimeout's bound of a bucket read the bus bounds itself,
	// zero or less for RequestTimeout, read through ownBucketReadTimeout. It is set before the
	// client connects and never changed.
	bucketReadTimeout time.Duration
	// keepClock is the clock the keeper arms each period on (WithKeepClock; clock.Real by
	// default). It is set before the keeper starts and never changed.
	keepClock clock.Clock
	// pullClock is the clock each session consumer pull of this client marks the server heard on
	// and times its stall by (WithPullClock; nil is the real clock, SessionConsumers.pullClock). It
	// is set before the client connects and never changed.
	pullClock clock.Clock
	// clock is the clock the client's own timers run on (WithClock; clock.Real by default), read
	// through ownClock. It is set before the client connects and never changed.
	clock clock.Clock
	// dialClock is the clock the wait between a connect's tries runs on (WithDialClock; clock.Real
	// by default), read through ownDialClock. It is set before the client connects and never
	// changed.
	dialClock clock.Clock
	// requestWait is WithRequestWait's wait for the JetStream requests nats.go runs for the client
	// (jetStreamWait), the core flushes the client makes for its own subscriptions
	// (flushWithinRequestWait, in place of flushWait), each later read of the deployed stream's
	// subjects (followRead, in place of streamSubjectsRead), each judgement's subjects request after
	// its connection-lock wait and the publish join age (subjectsRereadWait, in place of
	// firstStreamSubjectsRead), its requestConfirmed whose ctx has no deadline (confirmedWait), the
	// stream read SessionConsumers shares (streamReadWait) and the create of each KV watcher on its
	// connection (watchWithin), zero for the bus's own waits. It is set before the client connects
	// and never changed.
	requestWait time.Duration
	// connectedVersion is withConnectedVersion's read of the connected server's version, which the
	// stream's ensure and the keeper's passes decide by, nil for natsversion.ConnectedVersion
	// (versionRead). It is set before the client connects and never changed.
	connectedVersion func(context.Context, *nats.Conn) (string, error)
	// finishedTakeovers holds each finished takeover record this client read, with the count of
	// messages its subject held then, so TakeoverRecords reads none of them again while that count
	// stands (takeover.go).
	finishedTakeovers finishedTakeovers

	// recovery state
	recovering int32
	stopCh     chan struct{}
	closeOnce  sync.Once

	// keeperDone is closed when the keeper of a ConnectOwningStream client ends (keep), nil on a
	// client that runs none, or none yet: one that connects in the background starts it on its first
	// reconcile (ensureStreamOnce). It is written and read under mu (startKeeper, awaitKeeper).
	keeperDone chan struct{}
	// keepPasses counts the keeper's passes that have ended, a pass that failed included (keep,
	// keepPass), for a test that must know a pass ran after a change it made: a pass that finds
	// nothing to restore logs nothing and sends no update, so the count is the one sign it ran. It
	// says nothing of whether the pass did what it set out to; a failed pass logs that.
	keepPasses atomic.Uint64
}

// Dial opens a tuned core NATS connection using envoy's standard options (5s connect timeout,
// infinite reconnect every second, retry-loop for the initial 10 attempts), as the NATS user
// environment names (credential), through the SOCKS5 proxy it names (socks5Proxy). A caller
// that needs core pub/sub on a connection of its own uses it: nats.go re-subscribes core
// subscriptions on reconnect by itself, so it needs none of Client's recovery, and it touches no
// stream. It refuses a NATS server that is not this machine's on the same terms as Connect,
// reading ENVOY_ALLOW_REMOTE_NATS from environment too, which answers as os.LookupEnv does
// (WithEnvironment), and a server URL nats.go would read other than as written (checkedNATSURLs).
//
// It takes the DialOptions: WithConnectInBackground, which returns the connection before it has
// connected (a core subscription made on it before then is sent once it connects),
// WithSilentCutDetection, WithPromptReconnect, WithWriteDeadline, WithInboxPrefix, WithLogger,
// WithReconnectErrClock, and, for a test, WithClock, WithDialClock, WithReconnectWait and WithRedialWait.
//
// For JetStream-backed publishing or a durable consumer, use Connect; to reconcile the stream
// this codebase owns, ConnectOwningStream.
func Dial(name string, urls []string, environment func(string) (string, bool), options ...DialOption) (*nats.Conn, error) {
	opts := parseConnectOptions(options)
	name = connectionName(name)
	dialled, err := checkedNATSURLs(urls)
	if err != nil {
		return nil, err
	}
	if !opts.remoteNATSAuthorized {
		if err := refuseRemoteNATS(urls, environment); err != nil {
			return nil, err
		}
	}
	credential, err := credential(environment)
	if err != nil {
		return nil, err
	}
	dialer, err := socks5Proxy(environment)
	if err != nil {
		return nil, err
	}
	settings := opts.connectionSettings(credential)
	lines := newCallbackLines(opts.logger, name)
	dial := func(first nats.Option) (*nats.Conn, error) {
		return connectWithContext(context.Background(), lines, name, dialled, allOf(settings, first), dialer, opts.dialClock, connectCallbacks{}, opts.reconnectErrClock)
	}
	if opts.background {
		return connectFirstInBackground(lines, name, dialled, opts.reconnectErrClock, dial, nil, nil)
	}
	return dial(nil)
}

// Connect opens a client that publishes and subscribes without creating or changing the shared
// ENVOY_NOTIFICATIONS stream. The callers include natstail, the MCP bridge, Dispatch's operator
// commands and its server's publisher and delivery intakes. Each intake binds its durable on
// the stream a shared listener owns and leaves the stream itself alone. The client reads the
// deployed stream's subjects at connect (at its first connection, with WithConnectInBackground),
// waiting at most firstStreamSubjectsRead for them, and again every streamSubjectsRefresh, so it
// publishes each topic on the transport the deployed stream calls for (UsesCoreTransport); a
// client made WithoutStreamSubjects reads none of them.
//
// A client can read whether the stream exists with Client.StreamExists without ensuring it.
//
// Every client, from Connect or ConnectOwningStream, connects as the NATS user the environment
// names: an nkey seed (NATS_NKEY_SEED_FILE or NATS_NKEY_SEED) or a service's platform token
// (NATS_SERVICE_TOKEN_FILE or NATS_SERVICE_GOOGLE_AUDIENCE; credential). An unusable one is an error
// before any dial, and so is a server URL nats.go would read other than as written
// (checkedNATSURLs); none set connects without a credential. It connects through the
// SOCKS5 proxy the environment names (ENVOY_NATS_SOCKS5_PROXY, socks5Proxy), or directly when it
// names none. Every connection the client dials later, to recover, is the same user's, through
// the same proxy.
//
// A shared listener uses ConnectOwningStream instead.
func Connect(urls []string, options ...ConnectOption) (*Client, error) {
	return newClient(urls, false, parseConnectOptions(options))
}

// ConnectOwningStream opens a client that also ensures ENVOY_NOTIFICATIONS: it reconciles the
// stream with this binary's subjects, retention and duplicate window and the deployment's replica
// count and byte limit (WithReplicas, WithStreamMaxBytes; ensureStreamWithConfig), or creates it
// when the server has none. It ensures the stream when it connects, and again after every
// reconnect and every connection it dials to replace a closed one, so a stream lost while the
// process runs is created again. A failed ensure at connect fails the connect, at the server's
// first refusal when its grant refuses a request of the ensure (with WithConnectInBackground there
// is none: the first connection's ensure is a reconnect hook); with WithCredentialWait the start
// waits out such a refusal, and one of the connect, for up to the wait's bound. A failed ensure
// later is retried by the client's recovery, as a failed reconnect hook is (AddReconnectHook).
//
// The client then keeps the stream until it stops: every 30 seconds its keeper puts back the
// copies, the byte limit, the stream's id, the age, the duplicate window and discard that a
// concurrent start or an operator took away, adds back each of this binary's subjects the stream
// lacks that overlaps none it carries, and removes no subject (keepStream). It also raises each
// bucket WithKeptBuckets names that has fewer copies than WithReplicas' count (keepBuckets).
//
// Only shared listeners call it in a deployment. Edge listeners and Dispatch do not own the stream.
// It also reads the deployed stream's subjects every streamSubjectsRefresh, as Connect's client does.
func ConnectOwningStream(urls []string, options ...ConnectOption) (*Client, error) {
	return newClient(urls, true, parseConnectOptions(options))
}

// newClient makes the client Connect and ConnectOwningStream return, from what every try of its
// start shares: the servers it may reach (refuseRemoteNATS, unless WithRemoteNATSAuthorization
// authorized them, as Dial does), and the credential and the proxy the
// environment names, each refused before any dial. A start in the foreground (credentialStart)
// with WithCredentialWait waits out a refusal of the credential (waitOutCredentialRefusals), each
// of its tries a client of its own whose start dials once (startClient) and whose check then runs
// (WithStartCheck, checkedStart), and logs each refusal at WARN with the wait that follows it. A
// try whose dial failed otherwise counts toward the ten tries in a row of a start without the
// wait, whatever the bound; a try whose install (an owning client's ensure of the stream among it)
// or start check failed otherwise ends the start at once (endsStart), as such a failure ends a
// start without the wait: no wait repairs a stream the server will not take, and the ensure's
// hang guard has already waited out its whole bound. Every other start in the foreground is one
// startClient that dials up to connectTries times, connectRetryWait after each dial that fails, and
// whose check then runs. A start in the foreground that got in reports it to WithCredentialWait's
// admitted before newClient returns.
func newClient(configured []string, ownsStream bool, opts connectOpts) (*Client, error) {
	urls, err := checkedNATSURLs(configured)
	if err != nil {
		return nil, err
	}
	if !opts.remoteNATSAuthorized {
		if err := refuseRemoteNATS(configured, opts.environment); err != nil {
			return nil, err
		}
	}
	credential, err := credential(opts.environment)
	if err != nil {
		return nil, err
	}
	dialer, err := socks5Proxy(opts.environment)
	if err != nil {
		return nil, err
	}
	settings := opts.connectionSettings(credential)
	if opts.background {
		client, _, err := startClient(urls, ownsStream, opts, settings, dialer, connectTries, connectRetryWait)
		return client, err
	}
	client, err := credentialStart(urls, ownsStream, opts, settings, dialer)
	if err == nil && opts.credentialAdmitted != nil {
		opts.credentialAdmitted()
	}
	return client, err
}

// credentialStart is newClient's start in the foreground: one checkedStart of up to connectTries
// dials without WithCredentialWait's bound, and the start that waits out refusals of the
// credential with it.
func credentialStart(urls []string, ownsStream bool, opts connectOpts, settings nats.Option, dialer *socks5Dialer) (*Client, error) {
	if opts.credentialWait <= 0 {
		client, _, err := checkedStart(urls, ownsStream, opts, settings, dialer, connectTries, connectRetryWait)
		return client, err
	}
	refused := func(err error, next time.Duration) {
		if next > 0 {
			// The servers by their count, as every bus line names them (options' failed-reconnect
			// line): a host can be a piece of a credential (refuseRemoteNATS). The error prints as
			// it is, since only a refusal of the credential reaches here (credentialRefusal): a
			// dial's prints as its class (connectTrying, natsconn.ConnectionError), and a start
			// check's (WithStartCheck) is the server's refusal under the check's own words
			// (cmd/listener's edgeStreamPresent). It goes through the connect's logger
			// (WithLogger), which without one writes where slog.Default() points (followsDefault).
			opts.logger.Warn("envoy nats credential refused at start; trying again",
				slog.String("name", opts.name),
				slog.Int("servers", len(urls)),
				slog.String("error", err.Error()),
				slog.Duration("wait", next))
		}
		if opts.credentialRefused != nil {
			opts.credentialRefused(err)
		}
	}
	return waitOutCredentialRefusals(opts.credentialWait, refused, opts.startClock, func() (*Client, error) {
		client, failedAt, err := checkedStart(urls, ownsStream, opts, settings, dialer, 1, 0)
		if err != nil && failedAt != stepDial && !credentialRefusal(err) {
			return nil, endsStart{err}
		}
		return client, err
	})
}

// startStep is the step of a start's try that failed (startClient, checkedStart): its dial, its
// install of the connection, which ensures an owning client's stream, or its start check.
type startStep uint8

const (
	stepDial startStep = iota
	stepInstall
	stepCheck
)

// checkedStart is startClient in the foreground followed by the start check (WithStartCheck), when
// the start made a client and the options name a check. It answers the client, or the error of the
// start or of the check and the step that failed; a client whose check failed is closed first, and
// checkedStart returns once its close's callbacks and recovery have run, or, when one hangs, once
// closeSettled's bound has passed and it has logged a WARN (closeFailedStart).
func checkedStart(urls []string, ownsStream bool, opts connectOpts, settings nats.Option, dialer *socks5Dialer, tries int, wait time.Duration) (*Client, startStep, error) {
	client, failedAt, err := startClient(urls, ownsStream, opts, settings, dialer, tries, wait)
	if err != nil || opts.startCheck == nil {
		return client, failedAt, err
	}
	if err := opts.startCheck(client); err != nil {
		client.closeFailedStart()
		return nil, stepCheck, err
	}
	return client, stepCheck, nil
}

// startClient is one start of the client newClient returns, over the connection settings and the
// proxy newClient read, answering the step that failed beside its error. An owning client ensures
// the stream (ensureStreamWithConfig) and then starts its keeper (startKeeper): once install has
// returned, or, connecting in the background (WithConnectInBackground), in the first connection's
// reconnect hook once its ensure has succeeded (startKeeperOnce), so its keeper runs no pass
// before that ensure. A start in the foreground dials up to tries times, waiting wait on the
// client's dial clock (WithDialClock) after each dial that fails (connectTrying), and one that
// fails stops the client it made before it closes the connection, so nothing of a failed try runs
// on: the next try of a start that waits out refusals makes a client afresh.
func startClient(urls []string, ownsStream bool, opts connectOpts, settings nats.Option, dialer *socks5Dialer, tries int, wait time.Duration) (*Client, startStep, error) {
	c := &Client{
		urls:                        urls,
		name:                        connectionName(opts.name),
		connectionSettings:          settings,
		dialer:                      dialer,
		publishAcknowledgementClock: opts.publishAcknowledgementClock,
		reconnectErrClock:           opts.reconnectErrClock,
		windowClock:                 opts.windowClock,
		reconnectWaitTick:           opts.reconnectWaitTick,
		beforeStoredSend:            opts.beforeStoredSend,
		beforeRequestSend:           opts.beforeRequestSend,
		beforeRequestFlush:          opts.beforeRequestFlush,
		consumerNames:               opts.consumerNames,
		beforeRequestWait:           opts.beforeRequestWait,
		beforeCoreSendFlush:         opts.beforeCoreSendFlush,
		afterCoreSendFlush:          opts.afterCoreSendFlush,
		signalledRecordRead:         opts.signalledRecordRead,
		watchWentOn:                 opts.watchWentOn,
		afterPublishTransport:       opts.afterPublishTransport,
		publishAttempt:              opts.publishAttempt,
		streamMessageReads:          opts.streamMessageReads,
		keeperStepGuard:             opts.keeperStepGuard,
		startGuard:                  opts.startGuard,
		bucketReadTimeout:           opts.bucketReadTimeout,
		keepClock:                   opts.keepClock,
		keptBuckets:                 slices.Clone(opts.keptBuckets),
		copiedBucketNoGrantBackoff:  opts.copiedBucketNoGrantBackoff,
		pullClock:                   opts.pullClock,
		clock:                       opts.clock,
		dialClock:                   opts.dialClock,
		requestWait:                 opts.requestWait,
		connectedVersion:            opts.connectedVersion,
		requestExpiry:               opts.requestExpiry,
		closedHook:                  opts.closedHook,
		closeSettleBound:            opts.closeSettleBound,
		stopCh:                      make(chan struct{}),
		logger:                      opts.logger,
	}
	stream := opts.streamConfig()
	if ownsStream {
		c.streamConfig = &stream
	} else if opts.withoutStreamSubjects {
		// The client holds no deployed subjects and reads none: subjectsRefused stops every later
		// read, a judgement's (subjectsReadSince, rereadForTransport) and the periodic one
		// (followDeployedSubjects), and the first read is not made below.
		c.withoutStreamSubjects = true
		c.subjectsRefused.Store(true)
	}
	lines := newCallbackLines(c.log(), c.name)
	dial := func(first nats.Option) (*nats.Conn, error) {
		return connectTrying(context.Background(), tries, wait, c.ownDialClock(), lines, c.name, urls, allOf(c.connectionSettings, first), dialer, c.callbacks(), c.reconnectErrClock)
	}
	if opts.background {
		c.awaitingConnection = true
		// The first connection is a connection event, so the hooks this registers before the
		// caller can add one of its own do what the constructor of a client that waits does at
		// connect: an owning client ensures the stream, and every other reads the deployed
		// subjects. The keeper starts once the first ensure has succeeded (startKeeperOnce), not
		// here: a pass before it could write back a subject the ensure replaced.
		if ownsStream {
			c.AddReconnectHook(c.startKeeperOnce(c.keptBuckets, opts.keepInterval))
		} else if !c.withoutStreamSubjects {
			c.AddReconnectHook(c.readDeployedSubjectsUntilRead)
		}
		// onConnect counts the first connection only once it is c.Conn, which install makes it. An
		// install that fails returns no client, so it stops the client before
		// connectFirstInBackground closes the connection, as the foreground path does below. At
		// nats.go v1.55.0 it cannot fail: JetStream with these options returns no error, and
		// there is no stream to ensure here. The stop guards a nats.go whose JetStream can. The
		// dial returned a connection nats.go has yet to connect, so it reads disconnected until its
		// first connect reports itself (markConnected).
		install := func(nc *nats.Conn) error {
			if err := c.install(nc, false, false); err != nil {
				c.stop()
				return err
			}
			return nil
		}
		if _, err := connectFirstInBackground(lines, c.name, urls, c.reconnectErrClock, dial, c.onConnect, install); err != nil {
			return nil, stepInstall, err
		}
		if !c.withoutStreamSubjects {
			go c.followDeployedSubjects(opts.streamSubjectsRefresh)
		}
		return c, stepInstall, nil
	}
	nc, err := dial(nil)
	if err != nil {
		return nil, stepDial, err
	}
	if err := c.install(nc, ownsStream, true); err != nil {
		// The constructor returns no client, so no caller can Close it: the client is stopped
		// before nc closes, so the recovery nc's close begins (onClosed) finds it stopped and dials
		// nothing. Running, that recovery would dial and install a connection held by no one, which
		// with MaxReconnect -1 reconnects for the rest of the process once its server is gone. The
		// constructor returns once that recovery, and nats.go's callbacks for the close, have run
		// (closeSettled), so none of their lines follows what its caller writes next, unless one of
		// them hangs past closeSettled's bound (connectTimeout), when it logs a WARN and returns, and
		// a line of that close can then follow.
		c.stop()
		c.closeSettled(nc, nc.Close)
		return nil, stepInstall, err
	}
	readable := !c.withoutStreamSubjects
	if ownsStream {
		// Registered before the caller can add a hook of its own, so after a connection event the
		// stream is ensured before the hooks that rewatch state kept on it.
		c.AddReconnectHook(c.ensureStreamOn)
		c.startKeeper(stream, c.keptBuckets, opts.keepInterval)
	} else if readable {
		readable = c.readDeployedSubjects(context.Background(), nc, firstStreamSubjectsRead)
	}
	if readable {
		go c.followDeployedSubjects(opts.streamSubjectsRefresh)
	}
	return c, stepInstall, nil
}

// jetStreamOn makes the client's two handles on nc: the legacy context and the jetstream handle,
// with the same request wait, the client's (jetStreamWait, WithRequestWait), RequestTimeout when it
// set none, the same asynchronous-publish wait, and the inbox prefix both read off nc. The
// asynchronous-publish wait is nats.go's acknowledgement timeout in production. With a custom
// clock the bus ends the wait instead, so nats.go's wall timer must not race it. nats.go keeps
// unanswered futures until a reply or disconnect and limits the number of pending publishes.
func (c *Client) jetStreamOn(nc *nats.Conn) (nats.JetStreamContext, jetstream.JetStream, error) {
	timeout := publishAcknowledgementTimeout
	if c.customAcknowledgementClock() {
		timeout = 0 // nats.go disables its async timeout at zero.
	}
	js, err := JetStreamOn(nc, nats.MaxWait(c.jetStreamWait()), nats.PublishAsyncTimeout(timeout))
	if err != nil {
		return nil, nil, err
	}
	handle, err := jetstream.New(nc, jetstream.WithDefaultTimeout(c.jetStreamWait()), jetstream.WithPublishAsyncTimeout(timeout))
	if err != nil {
		return nil, nil, err
	}
	return js, keptWire{JetStream: handle}, nil
}

// keptWire is a jetstream handle whose calls send the bytes the legacy context sent for the same
// call. nats.go's jetstream package writes one request the bus makes otherwise: its stream lookup
// by subject sends {"offset":0,"subject":…} where the legacy context sent {"subject":…}, so that
// lookup is sent here as the legacy context sent it. Every other call the bus makes through the
// handle sends what the legacy context sent: a publish's headers, body and reply subject, and the
// stream read's empty body.
type keptWire struct {
	jetstream.JetStream
}

// StreamNameBySubject is the legacy context's lookup (nats.go@v1.55.0 jsm.go:1788-1819): one
// $JS.API.STREAM.NAMES request carrying {"subject":subject} on the handle's request inbox, made
// under ctx, or under the handle's request wait when ctx reports no deadline. It answers the
// stream the server lists, the server's refusal, and jetstream.ErrStreamNotFound when the server
// lists no stream or more than one.
func (j keptWire) StreamNameBySubject(ctx context.Context, subject string) (string, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, j.Options().DefaultTimeout)
		defer cancel()
	}
	request, err := json.Marshal(struct {
		Subject string `json:"subject,omitempty"`
	}{subject})
	if err != nil {
		return "", err
	}
	reply, err := j.Conn().RequestWithContext(ctx, jsAPI("STREAM.NAMES"), request)
	if err != nil {
		return "", err
	}
	var listed struct {
		Streams []string            `json:"streams"`
		Error   *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &listed); err != nil {
		return "", err
	}
	if listed.Error != nil {
		return "", listed.Error
	}
	if len(listed.Streams) != 1 {
		return "", jetstream.ErrStreamNotFound
	}
	return listed.Streams[0], nil
}

func (c *Client) customAcknowledgementClock() bool {
	_, wall := c.publishAcknowledgementClock.(wallClock)
	return c.publishAcknowledgementClock != nil && !wall
}

// install makes nc the client's connection, with the JetStream handles taken from it, once it has
// ensured the client's stream on nc (ensureStream) when ensure is true. The ensure is told
// whether nc's server caps a stream that sets no consumer cap at a default of its own, read from
// the version nc reports (ensureStreamReported), which waits out a reconnect, until the client
// stops or natsversion.VersionWait passes, rather than decide on the empty version one answers:
// install with ensure runs in the constructor's foreground start alone, never on nats.go's
// callback goroutine (the background start installs with no ensure). Installing it is a
// connection event (ConnectionChanged). dialedUp is whether the dial returned nc connected, which
// the connected flag takes until nc's own events say otherwise (markConnected). It is also where
// the client enters the registry of live clients (registerClient), the constructor's own step:
// install runs only from the constructor and only a client it returns gets this far, so a caller
// holding a connection can find the client that owns it (clientOwning) for as long as that client
// is a caller's to use.
func (c *Client) install(nc *nats.Conn, ensure, dialedUp bool) error {
	var maxPayload int64
	if dialedUp {
		// A background dial can return as its first handshake holds nats.go's lock. Its
		// connected callback reads the limit instead, whether it runs before or after install.
		maxPayload = nc.MaxPayload()
	}
	js, handle, err := c.jetStreamOn(nc)
	if err != nil {
		return err
	}
	if ensure {
		// The server's refusals on nc are recorded while the stream is ensured on it, before nc is
		// c.Conn (recordPublishDenial), so a request of the ensure the grant refuses ends at once.
		c.mu.Lock()
		c.installing = nc
		c.mu.Unlock()
		ctx, cancel := c.untilStopped()
		err := c.ensureStreamReported(ctx, ctx, nc, js, atStart)
		cancel()
		c.mu.Lock()
		c.installing = nil
		c.mu.Unlock()
		if err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.Conn, c.js, c.jetStream = nc, c.readsOwnRefusals(nc, js), handle
	c.markConnected(nc, dialedUp, maxPayload)
	c.noteSeverable(nc)
	c.connectionChangedLocked()
	// install runs only from the constructor, before any connection is c.Conn, so the record holds
	// at most what the stream's ensure on nc left unread (recordPublishDenial records for the
	// connection being installed too), and nothing of it is owed to a send: it is cleared.
	c.clearPublishDenials()
	c.mu.Unlock()
	registerClient(c)
	c.afterInstallForTest(nc)
	return nil
}
