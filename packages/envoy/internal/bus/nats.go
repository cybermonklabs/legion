package bus

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsversion"
)

// ConnectOption is an option of Connect and ConnectOwningStream. They refuse WithRefusedSubscriptions
// and a credential with a keeper, which only Dial takes.
type ConnectOption interface{ apply(*connectOpts) }

// DialOption is a ConnectOption that Dial honours too. Dial's name and environment are its parameters, so
// WithName and WithEnvironment are not DialOptions, and neither are the options of a client's JetStream
// (WithReplicas, WithPublishAcknowledgementClock).
type DialOption func(*connectOpts)

func (o DialOption) apply(opts *connectOpts) { o(opts) }

type clientOption func(*connectOpts)

func (o clientOption) apply(opts *connectOpts) { o(opts) }

type connectOpts struct {
	testHooks

	name                        string
	replicas                    int
	streamMaxBytes              int64
	streamMessageTTL            bool
	interestRetention           bool
	keptSearchesInTurn          bool
	keepInterval                time.Duration
	keepClock                   clock.Clock
	pullClock                   clock.Clock
	pullExpires                 time.Duration
	subjectsRereadClock         clock.Clock
	streamReadOverlapClock      clock.Clock
	keptBuckets                 []string
	copiedBucketNoGrantBackoff  time.Duration
	publishAcknowledgementClock AcknowledgementClock
	reconnectErrClock           func() time.Time
	requestAcknowledgementWait  func(timeout time.Duration, deadline time.Time) (context.Context, context.CancelFunc)
	windowClock                 clock.Clock
	flushClock                  clock.Clock
	environment                 func(string) (string, bool)
	messageIDKey                *MessageIDKey
	streamSubjectsRefresh       time.Duration
	background                  bool
	firstRound                  firstRound
	silentCutDetection          bool
	silentCutPingInterval       time.Duration
	promptReconnect             bool
	consumerNames               consumernames.Mode
	sourceCheck                 bool
	redialWait                  func(pass int, wait time.Duration) time.Duration
	refusedSubscriptions        bool
	connectionChanged           func(up bool, err error)
	writeDeadline               time.Duration
	inboxPrefix                 string
	permissionErrOnSubscribe    bool
	observer                    *connectionObserver
	remoteNATSAuthorized        bool
	streamMessageReads          bool
	maxPayloadCap               int64
	publishRefusalsUnlogged     bool
	lossAtOnce                  bool
	logger                      *slog.Logger
	keeperStepGuard             time.Duration
	startGuard                  time.Duration
	bucketReadTimeout           time.Duration
	jetStreamDefaultTimeout     time.Duration
	credentialWait              time.Duration
	credentialRefused           func(error)
	credentialAdmitted          func()
	startClock                  startClock
	startCheck                  func(*Client) error
	closeSettleBound            time.Duration
	credential                  nats.Option
	notConnected                func(error)
	clock                       clock.Clock
	dialClock                   clock.Clock
	reconnectWait               time.Duration
	requestWait                 time.Duration
	connectedVersion            func(context.Context, *nats.Conn) (string, error)
	batchGateVersion            func(context.Context, *nats.Conn) string
	unreadable                  unreadableSeries
}

func (o connectOpts) connectionSettings(credential nats.Option) nats.Option {
	settings := []nats.Option{credential}
	if o.silentCutDetection {
		settings = append(settings, detectSilentCuts(o.silentCutPingInterval))
	}
	if o.promptReconnect {
		settings = append(settings, natsconn.PromptReconnect(o.redialWait))
	}
	if o.refusedSubscriptions {
		settings = append(settings, refusedSubscriptions())
	}
	if o.connectionChanged != nil {
		settings = append(settings, connectionChanges(o.connectionChanged))
	}
	if o.writeDeadline > 0 {
		settings = append(settings, nats.FlusherTimeout(o.writeDeadline))
	}
	if o.inboxPrefix != "" {
		settings = append(settings, nats.CustomInboxPrefix(o.inboxPrefix))
	}
	if o.permissionErrOnSubscribe {
		settings = append(settings, nats.PermissionErrOnSubscribe(true))
	}
	if o.reconnectWait != 0 {
		settings = append(settings, nats.ReconnectWait(o.reconnectWait))
	}
	if len(settings) == 1 {
		return credential
	}
	return allOf(settings...)
}

func parseConnectOptions[O ConnectOption](options []O) connectOpts {
	opts := connectOpts{name: "envoy", replicas: 1, keepInterval: defaultKeepInterval, keepClock: clock.Real(), publishAcknowledgementClock: wallClock{}, requestAcknowledgementWait: untilDeadline, windowClock: clock.Real(), environment: os.LookupEnv, streamSubjectsRefresh: streamSubjectsRefresh, startClock: clock.Real(), connectedVersion: natsversion.ConnectedVersion, batchGateVersion: reportedVersion}
	for _, o := range options {
		o.apply(&opts)
	}
	opts.logger = cmp.Or(opts.logger, followsDefault)
	opts.clock = cmp.Or(opts.clock, clock.Real())
	opts.dialClock = cmp.Or(opts.dialClock, clock.Real())
	return opts
}

var connectionBuild = buildversion.ConnectionBuild

const PrivacyRequiredSuffix = " privacy-required"

func connectionName(name string) string {
	build := connectionBuild()
	if build == "" {
		return name
	}
	if client, required := strings.CutSuffix(name, PrivacyRequiredSuffix); required {
		return client + " " + build + PrivacyRequiredSuffix
	}
	return name + " " + build
}

func (o connectOpts) streamConfig() nats.StreamConfig {
	cfg := *streamCfg
	cfg.Replicas = o.replicas
	cfg.MaxBytes = o.streamMaxBytes
	cfg.AllowMsgTTL = o.streamMessageTTL
	return cfg
}

func WithInterestRetention(enabled bool) ConnectOption {
	return clientOption(func(o *connectOpts) { o.interestRetention = enabled })
}

func WithStreamMessageTTL(enabled bool) ConnectOption {
	return clientOption(func(o *connectOpts) { o.streamMessageTTL = enabled })
}

type AcknowledgementClock interface {
	WithTimeout(context.Context, time.Duration) (context.Context, context.CancelFunc)
}

type wallClock struct{}

func (wallClock) WithTimeout(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, timeout)
}

func untilDeadline(_ time.Duration, deadline time.Time) (context.Context, context.CancelFunc) {
	return context.WithDeadline(context.Background(), deadline)
}

func WithPublishAcknowledgementClock(clock AcknowledgementClock) ConnectOption {
	return clientOption(func(o *connectOpts) {
		o.publishAcknowledgementClock = clock
		o.requestAcknowledgementWait = func(timeout time.Duration, _ time.Time) (context.Context, context.CancelFunc) {
			return clock.WithTimeout(context.Background(), timeout)
		}
	})
}

func WithReconnectErrClock(now func() time.Time) DialOption {
	return func(o *connectOpts) { o.reconnectErrClock = now }
}

func WithWindowClock(c clock.Clock) ConnectOption {
	return clientOption(func(o *connectOpts) { o.windowClock, o.flushClock = c, c })
}

func WithReplicas(n int) ConnectOption {
	return clientOption(func(o *connectOpts) { o.replicas = n })
}

func WithStreamSubjectsRefresh(every time.Duration) ConnectOption {
	return clientOption(func(o *connectOpts) { o.streamSubjectsRefresh = every })
}

func WithStreamMaxBytes(n int64) ConnectOption {
	return clientOption(func(o *connectOpts) { o.streamMaxBytes = n })
}

func WithKeptBuckets(buckets ...string) ConnectOption {
	return clientOption(func(o *connectOpts) { o.keptBuckets = buckets })
}

// WithKeptSearchesInTurn makes the client send one NextKeptOfAnyRole at a time, which is how
// NextKeptMessage and a walk of the kept messages read: nats-server holds every publish back while it
// searches. NextStoredMessage takes no turn. A caller waits for its turn as long as its context lasts,
// so it does not fit reads that share a short deadline.
func WithKeptSearchesInTurn() ConnectOption {
	return clientOption(func(o *connectOpts) { o.keptSearchesInTurn = true })
}

func WithEnvironment(lookup func(string) (string, bool)) ConnectOption {
	return clientOption(func(o *connectOpts) { o.environment = lookup })
}

func WithName(name string) ConnectOption {
	return clientOption(func(o *connectOpts) { o.name = name })
}

// WithConsumerNames selects how session consumers are named, including session-consumer reads on a service connection.
func WithConsumerNames(mode consumernames.Mode) ConnectOption {
	return clientOption(func(o *connectOpts) { o.consumerNames = mode })
}

// WithSourceCheck keeps publisher-origin headers when the listener's source rule is enabled.
func WithSourceCheck(enabled bool) ConnectOption {
	return clientOption(func(o *connectOpts) { o.sourceCheck = enabled })
}

func WithLogger(logger *slog.Logger) DialOption {
	return func(o *connectOpts) { o.logger = logger }
}

func WithConnectInBackground() DialOption {
	return func(o *connectOpts) { o.background, o.promptReconnect = true, true }
}

func WithSilentCutDetection() DialOption {
	return func(o *connectOpts) { o.silentCutDetection = true }
}

func WithSilentCutPingInterval(interval time.Duration) DialOption {
	return func(o *connectOpts) { o.silentCutPingInterval = interval }
}

func WithPromptReconnect() DialOption {
	return func(o *connectOpts) { o.promptReconnect = true }
}

func WithRedialWait(take func(pass int, wait time.Duration) time.Duration) DialOption {
	return func(o *connectOpts) { o.redialWait = take }
}

// WithRefusedSubscriptions makes a subscription that the hub refuses return the refusal from its own
// NextMsg, which holds it once a round trip has ended. nats.go gives it to every kind of subscription
// but one with a callback. No line is logged for it: the caller asked, so only the caller knows whether a
// refusal is a fault. Where a reload of the hub's file takes away a subscription that the hub had
// accepted, the client connects again, since the new file can accept one that the hub refused before.
// Connect refuses the option, since a Client has to hear each refusal of its own subscriptions.
func WithRefusedSubscriptions() DialOption {
	return func(o *connectOpts) { o.refusedSubscriptions = true }
}

// WithConnectionChanges calls changed each time that the connection is up, and with the error of each
// try that failed and of each connection that ended. nats.go's first round reports the error of its last
// address alone, once it has tried them all. So a Dial under WithConnectInBackground gives nats.go its
// first address as the last one and dials at most that one in that round, as PrepareDial says: changed
// hears each address's own error, in the order of the list. Under After of a StartTries the order begins at
// the server that first is on. It then also leaves out each address that a server advertises.
func WithConnectionChanges(changed func(up bool, err error)) DialOption {
	return func(o *connectOpts) { o.connectionChanged = changed }
}

func WithWriteDeadline(d time.Duration) DialOption {
	return func(o *connectOpts) { o.writeDeadline = d }
}

func WithInboxPrefix(prefix string) DialOption {
	return func(o *connectOpts) { o.inboxPrefix = prefix }
}

func WithRemoteNATSAuthorization(authorized bool) DialOption {
	return func(o *connectOpts) { o.remoteNATSAuthorized = authorized }
}

func WithStreamMessageReads() ConnectOption {
	return clientOption(func(o *connectOpts) { o.streamMessageReads = true })
}

func WithPublishRefusalsUnlogged() DialOption {
	return func(o *connectOpts) { o.publishRefusalsUnlogged = true }
}

func withLossAtOnce() ConnectOption {
	return clientOption(func(o *connectOpts) { o.lossAtOnce = true })
}

func WithCredentialWait(bound time.Duration, refused func(error), admitted func()) ConnectOption {
	return clientOption(func(o *connectOpts) {
		o.credentialWait, o.credentialRefused, o.credentialAdmitted = bound, refused, admitted
	})
}

func WithStartClock(c clock.Clock) ConnectOption {
	return clientOption(func(o *connectOpts) { o.startClock = c })
}

func WithClock(c clock.Clock) DialOption {
	return func(o *connectOpts) { o.clock = c }
}

func WithDialClock(c clock.Clock) DialOption {
	return func(o *connectOpts) { o.dialClock = c }
}

func WithReconnectWait(d time.Duration) DialOption {
	return func(o *connectOpts) { o.reconnectWait = d }
}

func WithRequestWait(d time.Duration) ConnectOption {
	return clientOption(func(o *connectOpts) { o.requestWait = d })
}

func WithStartCheck(check func(*Client) error) ConnectOption {
	return clientOption(func(o *connectOpts) { o.startCheck = check })
}

type subscriptionTransport uint8

const (
	jetStreamSubscription subscriptionTransport = iota
	coreSubscription
)

type clientStopMode uint8

const (
	clientRunning clientStopMode = iota
	clientDraining
	clientDrainCollected
	clientClosed
)

type recoverableSubscription struct {
	transport                 subscriptionTransport
	subject                   string
	queue                     string
	handler                   nats.MsgHandler
	consumer                  PushConsumer
	own                       *natsconn.OwnDeliveries
	active                    *nats.Subscription
	subscribed                *nats.Subscription
	binding                   chan struct{}
	refused                   bool
	sentOn                    *nats.Conn
	queues                    []string
	sentReconnects            uint64
	pendingMsgs, pendingBytes int
}

