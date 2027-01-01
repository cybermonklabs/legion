// Package probe is the envoy probe's logic: a program that holds a test session of its own on a
// listener, as a session plugin does, sends that session a direct message and a role message every
// interval as a second session of its own, and serves on /metrics, for each path, the time of its
// last accepted send, the send time of its oldest message with no receipt, the count of messages
// with no receipt the receipt bound after their send, and a send-to-receipt histogram, all on its
// own clock (series.go). Where its settings name one more session, it also holds that one on the
// native path with nativeclient, as an agent's session with no role, and serves since when the read
// service has not said that its presence stands (native.go). cmd/envoy-probe runs it; README.md there
// has its settings, its standard output and the observation build's control routes, whose operations
// are control.go's.
package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
)

const (
	subscribeRoute   = "/v1/interests/subscribe"
	unsubscribeRoute = "/v1/interests/unsubscribe"
	roleSetRoute     = "/v1/roles/set"
	roleRoute        = "/v1/roles/"
	sendRoute        = "/v1/messages/send"
	publishRoute     = "/v1/messages/publish"
)

const (
	pluginName   = "envoy-probe"
	sessionTitle = "envoy probe"
)

const requestTimeout = 10 * time.Second

const overdueScan = time.Second

const tradeTimeout = 30 * time.Second

var heartbeatBuild = ""

const (
	retryMin = 20 * time.Second
	retryMax = 40 * time.Second
)

func retryDelay() time.Duration {
	return retryMin + time.Duration(rand.Int64N(int64((retryMax-retryMin)/time.Millisecond)+1))*time.Millisecond
}

// Deps is what the probe takes from the program that runs it.
type Deps struct {
	Clock  clock.Clock
	Getenv func(string) string
	Lookup func(string) (string, bool)
	Stdout io.Writer
	Log    *slog.Logger
}

// Probe is one run of the probe.
type Probe struct {
	settings  Settings
	clock     clock.Clock
	lookup    func(string) (string, bool)
	log       *slog.Logger
	out       *output
	registry  *metrics.Registry
	series    *series
	heartbeat time.Duration

	instance, epoch, run string

	holderHTTP, senderHTTP *http.Client
	session                *cipherclient.Client
	native                 *nativeSession
	ctx                    context.Context

	passes     sync.Mutex
	afterRetry func(delay time.Duration, fire func())

	mu                                     sync.Mutex
	paths                                  [len(paths)]pathState
	paused                                 bool
	holdPath                               [len(paths)]bool
	holdNext                               [len(paths)]time.Duration
	wantRole, claimed                      bool
	holderRegistration, senderRegistration registration
	retries                                uint64
	ready                                  bool
	resume                                 resumePoint
	nextSend                               time.Time
	sendTimer                              clock.Timer
	nextScan                               time.Time
	scanTimer                              clock.Timer
	stopped                                bool
}

type registration struct {
	landed bool
	retry  uint64
}

// New is a probe of settings: it registers its series and readies each session's credential, the
// token file's bearer or, with none, a broker session credential traded for each session, whose
// first trade it makes here. The session on the native path makes its first trade in Run, so that
// none of its refusals keeps the probe from starting. New dials nothing and serves nothing until Run.
func New(settings Settings, deps Deps) (*Probe, error) {
	heartbeat := contracts.SessionHeartbeat
	if heartbeatBuild != "" {
		parsed, err := time.ParseDuration(heartbeatBuild)
		if err != nil || parsed <= 0 {
			return nil, fmt.Errorf("probe: heartbeatBuild=%q is no positive duration", heartbeatBuild)
		}
		heartbeat = parsed
	}
	registry := metrics.New()
	log := deps.Log
	if log == nil {
		log = slog.Default()
	}
	p := &Probe{
		settings: settings, clock: deps.Clock, lookup: deps.Lookup, log: log,
		out: &output{w: deps.Stdout}, registry: registry, series: newSeries(registry, deps.Clock), heartbeat: heartbeat,
		instance: id.New(), epoch: id.New(), run: id.New(), wantRole: true, ctx: context.Background(),
		afterRetry: func(delay time.Duration, fire func()) { deps.Clock.AfterFunc(delay, fire) },
	}
	for i := range p.paths {
		p.paths[i].pending = map[uint64]*message{}
	}
	if settings.TokenFile != "" {
		reader := natscred.ServiceFile(settings.TokenFile, TokenFileSetting)
		if _, err := reader.Read(); err != nil {
			return nil, err
		}
		client := listenerClient(bearer{reader: reader, base: http.DefaultTransport})
		p.holderHTTP, p.senderHTTP = client, client
		return p, nil
	}
	holder, err := sessionClient(deps.Getenv, settings.SessionID)
	if err != nil {
		return nil, err
	}
	sender, err := sessionClient(deps.Getenv, settings.SenderID)
	if err != nil {
		return nil, err
	}
	p.session = holder
	p.holderHTTP = listenerClient(cipherclient.NewTokenTransport(holder, nil))
	p.senderHTTP = listenerClient(cipherclient.NewTokenTransport(sender, nil))
	if settings.NativeSessionID != "" {
		client, err := tradingClient(deps.Getenv, settings.NativeSessionID, nativePath)
		if err != nil {
			return nil, err
		}
		p.native = newNativeSession(settings.NativeSessionID, p.instance, client, nativePresence(deps.Getenv), p.clock, p.log, p.out, registry)
	}
	return p, nil
}

