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
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/natscred"
)

// ConnectOption configures a client: Connect and ConnectOwningStream take every one. Dial takes
// only the DialOptions among them.
type ConnectOption interface{ apply(*connectOpts) }

// DialOption is a ConnectOption Dial honours too: WithCredential, WithConnectInBackground,
// WithSilentCutDetection, WithSilentCutPingInterval, WithPromptReconnect, WithWriteDeadline,
// WithInboxPrefix, WithLogger, WithReconnectErrClock, WithClock, WithDialClock, WithReconnectWait
// and WithRedialWait. Dial's name and environment are its parameters, so WithName and
// WithEnvironment are not DialOptions, and neither are WithoutReconnect or the options of a
// client's JetStream (WithReplicas, WithPublishAcknowledgementClock).
type DialOption func(*connectOpts)

func (o DialOption) apply(opts *connectOpts) { o(opts) }

type clientOption func(*connectOpts)

func (o clientOption) apply(opts *connectOpts) { o(opts) }

type connectOpts struct {
	name                        string
	replicas                    int
	streamMaxBytes              int64
	streamMessageTTL            bool
	interestRetention           bool
	retentionDurable            bool
	keepInterval                time.Duration
	keepClock                   clock.Clock
	pullClock                   clock.Clock
	subjectsRereadClock         clock.Clock
	keptBuckets                 []string
	copiedBucketNoGrantBackoff  time.Duration
	publishAcknowledgementClock AcknowledgementClock
	reconnectErrClock           func() time.Time
	windowClock                 clock.Clock
	environment                 func(string) (string, bool)
	streamSubjectsRefresh       time.Duration
	reconnectWaitTick           func()
	lifeEndGate                 func()
	jetStreamWatchTaken         func()
	watchRead                   func(read func() connWatch) connWatch
	beforeStoredSend            func(resend bool)
	beforeRequestSend           func()
	beforeRequestFlush          func()
	beforeRequestWait           func(loss <-chan struct{})
	beforeCoreSendFlush         func()
	afterCoreSendFlush          func()
	signalledRecordRead         func(found error)
	afterPublishTransport       func(topic string, jetStream bool)
	requestExpiry               func(deadline time.Time) (expired <-chan time.Time, flushSettled func())
	background                  bool
	silentCutDetection          bool
	silentCutPingInterval       time.Duration
	promptReconnect             bool
	consumerNames               consumernames.Mode
	redialWait                  func(pass int, wait time.Duration) time.Duration
	writeDeadline               time.Duration
	inboxPrefix                 string
	remoteNATSAuthorized        bool
	streamMessageReads          bool
	withoutStreamSubjects       bool
	maxPayloadCap               int64
	publishRefusalsUnlogged     bool
	lossAtOnce                  bool
	withoutReconnect            bool
	credential                  nats.Option
	keeper                      natscred.Keeper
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
	sendCheck                   sendCheck
	closedHook                  func()
	closeSettleBound            time.Duration
	clock                       clock.Clock
	dialClock                   clock.Clock
	reconnectWait               time.Duration
	requestWait                 time.Duration
	requestTimeout              time.Duration
	requestEnded                func(ctx context.Context, took time.Duration, timedOut bool)
	connectedVersion            func(context.Context, *nats.Conn) (string, error)
}

func (o connectOpts) connectionSettings(credential nats.Option) nats.Option {
	settings := []nats.Option{credential}
	if o.withoutReconnect {
		settings = append(settings, nats.NoReconnect())
	}
	if o.silentCutDetection {
		settings = append(settings, detectSilentCuts(o.silentCutPingInterval))
	}
	if o.promptReconnect {
		settings = append(settings, promptRedial(o.redialWait))
	}
	if o.writeDeadline > 0 {
		settings = append(settings, nats.FlusherTimeout(o.writeDeadline))
	}
	if o.inboxPrefix != "" {
		settings = append(settings, nats.CustomInboxPrefix(o.inboxPrefix))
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
	opts := connectOpts{name: "envoy", replicas: 1, keepInterval: defaultKeepInterval, keepClock: clock.Real(), publishAcknowledgementClock: wallClock{}, environment: os.LookupEnv, streamSubjectsRefresh: streamSubjectsRefresh, startClock: clock.Real()}
	for _, o := range options {
		o.apply(&opts)
	}
	opts.logger = cmp.Or(opts.logger, followsDefault)
	opts.clock = cmp.Or(opts.clock, clock.Real())
	opts.dialClock = cmp.Or(opts.dialClock, clock.Real())
	return opts
}

var connectionBuild = buildversion.ConnectionBuild

// PrivacyRequiredSuffix is natsgrant.PrivacyRequiredSuffix, spelled here because natsgrant imports
// this package and this one cannot import it back; natsgrant's tests hold the two equal. The auth
// service admits a listener on a hub with private projects only when its client name ends with
// it, so connectionName keeps it last.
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

// WithInterestRetention sets the retention the client's retention steps switch the stream to:
// interest when enabled, once this generation's retention durable exists (switchRetention); the
// default leaves the deployed retention as it is. It acts only in a client that makes those steps
// (HoldRetention). An operator sets it only after every consumer of the stream runs a build that
// supports interest retention (packages/envoy/deploy/README.md, ENVOY_NOTIFICATIONS_RETENTION).
func WithInterestRetention(enabled bool) ConnectOption {
	return clientOption(func(o *connectOpts) { o.interestRetention = enabled })
}

// WithStreamMessageTTL lets a stream owner enable per-message TTL on ENVOY_NOTIFICATIONS.
// False preserves the deployed capability because NATS cannot disable it in place.
func WithStreamMessageTTL(enabled bool) ConnectOption {
	return clientOption(func(o *connectOpts) { o.streamMessageTTL = enabled })
}

func withRetentionDurable() ConnectOption {
	return clientOption(func(o *connectOpts) { o.retentionDurable = true })
}

// AcknowledgementClock supplies deadline contexts for publish windows and stored publishes.
type AcknowledgementClock interface {
	WithTimeout(context.Context, time.Duration) (context.Context, context.CancelFunc)
}

type wallClock struct{}

func (wallClock) WithTimeout(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, timeout)
}

// WithPublishAcknowledgementClock overrides the clock that bounds stored publishes and the
// waits for a stream acknowledgement in a publish window.
func WithPublishAcknowledgementClock(clock AcknowledgementClock) ConnectOption {
	return clientOption(func(o *connectOpts) { o.publishAcknowledgementClock = clock })
}

// WithReconnectErrClock overrides the clock the bus reads for the time-based parts of its
// reconnect reporting: the throttle of the warning a failed reconnect attempt logs
// (reconnectErrThrottle) and the stall HookStall reports; and for the shared backoff on a
// bucket request the server refused under the client's grant. nil, the default, is time.Now.
func WithReconnectErrClock(now func() time.Time) DialOption {
	return func(o *connectOpts) { o.reconnectErrClock = now }
}

// WithWindowClock sets the clock a publish window reads its deadline against before each send
// (expired, pinToSend), times its first send's wait for a connection on, and runs its probe's flush
// timeout on (WindowUntil, window.Probe), so a test whose window deadline is a hold's on a
// clocktest.Fake can move the window without moving its acknowledgement waits. A Request's
// pre-send read stops at either the window's deadline on this clock or the request's pre-send
// bound on the real clock. Confirmed core publishes also run their flush on this clock, within
// their caller's context. Nil, the default, is the real clock.
func WithWindowClock(c clock.Clock) ConnectOption {
	return clientOption(func(o *connectOpts) { o.windowClock = c })
}

// WithReplicas sets the deployment's replica count, ReplicasEnvVar, for the stream
// ConnectOwningStream ensures (default 1): the count the stream is created at, and the count a
// deployed stream with fewer copies is raised to, at the start (ensureStreamWithConfig) and by the
// client's keeper after it (keepStream). A start never writes fewer copies than it read, but a
// concurrent start with a lower count can put back the copies it read, until the keeper raises
// them again a period later: the count holds only while every program of the deployment carries it.
func WithReplicas(n int) ConnectOption {
	return clientOption(func(o *connectOpts) { o.replicas = n })
}

// WithStreamSubjectsRefresh replaces streamSubjectsRefresh for one client, so a test can see the
// client read the deployed subjects again without waiting a minute, or hold that read off for the
// whole of a window in which it counts what the client's connection sends. It is exported for the
// tests of the programs that connect through this package, as WithKeepInterval is: no deployment
// sets it, and no caller outside a test may.
func WithStreamSubjectsRefresh(every time.Duration) ConnectOption {
	return clientOption(func(o *connectOpts) { o.streamSubjectsRefresh = every })
}

// WithAfterPublishTransport runs after once PublishTakesJetStream has decided a publish's
// transport, with the topic and the decision, on the caller's goroutine, so a test can land a read
// of the deployed subjects between a caller's one decision and the send it makes on it
// (PublishAckOn), which nothing else lets it time. It is exported for the tests of the programs
// that connect through this package, as WithStreamSubjectsRefresh is: no deployment sets it, and no
// caller outside a test may.
func WithAfterPublishTransport(after func(topic string, jetStream bool)) ConnectOption {
	return clientOption(func(o *connectOpts) { o.afterPublishTransport = after })
}

// WithStreamMaxBytes sets the deployment's byte limit, StreamMaxBytesEnvVar, for the stream
// ConnectOwningStream ensures: the stream's MaxBytes at create, and the limit a deployed stream with
// a smaller one or none is raised to, at the start (ensureStreamWithConfig) and by the client's
// keeper after it (keepStream). Neither ever lowers a deployed limit, so an operator's raise of a
// full stream stands and programs with different limits leave the largest; lowering one is an
// operator step once every program's setting is lowered. A full stream refuses a new publish
// (ErrStreamFull) and drops no stored message to make room. Size the limit above the peak
// retained bytes. 0, the default, creates a stream with no byte limit and keeps a deployed limit.
func WithStreamMaxBytes(n int64) ConnectOption {
	return clientOption(func(o *connectOpts) { o.streamMaxBytes = n })
}

// WithKeptBuckets names the KV buckets this program opens with EnsureKeyValue at the deployment's
// replica count, which the keeper of a ConnectOwningStream client raises back to WithReplicas'
// count each period (keep). Each name must be a bucket the program's NATS grant covers: the
// keeper reads and updates each one's stream. A named bucket that does not exist yet is skipped
// until the program creates it. A Connect client runs no keeper: a bucket it names only shares
// the reading of a refused request of the bucket (bucket_grant.go), as ConnectPrivateProjects'
// does.
func WithKeptBuckets(buckets ...string) ConnectOption {
	return clientOption(func(o *connectOpts) { o.keptBuckets = buckets })
}

// WithEnvironment names where a connect reads ENVOY_ALLOW_REMOTE_NATS (AllowRemoteEnvVar),
// ENVOY_NATS_SOCKS5_PROXY (SOCKS5ProxyEnvVar), NATS_NKEY_SEED_FILE and NATS_NKEY_SEED, in place of
// the process environment (os.LookupEnv): envoy-dispatch hands it the lookup over its settings
// table, which lists all four. Dial takes the same lookup as its environment parameter, and not
// this option.
func WithEnvironment(lookup func(string) (string, bool)) ConnectOption {
	return clientOption(func(o *connectOpts) { o.environment = lookup })
}

// WithName names the client, in place of "envoy": the name, with this binary's build after it or
// before its trailing PrivacyRequiredSuffix (connectionName), that the NATS server's connection
// listings (its /connz endpoint, `nats server report connections`, $SYS.REQ.SERVER.PING.CONNZ)
// show for the connection the client dials first and for each one it dials to replace a closed
// one, and the name field of the client's lifecycle log lines (`envoy nats disconnected`, `envoy
// nats recovery attempt` and the rest). Dial takes its name as a parameter, and not this option.
func WithName(name string) ConnectOption {
	return clientOption(func(o *connectOpts) { o.name = name })
}

// WithConsumerNames sets how the client's session consumers are named, the process's setting
// read once at its start (consumernames.ModeFromEnv): consumernames.ModeFixed, the default, runs
// SessionConsumers as it ran before the setting, with each session's fixed name s-<session id>;
// consumernames.ModeFresh runs them on a selection record (session_fresh.go). A reconnect never
// changes it.
func WithConsumerNames(mode consumernames.Mode) ConnectOption {
	return clientOption(func(o *connectOpts) { o.consumerNames = mode })
}

// WithLogger names the logger the client writes its lines to: its connections' lifecycle
// (`envoy nats connected`, `envoy nats disconnected`, the throttled reconnect failure), its
// recovery and reconnect hooks, its keeper's passes, its stream's ensure, the bucket calls made on
// its connection (EnsureKeyValue, SetKeyValueMaxAge, OpenKeyValue and WrapKeyValue find it through
// the connection, loggerOwning) and ConnectRoleLane's fall back to the machine's queue group.
// Without it the client writes where slog.Default() points as each line is written
// (followsDefault), as it did before it took a logger. No program passes one today, so every
// program logs as it did; a test passes a logger over a handler of its own, so it reads the lines
// of its own client alone and can run beside other tests. Dial honours it too, for its connection's
// lifecycle lines: a connection Dial returns is no client's, so a bucket call made on it writes where
// slog.Default() points.
func WithLogger(logger *slog.Logger) DialOption {
	return func(o *connectOpts) { o.logger = logger }
}

// WithConnectInBackground has the constructor (Connect, ConnectOwningStream, Dial) return without
// waiting for NATS. A configuration error is still returned before any dial: an unusable nkey seed,
// a server ENVOY_ALLOW_REMOTE_NATS does not allow, an unusable SOCKS5 setting. A server that does
// not answer, or refuses the credential, is not an error: the client is returned with a connection
// nats.go has yet to connect, which nats.go then connects in place, retrying forever as it does a
// reconnect (connectInBackground). A refusal of the credential is logged at ERROR at most once a
// minute and retried, never given up on. Until that first connection Connected reports false, a
// publish waits for it within its own deadline and then fails as one does while reconnecting, a
// core subscription is sent once it connects, and a JetStream subscription's bind fails while its
// registration stays, so the first connection binds it. Only nats.go dials before then: the
// constructor's connection is never closed, so nothing replaces it (ensureConnWithContext). The
// first connection is a connection event, as a reconnect is (onConnect): the JetStream
// subscription is bound and the reconnect hooks run, and the client's first hook does then what
// the constructor of a client that waits does at connect: an owning client (ConnectOwningStream)
// ensures the stream (ensureStreamOn, run again at every later connection event, as for any owning
// client), and any other reads the deployed stream's subjects (readDeployedSubjectsUntilRead).
//
// envoy-dispatch's server takes it for each of its clients, so a bus that is down when it boots
// leaves it serving everything that does not need the bus, and connected once the bus answers.
func WithConnectInBackground() DialOption {
	return func(o *connectOpts) { o.background = true }
}

// WithSilentCutDetection makes each connection the client opens declare itself lost when the
// server stops answering its pings. With its default pings (detectSilentCuts), this takes two to
// three seconds, where nats.go's defaults take four to six minutes. A server that goes away
// cleanly closes the socket, which the client sees at once. A server whose packets are dropped
// (a partition, a node that vanished) closes nothing, and only the client's own pings notice.
// envoy-dispatch's server takes it for each of its clients, so its /healthz reports a cut bus
// within seconds of the cut.
func WithSilentCutDetection() DialOption {
	return func(o *connectOpts) { o.silentCutDetection = true }
}

// WithSilentCutPingInterval sets the interval between the pings of WithSilentCutDetection.
// If silent-cut detection is off, this option has no effect. A non-positive interval keeps the
// default. No deployment sets this option. It is for a test build of the listener.
func WithSilentCutPingInterval(interval time.Duration) DialOption {
	return func(o *connectOpts) { o.silentCutPingInterval = interval }
}

