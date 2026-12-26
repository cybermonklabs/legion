package auditreader

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

type link struct {
	conn   *nats.Conn
	sub    *nats.Subscription
	events chan *nats.Msg
	closed chan closure
	lame   chan struct{}

	server      string
	started     time.Time
	connected   time.Time
	confirmed   time.Time
	tokenExpiry time.Time

	lameDuck     bool
	lastEvent    time.Time
	qualified    time.Time
	currentSince time.Time
	earned       time.Time
	ended        bool
	prefixes     []*idPrefix
	taken        int
	dropped      int
	checked      time.Time

	ids, missing map[string]struct{}
	shared       bool
	comparing    time.Time
}

type closure struct {
	at  time.Time
	err error
}

const (
	connectTimeout = 5 * time.Second
	eventBuffer    = 1 << 15
	pingsOut       = 2
	fenceTimeout   = 2 * time.Second
)

func (r *Reader) dial(token string, published chan<- dialled) (made *link, err error) {
	locked := false
	if published != nil {
		defer func() {
			if !locked {
				r.dialMu.Lock()
			}
			if !r.dialStopped {
				published <- dialled{link: made, err: err}
			}
			r.dialMu.Unlock()
		}()
	}
	if token == "" {
		if token, err = r.token(); err != nil {
			return nil, err
		}
	}
	l := &link{
		events: make(chan *nats.Msg, r.buffer), closed: make(chan closure, 1), lame: make(chan struct{}, 1),
		started: time.Now(), ids: map[string]struct{}{}, missing: map[string]struct{}{},
	}
	l.tokenExpiry = tokenEnd(token)
	l.conn, err = nats.Connect(strings.Join(r.config.Servers, ","),
		nats.UserInfo(natscred.ServiceUser, token), nats.Name("envoy-audit-reader "+r.config.Replica),
		nats.Timeout(connectTimeout), nats.FlusherTimeout(fenceTimeout), nats.NoReconnect(), nats.DontRandomize(),
		nats.PingInterval(r.config.Timing.Ping), nats.MaxPingsOutstanding(pingsOut),
		nats.NoCallbacksAfterClientClose(),
		nats.ClosedHandler(func(conn *nats.Conn) { l.closed <- closure{at: time.Now(), err: conn.LastError()} }),
		nats.LameDuckModeHandler(func(*nats.Conn) {
			select {
			case l.lame <- struct{}{}:
			default:
			}
		}),
		nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
	if err != nil {
		return nil, err
	}
	l.server = l.conn.ConnectedServerName()
	l.connected = time.Now()
	if published != nil {
		r.dialMu.Lock()
		locked = true
		if r.dialStopped {
			l.close()
			return nil, context.Canceled
		}
	}
	if l.sub, err = l.conn.ChanSubscribe(natsgrant.AuditSubject, l.events); err == nil {
		err = l.conn.FlushTimeout(connectTimeout)
	}
	if refused := l.conn.LastError(); err == nil && errors.Is(refused, nats.ErrPermissionViolation) {
		err = refused
	}
	if err != nil {
		l.conn.Close()
		return nil, fmt.Errorf("subscribe to the audit events: %w", err)
	}
	l.confirmed = time.Now()
	l.checked = l.confirmed
	return l, nil
}

func (l *link) lostFrom(c closure) time.Time {
	last := cmp.Or(l.lastEvent, l.confirmed)
	if last.Before(c.at) && (errors.Is(c.err, nats.ErrStaleConnection) || c.at.Sub(last) > silence) {
		return last
	}
	return c.at
}

const silence = 5 * time.Second

func tokenEnd(token string) time.Time {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}
	}
	var claims struct {
		Expiry int64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Expiry <= 0 {
		return time.Time{}
	}
	return time.Unix(claims.Expiry, 0)
}

func (l *link) settled(at time.Time, settle time.Duration) bool {
	return l != nil && !at.Before(l.confirmed.Add(settle))
}

func (l *link) messages() <-chan *nats.Msg {
	if l == nil {
		return nil
	}
	return l.events
}

func (l *link) closures() <-chan closure {
	if l == nil {
		return nil
	}
	return l.closed
}

func (l *link) lameDucks() <-chan struct{} {
	if l == nil {
		return nil
	}
	return l.lame
}

func (l *link) flush() error {
	ctx, cancel := context.WithTimeout(context.Background(), fenceTimeout)
	defer cancel()
	return l.conn.FlushWithContext(ctx)
}

func (l *link) close() {
	if l != nil {
		l.conn.Close()
	}
}

func (l *link) read(at, sent time.Time) {
	l.lastEvent = at
	if !sent.IsZero() && sent.Before(at) {
		l.lastEvent = sent
	}
}

func (l *link) earnReading() {
	if !l.earned.IsZero() {
		return
	}
	l.earned = l.qualified
	if l.currentSince.After(l.earned) {
		l.earned = l.currentSince
	}
}