func listenerClient(transport http.RoundTripper) *http.Client {
	return &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func sessionClient(getenv func(string) string, own string) (*cipherclient.Client, error) {
	client, err := tradingClient(getenv, own)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), tradeTimeout)
	defer cancel()
	if _, err := client.Token(ctx); err != nil {
		return nil, fmt.Errorf("trade for session %s: %w", own, err)
	}
	return client, nil
}

func tradingClient(getenv func(string) string, own string, paths ...string) (*cipherclient.Client, error) {
	subject, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return nil, err
	}
	if subject == nil {
		return nil, fmt.Errorf("%s is unset and %s names no identity, so neither session has a credential to present the listener: name a bearer file, or the machine identity whose broker tokens both sessions trade", TokenFileSetting, cipherclient.IdentityVar)
	}
	projects, err := cipherclient.TradeProjects(getenv)
	if err != nil {
		return nil, err
	}
	key, err := proof.NewKey()
	if err != nil {
		return nil, err
	}
	return cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(getenv(cipherclient.BrokerURLVar)), Key: key, Subject: subject, Session: cipherclient.TradeSession(getenv, own),
		Projects: projects, Paths: paths, NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(),
	})
}

type bearer struct {
	reader natscred.TokenReader
	base   http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	token, err := b.reader.Read()
	if err != nil {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, err
	}
	presented := r.Clone(r.Context())
	presented.Header.Set("Authorization", "Bearer "+token)
	return b.base.RoundTrip(presented)
}

