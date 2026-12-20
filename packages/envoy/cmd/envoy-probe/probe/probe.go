// Package probe is the envoy probe's logic: a program that holds a test session of its own on a
// listener, as a session plugin does, sends that session a direct message and a role message every
// interval as a second session of its own, and serves on /metrics, for each path, the time of its
// last accepted send, the send time of its oldest message with no receipt, the count of messages
// with no receipt the receipt bound after their send, and a send-to-receipt histogram, all on its
// own clock (series.go). cmd/envoy-probe runs it; README.md there has its settings, its standard
// output and the observation build's control routes, whose operations are control.go's.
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
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
)

// The listener routes the probe calls (listenerwire's bodies); roleRoute is followed by the role.
const (
	subscribeRoute   = "/v1/interests/subscribe"
	unsubscribeRoute = "/v1/interests/unsubscribe"
	roleSetRoute     = "/v1/roles/set"
	roleRoute        = "/v1/roles/"
	sendRoute        = "/v1/messages/send"
	publishRoute     = "/v1/messages/publish"
)

// requestTimeout bounds each call the probe makes to the listener, on the real clock: a send that
// does not answer within it is failed, and the next interval's send is made all the same.
const requestTimeout = 10 * time.Second

// overdueScan is how often the probe scans its awaited messages for one that has reached the
// receipt bound, on its own clock (scanOverdue).
const overdueScan = time.Second

// tradeTimeout bounds each session's first trade at the broker, on the real clock: a probe whose
// broker never answers exits rather than serve series of sends it cannot make.
const tradeTimeout = 30 * time.Second

// heartbeatBuild is the interval at which both sessions register again, as time.ParseDuration
// reads it: empty for contracts.SessionHeartbeat, a session plugin's own, unless a test build sets
// another with -ldflags "-X github.com/sjawhar/envoy/cmd/envoy-probe/probe.heartbeatBuild=<d>",
// so a test sees registrations go on while the probe's clock stands still. It runs on the real
// clock in every build.
var heartbeatBuild = ""

// retryMin and retryMax bound the delay after which a session whose registration did not land
// registers again, and the holder whose role claim did not land claims again, on top of the
// heartbeat: a session plugin's own window
// (HEARTBEAT_RETRY_MIN_MS and HEARTBEAT_RETRY_MAX_MS in packages/envoy-client/src/envoy-settings.ts),
// so a probe whose first registrations or claim a starting listener refuses holds its role as soon
// as a session would, not a whole heartbeat later.
const (
	retryMin = 20 * time.Second
	retryMax = 40 * time.Second
)

// retryDelay is one retry's delay, drawn fresh for each: uniform, to the millisecond, between
// retryMin and retryMax inclusive, as envoy-client's heartbeatRetryDelayMs draws it.
func retryDelay() time.Duration {
	return retryMin + time.Duration(rand.Int64N(int64((retryMax-retryMin)/time.Millisecond)+1))*time.Millisecond
}

