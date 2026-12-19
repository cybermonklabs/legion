package bus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"math/rand/v2"
	"net"
	"sync"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/natsconn"
)

// reconnectErrThrottle lets the first failed reconnect attempt of an outage through and then one
// per natsconn.ReconnectErrorInterval of its clock. now is the clock so a test can pass a fake
// one: ./internal/bus runs under -race with parallel tests, so there is no package-level clock any
// test could swap.
type reconnectErrThrottle struct {
	mu   sync.Mutex
	now  func() time.Time
	last time.Time
}

// allow reports whether this failure is logged: the first one is, and after it only one per
// natsconn.ReconnectErrorInterval.
func (t *reconnectErrThrottle) allow() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	at := t.now()
	if !t.last.IsZero() && at.Sub(t.last) < natsconn.ReconnectErrorInterval {
		return false
	}
	t.last = at
	return true
}

// reset forgets the last allowed failure, so the first failure of the next outage is logged at
// once rather than swallowed by the previous outage's minute.
func (t *reconnectErrThrottle) reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.last = time.Time{}
}

// newReconnectErrThrottle is a throttle on now, time.Now when now is nil.
func newReconnectErrThrottle(now func() time.Time) *reconnectErrThrottle {
	if now == nil {
		now = time.Now
	}
	return &reconnectErrThrottle{now: now}
}

// WithSilentCutDetection uses silentCutPingInterval by default and always uses
// silentCutMaxPingsOut. nats.go counts a ping out at each interval and declares the connection
// stale on the interval that would put a third one out, and any PONG clears the count, so a
// server that stops answering is found two to three seconds later: inside the five seconds
// envoy-dispatch's /healthz has to report it in, while a PONG may still take two seconds before
// a loaded server is taken for a cut one. A connection that is cut reconnects as one whose server
// closed it does.
const (
	silentCutPingInterval = time.Second
	silentCutMaxPingsOut  = 2
)

// detectSilentCuts returns the nats.Option WithSilentCutDetection adds to every connection of a client.
func detectSilentCuts(interval time.Duration) nats.Option {
	if interval <= 0 {
		interval = silentCutPingInterval
	}
	return func(o *nats.Options) error {
		o.PingInterval = interval
		o.MaxPingsOut = silentCutMaxPingsOut
		return nil
	}
}

// The waits of WithPromptReconnect (promptRedialWait): the first redial of an outage is at once
// but for promptRedialJitter, which keeps two replicas from dialling in the same instant; each
// later wait is drawn anew between half and all of a bound that starts at promptRedialBase and
// doubles with each redial up to promptRedialCap.
const (
	promptRedialJitter = 50 * time.Millisecond
	promptRedialBase   = 250 * time.Millisecond
	promptRedialCap    = 2 * time.Second
)

// promptRedialWait is a connection's wait, made WithPromptReconnect, in the pass'th round of an
// outage's dials over the servers of its pool. The connection's CustomReconnectDelayCB draws it:
// nats.go calls it once each round, with the round's number counted from 1 again in each outage,
// so the waits start over at every connect (nats.go v1.55.0 doReconnect, :3413 and :3480-3528).
// With one server it is the wait before each redial; a pool of n servers is dialled n times for
// each wait. draw returns a number in [0, n) uniformly: rand.Int64N, or a test's own.
func promptRedialWait(pass int, draw func(n int64) int64) time.Duration {
	if pass <= 1 {
		return time.Duration(draw(int64(promptRedialJitter)))
	}
	bound := promptRedialBase
	for round := 2; round < pass && bound < promptRedialCap; round++ {
		bound = min(bound*2, promptRedialCap)
	}
	return bound/2 + time.Duration(draw(int64(bound/2)))
}

// promptRedial is the nats.Option WithPromptReconnect adds to every connection of a client.
// It draws each wait with promptRedialWait. When take (WithRedialWait) is set, it hands take
// the pass and the drawn wait and waits what take returns.
func promptRedial(take func(pass int, wait time.Duration) time.Duration) nats.Option {
	return func(o *nats.Options) error {
		o.CustomReconnectDelayCB = func(pass int) time.Duration {
			wait := promptRedialWait(pass, rand.Int64N)
			if take != nil {
				return take(pass, wait)
			}
			return wait
		}
		return nil
	}
}

// allOf applies each option that is not nil, in order.
func allOf(options ...nats.Option) nats.Option {
	return func(o *nats.Options) error {
		for _, option := range options {
			if option == nil {
				continue
			}
			if err := option(o); err != nil {
				return err
			}
		}
		return nil
	}
}

