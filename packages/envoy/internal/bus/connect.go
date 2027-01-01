package bus

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natsurl"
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

var errNotDialled = errors.New("bus: an address is not dialled before nats.go's first round has ended")

const firstRoundBound = 12 * time.Second

// StartTries is one limit of 12 s for all the connections that one start makes in the background
// (WithConnectInBackground): it runs from the first try of the first of them, by Clock, or by the real clock
// where Clock is nil. Once it has passed, each server that a connection of the start has not tried is left to
// that connection's background. A connection with no StartTries has a limit of its own. The zero value is ready
// to use.
type StartTries struct {
	Clock clock.Clock
	begun sync.Once
	began time.Time
}

func (s *StartTries) over() bool {
	now := cmp.Or(s.Clock, clock.Real()).Now()
	s.begun.Do(func() { s.began = now })
	return now.Sub(s.began) >= firstRoundBound
}

// First is the option of the connection that a start makes first, and of each one it makes beside that one.
func (s *StartTries) First() DialOption {
	return func(o *connectOpts) { o.firstRound = firstRound{tries: s} }
}

// After is the option of each connection that a start makes once first has returned. It tries the server that
// first is connected to before the others, so a server that answers nothing holds the start for first alone.
// While first is not connected, it makes each try in the background.
func (s *StartTries) After(first *Client) DialOption {
	return func(o *connectOpts) { o.firstRound = firstRound{tries: s, after: first} }
}

type firstRound struct {
	tries *StartTries
	after *Client
}

func boundFirstRound(next *nats.Options, callbacks connectCallbacks, urls []string, dialClock clock.Clock, dial natsconn.DialFunc) (bounded natsconn.DialFunc, end func()) {
	if !next.RetryOnFailedConnect {
		return dial, func() {}
	}
	failed := next.ReconnectErrCB
	next.ReconnectErrCB = func(nc *nats.Conn, err error) {
		if callbacks.tryFailed != nil {
			callbacks.tryFailed()
		}
		if !errors.Is(err, errNotDialled) {
			failed(nc, err)
		}
	}
	skipped, begin := 0, 0
	if after := callbacks.firstRound.after; after != nil {
		if reached := after.ConnectedConn(); reached == nil {
			skipped = max(len(next.Servers), 1)
		} else if len(next.Servers) > 1 {
			begin = max(natsconn.ServerIndex(urls, reached.ConnectedUrl()), 0)
		}
	}
	switch named := natsurl.Named(urls); {
	case skipped > 0 || len(next.Servers) < 2:
	case callbacks.eachAddress:
		next.Servers, skipped = slices.Concat(named[begin+1:], named[:begin+1]), len(named)-1
	case begin > 0:
		next.Servers = slices.Concat(named[begin:begin+1], named[:begin], named[begin+1:])
	}
	tries := callbacks.firstRound.tries
	if tries == nil {
		tries = &StartTries{Clock: dialClock}
	}
	var tried atomic.Int64
	var ended atomic.Bool
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if tried.Add(1) <= int64(skipped) {
			return nil, errNotDialled
		}
		if ended.Load() {
			return dial(ctx, network, address)
		}
		if tries.over() {
			return nil, errNotDialled
		}
		end := time.Now().Add(next.Timeout)
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		recordSocket(ctx, conn)
		return &firstTryConn{Conn: conn, end: end}, nil
	}, func() { ended.Store(true) }
}

type firstTryConn struct {
	net.Conn
	end time.Time
}

func (c *firstTryConn) SetDeadline(t time.Time) error { return c.Conn.SetDeadline(c.bounded(t)) }

func (c *firstTryConn) SetReadDeadline(t time.Time) error {
	return c.Conn.SetReadDeadline(c.bounded(t))
}

func (c *firstTryConn) bounded(t time.Time) time.Time {
	if t.After(c.end) {
		return c.end
	}
	return t
}

func connectionChanges(changed func(up bool, err error)) nats.Option {
	down := func(then nats.ConnErrHandler) nats.ConnErrHandler {
		return func(nc *nats.Conn, err error) {
			changed(false, err)
			if then != nil {
				then(nc, err)
			}
		}
	}
	up := func(then nats.ConnHandler) nats.ConnHandler {
		return func(nc *nats.Conn) {
			changed(true, nil)
			if then != nil {
				then(nc)
			}
		}
	}
	return func(o *nats.Options) error {
		o.DisconnectedErrCB, o.ReconnectErrCB = down(o.DisconnectedErrCB), down(o.ReconnectErrCB)
		o.ConnectedCB, o.ReconnectedCB = up(o.ConnectedCB), up(o.ReconnectedCB)
		return nil
	}
}