// Deps is what the probe takes from the program that runs it.
type Deps struct {
	// Clock is the probe's clock: its sends, its overdue scans, its receipts' ages and the window
	// of its maximum gauge run on it. The normal build hands it clock.Real; the registrations, the
	// broker's proofs and every network deadline run on the real clock whatever it is.
	Clock clock.Clock
	// Getenv reads a broker session credential's settings (internal/cipherclient), and Lookup is
	// the environment bus.Dial reads the hub's reach, proxy and NATS credential from.
	Getenv func(string) string
	Lookup func(string) (string, bool)
	// Stdout takes the probe's JSON lines (line); Log its log.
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

	// instance is this process's client instance id, which both sessions' registrations and the
	// role claim carry; epoch the delivery epoch of its NATS connection; run the first part of the
	// id of every message this process sends, so a frame of another run is told from its own.
	instance, epoch, run string

	// holderHTTP presents the session's credential, senderHTTP the sender's: one bearer from the
	// token file for both, or each session's own broker token.
	holderHTTP, senderHTTP *http.Client
	// session is the session's broker client, whose credential its NATS connection presents, nil
	// with a token file.
	session *cipherclient.Client
	// ctx is what the sends and the control's calls run under: Run's context once it runs.
	ctx context.Context

	// passes serializes the start's, each heartbeat's and each retry's registration pass with
	// ReleaseRole and ClaimRole, so an earlier claim cannot land after a successful release.
	// Each operation holds it across its state changes and listener calls, and takes it before
	// mu. No operation holds mu across a listener call.
	passes sync.Mutex
	// afterRetry arms a session's retry: it calls fire once delay has passed on the real clock,
	// which the probe's clock never drives. It is time.AfterFunc's, unless a test captures each
	// retry to fire it itself.
	afterRetry func(delay time.Duration, fire func())

	mu sync.Mutex
	// paths is each path's messages, by index of paths.
	paths [len(paths)]pathState
	// paused stops the sends (PauseSends); holdPath holds a path's frames (HoldPaths); holdNext,
	// when positive, holds the path's next receipt to that age (HoldNextReceipt).
	paused   bool
	holdPath [len(paths)]bool
	holdNext [len(paths)]time.Duration
	// wantRole is whether the session is to hold its role, which ReleaseRole clears and ClaimRole
	// sets; claimed whether its claim landed since, and no read-back of it (readBackClaim) has
	// found that the listener lost it.
	wantRole, claimed bool
	// holderRegistration and senderRegistration are what each session's registrations have
	// reached; retries counts the retries armed, which names each; ready is written once, with the
	// line that says so.
	holderRegistration, senderRegistration registration
	retries                                uint64
	ready                                  bool
	// resume is the session's resume point, which its registration carries.
	resume resumePoint
	// nextSend is the probe-clock moment of the next send, which sendTimer is armed for, and
	// nextScan that of the next overdue scan, which scanTimer is armed for; stopped says Run has
	// ended, so no timer is armed again.
	nextSend  time.Time
	sendTimer clock.Timer
	nextScan  time.Time
	scanTimer clock.Timer
	stopped   bool
}

// registration is what a session's registrations have reached, which the probe's mu guards.
type registration struct {
	// landed says whether the session's last registration landed.
	landed bool
	// retry names the session's pending retry, 0 when none is pending, which a registration of the
	// session that did not land arms, or a role claim of the holder that did not land (armRetry): a
	// retry registers the session only while it is still the pending one, so a registration that
	// lands first drops it.
	retry uint64
}

// New is a probe of settings: it registers its series and readies each session's credential, the
// token file's bearer or, with none, a broker session credential traded for each session, whose
// first trade it makes here. It dials nothing and serves nothing until Run.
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
		afterRetry: func(delay time.Duration, fire func()) { time.AfterFunc(delay, fire) },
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
	return p, nil
}

// listenerClient is the client a session calls the listener's API through, presenting its
// credential through transport. It follows no redirect: the listener's own answer is the answer,
// so a send a redirect would carry to another route is never counted accepted on that route's
// word, and the session's credential goes to no other URL.
func listenerClient(transport http.RoundTripper) *http.Client {
	return &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// sessionClient is the broker client of session own: this machine's identity (cipherclient's
// variables) traded under a key made for this run, for the session the trade names, own winning
// over AGENT_SECRETS_SESSION (cipherclient.TradeSession), its first token traded before it is
// answered. Its proofs are signed on the real clock.
func sessionClient(getenv func(string) string, own string) (*cipherclient.Client, error) {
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
	session := cipherclient.TradeSession(getenv, own)
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(getenv(cipherclient.BrokerURLVar)), Key: key, Subject: subject, Session: session,
		Projects: projects, NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(),
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), tradeTimeout)
	defer cancel()
	if _, err := client.Token(ctx); err != nil {
		return nil, fmt.Errorf("trade for session %s: %w", session, err)
	}
	return client, nil
}