// connectInBackground is the nats.Option WithConnectInBackground adds to the first connection of a
// client, the one its constructor returns, and to no replacement ensureConnWithContext dials. nats.go
// returns that connection whether or not a server answered and connects it in place, retrying as
// it reconnects, forever (MaxReconnect -1), and never closes it over a refused credential: by
// default it closes a connection the same server refuses twice in a row, which here would leave the
// process with no bus until a recovery found it. connected runs on the first connection, after
// nats.go has sent the core subscriptions made before it.
//
// A refusal of the credential (authorizationRefusal) is logged at ERROR, at most once per
// natsconn.ReconnectErrorInterval of refusals: a refusal that lasts is a grant someone has to fix,
// and nats.go retries it about once a second (every 1 to 2 s at WithPromptReconnect's cap,
// promptRedialWait). Once the connection has connected, nats.go reports each refusal to the async
// error callback, which takes the line here in place of its own; before then it reports none, and
// reportRefusalsUntilConnected logs them on the same throttle.
//
// Its callbacks write no line on nats.go's callback goroutine, as none of options' does: each
// hands its line to lines, the writer of the connection's lines that options' callbacks hand
// theirs to as well (connectFirstInBackground), so those lines are written in one order with the
// connection's other lines.
func connectInBackground(lines *callbackLines, name string, urls []string, refusals *reconnectErrThrottle, connected func(*nats.Conn)) nats.Option {
	return func(o *nats.Options) error {
		o.RetryOnFailedConnect = true
		o.IgnoreAuthErrorAbort = true
		connectedCB, reconnectedCB, report := o.ConnectedCB, o.ReconnectedCB, o.AsyncErrorCB
		o.ConnectedCB = func(nc *nats.Conn) {
			// The connection's own report comes first (options' ConnectedCB, which records it for
			// the client's connected flag, Client.noteConnection), so a held first-connect callback
			// (HoldFirstConnectForTest) holds what the client does with the connection, not the
			// flag that says nats.go connected it.
			if connectedCB != nil {
				connectedCB(nc)
			}
			if gate := firstConnectGate.Load(); gate != nil {
				<-*gate
			}
			refusals.reset()
			// Read before the connection is reported, as ReconnectedCB reads it (options).
			server := natsconn.ServerPosition(urls, nc.ConnectedUrl())
			if connected != nil {
				connected(nc)
			}
			lines.hand(slog.LevelInfo, "envoy nats connected", slog.String("name", name), slog.String("server", server))
		}
		o.ReconnectedCB = func(nc *nats.Conn) {
			refusals.reset()
			if reconnectedCB != nil {
				reconnectedCB(nc)
			}
		}
		o.AsyncErrorCB = func(nc *nats.Conn, sub *nats.Subscription, err error) {
			if authorizationRefusal(err) {
				if refusals.allow() {
					lines.hand(slog.LevelError, refusalLine, refusalAttrs(name, urls, err)...)
				}
				return
			}
			if report != nil {
				report(nc, sub, err)
			}
		}
		return nil
	}
}

// reportRefusalsUntilConnected logs each refusal of the credential while nc makes its first
// connection, at ERROR and on refusals' throttle, and returns once nc has connected or closed.
// nats.go v1.55.0 told no callback of a refusal before a connection had first connected (it
// reported only a dial that failed, through ReconnectErrCB); since v1.56.0 it hands the refusal to
// ReconnectErrCB too (doReconnect, nats-io/nats.go#2229), which logs a failed reconnect attempt at
// WARN by its class, not a refusal of the credential. nats.go keeps the refusal as the
// connection's last error until its next attempt, a reconnect wait later, so a read each second
// sees every run of refusals.
func reportRefusalsUntilConnected(logger *slog.Logger, nc *nats.Conn, name string, urls []string, refusals *reconnectErrThrottle) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for !nc.IsConnected() && !nc.IsClosed() {
		if err := nc.LastError(); authorizationRefusal(err) && refusals.allow() {
			logRefusal(logger, name, urls, err)
		}
		<-ticker.C
	}
}

