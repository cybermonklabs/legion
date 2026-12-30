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
)

type rolePass struct {
	subject   string
	name      string
	takes     string
	takesNone string
	serve     func(*rolePass, *nats.Msg, time.Time)
	turnAway  func(*rolePass, *nats.Msg, string)
	deps      *listenerDeps
	requests  *metrics.Counter
	logger    *logging.Logger
	slots     chan struct{}
	running   inflight
	sub       *nats.Subscription
	closed    chan struct{}
	stands    *atomic.Bool

	stopping context.Context
	stop     context.CancelFunc

	drainOnce                  sync.Once
	settling                   sync.Mutex
	settled, unanswered, asking bool
}

func newRolePassGauge(met *metrics.Registry) *atomic.Bool {
	return newHandOverGauge(met, "envoy_listener_role_pass_subscribed", "the role sends that the role service hands over")
}

func newHandOverGauge(met *metrics.Registry, name, what string) *atomic.Bool {
	stands := &atomic.Bool{}
	met.NewGaugeFunc(name,
		"1 while the NATS server grants this listener "+what+", 0 otherwise; the listener's log says why.",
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
		slots: make(chan struct{}, rolePassMaxInFlight), closed: make(chan struct{}),
		stopping: stopping, stop: stop,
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
	p.settle(p.subscribe)
	p.deps.client.AddReconnectHook(func(_ context.Context, conn *nats.Conn) error {
		p.settle(func() error { return p.confirm(conn) })
		return nil
	})
	return p
}

func (p *rolePass) settle(ask func() error) {
	p.settling.Lock()
	defer p.settling.Unlock()
	p.settleLocked(ask)
}

func (p *rolePass) settleLocked(ask func() error) {
	if p.stopping.Err() != nil {
		return
	}
	err := ask()
	if p.stopping.Err() != nil {
		return
	}
	first := !p.unanswered
	if p.unanswered = errors.Is(err, errRolePassUnanswered); p.unanswered {
		if first {
			p.logger.Warn(p.name+" not confirmed: NATS did not say whether this listener has its subscription for the role service's hand-overs; the listener asks again until it does",
				slog.String("subject", p.subject), slog.String("queue", native.RolePassQueue), slog.Duration("pause", rolePassConfirmPause), slog.String("error", err.Error()))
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

func (p *rolePass) askAgain() bool {
	p.settling.Lock()
	defer p.settling.Unlock()
	if p.unanswered {
		p.settleLocked(func() error { return p.confirm(p.deps.client.Connection()) })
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
	attrs := []slog.Attr{slog.String("subject", p.subject), slog.String("queue", native.RolePassQueue)}
	if stands {
		p.logger.Info(p.name+" subscribed", attrs...)
		return
	}
	if errors.Is(err, errRolePassUnguarded) {
		p.logger.Error(p.name+" stopped: this listener "+p.takesNone+" until its NATS server asks for a credential again, and serves everything else as before",
			append(attrs, slog.String("error", err.Error()))...)
		return
	}
	p.logger.Error(p.name+" refused: this listener "+p.takesNone+", and serves everything else as before; "+
		"upgrade the secrets broker, whose NATS auth service gives the grant: this listener "+p.takes+" within 15 minutes of that, when it signs in to NATS again, or at once after a restart",
		append(attrs, slog.String("error", err.Error()))...)
}

func takesNoRolePass(deps *listenerDeps, environment func(string) (string, bool)) string {
	_, tokenFile := environment(bus.ServiceTokenFileEnvVar)
	_, googleAudience := environment(bus.ServiceGoogleAudienceEnvVar)
	switch {
	case deps.delivery.edge != nil:
		return "an edge listener takes no hand-over from the role service"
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
	conn := p.deps.client.Connection()
	sub, err := p.deps.client.SubscribeCore(p.subject, p.take, native.RolePassQueue)
	if err != nil {
		return err
	}
	p.sub = sub
	return p.confirm(conn)
}

func (p *rolePass) confirm(conn *nats.Conn) error {
	if conn == nil {
		return fmt.Errorf("%w: %w", errRolePassUnanswered, nats.ErrConnectionClosed)
	}
	if !conn.AuthRequired() {
		return errRolePassUnguarded
	}
	ctx, cancel := clock.WithShownTimeout(p.deps.clk(), p.stopping, bus.RequestTimeout)
	defer cancel()
	if err := p.deps.client.CoreRefusal(ctx, conn, p.subject); err != nil {
		if errors.Is(err, nats.ErrPermissionViolation) {
			return fmt.Errorf("%w: %w", errRolePassRefused, err)
		}
		return fmt.Errorf("%w: %w", errRolePassUnanswered, err)
	}
	return nil
}

func (p *rolePass) drain() {
	if p == nil {
		return
	}
	p.stop()
	p.drainOnce.Do(func() {
		active, err := p.deps.client.DrainSubscription(p.sub)
		p.sub = active
		if err != nil {
			p.logger.Warn(p.name+" subscription could not drain", slog.String("error", err.Error()))
		}
		if active == nil {
			p.running.CloseAdmission()
			return
		}
		active.SetClosedHandler(func(string) { close(p.closed) })
	})
}

func (p *rolePass) await(ctx context.Context) bool {
	if p == nil {
		return true
	}
	drained := p.sub == nil || closedWithin(ctx, p.closed)
	p.running.CloseAdmission()
	return p.running.wait(ctx) && drained
}

func (p *rolePass) take(msg *nats.Msg) {
	if !strings.HasPrefix(msg.Reply, natsgrant.RoleServiceInbox+".") {
		p.logger.Warn(p.name+" ignored: its reply address is not the role service's own", slog.String("reply", msg.Reply))
		return
	}
	conn := p.deps.client.Connection()
	if conn == nil || !conn.AuthRequired() {
		p.turnAway(p, msg, "this listener takes no hand-over now: "+errRolePassUnguarded.Error())
		return
	}
	arrived := p.deps.clk().Now()
	select {
	case p.slots <- struct{}{}:
	default:
		p.turnAway(p, msg, "this listener serves as many hand-overs as it takes at once; try again in a moment")
		return
	}
	admitted := p.running.TryGo(func() {
		defer func() { <-p.slots }()
		p.serve(p, msg, arrived)
	})
	if !admitted {
		<-p.slots
		p.turnAway(p, msg, "this listener is stopping; try again in a moment")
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
