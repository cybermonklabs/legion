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

	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

type link struct {
	conn   *nats.Conn
	sub    *nats.Subscription
	events chan *nats.Msg
	closed chan closure
	lame   chan struct{}
	status <-chan nats.SubStatus

	server      string
	started     time.Time
	connected   time.Time
	confirmed   time.Time
	tokenExpiry time.Time

	lameDuck     bool
	lastEvent    time.Time
	qualified    time.Time
	eligible     time.Time
	currentSince time.Time
	owesFrom     time.Time
	earned       time.Time
	ended        bool
	prefixes     []*idPrefix
	taken        int
	dropped      int
	checked      time.Time
	sampled      bool
	overflowOpen bool
	uncertain    bool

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

func (r *Reader) dial(token string) (*link, error) {
	var err error
	l := &link{
		events: make(chan *nats.Msg, r.buffer), closed: make(chan closure, 1), lame: make(chan struct{}, 1),
		started: time.Now(), ids: map[string]struct{}{}, missing: map[string]struct{}{},
	}
	l.tokenExpiry = tokenEnd(token)
	l.conn, err = natsconn.Connect(strings.Join(r.config.Servers, ","),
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
	return l, nil
}

func (l *link) confirm() (time.Time, error) {
	err := l.conn.FlushTimeout(connectTimeout)
	if refused := l.conn.LastError(); err == nil && errors.Is(refused, nats.ErrPermissionViolation) {
		err = refused
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("subscribe to the audit events: %w", err)
	}
	return time.Now(), nil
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
	return l != nil && !l.confirmed.IsZero() && !at.Before(l.confirmed.Add(settle))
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

func (l *link) drainStatus() {
	for drained := 1; ; drained++ {
		select {
		case status, open := <-l.status:
			if !open {
				l.status = nil
				return
			}
			l.overflowOpen = status == nats.SubscriptionSlowConsumer || drained >= cap(l.status)
			l.uncertain = l.uncertain || l.overflowOpen
		default:
			return
		}
	}
}