// connectFirstInBackground makes the connection a constructor returns with WithConnectInBackground.
// dial connects with the option it is handed added to the constructor's own settings, and here
// that option is connectInBackground, so nats.go dials alone until the connection first connects.
// The refusals of the credential before then are logged by reportRefusalsUntilConnected, on the
// throttle connectInBackground logs the later ones on, a throttle on now (newReconnectErrThrottle).
// lines is the writer of the connection's lines, the one dial's connect gives options' callbacks
// (connectTrying): connectInBackground's callbacks hand their lines to it too, and
// reportRefusalsUntilConnected, which runs on a goroutine of its own rather than on nats.go's
// callback goroutine, writes to its logger.
//
// install, when not nil, records the connection dial returned; an error from it closes the
// connection and is returned. connected, when not nil, runs on the first connection, and never
// before install has returned: nats.go can connect the connection as soon as dial returns, and
// connected may read what install records.
func connectFirstInBackground(lines *callbackLines, name string, urls []string, now func() time.Time, dial func(nats.Option) (*nats.Conn, error), connected func(*nats.Conn), install func(*nats.Conn) error) (*nats.Conn, error) {
	refusals := newReconnectErrThrottle(now)
	installed := make(chan struct{})
	defer close(installed)
	first := func(nc *nats.Conn) {
		<-installed
		if connected != nil {
			connected(nc)
		}
	}
	nc, err := dial(connectInBackground(lines, name, urls, refusals, first))
	if err != nil {
		return nil, err
	}
	if install != nil {
		if err := install(nc); err != nil {
			nc.Close()
			return nil, err
		}
	}
	go reportRefusalsUntilConnected(lines.logger, nc, name, urls, refusals)
	return nc, nil
}

// authorizationRefusals are the errors nats.go reports the server refusing a connection's
// credential with: a credential the server does not know (nats.ErrAuthorization), or one whose
// authorization expired or was revoked.
var authorizationRefusals = [...]error{nats.ErrAuthorization, nats.ErrAuthExpired, nats.ErrAuthRevoked, nats.ErrAccountAuthExpired}

// authorizationRefusal reports whether err is the server refusing the connection's credential:
// whether err or any error it wraps is one of authorizationRefusals (errors.Is).
func authorizationRefusal(err error) bool {
	for _, refusal := range authorizationRefusals {
		if errors.Is(err, refusal) {
			return true
		}
	}
	return false
}

// AuthorizationRefused reports whether err holds the server's refusal of the connection's
// credential anywhere in its chain (authorizationRefusal), an earlier refusal that a start's last
// error names beside the error its last try failed with (withLastRefusal) included. cmd/listener's
// start records it as a refusal the start met before the main client's connect ends the start, so
// the start's last line names the credential (connectListener, startFailureLine). Whether the
// connect's last try was refused, which decides whether a later connect ends the start, is
// FinalTryRefused's question.
func AuthorizationRefused(err error) bool { return authorizationRefusal(err) }

// FinalTryRefused reports whether err, the error a connect ended with, is the server refusing the
// connection's credential at the connect's last try: whether err or an error it wraps is one of
// authorizationRefusals, read along the connect's last try's chain (FinalTryChain). A start that
// ended at its bound on a refusal (credentialWaitEnded) wraps that refusal alone, so it counts.
// cmd/listener's later connects end the start on it and try every other error again by the start
// rule (openStartConnection).
func FinalTryRefused(err error) bool {
	for err := range FinalTryChain(err) {
		if refusalItself(err) {
			return true
		}
	}
	return false
}

// FinalTryChain is err and the errors it wraps, read as errors.Is reads a chain but following only
// the first error of an error that wraps several (Unwrap() []error). In the form a start's last
// error takes when it names an earlier refusal beside the error its last try failed with
// (withLastRefusal), that first error is the last try's, so the earlier refusal is not in the
// chain. It is the one reading of "the connect's last try" the bus makes: FinalTryRefused reads it
// for a refusal of the credential, LastTryError for the last try's error, and cmd/listener's
// startCredentialRefused for an edge listener's read of the stream that failed at the last try.
func FinalTryChain(err error) iter.Seq[error] {
	return func(yield func(error) bool) {
		for err != nil {
			if !yield(err) {
				return
			}
			switch wrapper := err.(type) {
			case interface{ Unwrap() error }:
				err = wrapper.Unwrap()
			case interface{ Unwrap() []error }:
				wrapped := wrapper.Unwrap()
				if len(wrapped) == 0 {
					return
				}
				err = wrapped[0]
			default:
				return
			}
		}
	}
}

// refusalItself reports whether err itself, not an error it wraps, is one of
// authorizationRefusals, matched as errors.Is matches each error of a chain: equal to it, or
// saying so through an Is method (FinalTryRefused).
func refusalItself(err error) bool {
	is, hasIs := err.(interface{ Is(error) bool })
	for _, refusal := range authorizationRefusals {
		if err == refusal || hasIs && is.Is(refusal) {
			return true
		}
	}
	return false
}

// refusalLine is the message of the line a refused credential is reported with, at ERROR, and
// refusalAttrs its attributes: the servers by their count and the refusal by its class
// (natsconn.ConnectionClass), as the reconnect failure's line names them.
const refusalLine = "envoy nats authorization refused"

func refusalAttrs(name string, urls []string, err error) []slog.Attr {
	return []slog.Attr{
		slog.String("name", name),
		slog.Int("servers", len(urls)),
		slog.String("error", natsconn.ConnectionClass(err)),
	}
}

