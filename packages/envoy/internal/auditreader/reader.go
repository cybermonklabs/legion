// Package auditreader reads the Envoy hub's JetStream audit events and writes a line for each write
// of a stream, with whether a maker made it, a line for each request for a stream that the hub lacks,
// a heartbeat for each minute, and a line for each gap that it finds.
// cmd/audit-reader/README.md holds the lines' form.
package auditreader

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// Timing holds the reader's spans. A test on a hub whose users live for seconds shortens them.
type Timing struct {
	// Minute is the span of a heartbeat.
	Minute time.Duration
	// UserLife is the longest that the hub keeps the user it admits at a connection. The hub's auth
	// callout can draw a shorter life (natscred.ShortestCalloutLife), and does not tell the reader.
	UserLife time.Duration
	// RenewBefore is how long before the earliest end of its user the reader starts to replace a
	// connection, so it is also the longest the hub's auth callout may be away without a gap.
	RenewBefore time.Duration
	// Retry is the wait from one attempt at a replacement to the next.
	Retry time.Duration
	// Settle is the time a new subscription gets to reach every server of the hub. A server that
	// does not know of it yet publishes no audit event, and the hub confirms the subscription
	// before its other servers know.
	Settle time.Duration
	// Ping is the wait between two checks that the hub still answers.
	Ping time.Duration
	// Ask is the wait between two requests of the reader's own, where Config.AskAccountInfo is set.
	// A minute that holds none of them counts nothing on a hub that nobody else asks.
	Ask time.Duration
}

func Deployed() Timing {
	return Timing{
		Minute: time.Minute, UserLife: natsgrant.CalloutUserLife, RenewBefore: 5 * time.Minute,
		Retry: 5 * time.Second, Settle: 2 * time.Second, Ping: 2 * time.Second, Ask: 30 * time.Second,
	}
}

type Config struct {
	Servers []string
	Token   natscred.TokenReader
	Subject string
	// AskAccountInfo has the reader ask the hub for its account's JetStream usage every Timing.Ask, so
	// that the hub publishes an audit event even where nobody else asks it for anything. The request
	// names no reply subject: the audit event is the whole use of it.
	AskAccountInfo bool
	Replica        string
	Makers         Makers
	Out            io.Writer
	Log            *slog.Logger
	Timing         Timing
}

// Reader owns transport state and accounting on Run's goroutine; credential reads, connections and
// subscription confirmation waits run apart from it. A blocked Out also stops Ready from answering.
type Reader struct {
	config Config
	ledger ledger

	current, next *link
	pending       *link
	dialled       chan dialled
	tokens        chan tokenRead
	acquiring     bool
	dialling      bool
	dialOverlap   bool
	dialPrefixes  []*idPrefix
	dialReads     []comparisonRead
	dialNext      time.Time
	failures      int
	complainedAt  time.Time
	askNext       time.Time
	buffer        int
	now           func() time.Time

	asks chan chan error
}

type dialled struct {
	link      *link
	err       error
	confirmed time.Time
}

type tokenRead struct {
	link  *link
	token string
	err   error
}

type comparisonRead struct {
	id string
	at time.Time
}

func New(config Config) *Reader {
	r := &Reader{
		config:  config,
		ledger:  ledger{out: config.Out, replica: config.Replica, makers: config.Makers, minute: config.Timing.Minute},
		dialled: make(chan dialled),
		tokens:  make(chan tokenRead, 1),
		asks:    make(chan chan error),
		buffer:  eventBuffer,
		now:     time.Now,
	}
	r.ledger.fence = r.fence
	r.ledger.readingEpoch = r.readingEpoch
	return r
}

const (
	beat         = 100 * time.Millisecond
	connectEvery = time.Second
)