// bearer presents the token file's bearer on every request it carries, read again for each, so a
// rotated file is presented from the next request on.
type bearer struct {
	reader natscred.TokenReader
	base   http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	token, err := b.reader.Read()
	if err != nil {
		// A RoundTripper closes the body it is given, whether it sends the request or not.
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
// registers again 20 to 40 s later, on the real clock and on top of the heartbeat, and again after
// each retry that does not land, until one lands; a claim the listener refuses or does not answer
// is made again the same way, at the session's retry, until one lands. Once ctx ends no retry
// registers or claims. A hub it cannot dial or an address it cannot serve on ends it with the
// error.
func (p *Probe) Run(ctx context.Context) error {
	p.ctx = ctx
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
	conn, err := bus.Dial("envoy-probe", p.settings.NATSURLs, p.lookup, options...)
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

	p.registerAll(ctx)
	go p.keepRegistered(ctx)
	p.startSending()
	<-ctx.Done()
	p.stop()
	return nil
}

// keepRegistered registers both sessions again every heartbeat, on the real clock, so a probe
// clock a test holds still never lets them lapse, until ctx ends. The heartbeat keeps its plain
// interval throughout: a session's retries (armRetry) come on top of it.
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

// registerAll is the start's pass and each heartbeat's: once no other pass runs, it registers both
// sessions; where the session's registration landed, it reads the role's claim back where one
// landed (readBackClaim) and claims the role where the session is to hold it and holds no claim,
// the one a read-back found lost among them (claimOwed); and it says the probe is ready the first
// time both registrations and the claim have landed. A session whose registration does not land
// registers again at its retry (registerSession), and the holder whose claim does not land
// registers and claims again at its retry (claimOwed).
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

// retryPass is the pass of the retry armed as n for the holder, or for the sender: once no other
// pass runs, while n is still the session's pending retry and ctx has not ended, it registers that
// session alone, claims the role, for the holder, where the claim is still owed (claimOwed), and
// says the probe is ready the first time both sessions and the claim have landed. It reads no
// claim back: the heartbeat does.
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

// claimOwed claims the role where the session is to hold it and holds no claim, none having
// landed yet or a read-back having found the listener lost it (readBackClaim); a pass calls it
// once the session's registration landed. A claim the listener refuses or does not answer arms the
// session's retry unless one is pending (armRetry), as a registration that does not land does, so
// the claim is made again 20 to 40 s later, and again after each retry whose claim does not land,
// until one lands; its warning says when.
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

// readBackClaim reads the role's claim back from the listener (GET /v1/roles/<role>), as a
// session plugin reads its own at each heartbeat, where the session is to hold the role and its
// claim landed: a registration renews a claim the listener holds but makes none, and the listener
// loses one when it reaps the session's record past the gone horizon, or when the claim is
// released or taken. A claim naming the session and this process's client instance, or no
// process, with no hand-back mark, is the probe's own, as envoy-client's roleHeldBy reads it, and
// is left alone. A 404, or a claim that is not the probe's own, clears claimed, with a warning
// naming the role and its previous holder, so claimOwed, which the pass calls next, claims at
// once. A read that fails otherwise keeps claimed, with a warning, and the next heartbeat reads
// again. It reads nothing while the session is not to hold the role.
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
		// The 404 names a lapsed holder whose claim still stands (listenerwire.RoleRefusal).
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

// sayReady writes the ready line the first time both sessions' registrations and the role claim
// have landed.
func (p *Probe) sayReady() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.ready && p.holderRegistration.landed && p.senderRegistration.landed && p.claimed {
		p.ready = true
		p.out.write(line{Event: "ready", Session: p.settings.SessionID, Sender: p.settings.SenderID, Role: p.settings.Role})
	}
}

// registerSession registers the holder, when holder is set, or the sender, in consumer delivery,
// carrying the holder's resume point, and keeps what the answer says of the holder's consumer. A
// registration that lands drops the session's pending retry. One the listener refuses or does not
// answer, or whose answer cannot be read, arms the session's retry unless one is pending
// (notLanded), from whichever pass made it, so the session registers again until a registration
// of it lands; its warning says when. It reports whether the registration landed.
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
		SessionID: sessionID, Topics: []string{}, Capabilities: []string{}, Title: "envoy probe",
		Plugin: "envoy-probe", PluginVersion: buildversion.String(), ClientInstanceID: p.instance, Delivery: delivery,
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

// notLanded keeps that the registration of the holder, when holder is set, or of the sender did
// not land, and arms the session's retry (armRetry). It answers what follows, for the failure's
// warning.
func (p *Probe) notLanded(ctx context.Context, holder bool) string {
	p.mu.Lock()
	p.registrationOf(holder).landed = false
	p.mu.Unlock()
	return p.armRetry(ctx, holder, "registering")
}

// armRetry arms the retry of the holder, when holder is set, or of the sender, a fresh retryDelay
// on the real clock (afterRetry), unless one is pending or ctx has ended: a registration of the
// session that did not land arms it (notLanded), and so does a role claim of the holder that did
// not land (claimOwed), so the two share the session's one pending retry, whose pass registers the
// session and claims where the claim is still owed (retryPass). It answers what follows, for the
// failure's warning, after doing, "registering" or "claiming".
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

// registrationOf is the registration state of the holder, when holder is set, or of the sender;
// the caller holds mu.
func (p *Probe) registrationOf(holder bool) *registration {
	if holder {
		return &p.holderRegistration
	}
	return &p.senderRegistration
}

// claimRole claims the role for the session, as its client instance.
func (p *Probe) claimRole(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	response, err := p.post(ctx, p.holderHTTP, roleSetRoute, listenerwire.LegacyRoleSetHTTPRequest{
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

// releaseRole hands the role's topic back for the session, as the client instance its claim
// names, which frees the claim.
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

// startSending arms the first send one interval from now, and the first overdue scan a second
// from now, on the probe's clock.
func (p *Probe) startSending() {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.clock.Now()
	p.nextSend = now.Add(p.settings.Interval)
	p.sendTimer = p.clock.AfterFunc(p.settings.Interval, p.tick)
	p.nextScan = now.Add(overdueScan)
	p.scanTimer = p.clock.AfterFunc(overdueScan, p.scanOverdue)
}

// stop disarms the probe-clock timers for good.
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

// tick is one interval's sends: it arms the next an interval after this one's moment, on the
// probe's grid, then sends each path at once, unless the sends are paused, and returns once both
// sends were answered.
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

// send makes one send of path as the sender session: a direct message to the session, or a role
// message to the role, carrying the message's id, path and send time, and records what the
// listener answered.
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

// post sends body, a request of listenerwire's, to route on the listener through client, which
// presents the session's credential, and answers the listener's response.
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

// answerTextLimit bounds what a log line quotes of a refusal's body.
const answerTextLimit = 1 << 10

// answerText is the start of response's body, for a log line or a send line naming a refusal.
func answerText(response *http.Response) string {
	text, _ := io.ReadAll(io.LimitReader(response.Body, answerTextLimit))
	return strings.TrimSpace(string(text))
}

// drain reads what is left of response's body and closes it, so its connection serves the next
// request.
func drain(response *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
	_ = response.Body.Close()
}

// errUnknownPath refuses a control's path that is neither direct nor role.
var errUnknownPath = errors.New("the probe's paths are " + PathDirect + " and " + PathRole)

// pathIndex is name's index in paths.
func pathIndex(name string) (int, error) {
	for i, path := range paths {
		if path == name {
			return i, nil
		}
	}
	return 0, fmt.Errorf("no path %q: %w", name, errUnknownPath)
}

// line is one line of the probe's standard output, one JSON object (README.md, "Standard output").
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
}

// output writes the probe's standard output a whole line at a time.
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
