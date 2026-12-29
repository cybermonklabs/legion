package main

import (
	"bytes"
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
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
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
	errRolePassOvertaken  = fmt.Errorf("%w: a reconnect overtook the role pass subscription", errRolePassUnanswered)
)

type rolePass struct {
	deps     *listenerDeps
	requests *metrics.Counter
	logger   *logging.Logger
	slots    chan struct{}
	running  inflight
	stands   *atomic.Bool

	stopping context.Context
	stop     context.CancelFunc

	settling                    sync.Mutex
	settled, unanswered, asking bool

	mu         sync.Mutex
	sub        *nats.Subscription
	closed     chan struct{}
	installing chan struct{}
	lifetime   rolePassLifetime
}

type rolePassLifetime struct {
	conn       *nats.Conn
	reconnects uint64
}

func guardedRolePassLifetime(client *bus.Client) (rolePassLifetime, error) {
	conn := client.Connection()
	lifetime := rolePassLifetime{conn: conn, reconnects: conn.Stats().Reconnects}
	guarded := conn.AuthRequired()
	if !lifetime.current(client) {
		return rolePassLifetime{}, errRolePassOvertaken
	}
	if !guarded {
		return rolePassLifetime{}, errRolePassUnguarded
	}
	return lifetime, nil
}

func (l rolePassLifetime) current(client *bus.Client) bool {
	return client.Connection() == l.conn && l.conn.Stats().Reconnects == l.reconnects
}