// Run reads until ctx ends, and then writes the gap the reader is in, if it is in one. The error is
// that of a line that could not be written.
func (r *Reader) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	beats := time.NewTicker(beat)
	defer beats.Stop()
	defer func() {
		r.pending.close()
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
			r.loseNext(closed)
		case <-r.current.lameDucks():
			if !r.current.lameDuck {
				r.current.lameDuck = true
				r.renewLameDuck()
			}
		case <-r.next.lameDucks():
			r.next.lameDuck = true
		case made := <-r.dialled:
			r.acceptDial(ctx, made)
		case read := <-r.tokens:
			r.acceptToken(ctx, read)
		case ask := <-r.asks:
			r.ledger.roll(r.now())
			for r.loseClosed() {
			}
			ask <- r.ledger.ready(r.now())
		case <-beats.C:
		}
	}
	return r.ledger.err
}

func (r *Reader) stop() error {
	at := r.now()
	r.ledger.stopAt = at
	if pending := r.endDial(); pending != nil {
		r.discard(pending)
	}
	for r.loseClosed() {
	}
	closes := r.ledger.isOver(at)
	r.ledger.roll(at)
	if closes {
		r.readDrops()
	}
	for r.loseClosed() {
	}
	r.retire(r.current)
	r.retire(r.next)
	r.ledger.stopped(at)
	return r.ledger.err
}

// Ready is nil while the reader reads, it has read an event in the last minute, and its latest heartbeat counts a whole minute.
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
	r.takeDial(ctx)
	r.ledger.roll(r.now())
	r.readDrops()
	if closed, ok := r.closed(r.next); ok {
		r.loseNext(closed)
	}
	r.resume()
	now := r.now()
	if r.next != nil {
		overlap := 2 * r.config.Timing.Settle
		compared := now.Sub(r.next.comparing)
		switch open := now.Sub(r.next.confirmed); {
		case open >= overlap && compared >= r.config.Timing.Settle && !r.next.qualified.IsZero() && r.next.shared && len(r.next.missing) == 0:
			r.handOver()
		case !r.next.comparing.IsZero() && compared >= r.config.Timing.Settle+r.config.Timing.Retry && len(r.next.missing) != 0:
			r.complain("the audit reader's new connection does not read every event the old one reads", nil)
			r.retire(r.next)
			r.next = nil
			r.endOverlap()
		}
	}
	r.askAccountInfo()
	now = r.now()
	if r.acquiring || r.dialling || r.next != nil || now.Before(r.dialNext) {
		return
	}
	if wants, _ := r.wantsConnection(now); wants {
		r.readToken(now)
	}
}

func (r *Reader) askAccountInfo() {
	now, l := r.now(), r.current
	if !r.config.AskAccountInfo || now.Before(r.askNext) || !l.settled(now, r.config.Timing.Settle) {
		return
	}
	r.askNext = now.Add(r.config.Timing.Ask)
	err := l.conn.LastError()
	if !errors.Is(err, nats.ErrPermissionViolation) {
		err = l.conn.Publish(natsgrant.AccountInfo, nil)
	}
	if err != nil {
		r.complain("the audit reader could not ask the hub for its account's JetStream usage", err)
	}
}

func (r *Reader) renewLameDuck() {
	if r.current != nil && r.current.lameDuck && !r.acquiring && !r.dialling && r.next == nil {
		r.dialNext = time.Time{}
	}
}

func (r *Reader) readToken(now time.Time) {
	r.acquiring = true
	r.dialNext = now.Add(r.config.Timing.Retry)
	current := r.current
	go func() {
		token, err := r.token()
		r.tokens <- tokenRead{link: current, token: token, err: err}
	}()
}

func (r *Reader) acceptToken(ctx context.Context, read tokenRead) {
	r.acquiring = false
	for r.loseClosed() {
	}
	now := r.now()
	if r.current != read.link && (r.current != nil || read.err != nil || now.Before(r.dialNext)) {
		return
	}
	wants, later := r.wantsConnection(now)
	switch {
	case read.err != nil && later:
		r.complain("the audit reader keeps its connection", read.err)
	case read.err != nil:
		r.notConnected(read.err)
	case wants && (!later || tokenEnd(read.token).After(r.current.tokenExpiry)):
		r.startDial(ctx, read.token)
	}
}