type Client struct {
	clientTestHooks

	Conn                        *nats.Conn
	severable                   atomic.Pointer[severableConnection]
	js                          servedJetStream
	urls                        []string
	name                        string
	logger                      *slog.Logger
	messageIDKey                *MessageIDKey
	connectionSettings          nats.Option
	dialer                      *socks5Dialer
	dialsAs                     func(ctx context.Context, own nats.Option) (*nats.Conn, error)
	connectedURL                func() string
	logins                      *loginRecord
	publishAcknowledgementClock AcknowledgementClock
	reconnectErrClock           func() time.Time
	requestAcknowledgementWait  func(timeout time.Duration, deadline time.Time) (context.Context, context.CancelFunc)
	windowClock                 clock.Clock
	flushClock                  clock.Clock
	ciDeliveries                sync.Map
	consumerNames               consumernames.Mode
	sourceCheck                 bool
	lastStreamID                atomic.Pointer[string]
	consumerAnswered            atomic.Bool
	sessionReaderHandle         *SessionConsumers
	sessionReaderOnce           sync.Once
	sessionConsumers            atomic.Pointer[SessionConsumers]
	deleteFinished              atomic.Pointer[func(sessionID string, owed uint64)]
	closeSettleBound            time.Duration
	keptSearch                  chan struct{}
	mu                          sync.Mutex

	eventWork         sync.WaitGroup
	lastClosed        *nats.Conn
	lastClosedWritten <-chan struct{}
	closeWatch        *closeWatch

	heard                      heardErrors
	notificationInboxes        map[notificationInboxKey]context.CancelCauseFunc
	bucketGrantMu              sync.Mutex
	bucketRefusalLogged        map[bucketRequestKey]struct{}
	hasBucketRefusalLog        atomic.Bool
	bucketRefusedUntil         map[bucketRequestKey]time.Time
	bucketKeeperLogged         map[bucketRequestKey]struct{}
	bucketProbes               map[bucketRequestKey]chan struct{}
	copiedBucketNoGrantBackoff time.Duration
	streamNamesRefusalLogged   atomic.Bool
	installing                 *nats.Conn

	subscriptionsMu    sync.Mutex
	streamSubscription recoverableSubscription
	coreSubscriptions  map[string]*recoverableSubscription
	stopMode           clientStopMode
	coreAnswers        map[*nats.Conn]error
	coreAnswerChanged  chan struct{}
	coreRefusalHooks   map[string][]func()

	reconnectHooksMu   sync.Mutex
	reconnectHooks     []*reconnectHook
	disconnectHooks    []func()
	drainHooks         []func(context.Context)
	rewatchMu          sync.Mutex
	connEvents         uint64
	hookedEvents       uint64
	hooksDueSince      time.Time
	lastHookErr        error
	hookRunEnded       chan struct{}
	drainedReconnects  uint64
	awaitingConnection bool
	connChanged        chan struct{}

	reconnectWaits atomic.Uint64

	connectedConn atomic.Pointer[nats.Conn]
	maxPayload    atomic.Int64
	connFlagMu    sync.Mutex
	installedConn *nats.Conn
	connReports   map[*nats.Conn]connectionReport
	observer      *connectionObserver

	reconnectQueueMu sync.Mutex
	reconnectQueue   []*nats.Conn
	reconnectRunning bool

	streamConfig            *nats.StreamConfig
	retention               retentionHold
	operatorMade            bool
	deployedSubjects        atomic.Pointer[subjectsRead]
	subjectsReadSeq         atomic.Uint64
	subjectsRefused         atomic.Bool
	subjectsRereadMu        sync.Mutex
	subjectsRereading       chan struct{}
	subjectsRereadSeq       uint64
	subjectsRereadStarted   time.Time
	subjectsRereadAt        time.Time
	subjectsRereadClock     clock.Clock
	streamReadOverlapClock  clock.Clock
	slowConsumers           atomic.Uint64
	marker                  atomic.Pointer[markerGate]
	queueSubscriptions      []*QueueSubscriptions
	streamMessageReads      bool
	maxPayloadCap           int64
	inboxPrefix             string
	lossAtOnce              bool
	keeperStepGuard         time.Duration
	startGuard              time.Duration
	bucketReadTimeout       time.Duration
	jetStreamDefaultTimeout time.Duration
	keepClock               clock.Clock
	pullClock               clock.Clock
	pullExpires             time.Duration
	clock                   clock.Clock
	dialClock               clock.Clock
	requestWait             time.Duration
	connectedVersion        func(context.Context, *nats.Conn) (string, error)
	batchGateVersion        func(context.Context, *nats.Conn) string
	unreadable              unreadableSeries
	storedReads             storedReadGate
	finishedTakeovers       finishedTakeovers
	subjectGuard            JetStreamAPI
	acknowledgedSends       atomic.Pointer[func(AcknowledgedSend)]
	batchVersionMu          sync.Mutex
	batchVersionLife        <-chan struct{}
	batchVersion            string
	batchVersionRead        uint64
	batchGateReads          atomic.Uint64

	recovering int32
	stopCh     chan struct{}
	closeOnce  sync.Once

	keeperDone  chan struct{}
	keptBuckets []string
	keepPasses  atomic.Uint64
}

// Dial opens a tuned core NATS connection using envoy's standard options (5s connect timeout,
// infinite reconnect every second, retry-loop for the initial 10 attempts), as the NATS user
// environment names (credential), or as the credential WithProcessCredential or WithCredential
// gives, through the SOCKS5 proxy environment names (socks5Proxy). A caller
// that needs core pub/sub on a connection of its own uses it: nats.go re-subscribes core
// subscriptions on reconnect by itself, so it needs none of Client's recovery, and it touches no
// stream. It refuses a NATS server that is not this machine's on the same terms as Connect,
// reading ENVOY_ALLOW_REMOTE_NATS from environment too, which answers as os.LookupEnv does
// (WithEnvironment), and a server URL nats.go would read other than as written (checkedNATSURLs).
//
// It takes the DialOptions: WithProcessCredential, which presents the process's credential as its
// settings gave it, and WithCredential, which presents one the caller holds, such as a broker
// session's, each in place of the one environment names, so that neither reads a credential
// variable, WithConnectInBackground, which
// returns the connection before it has connected (a core subscription made on it before then is
// sent once it connects), WithSilentCutDetection, WithPromptReconnect, WithWriteDeadline,
// WithRedialWait, WithInboxPrefix, WithLogger, WithReconnectErrClock, WithRefusedSubscriptions,
// WithConnectionChanges, First and After of a StartTries, and, for a test, WithClock, WithDialClock and WithReconnectWait.
// WithConnectInBackground implies WithPromptReconnect, whose connection stays open
// however often a server refuses it.
//
// For JetStream-backed publishing or a durable consumer, use Connect; to reconcile the stream
// this codebase owns, ConnectOwningStream.
func Dial(name string, urls []string, environment func(string) (string, bool), options ...DialOption) (*nats.Conn, error) {
	return DialContext(context.Background(), name, urls, environment, options...)
}

// DialContext is Dial under ctx: a connect still dialling when ctx ends returns ctx's error, and a
// connection one of its dials makes after that is closed (connectTrying), so a caller that stops
// is not held for the connect's ten tries, and gets no connection after it stopped
// (cmd/listener's dialLease). With WithConnectInBackground the connect returns at once, and ctx
// bounds nothing after that.
// With StreamsOperatorMadeEnvVar set in environment, no open of a bucket on the connection makes or
// changes one, as on a Client's.
func DialContext(ctx context.Context, name string, urls []string, environment func(string) (string, bool), options ...DialOption) (*nats.Conn, error) {
	dial, err := prepareDial(ctx, name, urls, environment, options...)
	if err != nil {
		return nil, err
	}
	return dial()
}

// PrepareDial makes each of Dial's refusals of its arguments and its environment, and returns the
// dial that is left, which opens no connection before the caller runs it. Under
// WithConnectInBackground that dial still tries each server once before it returns, or the first alone
// under WithConnectionChanges, and a server that takes the connection and says nothing holds it for
// the connect timeout, its dial included. Each server whose try has not begun once firstRoundBound has passed is left to
// the background. StartTries says how the connections of one start share that bound. A caller that
// cannot wait for that runs it in a goroutine of its own.
func PrepareDial(name string, urls []string, environment func(string) (string, bool), options ...DialOption) (func() (*nats.Conn, error), error) {
	return prepareDial(context.Background(), name, urls, environment, options...)
}

func prepareDial(ctx context.Context, name string, urls []string, environment func(string) (string, bool), options ...DialOption) (func() (*nats.Conn, error), error) {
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
	credential, err := opts.connectCredential(environment)
	if err != nil {
		return nil, err
	}
	dialer, err := socks5Proxy(environment)
	if err != nil {
		return nil, err
	}
	raw, _ := environment(StreamsOperatorMadeEnvVar)
	operatorMade, err := ParseStreamsOperatorMade(raw)
	if err != nil {
		return nil, err
	}
	settings := opts.connectionSettings(credential)
	if opts.publishRefusalsUnlogged {
		settings = allOf(settings, unloggedPublishRefusals(func(*nats.Conn, error) {}))
	}
	lines := newCallbackLines(opts.logger, name)
	callbacks := connectCallbacks{notConnected: opts.notConnected, eachAddress: opts.background && opts.connectionChanged != nil, firstRound: opts.firstRound}
	dial := func(first nats.Option) (*nats.Conn, error) {
		logins := new(loginRecord)
		conn, err := connectWithContext(ctx, lines, name, dialled, allOf(settings, first, logins.recording), dialer, opts.dialClock, callbacks, opts.reconnectErrClock)
		if err == nil && operatorMade {
			markOperatorMade(conn, ownStores{})
		}
		if err == nil {
			markDialed(conn, &Client{name: name, urls: dialled, logger: opts.logger, connectionSettings: settings, logins: logins, dialer: dialer, dialClock: opts.dialClock, reconnectErrClock: opts.reconnectErrClock})
		}
		return conn, err
	}
	return func() (*nats.Conn, error) {
		if opts.background {
			return connectFirstInBackground(lines, name, dialled, opts.reconnectErrClock, dial, nil, nil)
		}
		return dial(nil)
	}, nil
}

var errKeeperNeedsDial = errors.New("bus: a credential with a keeper connects by Dial, which tells the keeper of each server that does not take it")

var errRefusalsNeedDial = errors.New("bus: a client judges its subscriptions by the refusals that its connection reports, and WithRefusedSubscriptions keeps them from it: connect by Dial")

func Connect(urls []string, options ...ConnectOption) (*Client, error) {
	return newClient(urls, false, parseConnectOptions(options))
}

func ConnectOwningStream(urls []string, options ...ConnectOption) (*Client, error) {
	return newClient(urls, true, parseConnectOptions(options))
}

func newClient(configured []string, ownsStream bool, opts connectOpts) (*Client, error) {
	if opts.notConnected != nil {
		return nil, errKeeperNeedsDial
	}
	if opts.refusedSubscriptions {
		return nil, errRefusalsNeedDial
	}
	urls, err := checkedNATSURLs(configured)
	if err != nil {
		return nil, err
	}
	if err := refuseRemoteNATS(configured, opts.environment); err != nil {
		return nil, err
	}
	credential, err := opts.connectCredential(opts.environment)
	if err != nil {
		return nil, err
	}
	dialer, err := socks5Proxy(opts.environment)
	if err != nil {
		return nil, err
	}
	raw, _ := opts.environment(StreamsOperatorMadeEnvVar)
	operatorMade, err := ParseStreamsOperatorMade(raw)
	if err != nil {
		return nil, err
	}
	opts.messageIDKey, err = LoadMessageIDKey(opts.environment)
	if err != nil {
		return nil, err
	}
	reportMessageIDKey(opts.logger, opts.messageIDKey)
	settings := opts.connectionSettings(credential)
	if opts.background {
		client, _, err := startClient(urls, ownsStream, opts, settings, dialer, operatorMade, connectTries, connectRetryWait)
		return client, err
	}
	client, err := credentialStart(urls, ownsStream, opts, settings, dialer, operatorMade)
	if err == nil && opts.credentialAdmitted != nil {
		opts.credentialAdmitted()
	}
	return client, err
}

func credentialStart(urls []string, ownsStream bool, opts connectOpts, settings nats.Option, dialer *socks5Dialer, operatorMade bool) (*Client, error) {
	if opts.credentialWait <= 0 {
		client, _, err := checkedStart(urls, ownsStream, opts, settings, dialer, operatorMade, connectTries, connectRetryWait)
		return client, err
	}
	refused := func(err error, next time.Duration) {
		if next > 0 {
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
		client, failedAt, err := checkedStart(urls, ownsStream, opts, settings, dialer, operatorMade, 1, 0)
		if err != nil && failedAt != stepDial && !startRefusal(failedAt, err) {
			return nil, endsStart{err}
		}
		return client, err
	})
}

func startRefusal(failedAt startStep, err error) bool {
	if failedAt == stepInstall {
		return authorizationRefusal(err)
	}
	return credentialRefusal(err)
}

type startStep uint8

const (
	stepDial startStep = iota
	stepInstall
	stepCheck
)

func checkedStart(urls []string, ownsStream bool, opts connectOpts, settings nats.Option, dialer *socks5Dialer, operatorMade bool, tries int, wait time.Duration) (*Client, startStep, error) {
	client, failedAt, err := startClient(urls, ownsStream, opts, settings, dialer, operatorMade, tries, wait)
	if err != nil || opts.startCheck == nil {
		return client, failedAt, err
	}
	if err := opts.startCheck(client); err != nil {
		client.closeFailedStart()
		return nil, stepCheck, err
	}
	return client, stepCheck, nil
}

