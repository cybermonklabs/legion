package probe

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/net/proxy"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
)

const (
	codeConnection = "connection"
	codeHubRefuses = "authorization_violation"
	codeNotPrinted = "not_printed"
	codeSignIn     = "sign_in"
	codeUnanswered = "unanswered"
	codeUnreadable = "unreadable"
)

var errRightsChanged = errors.New("the sign-in gave the session other rights than those of this dial")

type pathOffer int

const (
	offerUntold pathOffer = iota
	offerMade
	offerWithheld
)

type nativeSession struct {
	id, instance string
	presence     native.Presence
	clock        clock.Clock
	log          *slog.Logger
	out          *output
	series       *nativeSeries
	client       *cipherclient.Client
	option       nats.Option
	keeper       natscred.Keeper
	dials        []nativeclient.Dial
	server       int
	receives     func(frame)
	listens      func(ctx context.Context)
	topic        string
	roleName     string
	role         nativeclient.Role
	turn         chan struct{}
	ended        chan struct{}

	mu          sync.Mutex
	over        bool
	topicsSaid  string
	roleSaid    string
	trouble     string
	session     *nativeclient.Session
	rights      nativeclient.Rights
	open        *nativeConnection
	offer       pathOffer
	problem     string
	missing     time.Time
	state, code string
}

func (p *Probe) newNativeSession(client *cipherclient.Client, presence native.Presence) *nativeSession {
	id := p.settings.NativeSessionID
	n := &nativeSession{
		id: id, instance: p.instance, presence: presence, clock: p.clock, log: p.log, out: p.out, client: client,
		receives: p.handleFrame, listens: p.receiveFromListener, topic: topicPrefix + id,
		roleName: p.settings.NativeRole, role: nativeRoleOf(p.settings.NativeRole), turn: make(chan struct{}, 1), ended: make(chan struct{}),
	}
	n.option, n.keeper = natscred.Session(client)
	n.series = newNativeSeries(p.registry, n.missingSince)
	return n
}

func nativePresence(getenv func(string) string) native.Presence {
	host, _ := os.Hostname()
	dir, _ := os.Getwd()
	machine := cmp.Or(getenv("ENVOY_MACHINE_ID"), getenv("AGENTBOX_HOST"), host)
	return native.FitPresence(native.Presence{
		Plugin: pluginName, PluginVersion: buildversion.String(), MachineID: machine, Host: machine,
		MachineLabel: strings.TrimSpace(getenv("ENVOY_MACHINE_LABEL")), Dir: dir, Title: sessionTitle,
	})
}

func (p *Probe) nativeServers() ([]string, error) {
	check := func(setting string, urls []string) error {
		if _, err := bus.PrepareDial(pluginName, urls, p.lookup, bus.WithCredential(p.native.option, p.native.keeper)); err != nil {
			return fmt.Errorf("the servers %s names: %w", setting, err)
		}
		return nil
	}
	servers := p.settings.NATSURLs
	if len(p.settings.NativeNATSURLs) != 0 {
		servers = p.settings.NativeNATSURLs
		if err := check(NativeNATSURLsSetting, servers); err != nil {
			return nil, err
		}
	}
	return servers, check(NATSURLsSetting, p.settings.NATSURLs)
}

func nativeDials(urls []string, session string, lookup func(string) (string, bool)) []nativeclient.Dial {
	asListed := []nats.Option{nats.IgnoreDiscoveredServers()}
	if slices.ContainsFunc(urls, natsurl.AsksForTLS) {
		asListed = append(asListed, nats.Secure())
	}
	dials := make([]nativeclient.Dial, len(urls))
	for i, url := range natsurl.Named(urls) {
		config := nativeclient.NATSConfig{Servers: []string{url}, Session: session, Name: pluginName + "-native"}
		if address, set := lookup(natscred.SOCKS5ProxyEnvVar); set {
			through := throughProxy(address)
			config.Resolver, config.Dialer = through, through
		}
		dial := nativeclient.NATS(config)
		dials[i] = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
			rights.NATS = slices.Concat(rights.NATS, asListed)
			return dial(ctx, rights, events)
		}
	}
	return dials
}

type throughProxy string

func (throughProxy) LookupHost(_ context.Context, host string) ([]string, error) {
	return []string{host}, nil
}

func (p throughProxy) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	dialer, err := proxy.SOCKS5("tcp", string(p), nil, nil)
	if err != nil {
		return nil, err
	}
	return dialer.(proxy.ContextDialer).DialContext(ctx, network, address)
}

