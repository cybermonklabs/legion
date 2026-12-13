package bus

import (
	"cmp"
	"context"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/clock"
)

// ConnectOption configures a client: Connect and ConnectOwningStream take every one. Dial takes
// only the DialOptions among them.
type ConnectOption interface{ apply(*connectOpts) }

// DialOption is a ConnectOption Dial honours too: WithConnectInBackground, WithSilentCutDetection,
// WithSilentCutPingInterval, WithPromptReconnect, WithWriteDeadline, WithInboxPrefix, WithLogger,
// WithReconnectErrClock, WithClock, WithDialClock, WithReconnectWait and WithRedialWait. Dial's
// name and environment are its parameters, so WithName and WithEnvironment are not DialOptions,
// and neither are the options of a client's JetStream (WithReplicas, WithPublishAcknowledgementClock).
type DialOption func(*connectOpts)

func (o DialOption) apply(opts *connectOpts) { o(opts) }

// clientOption is a ConnectOption only Connect and ConnectOwningStream honour.
type clientOption func(*connectOpts)

func (o clientOption) apply(opts *connectOpts) { o(opts) }

type connectOpts struct {
	name                        string
	replicas                    int
	streamMaxBytes              int64
	keepInterval                time.Duration
	keepClock                   clock.Clock
	pullClock                   clock.Clock
	keptBuckets                 []string
	copiedBucketNoGrantBackoff  time.Duration
	publishAcknowledgementClock AcknowledgementClock
	reconnectErrClock           func() time.Time
	windowClock                 clock.Clock
	environment                 func(string) (string, bool)
	streamSubjectsRefresh       time.Duration
	reconnectWaitTick           func()
	beforeStoredSend            func(resend bool)
	beforeRequestSend           func()
	beforeRequestFlush          func()
	beforeRequestWait           func(loss <-chan struct{})
	beforeCoreSendFlush         func()
	afterCoreSendFlush          func()
	signalledRecordRead         func(found error)
	watchWentOn                 func()
	afterPublishTransport       func(topic string, jetStream bool)
	publishAttempt              func(subject string)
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
	// logger is where the client and its connections write their lines (WithLogger):
	// followsDefault, which writes where slog.Default() points at each line, when no option names
	// one.
	logger          *slog.Logger
	keeperStepGuard time.Duration
	// startGuard is WithStartHangGuard's start's hang guard, zero or less for startHangGuard.
	startGuard time.Duration
	// bucketReadTimeout is WithBucketReadTimeout's bound of a bucket read the bus bounds itself,
	// zero or less for RequestTimeout.
	bucketReadTimeout time.Duration
	// credentialWait, credentialRefused and credentialAdmitted are WithCredentialWait's bound and
	// reports, startClock the clock that start reads and waits on (WithStartClock; clock.Real by
	// default), and startCheck WithStartCheck's check.
	credentialWait     time.Duration
	credentialRefused  func(error)
	credentialAdmitted func()
	startClock         startClock
	startCheck         func(*Client) error
	closedHook         func()
	closeSettleBound   time.Duration
	// clock is WithClock's clock and dialClock WithDialClock's, each clock.Real once
	// parseConnectOptions has run; reconnectWait and requestWait are WithReconnectWait's and
	// WithRequestWait's waits, zero for the bus's own; and connectedVersion is
	// withConnectedVersion's read of the server's version, nil for natsversion.ConnectedVersion.
	clock            clock.Clock
	dialClock        clock.Clock
	reconnectWait    time.Duration
	requestWait      time.Duration
	connectedVersion func(context.Context, *nats.Conn) (string, error)
}