func newRolePassGauge(met *metrics.Registry) *atomic.Bool {
	stands := &atomic.Bool{}
	met.NewGaugeFunc("envoy_listener_role_pass_subscribed",
		"1 while the NATS server grants this listener the role sends that the role service hands over, 0 otherwise; the listener's log says why.",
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
	return &rolePass{deps: deps, stands: stands, requests: requests, logger: logger, slots: make(chan struct{}, rolePassMaxInFlight),
		stopping: stopping, stop: stop}
}

func startRolePass(deps *listenerDeps, environment func(string) (string, bool), stands *atomic.Bool, requests *metrics.Counter, logger *logging.Logger) *rolePass {
	if reason := takesNoRolePass(deps, environment); reason != "" {
		logger.Info("role pass not subscribed: " + reason)
		return nil
	}
	pass := newRolePass(deps, stands, requests, logger)
	deps.client.AddReconnectHook(func(context.Context, *nats.Conn) error {
		pass.settle(pass.subscribe)
		return nil
	})
	pass.settle(pass.subscribe)
	return pass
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
	first := !p.unanswered
	if p.unanswered = errors.Is(err, errRolePassUnanswered); p.unanswered {
		p.stands.Store(false)
		if first {
			p.logger.Warn("role pass not confirmed: NATS did not say whether this listener has its subscription for the role service's sends; the listener asks again until it does",
				slog.String("subject", native.RolePassSubject), slog.String("queue", native.RolePassQueue), slog.Duration("pause", rolePassConfirmPause), slog.String("error", err.Error()))
		}
		if !p.asking {
			p.asking = p.running.TryGo(p.askUntilAnswered)
		}
		return
	}
	p.note(err)
}

func (p *rolePass) askUntilAnswered() {
	for p.deps.clk().Sleep(p.stopping, rolePassConfirmPause) == nil && p.askAgain() {
	}
}

func (p *rolePass) askAgain() (unanswered bool) {
	p.settling.Lock()
	defer p.settling.Unlock()
	if p.unanswered {
		p.settleLocked(p.subscribe)
	}
	p.asking = p.unanswered
	return p.asking
}

func (p *rolePass) note(err error) {
	stands := err == nil
	if p.settled && p.stands.Load() == stands {
		return
	}
	p.settled = true
	p.stands.Store(stands)
	attrs := []slog.Attr{slog.String("subject", native.RolePassSubject), slog.String("queue", native.RolePassQueue)}
	if stands {
		p.logger.Info("role pass subscribed", attrs...)
		return
	}
	if errors.Is(err, errRolePassUnguarded) {
		p.logger.Error("role pass stopped: this listener takes no role send from the role service until its NATS server asks for a credential again, and serves everything else as before",
			append(attrs, slog.String("error", err.Error()))...)
		return
	}
	p.logger.Error("role pass refused: this listener takes no role send from the role service, and serves everything else as before; "+
		"upgrade the secrets broker, whose NATS auth service gives the grant: this listener takes role sends within 15 minutes of that, when it signs in to NATS again, or at once after a restart",
		append(attrs, slog.String("error", err.Error()))...)
}

func takesNoRolePass(deps *listenerDeps, environment func(string) (string, bool)) string {
	_, tokenFile := environment(bus.ServiceTokenFileEnvVar)
	_, googleAudience := environment(bus.ServiceGoogleAudienceEnvVar)
	switch {
	case deps.delivery.edge != nil:
		return "an edge listener takes no role send from the role service"
	case deps.consumers.configuredNoGrant():
		return bus.NoSessionConsumerGrantEnvVar + " says that this listener connects as Dispatch's NATS user, whose grant holds no hand-over"
	case !tokenFile && !googleAudience:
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
	defer func() {
		p.mu.Lock()
		close(p.installing)
		p.installing = nil
		p.mu.Unlock()
	}()
	sub, err := p.deps.client.SubscribeCore(native.RolePassSubject, p.receive(lifetime), native.RolePassQueue)
	if err != nil {
		return err
	}
	closed := make(chan struct{})
	sub.SetClosedHandler(func(string) { close(closed) })
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sub, p.closed, p.lifetime = sub, closed, lifetime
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
	if err := conn.FlushWithContext(ctx); err != nil {
		return fmt.Errorf("%w: %w", errRolePassUnanswered, err)
	}
	if !lifetime.current(p.deps.client) {
		return errRolePassOvertaken
	}
	if last := conn.LastError(); errors.Is(last, nats.ErrPermissionViolation) && strings.Contains(last.Error(), strconv.Quote(native.RolePassSubject)) {
		return fmt.Errorf("%w: %w", errRolePassRefused, last)
	}
	if !p.deps.client.CoreSubOK() {
		return errRolePassRefused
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
	if p.sub != nil {
		p.drainLocked()
	}
}

func (p *rolePass) drainLocked() {
	if !p.sub.IsValid() || p.sub.Drain() != nil {
		p.sub = nil
		p.running.CloseAdmission()
	}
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
			p.refuse(msg, "the NATS connection that this listener took role sends on has ended; try again in a moment")
			return
		}
		p.take(msg)
	}
}

func (p *rolePass) take(msg *nats.Msg) {
	if !strings.HasPrefix(msg.Reply, natsgrant.RoleServiceInbox+".") {
		p.logger.Warn("role pass ignored: its reply address is not the role service's own", slog.String("reply", msg.Reply))
		return
	}
	if !p.deps.client.Connection().AuthRequired() {
		p.refuse(msg, "this listener takes no role send now: "+errRolePassUnguarded.Error())
		return
	}
	arrived := p.deps.clk().Now()
	select {
	case p.slots <- struct{}{}:
	default:
		p.refuse(msg, "this listener serves as many role sends as it takes at once; try again in a moment")
		return
	}
	admitted := p.running.TryGo(func() {
		defer func() { <-p.slots }()
		answer := &passedAnswer{header: http.Header{}}
		p.publish(answer, msg.Data, arrived)
		p.reply(msg, answer)
	})
	if !admitted {
		<-p.slots
		p.refuse(msg, "this listener is stopping; try again in a moment")
	}
}

func (p *rolePass) request() (*http.Request, *requestRecord) {
	r := &http.Request{
		Method:     http.MethodPost,
		URL:        &url.URL{Path: publishRoute},
		Header:     http.Header{listenerwire.ReadsHeader: {listenerwire.ReadsKeyTaken}},
		RemoteAddr: native.RolePassSubject,
	}
	record := &requestRecord{credential: credentialRolePass}
	record.start(r, p.logger, native.RolePassSubject)
	return r, record
}

func (rec *requestRecord) passed(pass native.RolePassRequest) {
	rec.publicationID, rec.principal = pass.PublicationID, pass.Caller.Kind+"/"+pass.Caller.Identity
}

func (p *rolePass) refuse(msg *nats.Msg, message string) {
	answer := &passedAnswer{header: http.Header{"Retry-After": {"1"}}}
	_, record := p.request()
	if pass, err := native.DecodeRolePassRequest(msg.Data); err == nil {
		record.passed(pass)
	}
	record.refuse(answer, http.StatusServiceUnavailable, outcomeRolePassBusy, message)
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
	request, vouched, err := readPassedSend(pass)
	if err != nil {
		record.refuse(answer, http.StatusBadRequest, outcomeInvalidRequest, err.Error())
		return
	}
	p.requests.Inc([2]string{"credential", credentialRolePass}, [2]string{"path", native.RolePassSubject})
	publishMessage(answer, r.WithContext(ctx), p.deps, p.logger, record, request, arrived, vouched)
}

func (p *rolePass) reply(msg *nats.Msg, answer *passedAnswer) {
	body, err := answer.encoded(p.deps.client.Connection().MaxPayload())
	if err == nil {
		err = msg.Respond(body)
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