func (r *Reader) startDial(ctx context.Context, token string) {
	r.dialling = true
	r.dialOverlap = r.current != nil
	r.dialReads = nil
	if r.dialOverlap {
		r.ledger.startOverlap()
	}
	go func() {
		made, err := r.dial(token)
		select {
		case r.dialled <- dialled{link: made, err: err}:
		case <-ctx.Done():
			made.close()
		}
	}()
}

func (r *Reader) wantsConnection(now time.Time) (wants, later bool) {
	l, timing := r.current, r.config.Timing
	if l == nil || l.lameDuck {
		return true, false
	}
	left := timing.UserLife
	if !l.tokenExpiry.IsZero() {
		left = min(left, l.tokenExpiry.Sub(l.started)-time.Second)
	}
	earliest := l.started.Add(natscred.ShortestCalloutLife(left)).Truncate(time.Second)
	if now.Before(earliest.Add(-timing.RenewBefore)) {
		return false, false
	}
	return true, !l.tokenExpiry.IsZero() && l.tokenExpiry.Before(userEnd(l.connected, timing))
}

func userEnd(admitted time.Time, timing Timing) time.Time {
	return admitted.Add(timing.UserLife).Truncate(time.Second)
}

var errNoToken = errors.New("the token could not be read")

func (r *Reader) token() (string, error) {
	token, err := r.config.Token.Read()
	if err != nil {
		return "", fmt.Errorf("%w: %w", errNoToken, err)
	}
	return token, nil
}

func (r *Reader) takeDial(ctx context.Context) {
	select {
	case made := <-r.dialled:
		r.acceptDial(ctx, made)
	default:
	}
}

func (r *Reader) acceptDial(ctx context.Context, made dialled) {
	if made.err != nil || r.pending != nil {
		if made.link != nil {
			made.link.confirmed = made.confirmed
			if made.err == nil && made.link.settled(made.link.eligible, r.config.Timing.Settle) {
				made.link.qualified = made.link.eligible
			}
			made.link.eligible = time.Time{}
		}
		r.adopt(made)
		return
	}
	r.pending = made.link
	r.pending.checked = r.now()
	var err error
	r.pending.sub, err = r.pending.conn.ChanSubscribe(cmp.Or(r.config.Subject, natsgrant.AuditSubject), r.pending.events)
	if err != nil {
		r.adopt(dialled{link: r.pending, err: err})
		return
	}
	r.pending.status = r.pending.sub.StatusChanged(nats.SubscriptionSlowConsumer, nats.SubscriptionActive)
	r.countDrops(r.pending)
	go func(l *link) {
		confirmed, err := l.confirm()
		select {
		case r.dialled <- dialled{link: l, confirmed: confirmed, err: err}:
		case <-ctx.Done():
		}
	}(r.pending)
}

func (r *Reader) endDial() *link {
	pending := r.pending
	r.pending = nil
	return pending
}

func (r *Reader) discard(l *link) {
	r.finish(l)
	l.ended = true
	l.close()
	r.finish(l)
}

func (r *Reader) adopt(made dialled) {
	r.dialling = false
	reads := r.dialReads
	r.dialReads = nil
	r.pending = nil
	if made.err != nil {
		if made.link != nil {
			r.discard(made.link)
		}
		if r.dialOverlap {
			r.endOverlap()
		}
		r.releasePrefixes(r.dialPrefixes)
		r.dialPrefixes = nil
		r.notConnected(made.err)
		return
	}
	r.failures, r.complainedAt = 0, time.Time{}
	made.link.prefixes = append(made.link.prefixes, r.dialPrefixes...)
	r.dialPrefixes = nil
	r.config.Log.Info("the audit reader connected to the hub", "server", made.link.server)
	if r.current == nil {
		r.current = made.link
		r.current.currentSince = r.now()
		r.current.owesFrom = r.current.currentSince
		r.earnReading(r.current)
		if r.dialOverlap {
			r.endOverlap()
		}
		return
	}
	r.ledger.startOverlap()
	r.next = made.link
	for _, read := range reads {
		r.compare(read.id, read.at)
	}
}

func (r *Reader) notConnected(err error) {
	r.complain("the audit reader did not connect to the hub", err)
	if r.current == nil {
		r.dialNext = r.now().Add(min(beat<<r.failures, r.config.Timing.Retry))
		r.failures = min(r.failures+1, 10)
	}
}