func connectInBackground(lines *callbackLines, name string, urls []string, refusals *reconnectErrThrottle, connected func(*nats.Conn)) nats.Option {
	return func(o *nats.Options) error {
		o.RetryOnFailedConnect = true
		connectedCB, reconnectedCB, report := o.ConnectedCB, o.ReconnectedCB, o.AsyncErrorCB
		o.ConnectedCB = func(nc *nats.Conn) {
			if connectedCB != nil {
				connectedCB(nc)
			}
			awaitFirstConnectGate()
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

var authorizationRefusals = [...]error{nats.ErrAuthorization, nats.ErrAuthExpired, nats.ErrAuthRevoked, nats.ErrAccountAuthExpired}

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
	disconnected func(*nats.Conn)
	closed       func(*nats.Conn, <-chan struct{})
	asyncErr     func(*nats.Conn, error)
	state        func(*nats.Conn, bool)
	eachAddress  bool
	firstRound   firstRound
	tryFailed    func()
	notConnected func(error)
}

func options(lines *callbackLines, name string, urls []string, callbacks connectCallbacks, now func() time.Time) nats.Options {
	throttle := newReconnectErrThrottle(now)
	note := func(nc *nats.Conn, up bool) {
		if callbacks.state != nil {
			callbacks.state(nc, up)
		}
	}
	var presenceRefusalLogged atomic.Bool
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
			callbacks.disconnected(nc)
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
		presenceRefusalLogged.Store(false)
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
				if subject == sessionConsumerListSubject || pullIntakeGrantCheck(subject) {
					level = slog.LevelDebug
				} else if presenceCall(subject) {
					level = slog.LevelWarn
					logError = !presenceRefusalLogged.Swap(true)
				} else if owner := clientOwning(nc); owner != nil {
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

func pullIntakeGrantCheck(subject string) bool {
	switch subject {
	case jsAPI("CONSUMER.INFO", Stream, DispatchPullRequestDurable),
		jsAPI("CONSUMER.DELETE", Stream, DispatchPullRequestDurable),
		jsAPI("CONSUMER.CREATE", Stream, DispatchPullRequestDurable),
		jsAPI("CONSUMER.DURABLE.CREATE", Stream, DispatchPullRequestDurable):
		return true
	}
	return strings.HasPrefix(subject, jsAPI("CONSUMER.CREATE", Stream, DispatchPullRequestDurable)+".")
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
	pools := [][]string{urls}
	if callbacks.notConnected != nil && len(urls) > 1 {
		pools = slices.Collect(slices.Chunk(natsurl.Named(urls), 1))
	}
	oneByOne := len(pools) > 1
	var lastErr error
	admission, _ := ctx.Value(clientDialAdmissionKey{}).(*clientDialAdmission)
	for try := range tries * len(pools) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		next := options(lines, name, urls, callbacks, now)
		if settings != nil {
			if err := settings(&next); err != nil {
				return nil, err
			}
		}
		if oneByOne {
			next.Servers = pools[try%len(pools)]
			next.IgnoreDiscoveredServers = true
			next.Secure = next.Secure || slices.ContainsFunc(urls, natsurl.AsksForTLS)
		}
		dial := (&net.Dialer{Timeout: next.Timeout}).DialContext
		if dialer != nil {
			dial = dialer.DialContext
		}
		if callbacks.eachAddress {
			next.IgnoreDiscoveredServers = true
		}
		dial, endFirstRound := boundFirstRound(&next, callbacks, urls, dialClock, dial)
		attempt := newSeverableDialer(natsconn.WithHandshakeDeadline(dial, next.Timeout))
		if admission != nil && !admission.admit(attempt) {
			return nil, errStopped
		}
		next.CustomDialer = attempt
		next.SkipHostLookup = true
		type connectionResult struct {
			conn *nats.Conn
			err  error
		}
		result := make(chan connectionResult, 1)
		dialling := retainRequest(ctx, nil)
		if dialling.refused {
			return nil, errStopped
		}
		go func() {
			defer dialling.returned()
			conn, err := next.Connect()
			endFirstRound()
			result <- connectionResult{conn: conn, err: err}
		}()
		select {
		case connected := <-result:
			if connected.err == nil && oneByOne {
				return withServers(connected.conn, natsurl.Named(urls))
			}
			if connected.err == nil {
				return connected.conn, nil
			}
			lastErr = connected.err
			attempt.CloseLast()
			if callbacks.notConnected != nil {
				callbacks.notConnected(lastErr)
			}
		case <-ctx.Done():
			attempt.sever()
			retiring := retainRequest(ctx, nil)
			go func() {
				defer retiring.returned()
				connected := <-result
				if connected.conn != nil {
					connected.conn.Close()
				}
			}()
			return nil, ctx.Err()
		}
		if admission != nil && admission.closed() {
			return nil, errStopped
		}
		if wait > 0 && (try+1)%len(pools) == 0 {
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

func withServers(nc *nats.Conn, urls []string) (*nats.Conn, error) {
	if err := nc.SetServerPool(urls); err != nil {
		nc.Close()
		return nil, err
	}
	return nc, nil
}