// logRefusal writes the line of a refusal no callback reports (reportRefusalsUntilConnected) to
// logger.
func logRefusal(logger *slog.Logger, name string, urls []string, err error) {
	logger.LogAttrs(context.Background(), slog.LevelError, refusalLine, refusalAttrs(name, urls, err)...)
}

// handshaking says whether nc is in a reconnect's handshake (CONNECTING) or between its attempts
// (RECONNECTING), the two states a connection the server closed during that handshake is in when
// its async error callback runs.
func handshaking(nc *nats.Conn) bool {
	if nc == nil {
		return false
	}
	status := nc.Status()
	return status == nats.CONNECTING || status == nats.RECONNECTING
}

// handshakeReadFailed says whether err is how a read of a connection fails: the peer closed it
// (io.EOF, io.ErrUnexpectedEOF), or the read itself failed (a *net.OpError, which nats.go's read
// returns for a reset connection and for one that passed its deadline). An error the handshake
// builds itself, such as a credentials callback's (nats.go's connectProto), is neither.
func handshakeReadFailed(err error) bool {
	var readErr *net.OpError
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &readErr)
}

// peerClosedWrite says whether err is a write that failed because the peer closed or reset the
// connection: the kernel answers such a write EPIPE or ECONNRESET, which nats.go's flusher reports
// as the *net.OpError of its write.
func peerClosedWrite(err error) bool {
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "write" &&
		(errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET))
}

// connectCallbacks are what a connection tells its client of its own events. nats.go runs every
// callback of one connection on that connection's dispatcher goroutine, one at a time and in the
// order of the events, so none of them may block: a callback that waits holds every later event of
// the connection behind it (Client.queueReconnect runs the reconnect hooks off that goroutine for
// exactly that reason). So no callback options sets writes its log line on that goroutine: each
// hands its line to the connection's writer (callbackLines), which writes the lines in their order
// on a goroutine of its own, so a log write that waits on its sink holds no connection event. The
// connect, disconnect, reconnect and close callbacks report their event here first and then hand
// their line over; the async error callback hands its line over first and then reports the error
// (asyncErr). A hand never blocks, so neither order holds an event.
type connectCallbacks struct {
	// reconnected, when not nil, runs on each reconnect of the connection (nats.go's
	// ReconnectedCB), never on its first connect: a client that connects in the background hears
	// that one through connectFirstInBackground's connected instead, once the client has installed it.
	// It runs before the reconnect's line is handed to the writer: a reconnect is a connection event
	// the client reports to the callers waiting on one (Client.queueReconnect). The work of the
	// reconnect (Client.workThroughReconnects) starts before that line is written, so a line the
	// work writes can come before it.
	reconnected func(*nats.Conn)
	// disconnected, when not nil, runs once the connection has disconnected, before the disconnect's
	// line is handed to the writer: a disconnect is a connection event the client reports to the
	// callers waiting on one (Client.connectionChanged).
	disconnected func()
	// closed, when not nil, runs once the connection is closed: by Close or Drain, or by nats.go
	// giving up on it (Client.onClosed). It is handed the connection that closed, so the client can
	// tell which of its connections' closes it has handled (Client.closeHandled), and written, which
	// the connection's writer closes once it has written the close's line and every line handed
	// over before it (handClose). It runs before the close's line is handed to the writer, and the
	// client keeps written with the close, so a failed start that waits for the close also waits on
	// written for the close's lines (closeSettled).
	closed func(*nats.Conn, <-chan struct{})
	// asyncErr, when not nil, takes each error the connection reports on its own, once that error's
	// line is handed to the writer (Client.onAsyncError).
	asyncErr func(*nats.Conn, error)
	// state, when not nil, is told at each of those events whether the connection is connected: a
	// connect or a reconnect reports it up, a disconnect or a close reports it down. It is what a
	// client keeps its lock-free connected flag by (Client.noteConnection), since nats.go holds
	// the connection's own lock across a reconnect dial that can hang for the connect timeout,
	// and nats.Conn.Status waits for it.
	state func(*nats.Conn, bool)
}

