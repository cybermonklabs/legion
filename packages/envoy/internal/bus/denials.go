package bus

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"weak"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

var publishRefusal = regexp.MustCompile(`Publish to ("(?:[^"\\]|\\.)*")`)

func unloggedPublishRefusals(record func(*nats.Conn, error)) nats.Option {
	return func(o *nats.Options) error {
		logged := o.AsyncErrorCB
		o.AsyncErrorCB = func(nc *nats.Conn, sub *nats.Subscription, err error) {
			if sub == nil && errors.Is(err, nats.ErrPermissionViolation) && publishRefusal.MatchString(err.Error()) {
				record(nc, err)
				return
			}
			if logged != nil {
				logged(nc, sub, err)
			}
		}
		return nil
	}
}

func refusedSubscriptions() nats.Option {
	return func(o *nats.Options) error {
		o.PermissionErrOnSubscribe = true
		logged := o.AsyncErrorCB
		o.AsyncErrorCB = func(nc *nats.Conn, sub *nats.Subscription, err error) {
			if refusal, ok := readSubscriptionRefusal(err); ok {
				if refusal.taken {
					_ = nc.ForceReconnect()
				}
				return
			}
			if logged != nil {
				logged(nc, sub, err)
			}
		}
		return nil
	}
}

// RefusedPublishSubject is the subject that err, a refusal of a publish, names. An uncertain outcome
// (ErrPublishUncertain) names none: the refusal it quotes can be another send's.
func RefusedPublishSubject(err error) (string, bool) {
	if errors.Is(err, ErrPublishUncertain) {
		return "", false
	}
	match := publishRefusal.FindStringSubmatch(err.Error())
	if match == nil {
		return "", false
	}
	subject, unquoteErr := strconv.Unquote(match[1])
	if unquoteErr != nil {
		return "", false
	}
	return subject, true
}

// publishRefusalOf is the subject of err where err is the server's refusal of a publish as nats.go
// reports it, on the connection's last error or its error callback.
func publishRefusalOf(err error) (string, bool) {
	if err == nil || !errors.Is(err, nats.ErrPermissionViolation) {
		return "", false
	}
	return RefusedPublishSubject(err)
}

// ErrPublishUncertain is the outcome of a send on a connection that other sends share when NATS
// refused a publish to the send's subject while the send was open, and neither a reply nor the
// stream's acknowledgement came in. The server's refusal names the subject alone, and nats.go keeps
// it as the connection's last error and hands it to the error callback later, so the refusal can be
// an earlier send's of the same subject. It matches ErrPublishUnconfirmed, since the send may have
// been taken, and never ErrPublishDenied: it starts no grant backoff. A send that is safe to send
// twice gets a definite answer instead, from a connection of its own that carries it alone
// (definiteCall); the rest keep this outcome.
var ErrPublishUncertain = errors.New("NATS refused a publish to this subject while this send was open, and the refusal can be another send's")

type publishUncertain struct {
	subject   string
	violation error
}

func (e *publishUncertain) Error() string {
	return fmt.Sprintf("bus: %v to %q: %s", ErrPublishUncertain, e.subject, e.violation.Error())
}

func (e *publishUncertain) Unwrap() []error {
	return []error{ErrPublishUncertain, ErrPublishUnconfirmed}
}

// uncertainOver returns uncertain over ended, the timeout or the end of the context the send stopped
// on, so a caller that tries a timeout again still does.
func uncertainOver(uncertain, ended error) error {
	if ended == nil || errors.Is(ended, ErrPublishUncertain) {
		return uncertain
	}
	return &uncertainBeside{uncertain: uncertain, ended: ended}
}

// uncertainBeside is an uncertain outcome of a send that also ended without its answer for another
// reason, ended: a timeout, or the loss of its connection.
type uncertainBeside struct {
	uncertain error
	ended     error
}

func (e *uncertainBeside) Error() string { return e.uncertain.Error() + ": " + e.ended.Error() }

func (e *uncertainBeside) Unwrap() []error { return []error{e.uncertain, e.ended} }

// endedBesideUncertain is the other reason an uncertain outcome ended without its answer
// (uncertainBeside), or nil where the refusal alone made it uncertain.
func endedBesideUncertain(err error) error {
	if beside, ok := errors.AsType[*uncertainBeside](err); ok {
		return beside.ended
	}
	return nil
}

// openPublishes holds the bus's sends that are open on a connection: their publish is on its way or
// made, and no answer has come. nats.go reports a refusal of a publish with its subject alone on the
// connection's error callback, and each open send of that subject on that connection hears it
// (hearPublishRefusal). A refusal that no open send hears is dropped: the bus keeps no record of
// refusals, so a refusal can reach only a send that was open when it came.
var openPublishes struct {
	mu sync.Mutex
	on map[*nats.Conn]map[*openPublish]struct{}
}

type openPublish struct {
	conn    *nats.Conn
	matches func(subject string) bool
	heard   chan struct{}

	// Guarded by openPublishes.mu.
	armed     bool
	closed    bool
	subject   string
	violation error
}

