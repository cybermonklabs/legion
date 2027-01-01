package bus

import (
	"context"
	"fmt"
	"net"
	"slices"
	"sync"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsconn"
)

// ErrNoDefiniteAnswer is the outcome of DefiniteOn where its connection answered nothing: it did not
// open, it was lost, or ctx ended first. The send's earlier outcome stands.
var ErrNoDefiniteAnswer = errNoDefiniteAnswer

// HearingPublishRefusals is the error handler of a connection that the bus does not open, whose calls
// run open to refusals (RefusedOn): it tells each call open on the connection of each refusal of a
// publish, and then passes every error to report, where report is not nil.
func HearingPublishRefusals(report nats.ErrHandler) nats.ErrHandler {
	return hearingPublishRefusals(report)
}

// RefusedOn runs send, a call on conn, open to refusals of subjects. conn's error handler must be
// HearingPublishRefusals. The server's refusal names the subject alone, and nats.go reports it after
// the fact, so a refusal of one of subjects that conn reports while the call is open can be the call's
// own or that of an earlier send on conn: it ends send's context at once, and the outcome is
// ErrPublishUncertain, where no answer came first. Only DefiniteOn tells which: a call that is safe to
// send twice (SendsSafelyTwice) gets its definite answer there.
func RefusedOn[T any](ctx context.Context, conn *nats.Conn, subjects []string, send func(ctx context.Context) (T, error)) (T, error) {
	return refusedByContext(nil, ctx, conn, func() []string { return subjects }, func(ctx context.Context) (T, error) {
		armOpenPublish(ctx)
		return send(ctx)
	})
}

// DefiniteOn runs call on a connection of its own that dial opens, which carries call's publishes
// alone, so a refusal of a publish on it is call's own: ErrPublishDenied, returned only after the
// answer to a PING behind the publishes, call's own or one that DefiniteOn sends once it hears the
// refusal, also where the connection is lost after that answer. So is a refusal of one of its
// subscriptions that call returns, also where the connection is lost after it, and a refusal of the
// reply subject of an AskDefinitely or PullDefinitely of call's that the server sent before ctx ended,
// also where call has not returned. ctx bounds every wait, RequestTimeout where ctx has no deadline,
// and DefiniteOn returns when ctx ends even where call has not, with no definite answer also where an
// AskDefinitely or PullDefinitely of call's holds a reply that call has not returned. The connection
// begins to close when call ends, and DefiniteOn does not wait for the close. Where the connection
// answers nothing, or is lost before call's answer, the outcome matches ErrNoDefiniteAnswer. The
// settings that dial applies last hear each refusal of one of the connection's subscriptions, so
// AskDefinitely and PullDefinitely return a refusal of their reply subject through any dial.
func DefiniteOn[T any](ctx context.Context, dial DefiniteDial, call func(context.Context, *nats.Conn) (T, error)) (T, error) {
	if err := ctx.Err(); err != nil {
		var none T
		return none, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
	}
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, RequestTimeout)
		defer cancel()
	}
	return definiteOn(ctx, nil, dial, call)
}

// DialWith is a DefiniteDial that opens a connection to urls with options, as natsconn.Connect does,
// with DefiniteOn's settings last. Each dial builds its connection from urls and options alone, and
// reads no other connection's state. ctx ends the dial and every wait of the connection: each socket
// that the dial opened closes when ctx ends, at once where the dial fails, and when the dial goes on to
// the next server. A nats.CustomDialer among options dials each socket, with its dial function where
// it is or embeds a natsconn.ClientDialer (natsconn.ForAnotherClient), so that no dial closes the
// socket of another; one with no DialContext method dials beside ctx, and a socket that it gives after
// ctx ended closes.
func DialWith(urls string, options ...nats.Option) DefiniteDial {
	options = slices.Clip(slices.Clone(options))
	return func(ctx context.Context, settings nats.Option) (*nats.Conn, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		sockets := &definiteSockets{ctx: ctx}
		stop := context.AfterFunc(ctx, sockets.close)
		nc, err := natsconn.Connect(urls, append(options, settings, sockets.use)...)
		if err == nil && ctx.Err() != nil {
			go nc.Close()
			err = context.Cause(ctx)
		}
		if err != nil {
			stop()
			sockets.close()
			return nil, err
		}
		return nc, nil
	}
}

type definiteSockets struct {
	ctx     context.Context
	dial    func(ctx context.Context, network, address string) (net.Conn, error)
	skipTLS bool

	mu     sync.Mutex
	open   []net.Conn
	closed bool
}