// options is the nats.Options of each dial attempt connectTrying makes, and of a test's own
// connection. Its callbacks hand their lines to lines, the writer of the connection's lines:
// connectTrying hands every attempt of one connect the one writer its caller built for that
// connect, so the connection that connect makes has one writer, and a test hands it a writer of
// its own (newCallbackLines).
//
// options starts from nats.GetDefaultOptions: Connect fills in only some zero fields, and the
// defaults are what turn on reconnecting, the client's pings and the drain and flusher timeouts. A
// lost server is reconnected in place, forever, so JetStream handles taken from the connection
// keep working.
//
// No callback writes its line on nats.go's callback goroutine. A write there that waits on its
// sink (a file under write-back, a full pipe) would hold every later event of the connection, and
// every caller waiting on one (ConnectionChanged) and every connection watch with them. Each
// callback hands its line to the connection's writer (callbackLines), which writes the lines in the
// order they were handed over, on a goroutine of its own. The connect, disconnect, reconnect and
// close callbacks report their event before they hand their line over, and the async error
// callback hands its line over before it reports the error. A value a line names is read on the
// callback goroutine. A line the work of an event writes can come before the callback's own line.
//
// ReconnectedCB calls callbacks.reconnected, which hands the re-subscribe and a run of the
// reconnect hooks to a goroutine of the client's, off nats.go's callback goroutine
// (Client.queueReconnect). DisconnectedErrCB calls callbacks.disconnected: the reconnect loop
// keeps every subscription open through an outage, so a KV watcher never ends on its own and only
// this callback says its cache stopped following the bucket. ClosedCB fires on Close or Drain, and
// also when nats.go gives up on the connection itself: the same authorization error twice in a
// row, or a server -ERR it does not classify. Those two are why onClosed still starts a recovery
// that dials a replacement. It hands callbacks.closed the connection that closed and the channel
// the writer closes once it has written the close's line and every line before it, so the client
// can tell which of its connections' closes it has handled and keeps that channel with the close
// (closeHandled), and a failed start waits on it until the close's lines are written
// (closeSettled). The reconnect buffer is off, so nothing is held and sent after its caller saw an
// error: a publish while reconnecting waits for the reconnect instead (ensureConnWithContext), and
// so does a bucket call a caller bounds by its deadline (Bounded, BoundedOn). A send that fails was
// not sent, and one nats.go refused while reconnecting fails as ErrReconnecting (Reconnecting),
// never as nats.go's "outbound buffer limit exceeded". AsyncErrorCB logs a refused publish once
// per copied or kept bucket and request kind until the server answers a request of that kind
// for that bucket. It always hands the error to callbacks.asyncErr (onAsyncError).
func options(lines *callbackLines, name string, urls []string, callbacks connectCallbacks, now func() time.Time) nats.Options {
	// The throttle is built here, one per call, so it is per connection and has its own mutex:
	// connectTrying calls options for every dial attempt of its loop and only the attempt that
	// connects leaves its closures on the *nats.Conn, so one live connection has exactly one
	// throttle and a second client's first failure is never swallowed by this one's minute. The
	// writer is not built here: every attempt of one connect hands its lines to the same lines.
	throttle := newReconnectErrThrottle(now)
	// note tells callbacks.state of each event, so a caller that reads the flag it keeps reads
	// what the last event of this connection said.
	note := func(nc *nats.Conn, up bool) {
		if callbacks.state != nil {
			callbacks.state(nc, up)
		}
	}
	opts := nats.GetDefaultOptions()
	opts.Servers = urls
	opts.Name = name
	opts.NoRandomize = true
	opts.Timeout = connectTimeout
	opts.MaxReconnect = -1
	// A publish while reconnecting waits for the reconnect (ensureConnWithContext), and so does a
	// bucket call a caller bounds by its deadline (Bounded), so the wait between attempts is how
	// long they wait after NATS is back. A test's client may replace it (WithReconnectWait, which
	// the connection's settings apply after these options).
	opts.ReconnectWait = time.Second
	// No reconnect buffer: a publish made while the connection is cut fails at once rather than
	// wait in nats.go's buffer and go out on the next connection. A fixed-mode consumer create or
	// durable bind checked against the marker gate of the old connection (GateOnMarker), whose
	// request then timed out, must never reach the server on a connection whose cutover marker
	// nothing has read: a server restarted inside a writer hold may come back converted
	// (TestACreatePublishedWhileCutOffNeverReachesTheServerAfterTheReconnect).
	opts.ReconnectBufSize = -1
	opts.DisconnectedErrCB = func(nc *nats.Conn, err error) {
		note(nc, false)
		if callbacks.disconnected != nil {
			callbacks.disconnected()
		}
		if err != nil {
			// The cause by its class (natsconn.ConnectionClass): a dial or a read through the
			// SOCKS5 proxy names the server by the host its URL spells.
			lines.hand(slog.LevelInfo, "envoy nats disconnected", slog.String("name", name), slog.String("error", natsconn.ConnectionClass(err)))
		} else {
			lines.hand(slog.LevelInfo, "envoy nats disconnected", slog.String("name", name))
		}
	}
	// A reconnect attempt that fails is otherwise silent: nats.go retries in place forever, so a
	// broker that is down leaves no line at all in the process's log. The line names how many
	// servers this client was configured with (urls) and the failure's class (natsconn.ConnectionClass),
	// never a server's URL or the error's text, which names the server it failed at by its host
	// (refuseRemoteNATS says why that host can be a piece of a credential). The line goes, through
	// the connection's writer, to the writer's logger, the client's (WithLogger), which in a
	// deployed process is followsDefault and so writes where slog.Default() points, like every
	// other bus line, because a listener process test fails if a bus line stops being Go's text
	// format (cmd/listener/startup_test.go, TestListenerLogsFromOtherPackagesKeepTheirHandlers, names the
	// deployed metric filters). The NATS credential never reaches a line: options never sees it,
	// since credential is applied to the options value afterwards (connect.go, connectTrying) and
	// holds a public key and a signer, or a token reader, only. The throttle is read on the callback
	// goroutine, so the attempts are judged in nats.go's order.
	reconnectAttemptFailed := func(err error) {
		if !throttle.allow() {
			return
		}
		lines.hand(slog.LevelWarn, "envoy nats reconnect attempt failed",
			slog.String("name", name),
			slog.Int("servers", len(urls)),
			slog.String("error", natsconn.ConnectionClass(err)))
	}
	opts.ReconnectErrCB = func(_ *nats.Conn, err error) { reconnectAttemptFailed(err) }
	opts.ReconnectedCB = func(nc *nats.Conn) {
		note(nc, true)
		// Each outage reports its own first failed attempt at once, rather than staying silent for
		// what is left of the previous outage's minute.
		throttle.reset()
		// ConnectedUrl is the server's URL.String(), userinfo and all, and a server nats.go
		// discovered inherits the configured URL's (nats.go v1.55.0 ConnectedUrl), so the line names
		// the server by its position alone (natsconn.ServerPosition). It is read first, before the
		// event is reported, since ConnectedUrl is empty once the connection is not connected: a drop
		// while the event is reported leaves the line naming the server this reconnect reached.
		// nats.go runs this callback after the reconnect, on its callback goroutine, so a connection
		// that dropped before then reads empty here and the line says the server is unknown, and one
		// that dropped and reconnected before then names the server it reached the second time.
		server := natsconn.ServerPosition(urls, nc.ConnectedUrl())
		if callbacks.reconnected != nil {
			callbacks.reconnected(nc)
		}
		lines.hand(slog.LevelInfo, "envoy nats reconnected", slog.String("name", name), slog.String("server", server))
	}
	// A connection that connects only after failing to (connectInBackground) reports its first
	// connection here rather than as a reconnect, and that ends its outage as a reconnect does.
	opts.ConnectedCB = func(nc *nats.Conn) {
		note(nc, true)
		throttle.reset()
	}
	opts.ClosedCB = func(nc *nats.Conn) {
		note(nc, false)
		// The writer closes written once it has written the close's line and every line before
		// it, whether or not a client keeps the channel to wait on.
		written := make(chan struct{})
		if callbacks.closed != nil {
			callbacks.closed(nc, written)
		}
		lines.handClose(written, slog.LevelInfo, "envoy nats connection closed", slog.String("name", name))
	}
	opts.AsyncErrorCB = func(nc *nats.Conn, sub *nats.Subscription, err error) {
		if sub == nil && handshakeReadFailed(err) && handshaking(nc) {
			// A reconnect's CONNECT and PING handshake whose reply the client cannot read - a
			// server that closes the connection (a server restarting, or one that accepted the dial
			// as it shut down), resets it, or does not answer within the handshake's deadline -
			// makes nats.go's sendConnect report the read's error here, and since v1.56.0 the
			// reconnect loop reports the same failure to ReconnectErrCB too (doReconnect,
			// nats-io/nats.go#2229; v1.55.0 did not). It is a failed reconnect attempt, so it is
			// logged as one, on the same throttle, which lets the second report of one attempt
			// through only when a minute has passed. Only that report is: the connection is
			// still in that handshake (CONNECTING) or waiting for the next attempt (RECONNECTING)
			// when the callback runs, and every other async error, the same read error on a
			// connected connection included, stays an ERROR, but for a write the peer's close
			// failed (below).
			reconnectAttemptFailed(err)
			if callbacks.asyncErr != nil {
				callbacks.asyncErr(nc, err)
			}
			return
		}
		level := slog.LevelError
		logError := true
		if errors.Is(err, nats.ErrPermissionViolation) {
			if subject, ok := RefusedPublishSubject(err); ok {
				if subject == sessionConsumerListSubject {
					// The grant probe's list (SessionConsumers.ProbeConsumerCalls), or the sweep's,
					// on a user that holds no session consumer calls: Dispatch's and every host's
					// listener draws this refusal on purpose, and each caller reads it from its own
					// answer (ErrConsumerNotGranted) and logs its episode once (cmd/listener's
					// grantRefusal). This report restates it, so it is a DEBUG. Every other refused
					// publish stays an ERROR, but for a tracked bucket's (below).
					level = slog.LevelDebug
				} else if owner := clientOwning(nc); owner != nil {
					if key, tracked := owner.bucketSubjectKey(subject); tracked {
						level = slog.LevelWarn
						logError = owner.logBucketRefusal(key)
					}
				}
			}
		}
		if errors.Is(err, nats.ErrConsumerNotActive) {
			// Every consumer Envoy runs with idle heartbeats is a KV watcher's ordered consumer,
			// which reports missed heartbeats only while the connection is not connected; once it
			// is connected again, nats.go resets the consumer instead. The report restates the
			// disconnect logged above, once per watcher. The listener's durable carries no heartbeat:
			// cmd/listener's ensureListenerDurable refuses one that does before the lease holder
			// subscribes to it.
			level = slog.LevelWarn
		}
		if sub == nil && peerClosedWrite(err) {
			// nats.go's flusher writes what the client buffered and reports a failed write here
			// (nats.go v1.55.0 flusher). A write the peer's close or reset of the connection failed
			// is that connection's loss: its read loop sees the same close, and the client reconnects,
			// or, on a connection it was draining, closes it, the drain cut off. On a connection that
			// was connected, whether this report runs before the read loop moves the connection to
			// RECONNECTING is a race: after it, the branch above logs the write as a failed reconnect
			// attempt at WARN; before it, the same drop logged an ERROR. It is a WARN either way: what
			// the buffer held is lost, as with any drop. A drain the peer cut off closes the connection
			// and ends Client.Drain with no error, so this WARN and the INFO disconnect and close lines
			// are its only record. A write that failed otherwise, its deadline among them, stays an ERROR.
			level = slog.LevelWarn
		}
		// The error by its class (natsconn.ConnectionClass), as every bus line names one: nats.go's
		// own fixed words and a server's refusal print as they are, and an error nats.go formatted
		// from what the server sent, or any other, by a fixed class.
		if logError {
			if sub != nil {
				lines.hand(level, "envoy nats async error", slog.String("name", name), slog.String("subject", sub.Subject), slog.String("error", natsconn.ConnectionClass(err)))
			} else {
				lines.hand(level, "envoy nats async error", slog.String("name", name), slog.String("error", natsconn.ConnectionClass(err)))
			}
		}
		if callbacks.asyncErr != nil {
			callbacks.asyncErr(nc, err)
		}
	}
	return opts
}

