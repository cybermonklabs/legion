package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	rolePassMaxInFlight  = 64
	rolePassConfirmPause = 5 * time.Second
)

var (
	errRolePassRefused    = errors.New("role pass subscription refused")
	errRolePassUnanswered = errors.New("role pass subscription not confirmed")
	errRolePassUnguarded  = errors.New("the NATS server asks its clients for no credential, so anyone could publish a hand-over")
	errRolePassOvertaken  = fmt.Errorf("%w: a reconnect overtook it", errRolePassUnanswered)
)

type rolePass struct {
	subject       string
	name          string
	takes         string
	takesNone     string
	serve         func(*rolePass, *nats.Msg, time.Time)
	turnAway      func(pass *rolePass, msg *nats.Msg, code, message string)
	everyListener bool
	deps          *listenerDeps
	requests      *metrics.Counter
	logger        *logging.Logger
	slots         chan struct{}
	running       inflight
	stands        *atomic.Bool

	stopping context.Context
	stop     context.CancelFunc

	settling sync.Mutex
	outcome  rolePassOutcome
	asking   bool

	mu         sync.Mutex
	sub        *nats.Subscription
	closed     chan struct{}
	installing chan struct{}
	lifetime   rolePassLifetime
	confirmed  rolePassLifetime
}

type rolePassLifetime struct {
	conn       *nats.Conn
	reconnects uint64
}

func rolePassLifetimeOf(client *bus.Client) rolePassLifetime {
	conn := client.Connection()
	return rolePassLifetime{conn: conn, reconnects: conn.Stats().Reconnects}
}

func guardedRolePassLifetime(client *bus.Client) (rolePassLifetime, error) {
	lifetime := rolePassLifetimeOf(client)
	guarded := lifetime.conn.AuthRequired()
	if !lifetime.current(client) {
		return rolePassLifetime{}, errRolePassOvertaken
	}
	if !guarded {
		return rolePassLifetime{}, errRolePassUnguarded
	}
	return lifetime, nil
}

func (l rolePassLifetime) current(client *bus.Client) bool {
	return l.conn != nil && client.Connection() == l.conn && l.conn.Stats().Reconnects == l.reconnects
}

// receives asks for the link first: a connection that is up again has already counted its reconnect, so
// current then answers for the link that was seen. The other way round, a break between the two reads passes.
func (l rolePassLifetime) receives(client *bus.Client) bool {
	return l.conn != nil && l.conn.IsConnected() && l.current(client)
}

type rolePassOutcome uint8

const (
	_ rolePassOutcome = iota
	rolePassSubscribed
	rolePassUnanswered
	rolePassUnguarded
	rolePassRefused
)

func rolePassOutcomeOf(err error) rolePassOutcome {
	switch {
	case err == nil:
		return rolePassSubscribed
	case errors.Is(err, errRolePassUnanswered):
		return rolePassUnanswered
	case errors.Is(err, errRolePassUnguarded):
		return rolePassUnguarded
	}
	return rolePassRefused
}

func newRolePassGauge(met *metrics.Registry) *atomic.Bool {
	return newHandOverGauge(met, "envoy_listener_role_pass_subscribed", "the role sends that the role service hands over")
}

func newHandOverGauge(met *metrics.Registry, name, what string) *atomic.Bool {
	stands := &atomic.Bool{}
	met.NewGaugeFunc(name,
		"1 while NATS has confirmed, on the listener's present connection, its subscription for "+what+", 0 otherwise and once the listener is stopping; the listener's log says why NATS has not confirmed it, or that the connection ended.",
		func() int64 {
			if stands.Load() {
				return 1
			}
			return 0
		})
	return stands
}

func newRolePass(deps *listenerDeps, stands *atomic.Bool, requests *metrics.Counter, logger *logging.Logger) *rolePass {
	stopping, stop := context.WithCancel(context.Background())
	return &rolePass{
		subject: native.RolePassSubject, name: "role pass",
		takes: "takes role sends", takesNone: "takes no role send from the role service",
		serve: (*rolePass).serveSend, turnAway: (*rolePass).refuse,
		deps: deps, stands: stands, requests: requests, logger: logger,
		slots: make(chan struct{}, rolePassMaxInFlight), stopping: stopping, stop: stop,
	}
}

func startRolePass(deps *listenerDeps, environment func(string) (string, bool), stands *atomic.Bool, requests *metrics.Counter, logger *logging.Logger) *rolePass {
	return newRolePass(deps, stands, requests, logger).start(environment)
}

func (p *rolePass) start(environment func(string) (string, bool)) *rolePass {
	if reason := takesNoRolePass(p.deps, environment); reason != "" {
		p.stop()
		p.logger.Info(p.name + " not subscribed: " + reason)
		return nil
	}
	p.followConnection()
	p.settle(p.subscribe)
	return p
}