func (r *Reader) readWaiting(l *link) {
	for range len(l.messages()) {
		r.read(l, <-l.messages())
	}
}

func (r *Reader) read(l *link, msg *nats.Msg) {
	live := !l.ended && !l.conn.IsClosed() && len(l.closed) == 0
	now := r.now()
	l.taken++
	event, ok := r.ledger.decode(now, msg.Data)
	if !ok {
		return
	}
	found, err := event.Finding()
	l.read(now, event.Time)
	if l == r.pending && l.confirmed.IsZero() && live && err == nil {
		l.eligible = now
	}
	settle := r.config.Timing.Settle
	if l.settled(now, settle) && live && err == nil {
		if l.qualified.IsZero() {
			l.qualified = now
		}
		if l == r.current {
			l.earnReading()
		}
	}
	switch {
	case l == r.next || l == r.pending:
		l.ids[event.ID] = struct{}{}
		if _, lacked := l.missing[event.ID]; lacked {
			delete(l.missing, event.ID)
			l.shared = true
		}
	case l == r.current:
		if r.dialling && r.dialOverlap {
			r.dialReads = append(r.dialReads, comparisonRead{id: event.ID, at: now})
		}
		r.compare(event.ID, now)
	}
	r.ledger.event(now, event, found, err)
}

func (r *Reader) compare(id string, at time.Time) {
	next, settle := r.next, r.config.Timing.Settle
	if !next.settled(at, settle) || (!next.comparing.IsZero() && at.Sub(next.comparing) >= settle) {
		return
	}
	if next.comparing.IsZero() {
		next.comparing = at
	}
	if _, read := next.ids[id]; read {
		next.shared = true
	} else {
		next.missing[id] = struct{}{}
	}
}

func (r *Reader) readingEpoch() time.Time {
	l := r.current
	if l == nil || l.conn.IsClosed() || len(l.closed) != 0 {
		return time.Time{}
	}
	return l.earned
}

func (r *Reader) earnReading(l *link) {
	if !l.earned.IsZero() || l.qualified.IsZero() || l.ended || l.conn.IsClosed() || len(l.closed) != 0 {
		return
	}
	l.earnReading()
}

func (r *Reader) endOverlap() {
	prefix := r.ledger.endOverlap()
	if prefix == nil {
		return
	}
	for _, l := range []*link{r.current, r.next} {
		if l != nil {
			l.prefixes = append(l.prefixes, prefix)
			prefix.waiting++
		}
	}
	if r.dialling && r.dialOverlap {
		r.dialPrefixes = append(r.dialPrefixes, prefix)
		prefix.waiting++
	}
	if prefix.waiting == 0 {
		r.ledger.releasePrefix(prefix)
	}
}

func (r *Reader) releasePrefixes(prefixes []*idPrefix) {
	for _, prefix := range prefixes {
		prefix.waiting--
		if prefix.waiting == 0 {
			r.ledger.releasePrefix(prefix)
		}
	}
}

func (r *Reader) resume() {
	for r.current != nil {
		if r.loseClosed() {
			continue
		}
		now := r.now()
		if r.ledger.isOver(now) {
			r.ledger.roll(now)
			continue
		}
		if r.current.earned.IsZero() || r.ledger.isReading() {
			return
		}
		r.ledger.resume()
		return
	}
}

func (r *Reader) handOver() {
	unsubscribed := r.now()
	if closed, ok := r.closed(r.next); ok {
		r.loseNext(closed)
		return
	}
	if !r.loseClosed() {
		old := r.current
		r.retire(old)
		if !old.earned.IsZero() {
			r.ledger.rememberReading(old.earned, time.Time{})
		}
		r.current, r.next = r.next, nil
		r.current.currentSince, r.current.owesFrom = r.now(), unsubscribed
		r.earnReading(r.current)
		r.endOverlap()
		r.renewLameDuck()
	}
	r.current.ids, r.current.missing = nil, nil
	r.resume()
}