// openPublishOn opens a send on conn whose publishes go to subjects matches accepts, and
// openArmedOn opens one whose publish goes to nats.go at once. Open it before the publish, arm it as
// the bus gives its publish to nats.go, and close it once the send has its answer. A send hears a
// refusal only once it is armed: a refusal that came before its publish went to nats.go is not its
// own, and stops nothing. A flush that proves the server took the publish settles the send (settle):
// it hears nothing more until it arms again for its next publish, as a send that tries again does. A
// send with no connection hears nothing.
func openArmedOn(conn *nats.Conn, matches func(subject string) bool) *openPublish {
	p := openPublishOn(conn, matches)
	p.arm()
	return p
}

func openPublishOn(conn *nats.Conn, matches func(subject string) bool) *openPublish {
	p := &openPublish{conn: conn, matches: matches, heard: make(chan struct{})}
	if conn == nil || matches == nil {
		p.closed = true
		return p
	}
	openPublishes.mu.Lock()
	defer openPublishes.mu.Unlock()
	if openPublishes.on == nil {
		openPublishes.on = make(map[*nats.Conn]map[*openPublish]struct{})
	}
	sends := openPublishes.on[conn]
	if sends == nil {
		sends = make(map[*openPublish]struct{})
		openPublishes.on[conn] = sends
	}
	sends[p] = struct{}{}
	return p
}

func subjectIn(subjects []string) func(string) bool {
	return func(subject string) bool { return slices.Contains(subjects, subject) }
}

func subjectIs(subject string) func(string) bool {
	return func(refused string) bool { return refused == subject }
}

// builtOnce builds a send's subjects on their first use, and only then: only a refusal the send hears,
// or a logged bucket refusal that its answer may clear, reads them, so a send on the hot path with
// neither builds none.
func builtOnce(subjects func() []string) (named func() []string, matches func(string) bool) {
	named = sync.OnceValue(subjects)
	return named, func(subject string) bool { return slices.Contains(named(), subject) }
}

// afterAnswerOf is afterAnswer of subjects that are built only where a bucket refusal is logged.
func (c *Client) afterAnswerOf(subjects func() []string, err error) error {
	if c == nil || !c.hasBucketRefusalLog.Load() {
		return err
	}
	return c.afterAnswer(subjects(), err, false)
}

// arm starts the send's hearing: the bus gives its publish to nats.go now.
func (p *openPublish) arm() {
	if p == nil {
		return
	}
	openPublishes.mu.Lock()
	defer openPublishes.mu.Unlock()
	p.armed = true
}

// settle stops the send's hearing until it arms again: a flush proved that the server took its
// publish, so a later refusal of its subject is not that publish's.
func (p *openPublish) settle() {
	if p == nil {
		return
	}
	openPublishes.mu.Lock()
	defer openPublishes.mu.Unlock()
	p.armed = false
}

// armOpenPublish arms the send open in ctx (withOpenPublish), if any.
func armOpenPublish(ctx context.Context) {
	openPublishIn(ctx).arm()
}

// close stops the send's hearing. A refusal it heard before stays its own.
func (p *openPublish) close() {
	if p == nil {
		return
	}
	openPublishes.mu.Lock()
	defer openPublishes.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	sends := openPublishes.on[p.conn]
	delete(sends, p)
	if len(sends) == 0 {
		delete(openPublishes.on, p.conn)
	}
}

// hearingPublishRefusals has every connection the bus opens tell its open sends of each refusal of a
// publish (connectTrying), before the error callback that settings installed.
func hearingPublishRefusals(report nats.ErrHandler) nats.ErrHandler {
	return func(nc *nats.Conn, sub *nats.Subscription, err error) {
		if sub == nil {
			hearPublishRefusal(nc, err)
		}
		if report != nil {
			report(nc, sub, err)
		}
	}
}

func hearPublishRefusal(nc *nats.Conn, err error) {
	subject, ok := publishRefusalOf(err)
	if !ok {
		return
	}
	openPublishes.mu.Lock()
	defer openPublishes.mu.Unlock()
	for p := range openPublishes.on[nc] {
		if p.armed && p.matches(subject) {
			p.hearLocked(subject, err)
		}
	}
}

// hear is a refusal of subject that the send read from its connection's last error after its own
// flush.
func (p *openPublish) hear(subject string, violation error) {
	openPublishes.mu.Lock()
	defer openPublishes.mu.Unlock()
	if !p.closed && p.armed && p.matches(subject) {
		p.hearLocked(subject, violation)
	}
}

func (p *openPublish) hearLocked(subject string, violation error) {
	if p.violation != nil {
		return
	}
	p.subject, p.violation = subject, violation
	close(p.heard)
}

func (p *openPublish) heardRefusal() <-chan struct{} {
	if p == nil {
		return nil
	}
	return p.heard
}

// uncertain is the send's outcome where it heard a refusal of its subject, and nil where it heard
// none.
func (p *openPublish) uncertain() error {
	if p == nil {
		return nil
	}
	openPublishes.mu.Lock()
	defer openPublishes.mu.Unlock()
	if p.violation == nil {
		return nil
	}
	return &publishUncertain{subject: p.subject, violation: p.violation}
}

type openPublishKey struct{}

func withOpenPublish(ctx context.Context, p *openPublish) context.Context {
	return context.WithValue(ctx, openPublishKey{}, p)
}

func openPublishIn(ctx context.Context) *openPublish {
	p, _ := ctx.Value(openPublishKey{}).(*openPublish)
	return p
}