func (s *definiteSockets) use(o *nats.Options) error {
	switch custom := natsconn.ForAnotherClient(o.CustomDialer).(type) {
	case nil:
		dialer := o.Dialer
		if dialer == nil {
			dialer = &net.Dialer{Timeout: o.Timeout}
		}
		s.dial = dialer.DialContext
	case natsconn.DialFunc:
		s.dial = custom
	case interface {
		DialContext(ctx context.Context, network, address string) (net.Conn, error)
	}:
		s.dial = custom.DialContext
	default:
		s.dial = dialBeside(custom)
	}
	if own, ok := o.CustomDialer.(interface{ SkipTLSHandshake() bool }); ok {
		s.skipTLS = own.SkipTLSHandshake()
	}
	o.CustomDialer = s
	o.SkipHostLookup = true
	return nil
}

func (s *definiteSockets) Dial(network, address string) (net.Conn, error) {
	s.mu.Lock()
	for _, conn := range s.open {
		_ = conn.Close()
	}
	s.open = nil
	s.mu.Unlock()
	conn, err := s.dial(s.ctx, network, address)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		_ = conn.Close()
		return nil, net.ErrClosed
	}
	s.open = append(s.open, conn)
	return conn, nil
}

func (s *definiteSockets) SkipTLSHandshake() bool { return s.skipTLS }

func (s *definiteSockets) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for _, conn := range s.open {
		_ = conn.Close()
	}
	s.open = nil
}

func dialBeside(dialer nats.CustomDialer) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		type dialed struct {
			conn net.Conn
			err  error
		}
		var mu sync.Mutex
		abandoned := false
		done := make(chan dialed, 1)
		go func() {
			conn, err := dialer.Dial(network, address)
			mu.Lock()
			defer mu.Unlock()
			if abandoned {
				if conn != nil {
					_ = conn.Close()
				}
				return
			}
			done <- dialed{conn: conn, err: err}
		}()
		select {
		case got := <-done:
			return got.conn, got.err
		case <-ctx.Done():
			mu.Lock()
			abandoned = true
			mu.Unlock()
			select {
			case got := <-done:
				if got.conn != nil {
					_ = got.conn.Close()
				}
			default:
			}
			return nil, context.Cause(ctx)
		}
	}
}

// SendsSafelyTwice reports whether msg has the outcome of one send when it goes out twice, so
// DefiniteOn may send it again (sendsSafelyTwice names which).
func SendsSafelyTwice(msg *nats.Msg) bool { return sendsSafelyTwice(msg) }

// AskDefinitely sends msg on nc, a connection of DefiniteOn, with a PING behind it, and returns the
// first reply; a refusal before the PING's answer is ErrPublishDenied, which it returns once it has
// heard both, also where nats.go's connection lock is held after the PING's answer. Its reply subject
// has the form of the one nats.go gives a request on nc (the inbox prefix, an id and a token, or the
// bare inbox where nc sends requests of the old style), so a grant of nc's request replies admits it. A
// reply, or the no-responders answer (nats.ErrNoResponders), that came in before nc or ctx ended is its
// answer at once, also where the PING's answer has not come, and where nc is lost before AskDefinitely
// reads it. A refusal of its reply subscription that the server sent before nc or ctx ended is its
// answer, also where the PING's answer or a reply never came, unless the PING's answer confirmed a
// refusal of its publish, which wins also where nc is lost before nats.go reports it. Every other
// outcome, such as an error that nats.go gives before it sends msg, matches ErrNoDefiniteAnswer, and so
// does an ask on a connection that DefiniteOn did not open.
func AskDefinitely(ctx context.Context, nc *nats.Conn, msg *nats.Msg) (*nats.Msg, error) {
	if nc.Opts.UseOldRequestStyle {
		return askDefinitely(ctx, nc, msg, nil)
	}
	return askDefinitely(ctx, nc, msg, func(nc *nats.Conn) string { return nc.NewInbox() + "." })
}

// CreateDefinitely is AskDefinitely for msg, a JetStream consumer create with the action "create" under
// any API prefix. A server before 2.10 reads no action, so a second copy of the create could update the
// consumer: on a connection to such a server CreateDefinitely sends nothing, and its error matches
// ErrNoDefiniteAnswer. In a cluster the metadata leader acts on the create, and CreateDefinitely reads
// only the version of the server nc reaches, so the second copy is safe only where each server of the
// cluster runs 2.10 or later.
func CreateDefinitely(ctx context.Context, nc *nats.Conn, msg *nats.Msg) (*nats.Msg, error) {
	if version := nc.ConnectedServerVersion(); !natsServerMinVersion(version, 2, 10, 0) {
		return nil, fmt.Errorf("%w: %w, and the server is %q", errNoDefiniteAnswer, errCreateActionUnread, version)
	}
	return AskDefinitely(ctx, nc, msg)
}

// PullDefinitely is AskDefinitely for msg, a JetStream pull request, with a reply subject of the form a
// JetStream fetch subscribes (nats.Conn.NewInbox), so a grant faces the pull's reply subscription as it
// faces a fetch's.
func PullDefinitely(ctx context.Context, nc *nats.Conn, msg *nats.Msg) (*nats.Msg, error) {
	return askDefinitely(ctx, nc, msg, nil)
}