// Run serves /metrics, dials the hub and subscribes the session's relay subject, registers both
// sessions and claims the role, then sends each path every interval until ctx ends. The
// registrations go on every heartbeat on the real clock, and a heartbeat that registers the
// session reads its landed claim back and claims the role again at once where the listener lost
// the claim (readBackClaim). A session whose registration the listener refuses or does not answer
// registers again 20 to 40 s later, on top of the heartbeat, and again after
// each retry that does not land, until one lands; a claim the listener refuses or does not answer
// is made again the same way, at the session's retry, until one lands. Once ctx ends no retry
// registers or claims. A hub it cannot dial or an address it cannot serve on ends it with the
// error, and so does a server of NativeNATSURLsSetting that bus.Dial would refuse, before anything
// else. A session on the native path runs beside all this from the subscription on, and says its
// goodbye once ctx ends, for requestTimeout at most; what becomes of it ends nothing here.
func (p *Probe) Run(ctx context.Context) error {
	p.ctx = ctx
	nativeServers, err := p.nativeServers()
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", p.settings.MetricsAddr)
	if err != nil {
		return fmt.Errorf("serve /metrics at %s=%s: %w", MetricsAddrSetting, p.settings.MetricsAddr, err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", p.registry.Handler())
	server := &http.Server{Handler: mux, ReadHeaderTimeout: requestTimeout}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	p.out.write(line{Event: "listening", Server: "metrics", Addr: listener.Addr().String()})

	var options []bus.DialOption
	if p.session != nil {
		option, keeper := natscred.Session(p.session)
		options = append(options, bus.WithCredential(option, keeper))
	}
	conn, err := bus.Dial(pluginName, p.settings.NATSURLs, p.lookup, options...)
	if err != nil {
		return fmt.Errorf("dial the hub %s names: %w", NATSURLsSetting, err)
	}
	defer conn.Close()
	subject := bus.DeliverSubject(p.settings.SessionID)
	if _, err := conn.Subscribe(subject, func(msg *nats.Msg) {
		p.handleFrame(frame{header: msg.Header, data: msg.Data, reply: func(word string) error { return conn.Publish(msg.Reply, []byte(word)) }})
	}); err != nil {
		return fmt.Errorf("subscribe %s: %w", subject, err)
	}
	flushCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	err = conn.FlushWithContext(flushCtx)
	cancel()
	if err != nil {
		return fmt.Errorf("flush the subscription of %s: %w", subject, err)
	}

	if p.native != nil {
		go p.native.run(ctx, nativeDials(nativeServers, p.native.id, p.lookup))
	}
	p.registerAll(ctx)
	go p.keepRegistered(ctx)
	p.startSending()
	<-ctx.Done()
	p.stop()
	if p.native != nil {
		p.native.end()
	}
	return nil
}

func (p *Probe) nativeServers() ([]string, error) {
	if len(p.settings.NativeNATSURLs) == 0 {
		return p.settings.NATSURLs, nil
	}
	if _, err := bus.PrepareDial(pluginName, p.settings.NativeNATSURLs, p.lookup, bus.WithCredential(p.native.option, p.native.keeper)); err != nil {
		return nil, fmt.Errorf("the servers %s names: %w", NativeNATSURLsSetting, err)
	}
	return p.settings.NativeNATSURLs, nil
}

func (p *Probe) keepRegistered(ctx context.Context) {
	ticker := time.NewTicker(p.heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.registerAll(ctx)
		}
	}
}

func (p *Probe) registerAll(ctx context.Context) {
	p.passes.Lock()
	defer p.passes.Unlock()
	holder := p.registerSession(ctx, true)
	p.registerSession(ctx, false)
	if holder {
		p.readBackClaim(ctx)
		p.claimOwed(ctx)
	}
	p.sayReady()
}

func (p *Probe) retryPass(ctx context.Context, holder bool, n uint64) {
	p.passes.Lock()
	defer p.passes.Unlock()
	p.mu.Lock()
	session := p.registrationOf(holder)
	pending := session.retry == n && ctx.Err() == nil
	if pending {
		session.retry = 0
	}
	p.mu.Unlock()
	if !pending {
		return
	}
	if p.registerSession(ctx, holder) && holder {
		p.claimOwed(ctx)
	}
	p.sayReady()
}

func (p *Probe) claimOwed(ctx context.Context) {
	p.mu.Lock()
	owed := p.wantRole && !p.claimed
	p.mu.Unlock()
	if !owed {
		return
	}
	if err := p.claimRole(ctx); err != nil {
		p.log.Warn("envoy-probe: the role claim did not land; "+p.armRetry(ctx, true, "claiming"), "role", p.settings.Role,
			"session", p.settings.SessionID, "error", err)
	}
}

func (p *Probe) readBackClaim(ctx context.Context) {
	p.mu.Lock()
	held := p.wantRole && p.claimed
	p.mu.Unlock()
	if !held {
		return
	}
	const again = "reading it again at the next heartbeat"
	callCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(callCtx, http.MethodGet, p.settings.ListenerURL+roleRoute+p.settings.Role, nil)
	var response *http.Response
	if err == nil {
		response, err = p.holderHTTP.Do(request)
	}
	if err != nil {
		p.log.Warn("envoy-probe: the role claim's read-back was not answered; "+again, "role", p.settings.Role, "error", err)
		return
	}
	defer drain(response)
	var previous string
	switch response.StatusCode {
	case http.StatusOK:
		var holding listenerwire.RoleHolder
		if err := json.NewDecoder(response.Body).Decode(&holding); err != nil {
			p.log.Warn("envoy-probe: the role claim's read-back could not be read; "+again, "role", p.settings.Role, "error", err)
			return
		}
		if holding.Holder == p.settings.SessionID && !holding.HandedBack && (holding.ClientInstanceID == "" || holding.ClientInstanceID == p.instance) {
			return
		}
		previous = holding.Holder
	case http.StatusNotFound:
		var refusal listenerwire.RoleRefusal
		_ = json.NewDecoder(response.Body).Decode(&refusal)
		previous = refusal.Holder
	default:
		p.log.Warn("envoy-probe: the role claim's read-back was refused; "+again, "role", p.settings.Role,
			"status", response.StatusCode, "answer", answerText(response))
		return
	}
	p.mu.Lock()
	p.claimed = false
	p.mu.Unlock()
	p.log.Warn("envoy-probe: the listener lost the role claim; claiming it again", "role", p.settings.Role,
		"session", p.settings.SessionID, "previous_holder", previous)
}

func (p *Probe) sayReady() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.ready && p.holderRegistration.landed && p.senderRegistration.landed && p.claimed {
		p.ready = true
		p.out.write(line{Event: "ready", Session: p.settings.SessionID, Sender: p.settings.SenderID, Role: p.settings.Role})
	}
}