func (n *nativeSession) run(ctx context.Context, dials []nativeclient.Dial) {
	n.dials = dials
	n.mu.Lock()
	n.missing = n.clock.Now()
	n.mu.Unlock()
	go n.handlesPaths(ctx)
	for ctx.Err() == nil {
		err := n.signIn(ctx)
		if ctx.Err() != nil {
			return
		}
		n.signInFailed(err)
		_ = n.clock.Sleep(ctx, cipherclient.PathAskEvery)
	}
}

func (n *nativeSession) signIn(ctx context.Context) error {
	first, cancel := context.WithTimeout(ctx, tradeTimeout)
	defer cancel()
	token, err := n.client.Token(first)
	if err != nil {
		return err
	}
	if err := n.signedIn(ctx, token); err != nil {
		return err
	}
	return n.client.Run(ctx, n.signedIn)
}

func (n *nativeSession) signedIn(_ context.Context, token *cipherclient.Token) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.over {
		return nil
	}
	defer func() {
		select {
		case n.turn <- struct{}{}:
		default:
		}
	}()
	problem := printed(token.PathProblem)
	news := problem != n.problem
	n.problem = problem
	detail := "the broker names the native path, and a problem that keeps the hub from admitting this session now"
	switch {
	case token.Path == MailPathNative:
		if n.offer == offerWithheld {
			n.missing, n.state = n.clock.Now(), ""
		}
		n.offer = offerMade
	case token.Path != "" || problem == "":
		n.offer = offerWithheld
		n.say(NativeNotOffered, cmp.Or(problem, printed(token.Path)), "the broker's answer does not name the native path for this session")
		n.rights, n.open = nativeclient.Rights{}, nil
		return nil
	default:
		detail = "the broker cannot tell this session's path now"
	}
	if problem != "" && n.open != nil {
		return nil
	}
	if problem != "" && news {
		n.say(NativeRefused, problem, detail)
	}
	if token.Path == "" {
		return nil
	}
	authority, err := token.Authority()
	var rights nativeclient.Rights
	if err == nil {
		rights, err = nativeclient.NewRights(n.id, authority, n.option)
	}
	if err != nil {
		return redact.Masked(err, redact.Description(err.Error()))
	}
	if place := token.PathPlace; place != nil {
		rights.PathChange = new(uint64(*place))
	}
	if !n.has(rights) {
		n.open = nil
	}
	n.rights = rights
	if n.session != nil {
		n.session.SetRights(rights)
	}
	return nil
}

func printed(word string) string {
	if word == "" {
		return ""
	}
	return cmp.Or(redact.Code(word), codeNotPrinted)
}

func (n *nativeSession) has(rights nativeclient.Rights) bool {
	return rights.Context == n.rights.Context && rights.Authority == n.rights.Authority
}

func (n *nativeSession) dial(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
	n.disconnected()
	token, err := n.client.Token(ctx)
	if err == nil {
		err = n.signedIn(ctx, token)
	}
	if err != nil {
		n.dialFailed(codeSignIn, err)
		return nil, err
	}
	if err := n.dialsFor(rights); err != nil {
		return nil, err
	}
	if token.Path == "" {
		return nil, &nativeclient.PathUnknownError{Reason: printed(token.PathProblem)}
	}
	c := &nativeConnection{n: n}
	lost := events.Lost
	events.Lost = func(err error) {
		n.connectionLost(c, err)
		lost(err)
	}
	c.Connection, err = n.dials[n.server](ctx, rights, events)
	if err != nil {
		n.server = (n.server + 1) % len(n.dials)
		n.keeper.Failed(err)
		n.dialFailed(codeConnection, err)
		if token.PathProblem == cipherclient.PathAnotherList && errors.Is(err, nats.ErrAuthorization) {
			return nil, &nativeclient.ListHeldError{Differs: token.ListDiffers}
		}
		return nil, err
	}
	n.opened(c, rights)
	return c, nil
}

func (n *nativeSession) disconnected() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.open = nil
	n.missingFrom(n.clock.Now())
}

func (n *nativeSession) dialsFor(rights nativeclient.Rights) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case n.offer == offerWithheld:
		return nativeclient.ErrOldPath
	case !n.has(rights):
		return errRightsChanged
	}
	return nil
}

func (n *nativeSession) opened(c *nativeConnection, rights nativeclient.Rights) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !c.broken && n.has(rights) {
		n.open = c
	}
}

type nativeConnection struct {
	nativeclient.Connection
	n      *nativeSession
	broken bool
}