// connectTimeout bounds each dial of a NATS server and its handshake: the bus's direct dialer's for
// a direct dial, the bus's SOCKS5 dialer's for one through a proxy (socks5Proxy), and nats.go's own
// for the handshake (options). A connect with a deadline cuts each to what remains of it.
const connectTimeout = 5 * time.Second

// connectTries is how many times a connect dials before it ends with the last dial's error, and
// connectRetryWait the wait between two of its dials: a server that is restarting, or a network
// that dropped a dial, answers within them, and a start that ends after them is restarted by
// whatever runs the process. A start with WithCredentialWait holds the tries of its own that fail
// other than by a refusal of the credential to the same two (waitOutCredentialRefusals). A connect
// waits connectRetryWait on the dial clock of its client or Dial (WithDialClock), the real clock
// unless a test sets one, and never on the client's own clock (WithClock).
const (
	connectTries     = 10
	connectRetryWait = time.Second
)

// connectWithContext dials urls with envoy's options, then settings when it is not nil: the NATS
// credential the environment names (credential), and what the client's options add (connectOpts.connectionSettings,
// connectInBackground). Every connection dials through a severableDialer of its own, so Sever can
// end it. When dialer is not nil it dials through the SOCKS5 proxy it names (socks5Proxy): every
// connection then, the first and each one nats.go dials to reconnect, goes through the proxy,
// handed the server's host name as the URL spells it. It dials up to connectTries times, waiting
// connectRetryWait on dialClock, the dial clock of the dialling client or Dial (WithDialClock),
// after each dial that fails, the last one included, whatever each dial failed on, a refusal of
// the credential included, and returns the first connection that connects (connectTrying). Dial's
// connect is one, with no deadline, DialContext's another, within its caller's ctx, and a
// replacement dial (ensureConnWithContext) another, within its caller's ctx. lines is the writer of
// the connection's lines, which the caller builds for this connect alone (newCallbackLines) and
// every attempt of it shares (connectTrying).
//
// A failed connect through a proxy names the setting and proxy address, whether its attempts
// ran out, its credential was refused, or ctx ended first. nats.go returns only ErrNoServers
// for a refused dial, so the proxy's own dial error is joined with nats.go's error, keeping
// both identities: a running client reads a dial that found no server the same through the
// proxy as without one, as the loss of its closed connection (lostIfClosed). CheckSOCKS5Proxy
// admits only an IP address without a zone or a DNS name, so the address carries no
// credentials. natsconn.ConnectionError prints the failure as its class alone: a dial error can
// name a server host that holds a credential (refuseRemoteNATS).
func connectWithContext(ctx context.Context, lines *callbackLines, name string, urls []string, settings nats.Option, dialer *socks5Dialer, dialClock clock.Clock, callbacks connectCallbacks, now func() time.Time) (*nats.Conn, error) {
	return connectTrying(ctx, connectTries, connectRetryWait, dialClock, lines, name, urls, settings, dialer, callbacks, now)
}