func startClient(urls []string, ownsStream bool, opts connectOpts, settings nats.Option, dialer *socks5Dialer, operatorMade bool, tries int, wait time.Duration) (*Client, startStep, error) {
	c := &Client{
		urls:                        urls,
		name:                        connectionName(opts.name),
		connectionSettings:          settings,
		logins:                      new(loginRecord),
		dialer:                      dialer,
		publishAcknowledgementClock: opts.publishAcknowledgementClock,
		reconnectErrClock:           opts.reconnectErrClock,
		requestAcknowledgementWait:  opts.requestAcknowledgementWait,
		windowClock:                 opts.windowClock,
		flushClock:                  opts.flushClock,
		clientTestHooks:             opts.testHooks.ofClient(),
		consumerNames:               opts.consumerNames,
		sourceCheck:                 opts.sourceCheck,
		streamMessageReads:          opts.streamMessageReads,
		maxPayloadCap:               opts.maxPayloadCap,
		inboxPrefix:                 opts.inboxPrefix,
		observer:                    opts.observer,
		lossAtOnce:                  opts.lossAtOnce,
		keeperStepGuard:             opts.keeperStepGuard,
		startGuard:                  opts.startGuard,
		bucketReadTimeout:           opts.bucketReadTimeout,
		jetStreamDefaultTimeout:     opts.jetStreamDefaultTimeout,
		keepClock:                   opts.keepClock,
		keptBuckets:                 slices.Clone(opts.keptBuckets),
		copiedBucketNoGrantBackoff:  opts.copiedBucketNoGrantBackoff,
		pullClock:                   opts.pullClock,
		pullExpires:                 opts.pullExpires,
		subjectsRereadClock:         opts.subjectsRereadClock,
		streamReadOverlapClock:      opts.streamReadOverlapClock,
		clock:                       opts.clock,
		dialClock:                   opts.dialClock,
		requestWait:                 opts.requestWait,
		connectedVersion:            opts.connectedVersion,
		batchGateVersion:            opts.batchGateVersion,
		unreadable:                  opts.unreadable,
		closeSettleBound:            opts.closeSettleBound,
		stopCh:                      make(chan struct{}),
		operatorMade:                operatorMade,
		logger:                      opts.logger,
		messageIDKey:                opts.messageIDKey,
	}
	if opts.keptSearchesInTurn {
		c.keptSearch = make(chan struct{}, 1)
	}
	c.subjectGuard = JetStreamAPI{Requests: c.APIRequester(), Unreadable: opts.unreadable.counter}
	if opts.publishRefusalsUnlogged {
		c.connectionSettings = allOf(c.connectionSettings, unloggedPublishRefusals(c.onAsyncError))
	}
	stream := opts.streamConfig()
	if ownsStream {
		c.streamConfig = &stream
		c.retention.interest = opts.interestRetention
	}
	lines := newCallbackLines(c.log(), c.name)
	callbacks := c.callbacks()
	callbacks.firstRound = opts.firstRound
	dial := func(first nats.Option) (*nats.Conn, error) {
		return connectTrying(context.Background(), tries, wait, c.ownDialClock(), lines, c.name, urls, allOf(c.connectionSettings, first, c.logins.recording), dialer, callbacks, c.reconnectErrClock)
	}
	if opts.background {
		c.awaitingConnection = true
		if ownsStream {
			c.AddReconnectHook(c.startKeeperOnce(opts.keepInterval))
		} else {
			c.AddReconnectHook(c.readDeployedSubjectsUntilRead)
		}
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
		go c.followDeployedSubjects(opts.streamSubjectsRefresh)
		return c, stepInstall, nil
	}
	nc, err := dial(nil)
	if err != nil {
		return nil, stepDial, err
	}
	if err := c.install(nc, ownsStream, true); err != nil {
		c.stop()
		c.closeSettled(nc, nc.Close)
		return nil, stepInstall, err
	}
	readable := true
	if ownsStream {
		c.AddReconnectHook(c.ensureStreamOn)
		c.startKeeper(stream, opts.keepInterval)
	} else {
		readable = c.readDeployedSubjects(context.Background(), nc, firstStreamSubjectsRead)
	}
	if readable {
		go c.followDeployedSubjects(opts.streamSubjectsRefresh)
	}
	return c, stepInstall, nil
}

func (c *Client) jetStreamOn(nc *nats.Conn) (servedJetStream, error) {
	return jetStreamOn(nc, c.jetStreamWait(), nats.PublishAsyncTimeout(c.publishAsyncTimeoutForTest(publishAcknowledgementTimeout)))
}

func (c *Client) install(nc *nats.Conn, ensure, dialedUp bool) error {
	var maxPayload int64
	if dialedUp {
		maxPayload = nc.MaxPayload()
	}
	js, err := c.jetStreamOn(nc)
	if err != nil {
		return err
	}
	c.keepOperatorMade(nc)
	if ensure {
		c.mu.Lock()
		c.installing = nc
		c.mu.Unlock()
		ctx, cancel := c.untilStopped()
		err := c.ensureStreamReported(ctx, ctx, nc, unwatchedJetStream(js), atStart)
		cancel()
		if err != nil {
			c.mu.Lock()
			c.installing = nil
			c.mu.Unlock()
			return err
		}
	}
	c.mu.Lock()
	c.installing = nil
	c.Conn, c.js = nc, c.readsOwnRefusals(nc, js)
	c.markConnected(nc, dialedUp, maxPayload)
	c.noteSeverable(nc)
	c.connectionChangedLocked()
	c.mu.Unlock()
	registerClient(c)
	if dialedUp {
		followStatus(nc)
	} else {
		go followStatus(nc)
	}
	c.afterInstallForTest(nc)
	return nil
}

const streamSubjectsRefresh = 60 * time.Second

const firstStreamSubjectsRead = 2 * time.Second

const streamSubjectsRead = 10 * time.Second

const streamSubjectsRereadGap = 250 * time.Millisecond

func (c *Client) ensureStream(ctx context.Context, js servedJetStream, pages consumerNamesPages, defaultsAnUnsetCap bool, at streamEnsure) error {
	started := c.subjectsReadSeq.Add(1)
	ensureCtx := c.withRetentionConfirmed(withStartGuard(withWaitClock(ctx, c.ownClock()), c.ownStartGuard()))
	var subjects []string
	var err error
	if c.operatorMade {
		subjects, err = readOperatorMadeStream(ensureCtx, c.log(), js, at)
	} else {
		subjects, err = ensureStreamWithConfig(ensureCtx, c.log(), js, pages, c.streamConfig, defaultsAnUnsetCap, at)
	}
	if err != nil {
		return err
	}
	if c.subjectsReadSeq.Load() != started {
		readBack := c.subjectsReadSeq.Add(1)
		if read, err := readStreamSubjects(js); err == nil {
			started, subjects = readBack, read
		}
	}
	c.keepSubjects(started, subjects)
	return nil
}

func (c *Client) retentionStepLogged(ctx context.Context, msg string, step func(context.Context) error) {
	ctx, cancel := hangGuard(withStartGuard(withWaitClock(ctx, c.ownClock()), c.ownStartGuard()), c.ownStartGuard())
	defer cancel()
	if err := step(withReadLimit(ctx)); err != nil && !c.stopped() {
		c.warnRetentionStep(msg, err)
	}
}

func (c *Client) ensureStreamOn(ctx context.Context, conn *nats.Conn) error {
	js, err := jetStreamOn(conn, 0, nats.MaxWait(c.jetStreamWait()))
	if err == nil {
		err = c.ensureStreamReported(lookOnce(), ctx, conn, requestsUnder(ctx, unwatchedJetStream(js)), atReconnect)
	}
	if err != nil {
		return fmt.Errorf("ensure stream %s: %w", Stream, err)
	}
	return nil
}

func (c *Client) ensureStreamReported(versionCtx, ctx context.Context, conn *nats.Conn, js servedJetStream, at streamEnsure) error {
	defaultsAnUnsetCap, err := c.connectedDefaultsAnUnsetCap(versionCtx, conn)
	if err != nil {
		return err
	}
	js = c.readsOwnRefusals(conn, js)
	c.retentionStepLogged(ctx, "envoy nats retention durable not created before the stream's ensure", func(ctx context.Context) error {
		return c.createRetentionDurableFirst(ctx, js)
	})
	if err := c.ensureStream(ctx, js, consumerNamesOn(c, conn), defaultsAnUnsetCap, at); err != nil {
		return err
	}
	if at == atStart {
		c.retentionStepLogged(ctx, "envoy nats stream retention not switched; the keeper tries again", func(ctx context.Context) error {
			return c.switchRetention(ctx, js, true)
		})
	}
	return nil
}

func lookOnce() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func (c *Client) untilStopped() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-c.stopCh:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

func (c *Client) readDeployedSubjects(ctx context.Context, conn *nats.Conn, timeout time.Duration) bool {
	return c.readDeployedSubjectsAs(ctx, conn, timeout, c.subjectsReadSeq.Add(1))
}

func (c *Client) readDeployedSubjectsAs(ctx context.Context, conn *nats.Conn, timeout time.Duration, started uint64) bool {
	js, err := jetStreamOn(conn, 0, nats.MaxWait(timeout))
	if err == nil {
		var subjects []string
		reads := c.readsOwnRefusals(conn, requestsUnder(withDefiniteWait(ctx, timeout), js))
		if subjects, err = readStreamSubjects(reads); err == nil {
			c.keepSubjects(started, subjects)
			return true
		}
	}
	if errors.Is(err, ErrPublishDenied) {
		c.log().Info("envoy nats may not read the stream's subjects; the client decides each topic's transport by the subjects it compiles",
			slog.String("name", c.name), slog.String("subject", streamInfoSubject))
		c.subjectsRefused.Store(true)
		return false
	}
	c.log().Debug("envoy nats could not read the stream's subjects", slog.String("name", c.name), slog.String("error", err.Error()))
	return true
}

type subjectsRead struct {
	seq      uint64
	subjects []string
}

func (c *Client) keepSubjects(started uint64, subjects []string) {
	c.beforeSubjectsKeptForTest()
	read := &subjectsRead{seq: started, subjects: subjects}
	for {
		kept := c.deployedSubjects.Load()
		if kept != nil && kept.seq > started {
			return
		}
		if c.deployedSubjects.CompareAndSwap(kept, read) {
			return
		}
	}
}

func (c *Client) readDeployedSubjectsUntilRead(ctx context.Context, conn *nats.Conn) error {
	if c.deployedSubjects.Load() == nil && !c.subjectsRefused.Load() {
		c.readDeployedSubjects(ctx, conn, firstStreamSubjectsRead)
	}
	return nil
}

const streamInfoSubject = "$JS.API.STREAM.INFO." + Stream

func (c *Client) followDeployedSubjects(every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-c.stopCh:
			return
		case <-ticker.C:
		}
		c.mu.Lock()
		conn := c.Conn
		c.mu.Unlock()
		if !conn.IsConnected() {
			continue
		}
		if c.subjectsRefused.Load() || !c.followRead(conn) {
			return
		}
	}
}

func (c *Client) followRead(conn *nats.Conn) bool {
	ctx, cancel := c.untilStopped()
	defer cancel()
	return c.readDeployedSubjects(ctx, conn, cmp.Or(c.requestWait, streamSubjectsRead))
}

func (c *Client) startKeeperOnce(interval time.Duration) func(context.Context, *nats.Conn) error {
	keeping := false
	return func(ctx context.Context, conn *nats.Conn) error {
		if err := c.ensureStreamOn(ctx, conn); err != nil {
			return err
		}
		if !keeping {
			keeping = true
			c.startKeeper(*c.streamConfig, interval)
		}
		return nil
	}
}

func (c *Client) awaitingFirstConnection() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.awaitingConnection
}

func (c *Client) JS() nats.JetStreamContext {
	return c.servedJS()
}

func (c *Client) servedJS() servedJetStream {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.js
}

func (c *Client) Connected() bool {
	return c.ConnectedConn() != nil
}

func (c *Client) ConnectedConn() *nats.Conn {
	return c.connectedConn.Load()
}

type connectionReport struct {
	up         bool
	maxPayload int64
	renewals   uint64
	renewalCut time.Time
}

func (c *Client) noteConnection(nc *nats.Conn, connected bool) {
	c.noteConnectionFlag(nc, connected)
	if !connected {
		return
	}
	maxPayload := nc.MaxPayload()
	c.connFlagMu.Lock()
	defer c.connFlagMu.Unlock()
	report, known := c.connReports[nc]
	if !known || maxPayload <= 0 {
		return
	}
	report.maxPayload = maxPayload
	c.connReports[nc] = report
	if c.installedConn == nc {
		c.maxPayload.Store(maxPayload)
	}
}

func (c *Client) noteConnectionFlag(nc *nats.Conn, connected bool) {
	c.connFlagMu.Lock()
	defer c.connFlagMu.Unlock()
	if c.connReports == nil {
		c.connReports = make(map[*nats.Conn]connectionReport)
	}
	report := c.connReports[nc]
	renewals := natscred.Renewals(nc).Began
	switch {
	case connected:
		report.renewals, report.renewalCut = renewals, time.Time{}
	case report.up && renewals != report.renewals:
		report.renewalCut = c.ownClock().Now()
	}
	report.up = connected
	c.connReports[nc] = report
	if c.installedConn != nc {
		return
	}
	if c.observer != nil {
		if connected {
			c.observer.began(nc)
		} else {
			c.observer.ended(nc)
		}
	}
	if connected {
		c.connectedConn.Store(nc)
	} else {
		c.connectedConn.Store(nil)
	}
}

func (c *Client) markConnected(nc *nats.Conn, dialedUp bool, maxPayload int64) {
	c.connFlagMu.Lock()
	defer c.connFlagMu.Unlock()
	report, reported := c.connReports[nc]
	if !reported {
		report.up = dialedUp
	}
	if report.maxPayload == 0 {
		report.maxPayload = maxPayload
	}
	c.maxPayload.Store(report.maxPayload)
	c.connReports = map[*nats.Conn]connectionReport{nc: report}
	c.installedConn = nc
	if c.observer != nil {
		c.observer.installed(nc, report.up)
	}
	if report.up {
		c.connectedConn.Store(nc)
		return
	}
	c.connectedConn.Store(nil)
}

func (c *Client) log() *slog.Logger {
	if c == nil {
		return followsDefault
	}
	return cmp.Or(c.logger, followsDefault)
}