func (p *Probe) registerSession(ctx context.Context, holder bool) bool {
	sessionID, client := p.settings.SenderID, p.senderHTTP
	delivery := &listenerwire.SubscribeDelivery{Consumer: true, Epoch: p.epoch}
	if holder {
		sessionID, client = p.settings.SessionID, p.holderHTTP
		p.mu.Lock()
		delivery.Resume = p.resume.point()
		p.mu.Unlock()
	}
	callCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	response, err := p.post(callCtx, client, subscribeRoute, listenerwire.SubscribeRequest{
		SessionID: sessionID, Topics: []string{}, Capabilities: []string{}, Title: sessionTitle,
		Plugin: pluginName, PluginVersion: buildversion.String(), ClientInstanceID: p.instance, Delivery: delivery,
	})
	if err != nil {
		p.log.Warn("envoy-probe: the registration was not answered; "+p.notLanded(ctx, holder), "session", sessionID, "error", err)
		return false
	}
	defer drain(response)
	if response.StatusCode != http.StatusOK {
		p.log.Warn("envoy-probe: the registration was refused; "+p.notLanded(ctx, holder), "session", sessionID,
			"status", response.StatusCode, "answer", answerText(response))
		return false
	}
	var answer listenerwire.SubscribeResponse
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		p.log.Warn("envoy-probe: the registration's answer could not be read; "+p.notLanded(ctx, holder), "session", sessionID, "error", err)
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if holder && answer.Delivery != nil {
		p.resume.answered(answer.Delivery.StreamID, answer.Delivery.ConsumerStart)
	}
	*p.registrationOf(holder) = registration{landed: true}
	return true
}

func (p *Probe) notLanded(ctx context.Context, holder bool) string {
	p.mu.Lock()
	p.registrationOf(holder).landed = false
	p.mu.Unlock()
	return p.armRetry(ctx, holder, "registering")
}

func (p *Probe) armRetry(ctx context.Context, holder bool, doing string) string {
	p.mu.Lock()
	session := p.registrationOf(holder)
	stopping, pending := ctx.Err() != nil, session.retry != 0
	var n uint64
	if !stopping && !pending {
		p.retries++
		n, session.retry = p.retries, p.retries
	}
	p.mu.Unlock()
	switch {
	case stopping:
		return doing + " it no more, as the probe stops"
	case pending:
		return doing + " again at its pending retry"
	}
	delay := retryDelay()
	p.afterRetry(delay, func() { p.retryPass(ctx, holder, n) })
	return doing + " again in " + delay.String()
}

func (p *Probe) registrationOf(holder bool) *registration {
	if holder {
		return &p.holderRegistration
	}
	return &p.senderRegistration
}

func (p *Probe) claimRole(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	response, err := p.post(ctx, p.holderHTTP, roleSetRoute, listenerwire.RoleSetRequest{
		SessionID: p.settings.SessionID, Role: p.settings.Role, ClientInstanceID: p.instance,
	})
	if err != nil {
		return err
	}
	defer drain(response)
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("the listener answered %d: %s", response.StatusCode, answerText(response))
	}
	p.mu.Lock()
	p.claimed = true
	p.mu.Unlock()
	return nil
}

func (p *Probe) releaseRole(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	response, err := p.post(ctx, p.holderHTTP, unsubscribeRoute, listenerwire.UnsubscribeRequest{
		SessionID: p.settings.SessionID, Topics: []string{contracts.RoleTopicPrefix + p.settings.Role}, ClientInstanceID: p.instance,
	})
	if err != nil {
		return err
	}
	defer drain(response)
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("the listener answered %d: %s", response.StatusCode, answerText(response))
	}
	return nil
}