// WithPromptReconnect has every connection the client makes redial at once after a cut, within a
// jitter of 50 ms where every other client waits a second, and back off while the hub stays away
// or refuses it: each later wait is drawn anew between half and all of a bound that starts at
// 250 ms and doubles with each redial up to 2 s, and the next outage starts at once again
// (promptRedialWait). It is for the one client a hub's other clients wait on: the NATS auth
// service (internal/cipher/natscallout), which is itself a client of the hub it admits
// connections to, so a restart drops its connection too and every client that comes back before
// it is refused until it returns. So the cap is short: it bounds each wait at 2 s, whatever the
// outage's length, and a dial follows each wait; that dial, like one already in flight when the
// hub returns, takes its own time, up to its 5 s timeout when it hangs (connectTimeout). The
// backoff is for a hub that refuses the service's own user, as one whose auth_callout does not
// list it yet does: redialling within 50 ms each time, a replica connected to it 35 times a second
// for as long as it refused (1,055 times in 30 s against an in-process nats-server 2.15.1); with
// the backoff it connects 24 times in its first 30 s and at most once in any second after its
// first, for one URL (each wait is followed by a dial of every URL of the pool), which for two
// replicas is nothing to the hub. The jitter keeps two replicas from dialling in the same instant.
func WithPromptReconnect() DialOption {
	return func(o *connectOpts) { o.promptReconnect = true }
}

// WithRedialWait gives take each wait drawn by WithPromptReconnect on every connection, along
// with the pass it was drawn for. The connection waits for the duration take returns instead.
// Without WithPromptReconnect it changes nothing, and a nil take keeps the drawn waits. The
// order of the two options does not matter.
//
// Like WithReconnectWait, this is exported for tests of programs that dial through this package.
// No deployment sets it. Tests check the drawn waits handed to take, not how long a redial took.
func WithRedialWait(take func(pass int, wait time.Duration) time.Duration) DialOption {
	return func(o *connectOpts) { o.redialWait = take }
}

// WithWriteDeadline has every connection the client makes, the first and each one it dials to
// replace a closed one, give each write to its socket at most d (nats.go's FlusherTimeout, which
// sets the socket's write deadline before each write: timeoutWriter, nats.go v1.55.0). A write
// holds nats.go's connection lock until it ends, and so does every call that waits for that lock
// meanwhile: Close, and the ping timer that would notice a silent cut. Without this option a write
// to a socket that takes no byte holds the lock for nats.go's default of a minute
// (DefaultFlusherTimeout). The cost: a write the socket has not taken whole within d fails, since
// each Write has one fixed deadline and the bytes the socket takes do not move it; nats.go closes
// the socket when the write sent part of a message, and reconnects. So d must stay above the
// longest a healthy link can take to accept a whole write. envoy-dispatch gives it to its intakes'
// clients alone (delivery.IntakeWriteDeadline), which publish only small answers.
func WithWriteDeadline(d time.Duration) DialOption {
	return func(o *connectOpts) { o.writeDeadline = d }
}

// WithInboxPrefix has every connection the client makes name its inboxes under prefix in place
// of nats.go's _INBOX (nats.CustomInboxPrefix): its request replies, and every inbox named by the
// connection's NewInbox, which is how this module names each one. An edge listener takes it
// (cmd/listener, natsgrant.EdgeInboxPrefix), and `envoy-infra buckets` takes _INBOX_envoy_buckets
// (infra/buckets.InboxPrefix), so each one's user may subscribe its own inboxes and no other
// client's.
func WithInboxPrefix(prefix string) DialOption {
	return func(o *connectOpts) { o.inboxPrefix = prefix }
}

// WithRemoteNATSAuthorization supplies a trusted service's authorization to reach
// its configured NATS servers. It is the typed counterpart of the environment
// opt-in (AllowRemoteEnvVar), for Dial and for Connect and ConnectOwningStream
// alike; URL and credential checks remain unchanged. Never derive this decision
// from request input. Without it, or with false, each keeps the environment policy
// (refuseRemoteNATS).
func WithRemoteNATSAuthorization(authorized bool) DialOption {
	return func(o *connectOpts) { o.remoteNATSAuthorized = authorized }
}

// WithoutStreamSubjects has Connect's client read none of ENVOY_NOTIFICATIONS' subjects: not at its
// first connection, not every streamSubjectsRefresh after it, and not again for a judgement of a
// publish. It is for an identity whose grant may not make that request (STREAM.INFO of the
// stream), such as the catch-up service's answering user, for which the server would log a
// permissions violation at each start. Such a client holds no deployed subjects: it decides each
// topic's transport by the subjects this binary compiles, as a client whose read the server
// refused does (subjectsRefused), and it refuses a stored publish of an envelope that the deployed
// subjects would judge (Store, PublishStoredAck, PublishStoredAs) with an ErrRefused before anything is
// sent (ErrNoStreamSubjects). StoreMessage, PublishIfLastSubjectSequence and the reads of a named
// stream use no deployed subjects, so they work on such a client as on any other.
// ConnectOwningStream ignores it: its client ensures the stream, which reads the subjects.
func WithoutStreamSubjects() ConnectOption {
	return clientOption(func(o *connectOpts) { o.withoutStreamSubjects = true })
}

// WithStreamMessageReads has every KV bucket handle opened on the client's connection read a key
// with a stream message get ($JS.API.STREAM.MSG.GET.KV_<bucket>), which the JetStream API answers,
// in place of the direct get ($JS.API.DIRECT.GET.KV_<bucket>.>) nats.go sends for every bucket
// this module creates (streamMessageReads). An edge listener takes it (cmd/listener,
// natsgrant.Edge), whose grant holds no direct get: the stream itself publishes a direct get's
// answer, the stored value, on whatever reply subject the request names, and a value aimed at
// $JS.API. is taken by the JetStream API as a request of the account's.
func WithStreamMessageReads() ConnectOption {
	return clientOption(func(o *connectOpts) { o.streamMessageReads = true })
}

// WithPublishRefusalsUnlogged lets a caller report publish refusals from the request's answer
// without an async log line too. By default, tracked bucket refusals log once per bucket and
// request kind at WARN; other publish refusals log at ERROR (options, unloggedPublishRefusals).
// The refusal is still recorded, so the request answers ErrPublishDenied naming the subject.
// `envoy-infra buckets create` uses this because it retries refused requests for a bounded wait
// (refusalWait in infra/buckets) and reports the refusal once. Subscription refusals and other
// async errors keep their normal logging.
func WithPublishRefusalsUnlogged() ConnectOption {
	return clientOption(func(o *connectOpts) { o.publishRefusalsUnlogged = true })
}

func withLossAtOnce() ConnectOption {
	return clientOption(func(o *connectOpts) { o.lossAtOnce = true })
}

// WithCredentialWait has the constructor's start (Connect's or ConnectOwningStream's) wait out a
// refusal of the client's NATS credential for up to bound, counted from its first try, rather than
// fail at it: the server refusing the connect (authorizationRefusal), or refusing a request of an
// owning client's ensure of the stream, or of the start check (WithStartCheck), under the
// credential's grant (ErrPublishDenied). Each try dials once, and an owning client's ensures the
// stream, and the check runs, on a client of its own, so a failed try leaves nothing running. An
// ensure or a start check that fails for any other reason ends the start at once, with its own
// error, as it ends a start without the option. After a refusal the start waits a second before
// its next try and doubles each wait up to ten seconds, the last cut to end at bound; a try in
// progress at the bound may finish, and its success counts, and no try begins after the bound on a
// refusal (startTryLateness says what a late wake from the last wait may still begin). A dial that
// fails for any other reason counts toward the ten tries in a row, each followed by a wait of a
// second, the tenth too, that a start without the option makes, whatever the bound, so no start
// ends on such dials sooner than one without the option would; a refusal ends such a row. The
// start ends with an error at the first of the two limits, naming the last refusal when it met
// one, and with the failed step's own error when it met none (waitOutCredentialRefusals,
// credentialWaitEnded, withLastRefusal).
//
// refused, when not nil, is handed each refusal as it comes, on the constructor's goroutine, so the
// caller can report that its start is waiting (cmd/listener's /healthz answers 503 naming it).
// admitted, when not nil, is called once the constructor's start has got in: connected, and, for
// an owning client, ensured the stream, and run its start check, each a step that can refuse the
// credential. It runs before the constructor returns, so a caller whose own step after the
// constructor fails (a subscribe, a flush, a check of the server's version) knows its credential
// was admitted and is not what failed. Each refusal is also logged at WARN with the wait that
// follows it. A bound of zero or less is no wait: the start of a client without the option, whose
// connect tries ten times whatever the error and whose ensure fails at the server's first refusal;
// admitted is still called when it gets in. A start in the background (WithConnectInBackground)
// never fails, so it ignores the option.
//
// cmd/listener alone passes it, through its start (natsStart.options): to the main client, the role
// lane (ConnectRoleLane) and the session-consumer connection (ConnectSessionConsumers), each a
// connect of the listener's start, so a listener started before the hub's servers have reloaded
// its new nkey connects once they have, where it would exit and be restarted.
func WithCredentialWait(bound time.Duration, refused func(error), admitted func()) ConnectOption {
	return clientOption(func(o *connectOpts) {
		o.credentialWait, o.credentialRefused, o.credentialAdmitted = bound, refused, admitted
	})
}

// WithStartClock replaces the clock that WithCredentialWait's start reads its bound by and waits
// on, the process's (clock.Real), with c: each wait after a refusal, and after a dial that failed
// otherwise, is one wait on c's After (waitOutCredentialRefusals). A test of a program that
// connects through this package hands it a clocktest.Fake, which reports each wait the start arms
// (Armed), so the test reads the wait the start asks for and moves the start's time past it
// without waiting it out; the schedule itself is this package's, and a try takes on that clock
// only what the test moves it. It is exported for those tests, as WithKeepInterval is: no
// deployment sets it, and no caller outside a test may.
func WithStartClock(c clock.Clock) ConnectOption {
	return clientOption(func(o *connectOpts) { o.startClock = c })
}

// WithClock replaces the clock the client's own timers run on, the process's (clock.Real), with c.
// These run on it: the limit of each read of a start's run of reads (limitedRead), in
// EnsureKeyValue, SetKeyValueMaxAge and the stream's ensure, and the hang guard of those waits and
// of each step of the keeper's passes (hangGuard), whose reads keep their limits on the wall clock;
// the RequestTimeout deadlines of the bucket calls made on the client's connection (a handle's
// open, ReadStreamState, GetFromLeader, and the read of a bucket's largest value behind an
// ErrTooLarge); the request wait (WithRequestWait) of each KV watcher's create on that connection
// (watchWithin); the bound of a publish that names no deadline (PublishReportingDuplicate, Publish)
// and of a core publish (PublishCoreContext), each through clock.WithShownTimeout, so nats.go's
// flush still sees a deadline; the back-off between two attempts of a recovery
// (recoverUntilHealthy); the re-read of a connection a send waits for (reconnectRecheck); Drain's
// deadline and its deliveries' share of it; and the period of each connection's life check
// (lifeCheckEvery). The wait between a connect's tries runs on WithDialClock's clock, so a test that
// holds this one still keeps no connect from trying again; a stored publish (publishStoredEnvelope,
// publishStoredRaw) keeps its bound on WithPublishAcknowledgementClock's clock, the credential
// wait's own waits stay on WithStartClock's, the keeper's period on WithKeepClock's, a publish
// window's on WithWindowClock's, and FetchCI's wait for a CI pull's end (its wait and ciPullMargin)
// on WithPullClock's. nil keeps clock.Real. A test hands it a clocktest.Fake, which reports each
// wait the client arms (Armed, AwaitArmedAt), and moves the fake past a wait once the code has
// armed it, rather than wait it out. It is exported for the tests of the programs that connect
// through this package, as WithKeepInterval is: no deployment sets it, and no caller outside a test
// may.
func WithClock(c clock.Clock) DialOption {
	return func(o *connectOpts) { o.clock = c }
}

// WithDialClock replaces the clock the wait between a connect's tries runs on, the process's
// (clock.Real), with c: the wait of connectRetryWait after each dial that fails (connectTrying), at
// the constructor's start, in Dial and in a recovery's replacement dial (ensureConnWithContext).
// Nothing else runs on it, so a test that holds WithClock's clock to hold a timer of its own still
// sees a failed first dial tried again; a start that waits out refusals of its credential waits
// between its tries on WithStartClock's clock instead (waitOutCredentialRefusals). nil keeps
// clock.Real. A test hands it a clocktest.Fake, which reports each wait the connect arms (Armed,
// AwaitArmedAt), and moves the fake past a wait once the code has armed it, rather than wait it
// out. It is exported for the tests of the programs that connect through this package, as WithClock
// is: no deployment sets it, and no caller outside a test may.
func WithDialClock(c clock.Clock) DialOption {
	return func(o *connectOpts) { o.dialClock = c }
}

// WithReconnectWait has every connection the client makes, the first and each one it dials to
// replace a closed one, wait d between two rounds of nats.go's reconnect attempts (nats.go's
// ReconnectWait) in place of the bus's second (options). 0, the default, keeps the second. The
// jitter stays nats.go's default, since the bus sets none, and WithPromptReconnect keeps its own
// waits, which nats.go takes in place of ReconnectWait (CustomReconnectDelayCB). No verdict depends
// on the short value: a test that passes it waits for the reconnect it needs and never reads how
// long that took. No deployment sets it, and no caller outside a test may.
func WithReconnectWait(d time.Duration) DialOption {
	return func(o *connectOpts) { o.reconnectWait = d }
}

// WithRequestWait has nats.go wait d for the answer to each JetStream request it runs for the
// client, in place of the bus's ten seconds: the nats.MaxWait of the client's JetStream contexts,
// the one its constructor opens (install), the one each ensure of an owning client's stream opens
// after a connection event (ensureStreamOn) and the one a replacement connection opens
// (ensureConnWithContext), and the MaxWait of the direct get of the marker a KV handle's
// GetLatest reads on a key Get found none of (newestMarker). On a client that reads by stream
// message gets (WithStreamMessageReads), d also bounds, on the client's clock, each read from a
// stream's leader that replaces those gets: a KV handle's reads (streamMessageReads) and that
// marker read (leaderGet). All take d through jetStreamWait. Outside jetStreamWait it also sets
// limits of the client's own code, in place of their constants: each core flush the client
// makes for its own subscriptions (flushWithinRequestWait, in place of flushWait; openRoleLane and
// SessionConsumers.SubscribeReplies), each later read of the deployed stream's subjects
// (followRead, in place of streamSubjectsRead), a judgement's subjects request after its
// connection-lock wait and the publish join-age threshold (subjectsRereadWait, in place of
// firstStreamSubjectsRead; startRereadLocked, rereadForTransport), a requestConfirmed whose ctx has
// no deadline (confirmedWait, storedMessageWait otherwise), and each stream read SessionConsumers
// shares, which the bus bounds whatever its callers' ctx (sendStreamRead; streamReadWait,
// sessionStreamReadWait otherwise). RequestCore keeps storedMessageWait. It also bounds the create
// of each watcher of a KV handle on the client's connection (KeyValue.WatchKeys and
// WatchFilteredKeys), in place of nats.go's own five seconds, on the client's clock (WithClock).
// It is the default timeout of each jetstream handle the bus opens on the client's connection too,
// where WithJetStreamDefaultTimeout set none (jetStreamOptions): the bound of a call through such
// a handle whose context names no deadline, on the wall clock.
// and ends nothing once the create has returned (watchWithin). 0, the default, keeps the
// bus's waits. A deadline the bus arms itself from RequestTimeout is no such wait: it runs on the
// client's clock (WithClock). A request the test expects to go unanswered may take the short value,
// and the test waits for its give-up through testwait. A request the test needs answered may share
// it only when
// the test sends it again after a wait that ended with no answer, and the resend changes no state
// the row reads; each answer is judged at once, and no verdict reads how many tries a request took
// (refusedWait, kv_denied_test.go). A caller outside this package reads it through RequestWait. No
// deployment sets it. A test sets it, and so does a test build of the listener whose route budget
// is above production (cmd/listener's listenerRequestWaitOptions) or that set its
// storeRequestWaitBuild (cmd/listener's natsStart.options).
func WithRequestWait(d time.Duration) ConnectOption {
	return clientOption(func(o *connectOpts) { o.requestWait = d })
}

