// Package auditreader reads the Envoy hub's JetStream audit events, one for each answer of the
// JetStream API, and writes a line for each write of a stream, with whether a maker made it, a
// heartbeat for each minute, and a line for each span in which it may have missed an event.
// cmd/audit-reader/README.md holds the lines' form.
package auditreader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// Timing holds the reader's spans. A test on a hub whose users live for seconds shortens them.
type Timing struct {
	// Minute is the span of a heartbeat.
	Minute time.Duration
	// UserLife is how long the hub keeps the user it admits at a connection.
	UserLife time.Duration
	// RenewBefore is how long before its user ends the reader starts to replace a connection, so it
	// is also the longest the hub's auth callout may be away without a gap.
	RenewBefore time.Duration
	// Retry is the wait from one attempt at a replacement to the next.
	Retry time.Duration
	// Settle is the time a new subscription gets to reach every server of the hub. A server that
	// does not know of it yet publishes no audit event, and the hub confirms the subscription
	// before its other servers know.
	Settle time.Duration
	// Ping is the wait between two checks that the hub still answers.
	Ping time.Duration
}

func Deployed() Timing {
	return Timing{
		Minute: time.Minute, UserLife: natsgrant.CalloutUserLife, RenewBefore: 5 * time.Minute,
		Retry: 5 * time.Second, Settle: 2 * time.Second, Ping: 2 * time.Second,
	}
}

type Config struct {
	Servers []string
	Token   natscred.TokenReader
	Replica string
	Makers  Makers
	Out     io.Writer
	Log     *slog.Logger
	Timing  Timing
}

// Reader does everything on the goroutine that Run is called on, but the connects, so a write to
// Out that blocks also stops Ready from answering.
type Reader struct {
	config Config
	ledger ledger

	current, next *link
	dialled       chan dialled
	dialling      bool
	dialNext      time.Time
	failures      int
	complainedAt  time.Time
	buffer        int
	now           func() time.Time

	asks chan chan error
}

type dialled struct {
	link *link
	err  error
}

func New(config Config) *Reader {
	r := &Reader{
		config:  config,
		ledger:  ledger{out: config.Out, replica: config.Replica, makers: config.Makers, minute: config.Timing.Minute},
		dialled: make(chan dialled),
		asks:    make(chan chan error),
		buffer:  eventBuffer,
		now:     time.Now,
	}
	r.ledger.fence = r.fence
	return r
}

const (
	beat         = 100 * time.Millisecond
	connectEvery = time.Second
)

// Run reads until ctx ends, and then writes the gap the reader is in, if it is in one. The error is
// that of a line that could not be written.
func (r *Reader) Run(ctx context.Context) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	beats := time.NewTicker(beat)
	defer beats.Stop()
	defer func() {
		r.current.close()
		r.next.close()
	}()
	for r.ledger.err == nil {
		r.tend(ctx)
		select {
		case <-ctx.Done():
			return r.stop()
		case msg := <-r.current.messages():
			r.read(r.current, msg)
			r.resume()
		case msg := <-r.next.messages():
			r.read(r.next, msg)
		case closed := <-r.current.closures():
			r.lose(closed)
		case closed := <-r.next.closures():
			r.finish(r.next)
			r.complain("the hub closed the audit reader's new connection", closed.err)
			r.next = nil
		case <-r.current.lameDucks():
			r.current.lameDuck = true
		case <-r.next.lameDucks():
			r.next.lameDuck = true
		case made := <-r.dialled:
			r.dialling = false
			r.adopt(made)
		case ask := <-r.asks:
			r.ledger.roll(r.now())
			ask <- r.ledger.ready(r.now())
		case <-beats.C:
		}
	}
	return r.ledger.err
}

func (r *Reader) stop() error {
	at := r.now()
	for r.loseClosed() {
	}
	r.ledger.roll(at)
	r.retire(r.current)
	r.retire(r.next)
	r.ledger.stopped(at)
	return r.ledger.err
}

// Ready is nil while the reader reads and its latest heartbeat counts a whole minute that it read.
func (r *Reader) Ready(ctx context.Context) error {
	ask := make(chan error, 1)
	select {
	case r.asks <- ask:
	case <-ctx.Done():
	}
	select {
	case answer := <-ask:
		return answer
	case <-ctx.Done():
		return errors.New("the reader does not answer: it has stopped, or its output takes no line")
	}
}

func (r *Reader) tend(ctx context.Context) {
	r.ledger.roll(r.now())
	now := r.now()
	r.readDrops(now)
	if r.next != nil {
		overlap := 2 * r.config.Timing.Settle
		compared := now.Sub(r.next.comparing)
		switch open := now.Sub(r.next.confirmed); {
		case open >= overlap && compared >= r.config.Timing.Settle && r.next.reads && r.next.shared && len(r.next.missing) == 0:
			r.handOver()
		case !r.next.comparing.IsZero() && compared >= r.config.Timing.Settle+r.config.Timing.Retry && len(r.next.missing) != 0:
			r.complain("the audit reader's new connection does not read every event the old one reads", nil)
			r.retire(r.next)
			r.next = nil
		}
	}
	if r.dialling || r.next != nil || now.Before(r.dialNext) || !r.wantsConnection(now) {
		return
	}
	r.dialling = true
	r.dialNext = now.Add(r.config.Timing.Retry)
	go func() {
		made, err := r.dial()
		select {
		case r.dialled <- dialled{link: made, err: err}:
		case <-ctx.Done():
			made.close()
		}
	}()
}

