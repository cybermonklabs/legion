// Package probe is the envoy probe's logic: a program that holds a test session of its own on the
// native path with nativeclient, as an agent's session with no role, and sends that session a direct
// message every interval through a listener as a second session of its own. It serves on /metrics the
// time of its last accepted send, the send time of its oldest message with no receipt, the count of
// messages with no receipt the receipt bound after their send, a send-to-receipt histogram, and since
// when the read service has not said that the session's presence stands, all on its own clock
// (series.go). native.go holds the session's sign-in, connection and state, and nativemail.go its
// mail. cmd/envoy-probe runs it; README.md there has its settings, its standard output and the
// observation build's control routes, whose operations are control.go's.
package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

const sendRoute = "/v1/messages/send"

const (
	pluginName   = "envoy-probe"
	sessionTitle = "envoy probe"
)

const requestTimeout = 10 * time.Second

const overdueScan = time.Second

const tradeTimeout = 30 * time.Second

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
	settings Settings
	clock    clock.Clock
	lookup   func(string) (string, bool)
	log      *slog.Logger
	out      *output
	registry *metrics.Registry
	series   *series

	run    string
	sender *http.Client
	native *nativeSession
	ctx    context.Context

	mu        sync.Mutex
	paths     [len(paths)]pathState
	paused    bool
	holdPath  [len(paths)]bool
	holdNext  [len(paths)]time.Duration
	nextSend  time.Time
	sendTimer clock.Timer
	nextScan  time.Time
	scanTimer clock.Timer
	stopped   bool
}

// New is a probe of settings. It makes the sender's first trade for a broker session credential and
// returns what refuses it. The session on the native path makes its first trade in Run, so that none
// of its refusals keeps the probe from starting. New dials no hub and serves nothing until Run.
func New(settings Settings, deps Deps) (*Probe, error) {
	sender, err := sessionClient(deps.Getenv, settings.SenderID)
	if err != nil {
		return nil, err
	}
	client, err := tradingClient(deps.Getenv, settings.NativeSessionID, MailPathNative)
	if err != nil {
		return nil, err
	}
	return newProbe(settings, deps, cipherclient.NewTokenTransport(sender, nil), client), nil
}

func newProbe(settings Settings, deps Deps, sender http.RoundTripper, client *cipherclient.Client) *Probe {
	registry := metrics.New()
	log := deps.Log
	if log == nil {
		log = slog.Default()
	}
	p := &Probe{
		settings: settings, clock: deps.Clock, lookup: deps.Lookup, log: log,
		out: &output{w: deps.Stdout}, registry: registry, series: newSeries(registry, deps.Clock),
		run: id.New(), ctx: context.Background(),
		sender: &http.Client{Transport: sender, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	for i := range p.paths {
		p.paths[i].pending = map[uint64]*message{}
	}
	p.native = p.newNativeSession(client, nativePresence(deps.Getenv))
	return p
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
		return nil, fmt.Errorf("%s names no identity, so neither session of the probe has a credential: name the machine identity whose broker tokens both sessions trade", cipherclient.IdentityVar)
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

// Run serves /metrics, starts the session on the native path and sends it a message every interval
// until ctx ends. Then the session says its goodbye, for requestTimeout at most. An address that it
// cannot serve on ends Run with the error, and so does a server of the session's list that bus.Dial
// would refuse, before anything else. What becomes of the session ends nothing here: its state is on
// standard output and in its series.
func (p *Probe) Run(ctx context.Context) error {
	p.ctx = ctx
	servers, err := p.nativeServers()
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

	go p.native.run(ctx, nativeDials(servers, p.native.id, p.lookup))
	p.startSending()
	<-ctx.Done()
	p.stop()
	<-p.native.ended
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
	p.send()
}

func (p *Probe) send() {
	m, text := p.issue(nativeSessionPath)
	ctx, cancel := context.WithTimeout(p.ctx, requestTimeout)
	defer cancel()
	response, err := p.post(ctx, listenerwire.SendRequest{
		MessageBody:   listenerwire.MessageBody{SourceSession: p.settings.SenderID, Message: text, IdempotencyKey: m.id},
		TargetSession: p.settings.NativeSessionID,
	})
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

func (p *Probe) post(ctx context.Context, send listenerwire.SendRequest) (*http.Response, error) {
	raw, err := json.Marshal(send)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.settings.ListenerURL+sendRoute, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	return p.sender.Do(request)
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
	Addr          string     `json:"addr,omitempty"`
	Session       string     `json:"session,omitempty"`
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