func (p *rolePass) followConnection() {
	p.deps.client.AddDisconnectHook(p.show)
	p.deps.client.AddReconnectHook(func(context.Context, *nats.Conn) error {
		p.settle(p.subscribe)
		return nil
	})
	p.deps.client.AddCoreRefusalHook(p.subject, func() { p.running.TryGo(p.confirmAgain) })
}

func (p *rolePass) settle(ask func() error) {
	p.settling.Lock()
	defer p.settling.Unlock()
	p.settleLocked(ask)
}

func (p *rolePass) settleLocked(ask func() error) {
	err := ask()
	if p.stopping.Err() != nil {
		return
	}
	outcome := rolePassOutcomeOf(err)
	p.mu.Lock()
	p.confirmed = rolePassLifetime{}
	if outcome == rolePassSubscribed {
		p.confirmed = p.lifetime
	}
	p.showLocked()
	p.mu.Unlock()
	if outcome != p.outcome {
		p.outcome = outcome
		p.note(err)
	}
	if outcome == rolePassUnanswered && !p.asking {
		p.asking = p.running.TryGo(p.askUntilAnswered)
	}
}

func (p *rolePass) confirmAgain() {
	p.settling.Lock()
	defer p.settling.Unlock()
	p.mu.Lock()
	confirmed := p.confirmed
	stood := confirmed.receives(p.deps.client)
	if stood {
		p.confirmed = rolePassLifetime{}
		p.showLocked()
	}
	p.mu.Unlock()
	if stood {
		p.settleLocked(func() error { return p.confirm(confirmed.conn) })
	}
}

func (p *rolePass) askUntilAnswered() {
	for p.deps.clk().Sleep(p.stopping, rolePassConfirmPause) == nil && p.askAgain() {
	}
}

func (p *rolePass) askAgain() (unanswered bool) {
	p.settling.Lock()
	defer p.settling.Unlock()
	if p.outcome == rolePassUnanswered {
		p.settleLocked(p.subscribe)
	}
	p.asking = p.outcome == rolePassUnanswered
	return p.asking
}

