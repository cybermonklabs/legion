package probe

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/net/proxy"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
)

const nativePath = "native"

const (
	codeConnection = "connection"
	codeHubRefuses = "authorization_violation"
	codeSignIn     = "sign_in"
	codeUnanswered = "unanswered"
	codeUnreadable = "unreadable"
)

var errRightsChanged = errors.New("the sign-in gave the session other rights than those of this dial")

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

	signing sync.Mutex
	session *nativeclient.Session
	rights  nativeclient.Rights
	ended   bool

	mu          sync.Mutex
	told        bool
	shown       bool
	missing     time.Time
	state, code string
	over        bool
}

func newNativeSession(id, instance string, client *cipherclient.Client, presence native.Presence, clk clock.Clock, log *slog.Logger, out *output, registry *metrics.Registry) *nativeSession {
	n := &nativeSession{id: id, instance: instance, presence: presence, clock: clk, log: log, out: out, client: client}
	n.option, n.keeper = natscred.Session(client)
	n.series = newNativeSeries(registry, n.missingSince)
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

func nativeDials(urls []string, session string, lookup func(string) (string, bool)) []nativeclient.Dial {
	dials := make([]nativeclient.Dial, len(urls))
	for i, url := range urls {
		config := nativeclient.NATSConfig{Servers: []string{url}, Session: session, Name: pluginName + "-native"}
		if address, set := lookup(natscred.SOCKS5ProxyEnvVar); set {
			through := throughProxy(address)
			config.Resolver, config.Dialer = through, through
		}
		dials[i] = nativeclient.NATS(config)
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
	n.signing.Lock()
	defer n.signing.Unlock()
	switch {
	case n.ended:
		return nil
	case token.PathProblem == cipherclient.PathTryAgain:
		n.pathUnknown()
		return nil
	case token.Path != nativePath || token.PathProblem != "":
		n.notOffered(token)
		return n.give(nativeclient.Rights{})
	}
	authority, err := token.Authority()
	if err != nil {
		return err
	}
	rights, err := nativeclient.NewRights(n.id, authority, n.option)
	if err != nil {
		return err
	}
	n.offered()
	return n.give(rights)
}

func (n *nativeSession) give(rights nativeclient.Rights) (err error) {
	n.rights = rights
	switch {
	case n.session != nil:
		n.session.SetRights(rights)
	case rights.Context != "":
		n.session, err = nativeclient.Start(nativeclient.Config{
			Session: n.id, ClientInstanceID: n.instance, Host: noMail{}, Rights: rights, Dial: n.dial,
			Presence: func() native.Presence { return n.presence }, Clock: n.clock, Log: slog.New(slog.DiscardHandler),
		})
	}
	return err
}

func (n *nativeSession) has(rights nativeclient.Rights) bool {
	n.signing.Lock()
	defer n.signing.Unlock()
	return rights.Context == n.rights.Context && rights.Authority == n.rights.Authority
}

func (n *nativeSession) end() {
	n.signing.Lock()
	session := n.session
	n.ended = true
	n.signing.Unlock()
	n.mu.Lock()
	n.over = true
	n.mu.Unlock()
	if session == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer time.AfterFunc(requestTimeout, cancel).Stop()
	session.End(ctx)
}

type noMail struct{}

func (noMail) Give(context.Context, nativeclient.Item, func(nativeclient.Answer) uint64) error {
	return errors.New("the probe's session on the native path holds no role, so it takes no mail")
}

func (noMail) Tell(nativeclient.Word) {}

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
	if !n.has(rights) {
		return nil, errRightsChanged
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
		return nil, err
	}
	return c, nil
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
		if errors.Is(ctx.Err(), context.Canceled) {
			n.series.heartbeats.Inc(metrics.Other)
			return
		}
		n.series.heartbeats.Inc(NativeUnanswered)
		if errors.Is(err, nativeclient.ErrNoAnswer) {
			n.sayWhileShown(NativeLost, codeUnanswered, "the read service did not answer the heartbeat")
		}
		return
	}
	answer, err := native.DecodeHeartbeatAnswer(raw)
	switch {
	case err == nil && answer.RequestID == h.id && answer.Refusal != nil:
		n.series.heartbeats.Inc(NativeRefused)
		n.sayWhileShown(NativeRefused, string(answer.Refusal.Code), "the read service refuses the heartbeat")
	case err != nil || answer.RequestID != h.id || answer.Presence != native.HeartbeatPresenceStands:
		n.series.heartbeats.Inc(metrics.Other)
		n.sayWhileShown(NativeLost, codeUnreadable, "the read service's answer says neither that the presence stands nor why it does not")
	default:
		n.series.heartbeats.Inc(NativeStands)
		if n.shown && !h.c.broken {
			n.missing = time.Time{}
			n.say(NativeStands, "", "")
		}
	}
}

func (n *nativeSession) offered() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.told && !n.shown {
		n.missing = n.clock.Now()
	}
	n.told, n.shown = true, true
}

func (n *nativeSession) notOffered(token *cipherclient.Token) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.shown || !n.told {
		n.missing = n.clock.Now()
	}
	n.told, n.shown = true, false
	n.say(NativeNotOffered, cmp.Or(token.PathProblem, token.Path), "the broker's answer does not name the native path for this session")
}

func (n *nativeSession) pathUnknown() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.told {
		n.shown = true
		n.say(NativeRefused, cipherclient.PathTryAgain, "the broker cannot tell this session's path now")
	}
}

func (n *nativeSession) signInFailed(err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.state == NativeStands {
		return
	}
	n.shown = n.shown || !n.told
	state, code := failure(codeSignIn, err)
	n.say(state, code, err.Error())
}

func (n *nativeSession) dialFailed(at string, err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	state, code := failure(at, err)
	n.sayWhileShown(state, code, err.Error())
}

func failure(at string, err error) (state, code string) {
	var refused *cipherclient.RefusedError
	switch {
	case errors.As(err, &refused):
		return NativeRefused, refused.Code
	case errors.Is(err, nats.ErrAuthorization):
		return NativeRefused, codeHubRefuses
	}
	return NativeLost, at
}

func (n *nativeSession) disconnected() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.missing.IsZero() {
		n.missing = n.clock.Now()
	}
}

func (n *nativeSession) connectionLost(c *nativeConnection, err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	c.broken = true
	if n.missing.IsZero() {
		n.missing = n.clock.Now()
	}
	n.sayWhileShown(NativeLost, codeConnection, fmt.Sprintf("the connection has ended: %v", err))
}

func (n *nativeSession) missingSince() (since int64, shown bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.shown {
		return 0, false
	}
	if n.missing.IsZero() {
		return 0, true
	}
	return n.missing.Unix(), true
}

func (n *nativeSession) sayWhileShown(state, code, detail string) {
	if n.shown {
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
		l.Since = new(n.missing)
		if code != codeConnection {
			level = slog.LevelWarn
		}
	}
	n.out.write(l)
	n.log.Log(context.Background(), level, "envoy-probe: the session on the native path changed", "session", n.id, "state", state, "code", code, "detail", detail)
}
