package bus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"sync"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/natsconn"
)

// WithDialGate asks permission before dialing each configured server in an initial connection
// attempt and every reconnect. The network dialer may try several addresses of one hostname under
// that check. permission must not wait or read a connection. Its error refuses the dial.
func WithDialGate(permission func() error) ConnectOption {
	return clientOption(func(o *connectOpts) { o.dialGate = permission })
}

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
			if AuthorizationRefused(err) {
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
		if err := nc.LastError(); AuthorizationRefused(err) && refusals.allow() {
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

// AuthorizationRefused reports whether err is the server's refusal of a connection's authorization:
// an authorization violation, or an expired or revoked user or account.
func AuthorizationRefused(err error) bool {
	return errors.Is(err, nats.ErrAuthorization) || errors.Is(err, nats.ErrAuthExpired) ||
		errors.Is(err, nats.ErrAuthRevoked) || errors.Is(err, nats.ErrAccountAuthExpired)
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
	dialGate     func() error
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
		if up {
			if dialer, ok := nc.Opts.CustomDialer.(*severableDialer); ok {
				dialer.admit(nc)
			}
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
		if dialer, ok := nc.Opts.CustomDialer.(*severableDialer); ok {
			dialer.ended.Store(true)
		}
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
				if owner := clientOwning(nc); owner != nil {
					if key, tracked := owner.bucketSubjectKey(subject); tracked {
						level = slog.LevelWarn
						logError = owner.logBucketRefusal(key)
					}
				}
			}
		}
		if errors.Is(err, nats.ErrConsumerNotActive) {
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
		if callbacks.dialGate != nil {
			if err := callbacks.dialGate(); err != nil {
				return nil, err
			}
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
		var refused error
		guarded := func(ctx context.Context, network, address string) (net.Conn, error) {
			if callbacks.dialGate != nil {
				if err := callbacks.dialGate(); err != nil {
					refused = err
					return nil, err
				}
			}
			return dial(ctx, network, address)
		}
		sockets := newSeverableDialer(guarded)
		next.CustomDialer = sockets
		next.SkipHostLookup = true
		type connectionResult struct {
			conn *nats.Conn
			err  error
		}
		result := make(chan connectionResult, 1)
		go func() {
			conn, err := next.Connect()
			if err == nil && !next.RetryOnFailedConnect {
				sockets.admit(conn)
			}
			result <- connectionResult{conn: conn, err: err}
		}()
		select {
		case connected := <-result:
			if connected.err == nil {
				return connected.conn, nil
			}
			lastErr = connected.err
			if refused != nil {
				return nil, refused
			}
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