// connectTrying is connectWithContext dialling up to tries times in place of connectTries, and
// waiting wait after each dial that fails, the last one included, in place of connectRetryWait,
// each wait one timer of dialClock (WithDialClock): every connect but one dials connectTries times
// connectRetryWait apart and ends that long after its last failed dial, as it always has. The one
// is a try of a start that waits out refusals of its credential, which dials once with no wait
// (tries 1, wait 0) and waits between its tries itself (waitOutCredentialRefusals).
//
// Every attempt's options hand their callbacks' lines to lines, the one writer the caller built
// for this connect, and that one writer serves every attempt: an attempt whose dial or handshake
// fails runs none of its callbacks, since nats.go closes a first connect that failed with its
// callbacks off (nats.go v1.55.0 connect, nc.close(DISCONNECTED, false, err)) and hands no error
// of that first connect to the async error callback (sendConnect, while initc holds). So the
// writer takes the lines, and the one close, of the one attempt that connects, or of the one
// still dialling when ctx ends, which is closed once it connects and after which no attempt
// follows.
func connectTrying(ctx context.Context, tries int, wait time.Duration, dialClock clock.Clock, lines *callbackLines, name string, urls []string, settings nats.Option, dialer *socks5Dialer, callbacks connectCallbacks, now func() time.Time) (_ *nats.Conn, err error) {
	if dialer != nil {
		defer func() {
			if err != nil {
				err = fmt.Errorf("bus: NATS connect through the SOCKS5 proxy %s=%s failed: %w", SOCKS5ProxyEnvVar, dialer.Address(), err)
			}
		}()
	}
	var lastErr error
	for range tries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		next := options(lines, name, urls, callbacks, now)
		if settings != nil {
			if err := settings(&next); err != nil {
				return nil, err
			}
		}
		attemptDialer := dialer
		if deadline, ok := ctx.Deadline(); ok {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				// Not ctx.Err(): the deadline can pass before the context's timer marks it done,
				// and a nil error here would hand the caller a nil connection to use.
				return nil, context.DeadlineExceeded
			}
			if remaining < next.Timeout {
				next.Timeout = remaining
			}
			if dialer != nil {
				attemptDialer = dialer.bounded(remaining)
			}
		}
		// Every connection dials through a severable dialer, so Client.Sever can end it without
		// nats.go's lock: through the SOCKS5 proxy when one is set, else directly, bounded by the
		// attempt's timeout as nats.go's own dialer is. nats.go otherwise resolves the host itself
		// and hands the dialer an address, which the proxy cannot reach when only its resolver knows
		// the name; a direct dial resolves it in Go's dialer, which spreads the timeout over the
		// addresses as nats.go spreads it over the hosts it resolved.
		dial := (&net.Dialer{Timeout: next.Timeout}).DialContext
		if attemptDialer != nil {
			dial = attemptDialer.DialContext
		}
		next.CustomDialer = newSeverableDialer(dial)
		next.SkipHostLookup = true
		type connectionResult struct {
			conn *nats.Conn
			err  error
		}
		result := make(chan connectionResult, 1)
		go func() {
			conn, err := next.Connect()
			result <- connectionResult{conn: conn, err: err}
		}()
		select {
		case connected := <-result:
			if connected.err == nil {
				return connected.conn, nil
			}
			lastErr = connected.err
		case <-ctx.Done():
			go func() {
				connected := <-result
				if connected.conn != nil {
					connected.conn.Close()
				}
			}()
			return nil, ctx.Err()
		}
		if wait > 0 {
			if err := dialClock.Sleep(ctx, wait); err != nil {
				return nil, err
			}
		}
	}
	if dialer != nil && errors.Is(lastErr, nats.ErrNoServers) {
		if dialErr := dialer.LastError(); dialErr != nil {
			lastErr = errors.Join(dialErr, lastErr)
		}
	}
	return nil, natsconn.ConnectionError(lastErr)
}