func (c *nativeConnection) Send(subject string, header nats.Header, body []byte, id string) (nativeclient.Pending, error) {
	at := c.n.clock.Now()
	pending, err := c.Connection.Send(subject, header, body, id)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(subject, native.CatchupPrefix+native.HeartbeatVerb+".") {
		return pending, nil
	}
	if request, err := native.DecodeHeartbeatRequest(body, c.n.id); err != nil || request.End != "" {
		return pending, nil
	}
	c.n.sent(at)
	return &nativeHeartbeat{Pending: pending, c: c, id: id}, nil
}

type nativeHeartbeat struct {
	nativeclient.Pending
	c  *nativeConnection
	id string
}

func (h *nativeHeartbeat) Answer(ctx context.Context) ([]byte, error) {
	raw, err := h.Pending.Answer(ctx)
	h.c.n.answered(ctx, h, raw, err)
	return raw, err
}

func (n *nativeSession) sent(at time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.missingFrom(at)
}

func (n *nativeSession) missingFrom(at time.Time) {
	if n.missing.IsZero() {
		n.missing = at
	}
}

func (n *nativeSession) answered(ctx context.Context, h *nativeHeartbeat, raw []byte, err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.over {
		return
	}
	if err != nil {
		if !errors.Is(err, nativeclient.ErrNoAnswer) || errors.Is(ctx.Err(), context.Canceled) {
			n.series.heartbeats.Inc(metrics.Other)
			return
		}
		n.series.heartbeats.Inc(NativeUnanswered)
		n.sayWhileOffered(NativeLost, codeUnanswered, "the read service did not answer the heartbeat")
		return
	}
	answer, err := native.DecodeHeartbeatAnswer(raw)
	switch {
	case err == nil && answer.RequestID == h.id && answer.Refusal != nil:
		n.series.heartbeats.Inc(NativeRefused)
		n.sayWhileOffered(NativeRefused, string(answer.Refusal.Code), "the read service refuses the heartbeat")
	case err != nil || answer.RequestID != h.id || answer.Presence != native.HeartbeatPresenceStands:
		n.series.heartbeats.Inc(metrics.Other)
		n.sayWhileOffered(NativeLost, codeUnreadable, "the read service's answer says neither that the presence stands nor why it does not")
	default:
		n.series.heartbeats.Inc(NativeStands)
		if n.open == h.c {
			n.missing = time.Time{}
			n.say(NativeStands, "", "")
		}
	}
}

func (n *nativeSession) signInFailed(err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	state, code := n.failure(codeSignIn, err)
	if n.open == nil {
		n.say(state, code, err.Error())
	}
}

func (n *nativeSession) dialFailed(at string, err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	state, code := n.failure(at, err)
	n.sayWhileOffered(state, code, err.Error())
}

func (n *nativeSession) failure(at string, err error) (state, code string) {
	if at == codeSignIn {
		n.problem = ""
	}
	var refused *cipherclient.RefusedError
	switch {
	case errors.As(err, &refused):
		return NativeRefused, printed(refused.Code)
	case errors.Is(err, nats.ErrAuthorization):
		return NativeRefused, cmp.Or(n.problem, codeHubRefuses)
	}
	return NativeLost, at
}

func (n *nativeSession) connectionLost(c *nativeConnection, err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	c.broken = true
	if n.open == c {
		n.open = nil
	}
	n.missingFrom(n.clock.Now())
	n.sayWhileOffered(NativeLost, codeConnection, fmt.Sprintf("the connection has ended: %v", err))
}

func (n *nativeSession) shown() bool {
	return n.offer == offerMade || n.offer == offerUntold && n.state != ""
}

func (n *nativeSession) missingSince() (since int64, shown bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.shown() {
		return 0, false
	}
	if n.missing.IsZero() {
		return 0, true
	}
	return n.missing.Unix(), true
}

func (n *nativeSession) sayWhileOffered(state, code, detail string) {
	if n.offer == offerMade {
		n.say(state, code, detail)
	}
}

func (n *nativeSession) say(state, code, detail string) {
	if n.over || state == n.state && code == n.code {
		return
	}
	n.state, n.code = state, code
	n.series.changes.Inc(state)
	l := line{Event: "native", Session: n.id, Result: state, Code: code, Detail: detail, At: new(n.clock.Now())}
	level := slog.LevelInfo
	if state == NativeRefused || state == NativeLost {
		if n.shown() {
			l.Since = new(n.missing)
		}
		if code != codeConnection {
			level = slog.LevelWarn
		}
	}
	n.out.write(l)
	n.log.Log(context.Background(), level, "envoy-probe: the session on the native path changed", "session", n.id, "state", state, "code", code, "detail", detail)
}