// connectionSettings is what every connection of a client applies after envoy's own options
// (connectTrying): the NATS credential names (credential, nil for none), the pings of
// WithSilentCutDetection, the redial waits of WithPromptReconnect (handed to WithRedialWait's
// take when one is set), the write deadline of WithWriteDeadline, the inbox prefix of
// WithInboxPrefix and the reconnect wait of WithReconnectWait, each when the client asked for it.
func (o connectOpts) connectionSettings(credential nats.Option) nats.Option {
	settings := []nats.Option{credential}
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

// parseConnectOptions applies options over the defaults every connect starts from.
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

// connectionBuild is the build every connection of this binary names after its name
// (buildversion.ConnectionBuild): legion@<commit>, or "" for a build that holds no commit. A test of
// this package replaces it.
var connectionBuild = buildversion.ConnectionBuild

// PrivacyRequiredSuffix is natsgrant.PrivacyRequiredSuffix, spelled here because natsgrant imports
// this package and this one cannot import it back; natsgrant's tests hold the two equal. The auth
// service admits a listener on a hub with private projects only when its client name ends with
// it, so connectionName keeps it last.
const PrivacyRequiredSuffix = " privacy-required"

// connectionName is the name a connection presents: the client's name, then a space and this
// binary's build when it has one, before PrivacyRequiredSuffix when the client's name ends with it
// (`<name> legion@<commit> privacy-required`). legacy-subjects-gate.sh reads each connection's
// build from the end of its name in the hub's census of connections ($SYS.REQ.SERVER.PING.CONNZ),
// the last word or the one before a trailing privacy-required, and a connection that names none
// keeps the gate from opening.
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

// streamConfig is the stream ConnectOwningStream ensures: streamCfg at the deployment's replica
// count and byte limit.
func (o connectOpts) streamConfig() nats.StreamConfig {
	cfg := *streamCfg
	cfg.Replicas = o.replicas
	cfg.MaxBytes = o.streamMaxBytes
	return cfg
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

// WithPublishAttempt calls attempt once for each call of each publish entry point of the client:
// Send, RequestCore, every Client method named Publish…, Store…, StartRequestStored… or Write…
// except the predicate PublishTakesJetStream, and a publish window's PublishAsync,
// PublishStoredAsync and Request. It receives the physical subject that call publishes on, at the
// call's start: before any refusal of the subject, the encoding, the wait for a connection, the
// payload's size, a subject the deployed stream does not capture or a spent window, and whatever
// the call's outcome. It counts attempts, not sends: a resend inside one call is the same attempt,
// and an attempt refused before anything was sent is one too. It runs on the caller's goroutine,
// so it must not block. The listener counts its role lane's, takeover lane's and role exception
// lane's attempts with it (cmd/listener's role retirement counts).
func WithPublishAttempt(attempt func(subject string)) ConnectOption {
	return clientOption(func(o *connectOpts) { o.publishAttempt = attempt })
}

// WithStreamMaxBytes sets the deployment's byte limit, StreamMaxBytesEnvVar, for the stream
// ConnectOwningStream ensures: the stream's MaxBytes at create, and the limit a deployed stream with
// a smaller one or none is raised to, at the start (ensureStreamWithConfig) and by the client's
// keeper after it (keepStream). Neither ever lowers a deployed limit, so an operator's raise of a
// full stream stands and programs with different limits leave the largest; lowering one is an
// operator step once every program's setting is lowered. A full stream refuses a new publish
// (ErrStreamFull) and keeps every stored message, which leaves only by age, so the limit must sit
// above what the stream takes in its age. 0, the default, sets none: the stream is created with no
// byte limit, and a deployed stream keeps the limit it has.
func WithStreamMaxBytes(n int64) ConnectOption {
	return clientOption(func(o *connectOpts) { o.streamMaxBytes = n })
}

// WithKeptBuckets names the KV buckets this program opens with EnsureKeyValue at the deployment's
// replica count, which the keeper of a ConnectOwningStream client raises back to WithReplicas'
// count each period (keep). Each name must be a bucket the program's NATS grant covers: the
// keeper reads and updates each one's stream. A named bucket that does not exist yet is skipped
// until the program creates it.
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
// wait's own waits stay on WithStartClock's, the keeper's period on WithKeepClock's and a publish
// window's on WithWindowClock's. nil keeps clock.Real. A test hands it a clocktest.Fake, which
// reports each wait the client arms (Armed, AwaitArmedAt), and moves the fake past a wait once the
// code has armed it, rather than wait it out. It is exported for the tests of the programs that
// connect through this package, as WithKeepInterval is: no deployment sets it, and no caller
// outside a test may.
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
// (ensureConnWithContext), the MaxWait RequestTimeout gives the stream message reads of a KV
// handle on the client's connection (WithStreamMessageReads, newStreamMessageReads), and the
// MaxWait of the marker read a KV handle's GetLatest makes on a key Get found none of
// (newestMarker), all of which take it through jetStreamWait. Outside jetStreamWait it also sets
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
// WatchFilteredKeys), in place of nats.go's own five seconds, on the client's clock (WithClock),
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

// WithStartCheck has the constructor's start in the foreground (Connect's or ConnectOwningStream's)
// run check on the client each of its tries made, once that client has connected (and an owning
// client has ensured the stream), before the constructor returns it. An error from check closes the
// client, which stops everything it runs, and fails the try: with WithCredentialWait, an error that
// is a refusal of the credential (credentialRefusal: an authorization refusal, or a request the
// grant refuses, ErrPublishDenied) is waited out as a refusal of the connect is, and any other ends
// the start at once (endsStart); without it, the constructor returns the error. A start in the
// background (WithConnectInBackground) returns before it has connected, so it runs no check.
//
// cmd/listener's edge listener passes it, with its read of the stream (edgeStreamPresent): its grant
// may only read the stream, so that read is its start's step on the stream, as the ensure is an
// owning client's.
func WithStartCheck(check func(*Client) error) ConnectOption {
	return clientOption(func(o *connectOpts) { o.startCheck = check })
}