func (p *Probe) startSending() {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.clock.Now()
	p.nextSend = now.Add(p.settings.Interval)
	p.sendTimer = p.clock.AfterFunc(p.settings.Interval, p.tick)
	p.nextScan = now.Add(overdueScan)
	p.scanTimer = p.clock.AfterFunc(overdueScan, p.scanOverdue)
}

func (p *Probe) stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopped = true
	if p.sendTimer != nil {
		p.sendTimer.Stop()
	}
	if p.scanTimer != nil {
		p.scanTimer.Stop()
	}
}

func (p *Probe) tick() {
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return
	}
	p.nextSend = p.nextSend.Add(p.settings.Interval)
	p.sendTimer.ResetAt(p.nextSend)
	paused := p.paused
	p.mu.Unlock()
	if paused {
		return
	}
	var sends sync.WaitGroup
	for path := range paths {
		sends.Go(func() { p.send(path) })
	}
	sends.Wait()
}

func (p *Probe) send(path int) {
	m, text := p.issue(path)
	ctx, cancel := context.WithTimeout(p.ctx, requestTimeout)
	defer cancel()
	body := listenerwire.MessageBody{SourceSession: p.settings.SenderID, Message: text, IdempotencyKey: m.id}
	var response *http.Response
	var err error
	if path == directPath {
		response, err = p.post(ctx, p.senderHTTP, sendRoute, listenerwire.SendRequest{MessageBody: body, TargetSession: p.settings.SessionID})
	} else {
		response, err = p.post(ctx, p.senderHTTP, publishRoute, listenerwire.PublishRequest{MessageBody: body, Topic: contracts.RoleTopicPrefix + p.settings.Role})
	}
	result, status, detail := ResultFailed, 0, ""
	switch {
	case err != nil:
		detail = err.Error()
	case response.StatusCode >= 200 && response.StatusCode < 300:
		result, status = ResultAccepted, response.StatusCode
		drain(response)
	default:
		status, detail = response.StatusCode, answerText(response)
		if status >= 400 && status < 500 {
			result = ResultRefused
		}
		drain(response)
	}
	p.answered(m, result, status, detail)
}

func (p *Probe) post(ctx context.Context, client *http.Client, route string, body any) (*http.Response, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.settings.ListenerURL+route, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	return client.Do(request)
}

const answerTextLimit = 1 << 10

func answerText(response *http.Response) string {
	text, _ := io.ReadAll(io.LimitReader(response.Body, answerTextLimit))
	return strings.TrimSpace(string(text))
}

func drain(response *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
	_ = response.Body.Close()
}

var errUnknownPath = errors.New("the probe's paths are " + PathDirect + " and " + PathRole)

func pathIndex(name string) (int, error) {
	for i, path := range paths {
		if path == name {
			return i, nil
		}
	}
	return 0, fmt.Errorf("no path %q: %w", name, errUnknownPath)
}

type line struct {
	Event         string     `json:"event"`
	Server        string     `json:"server,omitempty"`
	Addr          string     `json:"addr,omitempty"`
	Session       string     `json:"session,omitempty"`
	Sender        string     `json:"sender,omitempty"`
	Role          string     `json:"role,omitempty"`
	Path          string     `json:"path,omitempty"`
	ID            string     `json:"id,omitempty"`
	Result        string     `json:"result,omitempty"`
	Status        int        `json:"status,omitempty"`
	Detail        string     `json:"detail,omitempty"`
	SentAt        *time.Time `json:"sent_at,omitempty"`
	At            *time.Time `json:"at,omitempty"`
	Seconds       *float64   `json:"seconds,omitempty"`
	Overdue       bool       `json:"overdue,omitempty"`
	Copies        int        `json:"copies,omitempty"`
	SourceSession string     `json:"source_session,omitempty"`
	Topic         string     `json:"topic,omitempty"`
	Code          string     `json:"code,omitempty"`
	Since         *time.Time `json:"since,omitempty"`
}

type output struct {
	mu sync.Mutex
	w  io.Writer
}

func (o *output) write(l line) {
	raw, err := json.Marshal(l)
	if err != nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	_, _ = o.w.Write(append(raw, '\n'))
}

// ControlListening writes the line that names the observation build's control server's bound
// address.
func (p *Probe) ControlListening(addr string) {
	p.out.write(line{Event: "listening", Server: "control", Addr: addr})
}
