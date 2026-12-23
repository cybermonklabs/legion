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

type reconnectErrThrottle struct {
	mu   sync.Mutex
	now  func() time.Time
	last time.Time
}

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

func (t *reconnectErrThrottle) reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.last = time.Time{}
}

func newReconnectErrThrottle(now func() time.Time) *reconnectErrThrottle {
	if now == nil {
		now = time.Now
	}
	return &reconnectErrThrottle{now: now}
}

const (
	silentCutPingInterval = time.Second
	silentCutMaxPingsOut  = 2
)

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

const (
	promptRedialJitter = 50 * time.Millisecond
	promptRedialBase   = 250 * time.Millisecond
	promptRedialCap    = 2 * time.Second
)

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

func connectInBackground(lines *callbackLines, name string, urls []string, refusals *reconnectErrThrottle, connected func(*nats.Conn)) nats.Option {
	return func(o *nats.Options) error {
		o.RetryOnFailedConnect = true
		o.IgnoreAuthErrorAbort = true
		connectedCB, reconnectedCB, report := o.ConnectedCB, o.ReconnectedCB, o.AsyncErrorCB
		o.ConnectedCB = func(nc *nats.Conn) {
			if connectedCB != nil {
				connectedCB(nc)
			}
			if gate := firstConnectGate.Load(); gate != nil {
				<-*gate
			}
			refusals.reset()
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

const refusalLine = "envoy nats authorization refused"

func refusalAttrs(name string, urls []string, err error) []slog.Attr {
	return []slog.Attr{
		slog.String("name", name),
		slog.Int("servers", len(urls)),
		slog.String("error", natsconn.ConnectionClass(err)),
	}
}

func logRefusal(logger *slog.Logger, name string, urls []string, err error) {
	logger.LogAttrs(context.Background(), slog.LevelError, refusalLine, refusalAttrs(name, urls, err)...)
}

func handshaking(nc *nats.Conn) bool {
	if nc == nil {
		return false
	}
	status := nc.Status()
	return status == nats.CONNECTING || status == nats.RECONNECTING
}

func handshakeReadFailed(err error) bool {
	var readErr *net.OpError
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &readErr)
}

func peerClosedWrite(err error) bool {
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "write" &&
		(errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET))
}

type connectCallbacks struct {
	reconnected  func(*nats.Conn)
	disconnected func()
	closed       func(*nats.Conn, <-chan struct{})
	asyncErr     func(*nats.Conn, error)
	state        func(*nats.Conn, bool)
}

func options(lines *callbackLines, name string, urls []string, callbacks connectCallbacks, now func() time.Time) nats.Options {
	throttle := newReconnectErrThrottle(now)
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
	opts.ReconnectWait = time.Second
	opts.ReconnectBufSize = -1
	opts.DisconnectedErrCB = func(nc *nats.Conn, err error) {
		note(nc, false)
		if callbacks.disconnected != nil {
			callbacks.disconnected()
		}
		if err != nil {
			lines.hand(slog.LevelInfo, "envoy nats disconnected", slog.String("name", name), slog.String("error", natsconn.ConnectionClass(err)))
		} else {
			lines.hand(slog.LevelInfo, "envoy nats disconnected", slog.String("name", name))
		}
	}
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
		throttle.reset()
		server := natsconn.ServerPosition(urls, nc.ConnectedUrl())
		if callbacks.reconnected != nil {
			callbacks.reconnected(nc)
		}
		lines.hand(slog.LevelInfo, "envoy nats reconnected", slog.String("name", name), slog.String("server", server))
	}
	opts.ConnectedCB = func(nc *nats.Conn) {
		note(nc, true)
		throttle.reset()
	}
	opts.ClosedCB = func(nc *nats.Conn) {
		note(nc, false)
		written := make(chan struct{})
		if callbacks.closed != nil {
			callbacks.closed(nc, written)
		}
		lines.handClose(written, slog.LevelInfo, "envoy nats connection closed", slog.String("name", name))
	}
	opts.AsyncErrorCB = func(nc *nats.Conn, sub *nats.Subscription, err error) {
		if sub == nil && handshakeReadFailed(err) && handshaking(nc) {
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
			// disconnect logged above, once per watcher. The listener's durable carries no heartbeat:
			// cmd/listener's ensureListenerDurable refuses one that does before the lease holder
			// subscribes to it.
			level = slog.LevelWarn
		}
		if sub == nil && peerClosedWrite(err) {
			level = slog.LevelWarn
		}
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

const connectTimeout = 5 * time.Second

const (
	connectTries     = 10
	connectRetryWait = time.Second
)

// connect is one, with no deadline, DialContext's another, within its caller's ctx, and a
// replacement dial (ensureConnWithContext) another, within its caller's ctx. lines is the writer of
// the connection's lines, which the caller builds for this connect alone (newCallbackLines) and
// every attempt of it shares (connectTrying).
func connectWithContext(ctx context.Context, lines *callbackLines, name string, urls []string, settings nats.Option, dialer *socks5Dialer, dialClock clock.Clock, callbacks connectCallbacks, now func() time.Time) (*nats.Conn, error) {
	return connectTrying(ctx, connectTries, connectRetryWait, dialClock, lines, name, urls, settings, dialer, callbacks, now)
}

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
				return nil, context.DeadlineExceeded
			}
			if remaining < next.Timeout {
				next.Timeout = remaining
			}
			if dialer != nil {
				attemptDialer = dialer.bounded(remaining)
			}
		}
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
