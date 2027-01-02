package beside

import (
	"cmp"
	"context"
	"errors"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
	"golang.org/x/net/proxy"
)

const (
	tendEvery  = time.Minute
	stopWait   = 4 * time.Second
	switchWait = 5 * time.Second
)

var errOtherRights = errors.New("the session's login says something new of what it may see")

var nativeTimes nativeclient.Times

type nativeSide struct {
	l       *link
	p       *paths
	stop    context.CancelFunc
	dials   []nativeclient.Dial
	server  int
	session *nativeclient.Session
	ready   chan struct{}
	over    chan struct{}
	ends    sync.Once
	saves   sync.WaitGroup
	views   sync.WaitGroup
	viewed  *nats.Conn

	saving sync.Mutex

	mu       sync.Mutex
	up       *nativeUp
	trouble  error
	leaving  bool
	queue    []*given
	open     []*given
	more     chan struct{}
	sources  map[nativeclient.Role]*source
	saved    chan struct{}
	asking   []string
	claimed  string
	again    time.Time
	dropping map[string]bool
	taking   *taking

	since  time.Time
	forced string
	unheld bool
}

type nativeUp struct{ lost bool }

func (p *paths) joinNative(ctx context.Context, rights nativeclient.Rights) (*nativeSide, error) {
	l := p.l
	mail, err := l.mailAtStart()
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(ctx)
	program, lookup := programName, environment
	if l.terminal != nil {
		program = "agent-host-native"
		if l.terminal.cfg.Lookup != nil {
			lookup = l.terminal.cfg.Lookup
		}
	}
	n := &nativeSide{
		l: l, p: p, stop: stop, dials: nativeDials(l.NativeNATSURLs, l.session, program, lookup), ready: make(chan struct{}), over: make(chan struct{}),
		more: make(chan struct{}, 1), sources: map[nativeclient.Role]*source{}, saved: make(chan struct{}), dropping: map[string]bool{},
	}
	previous := ""
	if len(mail.Replaced) > 0 {
		previous = mail.Replaced[0].Session
	}
	n.session, err = nativeclient.Start(nativeclient.Config{
		Session: l.session, ClientInstanceID: l.wants().Instance, PreviousSession: previous, Host: n, Rights: rights, Dial: n.dial,
		Presence: n.presence, Times: nativeTimes, Log: l.Log, Mail: mail,
	})
	if err != nil {
		stop()
		return nil, err
	}
	if l.terminal != nil {
		l.native.Store(n)
	}
	close(n.ready)
	p.serve(n.session)
	go n.work(ctx)
	go n.tend(ctx)
	if l.Viewed {
		n.offerViews(ctx)
	}
	return n, nil
}

func (n *nativeSide) offerViews(ctx context.Context) {
	conn, err := bus.Dial(programName, n.l.NativeNATSURLs, environment, bus.WithCredential(n.p.login.Credential()),
		bus.WithConnectInBackground(), bus.WithSilentCutDetection(), bus.WithLogger(n.l.Log))
	if err != nil {
		n.l.Log.Error("Dispatch cannot view the agent", "error", err)
		return
	}
	n.viewed = conn
	n.views.Go(func() { n.l.view(ctx, conn) })
}