// flushRead tells the send open in ctx what its flush on conn showed. An answer to the flush with no
// new error on the connection since before the publish shows that the server took the publish, since
// the server answers one connection's commands in order and a refusal comes before the flush's answer:
// the send settles until its next publish. A new refusal of its subject is heard. Any other new error can hide a
// refusal, so the send goes on hearing. nats.go sets some errors as the same value each time, and one
// of those before the publish proves nothing when it is still there after.
func flushRead(ctx context.Context, conn *nats.Conn, subject string, before, after connState, flushErr error) {
	p := openPublishIn(ctx)
	if p == nil || p.conn != conn || flushErr != nil || !after.connected || after.reconnects != before.reconnects {
		return
	}
	if SameError(after.lastError, before.lastError) {
		if !reusedError(before.lastError) {
			p.settle()
		}
		return
	}
	if refused, ok := publishRefusalOf(after.lastError); ok && refused == subject {
		p.hear(subject, after.lastError)
	}
}

func reusedError(err error) bool {
	return errors.Is(err, nats.ErrSlowConsumer) || errors.Is(err, nats.ErrMaxSubscriptionsExceeded) || errors.Is(err, nats.ErrBadHeaderMsg)
}

// answeredBeside reports whether err, a send's outcome, is an answer that wins over a refusal the send
// heard: a reply, the server's API error, or the no-responders answer, which the server never gives to a
// publish it refused.
func answeredBeside(err error) bool {
	return err == nil || serverAnswered(err) || errors.Is(err, nats.ErrNoResponders)
}

// sentNothing reports whether err says the send made no publish, so no refusal can be its own.
func sentNothing(err error) bool {
	return RequestUnsent(err) || errors.Is(err, ErrWindowEndedBeforePublish) || errors.Is(err, ErrUnsent)
}

// outcomeBeside is err, the outcome of a send that p held open, with the refusal p heard over it where
// no answer won. An outcome that is already definite (ErrPublishDenied, from a connection of its own)
// or uncertain stands.
func outcomeBeside(p *openPublish, err error) error {
	uncertain := p.uncertain()
	if uncertain == nil || answeredBeside(err) || sentNothing(err) || errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrPublishUncertain) {
		return err
	}
	return uncertainOver(uncertain, err)
}

type publishDenied struct {
	subject   string
	violation error
}

func (e *publishDenied) Error() string {
	return fmt.Sprintf("bus: %v to %q: %v", ErrPublishDenied, e.subject, e.violation)
}

func (e *publishDenied) Unwrap() []error { return []error{ErrPublishDenied, e.violation} }

func deniedPublishError(subject string, violation error) error {
	return &publishDenied{subject: subject, violation: violation}
}

var (
	liveClientsMu sync.Mutex
	liveClients   = map[*Client]struct{}{}
)

func registerClient(c *Client) {
	liveClientsMu.Lock()
	defer liveClientsMu.Unlock()
	liveClients[c] = struct{}{}
}

func forgetClient(c *Client) {
	liveClientsMu.Lock()
	defer liveClientsMu.Unlock()
	delete(liveClients, c)
}

func clientOwning(conn *nats.Conn) *Client {
	if conn == nil {
		return nil
	}
	liveClientsMu.Lock()
	defer liveClientsMu.Unlock()
	for client := range liveClients {
		if owned := client.severable.Load(); owned != nil && owned.conn == conn {
			return client
		}
	}
	return nil
}

// dialedConns holds, for each connection that Dial opened, a Client of that dial's name, settings,
// servers and dialer alone: what a definite answer of a send on the connection needs to open a
// connection of its own (definiteCall). No client owns such a connection (clientOwning).
var dialedConns sync.Map

func markDialed(conn *nats.Conn, dial *Client) {
	key := weak.Make(conn)
	if _, kept := dialedConns.LoadOrStore(key, dial); !kept {
		runtime.AddCleanup(conn, func(key weak.Pointer[nats.Conn]) { dialedConns.Delete(key) }, key)
	}
}

// definiteOwner is the client whose settings give a send on conn its definite answer: owner, the
// client that owns conn, or, for a connection that Dial opened, that dial's (markDialed).
func definiteOwner(owner *Client, conn *nats.Conn) *Client {
	if owner != nil || conn == nil {
		return owner
	}
	if dial, ok := dialedConns.Load(weak.Make(conn)); ok {
		return dial.(*Client)
	}
	return nil
}

func loggerOwning(conn *nats.Conn) *slog.Logger {
	return clientOwning(conn).log()
}

func clockOwning(conn *nats.Conn) clock.Clock {
	return clientOwning(conn).ownClock()
}

func (c *Client) connectionOf() *nats.Conn {
	if c == nil {
		return nil
	}
	return c.Connection()
}

// refusedBy runs send, a call on owner's connection whose publishes the bus does not see, open to
// refusals of subjects. A refusal of one of them while the call is open ends the call at once with
// ErrPublishUncertain, since the refusal can be another send's; an answer that came first wins. A call
// that is safe to send twice gets its definite answer from answeredDefinitely.
func refusedBy[T any](owner *Client, subjects []string, send func() (T, error)) (T, error) {
	return refusedByMatch(owner, owner.connectionOf(), subjectIn(subjects), send, nil, subjects...)
}