// WithRequestTimeout bounds each request the client sends through requestBound or request by d,
// on the wall clock, as well as by its caller's ctx, whatever deadline that ctx names, and tells
// ended, where it is not nil, of each such request's end with the ctx its caller gave: how long the
// request took, and whether d ended it, its error then context.DeadlineExceeded. It is for a test
// that must know how long a run of requests takes at its worst, each request bounded by d, and
// that fails on a request that reached d. No deployment sets it.
func WithRequestTimeout(d time.Duration, ended func(ctx context.Context, took time.Duration, timedOut bool)) ConnectOption {
	return clientOption(func(o *connectOpts) { o.requestTimeout, o.requestEnded = d, ended })
}

// WithStartCheck has the constructor's start in the foreground (Connect's or ConnectOwningStream's)
// run check on the client each of its tries made, once that client has connected (and an owning
// client has ensured the stream), before the constructor returns it. An error from check closes the
// client, which stops everything it runs, and fails the try: with WithCredentialWait, an error that
// is a refusal of the credential (credentialRefusal: an authorization refusal, or a request the
// grant refuses, ErrPublishDenied) is waited out as a refusal of the connect is, and any other ends
// the start at once (endsStart); without it, the constructor returns the error. A start in the
// background (WithConnectInBackground) returns before it has connected, so it runs no check.
//
// cmd/listener's edge listener and a host's listener pass it, with their read of the stream
// (streamReader.present): their grants may only read the stream, so that read is the start's step
// on the stream, as the ensure is an owning client's.
func WithStartCheck(check func(*Client) error) ConnectOption {
	return clientOption(func(o *connectOpts) { o.startCheck = check })
}

// WithSendCheck has the client hand check each stored write to stream it is about to send, a key
// write, a conditional write (subject_messages.go) and each message of an atomic batch, with the
// write's subject and its headers as it sends them, its expectations and a batch's headers among
// them. A write check answers an error for is not sent: the call returns that error, and a batch
// any of whose messages check refuses sends none of them. The catch-up service holds the writes of
// its context records' bucket to their header bounds this way.
func WithSendCheck(stream string, check func(subject string, header map[string][]string) error) ConnectOption {
	return clientOption(func(o *connectOpts) { o.sendCheck = sendCheck{stream: stream, check: check} })
}

// sendCheck is WithSendCheck's check of the stored writes to stream, none where check is nil.
type sendCheck struct {
	stream string
	check  func(subject string, header map[string][]string) error
}

// allows is check's answer for msg, a write to stream, nil where the client checks no write of it.
func (c sendCheck) allows(stream string, msg *nats.Msg) error {
	if c.check == nil || stream != c.stream {
		return nil
	}
	return c.check(msg.Subject, msg.Header)
}

type subscriptionTransport uint8

const (
	jetStreamSubscription subscriptionTransport = iota
	coreSubscription
	subscriptionCount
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
	opts                      []nats.SubOpt
	active                    *nats.Subscription
	subscribed                *nats.Subscription
	binding                   chan struct{}
	refused                   bool
	sentOn                    *nats.Conn
	sentReconnects            uint64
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
	Conn                        *nats.Conn
	severable                   atomic.Pointer[severableConnection]
	js                          nats.JetStreamContext
	urls                        []string
	name                        string
	logger                      *slog.Logger
	connectionSettings          nats.Option
	dialer                      *socks5Dialer
	publishAcknowledgementClock AcknowledgementClock
	reconnectErrClock           func() time.Time
	windowClock                 clock.Clock
	reconnectWaitTick           func()
	lifeEndGate                 func()
	jetStreamWatchTaken         func()
	watchRead                   func(read func() connWatch) connWatch
	beforeStoredSend            func(resend bool)
	afterInstall                func(*nats.Conn)
	beforeRequestSend           func()
	beforeRequestFlush          func()
	consumerNames               consumernames.Mode
	consumerAnswered            atomic.Bool
	sessionReaderHandle         *SessionConsumers
	sessionReaderOnce           sync.Once
	openBatches                 chan struct{}
	openBatchesOnce             sync.Once
	batchQueued                 func()
	batchStaged                 func(id string, seq int)
	beforeRequestWait           func(loss <-chan struct{})
	replyWaitBegins             atomic.Pointer[func()]
	beforeConfirmedPublish      atomic.Pointer[func(requestCtx context.Context)]
	beforeCoreSendFlush         func()
	afterCoreSendFlush          func()
	signalledRecordRead         func(found error)
	requestExpiry               func(deadline time.Time) (expired <-chan time.Time, flushSettled func())
	afterPublishTransport       func(topic string, jetStream bool)
	streamReads                 atomic.Pointer[StreamReadAnswer]
	readerReads                 atomic.Pointer[ReaderReadAnswer]
	storeAnswers                atomic.Pointer[StoreAnswer]
	conditionalSends            atomic.Pointer[sendRecorder]
	sendCheck                   sendCheck
	closedHook                  func()
	closeSettleBound            time.Duration
	mu                          sync.Mutex

	eventWork         sync.WaitGroup
	lastClosed        *nats.Conn
	lastClosedWritten <-chan struct{}
	closeWatch        *closeWatch

	deniedPublishes            map[string][]publishViolation
	bucketGrantMu              sync.Mutex
	bucketRefusalLogged        map[bucketRequestKey]struct{}
	hasBucketRefusalLog        atomic.Bool
	bucketRefusedUntil         map[bucketRequestKey]time.Time
	bucketKeeperLogged         map[bucketRequestKey]struct{}
	bucketProbes               map[bucketRequestKey]chan struct{}
	keptBuckets                []string
	copiedBucketNoGrantBackoff time.Duration
	refusal                    atomic.Pointer[refusalWake]
	streamNamesRefusalLogged   atomic.Bool
	installing                 *nats.Conn

	subscriptionsMu sync.Mutex
	subscriptions   [subscriptionCount]recoverableSubscription
	stopMode        clientStopMode

	reconnectHooksMu   sync.Mutex
	reconnectHooks     []func(context.Context, *nats.Conn) error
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

	reconnectQueueMu sync.Mutex
	reconnectQueue   []*nats.Conn
	reconnectRunning bool

	streamConfig            *nats.StreamConfig
	retention               retentionHold
	deployedSubjects        atomic.Pointer[subjectsRead]
	subjectsReadSeq         atomic.Uint64
	beforeSubjectsKept      func()
	subjectsRefused         atomic.Bool
	subjectsRereadMu        sync.Mutex
	subjectsRereading       chan struct{}
	subjectsRereadSeq       uint64
	subjectsRereadStarted   time.Time
	subjectsRereadAt        time.Time
	subjectsRereadClock     clock.Clock
	slowConsumers           atomic.Uint64
	marker                  atomic.Pointer[markerGate]
	coreQueues              []string
	streamMessageReads      bool
	withoutStreamSubjects   bool
	maxPayloadCap           int64
	lossAtOnce              bool
	withoutReconnect        bool
	keeperStepGuard         time.Duration
	startGuard              time.Duration
	bucketReadTimeout       time.Duration
	jetStreamDefaultTimeout time.Duration
	keepClock               clock.Clock
	pullClock               clock.Clock
	clock                   clock.Clock
	dialClock               clock.Clock
	requestWait             time.Duration
	requestTimeout          time.Duration
	requestEnded            func(ctx context.Context, took time.Duration, timedOut bool)
	connectedVersion        func(context.Context, *nats.Conn) (string, error)
	finishedTakeovers       finishedTakeovers

	recovering int32
	stopCh     chan struct{}
	closeOnce  sync.Once

	keeperDone chan struct{}
	keepPasses atomic.Uint64
}

// Dial opens a tuned core NATS connection using envoy's standard options (5s connect timeout,
// infinite reconnect every second, retry-loop for the initial 10 attempts), as the NATS user
// environment names (credential), or as WithCredential's credential, through the SOCKS5 proxy
// environment names (socks5Proxy). A caller
// that needs core pub/sub on a connection of its own uses it: nats.go re-subscribes core
// subscriptions on reconnect by itself, so it needs none of Client's recovery, and it touches no
// stream. It refuses a NATS server that is not this machine's on the same terms as Connect,
// reading ENVOY_ALLOW_REMOTE_NATS from environment too, which answers as os.LookupEnv does
// (WithEnvironment), and a server URL nats.go would read other than as written (checkedNATSURLs).
//
// It takes the DialOptions: WithCredential, which presents a credential the caller holds in place
// of the one environment names and reads no credential variable, WithConnectInBackground, which
// returns the connection before it has connected (a core subscription made on it before then is
// sent once it connects), WithSilentCutDetection, WithPromptReconnect, WithWriteDeadline,
// WithInboxPrefix, WithLogger, WithReconnectErrClock, and, for a test, WithClock, WithDialClock,
// WithReconnectWait and WithRedialWait.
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
	credential, err := opts.presentedCredential(environment)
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

func newClient(configured []string, ownsStream bool, opts connectOpts) (*Client, error) {
	if opts.withoutReconnect && opts.background {
		return nil, errors.New("bus: WithoutReconnect cannot be combined with WithConnectInBackground")
	}
	urls, err := checkedNATSURLs(configured)
	if err != nil {
		return nil, err
	}
	if !opts.remoteNATSAuthorized {
		if err := refuseRemoteNATS(configured, opts.environment); err != nil {
			return nil, err
		}
	}
	credential, err := opts.presentedCredential(opts.environment)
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

func credentialStart(urls []string, ownsStream bool, opts connectOpts, settings nats.Option, dialer *socks5Dialer) (*Client, error) {
	if opts.credentialWait <= 0 {
		client, _, err := checkedStart(urls, ownsStream, opts, settings, dialer, connectTries, connectRetryWait)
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
		client, failedAt, err := checkedStart(urls, ownsStream, opts, settings, dialer, 1, 0)
		if err != nil && failedAt != stepDial && !credentialRefusal(err) {
			return nil, endsStart{err}
		}
		return client, err
	})
}

type startStep uint8