func nativeDials(urls []string, session, program string, lookup func(string) (string, bool)) []nativeclient.Dial {
	asListed := []nats.Option{nats.IgnoreDiscoveredServers()}
	if slices.ContainsFunc(urls, natsurl.AsksForTLS) {
		asListed = append(asListed, nats.Secure())
	}
	dials := make([]nativeclient.Dial, len(urls))
	for i, url := range natsurl.Named(urls) {
		config := nativeclient.NATSConfig{Servers: []string{url}, Session: session, Name: program}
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

func (n *nativeSide) dial(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
	n.mu.Lock()
	n.up = nil
	n.mu.Unlock()
	up := &nativeUp{}
	lost := events.Lost
	events.Lost = func(err error) {
		n.mu.Lock()
		if up.lost = true; n.up == up {
			n.up, n.trouble = nil, err
		}
		n.mu.Unlock()
		lost(err)
	}
	conn, err := n.connect(ctx, rights, events)
	n.mu.Lock()
	switch {
	case err != nil:
		n.trouble = err
	case !up.lost:
		n.up, n.trouble = up, nil
	}
	n.mu.Unlock()
	if err == nil {
		n.l.reached()
	}
	return conn, err
}

func (n *nativeSide) connect(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
	token, err := n.p.login.Client.Token(ctx)
	if err == nil {
		err = n.p.take(token)
	}
	if err != nil {
		return nil, err
	}
	switch path := pathOf(token); {
	case path == "":
		return nil, &nativeclient.PathUnknownError{Reason: token.PathProblem}
	case path != pathNative:
		return nil, nativeclient.ErrOldPath
	case !n.p.holds(rights):
		return nil, errOtherRights
	}
	conn, err := n.dials[n.server](ctx, rights, events)
	if err == nil {
		return conn, nil
	}
	n.server = (n.server + 1) % len(n.dials)
	n.p.keeper.Failed(err)
	if token.PathProblem == cipherclient.PathAnotherList && errors.Is(err, nats.ErrAuthorization) {
		return nil, &nativeclient.ListHeldError{Differs: token.ListDiffers}
	}
	return nil, err
}

func machine() string {
	host, _ := os.Hostname()
	return cmp.Or(os.Getenv("ENVOY_MACHINE_ID"), os.Getenv("AGENTBOX_HOST"), host)
}

func (n *nativeSide) presence() native.Presence {
	if n.l.terminal != nil {
		return n.l.terminal.presence()
	}
	host, _ := os.Hostname()
	return native.FitPresence(native.Presence{
		Plugin: programName, PluginVersion: n.l.Version, MachineID: machine(), Host: host, MachineLabel: os.Getenv("ENVOY_MACHINE_LABEL"),
		Dir: n.l.Dir, Title: n.l.Title, Capabilities: n.l.capabilities(),
	})
}

func (n *nativeSide) fault() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case n.up != nil:
		return ""
	case n.trouble == nil:
		return errNotConnected.Error()
	}
	return errNotConnected.Error() + " (" + n.trouble.Error() + ")"
}

func (n *nativeSide) heldRoles() []string {
	var held []string
	for _, status := range n.session.Status() {
		if status.Held {
			held = append(held, contracts.RoleClaimKey(status.Role.Project, status.Role.Name))
		}
	}
	return held
}

func (n *nativeSide) tend(ctx context.Context) {
	tick := time.NewTicker(tendEvery)
	defer tick.Stop()
	for {
		n.claim()
		n.drop()
		select {
		case <-ctx.Done():
			return
		case <-n.over:
			return
		case <-n.l.changed:
			select {
			case <-n.over:
				n.l.again()
				return
			default:
			}
		case <-tick.C:
			n.keepTime()
		}
	}
}

func (n *nativeSide) keepTime() {
	at := n.session.MailStatus().ListConfirmedAt
	if !at.After(n.l.wants().Mail[n.l.session].ListConfirmedAt) {
		return
	}
	if err := n.l.changeMail(func(_ *asked, own *ownMail) { own.ListConfirmedAt = at }); err != nil {
		n.l.Log.Error("since when messages can be missing is not on the disk", "error", err)
	}
}

func (n *nativeSide) goes() { n.ends.Do(func() { close(n.over) }) }

func (n *nativeSide) finish(wait time.Duration, takesBack, releases bool) (up bool) {
	n.goes()
	n.p.serve(nil)
	n.mu.Lock()
	n.leaving, up = true, n.up != nil
	for len(n.open) > 0 {
		g := n.open[len(n.open)-1]
		if takesBack {
			n.withdraw(g)
		}
		n.say(g, nativeclient.NotNow)
	}
	n.mu.Unlock()
	if releases {
		for _, status := range n.session.Status() {
			n.session.Release(status.Role)
		}
	}
	ctx, stop := context.WithTimeout(context.Background(), wait)
	defer stop()
	n.session.Stop(ctx)
	n.saves.Wait()
	n.keepTime()
	n.stop()
	return up
}

func (n *nativeSide) closeViews() {
	n.views.Wait()
	if n.viewed != nil {
		n.viewed.Close()
	}
}

func (n *nativeSide) leave() {
	n.finish(switchWait, false, false)
	n.closeViews()
}

func (n *nativeSide) end() {
	n.finish(stopWait, true, false)
	n.closeViews()
}

func (n *nativeSide) giveBack() error {
	up := n.finish(stopWait, true, true)
	if held := n.heldRoles(); len(held) > 0 {
		return errors.New("the session still has the role " + strings.Join(held, ", "))
	}
	if !up {
		return errNotConnected
	}
	return nil
}