// refusedByMatch is refusedBy for a call on conn whose subjects matches accepts. The call gives its
// publishes to nats.go as it starts. release takes a value the call answers after the refusal ended it.
func refusedByMatch[T any](owner *Client, conn *nats.Conn, matches func(string) bool, send func() (T, error), release func(T), cleared ...string) (T, error) {
	return refusedWhenArmed(owner, conn, matches, func(sent *openPublish) (T, error) {
		sent.arm()
		return send()
	}, release, cleared...)
}

// refusedWhenArmed is refusedByMatch for a call that arms sent as it gives its publish to nats.go, and
// settles it after a try that sent nothing (RequestOnConnection): a refusal outside its publish is not
// the call's and stops nothing. sent is nil where conn is.
func refusedWhenArmed[T any](owner *Client, conn *nats.Conn, matches func(string) bool, send func(sent *openPublish) (T, error), release func(T), cleared ...string) (T, error) {
	if conn == nil {
		value, err := send(nil)
		return value, owner.afterAnswer(cleared, err, true)
	}
	p := openPublishOn(conn, matches)
	defer p.close()
	type answer struct {
		value T
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		value, err := send(p)
		answered <- answer{value: value, err: err}
	}()
	select {
	case got := <-answered:
		return got.value, owner.afterAnswer(cleared, outcomeBeside(p, got.err), true)
	case <-p.heardRefusal():
		select {
		case got := <-answered:
			return got.value, owner.afterAnswer(cleared, outcomeBeside(p, got.err), true)
		default:
		}
		if release != nil {
			go func() {
				if got := <-answered; got.err == nil {
					release(got.value)
				}
			}()
		}
		var none T
		return none, p.uncertain()
	}
}

// refusedAfter runs send on conn, open to refusals of subjects, and reads what it heard once send
// returns: a call that went unanswered after a refusal of one of its subjects came in is uncertain.
func refusedAfter[T any](owner *Client, conn *nats.Conn, subjects func() []string, send func() (T, error)) (T, error) {
	named, matches := builtOnce(subjects)
	if conn == nil {
		value, err := send()
		return value, owner.afterAnswerOf(named, err)
	}
	p := openArmedOn(conn, matches)
	defer p.close()
	value, err := send()
	return value, owner.afterAnswerOf(named, outcomeBeside(p, err))
}

// refusedReadAfter is refusedAfter for a read that has a definite answer of its own (readDefinitely):
// it returns the uncertain outcome as soon as the read hears a refusal of its subjects, so that the
// read's second send runs within the caller's budget and not after the first send's own wait. The
// first send goes on to its own end, and nobody reads its answer then.
func refusedReadAfter[T any](owner *Client, conn *nats.Conn, subjects func() []string, send func() (T, error)) (T, error) {
	named, matches := builtOnce(subjects)
	if conn == nil {
		value, err := send()
		return value, owner.afterAnswerOf(named, err)
	}
	p := openArmedOn(conn, matches)
	defer p.close()
	type answer struct {
		value T
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		value, err := send()
		answered <- answer{value: value, err: err}
	}()
	select {
	case got := <-answered:
		return got.value, owner.afterAnswerOf(named, outcomeBeside(p, got.err))
	case <-p.heardRefusal():
		select {
		case got := <-answered:
			return got.value, owner.afterAnswerOf(named, outcomeBeside(p, got.err))
		default:
		}
		var none T
		return none, p.uncertain()
	}
}

// refusedByContext runs send on conn, open to refusals of subjects, with a context that a refusal of
// one of them ends. The context carries the open send: send arms it as it gives its publish to nats.go
// (armOpenPublish; publishConfirmedWith does so), so a refusal before that stops nothing, and a flush
// within send tells it what it showed (flushRead). A send whose answer a refusal ended, or that went
// unanswered after one, is uncertain; an answer that came first wins.
func refusedByContext[T any](owner *Client, ctx context.Context, conn *nats.Conn, subjects func() []string, send func(ctx context.Context) (T, error)) (T, error) {
	named, matches := builtOnce(subjects)
	if conn == nil {
		value, err := send(ctx)
		return value, owner.afterAnswerOf(named, err)
	}
	p := openPublishOn(conn, matches)
	defer p.close()
	sendCtx, cancel := context.WithCancelCause(withOpenPublish(ctx, p))
	defer cancel(nil)
	go func() {
		select {
		case <-p.heardRefusal():
			cancel(p.uncertain())
		case <-sendCtx.Done():
		}
	}()
	value, err := send(sendCtx)
	return value, owner.afterAnswerOf(named, outcomeBeside(p, err))
}

// uncertainThatEnded is the refusal that ended ctx, a context of refusedByContext, or nil.
func uncertainThatEnded(ctx context.Context) error {
	if cause := context.Cause(ctx); errors.Is(cause, ErrPublishUncertain) {
		return cause
	}
	return nil
}

// afterAnswer forgets the bucket refusals of subjects once one of them is answered. Where always is
// false it reads them only while a bucket refusal is logged.
func (c *Client) afterAnswer(subjects []string, err error, always bool) error {
	if c == nil || len(subjects) == 0 || !always && !c.hasBucketRefusalLog.Load() {
		return err
	}
	if err == nil || serverAnswered(err) || errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrBucketNotFound) {
		c.clearBucketRefusals(subjects)
	}
	return err
}

// errNoDefiniteAnswer wraps the failure of a definite answer's own connection or the end of its
// context, where the repeat answered nothing.
var errNoDefiniteAnswer = errors.New("bus: the connection for a definite answer answered nothing")