func (p *rolePass) show() {
	if !p.deps.client.Connected() {
		p.stands.Store(false)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.showLocked()
}

func (p *rolePass) showLocked() {
	if p.stopping.Err() != nil {
		p.stands.Store(false)
		return
	}
	stands := p.confirmed.receives(p.deps.client)
	p.stands.Store(stands)
	if stands || p.confirmed.conn == nil {
		return
	}
	p.confirmed = rolePassLifetime{}
	p.running.TryGo(func() {
		p.logger.Info(p.name+" interrupted: the NATS connection that this listener took hand-overs on has ended; this listener "+p.takesNone+" until it has subscribed again on a connection whose server asks for a credential",
			slog.String("subject", p.subject), slog.String("queue", p.queue()))
	})
}

func (p *rolePass) note(err error) {
	attrs := []slog.Attr{slog.String("subject", p.subject), slog.String("queue", p.queue())}
	if err != nil {
		attrs = append(attrs, slog.String("error", err.Error()))
	}
	switch p.outcome {
	case rolePassSubscribed:
		p.logger.Info(p.name+" subscribed", attrs...)
	case rolePassUnanswered:
		p.logger.Warn(p.name+" not confirmed: NATS did not say whether this listener has its subscription for the role service's hand-overs; the listener asks again until it does",
			append(attrs, slog.Duration("pause", rolePassConfirmPause))...)
	case rolePassUnguarded:
		p.logger.Error(p.name+" stopped: this listener "+p.takesNone+" until its NATS server asks for a credential again, and serves everything else as before", attrs...)
	case rolePassRefused:
		p.logger.Error(p.name+" refused: this listener "+p.takesNone+", and serves everything else as before; "+
			"upgrade the secrets broker, whose NATS auth service gives the grant: this listener "+p.takes+" within 15 minutes of that, when it signs in to NATS again, or at once after a restart", attrs...)
	}
}

func presentsServiceCredential(environment func(string) (string, bool)) bool {
	tokenFile, _ := environment(bus.ServiceTokenFileEnvVar)
	googleAudience, _ := environment(bus.ServiceGoogleAudienceEnvVar)
	return tokenFile != "" || googleAudience != ""
}

func takesNoRolePass(deps *listenerDeps, environment func(string) (string, bool)) string {
	switch {
	case deps.delivery.edge != nil:
		return "an edge listener takes no hand-over from the role service"
	case deps.consumers.configuredNoGrant():
		return bus.NoSessionConsumerGrantEnvVar + " says that this is the listener beside Dispatch, whose NATS grant holds no hand-over"
	case !presentsServiceCredential(environment):
		return "this listener connects to NATS with no service credential of its own, so no auth service says who may publish a hand-over"
	case !deps.client.Connection().AuthRequired():
		return errRolePassUnguarded.Error()
	}
	return ""
}

func (p *rolePass) subscribe() error {
	lifetime, err := guardedRolePassLifetime(p.deps.client)
	if err != nil {
		return err
	}
	if err := p.receiveOn(lifetime); err != nil {
		return err
	}
	return p.confirm(lifetime.conn)
}

func (p *rolePass) receiveOn(lifetime rolePassLifetime) error {
	p.mu.Lock()
	if err := p.stopping.Err(); err != nil {
		p.mu.Unlock()
		return err
	}
	if p.lifetime == lifetime && p.sub.IsValid() {
		p.mu.Unlock()
		return nil
	}
	p.installing = make(chan struct{})
	p.mu.Unlock()
	sub, err := p.deps.client.SubscribeCore(p.subject, p.receive(lifetime), p.queue())
	if err != nil {
		p.deps.client.ReleaseFailedCore(p.subject)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	close(p.installing)
	p.installing = nil
	if err != nil {
		return err
	}
	p.holdLocked(sub)
	p.lifetime = lifetime
	if err := p.stopping.Err(); err != nil {
		p.drainLocked()
		return err
	}
	return nil
}

func (p *rolePass) confirm(conn *nats.Conn) error {
	p.mu.Lock()
	lifetime := p.lifetime
	p.mu.Unlock()
	if lifetime.conn != conn || !lifetime.current(p.deps.client) {
		return errRolePassOvertaken
	}
	if !conn.AuthRequired() {
		return errRolePassUnguarded
	}
	ctx, cancel := clock.WithShownTimeout(p.deps.clk(), p.stopping, bus.RequestTimeout)
	defer cancel()
	err := p.deps.client.CoreRefusal(ctx, conn, p.subject)
	switch {
	case !lifetime.current(p.deps.client):
		return errRolePassOvertaken
	case errors.Is(err, nats.ErrPermissionViolation):
		return fmt.Errorf("%w: %w", errRolePassRefused, err)
	case err != nil:
		return fmt.Errorf("%w: %w", errRolePassUnanswered, err)
	}
	return nil
}

func (p *rolePass) drain() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stop()
	p.showLocked()
	if p.installing != nil {
		p.running.CloseAdmission()
	}
	if p.sub != nil {
		p.drainLocked()
	}
}

func (p *rolePass) drainLocked() {
	draining, err := p.deps.client.DrainSubscription(p.sub)
	if err != nil || draining == nil {
		p.sub = nil
		p.running.CloseAdmission()
		return
	}
	if draining != p.sub {
		p.holdLocked(draining)
	}
}

func (p *rolePass) holdLocked(sub *nats.Subscription) {
	closed := make(chan struct{})
	sub.SetClosedHandler(func(string) { close(closed) })
	p.sub, p.closed = sub, closed
}

func (p *rolePass) await(ctx context.Context) bool {
	if p == nil {
		return true
	}
	p.mu.Lock()
	for p.installing != nil {
		installing := p.installing
		p.mu.Unlock()
		if !closedWithin(ctx, installing) {
			p.running.CloseAdmission()
			return false
		}
		p.mu.Lock()
	}
	sub, closed := p.sub, p.closed
	p.mu.Unlock()
	drained := sub == nil || closedWithin(ctx, closed)
	p.running.CloseAdmission()
	return p.running.wait(ctx) && drained
}

func (p *rolePass) receive(lifetime rolePassLifetime) nats.MsgHandler {
	return func(msg *nats.Msg) {
		if strings.HasPrefix(msg.Reply, natsgrant.RoleServiceInbox+".") && !lifetime.current(p.deps.client) {
			p.turnAway(p, msg, listenerwire.CodeRolePassUnavailable, "the NATS connection that this listener took hand-overs on has ended; try again in a moment")
			return
		}
		p.take(msg)
	}
}

func (p *rolePass) queue() string {
	if p.everyListener {
		return ""
	}
	return native.RolePassQueue
}

func (p *rolePass) take(msg *nats.Msg) {
	if !p.everyListener && !strings.HasPrefix(msg.Reply, natsgrant.RoleServiceInbox+".") {
		p.logger.Warn(p.name+" ignored: its reply address is not the role service's own", slog.String("reply", msg.Reply))
		return
	}
	if !p.deps.client.Connection().AuthRequired() {
		p.turnAway(p, msg, listenerwire.CodeRolePassUnavailable, "this listener takes no hand-over now: "+errRolePassUnguarded.Error())
		return
	}
	arrived := p.deps.clk().Now()
	select {
	case p.slots <- struct{}{}:
	default:
		p.turnAway(p, msg, listenerwire.CodeRolePassBusy, "this listener serves as many hand-overs as it takes at once; try again in a moment")
		return
	}
	admitted := p.running.TryGo(func() {
		defer func() { <-p.slots }()
		p.serve(p, msg, arrived)
	})
	if !admitted {
		<-p.slots
		p.turnAway(p, msg, listenerwire.CodeListenerStopping, "this listener is stopping; try again in a moment")
	}
}

func (p *rolePass) serveSend(msg *nats.Msg, arrived time.Time) {
	answer := &passedAnswer{header: http.Header{}}
	p.publish(answer, msg.Data, arrived)
	p.reply(msg, answer)
}

func (p *rolePass) request() (*http.Request, *requestRecord) {
	r := &http.Request{
		Method:     http.MethodPost,
		URL:        &url.URL{Path: publishRoute},
		Header:     http.Header{listenerwire.ReadsHeader: {listenerwire.ReadsKeyTaken}},
		RemoteAddr: native.RolePassSubject,
	}
	record := &requestRecord{credential: credentialRolePass, finishedBodyRefused: p.deps.finishedBodyRefused}
	record.start(r, p.logger, native.RolePassSubject)
	return r, record
}

func (rec *requestRecord) passed(pass native.RolePassRequest) {
	rec.publicationID, rec.principal = pass.PublicationID, pass.Caller.Kind+"/"+pass.Caller.Identity
}

func (p *rolePass) refuse(msg *nats.Msg, code, message string) {
	answer := &passedAnswer{header: http.Header{"Retry-After": {"1"}}}
	_, record := p.request()
	if pass, err := native.DecodeRolePassRequest(msg.Data); err == nil && code != listenerwire.CodeRolePassUnavailable {
		record.passed(pass)
	}
	record.refuseWith(answer, http.StatusServiceUnavailable, requestOutcome(code), listenerwire.APIError{Code: code, Error: message})
	p.reply(msg, answer)
}

func (p *rolePass) publish(answer *passedAnswer, data []byte, arrived time.Time) {
	r, record := p.request()
	pass, err := native.DecodeRolePassRequest(data)
	if err != nil {
		record.refuse(answer, http.StatusBadRequest, outcomeInvalidRequest, err.Error())
		return
	}
	record.passed(pass)
	ctx, err := withPassedCaller(r.Context(), pass.Caller)
	if err != nil {
		record.refuse(answer, http.StatusForbidden, outcomeAuthRefused, err.Error())
		return
	}
	envelope, lane, err := readPassedEnvelope(pass)
	if err != nil {
		record.refuse(answer, http.StatusBadRequest, outcomeInvalidRequest, err.Error())
		return
	}
	r = authorizeMailRequest(r.WithContext(ctx), p.deps)
	if !countedElsewhere(pass, envelope, lane) {
		record.enterRoleSend(r, p.deps.dispatchPrincipal, eventline.ViaRoleService, cmp.Or(store.RoleClaimKeyOf(lane), lane), envelope.SourceSession)
	}
	request, vouched, err := readPassedSend(pass, envelope, lane)
	if err != nil {
		record.refuse(answer, http.StatusBadRequest, outcomeInvalidRequest, err.Error())
		return
	}
	p.requests.Inc([2]string{"credential", credentialRolePass}, [2]string{"path", native.RolePassSubject})
	publishMessage(answer, r, p.deps, p.logger, record, request, arrived, vouched)
}

func (p *rolePass) reply(msg *nats.Msg, answer *passedAnswer) {
	body, err := answer.encoded(p.deps.client.Connection().MaxPayload())
	if err == nil {
		err = respondPassed(msg, body, answer.header)
	}
	if err != nil {
		p.logger.Error("listener could not answer a role send handed over", slog.Int("status", answer.status), slog.String("error", err.Error()))
	}
}

type passedAnswer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (a *passedAnswer) Header() http.Header { return a.header }

func (a *passedAnswer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
}

func (a *passedAnswer) Write(body []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	return a.body.Write(body)
}

func (a *passedAnswer) encoded(limit int64) ([]byte, error) {
	seconds, _ := strconv.ParseUint(a.header.Get("Retry-After"), 10, 32)
	answer := native.RolePassAnswer{Status: a.status, Body: a.body.Bytes(), RetryAfterMS: seconds * 1000}
	body, err := native.EncodeRolePassAnswer(answer)
	if err != nil || int64(len(body)) <= limit {
		return body, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(answer.Body, &fields); err != nil {
		return nil, err
	}
	delete(fields, "payload")
	if answer.Body, err = json.Marshal(fields); err != nil {
		return nil, err
	}
	return native.EncodeRolePassAnswer(answer)
}