func (r *Reader) lose(closed closure) {
	lost := r.current
	lost.ended = true
	r.finish(lost)
	epoch := lost.earned
	if epoch.After(closed.at) {
		epoch = time.Time{}
	}
	r.ledger.rememberReading(epoch, lost.lostFrom(closed))
	r.releasePrefixes(lost.prefixes)
	lost.prefixes = nil
	r.complain("the audit reader lost its connection to the hub", closed.err)
	r.current, r.next = r.next, nil
	if r.current != nil {
		r.current.currentSince = r.now()
		if closed.at.After(r.current.currentSince) {
			r.current.currentSince = closed.at
		}
		r.current.owesFrom = r.current.currentSince
		r.earnReading(r.current)
		r.endOverlap()
	} else if !r.dialling || !r.dialOverlap {
		r.ledger.forgetIDs()
	} else {
		r.endOverlap()
	}
	r.dialNext = lost.started.Add(connectEvery)
	r.renewLameDuck()
}

func (r *Reader) loseNext(closed closure) {
	r.next.ended = true
	r.finish(r.next)
	r.releasePrefixes(r.next.prefixes)
	r.next.prefixes = nil
	r.complain("the hub closed the audit reader's new connection", closed.err)
	r.next = nil
	r.endOverlap()
}

func (r *Reader) loseClosed() bool {
	if closed, ok := r.closed(r.current); ok {
		r.lose(closed)
		return true
	}
	return false
}

func (r *Reader) closed(l *link) (closure, bool) {
	if l == nil {
		return closure{}, false
	}
	select {
	case closed := <-l.closed:
		return closed, true
	default:
		if !l.conn.IsClosed() {
			return closure{}, false
		}
		return closure{at: r.now(), err: l.conn.LastError()}, true
	}
}

func (r *Reader) retire(l *link) {
	if l == nil {
		return
	}
	began := r.now()
	err := l.sub.Drain()
	if err == nil {
		err = l.flush()
	}
	if err == nil && r.now().Sub(began) > fenceTimeout {
		err = context.DeadlineExceeded
	}
	r.finish(l)
	l.ended = true
	l.close()
	r.finish(l)
	r.releasePrefixes(l.prefixes)
	l.prefixes = nil
	if err != nil && l == r.current {
		until := r.ledger.unfenced(r.now())
		for end := r.ledger.counting.Add(r.ledger.minute); !end.After(until); end = end.Add(r.ledger.minute) {
			if !l.owesFrom.Before(end) {
				continue
			}
			r.unfenced(l, end, "terminal", err)
		}
	}
}

func (r *Reader) finish(l *link) {
	if l == nil {
		return
	}
	r.readWaiting(l)
	r.countDrops(l)
}

func (r *Reader) readDrops() {
	r.countDrops(r.current)
	r.countDrops(r.next)
	r.countDrops(r.pending)
}

func (r *Reader) countDrops(l *link) {
	if l == nil || l.sub == nil {
		return
	}
	l.drainStatus()
	sampledAt := r.now()
	dropped, err := l.sub.Dropped()
	if err != nil {
		l.drainStatus()
		if l.sampled && !l.uncertain {
			return
		}
		dropped = int(l.conn.Stats().InMsgs) - l.taken - len(l.events)
	}
	if dropped > l.dropped {
		r.ledger.dropped(l.checked, r.now(), dropped-l.dropped)
		l.dropped = dropped
	}
	if err == nil {
		l.sampled, l.uncertain = true, l.overflowOpen
		if !r.ledger.isOver(sampledAt) {
			l.checked = sampledAt
		}
	}
}

func (r *Reader) fence(end time.Time) bool {
	fenced := true
	for {
		if r.loseClosed() {
			continue
		}
		if l := r.current; l != nil {
			err := l.flush()
			if err != nil && r.loseClosed() {
				continue
			}
			if err != nil && l.owesFrom.Before(end) {
				r.unfenced(l, end, "minute", err)
				fenced = false
			}
			r.finish(l)
			if err == nil {
				r.releasePrefixes(l.prefixes)
				l.prefixes = nil
			}
			r.finish(r.next)
		}
		r.finish(r.pending)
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