// answeredDefinitely gives a send whose outcome is uncertain its definite answer: repeat sends it again
// on a connection of its own (definiteCall). Only a send that is safe to send twice has a repeat. The
// repeat's answer is the answer at the time of the repeat; a definite refusal starts the backoff that
// limits repeated reads of a refused bucket. Where the repeat answers nothing, the uncertain outcome
// stands.
func answeredDefinitely[T any](ctx context.Context, owner *Client, value T, err error, repeat func(context.Context, *nats.Conn) (T, error)) (T, error) {
	if repeat == nil || owner == nil || !errors.Is(err, ErrPublishUncertain) {
		return value, err
	}
	answer, definite := definiteCall(ctx, owner, repeat)
	if errors.Is(definite, errNoDefiniteAnswer) {
		return value, err
	}
	if errors.Is(definite, ErrPublishDenied) {
		owner.backOffBucketRefusal(definite)
	}
	return answer, definite
}

// definiteCall runs call on a connection of its own, which carries call's publishes alone (one, or the
// pages of one list read, all to one subject), so a refusal of a publish on it is call's. A refusal is returned only after the answer to a PING behind the
// publish (refusalOn), also where the error callback reported it first: the server answers one
// connection's commands in order, writes a refusal's log line before it reads the connection's next
// command, and nats.go keeps the refusal as the connection's last error before the flush returns. The
// connection closes when call ends. A ctx with no deadline waits the client's request wait
// (Client.confirmedWait); no wait runs past ctx.
func definiteCall[T any](ctx context.Context, owner *Client, call func(context.Context, *nats.Conn) (T, error)) (T, error) {
	var none T
	if err := ctx.Err(); err != nil {
		return none, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
	}
	if owner == nil {
		return none, fmt.Errorf("%w: %w", errNoDefiniteAnswer, errNoDefiniteDial)
	}
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, owner.confirmedWait())
		defer cancel()
	}
	owner.beforeDefiniteDialForTest()
	return definiteOn(ctx, owner.definiteConn, call)
}

// DefiniteDial opens a connection for a definite answer (definiteOn) with settings applied last.
type DefiniteDial func(ctx context.Context, settings nats.Option) (*nats.Conn, error)

func definiteOn[T any](ctx context.Context, dial DefiniteDial, call func(context.Context, *nats.Conn) (T, error)) (T, error) {
	var none T
	refused := make(chan error, 1)
	refusals := newAskRefusals()
	nc, err := dialWithin(ctx, dial, definiteSettings(refused, refusals))
	if err != nil {
		return none, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
	}
	definiteReplies.Store(nc, refusals)
	defer definiteReplies.Delete(nc)
	value, err := definiteVerdict(ctx, nc, refused, refusals, call)
	go nc.Close()
	return value, err
}

func dialWithin(ctx context.Context, dial DefiniteDial, settings nats.Option) (*nats.Conn, error) {
	type dialed struct {
		nc  *nats.Conn
		err error
	}
	done := make(chan dialed, 1)
	go func() {
		nc, err := dial(ctx, settings)
		done <- dialed{nc: nc, err: err}
	}()
	select {
	case got := <-done:
		return got.nc, got.err
	case <-ctx.Done():
		go func() {
			if got := <-done; got.nc != nil {
				got.nc.Close()
			}
		}()
		return nil, context.Cause(ctx)
	}
}

func definiteVerdict[T any](ctx context.Context, nc *nats.Conn, refused <-chan error, refusals *askRefusals, call func(context.Context, *nats.Conn) (T, error)) (T, error) {
	var none T
	type answer struct {
		value T
		err   error
	}
	type flush struct {
		denial    error
		connected bool
	}
	answered := make(chan answer, 1)
	go func() {
		value, err := call(ctx, nc)
		answered <- answer{value: value, err: err}
	}()
	flushed := make(chan flush, 1)
	startFlush := sync.OnceFunc(func() {
		go func() {
			if denial := refusalOn(ctx, nc, refusals); denial != nil {
				flushed <- flush{denial: denial}
				return
			}
			flushed <- flush{connected: nc.IsConnected()}
		}()
	})
	var got *answer
	var after *flush
	publishRefused := false
	noAnswer := func(err error) (T, error) {
		if refusal := refusals.ofAsked(); refusal != nil {
			return none, refusal
		}
		return none, err
	}
	for {
		select {
		case a := <-answered:
			if givesVerdict(a.err) {
				return a.value, a.err
			}
			got = &a
			startFlush()
		case <-refused:
			publishRefused = true
			startFlush()
		case f := <-flushed:
			if f.denial != nil {
				return none, f.denial
			}
			after = &f
		case <-ctx.Done():
			select {
			case a := <-answered:
				if givesVerdict(a.err) {
					return a.value, a.err
				}
			default:
			}
			select {
			case f := <-flushed:
				if f.denial != nil {
					return none, f.denial
				}
			default:
			}
			return noAnswer(fmt.Errorf("%w: %w", errNoDefiniteAnswer, context.Cause(ctx)))
		}
		switch {
		case got == nil || after == nil:
		case publishRefused:
			return noAnswer(fmt.Errorf("%w: the server refused the publish, and neither the call nor a flush after it gave a verdict within the caller's budget", errNoDefiniteAnswer))
		case ctx.Err() != nil || endedUnanswered(got.err) || !after.connected:
			return noAnswer(fmt.Errorf("%w: %w", errNoDefiniteAnswer, got.err))
		default:
			return got.value, got.err
		}
	}
}

