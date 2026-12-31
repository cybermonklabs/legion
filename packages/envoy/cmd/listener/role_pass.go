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
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const rolePassMaxInFlight = 64

var errRolePassRefused = errors.New("role pass subscription refused")

type rolePass struct {
	deps     *listenerDeps
	requests *metrics.Counter
	logger   *logging.Logger
	slots    chan struct{}
	running  inflight
	sub      *nats.Subscription
	closed   chan struct{}
	stands   *atomic.Bool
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
	return &rolePass{deps: deps, stands: stands, requests: requests, logger: logger, slots: make(chan struct{}, rolePassMaxInFlight), closed: make(chan struct{})}
}

func startRolePass(deps *listenerDeps, environment func(string) (string, bool), stands *atomic.Bool, requests *metrics.Counter, logger *logging.Logger) *rolePass {
	if reason := takesNoRolePass(deps, environment); reason != "" {
		logger.Info("role pass not subscribed: " + reason)
		return nil
	}
	pass := newRolePass(deps, stands, requests, logger)
	pass.note(pass.subscribe(), true)
	deps.client.AddReconnectHook(func(_ context.Context, conn *nats.Conn) error {
		if err := pass.confirm(conn); err == nil || errors.Is(err, errRolePassRefused) {
			pass.note(err, false)
		}
		return nil
	})
	return pass
}

func (p *rolePass) note(err error, first bool) {
	stands := err == nil
	if changed := p.stands.Swap(stands) != stands; !changed && !first {
		return
	}
	attrs := []slog.Attr{slog.String("subject", native.RolePassSubject), slog.String("queue", native.RolePassQueue)}
	if stands {
		p.logger.Info("role pass subscribed", attrs...)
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
		return "the NATS server asks its clients for no credential, so anyone could publish a hand-over"
	}
	return ""
}

func (p *rolePass) subscribe() error {
	conn := p.deps.client.Connection()
	sub, err := p.deps.client.SubscribeCore(native.RolePassSubject, p.take, native.RolePassQueue)
	if err != nil {
		return err
	}
	sub.SetClosedHandler(func(string) { close(p.closed) })
	p.sub = sub
	return p.confirm(conn)
}

func (p *rolePass) confirm(conn *nats.Conn) error {
	if err := conn.FlushTimeout(bus.RequestTimeout); err != nil {
		return err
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
	if p == nil || p.sub == nil {
		return
	}
	if !p.sub.IsValid() || p.sub.Drain() != nil {
		p.sub = nil
		p.running.CloseAdmission()
	}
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
		p.logger.Warn("role pass ignored: its reply address is not the role service's own", slog.String("reply", msg.Reply))
		return
	}
	arrived := p.deps.clk().Now()
	select {
	case p.slots <- struct{}{}:
	default:
		p.refuse(msg, outcomeRolePassBusy, listenerwire.CodeRolePassBusy, "this listener serves as many role sends as it takes at once; try again in a moment")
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
		p.refuse(msg, outcomeListenerStopping, listenerwire.CodeListenerStopping, "this listener is stopping; try again in a moment")
	}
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

func (p *rolePass) refuse(msg *nats.Msg, outcome requestOutcome, code, message string) {
	answer := &passedAnswer{header: http.Header{"Retry-After": {"1"}}}
	_, record := p.request()
	if pass, err := native.DecodeRolePassRequest(msg.Data); err == nil {
		record.passed(pass)
	}
	record.refuseWith(answer, http.StatusServiceUnavailable, outcome, listenerwire.APIError{Code: code, Error: message})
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
