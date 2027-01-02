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
	"net/url"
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
	sent      sendLink
}

type sendLink struct {
	conn       *nats.Conn
	reconnects uint64
}

type sendLinkKey struct{}

func withSendLink(ctx context.Context, err error) context.Context {
	if uncertain, ok := errors.AsType[*publishUncertain](err); ok && uncertain.sent.conn != nil {
		return context.WithValue(ctx, sendLinkKey{}, uncertain.sent)
	}
	return ctx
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
	conn       *nats.Conn
	matches    func(subject string) bool
	heard      chan struct{}
	reading    *definiteInbox
	reconnects uint64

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
	p.reconnects = conn.Stats().Reconnects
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
	return &publishUncertain{subject: p.subject, violation: p.violation, sent: sendLink{conn: p.conn, reconnects: p.reconnects}}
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
	dial.connectedURL = func() string {
		if live := key.Value(); live != nil {
			return live.ConnectedUrl()
		}
		return ""
	}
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
	return &Client{connectedURL: conn.ConnectedUrl, dialsAs: func(ctx context.Context, own nats.Option) (*nats.Conn, error) {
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
	answer, verdict := definiteCall(withSendLink(ctx, err), owner, repeat)
	if errors.Is(verdict, errNoDefiniteAnswer) {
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
	_, probed := owner.definiteRequest(withSendLink(ctx, err), &nats.Msg{Subject: write.Subject, Data: body}, nil)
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
	nc, refused, err := owner.definiteConn(ctx)
	if err != nil {
		return none, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
	}
	defer func() { go owner.closeDefiniteForTest(nc) }()
	type answer struct {
		value T
		err   error
	}
	reading := &definiteInbox{began: make(chan struct{})}
	answered := make(chan answer, 1)
	go func() {
		value, err := call(context.WithValue(ctx, definiteInboxKey{}, reading), nc)
		answered <- answer{value: value, err: err}
	}()
	settle := func(got answer) (T, error) {
		if answeredBeside(got.err) || errors.Is(got.err, ErrPublishDenied) {
			return got.value, got.err
		}
		if denial := refusalOn(ctx, owner, nc); denial != nil {
			return none, denial
		}
		if !errors.Is(got.err, errNoDefiniteAnswer) && (endedUnanswered(got.err) || !repliedOn(nc) && (ctx.Err() != nil || closedUnanswered(ctx, owner, nc))) {
			return none, fmt.Errorf("%w: %w", errNoDefiniteAnswer, got.err)
		}
		return got.value, got.err
	}
	owner.beforeDefiniteSelectForTest(ctx, func() bool { return len(answered) > 0 })
	select {
	case got := <-answered:
		return settle(got)
	case <-ctx.Done():
		if got, ok := afterItsRead(answered, reading); ok {
			return settle(got)
		}
		return none, fmt.Errorf("%w: %w", errNoDefiniteAnswer, context.Cause(ctx))
	case <-refused:
		calls := (<-chan answer)(answered)
		flushed := make(chan error, 1)
		go func(verdict chan<- error) { verdict <- flushedRefusal(ctx, owner, nc) }(flushed)
		for calls != nil || flushed != nil {
			owner.beforeDefiniteRefusedSelectForTest(ctx, func() bool { return len(flushed) > 0 })
			select {
			case got := <-calls:
				owner.definiteRefusedWakeForTest(wokenByCall)
				calls = nil
				if answeredBeside(got.err) || errors.Is(got.err, ErrPublishDenied) {
					return got.value, got.err
				}
			case denial := <-flushed:
				owner.definiteRefusedWakeForTest(wokenByFlush)
				flushed = nil
				if denial != nil {
					return none, denial
				}
			case <-ctx.Done():
				owner.definiteRefusedWakeForTest(wokenByBudget)
				if got, ok := afterItsRead(calls, reading); ok {
					if answeredBeside(got.err) || errors.Is(got.err, ErrPublishDenied) {
						return got.value, got.err
					}
				}
				select {
				case denial := <-flushed:
					if denial != nil {
						return none, denial
					}
				default:
				}
				return none, fmt.Errorf("%w: %w", errNoDefiniteAnswer, context.Cause(ctx))
			}
		}
		return none, fmt.Errorf("%w: the server refused the publish, and neither the call nor a flush after it gave a verdict within the caller's budget", errNoDefiniteAnswer)
	}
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

func endedUnanswered(err error) bool {
	return sendUnanswered(err) || errors.Is(err, nats.ErrNoServers) || errors.Is(err, nats.ErrConnectionDraining) ||
		errors.Is(err, nats.ErrStaleConnection) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, nats.ErrMaxPayload) || errors.Is(err, nats.ErrHeadersNotSupported) || errors.Is(err, nats.ErrBadSubscription) ||
		errors.Is(err, nats.ErrSlowConsumer) || errors.Is(err, nats.ErrMaxSubscriptionsExceeded) || errors.Is(err, nats.ErrInvalidConnection)
}

func repliedOn(nc *nats.Conn) bool {
	return atomic.LoadUint64(&nc.InMsgs) > 0
}

func closedUnanswered(ctx context.Context, owner *Client, nc *nats.Conn) bool {
	connected := make(chan bool, 1)
	go func() {
		owner.beforeDefiniteStatusForTest(nc)
		connected <- nc.IsConnected()
	}()
	select {
	case got := <-connected:
		return !got
	case <-ctx.Done():
		return true
	}
}

func refusalOn(ctx context.Context, owner *Client, nc *nats.Conn) error {
	verdict := make(chan error, 1)
	go func() { verdict <- flushedRefusal(ctx, owner, nc) }()
	select {
	case denial := <-verdict:
		return denial
	case <-ctx.Done():
	}
	select {
	case denial := <-verdict:
		return denial
	default:
		return nil
	}
}

func flushedRefusal(ctx context.Context, owner *Client, nc *nats.Conn) error {
	owner.beforeDefiniteFlushForTest(nc)
	if nc.FlushWithContext(ctx) != nil {
		return nil
	}
	last := nc.LastError()
	if subject, ok := publishRefusalOf(last); ok {
		return deniedPublishError(subject, last)
	}
	return nil
}

var errNoDefiniteDial = errors.New("bus: the client knows no server to open a connection for a definite answer")

var (
	errLoginUnrecorded = errors.New("bus: the connection logs in with a credential callback whose answer the bus did not record, so a connection for a definite answer could log in as another user")
	errLoginChanged    = errors.New("bus: the credential callback now gives another login than the connection gave, so a connection for a definite answer would log in as another user")
	errLoginUnplaced   = errors.New("bus: the connection's servers carry more than one login and the connection is not connected, so no connection for a definite answer can log in as it did")
	errLoginMoved      = errors.New("bus: the connection that carried the send has logged in again since, maybe as another user, so no connection for a definite answer can log in as the send did")
)

type loginRecord struct {
	mu                  sync.Mutex
	user, token, jwt    string
	users, tokens, jwts bool
}

func (r *loginRecord) recording(o *nats.Options) error {
	if r == nil {
		return nil
	}
	if ask := o.UserInfo; ask != nil {
		o.UserInfo = func() (string, string) {
			user, password := ask()
			r.mu.Lock()
			r.user, r.users = user, true
			r.mu.Unlock()
			return user, password
		}
	}
	if ask := o.TokenHandler; ask != nil {
		o.TokenHandler = func() string {
			token := ask()
			r.mu.Lock()
			r.token, r.tokens = token, true
			r.mu.Unlock()
			return token
		}
	}
	if ask := o.UserJWT; ask != nil {
		o.UserJWT = func() (string, error) {
			jwt, err := ask()
			if err == nil {
				r.mu.Lock()
				r.jwt, r.jwts = jwt, true
				r.mu.Unlock()
			}
			return jwt, err
		}
	}
	return nil
}

func (r *loginRecord) present(o *nats.Options) error {
	if o.UserInfo == nil && o.TokenHandler == nil && o.UserJWT == nil {
		return nil
	}
	if r == nil {
		return errLoginUnrecorded
	}
	r.mu.Lock()
	user, users, token, tokens, jwt, jwts := r.user, r.users, r.token, r.tokens, r.jwt, r.jwts
	r.mu.Unlock()
	if ask := o.UserInfo; ask != nil {
		name, password := ask()
		if !users {
			return errLoginUnrecorded
		}
		if name != user {
			return errLoginChanged
		}
		o.UserInfo = func() (string, string) { return name, password }
	}
	if ask := o.TokenHandler; ask != nil {
		now := ask()
		if !tokens {
			return errLoginUnrecorded
		}
		if now != token {
			return errLoginChanged
		}
		o.TokenHandler = func() string { return now }
	}
	if ask := o.UserJWT; ask != nil {
		now, err := ask()
		if !jwts {
			return errLoginUnrecorded
		}
		if err != nil || now != jwt {
			return errLoginChanged
		}
		o.UserJWT = func() (string, error) { return now, nil }
	}
	return nil
}

func poolLogin(servers []string) (login string, one bool) {
	logins := make(map[string]struct{}, 1)
	for _, server := range servers {
		server = strings.TrimSpace(server)
		if server == "" {
			continue
		}
		if !strings.Contains(server, "://") {
			server = "nats://" + server
		}
		parsed, err := url.Parse(server)
		if err != nil {
			return "", false
		}
		login = parsed.User.String()
		logins[login] = struct{}{}
	}
	return login, len(logins) <= 1
}

func (c *Client) definiteURL() string {
	if c.connectedURL != nil {
		return c.connectedURL()
	}
	if conn := c.Connection(); conn != nil {
		return conn.ConnectedUrl()
	}
	return ""
}

func (c *Client) sameLogin(o *nats.Options, sent sendLink) error {
	login, one := poolLogin(append([]string{o.Url}, o.Servers...))
	pinned := !one
	if pinned {
		connected := c.definiteURL()
		if sent.conn != nil {
			connected = sent.conn.ConnectedUrl()
		}
		if login, one = poolLogin([]string{connected}); connected == "" || !one {
			return errLoginUnplaced
		}
		o.Url, o.Servers, o.NoRandomize, o.IgnoreDiscoveredServers = connected, nil, true, true
	}
	if login != "" {
		o.UserInfo = nil
	}
	varies := pinned || o.UserInfo != nil || o.TokenHandler != nil || o.UserJWT != nil
	if err := c.logins.present(o); err != nil {
		return err
	}
	if varies && sent.conn != nil && (!sent.conn.IsConnected() || sent.conn.Stats().Reconnects != sent.reconnects) {
		return errLoginMoved
	}
	return nil
}

func (c *Client) definiteConn(ctx context.Context) (*nats.Conn, <-chan error, error) {
	if c == nil || len(c.urls) == 0 && c.dialsAs == nil {
		return nil, nil, errNoDefiniteDial
	}
	refused := make(chan error, 1)
	sent, _ := ctx.Value(sendLinkKey{}).(sendLink)
	own := func(o *nats.Options) error {
		if err := c.sameLogin(o, sent); err != nil {
			return err
		}
		o.AllowReconnect = false
		o.RetryOnFailedConnect = false
		o.ClosedCB, o.DisconnectedCB, o.ConnectedCB, o.ReconnectedCB, o.DiscoveredServersCB, o.LameDuckModeHandler = nil, nil, nil, nil, nil, nil
		o.DisconnectedErrCB, o.ReconnectErrCB = nil, nil
		o.AsyncErrorCB = func(_ *nats.Conn, sub *nats.Subscription, err error) {
			if _, ok := publishRefusalOf(err); ok && sub == nil {
				select {
				case refused <- err:
				default:
				}
			}
		}
		return nil
	}
	dial := func(ctx context.Context, own nats.Option) (*nats.Conn, error) {
		return connectTrying(ctx, 1, 0, c.ownDialClock(), newCallbackLines(c.log(), c.name), c.name, c.urls, allOf(c.connectionSettings, own), c.dialer, connectCallbacks{}, c.reconnectErrClock)
	}
	if c.dialsAs != nil {
		dial = c.dialsAs
	}
	nc, err := dial(ctx, own)
	if err != nil {
		return nil, nil, err
	}
	return nc, refused, nil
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
	reply := nc.NewInbox()
	if prefix != nil {
		reply = prefix(nc) + rand.Text()
	}
	replies, err := nc.SubscribeSync(reply)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
	}
	defer func() { go dropDefiniteReplies(msg.Subject, replies) }()
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
	}
	written := func() {}
	if admit != nil {
		if written, err = admit(); err != nil {
			return nil, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
		}
	}
	err = nc.PublishMsg(&nats.Msg{Subject: msg.Subject, Reply: reply, Header: msg.Header, Data: msg.Data})
	written()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
	}
	if err := nc.FlushWithContext(ctx); err != nil {
		return nil, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
	}
	if last := nc.LastError(); last != nil {
		if subject, ok := publishRefusalOf(last); ok {
			return nil, deniedPublishError(subject, last)
		}
	}
	definiteInboxBegins(ctx)
	beforeDefiniteInboxReadForTest(msg.Subject, replies)
	for {
		answer, err := replies.NextMsgWithContext(ctx)
		if err != nil && !errors.Is(err, nats.ErrNoResponders) {
			queued, refused := readyReply(replies)
			if queued == nil && refused == nil {
				return nil, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
			}
			answer, err = queued, refused
		}
		if err != nil {
			return nil, err
		}
		if answer.Subject == reply {
			read()
			if rejected := writeRepeatRejected(msg, answer); rejected != nil {
				return nil, rejected
			}
			return answer, nil
		}
	}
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