func givesVerdict(err error) bool {
	return answeredBeside(err) || errors.Is(err, ErrPublishDenied) || errors.Is(err, nats.ErrPermissionViolation)
}

// endedUnanswered reports whether err, the outcome of a definite call, says that the call's connection
// ended or its wait ran out before any answer: the call gave no verdict, so the first send's uncertain
// outcome stands.
func endedUnanswered(err error) bool {
	return sendUnanswered(err) || errors.Is(err, nats.ErrNoServers) || errors.Is(err, nats.ErrConnectionDraining) ||
		errors.Is(err, nats.ErrStaleConnection) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// refusalOn is the refusal of a publish on nc, a connection of definiteCall, that a flush within ctx
// shows. The server answers the flush's PING after it wrote the refusal's log line, and nats.go keeps
// the refusal as nc's last error before the flush returns.
func refusalOn(ctx context.Context, nc *nats.Conn, refusals *askRefusals) error {
	behind := refusals.behindFlush()
	if nc.FlushWithContext(ctx) != nil {
		return nil
	}
	refusals.flushedBehind(behind...)
	afterDefiniteFlush(nc)
	last := nc.LastError()
	if subject, ok := publishRefusalOf(last); ok {
		return deniedPublishError(subject, last)
	}
	return refusals.confirmedOnceHeard(ctx, nc, behind)
}

var errNoDefiniteDial = errors.New("bus: the client knows no server to open a connection for a definite answer")

func definiteSettings(refused chan<- error, refusals *askRefusals) nats.Option {
	ended := sync.OnceFunc(func() { close(refusals.ended) })
	return func(o *nats.Options) error {
		o.AllowReconnect = false
		o.RetryOnFailedConnect = false
		o.DisconnectedCB, o.ConnectedCB, o.ReconnectedCB, o.DiscoveredServersCB, o.LameDuckModeHandler = nil, nil, nil, nil, nil
		o.DisconnectedErrCB, o.ReconnectErrCB = nil, nil
		o.ClosedCB = func(*nats.Conn) { ended() }
		o.NoCallbacksAfterClientClose = false
		o.AsyncErrorCB = func(nc *nats.Conn, sub *nats.Subscription, err error) {
			if sub != nil {
				return
			}
			beforeDefiniteRefusalHeard(nc, err)
			if subject, ok := publishRefusalOf(err); ok {
				refusals.refusePublish(subject, err)
				select {
				case refused <- err:
				default:
				}
				return
			}
			refusals.refuse(err)
		}
		o.PermissionErrOnSubscribe = true
		return nil
	}
}

var definiteReplies sync.Map

var errNotDefinite = errors.New("bus: the connection is not one that DefiniteOn opened")

const askReplyBuffer = 16

type askRefusals struct {
	mu        sync.Mutex
	refused   map[string]error
	asked     map[string]struct{}
	published map[string]error
	sent      map[string]int
	written   map[string]struct{}
	flushed   map[string]struct{}
	changed   chan struct{}
	ended     chan struct{}
}

func newAskRefusals() *askRefusals {
	return &askRefusals{
		refused: map[string]error{}, asked: map[string]struct{}{}, published: map[string]error{}, sent: map[string]int{}, written: map[string]struct{}{},
		flushed: map[string]struct{}{},
		changed: make(chan struct{}), ended: make(chan struct{}),
	}
}

func askRefusalsOf(nc *nats.Conn) *askRefusals {
	if refusals, ok := definiteReplies.Load(nc); ok {
		return refusals.(*askRefusals)
	}
	return nil
}

func (r *askRefusals) changedLocked() {
	close(r.changed)
	r.changed = make(chan struct{})
}

func (r *askRefusals) changes() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.changed
}

func (r *askRefusals) refuse(err error) {
	refusal, ok := readSubscriptionRefusal(err)
	if !ok || refusal.queue != "" || refusal.taken {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, seen := r.refused[refusal.subject]; !seen {
		r.refused[refusal.subject] = err
		r.changedLocked()
	}
}

func (r *askRefusals) refusePublish(subject string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, seen := r.published[subject]; !seen {
		r.published[subject] = err
		r.changedLocked()
	}
}

func (r *askRefusals) ask(reply string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked[reply] = struct{}{}
}

func (r *askRefusals) sentTo(subject string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent[subject]++
}

func (r *askRefusals) wrote(subject string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.written[subject] = struct{}{}
}

func (r *askRefusals) behindFlush() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	subjects := make([]string, 0, len(r.written)+len(r.published))
	for subject := range r.written {
		subjects = append(subjects, subject)
	}
	for subject := range r.published {
		subjects = append(subjects, subject)
	}
	return subjects
}

func (r *askRefusals) flushedBehind(subjects ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, subject := range subjects {
		r.flushed[subject] = struct{}{}
	}
	r.changedLocked()
}

func (r *askRefusals) confirmedLocked(subject string) error {
	if _, flushed := r.flushed[subject]; !flushed || r.sent[subject] != 1 {
		return nil
	}
	if violation, ok := r.published[subject]; ok {
		return deniedPublishError(subject, violation)
	}
	return nil
}

func (r *askRefusals) confirmed(subject string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.confirmedLocked(subject)
}