func (c *Client) ownClock() clock.Clock {
	if c == nil {
		return clock.Real()
	}
	return cmp.Or(c.clock, clock.Real())
}

func (c *Client) ownFlushClock() clock.Clock {
	if c == nil {
		return clock.Real()
	}
	return cmp.Or(c.flushClock, c.ownClock())
}

func (c *Client) ownDialClock() clock.Clock {
	if c == nil {
		return clock.Real()
	}
	return cmp.Or(c.dialClock, clock.Real())
}

func (c *Client) rereadClock() clock.Clock {
	if c == nil {
		return clock.Real()
	}
	return cmp.Or(c.subjectsRereadClock, clock.Real())
}

func (c *Client) overlapClock() clock.Clock {
	if c == nil {
		return clock.Real()
	}
	return cmp.Or(c.streamReadOverlapClock, clock.Real())
}

func (c *Client) jetStreamWait() time.Duration {
	if c == nil {
		return RequestTimeout
	}
	return cmp.Or(c.requestWait, RequestTimeout)
}

const flushWait = 10 * time.Second

func (c *Client) RequestWait() time.Duration {
	if c == nil {
		return 0
	}
	return c.requestWait
}

func (c *Client) confirmedWait() time.Duration {
	if c == nil {
		return storedMessageWait
	}
	return cmp.Or(c.requestWait, storedMessageWait)
}

func (c *Client) streamReadWait() time.Duration {
	if c == nil {
		return sessionStreamReadWait
	}
	return cmp.Or(c.requestWait, sessionStreamReadWait)
}

func (c *Client) ownStartGuard() time.Duration {
	if c == nil || c.startGuard <= 0 {
		return startHangGuard
	}
	return c.startGuard
}

func (c *Client) ownBucketReadTimeout() time.Duration {
	if c == nil || c.bucketReadTimeout <= 0 {
		return RequestTimeout
	}
	return c.bucketReadTimeout
}

func (c *Client) Connection() *nats.Conn {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Conn
}

func (c *Client) ConnectionChanged() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connChangedLocked()
}

func (c *Client) connChangedLocked() chan struct{} {
	if c.connChanged == nil {
		c.connChanged = make(chan struct{})
	}
	return c.connChanged
}

func (c *Client) connectionChanged() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.connectionChangedLocked()
}

func (c *Client) connectionChangedLocked() {
	if c.connChanged != nil {
		close(c.connChanged)
		c.connChanged = nil
	}
}

func (c *Client) HookedConnectionEvents() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hookedEvents
}

const RepairGrace = time.Minute

func (c *Client) HookStall() (time.Duration, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hooksDueSince.IsZero() {
		return 0, nil
	}
	return max(c.now().Sub(c.hooksDueSince), 0), c.lastHookErr
}

func (c *Client) now() time.Time {
	if c.reconnectErrClock == nil {
		return time.Now()
	}
	return c.reconnectErrClock()
}

func (c *Client) markHooksDueLocked() {
	c.connEvents++
	if c.hooksDueSince.IsZero() {
		c.hooksDueSince = c.now()
	}
}

// Subscribe hands handler every message that consumer delivered, whatever headers it has: only a
// message that the consumer did not deliver can be a request of the server's. It never creates the
// consumer, and the client subscribes again on each connection that replaces its own.
func (c *Client) Subscribe(consumer PushConsumer, handler nats.MsgHandler) (*nats.Subscription, error) {
	c.mu.Lock()
	conn, js := c.Conn, c.js
	c.mu.Unlock()
	return c.registerSubscription(recoverableSubscription{
		transport: jetStreamSubscription,
		subject:   consumer.FilterSubject,
		handler:   handler,
		consumer:  consumer,
		own:       c.ownDeliveries(consumer.Stream, consumer.Name),
	}, conn, js)
}

func (c *Client) SubscribeCore(subject string, handler nats.MsgHandler, queues ...string) (*nats.Subscription, error) {
	queue := ""
	if len(queues) > 0 {
		queue = queues[0]
	}
	return c.subscribeCore(recoverableSubscription{transport: coreSubscription, subject: subject, queue: queue, handler: handler})
}

func (c *Client) subscribeCore(next recoverableSubscription) (*nats.Subscription, error) {
	if !c.awaitingFirstConnection() {
		ctx, cancel := c.untilStopped()
		err := c.ensureConnWithContext(ctx)
		cancel()
		if c.stopped() {
			return nil, errStopped
		}
		if err != nil {
			return nil, err
		}
	}
	c.mu.Lock()
	conn, js := c.Conn, c.js
	c.mu.Unlock()
	c.beforeCoreSubscriptionForTest()
	sub, err := c.registerSubscription(next, conn, js)
	if err == nil {
		c.afterCoreSubscriptionForTest(sub)
	}
	return sub, err
}

func (c *Client) registerSubscription(next recoverableSubscription, conn *nats.Conn, js servedJetStream) (*nats.Subscription, error) {
	c.subscriptionsMu.Lock()
	subscription := c.slotLocked(next.transport, next.subject)
	c.awaitBindLocked(subscription)
	if c.stopped() {
		c.subscriptionsMu.Unlock()
		return nil, errStopped
	}
	if subscription.handler != nil && (subscription.subject != next.subject || subscription.queue != next.queue) {
		held := describeSubscription(subscription.subject, subscription.queue)
		c.subscriptionsMu.Unlock()
		return nil, fmt.Errorf("%w: holds %s, asked for %s", ErrSubscriptionHeld, held, describeSubscription(next.subject, next.queue))
	}
	replaced := subscription.active
	*subscription = next
	subscription.sentOn, subscription.sentReconnects = conn, reconnectsOf(conn)
	subscription.binding = make(chan struct{})
	c.subscriptionsMu.Unlock()
	if replaced != nil {
		_ = replaced.Unsubscribe()
	}
	sub, err := bind(next, conn, js)
	if err := c.endBind(subscription, sub, err, true); err != nil {
		return nil, err
	}
	return sub, nil
}

func (c *Client) slotLocked(transport subscriptionTransport, subject string) *recoverableSubscription {
	if transport == jetStreamSubscription {
		return &c.streamSubscription
	}
	slot := c.coreSubscriptions[subject]
	if slot == nil {
		slot = &recoverableSubscription{transport: coreSubscription}
		if c.coreSubscriptions == nil {
			c.coreSubscriptions = make(map[string]*recoverableSubscription)
		}
		c.coreSubscriptions[subject] = slot
	}
	return slot
}

// DrainSubscription retires the registration for which Subscribe or SubscribeCore returned sub, so
// that no recovery binds it again, and stops the subscription the registration holds, which a
// recovery may have bound in place of sub. It waits for a bind of the registration in flight, and
// leaves a later registration that replaced it, and the registration of every other subject, as
// they are.
//
// It returns the subscription that is draining, for the caller to wait on, or nil where none is. A
// JetStream subscription that loses its connection is unsubscribed, since JetStream delivers its
// unread messages again. Core NATS does not, so a core subscription still hands its handler the
// messages it holds after a reconnect.
func (c *Client) DrainSubscription(sub *nats.Subscription) (*nats.Subscription, error) {
	active, transport := c.retire(sub)
	if active == nil {
		return nil, nil
	}
	if transport == coreSubscription {
		if err := active.Drain(); err != nil {
			return nil, err
		}
		return active, nil
	}
	changed := c.ConnectionChanged()
	conn := c.Connection()
	if conn == nil || conn.Status() != nats.CONNECTED {
		if err := active.Unsubscribe(); err != nil {
			return nil, err
		}
		return nil, nil
	}
	reconnects := reconnectsOf(conn)
	if err := active.Drain(); err != nil {
		return nil, err
	}
	go c.watchDrain(active, conn, reconnects, changed)
	return active, nil
}

func (c *Client) retire(sub *nats.Subscription) (*nats.Subscription, subscriptionTransport) {
	if sub == nil {
		return nil, 0
	}
	c.subscriptionsMu.Lock()
	defer c.subscriptionsMu.Unlock()
	var subscription *recoverableSubscription
	for registered := range c.subscriptions {
		if registered.subscribed == sub {
			subscription = registered
			break
		}
	}
	if subscription == nil {
		return nil, 0
	}
	c.awaitBindLocked(subscription)
	if subscription.subscribed != sub {
		return nil, 0
	}
	active, transport := subscription.active, subscription.transport
	*subscription = recoverableSubscription{transport: transport}
	if !active.IsValid() {
		return nil, 0
	}
	return active, transport
}

const drainWatchStep = 10 * time.Millisecond

func (c *Client) watchDrain(active *nats.Subscription, conn *nats.Conn, reconnects uint64, changed <-chan struct{}) {
	step := time.NewTicker(drainWatchStep)
	defer step.Stop()
	for {
		select {
		case <-changed:
			changed = c.ConnectionChanged()
			if conn.Status() == nats.CONNECTED && reconnectsOf(conn) == reconnects {
				continue
			}
			if active.IsValid() {
				_ = active.Unsubscribe()
			}
			return
		case <-step.C:
			if !active.IsValid() {
				return
			}
		}
	}
}

func (c *Client) ReleaseFailed(subject string) { c.releaseFailed(jetStreamSubscription, subject) }

// ReleaseFailedCore gives up the registration that a SubscribeCore which returned an error left for subject, so
// that no recovery binds it.
func (c *Client) ReleaseFailedCore(subject string) { c.releaseFailed(coreSubscription, subject) }

func (c *Client) releaseFailed(transport subscriptionTransport, subject string) {
	c.subscriptionsMu.Lock()
	subscription := c.slotLocked(transport, subject)
	c.awaitBindLocked(subscription)
	if subscription.handler == nil || subscription.subject != subject || subscription.subscribed != nil {
		c.subscriptionsMu.Unlock()
		return
	}
	rebound := subscription.active
	*subscription = recoverableSubscription{transport: transport}
	c.subscriptionsMu.Unlock()
	if rebound != nil {
		_ = rebound.Unsubscribe()
	}
}

func (c *Client) awaitBindLocked(s *recoverableSubscription) {
	for s.binding != nil {
		inFlight := s.binding
		c.subscriptionsMu.Unlock()
		<-inFlight
		c.subscriptionsMu.Lock()
	}
}

func describeSubscription(subject, queue string) string {
	if queue == "" {
		return fmt.Sprintf("%q", subject)
	}
	return fmt.Sprintf("%q in queue group %q", subject, queue)
}

func bind(registration recoverableSubscription, conn *nats.Conn, js servedJetStream) (*nats.Subscription, error) {
	if registration.transport == jetStreamSubscription {
		address, err := deliveryAddress(registration.consumer, js)
		if err != nil {
			return nil, err
		}
		return conn.Subscribe(address, ownMessages(registration.own, conn, registration.handler))
	}
	var sub *nats.Subscription
	var err error
	if registration.queue == "" {
		sub, err = conn.Subscribe(registration.subject, registration.handler)
	} else {
		sub, err = conn.QueueSubscribe(registration.subject, registration.queue, registration.handler)
	}
	if err != nil || registration.pendingMsgs == 0 {
		return sub, err
	}
	if err := sub.SetPendingLimits(registration.pendingMsgs, registration.pendingBytes); err != nil {
		_ = sub.Unsubscribe()
		return nil, err
	}
	return sub, nil
}

func (c *Client) endBind(subscription *recoverableSubscription, sub *nats.Subscription, err error, returned bool) error {
	c.subscriptionsMu.Lock()
	close(subscription.binding)
	subscription.binding = nil
	mode := c.stopMode
	if err == nil && (mode == clientRunning || mode == clientDraining) {
		subscription.active = sub
		if returned {
			subscription.subscribed = sub
		}
	}
	c.subscriptionsMu.Unlock()

	if err != nil {
		return err
	}
	switch mode {
	case clientDrainCollected:
		_ = sub.Drain()
		return errStopped
	case clientClosed:
		_ = sub.Unsubscribe()
		return errStopped
	}
	return nil
}

func (c *Client) CoreSubOK(subject string) bool {
	connOK := c.connOpen()
	c.subscriptionsMu.Lock()
	subOK := subscriptionOK(c.coreSubscriptions[subject])
	c.subscriptionsMu.Unlock()
	return connOK && subOK
}

// AddCoreRefusalHook runs hook each time the client handles the server's refusal of its present core
// subscription to subject. nats.go has one value for every slow consumer, so a refusal that came
// between two of them is one that CoreRefusal cannot see before the client has handled it: a caller
// that acts on CoreRefusal's answer for longer than a moment asks again when hook runs. The hook runs
// on the goroutine of the connection's callbacks, so it waits for nothing.
func (c *Client) AddCoreRefusalHook(subject string, hook func()) {
	c.subscriptionsMu.Lock()
	defer c.subscriptionsMu.Unlock()
	if c.coreRefusalHooks == nil {
		c.coreRefusalHooks = make(map[string][]func())
	}
	c.coreRefusalHooks[subject] = append(c.coreRefusalHooks[subject], hook)
}

