package bus

import (
	"cmp"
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
	"sync/atomic"
	"time"
	"weak"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/natsconn"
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

func publishRefusalOf(err error) (string, bool) {
	if err == nil || !errors.Is(err, nats.ErrPermissionViolation) {
		return "", false
	}
	return RefusedPublishSubject(err)
}

// RefusedSubscriptionSubject returns the subject of the subscription that the NATS server refuses with err.
func RefusedSubscriptionSubject(err error) (string, bool) {
	refusal, refused := readSubscriptionRefusal(err)
	return refusal.subject, refused
}

type notificationInboxKey struct {
	conn  *nats.Conn
	inbox string
}

func (c *Client) watchNotificationInbox(ctx context.Context, conn *nats.Conn, inbox string) (context.Context, func()) {
	watched, cancel := context.WithCancelCause(ctx)
	key := notificationInboxKey{conn: conn, inbox: inbox}
	c.mu.Lock()
	if c.notificationInboxes == nil {
		c.notificationInboxes = make(map[notificationInboxKey]context.CancelCauseFunc)
	}
	c.notificationInboxes[key] = cancel
	c.mu.Unlock()
	return watched, func() {
		c.mu.Lock()
		delete(c.notificationInboxes, key)
		c.mu.Unlock()
		cancel(nil)
	}
}

// ErrPublishUncertain is the outcome of a send on a connection that other sends share when NATS
// refused a publish to the send's subject while the send was open, and neither a reply nor the
// stream's acknowledgement came in. The server's refusal names the subject alone, and nats.go keeps
// it as the connection's last error and hands it to the error callback later, so the refusal can be
// an earlier send's of the same subject. It matches ErrPublishUnconfirmed, since the send may have
// been taken, and never ErrPublishDenied: it starts no grant backoff. A send that is safe to send
// twice gets a definite answer instead, from a connection of its own that carries it alone
// (definiteCall). For a write under a message ID that answer is the stream's acknowledgement, a
// duplicate's included, or the repeat's refusal (ErrPublishDenied): any other stream error, a sealed
// stream's among them, answers for the repeat alone, and the send keeps this outcome beside it. A
// JetStream API write that is not safe to send twice, a stream create, update or purge or a consumer
// create, update or delete, gets one from a probe: a request on the write's subject with a body the
// server refuses before it acts, as the one publish of a connection of its own. The body is empty
// for a create or an update, which must name the stream, and is a purge request that names both a
// sequence and a count to keep for a purge, which the server refuses as a bad request, and for a
// delete, which takes an empty request alone. So the probe changes nothing whatever the grant. A
// refusal of the probe is the write's refusal, ErrPublishDenied, on the assumption that the grant did
// not change between the two sends; an answer to it, or no verdict, keeps this outcome. The rest keep
// this outcome: a publish that a stream stores, a key-value write, a core publish, and a consumer
// create whose subject nats.go names alone, such as a key-value watch's.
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

func uncertainOver(uncertain, ended error) error {
	if ended == nil || errors.Is(ended, ErrPublishUncertain) {
		return uncertain
	}
	return &uncertainBeside{uncertain: uncertain, ended: ended}
}

type uncertainBeside struct {
	uncertain error
	ended     error
}

func (e *uncertainBeside) Error() string { return e.uncertain.Error() + ": " + e.ended.Error() }

func (e *uncertainBeside) Unwrap() []error { return []error{e.uncertain, e.ended} }

func endedBesideUncertain(err error) error {
	if beside, ok := errors.AsType[*uncertainBeside](err); ok {
		return beside.ended
	}
	return nil
}

var openPublishes struct {
	mu sync.Mutex
	on map[*nats.Conn]map[*openPublish]struct{}
}

type openPublish struct {
	conn    *nats.Conn
	matches func(subject string) bool
	heard   chan struct{}
	reading *definiteInbox

	armed     bool
	closed    bool
	subject   string
	violation error
}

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

func builtOnce(subjects func() []string) (named func() []string, matches func(string) bool) {
	named = sync.OnceValue(subjects)
	return named, func(subject string) bool { return slices.Contains(named(), subject) }
}

func (c *Client) afterAnswerOf(subjects func() []string, err error) error {
	if c == nil || !c.hasBucketRefusalLog.Load() {
		return err
	}
	return c.afterAnswer(subjects(), err, false)
}

func (p *openPublish) arm() {
	if p == nil {
		return
	}
	openPublishes.mu.Lock()
	defer openPublishes.mu.Unlock()
	p.armed = true
}

func (p *openPublish) settle() {
	if p == nil {
		return
	}
	openPublishes.mu.Lock()
	defer openPublishes.mu.Unlock()
	p.armed = false
}

func armOpenPublish(ctx context.Context) {
	openPublishIn(ctx).arm()
}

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

func answeredBeside(err error) bool {
	return err == nil || serverAnswered(err) || errors.Is(err, nats.ErrNoResponders)
}

func noResponder(err error) bool {
	var translated nats.JetStreamError
	return errors.Is(err, nats.ErrNoResponders) || errors.As(err, &translated) && translated == nats.ErrJetStreamNotEnabled
}

func sentNothing(err error) bool {
	return RequestUnsent(err) || errors.Is(err, ErrWindowEndedBeforePublish) || errors.Is(err, ErrUnsent)
}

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

var dialedConns sync.Map

func markDialed(conn *nats.Conn, dial *Client) {
	key := weak.Make(conn)
	if _, kept := dialedConns.LoadOrStore(key, dial); !kept {
		runtime.AddCleanup(conn, func(key weak.Pointer[nats.Conn]) { dialedConns.Delete(key) }, key)
	}
}

func definiteOwner(owner *Client, conn *nats.Conn) *Client {
	if owner != nil || conn == nil {
		return owner
	}
	if dial, ok := dialedConns.Load(weak.Make(conn)); ok {
		return dial.(*Client)
	}
	return ownSettingsOf(conn)
}

func ownSettingsOf(conn *nats.Conn) *Client {
	if _, ours := conn.Opts.CustomDialer.(*severableDialer); ours {
		return nil
	}
	return &Client{dialsAs: func(ctx context.Context, own nats.Option) (*nats.Conn, error) {
		return connectAs(ctx, settingsOf(&conn.Opts), own)
	}}
}

func settingsOf(from *nats.Options) nats.Options {
	settings := nats.GetDefaultOptions()
	settings.Url, settings.Servers, settings.NoRandomize, settings.IgnoreDiscoveredServers = from.Url, from.Servers, from.NoRandomize, from.IgnoreDiscoveredServers
	settings.InProcessServer, settings.Name, settings.InboxPrefix = from.InProcessServer, from.Name, from.InboxPrefix
	settings.Secure, settings.TLSConfig, settings.TLSHandshakeFirst = from.Secure, from.TLSConfig, from.TLSHandshakeFirst
	settings.TLSCertCB, settings.RootCAsCB = from.TLSCertCB, from.RootCAsCB
	settings.Timeout, settings.Dialer, settings.CustomDialer, settings.SkipHostLookup = from.Timeout, from.Dialer, from.CustomDialer, from.SkipHostLookup
	settings.ProxyPath, settings.Compression, settings.SkipSubjectValidation = from.ProxyPath, from.Compression, from.SkipSubjectValidation
	settings.WebSocketConnectionHeaders, settings.WebSocketConnectionHeadersHandler = from.WebSocketConnectionHeaders, from.WebSocketConnectionHeadersHandler
	settings.User, settings.Password, settings.UserInfo, settings.Token, settings.TokenHandler = from.User, from.Password, from.UserInfo, from.Token, from.TokenHandler
	settings.UserJWT, settings.Nkey, settings.SignatureCB, settings.ProxySignatureCB = from.UserJWT, from.Nkey, from.SignatureCB, from.ProxySignatureCB
	settings.IgnoreAuthErrorAbort = from.IgnoreAuthErrorAbort
	return settings
}

func connectAs(ctx context.Context, settings nats.Options, own nats.Option) (*nats.Conn, error) {
	type connected struct {
		conn *nats.Conn
		err  error
	}
	result := make(chan connected, 1)
	go func() {
		conn, err := natsconn.Connect("", func(o *nats.Options) error {
			*o = settings
			if err := own(o); err != nil {
				return err
			}
			o.AsyncErrorCB = hearingPublishRefusals(o.AsyncErrorCB)
			return nil
		})
		result <- connected{conn: conn, err: err}
	}()
	select {
	case got := <-result:
		return got.conn, got.err
	case <-ctx.Done():
		go func() {
			if got := <-result; got.conn != nil {
				got.conn.Close()
			}
		}()
		return nil, ctx.Err()
	}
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

func refusedBy[T any](owner *Client, subjects []string, send func() (T, error)) (T, error) {
	return refusedByMatch(owner, owner.connectionOf(), subjectIn(subjects), send, nil, subjects...)
}

func refusedByMatch[T any](owner *Client, conn *nats.Conn, matches func(string) bool, send func() (T, error), release func(T), cleared ...string) (T, error) {
	return refusedWhenArmed(owner, conn, matches, func(sent *openPublish) (T, error) {
		sent.arm()
		return send()
	}, release, cleared...)
}

func refusedWhenArmed[T any](owner *Client, conn *nats.Conn, matches func(string) bool, send func(sent *openPublish) (T, error), release func(T), cleared ...string) (T, error) {
	if conn == nil {
		value, err := send(nil)
		return value, owner.afterAnswer(cleared, err, true)
	}
	p := openPublishOn(conn, matches)
	p.reading = &definiteInbox{began: make(chan struct{})}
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
		if got, ok := afterItsRead(answered, p.reading); ok {
			return got.value, owner.afterAnswer(cleared, outcomeBeside(p, got.err), true)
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

func uncertainThatEnded(ctx context.Context) error {
	if cause := context.Cause(ctx); errors.Is(cause, ErrPublishUncertain) {
		return cause
	}
	return nil
}

func (c *Client) afterAnswer(subjects []string, err error, always bool) error {
	if c == nil || len(subjects) == 0 || !always && !c.hasBucketRefusalLog.Load() {
		return err
	}
	if err == nil || serverAnswered(err) || errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrBucketNotFound) {
		c.clearBucketRefusals(subjects)
	}
	return err
}

var errNoDefiniteAnswer = errors.New("bus: the connection for a definite answer answered nothing")

func answeredDefinitely[T any](ctx context.Context, owner *Client, value T, err error, repeat func(context.Context, *nats.Conn) (T, error)) (T, error) {
	if answer, definite, verdict := definiteRepeat(ctx, owner, err, repeat); definite {
		return answer, verdict
	}
	return value, err
}

func definiteRepeat[T any](ctx context.Context, owner *Client, err error, repeat func(context.Context, *nats.Conn) (T, error)) (T, bool, error) {
	var none T
	if repeat == nil || owner == nil || !errors.Is(err, ErrPublishUncertain) {
		return none, false, nil
	}
	answer, verdict := definiteCall(ctx, owner, repeat)
	if errors.Is(verdict, errNoDefiniteAnswer) || onlyRepliesRefused(verdict) {
		return none, false, nil
	}
	var rejected *repeatRejected
	if noResponder(verdict) || errors.As(verdict, &rejected) {
		return none, true, uncertainOver(err, verdict)
	}
	if errors.Is(verdict, ErrPublishDenied) {
		owner.backOffBucketRefusal(verdict)
	}
	return answer, true, verdict
}

func onlyRepliesRefused(err error) bool {
	return errors.Is(err, nats.ErrPermissionViolation) && !errors.Is(err, ErrPublishDenied)
}

func askBeside[T any](parent context.Context, ask func(context.Context) T) (<-chan T, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	answer := make(chan T, 1)
	go func() { answer <- ask(ctx) }()
	return answer, cancel
}

func probedRefusal(ctx context.Context, owner *Client, write *nats.Msg, err error) error {
	body, inert := inertProbeBody(write.Subject)
	if !inert || owner == nil || !errors.Is(err, ErrPublishUncertain) {
		return nil
	}
	_, probed := owner.definiteRequest(ctx, &nats.Msg{Subject: write.Subject, Data: body}, nil)
	if !errors.Is(probed, ErrPublishDenied) {
		return nil
	}
	owner.backOffBucketRefusal(probed)
	return probed
}

var refusedRequestBody = []byte(`{"seq":1,"keep":1}`)

func inertProbeBody(subject string) ([]byte, bool) {
	rest, ok := strings.CutPrefix(subject, "$JS.API.")
	if !ok {
		return nil, false
	}
	tokens := strings.Split(rest, ".")
	if slices.Contains(tokens, "") || len(tokens) < 3 {
		return nil, false
	}
	switch kind := tokens[0] + "." + tokens[1]; {
	case (kind == "STREAM.CREATE" || kind == "STREAM.UPDATE") && len(tokens) == 3, kind == "CONSUMER.CREATE":
		return nil, true
	case kind == "CONSUMER.DURABLE" && tokens[2] == "CREATE" && len(tokens) == 5:
		return nil, true
	case kind == "STREAM.PURGE" && len(tokens) == 3, kind == "CONSUMER.DELETE" && len(tokens) == 4:
		return refusedRequestBody, true
	}
	return nil, false
}

type definiteWaitKey struct{}

func withDefiniteWait(ctx context.Context, wait time.Duration) context.Context {
	return context.WithValue(ctx, definiteWaitKey{}, wait)
}

type refusedWake uint8

const (
	wokenByCall refusedWake = iota + 1
	wokenByFlush
	wokenByBudget
)

func definiteCall[T any](ctx context.Context, owner *Client, call func(context.Context, *nats.Conn) (T, error)) (T, error) {
	var none T
	if err := ctx.Err(); err != nil {
		return none, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
	}
	if owner == nil {
		return none, fmt.Errorf("%w: %w", errNoDefiniteAnswer, errNoDefiniteDial)
	}
	defer owner.definiteEndForTest(ctx)
	if _, bounded := ctx.Deadline(); !bounded {
		wait, _ := ctx.Value(definiteWaitKey{}).(time.Duration)
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cmp.Or(wait, owner.confirmedWait()))
		defer cancel()
	}
	owner.beforeDefiniteDialForTest(ctx)
	return definiteOn(ctx, owner, owner.definiteConn, call)
}

// DefiniteDial opens a connection for a definite answer (definiteOn) with settings applied last.
type DefiniteDial func(ctx context.Context, settings nats.Option) (*nats.Conn, error)

func definiteOn[T any](ctx context.Context, owner *Client, dial DefiniteDial, call func(context.Context, *nats.Conn) (T, error)) (T, error) {
	var none T
	refused := make(chan error, 1)
	refusals := newAskRefusals()
	nc, err := dialWithin(ctx, dial, definiteSettings(refused, refusals))
	if err != nil {
		return none, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
	}
	if owner != nil {
		owner.openedDefiniteForTest(nc)
	}
	definiteReplies.Store(nc, refusals)
	defer definiteReplies.Delete(nc)
	value, err := definiteVerdict(ctx, owner, nc, refused, refusals, call)
	go closeDefinite(owner, nc)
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

func definiteVerdict[T any](ctx context.Context, owner *Client, nc *nats.Conn, refused <-chan error, refusals *askRefusals, call func(context.Context, *nats.Conn) (T, error)) (T, error) {
	var none T
	type answer struct {
		value T
		err   error
	}
	type flush struct {
		denial    error
		connected bool
	}
	reading := &definiteInbox{began: make(chan struct{})}
	answered := make(chan answer, 1)
	go func() {
		value, err := call(context.WithValue(ctx, definiteInboxKey{}, reading), nc)
		answered <- answer{value: value, err: err}
	}()
	flushed := make(chan flush, 1)
	startFlush := sync.OnceFunc(func() {
		go func() {
			if denial := refusalOn(ctx, owner, nc, refusals); denial != nil {
				flushed <- flush{denial: denial}
				return
			}
			if owner != nil {
				owner.beforeDefiniteStatusForTest(nc)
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
	keep := func(a *answer) (T, error) {
		publishRefused, refusal := refusals.heardAtTheEnd()
		if refusal != nil {
			return none, refusal
		}
		if publishRefused {
			return none, fmt.Errorf("%w: the server refused a publish of the call, and no flush after it was answered within the caller's budget", errNoDefiniteAnswer)
		}
		return a.value, a.err
	}
	if owner != nil {
		owner.beforeDefiniteSelectForTest(ctx, func() bool { return len(answered) > 0 })
	}
	wake := func(by refusedWake) {
		if publishRefused && owner != nil {
			owner.definiteRefusedWakeForTest(by)
		}
	}
	for {
		if publishRefused && owner != nil {
			owner.beforeDefiniteRefusedSelectForTest(ctx, func() bool { return len(flushed) > 0 })
		}
		select {
		case a := <-answered:
			wake(wokenByCall)
			if givesVerdict(a.err) {
				return a.value, a.err
			}
			got = &a
			startFlush()
		case <-refused:
			publishRefused = true
			startFlush()
		case f := <-flushed:
			wake(wokenByFlush)
			if f.denial != nil {
				return none, f.denial
			}
			after = &f
		case <-ctx.Done():
			wake(wokenByBudget)
			if got == nil {
				if a, ok := afterItsRead(answered, reading); ok {
					if givesVerdict(a.err) {
						return a.value, a.err
					}
					got = &a
				}
			}
			select {
			case f := <-flushed:
				if f.denial != nil {
					return none, f.denial
				}
			default:
			}
			switch {
			case got == nil || publishRefused:
			case errors.Is(got.err, errNoDefiniteAnswer):
				return noAnswer(got.err)
			case !endedUnanswered(got.err) && repliedOn(nc):
				return keep(got)
			}
			return noAnswer(fmt.Errorf("%w: %w", errNoDefiniteAnswer, context.Cause(ctx)))
		}
		if got != nil && after != nil && owner != nil {
			owner.beforeDefiniteSettleForTest(ctx)
		}
		switch {
		case got == nil || after == nil:
		case publishRefused:
			return noAnswer(fmt.Errorf("%w: the server refused the publish, and neither the call nor a flush after it gave a verdict within the caller's budget", errNoDefiniteAnswer))
		case errors.Is(got.err, errNoDefiniteAnswer):
			return noAnswer(got.err)
		case endedUnanswered(got.err) || !repliedOn(nc) && (ctx.Err() != nil || !after.connected):
			return noAnswer(fmt.Errorf("%w: %w", errNoDefiniteAnswer, got.err))
		case ctx.Err() != nil:
			return keep(got)
		default:
			return got.value, got.err
		}
	}
}

func givesVerdict(err error) bool {
	return answeredBeside(err) || errors.Is(err, ErrPublishDenied) || errors.Is(err, nats.ErrPermissionViolation)
}

type definiteInbox struct {
	began chan struct{}
	once  sync.Once
}

type definiteInboxKey struct{}

func definiteInboxBegins(ctx context.Context) {
	if reading, ok := ctx.Value(definiteInboxKey{}).(*definiteInbox); ok {
		reading.once.Do(func() { close(reading.began) })
	}
}

func afterItsRead[T any](answered <-chan T, reading *definiteInbox) (T, bool) {
	var none T
	if answered == nil {
		return none, false
	}
	select {
	case got := <-answered:
		return got, true
	default:
	}
	select {
	case <-reading.began:
		return <-answered, true
	default:
		return none, false
	}
}

func drainedAsOfItsEnd[T any](ctx context.Context, drain func() (T, bool)) (value T, drained, ended bool) {
	ended = ctx.Err() != nil
	value, drained = drain()
	return value, drained, ended
}

type answerInHandKey struct{}

func answerInHand(ctx context.Context) {
	definiteInboxBegins(ctx)
	openPublishIn(ctx).inHand()
	reading, _ := ctx.Value(answerInHandKey{}).(*definiteInbox)
	reading.inHand()
	answerInHandForTest(ctx)
}

func (p *openPublish) inHand() {
	if p != nil {
		p.reading.inHand()
	}
}

func (reading *definiteInbox) inHand() {
	if reading != nil {
		reading.once.Do(func() { close(reading.began) })
	}
}

func closeDefinite(owner *Client, nc *nats.Conn) {
	if owner == nil {
		nc.Close()
		return
	}
	owner.closeDefiniteForTest(nc)
}

func endedUnanswered(err error) bool {
	return sendUnanswered(err) || errors.Is(err, nats.ErrNoServers) || errors.Is(err, nats.ErrConnectionDraining) ||
		errors.Is(err, nats.ErrStaleConnection) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, nats.ErrMaxPayload) || errors.Is(err, nats.ErrHeadersNotSupported) || errors.Is(err, nats.ErrBadSubscription) ||
		errors.Is(err, nats.ErrSlowConsumer) || errors.Is(err, nats.ErrMaxSubscriptionsExceeded) || errors.Is(err, nats.ErrInvalidConnection)
}

func repliedOn(nc *nats.Conn) bool {
	return atomic.LoadUint64(&nc.InMsgs) > 0
}

func refusalOn(ctx context.Context, owner *Client, nc *nats.Conn, refusals *askRefusals) error {
	behind := refusals.behindFlush()
	if owner != nil {
		owner.beforeDefiniteFlushForTest(nc)
	}
	beforeDefiniteFlush(nc)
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
	return r.ofAskedLocked()
}

func (r *askRefusals) heardAtTheEnd() (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.published) > 0, r.ofAskedLocked()
}

func (r *askRefusals) ofAskedLocked() error {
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
	if ctx.Err() != nil {
		return
	}
	up, answered, _ := Bounded(ctx, nil, func() (bool, error) { return nc.IsConnected(), nil })
	if up || !answered {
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
	if endedUnanswered(err) {
		if answer := r.answerOnceHeard(ctx, nc, reply, subject, nil); answer != nil {
			return answer
		}
	}
	return fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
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
	if c == nil || len(c.urls) == 0 && c.dialsAs == nil {
		return nil, errNoDefiniteDial
	}
	if c.dialsAs != nil {
		return c.dialsAs(ctx, settings)
	}
	return connectTrying(ctx, 1, 0, c.ownDialClock(), newCallbackLines(c.log(), c.name), c.name, c.urls, allOf(c.connectionSettings, settings), c.dialer, connectCallbacks{}, c.reconnectErrClock)
}

func (c *Client) definiteRequest(ctx context.Context, msg *nats.Msg, prefix replyPrefix) (*nats.Msg, error) {
	return definiteCall(ctx, c, func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
		return askDefinitely(ctx, nc, msg, prefix)
	})
}

func askDefinitely(ctx context.Context, nc *nats.Conn, msg *nats.Msg, prefix replyPrefix) (*nats.Msg, error) {
	return askAdmitted(ctx, nc, msg, prefix, nil, func() {})
}

var errCreateActionUnread = errors.New("bus: a server before 2.10 reads no consumer create's action, so a second copy of the create could update the consumer")

func askAdmitted(ctx context.Context, nc *nats.Conn, msg *nats.Msg, prefix replyPrefix, admit func() (written func(), err error), read func()) (*nats.Msg, error) {
	if version := nc.ConnectedServerVersion(); createByAction(msg) && !natsServerMinVersion(version, 2, 10, 0) {
		return nil, fmt.Errorf("%w: %w, and the server is %q", errNoDefiniteAnswer, errCreateActionUnread, version)
	}
	subject := msg.Subject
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
		return nil, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
	}
	defer func() { go dropDefiniteReplies(msg.Subject, sub) }()
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
	}
	written := func() {}
	if admit != nil {
		if written, err = admit(); err != nil {
			return nil, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
		}
	}
	refusals.sentTo(subject)
	err = nc.PublishMsg(&nats.Msg{Subject: subject, Reply: reply, Header: msg.Header, Data: msg.Data})
	written()
	if err != nil {
		return nil, refusals.orRefusal(ctx, nc, reply, subject, err)
	}
	afterDefiniteAskPublish(nc)
	refusals.wrote(subject)
	beforeDefiniteAskFlush(nc)
	flushed := make(chan error, 1)
	go func(flushed chan<- error) {
		err := nc.FlushWithContext(ctx)
		if err == nil {
			afterDefiniteAskFlushAnswered(nc)
			refusals.flushedBehind(subject)
		}
		flushed <- err
	}(flushed)
	var checked chan error
	lastRead := false
	takeFlush := func(err error) (*nats.Msg, bool, error) {
		flushed = nil
		if err != nil {
			if answer, ok := replyIn(replies, reply); ok {
				got, gotErr := replyAnswer(msg, answer, read)
				return got, true, gotErr
			}
			return nil, true, refusals.orRefusal(ctx, nc, reply, subject, err)
		}
		afterDefiniteAskFlush(nc)
		checked = make(chan error, 1)
		go func(checked chan<- error) { checked <- nc.LastError() }(checked)
		return nil, false, nil
	}
	var replyRefused error
	definiteInboxBegins(ctx)
	beforeDefiniteInboxReadForTest(msg.Subject, sub)
	for {
		changed := refusals.changes()
		if denial := refusals.confirmed(subject); denial != nil {
			return nil, denial
		}
		if replyRefused == nil {
			replyRefused = refusals.replyRefusal(reply)
		}
		if replyRefused != nil && lastRead {
			return nil, refusals.answerOnceHeard(ctx, nc, reply, subject, replyRefused)
		}
		select {
		case answer := <-replies:
			if answer.Subject == reply {
				return replyAnswer(msg, answer, read)
			}
		case flushErr := <-flushed:
			if answer, done, err := takeFlush(flushErr); done {
				return answer, err
			}
		case last := <-checked:
			checked, lastRead = nil, true
			if denied, ok := publishRefusalOf(last); ok {
				return nil, deniedPublishError(denied, last)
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
				return replyAnswer(msg, answer, read)
			}
			return nil, refusals.orRefusal(ctx, nc, reply, subject, nats.ErrConnectionClosed)
		case <-ctx.Done():
			if answer, ok := replyIn(replies, reply); ok {
				return replyAnswer(msg, answer, read)
			}
			return nil, refusals.orRefusal(ctx, nc, reply, subject, ctx.Err())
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

func replyAnswer(msg, answer *nats.Msg, read func()) (*nats.Msg, error) {
	if len(answer.Data) == 0 && answer.Header.Get("Status") == "503" {
		return nil, nats.ErrNoResponders
	}
	read()
	if rejected := writeRepeatRejected(msg, answer); rejected != nil {
		return nil, rejected
	}
	return answer, nil
}

func dropDefiniteReplies(subject string, replies *nats.Subscription) {
	beforeDefiniteRepliesDropForTest(subject)
	_ = replies.Unsubscribe()
}

type repeatRejected struct {
	answer *nats.APIError
}

func (e *repeatRejected) Error() string {
	return "bus: the stream refused the repeat of the write, an answer for the repeat alone: " + e.answer.Error()
}

func writeRepeatRejected(msg, reply *nats.Msg) error {
	if strings.HasPrefix(msg.Subject, "$") || msg.Header.Get(nats.MsgIdHdr) == "" {
		return nil
	}
	ack, ok := readPublishAcknowledgement(reply.Data)
	if !ok || ack.Error == nil {
		return nil
	}
	return &repeatRejected{answer: ack.Error}
}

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

func consumerCreateOnly(data []byte) bool {
	var body struct {
		Action string `json:"action"`
	}
	return json.Unmarshal(data, &body) == nil && body.Action == "create"
}

func createByAction(msg *nats.Msg) bool {
	rest, ok := strings.CutPrefix(msg.Subject, "$JS.API.")
	if !ok || !consumerCreateOnly(msg.Data) {
		return false
	}
	if strings.HasPrefix(rest, "CONSUMER.DURABLE.CREATE.") {
		return true
	}
	named, ok := strings.CutPrefix(rest, "CONSUMER.CREATE.")
	return ok && strings.Contains(named, ".")
}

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
		return createByAction(msg)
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