func (r *askRefusals) replyRefusal(reply string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.refused[reply]
}

func (r *askRefusals) ofAsked() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for subject := range r.flushed {
		if denial := r.confirmedLocked(subject); denial != nil {
			return denial
		}
	}
	for reply := range r.asked {
		if refusal, ok := r.refused[reply]; ok {
			return refusal
		}
	}
	return nil
}

func (r *askRefusals) heardAll(ctx context.Context, nc *nats.Conn) {
	if nc.IsConnected() {
		return
	}
	select {
	case <-r.ended:
	case <-ctx.Done():
	}
}

func (r *askRefusals) confirmedOnceHeard(ctx context.Context, nc *nats.Conn, subjects []string) error {
	r.heardAll(ctx, nc)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, subject := range subjects {
		if denial := r.confirmedLocked(subject); denial != nil {
			return denial
		}
	}
	return nil
}

func (r *askRefusals) orRefusal(ctx context.Context, nc *nats.Conn, reply, subject string, err error) error {
	if !endedUnanswered(err) {
		return err
	}
	return r.answerOnceHeard(ctx, nc, reply, subject, err)
}

func (r *askRefusals) answerOnceHeard(ctx context.Context, nc *nats.Conn, reply, subject string, err error) error {
	r.heardAll(ctx, nc)
	r.mu.Lock()
	defer r.mu.Unlock()
	if denial := r.confirmedLocked(subject); denial != nil {
		return denial
	}
	if refusal, ok := r.refused[reply]; ok {
		return refusal
	}
	return err
}

func (c *Client) definiteConn(ctx context.Context, settings nats.Option) (*nats.Conn, error) {
	if c == nil || len(c.urls) == 0 {
		return nil, errNoDefiniteDial
	}
	return connectTrying(ctx, 1, 0, c.ownDialClock(), newCallbackLines(c.log(), c.name), c.name, c.urls, allOf(c.connectionSettings, settings), c.dialer, connectCallbacks{}, c.reconnectErrClock)
}

// definiteRequest sends msg on a connection of its own as that connection's only publish, with a PING
// after it, and returns the first reply (askDefinitely). prefix names the reply subject's prefix where
// the request is answered under one of its own; nil takes the connection's inbox.
func (c *Client) definiteRequest(ctx context.Context, msg *nats.Msg, prefix replyPrefix) (*nats.Msg, error) {
	return definiteCall(ctx, c, func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
		return askDefinitely(ctx, nc, msg, prefix)
	})
}

// askDefinitely is askAdmitted with no admission.
func askDefinitely(ctx context.Context, nc *nats.Conn, msg *nats.Msg, prefix replyPrefix) (*nats.Msg, error) {
	return askAdmitted(ctx, nc, msg, prefix, nil)
}

// askAdmitted subscribes a reply subject on nc, publishes msg to it and flushes. The server answers a
// connection's commands in order, and nc carries this publish alone, so a refusal of a publish before
// the flush's answer is msg's own, and nats.go has kept it as nc's last error when the flush returns.
// Otherwise it waits for the first reply; the no-responders answer is nats.ErrNoResponders. It
// publishes nothing once ctx has ended, or where admit, the admission of a window's write
// (window.admit), refuses the write as the publish is about to go out; either ends it with no answer
// (errNoDefiniteAnswer).
func askAdmitted(ctx context.Context, nc *nats.Conn, msg *nats.Msg, prefix replyPrefix, admit func() (written func(), err error)) (*nats.Msg, error) {
	reply := nc.NewInbox()
	if prefix != nil {
		reply = prefix(nc) + rand.Text()
	}
	refusals := askRefusalsOf(nc)
	if refusals == nil {
		return nil, fmt.Errorf("%w: %w", errNoDefiniteAnswer, errNotDefinite)
	}
	refusals.ask(reply)
	replies := make(chan *nats.Msg, askReplyBuffer)
	sub, err := nc.ChanSubscribe(reply, replies)
	if err != nil {
		return nil, err
	}
	defer func() { go func() { _ = sub.Unsubscribe() }() }()
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
	}
	written := func() {}
	if admit != nil {
		if written, err = admit(); err != nil {
			return nil, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
		}
	}
	refusals.sentTo(msg.Subject)
	err = nc.PublishMsg(&nats.Msg{Subject: msg.Subject, Reply: reply, Header: msg.Header, Data: msg.Data})
	written()
	if err != nil {
		return nil, refusals.orRefusal(ctx, nc, reply, msg.Subject, err)
	}
	afterDefiniteAskPublish(nc)
	refusals.wrote(msg.Subject)
	beforeDefiniteAskFlush(nc)
	flushed := make(chan error, 1)
	go func(flushed chan<- error) {
		err := nc.FlushWithContext(ctx)
		if err == nil {
			afterDefiniteAskFlushAnswered(nc)
			refusals.flushedBehind(msg.Subject)
		}
		flushed <- err
	}(flushed)
	var checked chan error
	lastRead := false
	takeFlush := func(err error) (*nats.Msg, bool, error) {
		flushed = nil
		if err != nil {
			if answer, ok := replyIn(replies, reply); ok {
				got, gotErr := replyAnswer(answer)
				return got, true, gotErr
			}
			return nil, true, refusals.orRefusal(ctx, nc, reply, msg.Subject, err)
		}
		afterDefiniteAskFlush(nc)
		checked = make(chan error, 1)
		go func(checked chan<- error) { checked <- nc.LastError() }(checked)
		return nil, false, nil
	}
	var replyRefused error
	for {
		changed := refusals.changes()
		if denial := refusals.confirmed(msg.Subject); denial != nil {
			return nil, denial
		}
		if replyRefused == nil {
			replyRefused = refusals.replyRefusal(reply)
		}
		if replyRefused != nil && lastRead {
			return nil, refusals.answerOnceHeard(ctx, nc, reply, msg.Subject, replyRefused)
		}
		repliesOnceFlushed := replies
		if flushed != nil {
			repliesOnceFlushed = nil
		}
		select {
		case answer := <-repliesOnceFlushed:
			if answer.Subject == reply {
				return replyAnswer(answer)
			}
		case flushErr := <-flushed:
			if answer, done, err := takeFlush(flushErr); done {
				return answer, err
			}
		case last := <-checked:
			checked, lastRead = nil, true
			if subject, ok := publishRefusalOf(last); ok {
				return nil, deniedPublishError(subject, last)
			}
		case <-changed:
		case <-refusals.ended:
			if flushed != nil {
				select {
				case flushErr := <-flushed:
					if answer, done, err := takeFlush(flushErr); done {
						return answer, err
					}
					continue
				case <-ctx.Done():
				}
			}
			if answer, ok := replyIn(replies, reply); ok {
				return replyAnswer(answer)
			}
			return nil, refusals.orRefusal(ctx, nc, reply, msg.Subject, nats.ErrConnectionClosed)
		case <-ctx.Done():
			if answer, ok := replyIn(replies, reply); ok {
				return replyAnswer(answer)
			}
			return nil, refusals.orRefusal(ctx, nc, reply, msg.Subject, ctx.Err())
		}
	}
}

