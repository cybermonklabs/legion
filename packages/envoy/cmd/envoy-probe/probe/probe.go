// Package probe is the envoy probe's logic: a program that holds a test session of its own on a
// listener, as a session plugin does, sends that session a direct message and a role message every
// interval as a second session of its own, and serves on /metrics, for each path, the time of its
// last accepted send, the send time of its oldest message with no receipt, the count of messages
// with no receipt the receipt bound after their send, and a send-to-receipt histogram, all on its
// own clock (series.go). Where its settings name one more session, the first session sends that one a
// direct message too. The probe holds it on the mail path that the broker names for it: on the
// listener as the first one, or on the native path with nativeclient, as an agent's session with no
// role, and then serves since when the read service has not said that its presence stands (native.go,
// nativemail.go). Where its settings name servers for it, the probe also tries a new login at each of
// them every LoginInterval and counts what becomes of it (logins.go). cmd/envoy-probe runs it;
// README.md there has its settings, its standard output and the observation build's control routes,
// whose operations are control.go's.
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

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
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

	holder, sender, third *listenerSession
	session               *cipherclient.Client
	native                *nativeSession
	logins                *logins
	ctx                   context.Context

	passes     sync.Mutex
	afterRetry func(delay time.Duration, fire func())

	mu                sync.Mutex
	paths             [len(paths)]pathState
	paused            bool
	holdPath          [len(paths)]bool
	holdNext          [len(paths)]time.Duration
	wantRole, claimed bool
	retries           uint64
	ready             bool
	nextSend          time.Time
	sendTimer         clock.Timer
	nextScan          time.Time
	scanTimer         clock.Timer
	stopped           bool
}