// CoreRefusal confirms subject alone on conn, within ctx, after the asynchronous refusal callbacks
// for the connection's subscriptions have run, except a refusal that AddCoreRefusalHook tells of.
// The caller supplies the whole confirmation's bound.
func (c *Client) CoreRefusal(ctx context.Context, conn *nats.Conn, subject string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if conn == nil {
		return nats.ErrConnectionClosed
	}
	reconnects := reconnectsOf(conn)
	if err := conn.FlushWithContext(ctx); err != nil {
		return err
	}
	for {
		c.subscriptionsMu.Lock()
		if c.coreAnswerChanged == nil {
			c.coreAnswerChanged = make(chan struct{})
		}
		changed := c.coreAnswerChanged
		seen, heard := c.coreAnswers[conn]
		c.subscriptionsMu.Unlock()
		last := conn.LastError()
		if last == nil || heard && SameError(seen, last) {
			break
		}
		select {
		case <-changed:
		case <-c.stopCh:
			return errStopped
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	c.mu.Lock()
	current := c.Conn == conn
	c.mu.Unlock()
	if !current || conn.Status() != nats.CONNECTED || reconnectsOf(conn) != reconnects {
		return errSendSuperseded
	}
	c.subscriptionsMu.Lock()
	defer c.subscriptionsMu.Unlock()
	if subscriptionOK(c.coreSubscriptions[subject]) {
		return nil
	}
	return fmt.Errorf("bus: core subscription to %q is not active: %w", subject, nats.ErrPermissionViolation)
}

func (c *Client) ResendRefusedCore() error {
	c.mu.Lock()
	connected := c.Conn != nil && c.Conn.Status() == nats.CONNECTED
	c.mu.Unlock()
	if !connected {
		return nil
	}
	c.subscriptionsMu.Lock()
	subscriptions := make([]*recoverableSubscription, 0, len(c.coreSubscriptions))
	for _, subscription := range c.coreSubscriptions {
		subscriptions = append(subscriptions, subscription)
	}
	c.subscriptionsMu.Unlock()
	var errs []error
	for _, subscription := range subscriptions {
		if err := c.resendRefusedCore(subscription); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (c *Client) resendRefusedCore(subscription *recoverableSubscription) error {
	c.mu.Lock()
	conn, js := c.Conn, c.js
	connected := conn != nil && conn.Status() == nats.CONNECTED
	reconnects := reconnectsOf(conn)
	c.subscriptionsMu.Lock()
	refused := subscription.active
	send := !c.stopped() && connected && subscription.refused &&
		subscription.binding == nil && refused != nil && refused.IsValid() &&
		subscription.sentOn == conn && subscription.sentReconnects == reconnects
	if send {
		pending, _, err := refused.Pending()
		send = err == nil && pending == 0
	}
	if !send {
		c.subscriptionsMu.Unlock()
		c.mu.Unlock()
		return nil
	}
	subscription.binding = make(chan struct{})
	registration := *subscription
	c.subscriptionsMu.Unlock()
	c.mu.Unlock()

	queues := registration.queues
	if len(queues) == 0 {
		queues = []string{registration.queue}
	}
	var (
		sub     *nats.Subscription
		attempt = registration
		heard   *errorWatch
		refusal error
		err     error
	)
	for _, attempt.queue = range queues {
		if sub != nil {
			_ = sub.Unsubscribe()
		}
		heard = c.heard.watch(conn)
		defer heard.stop()
		if sub, refusal, err = c.sendCore(attempt, heard, js, reconnects); err != nil || refusal == nil {
			break
		}
	}
	if err == nil && refusal != nil {
		_ = sub.Unsubscribe()
		sub, err = nil, errNoQueueAccepted
	}
	if err == nil {
		c.subscriptionsMu.Lock()
		subscription.queue = attempt.queue
		c.subscriptionsMu.Unlock()
	}
	if err := c.endBind(subscription, sub, err, false); err != nil {
		if errors.Is(err, errNoQueueAccepted) || errors.Is(err, errSendSuperseded) {
			return nil
		}
		return err
	}
	c.mu.Lock()
	c.subscriptionsMu.Lock()
	if subscription.active == sub {
		if c.Conn == conn && reconnectsOf(conn) == reconnects {
			subscription.refused = heard.refused(conn, attempt.refusedBy) != nil
		}
	}
	c.subscriptionsMu.Unlock()
	c.mu.Unlock()
	if attempt.queue != registration.queue {
		c.log().Warn("envoy nats core subscription sent again in another queue group, since the server refused it in its own",
			slog.String("name", c.name),
			slog.String("subject", registration.subject),
			slog.String("queue", attempt.queue),
			slog.String("refused_queue", registration.queue))
	}
	_ = refused.Unsubscribe()
	return nil
}

const coreSendAnswerWait = 2 * time.Second

var errNoQueueAccepted = errors.New("bus: the server accepted the core subscription in no queue group")

var errSendSuperseded = errors.New("bus: the connection reconnected during the core subscription's send")

func (c *Client) sendCore(registration recoverableSubscription, heard *errorWatch, js servedJetStream, reconnects uint64) (sub *nats.Subscription, refusal, err error) {
	conn := heard.conn
	if conn.Status() != nats.CONNECTED || reconnectsOf(conn) != reconnects {
		return nil, nil, errSendSuperseded
	}
	sub, err = bind(registration, conn, js)
	if err != nil {
		return nil, nil, err
	}
	c.beforeCoreSendFlushForTest()
	if err := conn.FlushTimeout(coreSendAnswerWait); err != nil {
		c.releaseAttempt(conn, sub)
		return nil, nil, err
	}
	c.afterCoreSendFlushForTest()
	ctx, cancel := context.WithTimeout(context.Background(), coreSendAnswerWait)
	defer cancel()
	refusal = heard.subscriptionRefusal(ctx, conn, reconnects, registration.refusedBy)
	if errors.Is(refusal, context.DeadlineExceeded) {
		refusal = fmt.Errorf("the server's answer was not clear within %s: %w", coreSendAnswerWait, refusal)
	}
	if conn.Status() != nats.CONNECTED || reconnectsOf(conn) != reconnects {
		c.releaseAttempt(conn, sub)
		return nil, nil, errSendSuperseded
	}
	return sub, refusal, nil
}

func (s recoverableSubscription) refusedBy(refusal subscriptionRefusalText) bool {
	return s.subject == refusal.subject && (refusal.revoked || s.queue == refusal.queue)
}

func (c *Client) releaseAttempt(conn *nats.Conn, sub *nats.Subscription) {
	changed := c.ConnectionChanged()
	if conn.Status() != nats.CONNECTED {
		_ = sub.Unsubscribe()
		return
	}
	reconnects := reconnectsOf(conn)
	if err := sub.Drain(); err != nil {
		_ = sub.Unsubscribe()
		return
	}
	go c.watchDrain(sub, conn, reconnects, changed)
}

func reconnectsOf(conn *nats.Conn) uint64 {
	if conn == nil {
		return 0
	}
	return conn.Stats().Reconnects
}

func subscriptionOK(subscription *recoverableSubscription) bool {
	return subscription != nil && subscription.active != nil && subscription.active.IsValid() && !subscription.refused
}

func (c *Client) subscriptions(yield func(*recoverableSubscription) bool) {
	if !yield(&c.streamSubscription) {
		return
	}
	for _, subscription := range c.coreSubscriptions {
		if !yield(subscription) {
			return
		}
	}
}

func (c *Client) connOpen() bool {
	conn := c.Connection()
	return conn != nil && conn.Status() != nats.CLOSED
}

var subscriptionRefusal = regexp.MustCompile(`Subscription to ("(?:[^"\\]|\\.)*")(?: using queue ("(?:[^"\\]|\\.)*"))?(?: \(sid ("(?:[^"\\]|\\.)*")\))?`)

func (c *Client) onAsyncError(nc *nats.Conn, err error) {
	defer c.noteCoreAnswer(nc, err)
	c.heard.hear(nc, err)
	if errors.Is(err, nats.ErrSlowConsumer) {
		c.slowConsumers.Add(1)
		return
	}
	if _, publish := publishRefusalOf(err); publish {
		return
	}
	refusal, ok := readSubscriptionRefusal(err)
	if !ok {
		return
	}
	if c.observer != nil {
		c.observer.refused(nc, refusal.subject, err.Error())
	}
	for _, hook := range c.markRefused(nc, refusal, err) {
		hook()
	}
}

func (c *Client) markRefused(nc *nats.Conn, refusal subscriptionRefusalText, err error) (hooks []func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if nc != c.Conn {
		return nil
	}
	for _, held := range c.queueSubscriptions {
		held.refused(refusal)
	}
	if cancel := c.notificationInboxes[notificationInboxKey{conn: nc, inbox: refusal.subject}]; cancel != nil && refusal.queue == "" {
		cancel(err)
	}
	c.subscriptionsMu.Lock()
	defer c.subscriptionsMu.Unlock()
	core := c.coreSubscriptions[refusal.subject]
	if core == nil || core.handler == nil || !core.refusedBy(refusal) {
		return nil
	}
	core.refused = true
	return slices.Clone(c.coreRefusalHooks[refusal.subject])
}

func (c *Client) noteCoreAnswer(conn *nats.Conn, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.subscriptionsMu.Lock()
	defer c.subscriptionsMu.Unlock()
	maps.DeleteFunc(c.coreAnswers, func(heard *nats.Conn, _ error) bool { return heard != c.Conn && heard != c.installing })
	if c.coreAnswers == nil {
		c.coreAnswers = make(map[*nats.Conn]error)
	}
	c.coreAnswers[conn] = err
	if c.coreAnswerChanged != nil {
		close(c.coreAnswerChanged)
		c.coreAnswerChanged = nil
	}
}

func (c *Client) SlowConsumers() uint64 {
	return c.slowConsumers.Load()
}

type subscriptionRefusalText struct {
	subject, queue string
	taken, revoked bool
}

func readSubscriptionRefusal(err error) (subscriptionRefusalText, bool) {
	if !errors.Is(err, nats.ErrPermissionViolation) {
		return subscriptionRefusalText{}, false
	}
	match := subscriptionRefusal.FindStringSubmatch(err.Error())
	if match == nil {
		return subscriptionRefusalText{}, false
	}
	subject, unquoteErr := strconv.Unquote(match[1])
	if unquoteErr != nil {
		return subscriptionRefusalText{}, false
	}
	queue := ""
	if match[2] != "" {
		if queue, unquoteErr = strconv.Unquote(match[2]); unquoteErr != nil {
			return subscriptionRefusalText{}, false
		}
	}
	return subscriptionRefusalText{subject: subject, queue: queue, taken: match[3] != "", revoked: match[2] == "" && match[3] != ""}, true
}

var ErrSubscriptionHeld = errors.New("bus: client already holds a subscription of this transport")

var errStopped = errors.New("bus: client is stopped")

func (c *Client) stop() {
	c.closeOnce.Do(func() { close(c.stopCh) })
}

func (c *Client) stopped() bool {
	select {
	case <-c.stopCh:
		return true
	default:
		return false
	}
}

func (c *Client) Close() {
	forgetClient(c)
	c.subscriptionsMu.Lock()
	if c.stopMode == clientRunning {
		c.stopMode = clientClosed
	}
	c.subscriptionsMu.Unlock()
	c.stop()
	c.mu.Lock()
	if c.Conn != nil {
		c.noteConnection(c.Conn, false)
		markClosing(c.Conn)
		c.Conn.Close()
	}
	c.mu.Unlock()
	c.awaitKeeper()
}

func (c *Client) Drain(timeout time.Duration) error {
	clk := c.ownClock()
	deadline := clk.Now().Add(timeout)
	deliveriesDeadline := deadline.Add(-min(drainHookReserve, timeout*3/10))
	c.subscriptionsMu.Lock()
	if c.stopMode == clientRunning {
		c.stopMode = clientDraining
	}
	c.subscriptionsMu.Unlock()
	forgetClient(c)
	c.mu.Lock()
	c.stop()
	conn := c.Conn
	c.noteConnection(conn, false)
	markClosing(conn)
	c.drainedReconnects = conn.Stats().Reconnects
	c.mu.Unlock()
	defer c.awaitKeeper()
	defer conn.Close()
	if conn.IsReconnecting() {
		c.runDrainHooks(conn, deadline)
		return fmt.Errorf("drain NATS: %w", nats.ErrConnectionReconnecting)
	}
	if err := c.drainDeliveries(deliveriesDeadline); err != nil {
		c.runDrainHooks(conn, deadline)
		return err
	}
	c.runDrainHooks(conn, deadline)
	closed := conn.StatusChanged(nats.CLOSED)
	defer conn.RemoveStatusListener(closed)
	if err := conn.Drain(); err != nil {
		return err
	}
	expired := clk.NewTimer(deadline.Sub(clk.Now()))
	defer expired.Stop()
	select {
	case <-closed:
		return nil
	case <-expired.C():
		return fmt.Errorf("drain NATS: %w", context.DeadlineExceeded)
	}
}

const drainHookReserve = 3 * time.Second

const drainPace = 10 * time.Millisecond

func (c *Client) drainDeliveries(deadline time.Time) error {
	clk := c.ownClock()
	shareEnded := clk.NewTimer(deadline.Sub(clk.Now()))
	defer shareEnded.Stop()
	pace := time.NewTicker(drainPace)
	defer pace.Stop()
	waitUntil := func(done func() bool) error {
		for !done() {
			select {
			case <-shareEnded.C():
				return fmt.Errorf("drain NATS: %w", context.DeadlineExceeded)
			case <-pace.C:
			}
		}
		return nil
	}
	for {
		delivering := c.deliveringSubscriptions()
		if len(delivering) == 0 {
			return nil
		}
		for _, subscription := range delivering {
			if err := subscription.Drain(); err != nil {
				return err
			}
		}
		for _, subscription := range delivering {
			if err := waitUntil(func() bool { return !subscription.IsValid() }); err != nil {
				return err
			}
		}
	}
}

func (c *Client) deliveringSubscriptions() []*nats.Subscription {
	c.subscriptionsMu.Lock()
	defer c.subscriptionsMu.Unlock()
	var delivering []*nats.Subscription
	for subscription := range c.subscriptions {
		if subscription.active != nil && subscription.active.IsValid() {
			delivering = append(delivering, subscription.active)
		}
	}
	if len(delivering) == 0 && c.stopMode == clientDraining {
		c.stopMode = clientDrainCollected
	}
	return delivering
}

const reconnectRecheck = time.Second

func (c *Client) awaitConnChange(ctx context.Context, changed <-chan struct{}) error {
	recheck := c.ownClock().NewTimer(reconnectRecheck)
	defer recheck.Stop()
	select {
	case <-ctx.Done():
		return reconnectWaitEnded(ctx)
	case <-c.stopCh:
		return errStopped
	case <-changed:
	case <-recheck.C():
	}
	return nil
}

func (c *Client) ensureConnWithContext(ctx context.Context) error {
	for {
		c.mu.Lock()
		conn := c.Conn
		changed := c.connChangedLocked()
		c.mu.Unlock()
		var status nats.Status
		if conn != nil {
			var answered bool
			if status, answered = readWithin(ctx, conn.Status); !answered {
				return reconnectWaitEnded(ctx)
			}
		}
		if conn != nil && (status == nats.CONNECTED || status == nats.DRAINING_SUBS || status == nats.DRAINING_PUBS) {
			return nil
		}
		if c.stopped() {
			return errStopped
		}
		if conn != nil && status != nats.CLOSED {
			c.reconnectWaits.Add(1)
			if err := c.aroundReconnectWaitForTest(c.awaitConnChange)(ctx, changed); err != nil {
				return err
			}
			continue
		}

		nc, err := connectWithContext(ctx, newCallbackLines(c.log(), c.name), c.name, c.urls, allOf(c.connectionSettings, c.logins.recording), c.dialer, c.ownDialClock(), c.callbacks(), c.reconnectErrClock)
		if err != nil {
			return c.lostIfClosed(err, conn, true)
		}
		js, err := c.jetStreamOn(nc)
		if err != nil {
			nc.Close()
			return err
		}
		c.keepOperatorMade(nc)
		maxPayload, _ := readWithin(ctx, nc.MaxPayload)

		c.mu.Lock()
		if c.stopped() {
			c.mu.Unlock()
			nc.Close()
			return errStopped
		}
		if c.Conn != conn {
			c.mu.Unlock()
			c.discard(nc)
			c.log().Info("envoy nats discarded a second replacement connection", slog.String("name", c.name))
			continue
		}
		c.Conn = nc
		c.noteSeverable(nc)
		c.js = c.readsOwnRefusals(nc, js)
		c.markConnected(nc, true, maxPayload)
		c.markHooksDueLocked()
		c.connectionChangedLocked()
		c.mu.Unlock()
		followStatusWithin(ctx, nc)
		c.afterInstallForTest(nc)
		return nil
	}
}

func (c *Client) discard(nc *nats.Conn) {
	nc.SetClosedHandler(func(nc *nats.Conn) {
		c.heard.forget(nc)
		c.connFlagMu.Lock()
		defer c.connFlagMu.Unlock()
		delete(c.connReports, nc)
	})
	nc.SetDisconnectErrHandler(nil)
	nc.Close()
}

func (c *Client) UsesCoreTransport(topic string) bool {
	return c.publishPathOf(topic) == overCoreNATS
}

type publishPath uint8

const (
	overJetStream publishPath = iota
	overCoreNATS
	refusedUndeployed
)

func (p publishPath) String() string {
	switch p {
	case overJetStream:
		return "JetStream"
	case overCoreNATS:
		return "core NATS"
	case refusedUndeployed:
		return "refused, not deployed"
	}
	return fmt.Sprintf("publishPath(%d)", uint8(p))
}

var ErrSubjectNotDeployed = errors.New("nothing was sent: the deployed stream does not capture a topic this build stores")

func subjectNotDeployed(topic string) error {
	return fmt.Errorf("%w (stream %s, topic %s)", ErrSubjectNotDeployed, Stream, topic)
}

func (c *Client) UndeployedRefusal(ctx context.Context, topic string) error {
	if c.undeployedOnFreshRead(ctx, c.AskDeployedSubjects(), topic) {
		return subjectNotDeployed(topic)
	}
	return nil
}

func (c *Client) undeployedOnFreshRead(ctx context.Context, ask SubjectsAsk, topic string) bool {
	if c == nil || c.publishPathOf(topic) != refusedUndeployed {
		return false
	}
	read := c.subjectsReadSince(ctx, ask.seq)
	return read != nil && !subjectsCapture(read.subjects, topic)
}

func (c *Client) publishPathOf(topic string) publishPath {
	switch {
	case !strings.HasPrefix(topic, NotificationTopicPrefix):
		return overJetStream
	case RoleLane(topic):
		return overCoreNATS
	case c.DeployedStreamCaptures(topic):
		return overJetStream
	case StreamCaptures(topic):
		return refusedUndeployed
	default:
		return overCoreNATS
	}
}

func (c *Client) DeployedStreamCaptures(topic string) bool {
	if RoleLane(topic) {
		return false
	}
	if c != nil {
		if read := c.deployedSubjects.Load(); read != nil {
			return subjectsCapture(read.subjects, topic)
		}
	}
	return StreamCaptures(topic)
}

type SubjectsAsk struct {
	client *Client
	seq    uint64
}

func (c *Client) AskDeployedSubjects() SubjectsAsk {
	if c == nil {
		return SubjectsAsk{}
	}
	return SubjectsAsk{client: c, seq: c.subjectsReadSeq.Load()}
}

func (a SubjectsAsk) Uncaptured(ctx context.Context, topic string) bool {
	c := a.client
	if c.DeployedStreamCaptures(topic) {
		return false
	}
	if c == nil || !strings.HasPrefix(topic, NotificationTopicPrefix) || subjectsCapture(roleLaneSubjects, topic) {
		return true
	}
	if read := c.subjectsReadSince(ctx, a.seq); read != nil {
		return !subjectsCapture(read.subjects, topic)
	}
	return c.subjectsRefused.Load() && !c.DeployedStreamCaptures(topic)
}

func (c *Client) subjectsReadSince(ctx context.Context, asked uint64) *subjectsRead {
	for {
		if kept := c.deployedSubjects.Load(); kept != nil && kept.seq > asked {
			return kept
		}
		if c.subjectsRefused.Load() || ctx.Err() != nil {
			return nil
		}
		c.subjectsRereadMu.Lock()
		reading, seq := c.subjectsRereading, c.subjectsRereadSeq
		var gap time.Duration
		if reading == nil {
			conn := c.ConnectedConn()
			if conn == nil {
				c.subjectsRereadMu.Unlock()
				return nil
			}
			if gap = streamSubjectsRereadGap - c.rereadClock().Now().Sub(c.subjectsRereadAt); gap <= 0 {
				reading, seq = c.startRereadLocked(conn)
			}
		}
		c.subjectsRereadMu.Unlock()
		if reading == nil {
			wait := c.rereadClock().NewTimer(gap)
			select {
			case <-wait.C():
			case <-ctx.Done():
				wait.Stop()
				return nil
			}
			continue
		}
		select {
		case <-reading:
		case <-ctx.Done():
			return nil
		}
		if seq > asked {
			if kept := c.deployedSubjects.Load(); kept != nil && kept.seq > asked {
				return kept
			}
			return nil
		}
	}
}

func (c *Client) startRereadLocked(conn *nats.Conn) (chan struct{}, uint64) {
	reading := make(chan struct{})
	seq := c.subjectsReadSeq.Add(1)
	c.subjectsRereading, c.subjectsRereadSeq, c.subjectsRereadStarted = reading, seq, c.rereadClock().Now()
	go func() {
		conn.Status()
		c.readDeployedSubjectsAs(context.Background(), conn, c.subjectsRereadWait(), seq)
		c.subjectsRereadMu.Lock()
		c.subjectsRereading = nil
		c.subjectsRereadAt = c.rereadClock().Now()
		c.subjectsRereadMu.Unlock()
		close(reading)
	}()
	return reading, seq
}

func (c *Client) subjectsRereadWait() time.Duration {
	return cmp.Or(c.requestWait, firstStreamSubjectsRead)
}

func WithSubjectsRereadClock(c clock.Clock) ConnectOption {
	return clientOption(func(o *connectOpts) { o.subjectsRereadClock = c })
}

// WithStreamReadOverlapClock sets the clock of the delay after which another shared
// stream read can start while the preceding read remains unanswered.
// A nil clock keeps the real clock and the 250 ms overlap.
// Read timeouts remain on the clock set by WithClock.
func WithStreamReadOverlapClock(c clock.Clock) ConnectOption {
	return clientOption(func(o *connectOpts) { o.streamReadOverlapClock = c })
}

func (c *Client) ReachesNoSession(topic string) bool {
	return c.UsesCoreTransport(topic) && !strings.HasPrefix(topic, contracts.RoleTopicPrefix)
}

var ErrRefused = errors.New("refused")

type refusal string

func (r refusal) Error() string { return string(r) }

func (r refusal) Is(target error) bool { return target == ErrRefused }

var ErrTooLarge error = refusal("too large to publish whole")

var ErrInvalidSubject error = refusal("not a subject NATS accepts")

var ErrInvalidKey error = refusal("not a key nats.go accepts")

var ErrStreamFull = errors.New("stream " + Stream + " is full")

const (
	jsStreamStoreFailed = 10077
	maxBytesExceeded    = "maximum bytes exceeded"
)

// IsStreamFull reports whether JetStream refused a write because the stream reached its byte limit.
func IsStreamFull(err error) bool {
	var apiErr *nats.APIError
	return errors.Is(err, ErrStreamFull) ||
		errors.As(err, &apiErr) && apiErr.ErrorCode == jsStreamStoreFailed && apiErr.Description == maxBytesExceeded
}

func streamFull(err error) error {
	if IsStreamFull(err) && !errors.Is(err, ErrStreamFull) {
		return fmt.Errorf("%w: %w", ErrStreamFull, err)
	}
	return err
}

var ErrDuplicateInProcess = errors.New("a publish under the same message id is still in process")

// StreamDuplicateInProcess is the server's code for ErrDuplicateInProcess.
const StreamDuplicateInProcess = 10158

func duplicateInProcess(err error) error {
	var apiErr *nats.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode == StreamDuplicateInProcess {
		return fmt.Errorf("%w: %w", ErrDuplicateInProcess, err)
	}
	return err
}

func storedRefusal(err error) error {
	return duplicateInProcess(streamFull(err))
}

const maxSubjectBytes = 4<<10 - 64

func checkSubject(subject string) error {
	if len(subject) > maxSubjectBytes {
		return fmt.Errorf("%w: a subject of %d bytes, past %d", ErrTooLarge, len(subject), maxSubjectBytes)
	}
	if !validSubject(subject) {
		return fmt.Errorf("%w: %q", ErrInvalidSubject, subject)
	}
	return nil
}

func validSubject(subject string) bool {
	return subject != "" && subject[0] != '.' && subject[len(subject)-1] != '.' &&
		!strings.Contains(subject, "..") && !strings.ContainsAny(subject, " \t\r\n")
}

// ConcreteSubject reports whether subject is well formed and holds no wildcard. KeepOf takes no other
// subject as an origin. nats-server lets a client publish on a literal * or >, so the subject that a
// message arrived on can fail it.
func ConcreteSubject(subject string) bool {
	return validSubject(subject) && !strings.ContainsAny(subject, "*>")
}

// PublishBound is how long a publish waits for the server's acknowledgement before it answers that
// none came.
const PublishBound = 5 * time.Second

func (c *Client) Publish(item contracts.Envelope) error {
	ctx, cancel := clock.WithShownTimeout(c.ownClock(), context.Background(), PublishBound)
	defer cancel()
	return c.PublishWithin(ctx, item)
}

func (c *Client) PublishWithin(ctx context.Context, item contracts.Envelope) error {
	_, err := c.PublishReportingDuplicateWithin(ctx, item)
	return err
}

func (c *Client) PublishReportingDuplicate(item contracts.Envelope) (bool, error) {
	ctx, cancel := clock.WithShownTimeout(c.ownClock(), context.Background(), PublishBound)
	defer cancel()
	return c.PublishReportingDuplicateWithin(ctx, item)
}

func (c *Client) PublishReportingDuplicateWithin(ctx context.Context, item contracts.Envelope) (bool, error) {
	ack, err := c.PublishAckWithin(ctx, item)
	return ack.Duplicate, err
}

// StoredAck is a stream's acknowledgement of a publish. Bytes is what the message adds to a file
// stream's size, its subject and headers included; PublishStoredAck and its kin set it.
type StoredAck struct {
	Sequence        uint64
	Duplicate       bool
	Resent          bool
	Bytes           int
	copiedFileBytes int
}

func (c *Client) PublishStoredAck(ctx context.Context, subject string, item contracts.Envelope, msgID string) (StoredAck, error) {
	return c.publishStoredAck(ctx, subject, item, msgID, nil, nil, nil)
}

// PublishSessionCopy stores item on subject, a subject of one session's own, under msgID, and reports
// whether the stream already held it. It refuses a copy that leaves less than native.OriginHeaderRoomBytes
// free under the server's max payload.
func (c *Client) PublishSessionCopy(ctx context.Context, subject string, item contracts.Envelope, msgID string) (duplicate bool, err error) {
	if err := c.sessionCopyTooLarge(item, msgID, nil); err != nil {
		return false, err
	}
	if c.undeployedOnFreshRead(ctx, c.AskDeployedSubjects(), subject) {
		return false, subjectNotDeployed(subject)
	}
	ack, err := c.publishStoredEnvelope(ctx, subject, item, msgID, nil, nil, nil, native.OriginHeaderRoomBytes)
	return ack.Duplicate, err
}

// PublishFirstCopy stores item's first copy on subject under msgID. It refuses what FirstCopyTooLarge would,
// also under the limit of the connection that the copy goes out on.
func (c *Client) PublishFirstCopy(ctx context.Context, subject string, item contracts.Envelope, msgID string) (StoredAck, error) {
	if err := c.FirstCopyTooLarge(item, msgID, Keep{}); err != nil {
		return StoredAck{}, err
	}
	if c.undeployedOnFreshRead(ctx, c.AskDeployedSubjects(), subject) {
		return StoredAck{}, subjectNotDeployed(subject)
	}
	room := int64(0)
	if needsOriginRoom(item) {
		room = native.OriginHeaderRoomBytes
	}
	return c.publishStoredEnvelope(ctx, subject, item, msgID, nil, nil, nil, room)
}

func (c *Client) PublishStoredAckKeptFor(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep Keep) (StoredAck, error) {
	return c.publishStoredAck(ctx, subject, item, msgID, keep.WriterCopy, keep.header(), keep.OriginDropped)
}

func (c *Client) PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, stream, privateKey string, published func(string, bool, bool, int)) (uint64, error) {
	if c.undeployedOnFreshRead(ctx, c.AskDeployedSubjects(), item.Topic) {
		return 0, subjectNotDeployed(item.Topic)
	}
	header := nats.Header{nats.ExpectedStreamHdr: {stream}}
	ack, err := c.publishJetStreamAs(ctx, item.Topic, item, header, physicalMessageID(ForwardMsgID(privateKey, item.Topic)))
	if err != nil {
		return 0, err
	}
	if published != nil {
		published(item.Topic, ack.Duplicate, ack.Resent, ack.copiedFileBytes)
	}
	return ack.Sequence, nil
}

func (c *Client) publishStoredAck(ctx context.Context, subject string, item contracts.Envelope, msgID string, identity *KeptCopyIdentity, header nats.Header, originDropped func(contracts.Envelope)) (StoredAck, error) {
	if c.undeployedOnFreshRead(ctx, c.AskDeployedSubjects(), subject) {
		return StoredAck{}, subjectNotDeployed(subject)
	}
	return c.publishStoredEnvelope(ctx, subject, item, msgID, identity, header, originDropped, 0)
}

func (c *Client) publishStoredEnvelope(ctx context.Context, subject string, item contracts.Envelope, msgID string, identity *KeptCopyIdentity, header nats.Header, originDropped func(contracts.Envelope), room int64) (StoredAck, error) {
	if err := checkSubject(subject); err != nil {
		return StoredAck{}, err
	}
	header, err := c.envelopeHeader(subject, item, msgID, identity, header)
	if err != nil {
		return StoredAck{}, err
	}
	return c.publishStoredEnvelopeAs(ctx, subject, item, "", header, originDropped, room)
}

func (c *Client) publishStoredEnvelopeAs(ctx context.Context, subject string, item contracts.Envelope, msgID physicalMessageID, header nats.Header, originDropped func(contracts.Envelope), room int64) (StoredAck, error) {
	data, err := json.Marshal(item)
	if err != nil {
		return StoredAck{}, err
	}
	msg := &nats.Msg{Subject: subject, Data: data, Header: withMsgID(header, msgID)}
	if err := checkSubject(subject); err != nil {
		return StoredAck{}, err
	}
	if err := c.lineFits(msg, muxReply); err != nil {
		return StoredAck{}, err
	}
	if err := c.fitForward(msg, item, originDropped); err != nil {
		return StoredAck{}, err
	}
	ack, err := c.sendStoredWithin(ctx, msg, room)
	if err == nil {
		ack.Bytes = storedBytes(msg)
	}
	return ack, err
}

func storedBytes(msg *nats.Msg) int { return 34 + len(msg.Subject) + MessageBytes(msg) }

// StoredEnvelopeBytes is what item, stored on subject under msgID, adds to a file stream's size: the
// Bytes of its StoredAck, for a caller that counts it before it is published.
func (c *Client) StoredEnvelopeBytes(subject string, item contracts.Envelope, msgID string) (int, error) {
	header, err := c.envelopeHeader(subject, item, msgID, nil, nil)
	if err != nil {
		return 0, err
	}
	data, err := json.Marshal(item)
	if err != nil {
		return 0, err
	}
	return storedBytes(&nats.Msg{Subject: subject, Data: data, Header: header}), nil
}

func (c *Client) PublishStoredAs(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
	_, err := c.PublishStoredAck(ctx, subject, item, msgID)
	return err
}

func (c *Client) publishJetStream(ctx context.Context, subject string, item contracts.Envelope, header nats.Header, msgID string) (StoredAck, error) {
	if msgID == "" {
		msgID = StoredMsgID(item)
	}
	header, err := c.envelopeHeader(subject, item, msgID, nil, header)
	if err != nil {
		return StoredAck{}, err
	}
	return c.publishJetStreamAs(ctx, subject, item, header, "")
}

func (c *Client) publishJetStreamAs(ctx context.Context, subject string, item contracts.Envelope, header nats.Header, msgID physicalMessageID) (StoredAck, error) {
	data, err := json.Marshal(item)
	if err != nil {
		return StoredAck{}, err
	}
	msg := &nats.Msg{Subject: subject, Data: data, Header: withMsgID(header, msgID)}
	if err := ownTopicTooLarge(int64(len(data)), msg.Header, subject, c.payloadLimit()); err != nil {
		return StoredAck{}, err
	}
	if err := checkSubject(subject); err != nil {
		return StoredAck{}, err
	}
	if err := c.lineFits(msg, muxReply); err != nil {
		return StoredAck{}, err
	}
	ack, err := c.sendStoredWithin(ctx, msg, 0)
	if err == nil && header.Get(nats.ExpectedStreamHdr) == "ENVOY_CI_COPIES" {
		ack.copiedFileBytes = storedBytes(msg)
	}
	return ack, err
}

var ErrUnacknowledged = errors.New("the stream did not acknowledge the publish, so it may hold the message")

func storedBeside(err error) bool {
	ended := endedBesideUncertain(err)
	return ended != nil && sendUnanswered(ended)
}

func sendUnanswered(err error) bool {
	return errors.Is(err, ErrPublishUncertain) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		errors.Is(err, nats.ErrTimeout) || errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, nats.ErrDisconnected) ||
		errors.Is(err, nats.ErrInvalidJSAck) ||
		errors.Is(err, ErrRequestLostWithConnection) && !RequestUnsent(err)
}

// PublishUnanswered reports whether err leaves a publish without the stream's verdict: the stream
// did not answer, an earlier publish under the same message id is still in process, or nothing was
// sent because the connection was down, the client was stopped or the caller had ended. A repeat
// under that id can still succeed. Every other error counts as a refusal, though a repeat is not
// always refused too: a full stream can take one later.
func PublishUnanswered(err error) bool {
	return errors.Is(err, ErrUnacknowledged) || errors.Is(err, ErrDuplicateInProcess) || isNoStreamResponse(err) ||
		errors.Is(err, ErrReconnecting) || errors.Is(err, errStopped) || RequestUnsent(err) || writeFailed(err) || sendUnanswered(err)
}

func unacknowledged(err error, mayHold bool) error {
	if !mayHold {
		return err
	}
	return fmt.Errorf("%w: %w", ErrUnacknowledged, err)
}

var errHandleReplaced = errors.New("bus: the send's JetStream context is of a connection the client has replaced")

func (c *Client) sendStored(ctx context.Context, msg *nats.Msg, room int64) (StoredAck, error) {
	once := msg.Header.Get(nats.ExpectedLastSubjSeqHdr) != "" || msg.Header.Get(nats.MsgIdHdr) == ""
	definitely := func(ack *nats.PubAck, err error) (*nats.PubAck, error) {
		if !sendsSafelyTwice(msg) {
			return ack, err
		}
		return answeredDefinitely(ctx, c, ack, err, func(ctx context.Context, nc *nats.Conn) (*nats.PubAck, error) {
			return publishDefinitely(ctx, nc, msg)
		})
	}
	resent := false
	send := func() (*nats.PubAck, error) {
		c.mu.Lock()
		handleConn, js := c.Conn, c.js
		c.mu.Unlock()
		c.beforeStoredSendForTest(resent)
		out := &nats.Msg{Subject: msg.Subject, Data: msg.Data, Header: maps.Clone(msg.Header)}
		return refusedWhenArmed(c, handleConn, subjectIs(msg.Subject), func(sent *openPublish) (*nats.PubAck, error) {
			return RequestOnConnection(withOpenPublish(ctx, sent), c, func(bound context.Context) (*nats.PubAck, error) {
				if c.Connection() != handleConn {
					return nil, c.lostOrClosed(errHandleReplaced, true)
				}
				if room > 0 {
					limit, known := c.payloadLimitOf(handleConn)
					if !known || limit <= 0 {
						return nil, c.lostOrClosed(ErrReconnecting, true)
					}
					if err := tooLargeLeaving(room, int64(MessageBytes(out)), limit); err != nil {
						return nil, err
					}
				}
				sent.arm()
				return js.PublishMsg(out, nats.RetryAttempts(0), nats.Context(bound))
			})
		}, nil)
	}
	expected := msg.Header.Get(nats.ExpectedStreamHdr)
	if expected == "" {
		expected = Stream
	}
	willNotTake := func(ctx context.Context) bool {
		return streamWillNotTake(ctx, msg.Subject, c,
			func() (*nats.StreamInfo, error) {
				info, err := c.JS().StreamInfo(expected, nats.Context(ctx))
				eventline.APIError("Client.sendStored", "STREAM.INFO", err)
				return info, err
			},
			func(readCtx context.Context) (bool, error) {
				named := func(js nats.JetStreamContext, ctx context.Context) (bool, error) {
					name, err := js.StreamNameBySubject(msg.Subject, nats.Context(ctx))
					eventline.APIError("Client.sendStored", "STREAM.NAMES", err)
					if err != nil {
						return false, err
					}
					return name == expected, nil
				}
				listed, err := refusedBy(c, []string{jsAPI("STREAM.NAMES")}, func() (bool, error) { return named(c.JS(), readCtx) })
				return answeredDefinitely(readCtx, c, listed, err, func(ctx context.Context, nc *nats.Conn) (bool, error) {
					js, err := c.jetStreamOn(nc)
					if err != nil {
						return false, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
					}
					return named(js, ctx)
				})
			},
		)
	}
	live := false
	sentAgain := func() (*nats.PubAck, error) {
		return sentAgainWhileNoStream(ctx, func() (*nats.PubAck, error) {
			live = ctx.Err() == nil
			return send()
		}, willNotTake)
	}
	ack, err := sentAgain()
	first := err
	ack, err = definitely(ack, err)
	if errors.Is(err, ErrPublishDenied) {
		return StoredAck{}, unacknowledged(err, live && storedBeside(first))
	}
	mayHold := live && sendUnanswered(err)
	var lost *connectionLost
	replaced := errors.As(err, &lost) && lost.cause == errHandleReplaced
	resend, firstMayHold := false, false
	switch {
	case err == nil:
	case replaced, !once && errors.Is(err, nats.ErrConnectionClosed):
		c.beforeStoredResendForTest()
		if err := c.connForRequest(ctx); err != nil {
			return StoredAck{}, unacknowledged(err, mayHold)
		}
		resend = true
	case !once && !c.lossAtOnce && !LockHeld(ctx) && Reconnected(ctx, err):
		resend = true
	}
	if resend {
		if !nearEnd(ctx) {
			resent, firstMayHold = true, mayHold
			ack, err = sentAgain()
			again := err
			ack, err = definitely(ack, err)
			if errors.Is(err, ErrPublishDenied) {
				return StoredAck{}, unacknowledged(err, firstMayHold || live && storedBeside(again))
			}
			mayHold = mayHold || live && sendUnanswered(err)
		}
	}
	if err != nil {
		return StoredAck{}, unacknowledged(storedRefusal(c.refused(err, msg)), mayHold)
	}
	if msg.Header.Get(nats.ExpectedStreamHdr) != "" && (ack == nil || ack.Stream != expected || ack.Sequence == 0) {
		return StoredAck{}, fmt.Errorf("%w: missing %s stream sequence for %q", ErrUnacknowledged, expected, msg.Subject)
	}
	return StoredAck{Sequence: ack.Sequence, Duplicate: ack.Duplicate, Resent: resent && mayHold}, nil
}

var ErrCursorMoved = errors.New("the cursor moved under this write")

func (c *Client) PublishCursorAt(ctx context.Context, subject string, data []byte, expected uint64) (uint64, error) {
	ack, err := c.publishStoredRaw(ctx, subject, data, expectLastSubjectSequence(expected))
	if err != nil {
		if expected == 0 {
			err = ExpectedEmptyRefusal(Stream, subject, err)
		}
		return 0, cursorMoved(err)
	}
	return ack.Sequence, nil
}

func expectLastSubjectSequence(expected uint64) nats.Header {
	return nats.Header{nats.ExpectedLastSubjSeqHdr: []string{strconv.FormatUint(expected, 10)}}
}

// PublishRetained stores data on subject under the logical id msgID, which takes the same storage id
// as an envelope's: of a hand-off and a session's copy published under one id, the stream stores the first.
func (c *Client) PublishRetained(ctx context.Context, subject string, data []byte, msgID string) (StoredAck, error) {
	if err := checkSubject(subject); err != nil {
		return StoredAck{}, err
	}
	if !StreamCaptures(subject) {
		return StoredAck{}, fmt.Errorf("the notification stream does not capture %q", subject)
	}
	if c.undeployedOnFreshRead(ctx, c.AskDeployedSubjects(), subject) {
		return StoredAck{}, subjectNotDeployed(subject)
	}
	return c.publishStoredRaw(ctx, subject, data, msgIDHeader(c.storageID(messageStorageKind, msgID)))
}

func (c *Client) publishStoredRaw(ctx context.Context, subject string, data []byte, header nats.Header) (StoredAck, error) {
	if err := checkSubject(subject); err != nil {
		return StoredAck{}, err
	}
	msg := &nats.Msg{Subject: subject, Data: data, Header: header}
	if err := c.lineFits(msg, muxReply); err != nil {
		return StoredAck{}, err
	}
	if err := c.checkSend(msg); err != nil {
		return StoredAck{}, err
	}
	ctx, cancel := c.publishAcknowledgementClock.WithTimeout(ctx, PublishBound)
	defer cancel()
	if err := c.connForRequest(ctx); err != nil {
		return StoredAck{}, err
	}
	msg.Data = bytes.Clone(data)
	return c.sendStored(ctx, msg, 0)
}

func (c *Client) sendStoredWithin(ctx context.Context, msg *nats.Msg, room int64) (StoredAck, error) {
	ctx, cancel := c.publishAcknowledgementClock.WithTimeout(ctx, PublishBound)
	defer cancel()
	if err := c.connForRequest(ctx); err != nil {
		return StoredAck{}, err
	}
	return c.sendStored(ctx, msg, room)
}

func cursorMoved(err error) error {
	if preconditionLost(err) {
		return fmt.Errorf("%w: %w", ErrCursorMoved, err)
	}
	return err
}

func preconditionLost(err error) bool {
	return IsCASConflict(err) && !errors.Is(err, ErrUnacknowledged)
}

func (c *Client) PublishCoreContext(ctx context.Context, subject string, item contracts.Envelope) error {
	if err := checkSubject(subject); err != nil {
		return err
	}
	data, err := json.Marshal(item)
	if err != nil {
		return err
	}
	msg := &nats.Msg{Subject: subject, Data: data}
	if err := c.lineFits(msg, noReply); err != nil {
		return err
	}
	if err := c.checkSend(msg); err != nil {
		return err
	}
	ctx, cancel := clock.WithShownTimeout(c.ownClock(), ctx, PublishBound)
	defer cancel()
	if err := c.ensureConnWithContext(ctx); err != nil {
		return err
	}
	conn := c.Connection()
	sent := openPublishOn(conn, subjectIs(subject))
	err = outcomeBeside(sent, c.publishConfirmed(withOpenPublish(ctx, sent), conn, msg, conn.PublishMsg))
	sent.close()
	if err == nil || errors.Is(err, ErrPublishUnconfirmed) {
		return err
	}
	var flush flushFailed
	return c.lostIfClosed(err, conn, !errors.As(err, &flush))
}

func ForwardMsgID(key, subject string) string {
	return key + ":" + subject
}

type MsgKey struct{ key string }

func (k MsgKey) String() string { return k.key }

// MsgIDKey is the base of an envelope's key-derived message identities and the listener's delivery
// records: the dedupe key itself for a publisher-owned key and for the Legion daemon's legion-
// family, followed by '#' and a digest of the summary and payload for a daemon outbox key,
// ProgramKeyPrefix followed by the topic, a space, which no subject holds, and the dedupe key for a
// program's message, whatever form its key has, and CallerKeyPrefix followed by the dedupe key for
// every other key.
func MsgIDKey(item contracts.Envelope) MsgKey {
	if item.Source == contracts.ProgramSource {
		return MsgKey{key: contracts.ProgramKeyPrefix + item.Topic + " " + item.DedupeKey}
	}
	if contracts.IsLegionOutboxKey(item.DedupeKey) {
		content := strconv.AppendInt(make([]byte, 0, 21+len(item.PayloadSummary)+len(item.Payload)), int64(len(item.PayloadSummary)), 10)
		content = append(content, ':')
		content = append(content, item.PayloadSummary...)
		content = append(content, item.Payload...)
		sum := sha256.Sum256(content)
		return MsgKey{key: item.DedupeKey + "#" + hex.EncodeToString(sum[:])}
	}
	if contracts.IsLegionDaemonKey(item.DedupeKey) || contracts.PublisherOwnsKey(item) {
		return MsgKey{key: item.DedupeKey}
	}
	return MsgKey{key: contracts.CallerKeyPrefix + item.DedupeKey}
}

// KeyedMsgID is the logical publication identity of item on subject, derived from item's key.
func KeyedMsgID(item contracts.Envelope, subject string) string {
	return ForwardMsgID(MsgIDKey(item).String(), subject)
}

func KeyNamesTheMessage(item contracts.Envelope) bool {
	return contracts.DedupeKeyNamesTheUpstreamEvent(item) || contracts.IsLegionOutboxKey(item.DedupeKey)
}

func KeptMsgID(dedupeKey, role string) string {
	return ForwardMsgID(dedupeKey, KeptRoleSubject(role))
}

func StoredMsgID(item contracts.Envelope) string {
	if strings.HasPrefix(item.Topic, ExceptionTopicPrefix) {
		return ""
	}
	if KeyNamesTheMessage(item) {
		return KeyedMsgID(item, item.Topic)
	}
	if strings.TrimSpace(item.EventID) == "" {
		return ""
	}
	return ForwardMsgID(item.EventID, item.Topic)
}

var ErrNoForwardMsgID error = refusal("a forward without a " + nats.MsgIdHdr)

var ErrForwardNotStored = errors.New("bus: the stream did not acknowledge storing the forward")

func (c *Client) StartRequestStoredTo(subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep Keep) (*PendingForward, error) {
	ctx, cancel := context.WithTimeoutCause(context.Background(), timeout, nats.ErrTimeout)
	defer cancel()
	forward, err := c.startStoredForward(ctx, subject, item, msgID, keep)
	if err != nil {
		return nil, err
	}
	forward.deadline, _ = ctx.Deadline()
	return forward, nil
}

func (c *Client) StartRequestStoredWithin(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep Keep) (*PendingForward, error) {
	forward, err := c.startStoredForward(ctx, subject, item, msgID, keep)
	if err != nil {
		return nil, err
	}
	forward.ctx = ctx
	return forward, nil
}

func (c *Client) startStoredForward(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep Keep) (*PendingForward, error) {
	if msgID == "" {
		return nil, fmt.Errorf("%w: to %q", ErrNoForwardMsgID, subject)
	}
	if err := checkSubject(subject); err != nil {
		return nil, err
	}
	data, err := json.Marshal(item)
	if err != nil {
		return nil, err
	}
	header, err := c.envelopeHeader(subject, item, msgID, keep.WriterCopy, keep.header())
	if err != nil {
		return nil, err
	}
	forward := &nats.Msg{Subject: subject, Data: data, Header: header}
	if err := c.lineFits(forward, inboxReply); err != nil {
		return nil, err
	}
	if err := c.fitForward(forward, item, keep.OriginDropped); err != nil {
		return nil, err
	}
	if err := c.connForRequest(ctx); err != nil {
		return nil, err
	}
	watch, err := c.watchConnectionWithin(ctx)
	if err != nil {
		return nil, err
	}
	conn := watch.conn
	sent := openPublishOn(conn, subjectIs(subject))
	requestCtx, stopWatching := watch.bound(withOpenPublish(ctx, sent))
	defer stopWatching()
	forward.Reply = conn.NewInbox()
	replies, subscribed, err := subscribedWithin(requestCtx, func() (*nats.Subscription, error) { return conn.SubscribeSync(forward.Reply) })
	if !subscribed {
		sent.close()
		return nil, c.endedBeforeSend(ctx, conn, subject)
	}
	if err != nil {
		sent.close()
		return nil, c.refusedAtSend(subject, err)
	}
	err = c.publishConfirmedOn(ctx, requestCtx, watch, forward)
	pending := &PendingForward{client: c, msg: forward, sent: sent, replies: replies, watch: watch, unconfirmed: err}
	if err != nil && !errors.Is(err, ErrPublishUnconfirmed) {
		if queued, _, pendingErr := replies.Pending(); pendingErr == nil && queued > 0 {
			return pending, nil
		}
		err = outcomeBeside(sent, err)
		sent.close()
		endReplies(replies)
		return nil, err
	}
	return pending, nil
}

// PendingForward is a forward on its way to the stream, whose acknowledgement Wait reads. A refusal of
// the forward's subject on its connection while it waits makes its outcome uncertain; a forward that is
// safe to send twice (sendsSafelyTwice) then gets its definite answer from a connection of its own: the
// stream's acknowledgement or the repeat's refusal, while any other stream error there answers for the
// repeat alone and keeps the outcome uncertain. A loss of the connection that ends the wait first keeps
// the uncertain outcome beside ErrRequestLostWithConnection.
type PendingForward struct {
	client      *Client
	msg         *nats.Msg
	sent        *openPublish
	replies     *nats.Subscription
	watch       connWatch
	ctx         context.Context
	deadline    time.Time
	unconfirmed error
}

func (f *PendingForward) Wait() (StoredAck, error) {
	defer endReplies(f.replies)
	defer f.sent.close()
	deadlineCtx := f.ctx
	if deadlineCtx == nil {
		var cancel context.CancelFunc
		deadlineCtx, cancel = context.WithDeadline(context.Background(), f.deadline)
		defer cancel()
	}
	bounded, stop := f.watch.bound(deadlineCtx)
	defer stop()
	f.client.forwardWaitBoundForTest(bounded)
	replyCtx, stopHearing := context.WithCancel(bounded)
	defer stopHearing()
	go func() {
		select {
		case <-f.sent.heardRefusal():
			stopHearing()
		case <-replyCtx.Done():
		}
	}()
	waitCtx := replyCtx
	var definite <-chan forwardAnswer
	stopDefinite := context.CancelFunc(func() {})
	defer func() { stopDefinite() }()
	for {
		response, err := f.replies.NextMsgWithContext(waitCtx)
		if err != nil && !errors.Is(err, nats.ErrNoResponders) {
			if definite != nil {
				if response, err = readyReply(f.replies); response == nil && err == nil {
					f.client.beforeForwardRepeatTakenForTest(func() bool { return len(definite) > 0 })
					got := <-definite
					if response, err = readyReply(f.replies); response == nil && err == nil {
						return got.ack, got.err
					}
					again := make(chan forwardAnswer, 1)
					again <- got
					definite = again
				}
			} else if heard := f.sent.uncertain(); heard != nil && bounded.Err() == nil {
				if response, err = readyReply(f.replies); response == nil && err == nil {
					var answered context.CancelFunc
					waitCtx, answered = context.WithCancel(bounded)
					definite, stopDefinite = askBeside(deadlineCtx, func(ctx context.Context) forwardAnswer {
						defer answered()
						ack, err := f.definitely(ctx, heard)
						return forwardAnswer{ack: ack, err: err}
					})
					continue
				}
			} else if named, lost := f.watch.lossOf(deadlineCtx, bounded, err); lost {
				if response, err = readyReply(f.replies); response == nil && err == nil {
					return StoredAck{}, outcomeBeside(f.sent, named)
				}
			} else if deadlineCtx.Err() != nil || errors.Is(err, nats.ErrTimeout) {
				if response, err = readyReply(f.replies); response == nil && err == nil {
					break
				}
			}
		}
		if err != nil {
			if errors.Is(err, nats.ErrNoResponders) {
				return StoredAck{}, fmt.Errorf("%w: %w", ErrForwardNotStored, err)
			}
			return StoredAck{}, err
		}
		ack, ok := readPublishAcknowledgement(response.Data)
		if !ok {
			if ack.Stream != "" && ack.Duplicate {
				return StoredAck{}, fmt.Errorf("%w: %w", ErrForwardNotStored, ErrDuplicateWithoutSequence)
			}
			continue
		}
		if ack.Error != nil {
			return StoredAck{}, fmt.Errorf("%w: %w", ErrForwardNotStored, duplicateInProcess(ack.Error))
		}
		return StoredAck{Sequence: ack.Seq, Duplicate: ack.Duplicate}, nil
	}
	if heard := f.sent.uncertain(); heard != nil {
		return StoredAck{}, fmt.Errorf("%w: %w", ErrForwardNotStored, heard)
	}
	if f.unconfirmed != nil {
		return StoredAck{}, fmt.Errorf("%w: %w", ErrForwardNotStored, f.unconfirmed)
	}
	return StoredAck{}, ErrForwardNotStored
}

type forwardAnswer struct {
	ack StoredAck
	err error
}

func (f *PendingForward) definitely(ctx context.Context, heard error) (StoredAck, error) {
	if !sendsSafelyTwice(f.msg) {
		return StoredAck{}, fmt.Errorf("%w: %w", ErrForwardNotStored, heard)
	}
	response, err := answeredDefinitely(ctx, f.client, nil, heard, func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
		return askDefinitely(ctx, nc, f.msg, nil)
	})
	if err != nil {
		return StoredAck{}, fmt.Errorf("%w: %w", ErrForwardNotStored, err)
	}
	ack, ok := readPublishAcknowledgement(response.Data)
	switch {
	case !ok && ack.Stream != "" && ack.Duplicate:
		return StoredAck{}, fmt.Errorf("%w: %w", ErrForwardNotStored, ErrDuplicateWithoutSequence)
	case !ok:
		return StoredAck{}, fmt.Errorf("%w: %w", ErrForwardNotStored, heard)
	case ack.Error != nil:
		return StoredAck{}, fmt.Errorf("%w: %w", ErrForwardNotStored, duplicateInProcess(ack.Error))
	}
	return StoredAck{Sequence: ack.Seq, Duplicate: ack.Duplicate}, nil
}

var ErrDuplicateWithoutSequence = errors.New("the stream acknowledged a duplicate with no sequence")

type publishAcknowledgement struct {
	Stream    string         `json:"stream"`
	Seq       uint64         `json:"seq"`
	Duplicate bool           `json:"duplicate"`
	Error     *nats.APIError `json:"error"`
}

func readPublishAcknowledgement(data []byte) (publishAcknowledgement, bool) {
	var ack publishAcknowledgement
	if json.Unmarshal(data, &ack) != nil {
		return publishAcknowledgement{}, false
	}
	return ack, ack.Error != nil || (ack.Stream != "" && ack.Seq > 0)
}

// SourceCheckEnabled reports whether this client's listener checks publisher sources and topics.
func (c *Client) SourceCheckEnabled() bool {
	return c != nil && c.sourceCheck
}