func replyIn(replies <-chan *nats.Msg, reply string) (*nats.Msg, bool) {
	for {
		select {
		case answer := <-replies:
			if answer.Subject == reply {
				return answer, true
			}
		default:
			return nil, false
		}
	}
}

func replyAnswer(answer *nats.Msg) (*nats.Msg, error) {
	if len(answer.Data) == 0 && answer.Header.Get("Status") == "503" {
		return nil, nats.ErrNoResponders
	}
	return answer, nil
}

// publishDefinitely sends msg, a publish that a stream stores, on nc as nc's only publish and returns
// the stream's acknowledgement (askDefinitely).
func publishDefinitely(ctx context.Context, nc *nats.Conn, msg *nats.Msg) (*nats.PubAck, error) {
	reply, err := askDefinitely(ctx, nc, msg, nil)
	if err != nil {
		return nil, err
	}
	var answer replyAck
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		return nil, fmt.Errorf("%w: %w", nats.ErrInvalidJSAck, err)
	}
	if answer.Error != nil {
		return nil, answer.Error
	}
	if answer.Stream == "" {
		return nil, nats.ErrInvalidJSAck
	}
	return &answer.PubAck, nil
}

// consumerCreateOnly reports whether data, the body of a consumer create request, asks only to create
// the consumer ("action": "create"). An update ("update") and a request with no action, which the
// server reads as create or update, could apply a second copy over a newer configuration.
func consumerCreateOnly(data []byte) bool {
	var body struct {
		Action string `json:"action"`
	}
	return json.Unmarshal(data, &body) == nil && body.Action == "create"
}

// sendsSafelyTwice reports whether msg has the outcome of one send when it goes out twice, so a
// definite answer may send it again (answeredDefinitely): a JetStream read (account, stream and
// consumer info, names and lists, message and direct gets), the create of a named consumer under the
// action "create", whose second copy carries the same name and configuration and updates nothing, and
// a publish outside $ that a stream stores
// under a message id with no expected last sequence, subject sequence or message id and outside a
// batch, whose second copy the stream drops by that id. The rest are not: a publish with no message id,
// a key-value write, a delete, a purge, a stream create or update and a consumer update or a create
// with no action, which can overwrite a newer configuration, and the create of a consumer with no
// name, which can make a second consumer.
func sendsSafelyTwice(msg *nats.Msg) bool {
	if rest, ok := strings.CutPrefix(msg.Subject, "$JS.API."); ok {
		if rest == "INFO" || rest == "STREAM.NAMES" || rest == "STREAM.LIST" {
			return true
		}
		for _, prefix := range []string{"STREAM.INFO.", "CONSUMER.INFO.", "CONSUMER.NAMES.", "CONSUMER.LIST.", "STREAM.MSG.GET.", "DIRECT.GET."} {
			if strings.HasPrefix(rest, prefix) {
				return true
			}
		}
		if strings.HasPrefix(rest, "CONSUMER.DURABLE.CREATE.") {
			return consumerCreateOnly(msg.Data)
		}
		named, ok := strings.CutPrefix(rest, "CONSUMER.CREATE.")
		return ok && strings.Contains(named, ".") && consumerCreateOnly(msg.Data)
	}
	if strings.HasPrefix(msg.Subject, "$") || msg.Header.Get(nats.MsgIdHdr) == "" {
		return false
	}
	for name := range msg.Header {
		if strings.HasPrefix(name, "Nats-Expected-Last") || strings.HasPrefix(name, "Nats-Batch-") {
			return false
		}
	}
	return true
}