func (r *Reader) wantsConnection(now time.Time) bool {
	l, timing := r.current, r.config.Timing
	switch {
	case l == nil || l.lameDuck || !now.Before(l.started.Add(timing.UserLife-timing.RenewBefore)):
		return true
	case l.tokenExpiry.IsZero() || now.Before(l.tokenExpiry.Add(-timing.RenewBefore)):
		return false
	}
	r.dialNext = now.Add(timing.Retry)
	token, err := r.token()
	if err != nil {
		r.complain("the audit reader keeps its connection", err)
		return false
	}
	return tokenEnd(token).After(l.tokenExpiry)
}

var errNoToken = errors.New("the token could not be read")

func (r *Reader) token() (string, error) {
	token, err := r.config.Token.Read()
	if err != nil {
		return "", fmt.Errorf("%w: %w", errNoToken, err)
	}
	return token, nil
}

func (r *Reader) adopt(made dialled) {
	if made.err != nil {
		r.complain("the audit reader did not connect to the hub", made.err)
		if r.current == nil {
			r.dialNext = r.now().Add(min(beat<<r.failures, r.config.Timing.Retry))
			r.failures = min(r.failures+1, 10)
		}
		return
	}
	r.failures, r.complainedAt = 0, time.Time{}
	r.config.Log.Info("the audit reader connected to the hub", "server", made.link.server)
	if r.current == nil {
		r.current = made.link
		return
	}
	r.next = made.link
}

func (r *Reader) readWaiting(l *link) {
	for range len(l.messages()) {
		r.read(l, <-l.messages())
	}
}

func (r *Reader) read(l *link, msg *nats.Msg) {
	now := r.now()
	l.taken++
	event, ok := r.ledger.message(now, msg.Data)
	if !ok {
		return
	}
	l.read(now, event.Time)
	settle := r.config.Timing.Settle
	if l.settled(now, settle) {
		l.reads = true
	}
	switch {
	case l == r.next:
		l.ids[event.ID] = struct{}{}
		if _, lacked := l.missing[event.ID]; lacked {
			delete(l.missing, event.ID)
			l.shared = true
		}
	case r.next != nil && r.next.settled(now, settle) && (r.next.comparing.IsZero() || now.Sub(r.next.comparing) < settle):
		if r.next.comparing.IsZero() {
			r.next.comparing = now
		}
		if _, read := r.next.ids[event.ID]; read {
			r.next.shared = true
		} else {
			r.next.missing[event.ID] = struct{}{}
		}
	}
}

func (r *Reader) resume() {
	for r.current != nil && r.current.reads && !r.ledger.isReading() {
		now := r.now()
		if r.ledger.isOver(now) {
			r.ledger.roll(now)
			continue
		}
		r.ledger.reading(now)
	}
}

func (r *Reader) handOver() {
	if !r.loseClosed() {
		r.retire(r.current)
		r.current, r.next = r.next, nil
	}
	r.current.ids, r.current.missing = nil, nil
	r.resume()
}

func (r *Reader) lose(closed closure) {
	lost := r.current
	r.finish(lost)
	r.ledger.lost(lost.lostFrom(closed))
	r.complain("the audit reader lost its connection to the hub", closed.err)
	r.current, r.next = r.next, nil
	r.dialNext = lost.started.Add(connectEvery)
}

func (r *Reader) loseClosed() bool {
	if r.current == nil {
		return false
	}
	select {
	case closed := <-r.current.closed:
		r.lose(closed)
	default:
		if !r.current.conn.IsClosed() {
			return false
		}
		r.lose(closure{at: r.now(), err: r.current.conn.LastError()})
	}
	return true
}

func (r *Reader) retire(l *link) {
	if l == nil {
		return
	}
	at := r.now()
	err := l.sub.Drain()
	if err == nil {
		err = l.flush()
	}
	r.finish(l)
	l.close()
	if err != nil && l == r.current {
		r.unfenced(l, r.ledger.unfenced(at), "terminal", err)
	}
}

func (r *Reader) finish(l *link) {
	r.readWaiting(l)
	r.countDrops(l, r.now())
}

func (r *Reader) readDrops(now time.Time) {
	r.countDrops(r.current, now)
	r.countDrops(r.next, now)
}

func (r *Reader) countDrops(l *link, now time.Time) {
	if l == nil {
		return
	}
	dropped, err := l.sub.Dropped()
	if err != nil {
		dropped = int(l.conn.Stats().InMsgs) - l.taken - len(l.events)
	}
	if dropped > l.dropped {
		r.ledger.dropped(l.checked, now, dropped-l.dropped)
		l.dropped = dropped
	}
	l.checked = now
}

func (r *Reader) fence(end time.Time) bool {
	fenced := true
	for r.current != nil {
		if r.loseClosed() {
			continue
		}
		l := r.current
		err := l.flush()
		if err != nil && r.loseClosed() {
			continue
		}
		if err != nil {
			r.unfenced(l, end, "minute", err)
			fenced = false
		}
		r.finish(l)
		r.finish(r.next)
		if !r.loseClosed() {
			break
		}
	}
	return fenced
}

func (r *Reader) unfenced(l *link, end time.Time, phase string, err error) {
	outcome := natsconn.ConnectionClass(err)
	if errors.Is(err, context.DeadlineExceeded) {
		outcome = "timeout"
	}
	r.config.Log.Warn("the audit reader could not account for a connection's events, and withholds a heartbeat that would count their minute",
		"minute_end", end.UTC(), "server", l.server, "connection_started", l.started.UTC(), "phase", phase, "outcome", outcome)
}

func (r *Reader) complain(message string, err error) {
	if time.Since(r.complainedAt) < natsconn.ReconnectErrorInterval {
		return
	}
	r.complainedAt = time.Now()
	switch {
	case err == nil:
		r.config.Log.Warn(message)
	case errors.Is(err, errNoToken):
		r.config.Log.Warn(message, "error", err)
	default:
		r.config.Log.Warn(message, "error", natsconn.ConnectionClass(err))
	}
}