func (p *Probe) served() []string {
	if p.settings.NativeSessionID == "" {
		return paths[:nativeSessionPath]
	}
	return paths[:]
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
		out: &output{w: deps.Stdout}, registry: registry, heartbeat: heartbeat,
		instance: id.New(), epoch: id.New(), run: id.New(), wantRole: true, ctx: context.Background(),
		afterRetry: func(delay time.Duration, fire func()) { deps.Clock.AfterFunc(delay, fire) },
	}
	p.series = newSeries(registry, deps.Clock, p.served())
	for i := range p.paths {
		p.paths[i].pending = map[uint64]*message{}
	}
	p.holder = &listenerSession{id: settings.SessionID, passes: &p.passes, resume: &resumePoint{}}
	p.sender = &listenerSession{id: settings.SenderID, passes: &p.passes}
	if settings.TokenFile != "" {
		reader := natscred.ServiceFile(settings.TokenFile, TokenFileSetting)
		if _, err := reader.Read(); err != nil {
			return nil, err
		}
		client := listenerClient(bearer{reader: reader, base: http.DefaultTransport})
		p.holder.http, p.sender.http = client, client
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
	p.holder.http = listenerClient(cipherclient.NewTokenTransport(holder, nil))
	p.sender.http = listenerClient(cipherclient.NewTokenTransport(sender, nil))
	if settings.NativeSessionID != "" {
		client, err := tradingClient(deps.Getenv, settings.NativeSessionID, MailPathLegacy, MailPathNative)
		if err != nil {
			return nil, err
		}
		p.native = p.newNativeSession(client, nativePresence(deps.Getenv))
		p.third = p.native.onListener(listenerClient(cipherclient.NewTokenTransport(client, nil)))
	}
	if len(settings.LoginNATSURLs)+len(settings.NativeLoginNATSURLs) != 0 {
		p.logins, err = p.newLogins(func(own string, paths ...string) (*cipherclient.Client, error) {
			return tradingClient(deps.Getenv, own, paths...)
		})
		if err != nil {
			return nil, err
		}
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
// error, and so does a server of NativeNATSURLsSetting or of the test logins' two settings that
// bus.Dial would refuse, before anything else. The test logins begin before the first dial of the hub.
// A hub that refuses everybody at once then ends Run before their second round, so none of them counts
// as a repeated failure. The session of NativeSessionSetting runs beside all this from the subscription
// on. On the native path it says its goodbye once ctx ends, for requestTimeout at most; what becomes of
// it ends nothing here.
func (p *Probe) Run(ctx context.Context) error {
	p.ctx = ctx
	nativeServers, err := p.nativeServers()
	if err != nil {
		return err
	}
	if err := p.loginServersAllowed(); err != nil {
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

	if p.logins != nil {
		go p.logins.run(ctx)
	}
	var options []bus.DialOption
	if p.session != nil {
		option, keeper := natscred.Session(p.session)
		options = append(options, bus.WithCredential(option, keeper))
	}
	conn, err := p.dialListenersHub(ctx, p.holder, options...)
	if ctx.Err() != nil {
		if err == nil {
			conn.Close()
		}
		return nil
	}
	if err != nil {
		return err
	}
	defer conn.Close()

	if p.native != nil {
		go p.native.run(ctx, nativeDials(nativeServers, p.native.id, p.lookup))
	}
	p.registerAll(ctx)
	go p.keepRegistered(ctx)
	p.startSending()
	<-ctx.Done()
	p.stop()
	if p.native != nil {
		<-p.native.ended
	}
	return nil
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
	holder := p.registerSession(ctx, p.holder)
	p.registerSession(ctx, p.sender)
	if holder {
		p.readBackClaim(ctx)
		p.claimOwed(ctx)
	}
	p.sayReady()
}

func (p *Probe) retryPass(ctx context.Context, s *listenerSession, n uint64) {
	s.passes.Lock()
	defer s.passes.Unlock()
	p.mu.Lock()
	pending := s.retry == n && ctx.Err() == nil
	if pending {
		s.retry = 0
	}
	p.mu.Unlock()
	if !pending {
		return
	}
	if p.registerSession(ctx, s) && s == p.holder {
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
		p.log.Warn("envoy-probe: the role claim did not land; "+p.armRetry(ctx, p.holder, "claiming"), "role", p.settings.Role,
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
		response, err = p.holder.http.Do(request)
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
	if !p.ready && p.holder.landed && p.sender.landed && p.claimed {
		p.ready = true
		p.out.write(line{Event: "ready", Session: p.settings.SessionID, Sender: p.settings.SenderID, Role: p.settings.Role})
	}
}

func (p *Probe) claimRole(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	response, err := p.post(ctx, p.holder.http, roleSetRoute, listenerwire.RoleSetRequest{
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
	response, err := p.post(ctx, p.holder.http, unsubscribeRoute, listenerwire.UnsubscribeRequest{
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
	for path := range p.served() {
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
	switch path {
	case directPath:
		response, err = p.post(ctx, p.sender.http, sendRoute, listenerwire.SendRequest{MessageBody: body, TargetSession: p.settings.SessionID})
	case rolePath:
		response, err = p.post(ctx, p.sender.http, publishRoute, listenerwire.PublishRequest{MessageBody: body, Topic: contracts.RoleTopicPrefix + p.settings.Role})
	case nativeSessionPath:
		body.SourceSession = p.settings.SessionID
		response, err = p.post(ctx, p.holder.http, sendRoute, listenerwire.SendRequest{MessageBody: body, TargetSession: p.settings.NativeSessionID})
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

var errUnknownPath = errors.New("the probe's paths are " + strings.Join(paths[:], ", "))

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
	Kind          string     `json:"kind,omitempty"`
	Addr          string     `json:"addr,omitempty"`
	Session       string     `json:"session,omitempty"`
	Sender        string     `json:"sender,omitempty"`
	Role          string     `json:"role,omitempty"`
	Path          string     `json:"path,omitempty"`
	MailPath      string     `json:"mail_path,omitempty"`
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
	Topics        []string   `json:"topics,omitempty"`
	Code          string     `json:"code,omitempty"`
	Since         *time.Time `json:"since,omitempty"`
	Until         *time.Time `json:"until,omitempty"`
	Project       string     `json:"project,omitempty"`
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