const (
	stepDial startStep = iota
	stepInstall
	stepCheck
)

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
		lifeEndGate:                 opts.lifeEndGate,
		jetStreamWatchTaken:         opts.jetStreamWatchTaken,
		watchRead:                   opts.watchRead,
		beforeStoredSend:            opts.beforeStoredSend,
		beforeRequestSend:           opts.beforeRequestSend,
		beforeRequestFlush:          opts.beforeRequestFlush,
		consumerNames:               opts.consumerNames,
		beforeRequestWait:           opts.beforeRequestWait,
		beforeCoreSendFlush:         opts.beforeCoreSendFlush,
		afterCoreSendFlush:          opts.afterCoreSendFlush,
		signalledRecordRead:         opts.signalledRecordRead,
		afterPublishTransport:       opts.afterPublishTransport,
		streamMessageReads:          opts.streamMessageReads,
		maxPayloadCap:               opts.maxPayloadCap,
		lossAtOnce:                  opts.lossAtOnce,
		withoutReconnect:            opts.withoutReconnect,
		keeperStepGuard:             opts.keeperStepGuard,
		startGuard:                  opts.startGuard,
		bucketReadTimeout:           opts.bucketReadTimeout,
		jetStreamDefaultTimeout:     opts.jetStreamDefaultTimeout,
		keepClock:                   opts.keepClock,
		keptBuckets:                 slices.Clone(opts.keptBuckets),
		copiedBucketNoGrantBackoff:  opts.copiedBucketNoGrantBackoff,
		pullClock:                   opts.pullClock,
		subjectsRereadClock:         opts.subjectsRereadClock,
		clock:                       opts.clock,
		dialClock:                   opts.dialClock,
		requestWait:                 opts.requestWait,
		requestTimeout:              opts.requestTimeout,
		requestEnded:                opts.requestEnded,
		connectedVersion:            opts.connectedVersion,
		requestExpiry:               opts.requestExpiry,
		closedHook:                  opts.closedHook,
		closeSettleBound:            opts.closeSettleBound,
		sendCheck:                   opts.sendCheck,
		stopCh:                      make(chan struct{}),
		logger:                      opts.logger,
	}
	if opts.publishRefusalsUnlogged {
		c.connectionSettings = allOf(c.connectionSettings, unloggedPublishRefusals(c.onAsyncError))
	}
	stream := opts.streamConfig()
	if ownsStream {
		c.streamConfig = &stream
		c.retention.enabled.Store(opts.retentionDurable)
		c.retention.interest = opts.interestRetention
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
		if ownsStream {
			c.AddReconnectHook(c.startKeeperOnce(c.keptBuckets, opts.keepInterval))
		} else if !c.withoutStreamSubjects {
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
		c.stop()
		c.closeSettled(nc, nc.Close)
		return nil, stepInstall, err
	}
	readable := !c.withoutStreamSubjects
	if ownsStream {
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

func (c *Client) jetStreamOn(nc *nats.Conn) (nats.JetStreamContext, error) {
	timeout := publishAcknowledgementTimeout
	if c.customAcknowledgementClock() {
		timeout = 0
	}
	return jetStreamOn(nc, c.jetStreamWait(), nats.PublishAsyncTimeout(timeout))
}

func (c *Client) customAcknowledgementClock() bool {
	_, wall := c.publishAcknowledgementClock.(wallClock)
	return c.publishAcknowledgementClock != nil && !wall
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
	if ensure {
		c.mu.Lock()
		c.installing = nc
		c.mu.Unlock()
		ctx, cancel := c.untilStopped()
		err := c.ensureStreamReported(ctx, ctx, nc, unwatchedJetStream(js), atStart)
		cancel()
		c.mu.Lock()
		c.installing = nil
		c.mu.Unlock()
		if err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.Conn, c.js = nc, c.readsOwnRefusals(nc, js)
	c.markConnected(nc, dialedUp, maxPayload)
	c.noteSeverable(nc)
	c.connectionChangedLocked()
	c.clearPublishDenials()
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

func (c *Client) ensureStream(ctx context.Context, js nats.JetStreamContext, pages consumerNamesPages, defaultsAnUnsetCap bool, at streamEnsure) error {
	started := c.subjectsReadSeq.Add(1)
	subjects, err := ensureStreamWithConfig(c.withRetentionConfirmed(withStartGuard(withWaitClock(ctx, c.ownClock()), c.ownStartGuard())), c.log(), js, pages, c.streamConfig, defaultsAnUnsetCap, at)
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
	js, err := JetStreamOn(conn, nats.MaxWait(c.jetStreamWait()))
	if err == nil {
		err = c.ensureStreamReported(lookOnce(), ctx, conn, requestsUnder(ctx, unwatchedJetStream(js)), atReconnect)
	}
	if err != nil {
		return fmt.Errorf("ensure stream %s: %w", Stream, err)
	}
	return nil
}

func (c *Client) ensureStreamReported(versionCtx, ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, at streamEnsure) error {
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
	js, err := JetStreamOn(conn, nats.MaxWait(timeout))
	if err == nil {
		var subjects []string
		if subjects, err = readStreamSubjects(readsRefusals(conn, requestsUnder(ctx, js))); err == nil {
			c.keepSubjects(started, subjects)
			return true
		}
	}
	if errors.Is(err, ErrPublishDenied) || publishDenial(conn.LastError(), streamInfoSubject) != nil {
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
	if c.beforeSubjectsKept != nil {
		c.beforeSubjectsKept()
	}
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

func (c *Client) startKeeperOnce(buckets []string, interval time.Duration) func(context.Context, *nats.Conn) error {
	keeping := false
	return func(ctx context.Context, conn *nats.Conn) error {
		if err := c.ensureStreamOn(ctx, conn); err != nil {
			return err
		}
		if !keeping {
			keeping = true
			c.startKeeper(*c.streamConfig, buckets, interval)
		}
		return nil
	}
}

func (c *Client) awaitingFirstConnection() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.awaitingConnection
}

// JS is the client's JetStream context. Its requests wait for no connection: one nats.go refuses
// while it reconnects the connection fails at once as ErrReconnecting (namedRequests), so a caller
// names no error of it again.
func (c *Client) JS() nats.JetStreamContext {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.js
}

// Connected reports whether the client currently has a live NATS connection. It reads the flag
// the connection's events keep (connectedConn, noteConnection) rather than the connection
// itself, so it waits neither on the client's lock nor on nats.go's, which nats.go holds through a
// reconnect's dial and handshake, up to the connect timeout at a time. So a Connected call made
// during a handshake answers at once, and no other call waits behind it. The keeper's pass, an
// outbox batch's check and a /healthz read call it.
func (c *Client) Connected() bool {
	return c.ConnectedConn() != nil
}

// ConnectedConn is the connection the client is installed on and connected over now, and nil
// while it has none: the flag Connected reads, as the connection it names. A caller that holds a
// connection of its own compares the two to tell whether it is still the client's, which no read
// of nats.Conn can answer: a connection the client replaced goes on reading connected while
// nats.go reconnects it. It is one atomic load, so it waits on no lock either.
func (c *Client) ConnectedConn() *nats.Conn {
	return c.connectedConn.Load()
}

type connectionReport struct {
	up         bool
	maxPayload int64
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
	report.up = connected
	c.connReports[nc] = report
	if c.installedConn != nc {
		return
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
	if report.up {
		c.connectedConn.Store(nc)
		return
	}
	c.connectedConn.Store(nil)
}

func (c *Client) afterInstallForTest(nc *nats.Conn) {
	if c.afterInstall != nil {
		c.afterInstall(nc)
	}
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

func (c *Client) jetStreamWait() time.Duration {
	if c == nil {
		return RequestTimeout
	}
	return cmp.Or(c.requestWait, RequestTimeout)
}

const flushWait = 10 * time.Second

func (c *Client) flushWithinRequestWait(conn *nats.Conn, what string) error {
	wait := flushWait
	if c != nil {
		wait = cmp.Or(c.requestWait, flushWait)
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if err := conn.FlushWithContext(ctx); err != nil {
		return fmt.Errorf("bus: flush %s within %s: %w", what, wait, err)
	}
	return nil
}

// RequestWait is the client's own WithRequestWait wait: 0 for a client that set none, a zero-value
// Client and a nil one. No deployment sets WithRequestWait, so a deployed client answers 0 and its
// caller keeps a wait of its own. cmd/listener's publish route takes a wait set here, in place of
// its roleForwardTimeout, as a role forward's wait for the stream's acknowledgement, which is a wait
// for one answer of the NATS server.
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

// Connection is the client's connection now, read under its lock. A KV handle opened outside this
// package is opened on it (OpenKeyValue, roles.Buckets), and so is re-opened on the replacement
// after a connection event.
func (c *Client) Connection() *nats.Conn {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Conn
}

// ConnectionChanged returns a channel that is closed at the client's next connection event: a
// connection the client installs, the first or one it dialled to replace a closed one, and a
// disconnect, a reconnect in place or a close of a connection it dialled. A caller that waits for
// the connection to change takes the channel before it reads the connection's state, so an event
// between the read and the wait still wakes it.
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

// HookedConnectionEvents is how many connection events this client's reconnect hooks have run to
// completion for: the count the last run that succeeded began at (rewatch). It is state about the
// client's own hooks, for a test that must wait for them and for nothing else. A hook a caller
// adds after the constructor returns can miss the first connection event, because a run of the
// hooks copies the list at its start (runReconnectHooks). ConnectOwningStream registers its
// reconcile hook inside the constructor, before a caller can add one, so this count covers that
// reconcile.
func (c *Client) HookedConnectionEvents() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hookedEvents
}

// RepairGrace is how long the reconnect hooks may be uncovered before a failed run of them is an
// operator's business. A failure under it is run again by the recovery within seconds
// (recoverUntilHealthy), so it is reported at WARN; at or past it the hooks have still not covered
// their connection event, the state behind them is stale, and the report is an ERROR.
// internal/kvwatch waits the same constant for a repair of a watcher that stopped before it
// reports it, so both halves of the same outage report at the same minute.
const RepairGrace = time.Minute

// HookStall reports how long the reconnect hooks have been due without a run that succeeded, zero
// while none is due, and the error of the last run that failed. That error is nil when no run has
// failed since the last run that succeeded (rewatch clears it on every success, even one a
// connection event overtook), so a caller can read a stall with no error behind it, which
// cmd/listener's /healthz reports as the stall alone. That handler is a reader, as
// reportHookFailure is, so this takes the client's state under mu and touches no connection, as
// Connected and SubOK do.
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

// Subscribe creates the client's recoverable JetStream subscription. The client keeps one
// JetStream subscription: a later call on the same subject replaces it, unsubscribing the handle
// an earlier one returned, a call on another subject is refused with ErrSubscriptionHeld, and a
// caller that is done with it ends it with DrainSubscription. On a client that connects in the
// background and has not connected yet, the bind fails (nothing reaches the server before then)
// and the registration stays, so the first connection binds it; a caller that gives up on a
// subscription whose bind failed gives up the registration with ReleaseFailed.
func (c *Client) Subscribe(subject string, handler nats.MsgHandler, opts ...nats.SubOpt) (*nats.Subscription, error) {
	c.mu.Lock()
	conn, js := c.Conn, c.js
	c.mu.Unlock()
	return c.registerSubscription(recoverableSubscription{
		transport: jetStreamSubscription,
		subject:   subject,
		handler:   handler,
		opts:      opts,
	}, conn, js)
}

// SubscribeCore creates a recoverable core NATS subscription. The optional queue
// identifies the stable queue group that shares role-lane delivery between
// overlapping listeners. The client keeps one core subscription: a later call on the same
// subject and queue replaces it, unsubscribing the handle an earlier one returned, and any other
// call is refused with ErrSubscriptionHeld. A client that connects in the background and has not
// connected yet binds it on the connection it has, which nats.go sends once it connects: waiting
// for that connection here would wait out the outage.
func (c *Client) SubscribeCore(subject string, handler nats.MsgHandler, queues ...string) (*nats.Subscription, error) {
	queue := ""
	if len(queues) > 0 {
		queue = queues[0]
	}
	return c.subscribeCore(recoverableSubscription{transport: coreSubscription, subject: subject, queue: queue, handler: handler})
}

func (c *Client) subscribeCore(next recoverableSubscription) (*nats.Subscription, error) {
	if !c.awaitingFirstConnection() {
		if err := c.ensureConn(); err != nil {
			return nil, err
		}
	}
	c.mu.Lock()
	conn, js := c.Conn, c.js
	c.mu.Unlock()
	return c.registerSubscription(next, conn, js)
}

func (c *Client) registerSubscription(next recoverableSubscription, conn *nats.Conn, js nats.JetStreamContext) (*nats.Subscription, error) {
	c.subscriptionsMu.Lock()
	subscription := &c.subscriptions[next.transport]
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

// DrainSubscription ends for good the JetStream registration the Subscribe that returned sub made:
// it gives the registration up, so that no reconnect or recovery binds it again and a later
// Subscribe, on any subject, registers anew, and ends the subscription the client held for it.
// While the client's connection is live it drains that subscription and returns it, for its caller
// to wait until it is no longer valid, which is how nats.go reports the drain's end; the handler is
// handed what the client had buffered meanwhile, and nothing new. That subscription is sub until
// the client replaces its connection, and after that the handle the client bound on the new
// connection: sub went with the old one, and draining it would fail while the rebound handle went
// on delivering. With no valid handle to end (the connection was replaced and the registration not
// bound again yet) it returns nil, having given the registration up all the same. A sub the client
// no longer holds -- one a later Subscribe replaced -- gives up and ends nothing, and returns nil.
// A bind of the registration in flight, a restore's, is waited for first, as registerSubscription
// does, so what it bound is the handle ended.
//
// While the client has no live connection it unsubscribes the handle instead, and so returns nil:
// an unsubscribe leaves the handle invalid at once, and there is nothing left to wait on. The test
// is Connected(), which is false for every status but CONNECTED, so a client whose connection is
// reconnecting, draining or closed takes this branch, not only one whose link has just dropped.
// The two cases differ because of what a drain begun while the link is down leaves behind. In
// nats.go v1.55.0, Conn.unsubscribe in drain mode keeps the subscription in the connection's list,
// starts checkDrained on a goroutine, and writes the UNSUB only when the connection is not
// reconnecting. checkDrained opens with a flush, which does not return until the connection is
// back; meanwhile doReconnect's resendSubscriptions sends a SUB for every subscription the
// connection still holds, the draining one among them. checkDrained then drops it from the client
// without ever writing an UNSUB, so the server goes on reporting the durable push-bound, to a
// client that delivers nothing, for the life of that connection, and no other process can take the
// durable over. An unsubscribe drops the subscription from the connection's list at once, so the
// reconnect's resend does not find it, and the UNSUB it would have written is not needed: the
// server released that interest with the connection that dropped. Dispatch's delivery intake gives
// its subscription up exactly when its link is down, which is why this is the rule rather than a
// caller's choice.
//
// A drain begun on a live link leaves the same thing behind when the link drops before that drain
// has ended, which is a window of its own: checkDrained holds the draining subscription in the
// connection's list for its flush's round trip and then passes of 100 ms, until the handler has
// taken what was buffered. The drop itself releases that flush (processOpError clears the pending
// flush calls), so what holds the window open past it is a handler still inside a delivery, which
// is what a drain is for. So the drain is watched (watchDrain): at the first connection event after
// which the connection no longer reads the session the drain began in, while the handle is still
// valid, the watch unsubscribes it, and the resend finds nothing to send. The watch's first event
// is taken (ConnectionChanged) before the connection's state is read below, which is that method's
// contract, so a drop between the read and the drain wakes the watch rather than being missed by
// it. The returned handle keeps its meaning: a caller waiting for the drain's end waits for the
// handle to turn invalid, which is what an unsubscribe by the watch leaves it. What the handler had
// not yet been handed is dropped with the drain, which is the price of leaving the durable free:
// those deliveries were buffered against a link that is gone, and the server redelivers them to
// whoever binds the durable next.
func (c *Client) DrainSubscription(sub *nats.Subscription) (*nats.Subscription, error) {
	if sub == nil {
		return nil, nil
	}
	c.subscriptionsMu.Lock()
	subscription := &c.subscriptions[jetStreamSubscription]
	c.awaitBindLocked(subscription)
	if subscription.subscribed != sub {
		c.subscriptionsMu.Unlock()
		return nil, nil
	}
	active := subscription.active
	*subscription = recoverableSubscription{transport: jetStreamSubscription}
	c.subscriptionsMu.Unlock()
	if active == nil || !active.IsValid() {
		return nil, nil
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

// ReleaseFailed gives up the JetStream registration a Subscribe on subject left behind when its own
// bind failed, so that no reconnect or recovery binds it. A caller that gives up on a subscription
// it could not bind calls it: the client binds the registration on its next connection otherwise,
// and hands the handler deliveries its caller no longer takes. A bind of the registration in flight
// is waited for first, as DrainSubscription does, and a handle a restore bound for it meanwhile is
// unsubscribed. It gives up nothing else: not a registration whose Subscribe's own bind succeeded
// (a later Subscribe's), nor one on another subject, which refused the call (ErrSubscriptionHeld).
func (c *Client) ReleaseFailed(subject string) {
	c.subscriptionsMu.Lock()
	subscription := &c.subscriptions[jetStreamSubscription]
	c.awaitBindLocked(subscription)
	if subscription.handler == nil || subscription.subject != subject || subscription.subscribed != nil {
		c.subscriptionsMu.Unlock()
		return
	}
	rebound := subscription.active
	*subscription = recoverableSubscription{transport: jetStreamSubscription}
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

func bind(registration recoverableSubscription, conn *nats.Conn, js nats.JetStreamContext) (*nats.Subscription, error) {
	if registration.transport == jetStreamSubscription {
		return js.Subscribe(registration.subject, registration.handler, registration.opts...)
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

// SubOK reports whether the durable listener subscription is active on a live connection.
func (c *Client) SubOK() bool {
	return c.subscriptionOK(jetStreamSubscription)
}

// CoreSubOK reports whether the client's core subscription is active on a live connection and the
// server has not refused it. It reads the subscription the client holds now, not the handle
// SubscribeCore returned: a recovery onto a connection dialed to replace a closed one binds a
// replacement, and the returned handle stays invalid for good. A subscription the server refused
// stays valid in nats.go, which only records the refusal, and one it re-sends on a reconnect in
// place is refused again by a server that took the grant away during the outage, so the refusal
// is read from the server's own report of it (onAsyncError) until the subscription is sent again.
func (c *Client) CoreSubOK() bool {
	return c.subscriptionOK(coreSubscription)
}

// ResendRefusedCore sends the client's core subscription to the server again when the server has
// refused it on the connection the client holds and that connection is connected. Nothing else
// does. A reload of the server's configuration that takes the grant away revokes the subscription
// and keeps the connection, and a later reload that gives the grant back does not restore it: the
// server keeps no record of a subscription it refused, and nats.go sends a subscription again only
// when it reconnects. Without a new send the subscription stays refused for the life of the
// connection, whatever grant the server holds now.
//
// It sends the subscription in each queue group of coreQueues in turn, or in the registration's
// own when the client has none, and waits for the server's answer to each one (sendCore). It
// stops at the first group the server accepts. The new subscription replaces the refused one,
// which it then unsubscribes; the server holds no subscription under that sid, so it ignores the
// UNSUB. Each subscription the server refused is unsubscribed at once. When no group accepts it,
// the refused subscription the client held stays the one it holds, in its own queue group, so a
// reconnect sends that one again, as nats.go sends every subscription the connection holds: a
// refused attempt in another group left in its place would move the lane to that group for good.
// The mark stays set until the server has accepted a send, so CoreSubOK never reads true for a
// subscription the server refuses. A send whose answer does not come back leaves the refused
// subscription in place. So does every attempt that leaves the session of the connection this
// method read at its start, whichever group it was in (sendCore, errSendSuperseded): a verdict
// counts only from an attempt that began and ended inside that session. The reconnect sent the
// refused subscription again, and the new server's answer to it decides.
//
// It sends nothing in four cases. While a bind of the registration is in flight, that bind sends
// the subscription again itself. While the refused subscription still holds messages that the
// server delivered before the revocation, the unsubscribe would drop them, and its handler takes
// them first. On a connection that is not connected, the reconnect sends every subscription again.
// And when the refusal is of an earlier session of the connection (sentOn, sentReconnects):
// nats.go has reconnected and sent the subscription again, and countConnectionEvent has not run
// yet.
func (c *Client) ResendRefusedCore() error {
	c.mu.Lock()
	conn, js := c.Conn, c.js
	connected := conn != nil && conn.Status() == nats.CONNECTED
	reconnects := reconnectsOf(conn)
	c.subscriptionsMu.Lock()
	subscription := &c.subscriptions[coreSubscription]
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

	queues := c.coreQueues
	if len(queues) == 0 {
		queues = []string{registration.queue}
	}
	var (
		sub      *nats.Subscription
		queue    string
		accepted bool
		err      error
	)
	for _, queue = range queues {
		if sub != nil {
			_ = sub.Unsubscribe()
		}
		attempt := registration
		attempt.queue = queue
		if sub, accepted, err = c.sendCore(attempt, conn, js, reconnects); err != nil || accepted {
			break
		}
	}
	if err == nil && !accepted {
		_ = sub.Unsubscribe()
		sub, err = nil, errNoQueueAccepted
	}
	if err == nil {
		c.subscriptionsMu.Lock()
		subscription.queue = queue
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
			subscription.refused = false
		}
	}
	c.subscriptionsMu.Unlock()
	c.mu.Unlock()
	if queue != registration.queue {
		c.log().Warn("envoy nats core subscription sent again in another queue group, since the server refused it in its own",
			slog.String("name", c.name),
			slog.String("subject", registration.subject),
			slog.String("queue", queue),
			slog.String("refused_queue", registration.queue))
	}
	_ = refused.Unsubscribe()
	return nil
}

const coreSendAnswerWait = 2 * time.Second

var errNoQueueAccepted = errors.New("bus: the server accepted the core subscription in no queue group")

var errSendSuperseded = errors.New("bus: the connection reconnected during the core subscription's send")

func (c *Client) sendCore(registration recoverableSubscription, conn *nats.Conn, js nats.JetStreamContext, reconnects uint64) (*nats.Subscription, bool, error) {
	if conn.Status() != nats.CONNECTED || reconnectsOf(conn) != reconnects {
		return nil, false, errSendSuperseded
	}
	before := conn.LastError()
	sub, err := bind(registration, conn, js)
	if err != nil {
		return nil, false, err
	}
	if hook := c.beforeCoreSendFlush; hook != nil {
		hook()
	}
	if err := conn.FlushTimeout(coreSendAnswerWait); err != nil {
		c.releaseAttempt(conn, sub)
		return nil, false, err
	}
	if hook := c.afterCoreSendFlush; hook != nil {
		hook()
	}
	after := conn.LastError()
	if conn.Status() != nats.CONNECTED || reconnectsOf(conn) != reconnects {
		c.releaseAttempt(conn, sub)
		return nil, false, errSendSuperseded
	}
	return sub, sameError(after, before), nil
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

func (c *Client) subscriptionOK(transport subscriptionTransport) bool {
	connOK := c.connOpen()
	c.subscriptionsMu.Lock()
	subscription := &c.subscriptions[transport]
	subOK := subscription.active != nil && subscription.active.IsValid() && !subscription.refused
	c.subscriptionsMu.Unlock()
	return connOK && subOK
}

func (c *Client) connOpen() bool {
	conn := c.Connection()
	return conn != nil && conn.Status() != nats.CLOSED
}

var subscriptionRefusal = regexp.MustCompile(`Subscription to ("(?:[^"\\]|\\.)*")(?: using queue ("(?:[^"\\]|\\.)*"))?(?: \(sid ("(?:[^"\\]|\\.)*")\))?`)

func (c *Client) onAsyncError(nc *nats.Conn, err error) {
	if errors.Is(err, nats.ErrSlowConsumer) {
		c.slowConsumers.Add(1)
		return
	}
	if errors.Is(err, nats.ErrPermissionViolation) && c.recordPublishDenial(nc, err) {
		return
	}
	refusal, ok := readSubscriptionRefusal(err)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if nc != c.Conn {
		return
	}
	c.subscriptionsMu.Lock()
	defer c.subscriptionsMu.Unlock()
	core := &c.subscriptions[coreSubscription]
	if core.handler != nil && core.subject == refusal.subject && (refusal.revoked || core.queue == refusal.queue) {
		core.refused = true
	}
}

// SlowConsumers is how many slow-consumer errors the client's connections have reported: one each
// time a subscription fell past its pending limits and nats.go began dropping its messages. The
// role lane's limits are set far above any backlog its handler can build (ConnectRoleLane), so it
// reports one only under a flood no measured load comes near.
func (c *Client) SlowConsumers() uint64 {
	return c.slowConsumers.Load()
}

type subscriptionRefusalText struct {
	subject, queue string
	revoked        bool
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
	return subscriptionRefusalText{subject: subject, queue: queue, revoked: match[2] == "" && match[3] != ""}, true
}

// SubSubject is the subject the subscription this client holds on the JetStream transport actually
// delivers on, which is what the listener compares against its durable consumer's configured
// DeliverSubject. The registration's own subject is useless for that: registerSubscription stores
// subject: "" for a nats.Bind registration (cmd/listener/durable.go binds with an empty subject),
// while the subscription nats.go returns carries the consumer's configured DeliverSubject —
// measured against a real server, sub.Subject equals info.Config.DeliverSubject for a nats.Bind
// push subscription. The empty string is the honest answer while the client is
// replacing the subscription it holds, and the listener reads it as unbound.
func (c *Client) SubSubject() string {
	c.subscriptionsMu.Lock()
	defer c.subscriptionsMu.Unlock()
	active := c.subscriptions[jetStreamSubscription].active
	if active == nil || !active.IsValid() {
		return ""
	}
	return active.Subject
}

// ErrSubscriptionHeld is what Subscribe and SubscribeCore return for a registration on another
// subject, or the same subject in another queue group, than the subscription the client already
// holds on that transport. The held subscription goes on delivering; a caller that needs another
// durable takes another Client.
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

// Close stops any recovery goroutine and the keeper, and closes the underlying NATS connection,
// and takes the client out of the registry of live clients (forgetClient), since its connection
// is going. It returns once the keeper has ended (awaitKeeper).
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

// Drain stops the client and drains it, letting the deliveries already in their handlers finish,
// and returns once the connection has closed, at the latest once timeout passes on the client's
// clock (WithClock), so a blocked drain cannot keep a process alive. Its deadline is read off that
// clock, and the timers that end the deliveries' share of it and the drain itself run on it. It
// stops the client first, so neither the drain's close nor a recovery already under way reconnects
// or re-subscribes a process that is shutting down. It then
// drains the delivery subscriptions while the connection still accepts new ones: a handler
// finishing its delivery may subscribe (a forward's reply inbox, StartRequestStoredWithin), which a
// draining connection refuses. Next it runs the drain hooks (AddDrainHook), which end the KV
// watchers with requests of their own while the connection still carries them, even when the
// deliveries ran out their share of the timeout (drainHookReserve) or failed to drain. Only then
// does it drain the connection, whose Drain only starts the drain, and waits for it to close
// itself. A connection that is reconnecting is closed at once, once the hooks have run on a
// context that has already ended: nothing it sends reaches the server, so no subscription would
// drain and a reconnect would re-send them, but each hook still ends what it holds and says what
// it left to the server. A bind in flight at the stop is not waited for: one that ends while the
// subscriptions drain installs its own, which the next pass drains, and one that ends after the
// last pass drains its own, which the connection's drain takes (endBind). The close ends one
// still in flight. A reconnect nats.go reports once the client has stopped closes the connection
// only when it came after the stop (closeStopped). The stop ends the keeper too, which Drain
// waits for once the connection is closed (awaitKeeper). The stop also takes the client out of
// the registry of live clients (forgetClient), as Close does, since the connection it owns is
// going.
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
	for _, subscription := range c.subscriptions {
		if subscription.active != nil && subscription.active.IsValid() {
			delivering = append(delivering, subscription.active)
		}
	}
	if len(delivering) == 0 && c.stopMode == clientDraining {
		c.stopMode = clientDrainCollected
	}
	return delivering
}

func (c *Client) ensureConn() error {
	return c.ensureConnWithContext(context.Background())
}

const reconnectRecheck = time.Second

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
		if c.withoutReconnect {
			return ErrConnectionEnded
		}
		if c.stopped() {
			return errStopped
		}
		if conn != nil && status != nats.CLOSED {
			c.reconnectWaits.Add(1)
			if c.reconnectWaitTick != nil {
				c.reconnectWaitTick()
				select {
				case <-changed:
					continue
				default:
				}
			}
			recheck := c.ownClock().NewTimer(reconnectRecheck)
			select {
			case <-ctx.Done():
				recheck.Stop()
				return reconnectWaitEnded(ctx)
			case <-c.stopCh:
				recheck.Stop()
				return errStopped
			case <-changed:
			case <-recheck.C():
			}
			recheck.Stop()
			continue
		}

		nc, err := connectWithContext(ctx, newCallbackLines(c.log(), c.name), c.name, c.urls, c.connectionSettings, c.dialer, c.ownDialClock(), c.callbacks(), c.reconnectErrClock)
		if err != nil {
			return c.lostIfClosed(err, conn, true)
		}
		js, err := c.jetStreamOn(nc)
		if err != nil {
			nc.Close()
			return err
		}
		maxPayload, _ := readWithin(ctx, nc.MaxPayload)

		c.mu.Lock()
		if c.stopped() {
			c.mu.Unlock()
			nc.Close()
			return errStopped
		}
		if c.Conn != conn {
			c.mu.Unlock()
			nc.SetClosedHandler(nil)
			nc.SetDisconnectErrHandler(nil)
			nc.Close()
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

// UsesCoreTransport reports whether topic travels over core NATS rather than JetStream
// (publishPathOf), as the client last read the deployed stream's subjects: a role lane or its
// exception lane, which the stream must never retain (TestStreamConfigExcludesRoleLanes) and which
// take core NATS even from a stream that still captures them, and a notification topic that
// neither the deployed stream (DeployedStreamCaptures) nor this build (StreamCaptures) captures:
// an ad-hoc topic such as notifications.lxspec.probe.all and the exception lane of one, and the
// exception lanes of the github, dispatch, slack, legion, ghostwispr and whatsapp topics, since
// the stream captures the exception lanes of agent and team topics alone (streamSubjects).
// JetStream answers a publish to a subject no stream captures only with "no responders", and not
// at all while a core subscriber holds the subject, since that subscriber is handed the
// acknowledgement request: the publish would wait out its whole deadline for an acknowledgement
// that never comes, after the subscribers had already received the message. A subject outside
// NotificationTopicPrefix keeps JetStream.
//
// A topic this build stores never takes core NATS, whatever the deployed stream captures: while
// the deployed stream does not capture it, its publish is refused before anything is sent, once a
// read of the subjects that started after the publish asked agrees (ErrSubjectNotDeployed,
// undeployedOnFreshRead), and UsesCoreTransport answers false for it. Core NATS stores nothing,
// so sending such a topic there, as a narrowed stream once made this client do, hands it only to
// whoever is subscribed at that instant and answers its sender as if it were stored.
//
// A publish judges a topic this answers core for again before it sends it over core NATS, a role
// lane excepted (PublishTakesJetStream), so a topic only a newer build's subject captures, added
// since the client last read them, takes JetStream once that read captures it: the stream stores
// a core publish of a topic it captures too, but under no Nats-Msg-Id, so a repeat is stored
// again, and with no acknowledgement, so a store the stream refuses goes unreported. The
// listener's publish route answers 400 to a core topic other than a role lane (ReachesNoSession)
// once a read of the subjects that started after the request asked leaves it uncaptured
// (SubjectsAsk.Uncaptured), since no session's consumer would hold it.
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

// ErrSubjectNotDeployed is wrapped by the error of a publish that sent nothing because its topic is
// one this build stores and the deployed stream does not capture it, as a read of the stream's
// subjects that started after the publish asked confirms (undeployedOnFreshRead). It is none of
// ErrRefused, ErrUnacknowledged, ErrUnavailable, ErrStreamFull and ErrPublishDenied: the same
// publish is stored once the stream captures the topic again, so a caller retries it as any other
// failure. The listener's send and publish routes answer it 503 with Retry-After under a prefix of
// its own that says the message was not sent and may be sent again later (cmd/listener's
// writeBusUnavailable, contracts.MessageNotSentPrefix), not as a bus that did not answer, since the
// bus was never asked, and its webhooks answer 503, which Dispatch's redelivery sweep has GitHub
// send again.
var ErrSubjectNotDeployed = errors.New("nothing was sent: the deployed stream does not capture a topic this build stores")

func subjectNotDeployed(topic string) error {
	return fmt.Errorf("%w (stream %s, topic %s)", ErrSubjectNotDeployed, Stream, topic)
}

// UndeployedRefusal is the refusal a publish of topic meets before anything is sent, as
// PublishAckWithin answers it (ErrSubjectNotDeployed, from the same judgement,
// undeployedOnFreshRead), or nil for a topic the client would send. Like the publish's, it refuses
// only once a read of the deployed stream's subjects that started after this call agrees with the
// subjects the client holds, and waits within ctx for that read. A caller that does work on a
// publish's behalf before the publish asks it first, so a publish the bus refuses raises nothing:
// cmd/listener's send route answers this refusal before it reports a stopped target's wake, which
// would otherwise go out once per send a sender repeats at Retry-After: 1 for as long as a
// narrowing lasts.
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

// DeployedStreamCaptures reports whether the deployed stream retains a publish to topic: some
// subject of the stream matches it, and it is no role lane or exception lane of one, which the
// stream must never retain even where it still captures them.
//
// The capture is judged on the subjects of the deployed stream as the client last read them - read
// at each ensure of an owning client, at connect for any other, every streamSubjectsRefresh, and at
// each read a judgement makes again (startRereadLocked), of which the client keeps, among those
// that ended, the one that started last (keepSubjects) - and on the subjects this build compiles
// (StreamCaptures) only while the client has never read them.
// A nil client has read no deployed stream - a caller that holds none, and the deps a test builds
// without one - so it answers on the compiled subjects too. Two builds can run at once, and the
// deployed stream holds the subjects of both: a topic under a subject only the newer build adds is
// published through JetStream, with its MsgId, by the older build too once its transport has read
// the subjects again (PublishTakesJetStream), and the older build's listener refuses a publish of
// it only on a read made after the publish asked (SubjectsAsk.Uncaptured, undeployedOnFreshRead).
// That listener's registration stores, and its session consumer filter carries, a followed topic
// whatever this answers (cmd/listener's subscribeHandler and sessionConsumerFilter), so neither
// takes a no from subjects read before the newer build added its own.
//
// It decides the transport only together with StreamCaptures (publishPathOf): a topic this build
// stores that the deployed stream does not capture is refused, once a read made after the publish
// asked agrees, and never sent over core NATS. Nor does a session's consumer filter read it: the
// listener's filter holds every topic of the session's interest row whatever the deployed stream
// captures (cmd/listener's sessionConsumerFilter), so a narrowing takes no topic out of it. The
// listener reads it of a message already stored, to judge whether the session's own consumer
// relays that message (cmd/listener's delivery.go).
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

// SubjectsAsk is the moment a request asked its client to judge topics on the deployed stream's
// subjects, as a point among the client's reads of them (Client.AskDeployedSubjects): a read
// numbered after it (subjectsReadSeq) took its number, and so sent its request, after the request
// asked. A request takes one ask and judges each of its topics under it (Uncaptured), so the
// topics of one registration share the read the first of them waits for.
type SubjectsAsk struct {
	client *Client
	seq    uint64
}

// AskDeployedSubjects is the ask of a request that judges topics on the deployed stream's subjects
// from now on (SubjectsAsk.Uncaptured). A nil client's ask judges the subjects this build
// compiles.
func (c *Client) AskDeployedSubjects() SubjectsAsk {
	if c == nil {
		return SubjectsAsk{}
	}
	return SubjectsAsk{client: c, seq: c.subjectsReadSeq.Load()}
}

// Uncaptured reports whether the deployed stream leaves topic uncaptured, judged on a read of its
// subjects that started after the ask (AskDeployedSubjects): a subject a newer build added a
// moment before the request asked, inside streamSubjectsRereadGap of the client's last read,
// captures the topic too. It is for a caller that refuses or warns on that
// no: the listener's publish route refuses the publish (ReachesNoSession, cmd/listener's
// publishHandler), and its registration warns that no stream subject captures the topic yet
// (uncapturedTopics), keeping the topic either way. During a roll the newer build's start
// adds its subjects to the stream, and an older pod that read the subjects before then would
// otherwise judge a topic on one of them uncaptured until its next read.
//
// A topic the subjects the client holds capture is captured, with no read. A role lane, or the
// exception lane of one, is uncaptured, and so is a topic outside NotificationTopicPrefix, with no
// read either: no subject a build adds makes either a topic the stream stores for a session. Any
// other topic waits for the client's next read that starts after the ask (subjectsReadSince):
// inside streamSubjectsRereadGap of the last read's end it waits out the rest of the gap, and a
// read in flight that started before the ask is waited for and then read again. Every judgement
// under asks taken before a read started shares that read, so a burst costs the server one
// STREAM.INFO per gap.
//
// Where no such read can be had - the client holds no connection, ctx ends first, or the read
// fails - the answer is captured, so the caller refuses nothing and warns of nothing: a refused
// publish of a topic the stream does capture is a message lost, and an accepted one of a topic it
// does not is a message stored nowhere, which loses nothing a refusal would have kept. ctx bounds
// the caller's wait and not the read, which other callers may share. The one exception is a client
// whose NATS user may not read the stream (subjectsRefused): no read will ever come, the subjects
// it holds are all there is, and the answer is theirs. A nil client answers on the subjects this
// build compiles, for the same reason.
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

// SubjectsRereadEnded is when the last read of the deployed subjects that a judgement started
// (startRereadLocked) ended, zero before the first, on the client's reread clock
// (WithSubjectsRereadClock): the moment streamSubjectsRereadGap runs from. It is a seam for tests,
// which time a stream subject they add inside that gap from it rather than from a moment they
// noticed after the read, which is later than its end; nothing else calls it.
func (c *Client) SubjectsRereadEnded() time.Time {
	c.subjectsRereadMu.Lock()
	defer c.subjectsRereadMu.Unlock()
	return c.subjectsRereadAt
}

// WithSubjectsRereadClock replaces the clock a judgement's reads of the deployed subjects are timed
// on, the process's (clock.Real), with c: when each read started and ended, and the wait out of
// the rest of streamSubjectsRereadGap after the last one ended (subjectsReadSince,
// rereadForTransport). A test that adds a stream subject inside that gap hands it a
// clocktest.Fake that nothing moves until the test has added the subject, and then moves it past
// the gap, so a loaded machine's slow update of the stream cannot carry the subject past the gap on
// the machine's clock. A publish transport's judgement measures a read in flight's age on c too
// (rereadForTransport), while the read's own bound runs on the machine's clock, so under a c that
// stands still such a judgement never joins a read in flight. It is exported for those tests, as
// WithPullClock is: no deployment sets it, and no caller outside a test may.
func WithSubjectsRereadClock(c clock.Clock) ConnectOption {
	return clientOption(func(o *connectOpts) { o.subjectsRereadClock = c })
}

// ReachesNoSession reports whether a topic a caller names would deliver to no session at all: a
// notification topic that neither the deployed stream nor this build captures, which takes core
// NATS (UsesCoreTransport), and that is not a role lane. A session receives what its own consumer
// delivers, which is what the stream stored, so a publish to such a topic reaches nobody, now or
// later. POST /v1/messages/publish refuses such a publish by name, since its sender is there to
// read the answer, and POST /v1/interests/subscribe names such a topic in a warning
// (cmd/listener/api.go). Each takes that no from SubjectsAsk.Uncaptured. A role lane is the
// exception the name's "no session" turns on: it travels over core NATS to the listener, which
// forwards the message to its holder's agent subject, where the stream stores it for the holder's
// own consumer.
//
// It is a method for the same reason UsesCoreTransport is: the question is what the DEPLOYED
// stream captures as well as what this binary compiles. While two builds serve one NATS, the
// stream holds the subjects of both, so a topic only the newer build adds reaches a session's
// consumer and the older build must not refuse a publish of it on the subjects this client last
// read (deployedSubjects). A topic this build stores is never one of these, even while the
// deployed stream does not capture it: its publish is refused as a bus fault the sender retries
// (ErrSubjectNotDeployed), not as a topic that reaches nobody, and its interest is kept, since the
// stream stores it again once a narrowing ends.
func (c *Client) ReachesNoSession(topic string) bool {
	return c.UsesCoreTransport(topic) && !strings.HasPrefix(topic, contracts.RoleTopicPrefix)
}

// ErrRefused is returned for an envelope that is refused the same way however often it is
// published, or a KV key or value refused however often a call names it, so a caller answers it as
// a refusal rather than a failure to retry. It is ErrTooLarge, ErrInvalidSubject, ErrInvalidKey,
// ErrNoForwardMsgID, ErrNoPublicationID, ErrNoStreamSubjects, or internal/kvchunk's ReservedKey, a
// KV key under the chunk keys' prefix that a store laying its records out in chunks takes for no
// record.
var ErrRefused = errors.New("refused")

type refusal string

func (r refusal) Error() string { return string(r) }

func (r refusal) Is(target error) bool { return target == ErrRefused }

// ErrTooLarge is the ErrRefused of an envelope too large to publish whole: a message past the NATS
// server's max payload, which nats.go refuses before sending it, a subject past maxSubjectBytes, a
// KV key whose subject would be, a KV value past the server's max payload or its bucket's largest
// value (KeyValue.tooLarge), or a CI record or settlement past the bound its store keeps below
// those. Its error names the size and the bound.
var ErrTooLarge error = refusal("too large to publish whole")

// ErrInvalidSubject is the ErrRefused of a subject NATS does not accept: an empty one or one holding
// whitespace, which nats.go refuses, or one holding an empty token (`a..b`, or a leading or trailing
// dot), which no stream's subjects match, so a JetStream publish waits out its deadline for an
// answer that never comes and a core publish is dropped. Its error names the subject, or the KV key
// that would have made it.
var ErrInvalidSubject error = refusal("not a subject NATS accepts")

// ErrInvalidKey is the ErrRefused of a KV key outside nats.go's key alphabet (`ses:bad`), which
// nats.go refuses on every read, write, delete and watch before sending anything, wherever the key
// came from: no build writes one, but a direct bucket write can store one, and a stored claim can
// name one as its holder. Its error names the key, and still matches nats.ErrInvalidKey.
var ErrInvalidKey error = refusal("not a key nats.go accepts")

// ErrStreamFull is wrapped by the error of a JetStream publish the stream did not store because it
// holds its byte limit (WithStreamMaxBytes): a full stream refuses new messages rather than drop
// stored ones (streamCfg). It is not an ErrRefused: the same publish is taken once age has made
// room or an operator raised the limit, so a caller retries it as any other failure, and the
// webhook listener answers it 503, which GitHub redelivers. The error still matches nats-server's
// *nats.APIError.
var ErrStreamFull = errors.New("stream " + Stream + " is full")

// ErrSubjectHeld is wrapped, beside ErrStreamRefused, by the error of a stored write that a stream
// discarding a new message per subject (DiscardNewPerSubject) refused because the subject already
// holds its MaxMsgsPerSubject messages, as ENVOY_CATCHUP_REQUESTS refuses a context's second
// request while its first is stored. The error still matches nats-server's *nats.APIError.
var ErrSubjectHeld = errors.New("the subject holds its messages and the stream discards a new one")

// ErrBucketFull is wrapped, beside ErrStreamRefused, by the error of a stored write that the stream
// of a bucket, or any stream other than ENVOY_NOTIFICATIONS, refused because it holds its byte limit
// with discard new (refusedWrite): nothing was stored, and the same write is taken once room frees.
var ErrBucketFull = errors.New("bus: the bucket's stream is at its byte limit")

const (
	jsStreamStoreFailed       = 10077
	maxBytesExceeded          = "maximum bytes exceeded"
	maxMsgsPerSubjectExceeded = "maximum messages per subject exceeded"
)

func streamFull(err error) error {
	var apiErr *nats.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode == jsStreamStoreFailed && apiErr.Description == maxBytesExceeded {
		return fmt.Errorf("%w: %w", ErrStreamFull, err)
	}
	return err
}

// ErrDuplicateInProcess is wrapped by the error of a JetStream publish under a message id that a
// clustered stream refused because an earlier publish under the same id is still in process: the
// stream holds that id's dedupe entry with no sequence yet, so it neither stores this copy nor
// names the one it will hold (nats-server's JSStreamDuplicateMessageConflict). It is not an
// ErrRefused: the same publish sent again once the earlier one is stored is answered as a
// duplicate with that copy's sequence, which is what a caller that reads the acknowledgement
// retries for (PublishStoredAck, PublishAckWithin, PublishRetained; cmd/listener's
// publishPastInProcess, which the listener's message routes, role forwards, hand-offs to a
// stopped Legion agent's daemon, keep and takeover copy take, and whose doc names the publishes
// that do not, the webhook routes' among them). The error still matches nats-server's
// *nats.APIError.
var ErrDuplicateInProcess = errors.New("a publish under the same message id is still in process")

const jsStreamDuplicateMessageConflict = 10158

func duplicateInProcess(err error) error {
	var apiErr *nats.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode == jsStreamDuplicateMessageConflict {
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

const publishBound = 5 * time.Second

// Publish routes role lanes, their delivery-exception lanes and every notification topic that
// neither the deployed stream nor this build captures through core NATS (UsesCoreTransport, a
// topic other than a role lane judged again on a read of the deployed stream's subjects first
// where PublishTakesJetStream makes one); every notification the deployed stream captures, as the
// client judges it, retains JetStream durability. A topic this build stores never takes core NATS:
// while the deployed stream does not capture it, as a read of its subjects that started after the
// publish asked confirms, Publish sends nothing and returns ErrSubjectNotDeployed, so its caller
// reports the failure rather than a message nothing stored (undeployedOnFreshRead). Its signature
// is an interface method in cistore, outbox and webhook, so a caller that wants JetStream's
// duplicate verdict calls PublishReportingDuplicate instead, and one that has a deadline of its
// own calls PublishWithin.
func (c *Client) Publish(item contracts.Envelope) error {
	ctx, cancel := clock.WithShownTimeout(c.ownClock(), context.Background(), publishBound)
	defer cancel()
	return c.PublishWithin(ctx, item)
}

// PublishWithin publishes as Publish does, bounded by the earlier of ctx's own deadline and
// publishBound rather than by publishBound alone, on the JetStream path (publishStoredEnvelope)
// and the core NATS path (PublishCoreContext) alike: the wait for a reconnect, the flush and the
// JetStream acknowledgement each end with that bound. A core publish and its flush take nats.go's
// connection lock before they wait on ctx, so a send made while a reconnect's handshake holds that
// lock waits for that attempt, up to the client's connect timeout (connectTimeout, 5 s), past that
// bound; readWithin lists such calls. The listener's HTTP handlers bound their publishes by their
// own ctx the same way, through PublishEachWithin (the webhook routes), PublishAckWithinKeptFor
// (the send route) and PublishAckOn (the publish route), and its wake reports through
// PublishStoredAck (publishWithinBudget in cmd/listener), so an attempt that cannot reach the bus
// ends inside the bound the report gave it, but for that wait.
func (c *Client) PublishWithin(ctx context.Context, item contracts.Envelope) error {
	_, err := c.PublishReportingDuplicateWithin(ctx, item)
	return err
}

// PublishReportingDuplicate publishes as Publish does and reports whether JetStream already held
// the envelope's message id (StoredMsgID), within the stream's duplicate window. For a dedupe
// key that names its upstream event, that means another envelope of the same event; for a Legion
// daemon outbox key, another envelope of the same key and content (MsgIDKey); for any other key,
// it means this envelope's own event id. An envelope with neither id and a core-transport topic,
// which has no acknowledgement, always report false.
//
// True means "the stream already held this MsgId", not "this call published nothing new": a
// publish whose answer the loss of its connection took is sent again under the same MsgId once
// the connection is back (sendStored), and the first send may have stored the very copy the second
// is answered a duplicate of. PublishAckWithin tells that case apart (StoredAck.Resent).
func (c *Client) PublishReportingDuplicate(item contracts.Envelope) (bool, error) {
	ctx, cancel := clock.WithShownTimeout(c.ownClock(), context.Background(), publishBound)
	defer cancel()
	return c.PublishReportingDuplicateWithin(ctx, item)
}

// PublishReportingDuplicateWithin publishes as PublishReportingDuplicate does, reporting the same
// duplicate verdict over the same two transports, bounded by the earlier of ctx's own deadline and
// publishBound, as PublishWithin is. A topic the subjects the client holds leave uncaptured
// (UsesCoreTransport) is sent over core NATS once a read of them again within ctx agrees, and on
// those subjects wherever that read is not made (PublishTakesJetStream): inside
// streamSubjectsRereadGap of the last such read, while one is in flight and younger than
// subjectsRereadWait, with no connection or no grant to read the stream, and for a role
// lane, which reads nothing. During a roll a topic only the
// newer build's subject captures, added since this client last read them, would otherwise go over
// core NATS from an older build's publish: the stream stores that copy too, but under no
// Nats-Msg-Id, so a repeat of an envelope that earns one is stored again, and with no
// acknowledgement, so a store the stream refuses (ErrStreamFull) goes unreported. A read that
// fails, or one ctx ends before, leaves the topic on core NATS as the subjects the client held
// judge it too: a direct publish in the roll window inside the gap or during an unanswered read
// goes over core NATS, stored, with no MsgId and no acknowledgement. A topic this build stores
// that the deployed stream does not capture is refused as PublishAckWithin refuses it
// (ErrSubjectNotDeployed). The verdict is PublishAckWithin's Duplicate, a resend's included.
func (c *Client) PublishReportingDuplicateWithin(ctx context.Context, item contracts.Envelope) (bool, error) {
	ack, err := c.PublishAckWithin(ctx, item)
	return ack.Duplicate, err
}

// StoredAck is the stream's acknowledgement of a stored publish (PublishStoredAck,
// PublishAckWithin, StoreMessage): the stream sequence of the copy the stream holds under the
// publish's message id, whether an earlier publish stored that copy, and whether the
// acknowledgement answers a resend. A duplicate's Sequence is that earlier copy's, which
// nats-server names in its answer, so a caller can read the copy the stream already holds
// (MessageAt, or NextStoredMessage at that sequence).
//
// Resent is a publish sent a second time after the loss of its connection took the first send's
// answer (sendStored). The first may have reached the stream before the loss, so a Duplicate that
// comes with Resent may name the copy this very call stored: a caller that charges nothing for a
// repeat of an earlier message (cmd/listener's sender limit, and its keep of a role message) reads
// such a verdict as the call's own copy rather than as a repeat. cmd/listener's
// publishPastInProcess sets it for the same reason on the answer to a publish it made again after
// the stream refused, as still in process, a send of the same call that nothing had answered
// (ErrUnacknowledged). StoreMessage sends once, so it never sets it.
type StoredAck struct {
	Sequence        uint64
	Duplicate       bool
	Resent          bool
	copiedFileBytes int
}

// PublishStoredAck publishes item to the notification stream on subject, under Nats-Msg-Id msgID,
// none when it is empty, with ctx as its bound as PublishWithin's is (the send's wait for nats.go's
// connection lock is not bounded by it), for a caller that names both the subject it is stored on
// and the stored message itself, and returns the stream's acknowledgement. It is how the listener
// keeps a role message it could not deliver: stored on that role's kept subject (KeptRoleSubject)
// while the envelope keeps its own topic field, so the holder that later takes the role is handed
// the message as its sender sent it. Every listener that keeps the same message writes it under one
// id (KeptMsgID), and the keep reads the acknowledgement to tell a new copy from one the stream
// already held, and which copy that is (cmd/listener/role_keep.go). publishJetStream publishes an
// envelope on its own topic, under the id it derives, through the same body
// (publishStoredEnvelope) but not through this function, so without its refusal: its caller,
// publishAckOn (reached from PublishAckOn and PublishAckWithinKeptFor), has judged that already.
//
// A duplicate is no error: it comes back Duplicate, with the sequence of the copy the stream
// holds, and Resent where it answers a second send made after the loss of the connection took the
// first send's answer (sendStored). A subject this build stores
// (StreamCaptures) that the deployed stream does not capture, as a read of its subjects that
// started after this call confirms, is refused before anything is sent with
// ErrSubjectNotDeployed, from the judgement PublishAckOn, UndeployedRefusal and PublishRetained
// refuse by (undeployedOnFreshRead), which this function asks once, after checkSubject:
// a hub move's quiesce narrows a role's kept lane so,
// and the same publish made again is stored once the stream
// captures the subject again. A read that cannot be made refuses nothing, and the publish goes
// through JetStream. Its other refusals are checkSubject's and those of every stored publish
// (ErrTooLarge, ErrRefused, ErrPublishDenied, ErrStreamFull), and ErrDuplicateInProcess while a
// clustered stream is still storing an earlier publish under the same id. Any other subject is sent
// over JetStream, so it must be one the deployed stream captures, or nothing answers the publish. A
// failure after a send that nothing answered wraps ErrUnacknowledged, since the stream may hold the
// copy (sendStored).
func (c *Client) PublishStoredAck(ctx context.Context, subject string, item contracts.Envelope, msgID string) (StoredAck, error) {
	return c.publishStoredAck(ctx, subject, item, msgID, nil)
}

// PublishStoredAckKeptFor publishes like PublishStoredAck and stores a positive keep time
// and the send's dedupe key in the keep headers, without changing the envelope.
func (c *Client) PublishStoredAckKeptFor(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep Keep) (StoredAck, error) {
	return c.publishStoredAck(ctx, subject, item, msgID, keep.header())
}

func (c *Client) PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, stream, privateKey string, published func(string, bool, bool, int)) (uint64, error) {
	header := nats.Header{nats.ExpectedStreamHdr: {stream}}
	ack, err := c.publishAckOnAs(ctx, item, true, header, ForwardMsgID(privateKey, item.Topic))
	if err != nil {
		return 0, err
	}
	if published != nil {
		published(item.Topic, ack.Duplicate, ack.Resent, ack.copiedFileBytes)
	}
	return ack.Sequence, nil
}

func (c *Client) publishStoredAck(ctx context.Context, subject string, item contracts.Envelope, msgID string, header nats.Header) (StoredAck, error) {
	if c.withoutStreamSubjects {
		return StoredAck{}, fmt.Errorf("%w: a stored publish on %s", ErrNoStreamSubjects, subject)
	}
	if err := checkSubject(subject); err != nil {
		return StoredAck{}, err
	}
	if c.undeployedOnFreshRead(ctx, c.AskDeployedSubjects(), subject) {
		return StoredAck{}, subjectNotDeployed(subject)
	}
	return c.publishStoredEnvelope(ctx, subject, item, msgID, header)
}

// ErrNoStreamSubjects is the ErrRefused of a stored publish of an envelope (Store, PublishStoredAck,
// PublishStoredAs) on a client made WithoutStreamSubjects: such a client holds none of the
// deployed stream's subjects, which the publish is judged by, so nothing is sent, however often it
// is made.
var ErrNoStreamSubjects error = refusal("the client reads none of the deployed stream's subjects")

func (c *Client) publishStoredEnvelope(ctx context.Context, subject string, item contracts.Envelope, msgID string, header nats.Header) (StoredAck, error) {
	data, err := json.Marshal(item)
	if err != nil {
		return StoredAck{}, err
	}
	msg := &nats.Msg{Subject: subject, Data: data, Header: withMsgID(header, msgID)}
	if err := c.checkSend(msg); err != nil {
		return StoredAck{}, err
	}
	return c.sendStoredWithin(ctx, msg)
}

// PublishStoredAs is PublishStoredAck for a caller that needs no acknowledgement: the listener's
// dead letter of a kept role copy it dropped, stored on the sender's agent subject
// (cmd/listener's endKeptCopyWithDeadLetter), which every listener that sends it publishes under
// one id, so the stream keeps one copy. A duplicate the stream drops counts as published, which is
// the ordinary case for such a letter rather than a fault. Its refusals are PublishStoredAck's,
// ErrSubjectNotDeployed among them.
func (c *Client) PublishStoredAs(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
	_, err := c.PublishStoredAck(ctx, subject, item, msgID)
	return err
}

func (c *Client) publishJetStream(ctx context.Context, item contracts.Envelope, header nats.Header, msgID string) (StoredAck, error) {
	data, err := json.Marshal(item)
	if err != nil {
		return StoredAck{}, err
	}
	if msgID == "" {
		msgID = StoredMsgID(item)
	}
	msg := &nats.Msg{Subject: item.Topic, Data: data, Header: withMsgID(header, msgID)}
	if err := ownTopicTooLarge(int64(len(data)), msg.Header, item.Topic, c.payloadLimit()); err != nil {
		return StoredAck{}, err
	}
	if err := checkSubject(item.Topic); err != nil {
		return StoredAck{}, err
	}
	ack, err := c.sendStoredWithin(ctx, msg)
	if err == nil && header.Get(nats.ExpectedStreamHdr) == "ENVOY_CI_COPIES" {
		// A file-backed JetStream record stores its 22-byte header, four-byte NATS header length and eight-byte checksum.
		ack.copiedFileBytes = 34 + len(msg.Subject) + MessageBytes(msg)
	}
	return ack, err
}

// ErrUnacknowledged is wrapped by the error of a stored publish that failed and may still have put
// its message in the stream: a send went out while its context was live and nothing answered it
// (sendUnanswered). The stream may hold the message, or store it yet from bytes still on their way
// to the server, so a caller that counts what it stored counts this one too (cmd/listener's sender
// limit). It wraps the failure itself, so every comparison the failure answered
// (context.DeadlineExceeded, nats.ErrConnectionClosed, nats.ErrDisconnected and the rest) still holds.
//
// A failure before anything was sent does not wrap it: a subject or an envelope refused before the
// send, a wait for a reconnect that ended before any send, and a context that had already ended,
// under which nats.go sends nothing (publishJetStream). Nor does a server's answer, a refusal (an
// *nats.APIError, ErrStreamFull, ErrDuplicateInProcess) or no stream answering the subject
// (nats.ErrNoStreamResponse), since the stream stored nothing, unless an earlier send of the same
// call went unanswered: then the resend is what the server refused (sendStored). A denied publish
// (ErrPublishDenied) never wraps it, since the grant that denied it denied every send of the call.
// On a client made with WithoutReconnect, a connection found down before the send answers
// ErrConnectionEnded, which does not wrap it.
var ErrUnacknowledged = errors.New("the stream did not acknowledge the publish, so it may hold the message")

func sendUnanswered(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		errors.Is(err, nats.ErrTimeout) || errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, nats.ErrDisconnected) ||
		errors.Is(err, ErrRequestLostWithConnection) && !RequestUnsent(err)
}

func unacknowledged(err error, mayHold bool) error {
	if !mayHold {
		return err
	}
	return fmt.Errorf("%w: %w", ErrUnacknowledged, err)
}

var errHandleReplaced = errors.New("bus: the send's JetStream context is of a connection the client has replaced")

func (c *Client) sendStored(ctx context.Context, msg *nats.Msg) (StoredAck, error) {
	once := msg.Header.Get(nats.ExpectedLastSubjSeqHdr) != "" || msg.Header.Get(nats.MsgIdHdr) == ""
	type answer struct {
		ack *nats.PubAck
		err error
	}
	resent := false
	send := func() (time.Time, *nats.PubAck, error) {
		c.mu.Lock()
		handleConn, js := c.Conn, c.js
		c.mu.Unlock()
		signal := c.refusalSignal()
		if !resent && c.beforeStoredSend != nil {
			c.beforeStoredSend(false)
		}
		out := &nats.Msg{Subject: msg.Subject, Data: msg.Data, Header: maps.Clone(msg.Header)}
		sentAt := time.Now()
		answered := make(chan answer, 1)
		go func() {
			ack, err := RequestOnConnection(ctx, c, func(bound context.Context) (*nats.PubAck, error) {
				if c.Connection() != handleConn {
					return nil, c.lostOrClosed(errHandleReplaced, true)
				}
				return js.PublishMsg(out, nats.RetryAttempts(0), nats.Context(bound))
			})
			answered <- answer{ack: ack, err: err}
		}()
		for {
			select {
			case got := <-answered:
				return sentAt, got.ack, got.err
			case <-signal:
				signal = c.refusalSignal()
				if denied := c.deniedPublish(msg.Subject, sentAt); denied != nil {
					return sentAt, nil, denied
				}
			}
		}
	}
	expected := msg.Header.Get(nats.ExpectedStreamHdr)
	if expected == "" {
		expected = Stream
	}
	willNotTake := func(ctx context.Context) bool {
		return streamWillNotTake(ctx, msg.Subject, c,
			func() (*nats.StreamInfo, error) {
				return c.JS().StreamInfo(expected, nats.Context(ctx))
			},
			func(readCtx context.Context) (bool, error) {
				return refusedBy(c, []string{jsAPI("STREAM.NAMES")}, func() (bool, error) {
					name, err := c.JS().StreamNameBySubject(msg.Subject, nats.Context(readCtx))
					if err != nil {
						return false, err
					}
					return name == expected, nil
				})
			},
		)
	}
	live := false
	sentAgain := func() (time.Time, *nats.PubAck, error) {
		var first time.Time
		ack, err := sentAgainWhileNoStream(ctx, func() (*nats.PubAck, error) {
			live = ctx.Err() == nil
			sentAt, ack, err := send()
			if first.IsZero() {
				first = sentAt
			}
			return ack, err
		}, willNotTake)
		return first, ack, err
	}
	sentAt, ack, err := sentAgain()
	if errors.Is(err, ErrPublishDenied) {
		return StoredAck{}, err
	}
	mayHold := live && sendUnanswered(err)
	var lost *connectionLost
	replaced := errors.As(err, &lost) && lost.cause == errHandleReplaced
	resend := false
	switch {
	case err == nil:
	case !c.withoutReconnect && (replaced || !once && errors.Is(err, nats.ErrConnectionClosed)):
		if c.beforeStoredSend != nil {
			c.beforeStoredSend(true)
		}
		if err := c.connForRequest(ctx); err != nil {
			return StoredAck{}, unacknowledged(err, mayHold)
		}
		resend = true
	case !c.withoutReconnect && !once && !c.lossAtOnce && !LockHeld(ctx) && Reconnected(ctx, err):
		resend = true
	}
	if resend {
		if !nearEnd(ctx) {
			resent = true
			sentAt, ack, err = sentAgain()
			if errors.Is(err, ErrPublishDenied) {
				return StoredAck{}, err
			}
			mayHold = mayHold || live && sendUnanswered(err)
		}
	}
	if err != nil {
		if denied := c.deniedPublish(msg.Subject, sentAt); denied != nil {
			return StoredAck{}, denied
		}
		if c.withoutReconnect && mayHold && errors.Is(err, ErrConnectionEnded) {
			err = nats.ErrConnectionClosed
		}
		return StoredAck{}, unacknowledged(storedRefusal(c.refused(err, msg)), mayHold)
	}
	if msg.Header.Get(nats.ExpectedStreamHdr) != "" && (ack == nil || ack.Stream != expected || ack.Sequence == 0) {
		return StoredAck{}, fmt.Errorf("%w: missing %s stream sequence for %q", ErrUnacknowledged, expected, msg.Subject)
	}
	return StoredAck{Sequence: ack.Sequence, Duplicate: ack.Duplicate, Resent: resent && mayHold}, nil
}

// ErrCursorMoved is wrapped by the error of a PublishCursorAt the stream refused because its
// subject's last sequence was no longer the one the caller read: another writer advanced the
// cursor in between, and this write stored nothing. It is the one failure of that call which says
// the caller lost a race rather than that the bus is unwell, so a caller reads the cursor again
// and decides, where it retries any other failure.
var ErrCursorMoved = errors.New("the cursor moved under this write")

// PublishCursorAt publishes the raw bytes data to the notification stream on subject - bytes of
// the caller's own, not an envelope - only while the stream's last sequence on subject is
// expected, and returns the sequence the stream stored them at. expected is the sequence of the
// message the caller read on subject, and 0 when it read none, which stores only while the stream
// holds nothing there (expectLastSubjectSequence).
//
// It is what the listener's per-role drain cursor is written with. Two listeners draining one role
// at once each read the cursor and write the one after it, and only the first of them may land:
// the second would otherwise move the cursor back over a kept message the first had already
// forwarded, or forward one twice. The loser's error wraps ErrCursorMoved and stored nothing.
// Every other failure keeps the error the publish path reports: ErrPublishDenied for a write the
// connection's user may not make, ErrTooLarge for a subject or body past the server's bounds,
// ErrStreamFull while the stream holds its byte limit, and ctx's error when ctx ends first, which
// wraps ErrUnacknowledged once the write went out, since the stream may then hold it (sendStored).
// A write whose answer the connection's loss took is sent once and answers
// ErrRequestLostWithConnection, wrapped in ErrUnacknowledged. It may have landed, so the caller
// reads the cursor back to tell (cmd/listener's roleKeepLaneCursor.confirm).
func (c *Client) PublishCursorAt(ctx context.Context, subject string, data []byte, expected uint64) (uint64, error) {
	ack, err := c.publishStoredRaw(ctx, subject, data, expectLastSubjectSequence(expected))
	if err != nil {
		return 0, cursorMoved(err)
	}
	return ack.Sequence, nil
}

func expectLastSubjectSequence(expected uint64) nats.Header {
	return nats.Header{nats.ExpectedLastSubjSeqHdr: []string{strconv.FormatUint(expected, 10)}}
}

// PublishRetained publishes data, bytes of the caller's own rather than an envelope, to subject on
// the notification stream within ctx's bound as PublishCursorAt's, and returns the stream's
// acknowledgement, as PublishStoredAck does for an envelope. subject must be one this build stores
// (StreamCaptures), and any other is refused here before anything is sent, whatever the deployed
// stream captures: this check reads only the subjects this build compiles, and JetStream answers a
// publish to a subject no stream captures only with "no responders", or not at all. A subject this
// build stores that the deployed stream does not capture, as a read of its subjects that started
// after this call confirms, is refused before anything is sent with an error wrapping
// ErrSubjectNotDeployed, from the judgement PublishAckWithin refuses an envelope's topic by
// (undeployedOnFreshRead): a hub move's quiesce narrows the stream so, and the same publish made
// again is stored once the stream captures the subject again. A read that cannot be made refuses
// nothing, and the publish goes through JetStream. A msgID that is not empty is the publish's
// Nats-Msg-Id, so the stream keeps one copy of every publish under it within its duplicate window,
// and a publish under one it already holds comes back Duplicate, with the sequence of that copy,
// and Resent where it answers a second send made after the loss of the connection took the first
// send's answer (sendStored). The listener hands a stopped Legion agent's message to its daemon
// this way (cmd/listener/legion_handoff.go), under a MsgId every listener derives alike, so the
// copies two listeners publish for one bus message collapse. Its other refusals are
// checkSubject's (ErrTooLarge, ErrInvalidSubject), publishStoredRaw's ErrTooLarge for data that
// its Nats-Msg-Id header takes past the server's max payload, and sendStored's: ErrPublishDenied,
// ErrTooLarge, ErrStreamFull, ErrDuplicateInProcess while a clustered stream is still storing an
// earlier publish under the same id, and ctx's error when ctx ends first; a failure after a send
// nothing answered wraps ErrUnacknowledged, since the stream may hold the copy.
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
	return c.publishStoredRaw(ctx, subject, data, msgIDHeader(msgID))
}

func (c *Client) publishStoredRaw(ctx context.Context, subject string, data []byte, header nats.Header) (StoredAck, error) {
	if err := checkSubject(subject); err != nil {
		return StoredAck{}, err
	}
	msg := &nats.Msg{Subject: subject, Data: data, Header: header}
	if err := c.checkSend(msg); err != nil {
		return StoredAck{}, err
	}
	ctx, cancel := c.publishAcknowledgementClock.WithTimeout(ctx, publishBound)
	defer cancel()
	if err := c.connForRequest(ctx); err != nil {
		return StoredAck{}, err
	}
	msg.Data = bytes.Clone(data)
	return c.sendStored(ctx, msg)
}

func (c *Client) sendStoredWithin(ctx context.Context, msg *nats.Msg) (StoredAck, error) {
	ctx, cancel := c.publishAcknowledgementClock.WithTimeout(ctx, publishBound)
	defer cancel()
	if err := c.connForRequest(ctx); err != nil {
		return StoredAck{}, err
	}
	return c.sendStored(ctx, msg)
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

// PublishCoreContext publishes item directly to subject under ctx, confirming the server accepted
// it (publishConfirmed), so a nil error means it did: a publish NATS denies (a permissions
// violation of a per-client grant), a flush that fails and a publish the server cannot be shown
// to have accepted all return an error. The subject can differ from item.Topic when an
// authoritative router forwards an envelope while retaining its original topic for the recipient.
//
// ctx is the publish's bound, so it is both what the wait for a reconnect ends with and the window
// publishConfirmed flushes and confirms within. A caller answering inside a deadline of its own
// (the listener's routes: a publish through PublishAckWithinKeptFor, PublishAckOn or
// PublishEachWithin) is held past it
// only by the publish's and the flush's waits for nats.go's connection lock, which they take
// before they wait on ctx: a publish made while a reconnect's handshake holds that lock waits for
// the attempt (readWithin lists such calls).
// The bound taken below is the earlier of ctx's own deadline and publishBound, since WithTimeout
// keeps the parent's deadline when that is the earlier one; publishBound is what bounds a caller
// that passed none.
//
// A message past the server's max payload is ErrTooLarge before anything below reads ctx
// (checkSend). A ctx that has ended puts nothing on the wire: ensureConnWithContext returns its
// error rather than wait for a reconnect or dial one, and publishConfirmed refuses it immediately
// before the publish, which also catches a cancel that lands as a reconnect completes. A deadline
// arrives spent through publishHandler (cmd/listener/api.go), whose reads before the publish (the
// sender stamp's) share the route's deadline with it.
//
// A publish nats.go refused for the close of the connection it was made on, which it refuses
// before writing anything, and a flush it answered with that close, a drop while the flush's PONG
// was due among them (nats.go clears the pending flushes with nats.ErrConnectionClosed at a drop
// and at a close), answer the loss of that connection on a client still running (lostIfClosed):
// unsent for the refused publish, sent for the failed flush, since the publish before it was
// written. The caller retries once the connection is back (Reconnected), where nats.go's
// nats.ErrConnectionClosed would read as lasting. A stopped client's close stays that error.
func (c *Client) PublishCoreContext(ctx context.Context, subject string, item contracts.Envelope) error {
	if err := checkSubject(subject); err != nil {
		return err
	}
	data, err := json.Marshal(item)
	if err != nil {
		return err
	}
	msg := &nats.Msg{Subject: subject, Data: data}
	if err := c.checkSend(msg); err != nil {
		return err
	}
	ctx, cancel := clock.WithShownTimeout(c.ownClock(), ctx, publishBound)
	defer cancel()
	if err := c.ensureConnWithContext(ctx); err != nil {
		return err
	}
	conn := c.Connection()
	err = c.publishConfirmed(ctx, conn, msg, conn.PublishMsg)
	if err == nil || errors.Is(err, ErrPublishUnconfirmed) {
		return err
	}
	var flush flushFailed
	return c.lostIfClosed(err, conn, !errors.As(err, &flush))
}

// ForwardMsgID is the Nats-Msg-Id of an envelope sent to subject under key: the key, a colon,
// and the subject. The caller supplies the key: an explicit caller key, the key MsgIDKey gives for
// a dedupe key that names the message (KeyNamesTheMessage), or the envelope's own event id
// otherwise (StoredMsgID). A publish and a window's PublishAsync use it so each topic keeps its own
// copy. A forward passes it to StartRequestStoredWithin: a repeat on the same
// subject is stored once within the stream's duplicate window, while another subject retains
// another copy.
func ForwardMsgID(key, subject string) string {
	return key + ":" + subject
}

// MsgKey is the key a Nats-Msg-Id of an envelope is made from where the id is made from its key
// (MsgIDKey), and the key the listener's delivery caches and the publish route's record hold the
// envelope's delivery entries under. Its field is unexported, so MsgIDKey is the only thing that
// builds a key with a value (any package can still write the zero MsgKey{}): such an entry cannot
// be handed an envelope's raw dedupe key, which for a Legion daemon outbox key would put two
// distinct messages under one key, or one message under two. The route's record of a forward is
// keyed by a string of its own (forwardRequest in cmd/listener).
type MsgKey struct{ key string }

// String is the key's text, as a Nats-Msg-Id is made from it (ForwardMsgID, KeptMsgID).
func (k MsgKey) String() string { return k.key }

// MsgIDKey is the key a Nats-Msg-Id of item is made from where the id is made from item's key, not
// its event id (ForwardMsgID, KeptMsgID), except a takeover's kept copy of a role forward and the
// withdrawal mark of a late forward, whose id is made from the forward's dedupe key without its
// forward mark and the forward's stream sequence (takenFrameMsgID in cmd/listener); and it is the
// key the listener's records of what a session took hold item under: item's dedupe key, and for a
// Legion daemon outbox key (contracts.IsLegionOutboxKey) that key, '#' and the hex SHA-256 of the
// content its sender chose, its payload_summary and payload.
//
// The entire outbox key is retained, whether it is a legacy row id or also carries the row's
// creation time. A new store can reuse a legacy row id, and any caller of the publish route can
// choose an outbox key, so the id also includes the content. A retry under the same key and with
// the same row bytes gets the same id. The summary's byte length goes first, so splitting the
// same bytes differently between the summary and the payload gives a different digest.
func MsgIDKey(item contracts.Envelope) MsgKey {
	if !contracts.IsLegionOutboxKey(item.DedupeKey) {
		return MsgKey{key: item.DedupeKey}
	}
	content := strconv.AppendInt(make([]byte, 0, 21+len(item.PayloadSummary)+len(item.Payload)), int64(len(item.PayloadSummary)), 10)
	content = append(content, ':')
	content = append(content, item.PayloadSummary...)
	content = append(content, item.Payload...)
	sum := sha256.Sum256(content)
	return MsgKey{key: item.DedupeKey + "#" + hex.EncodeToString(sum[:])}
}

// KeyNamesTheMessage is whether a Nats-Msg-Id of item is made from its key (MsgIDKey) rather than
// its event id: its dedupe key names its event (contracts.DedupeKeyNamesTheUpstreamEvent) or is a
// Legion daemon outbox key (contracts.IsLegionOutboxKey). Any other key is its sender's choice,
// which two distinct messages can share. It is the one rule both a publish on its own topic
// (StoredMsgID) and the listener's role forward (roleForward.msgID in cmd/listener) name their
// stored copy by.
func KeyNamesTheMessage(item contracts.Envelope) bool {
	return contracts.DedupeKeyNamesTheUpstreamEvent(item) || contracts.IsLegionOutboxKey(item.DedupeKey)
}

// KeptMsgID is the Nats-Msg-Id of the kept copy of a role message whose dedupe key is dedupeKey:
// its forward id on that role's kept subject (ForwardMsgID, KeptRoleSubject). Every
// listener of the deployment takes the same raw role publish on its own role-lane subscription,
// so each of them may find the role undeliverable and write a kept copy of that one message.
// Under one id the stream's duplicate window collapses those copies into the single stored copy
// the next holder of the role is handed.
func KeptMsgID(dedupeKey, role string) string {
	return ForwardMsgID(dedupeKey, KeptRoleSubject(role))
}

// StoredMsgID is the message id an envelope is stored under on its own topic, for
// publishJetStream and a window's PublishAsync. A key that names the message (KeyNamesTheMessage)
// deduplicates every envelope of it, under the key MsgIDKey gives, with the topic: a key naming its
// upstream event (contracts.DedupeKeyNamesTheUpstreamEvent), every envelope of that event, because
// one upstream event can be published on several topics under one key and each copy must be
// retained; a Legion daemon outbox key, every envelope of the same key and content. Any other key
// can name distinct events, so only this envelope's event id and topic deduplicate its repeated
// sends. An envelope with no such id, and every delivery exception, gets none and is sent once
// (sendStored): exceptions are distinct reports, not deduplicated copies. Every size check of such
// a publish counts it, cmd/listener's send route's check of a connected_only role send among them
// (TooLargeToStore).
func StoredMsgID(item contracts.Envelope) string {
	if strings.HasPrefix(item.Topic, ExceptionTopicPrefix) {
		return ""
	}
	if KeyNamesTheMessage(item) {
		return ForwardMsgID(MsgIDKey(item).String(), item.Topic)
	}
	if strings.TrimSpace(item.EventID) == "" {
		return ""
	}
	return ForwardMsgID(item.EventID, item.Topic)
}

// ErrNoForwardMsgID is the ErrRefused of a forward sent with no Nats-Msg-Id. A forward's one
// lasting copy is the stored one, so the name the stream keeps it under is what holds it to one
// copy per message and recipient however often the forward is sent, and every caller has that
// name (ForwardMsgID). An unnamed forward is stored again by every attempt, so
// StartRequestStoredTo refuses it rather than send it, as a window's Request does
// (RequestOptions.MsgID).
var ErrNoForwardMsgID error = refusal("a forward without a " + nats.MsgIdHdr)

// ErrForwardNotStored is returned by a forward's Wait when the stream's acknowledgement that it
// stored the forward did not arrive before the deadline, or came back as the stream's error: the
// forward's one lasting copy, which the holder's session consumer delivers, is missing. The
// forward does not count as delivered; the listener reports it delivery_failed.
var ErrForwardNotStored = errors.New("bus: the stream did not acknowledge storing the forward")

// StartRequestStoredTo publishes a forward of item to subject and returns once the server has it,
// leaving the wait for the stream's acknowledgement to the returned forward's Wait, so a caller
// can publish forwards in order on one goroutine and wait for each on another. The window,
// timeout, starts with this call. Every holder is reached this way: no session subscribes to its
// agent subject any more, so the forward's one lasting copy is the stored one, which the holder's
// session consumer delivers through the listener's relay, with acknowledgement and redelivery.
// A positive keep time adds the two keep headers so a later takeover can copy them.
//
// The forward carries msgID as its Nats-Msg-Id header, and an empty msgID is refused
// ErrNoForwardMsgID before anything is sent. A sender that forwards one
// envelope again under one MsgId until it is stored leaves the stream one copy per message and
// recipient, however many attempts it makes, and the stream acknowledges each repeat as a
// duplicate, which counts as stored. An error here is the publish's own, before any reply could
// arrive (a refused, denied or invalid forward, a connection that never came back within
// timeout), or the loss of its connection in its flush (ErrRequestLostWithConnection, sent). A
// forward that loss cut off whose acknowledgement is already in its inbox is returned instead, and
// its Wait answers that acknowledgement. Every returned forward must be waited for, which releases
// its reply subscription. A forward is held to the physical limit alone: the kept lane and role
// lane also forward messages whose sender is not waiting. A waiting sender asks
// RelayFrameTooLarge of the forward first.
//
// This duration form stays for package tests; production callers retain their own ctx through
// StartRequestStoredWithin and Wait.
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

// StartRequestStoredWithin is StartRequestStoredTo with the forward's window given as ctx, the
// caller's own bound, rather than as a duration: the publish and its confirmation end when ctx
// does, and so does Wait's read of the stream's acknowledgement (NextMsgWithContext), on whichever
// clock made ctx. ctx must report a deadline: the publish's confirmation reads ctx.Deadline() and
// takes a context that reports none as a window already spent (publishConfirmed, windowSpent),
// so a context a fake made, which keeps its deadline to itself, is passed shown one
// (clock.WithShownDeadline). ctx must stay live until Wait returns. A ctx marked as made under a
// lock of its caller's (WithLockHeld) is admitted as every request under it is (connForRequest):
// a forward made while the connection is down sends nothing and answers the loss at once, unsent,
// rather than wait for the connection with that lock held.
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
	forward := &nats.Msg{Subject: subject, Data: data, Header: forwardHeader(msgID, keep)}
	if err := c.checkSend(forward); err != nil {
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
	forward.Reply = conn.NewInbox()
	replies, err := conn.SubscribeSync(forward.Reply)
	if err != nil {
		return nil, c.refusedAtSend(subject, err)
	}
	requestCtx, stopWatching := watch.bound(ctx)
	err = c.publishConfirmedOn(ctx, requestCtx, watch, forward)
	stopWatching()
	if err != nil && !errors.Is(err, ErrPublishUnconfirmed) {
		if queued, _, pendingErr := replies.Pending(); errors.Is(err, ErrRequestLostWithConnection) && pendingErr == nil && queued > 0 {
			return &PendingForward{replies: replies, watch: watch, unconfirmed: err}, nil
		}
		endReplies(replies, false)
		return nil, err
	}
	return &PendingForward{replies: replies, watch: watch, unconfirmed: err}, nil
}

// PendingForward is a forward StartRequestStoredTo or StartRequestStoredWithin published, whose
// replies Wait reads.
type PendingForward struct {
	replies     *nats.Subscription
	watch       connWatch
	ctx         context.Context
	deadline    time.Time
	unconfirmed error
}

// Wait reads the forward's replies until the stream has acknowledged storing it or its window
// ends, releases its reply subscription (endReplies), and returns the stream's acknowledgement:
// the sequence of the copy it holds under the forward's Nats-Msg-Id, and Duplicate where an
// earlier forward stored that copy. No acknowledgement within the window is ErrForwardNotStored,
// wrapping, when publishConfirmed could not confirm the publish, the reason for that. The stream's
// error answer, the server's no-responders answer (nothing captured the subject), and the stream's
// duplicate acknowledgement that names no sequence are each ErrForwardNotStored wrapping that
// answer. A clustered stream's refusal of a forward whose Nats-Msg-Id an earlier forward still has
// in process wraps ErrDuplicateInProcess too, since the same forward sent again once the earlier
// one is stored is acknowledged as its duplicate (cmd/listener's publishPastInProcess). The
// duplicate that names no sequence wraps ErrDuplicateWithoutSequence, which says the stream
// answered and no later reply comes, so a caller that answers for the forward can say so at once
// rather than wait out its window. Any other reply is not the stream's acknowledgement and is
// passed over.
//
// A connection loss ends the wait with ErrRequestLostWithConnection on a running client, or
// nats.ErrConnectionClosed on a stopped one. An acknowledgement already in the inbox wins over
// that loss. The deadline still answers ErrForwardNotStored.
//
// Wait unsubscribes on its caller's goroutine only for a reply it took while the connection was
// still in the life replies was subscribed in. Once nats.go reports the connection lost, a
// reconnect's handshake can hold nats.go's connection lock, which the unsubscribe waits for. So a
// reply taken then, also one that was waiting in the inbox, ends the inbox off that goroutine.
func (f *PendingForward) Wait() (StoredAck, error) {
	replied := false
	defer func() { endReplies(f.replies, replied && lifeCurrent(f.watch.life)) }()
	deadlineCtx := f.ctx
	if deadlineCtx == nil {
		var cancel context.CancelFunc
		deadlineCtx, cancel = context.WithDeadline(context.Background(), f.deadline)
		defer cancel()
	}
	bounded, stop := f.watch.bound(deadlineCtx)
	defer stop()
	for {
		response, err := f.replies.NextMsgWithContext(bounded)
		if err != nil {
			if named, lost := f.watch.lossOf(deadlineCtx, bounded, err); lost {
				response = readyReply(f.replies)
				if response == nil {
					return StoredAck{}, named
				}
				err = nil
			} else if deadlineCtx.Err() != nil || errors.Is(err, nats.ErrTimeout) {
				break
			}
		}
		if err != nil {
			if errors.Is(err, nats.ErrNoResponders) {
				replied = true
				return StoredAck{}, fmt.Errorf("%w: %w", ErrForwardNotStored, err)
			}
			return StoredAck{}, err
		}
		ack, ok := readPublishAcknowledgement(response.Data)
		if !ok {
			if ack.Stream != "" && ack.Duplicate {
				replied = true
				return StoredAck{}, fmt.Errorf("%w: %w", ErrForwardNotStored, ErrDuplicateWithoutSequence)
			}
			continue
		}
		replied = true
		if ack.Error != nil {
			return StoredAck{}, fmt.Errorf("%w: %w", ErrForwardNotStored, duplicateInProcess(ack.Error))
		}
		return StoredAck{Sequence: ack.Seq, Duplicate: ack.Duplicate}, nil
	}
	if f.unconfirmed != nil {
		return StoredAck{}, fmt.Errorf("%w: %w", ErrForwardNotStored, f.unconfirmed)
	}
	return StoredAck{}, ErrForwardNotStored
}

// ErrDuplicateWithoutSequence is wrapped by a forward's Wait when the stream answered it as a
// duplicate of a copy it named no sequence of, so no copy can be read back (PendingForward.Wait).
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
