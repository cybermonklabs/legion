// Package audithub is a hub of three nats-server servers in one process, with JetStream and the
// broker's own auth callout, for the audit reader's tests and its harness. Each client connects
// over TCP as a service of Services, by a token the hub signs, or as a static user of Static.
package audithub

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natscallout"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats/calloutinventory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// Servers is how many servers the hub has, the production hub's count.
const Servers = 3

type Settings struct {
	// Dir holds the servers' stores and the callout's seeds.
	Dir string
	// Services are the entries the callout admits, as BROKER_NATS_SERVICES lists them.
	Services []config.NATSService
	// Granted replaces the release's grant of a service, by its name.
	Granted map[string]natsgrant.Permissions
	// Static are the users the hub admits by their keys alone.
	Static []testnats.StaticUser
	// System are the users the hub admits to its system account by their keys alone.
	System []testnats.StaticUser
	// UserLife, where it is set, is how long the callout keeps a user, below its own cap.
	UserLife time.Duration
	// LameDuck and LameDuckGrace are the servers' spans of that mode: a server closes its clients
	// from the grace on, over the rest of the span.
	LameDuck, LameDuckGrace time.Duration
}

// Hub is the servers and their callouts. It holds its six ports from Start to Close, whether or not
// their servers run: an outgoing connection of any process can otherwise take a port that no server
// listens on, and clients keep dialing a stopped server's address.
type Hub struct {
	settings Settings
	host     string
	holds    []int
	clients  []int
	routes   []int
	keys     testnats.CalloutKeys
	secret   []byte
	refused  atomic.Pointer[string]
	refusals atomic.Int64
	callouts []*natscallout.Service
	launched sync.WaitGroup
	closing  sync.Once

	mu      sync.Mutex
	servers []*natsserver.Server
	starts  [Servers]*serverStart
}

type serverStart struct {
	server   string
	returned chan struct{}
	fatal    context.Context
	fail     context.CancelCauseFunc
}

func newServerStart(server string) *serverStart {
	fatal, fail := context.WithCancelCause(context.Background())
	return &serverStart{server: server, returned: make(chan struct{}), fatal: fatal, fail: fail}
}

func (s *serverStart) Fatalf(format string, args ...any) {
	s.fail(fmt.Errorf("%s logged a fatal error: %s", s.server, fmt.Sprintf(format, args...)))
}

func (*serverStart) Noticef(string, ...any) {}
func (*serverStart) Warnf(string, ...any)   {}
func (*serverStart) Errorf(string, ...any)  {}
func (*serverStart) Debugf(string, ...any)  {}
func (*serverStart) Tracef(string, ...any)  {}

// Start starts the hub and returns once its servers have a JetStream leader and the callout serves.
func Start(ctx context.Context, settings Settings) (*Hub, error) {
	h := &Hub{settings: settings, servers: make([]*natsserver.Server, Servers), secret: make([]byte, 32)}
	started := false
	defer func() {
		if !started {
			h.Close()
		}
	}()
	_, _ = rand.Read(h.secret)
	var err error
	if h.keys, err = testnats.MakeCalloutKeys(); err != nil {
		return nil, err
	}
	if err := h.keys.WriteSeeds(settings.Dir); err != nil {
		return nil, err
	}
	address := testport.LoopbackIP()
	h.host = address.String()
	ports := make([]int, 2*Servers)
	for i := range ports {
		hold, port, err := testport.Reserve(&syscall.SockaddrInet4{Addr: [4]byte(address)})
		if err != nil {
			return nil, fmt.Errorf("hold the hub's ports: %w", err)
		}
		h.holds, ports[i] = append(h.holds, hold), port
	}
	h.clients, h.routes = ports[:Servers], ports[Servers:]
	if err := h.StartServers(ctx, 0, 1, 2); err != nil {
		return nil, err
	}
	protected, err := calloutinventory.Of(settings.Services, nil)
	if err != nil {
		return nil, err
	}
	for i := range Servers {
		callout, err := natscallout.StartDeciding(ctx, natscallout.Settings{
			URLs: h.URLs(i), Services: settings.Services, Protected: protected,
			SeedFile: filepath.Join(settings.Dir, "service.seed"), IssuerSeedFile: filepath.Join(settings.Dir, "issuer.seed"),
			XKeySeedFile: filepath.Join(settings.Dir, "xkey.seed"),
		}, natscallout.Deps{
			ServiceToken: h.verify, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Introspect: func(context.Context, string) (oauthwire.Introspection, error) {
				return oauthwire.Introspection{}, errors.New("the audit test hub does not support session logins")
			},
		}, h.decide)
		if err != nil {
			return nil, err
		}
		h.callouts = append(h.callouts, callout)
		if err := callout.Ready(ctx); err != nil {
			return nil, err
		}
	}
	started = true
	return h, nil
}

// MemoryDir is a directory of t's own on a memory filesystem, for Settings.Dir. nats-server syncs the
// Raft state of each replicated stream to its store, so on a slow disk a test that makes many of them
// waits for the disk.
func MemoryDir(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("/dev/shm", "audithub-")
	if err != nil {
		t.Fatalf("audithub: make a directory on the memory filesystem: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("audithub: remove %s: %v", dir, err)
		}
	})
	return dir
}

// Close ends the hub: it stops the callouts and the servers, and releases the hub's ports once every
// server the hub ever started has stopped. A further Close does nothing. No StartServers may run
// beside it.
func (h *Hub) Close() {
	h.closing.Do(func() {
		for _, callout := range h.callouts {
			callout.Close()
		}
		h.StopServers(0, 1, 2)
		h.launched.Wait()
		for _, hold := range h.holds {
			_ = syscall.Close(hold)
		}
	})
}

func Name(i int) string { return "n" + strconv.Itoa(i+1) }

func (h *Hub) url(i int) string {
	return "nats://" + net.JoinHostPort(h.host, strconv.Itoa(h.clients[i]))
}

// URLs are the servers' URLs, that of server first before the others.
func (h *Hub) URLs(first int) []string {
	urls := make([]string, Servers)
	for i := range urls {
		urls[i] = h.url((first + i) % Servers)
	}
	return urls
}

func (h *Hub) config(i int) string {
	var routes []string
	for _, port := range h.routes {
		routes = append(routes, strconv.Quote("nats-route://"+net.JoinHostPort(h.host, strconv.Itoa(port))))
	}
	ready := testnats.StaticUser{NKey: StaticPublic(readyUser), Publish: []string{userInfoSubject}, Subscribe: []string{readyInbox + ".>"}}
	return fmt.Sprintf(`server_name: %q
jetstream { store_dir: %q }
cluster {
  name: "audit-hub"
  listen: %q
  no_advertise: true
  routes: [ %s ]
}
%s`, Name(i), filepath.Join(h.settings.Dir, Name(i)), net.JoinHostPort(h.host, strconv.Itoa(h.routes[i])),
		strings.Join(routes, ", "), testnats.CalloutAuthorization(h.keys, append(slices.Clone(h.settings.Static), ready)...))
}

// StartServers starts the servers of the indexes in which, together, and waits for the clients,
// route pools, reply interests and JetStream leader that the hub's requests need. Being current
// with Raft does not establish the leader's statistics-backed view of its running peers. A fatal
// error that a running server logs ends the wait and is returned, even where the hub looks ready.
func (h *Hub) StartServers(ctx context.Context, which ...int) error {
	poolSize := natsserver.DEFAULT_ROUTE_POOL_SIZE
	for _, i := range which {
		path := filepath.Join(h.settings.Dir, Name(i)+".conf")
		if err := os.WriteFile(path, []byte(h.config(i)), 0o600); err != nil {
			return err
		}
		options, err := natsserver.ProcessConfigFile(path)
		if err != nil {
			return fmt.Errorf("read the configuration of %s: %w", Name(i), err)
		}
		options.Host, options.Port, options.NoSigs = h.host, h.clients[i], true
		options.LameDuckDuration, options.LameDuckGracePeriod = h.settings.LameDuck, h.settings.LameDuckGrace
		h.admitSystem(options)
		server, err := natsserver.NewServer(options)
		if err != nil {
			return fmt.Errorf("make %s: %w", Name(i), err)
		}
		poolSize = options.Cluster.PoolSize
		start := newServerStart(server.Name())
		server.SetLoggerV2(start, false, false, false)
		h.mu.Lock()
		h.servers[i], h.starts[i] = server, start
		h.mu.Unlock()
		h.launched.Go(func() {
			server.Start()
			close(start.returned)
			server.WaitForShutdown()
		})
	}
	return h.awaitServing(ctx, poolSize, which)
}

// AwaitReady waits for the running servers' routes, reply interests and current JetStream leader. It
// returns a running server's fatal error as StartServers does.
func (h *Hub) AwaitReady(ctx context.Context) error {
	return h.awaitServing(ctx, natsserver.DEFAULT_ROUTE_POOL_SIZE, nil)
}

func (h *Hub) awaitServing(ctx context.Context, poolSize int, which []int) error {
	waiting, cancel := context.WithCancel(ctx)
	defer cancel()
	h.mu.Lock()
	starts := h.starts
	h.mu.Unlock()
	for _, start := range starts {
		if start != nil {
			defer context.AfterFunc(start.fatal, cancel)()
		}
	}
	err := h.awaitReady(waiting, poolSize, which)
	for _, start := range starts {
		if start != nil {
			if fatal := context.Cause(start.fatal); fatal != nil {
				err = errors.Join(err, fatal)
			}
		}
	}
	return err
}

func (h *Hub) awaitReady(ctx context.Context, poolSize int, which []int) error {
	var unready error
	err := h.until(ctx, "the hub's full route pools and system routes, clients, and one current JetStream leader whose online peer view contains exactly the running servers", func() bool {
		unready = h.unready(poolSize)
		return unready == nil
	})
	if err != nil {
		return fmt.Errorf("%w; at the last read %w, and no later condition was read", err, unready)
	}
	return h.awaitReplyRoutes(ctx, which)
}

func (h *Hub) unready(poolSize int) error {
	leaders, running := 0, h.running()
	for _, server := range running {
		if !server.ReadyForConnections(poll) {
			return fmt.Errorf("%s took no connections", server)
		}
		if !server.JetStreamIsCurrent() {
			return fmt.Errorf("%s was not current with a JetStream leader", server)
		}
		routes, err := server.Routez(&natsserver.RoutezOptions{})
		if err != nil {
			return fmt.Errorf("%s did not list its routes: %w", server, err)
		}
		for _, other := range running {
			if other == server {
				continue
			}
			pooled, system := 0, 0
			for _, route := range routes.Routes {
				if route.RemoteName != other.Name() {
					continue
				}
				switch route.Account {
				case "":
					pooled++
				case natsserver.DEFAULT_SYSTEM_ACCOUNT:
					system++
				}
			}
			if pooled != poolSize || system != 1 {
				return fmt.Errorf("%s had %d of %d pooled routes and %d of 1 system routes to %s", server, pooled, poolSize, system, other)
			}
		}
		if server.JetStreamIsLeader() {
			leaders++
			online := server.JetStreamClusterPeers()
			if len(online) != len(running) || slices.ContainsFunc(running, func(peer *natsserver.Server) bool { return !slices.Contains(online, peer.Name()) }) {
				return fmt.Errorf("the JetStream leader %s saw %s online while %s ran", server, online, running)
			}
		}
	}
	if leaders != 1 || len(running) <= Servers/2 {
		return fmt.Errorf("%d servers led JetStream (want 1) and %d ran (want more than %d)", leaders, len(running), Servers/2)
	}
	return nil
}

const (
	readyUser       = "ready"
	readyInbox      = "_INBOX_audithub_ready"
	userInfoSubject = "$SYS.REQ.USER.INFO"
)

func (h *Hub) awaitReplyRoutes(ctx context.Context, which []int) error {
	for _, i := range which {
		conn, err := nats.Connect(h.url(i), AsStatic(readyUser), nats.NoReconnect(), nats.CustomInboxPrefix(readyInbox))
		if err != nil {
			return fmt.Errorf("connect to %s: %w", Name(i), err)
		}
		msg, err := conn.RequestWithContext(ctx, userInfoSubject, nil)
		conn.Close()
		if err != nil {
			return fmt.Errorf("make the reply wildcard of %s: %w", Name(i), err)
		}
		var answer struct {
			Server struct{ Name string }    `json:"server"`
			Data   struct{ Account string } `json:"data"`
			Error  *natsserver.ApiError     `json:"error"`
		}
		if err := json.Unmarshal(msg.Data, &answer); err != nil {
			return fmt.Errorf("read the user information from %s: %w", Name(i), err)
		}
		if answer.Error != nil {
			return fmt.Errorf("read the user information from %s: %v", Name(i), answer.Error)
		}
		if answer.Server.Name != Name(i) || answer.Data.Account != natsserver.DEFAULT_GLOBAL_ACCOUNT {
			return fmt.Errorf("user information from %s names server %q and account %q", Name(i), answer.Server.Name, answer.Data.Account)
		}
	}
	return h.until(ctx, "each server to know the others' reply wildcards", func() bool {
		running := h.running()
		for _, server := range running {
			wildcard := replyWildcard(server)
			if wildcard == "" {
				return false
			}
			for _, other := range running {
				if other != server && !routes(other, server.Name(), natsserver.DEFAULT_SYSTEM_ACCOUNT, wildcard) {
					return false
				}
			}
		}
		return true
	})
}

func replyWildcard(server *natsserver.Server) string {
	subs, err := server.Subsz(&natsserver.SubszOptions{Subscriptions: true, Account: natsserver.DEFAULT_SYSTEM_ACCOUNT, Limit: 100_000})
	if err != nil {
		return ""
	}
	for _, sub := range subs.Subs {
		if tokens := strings.Split(sub.Subject, "."); len(tokens) == 3 && tokens[0] == "_R_" && tokens[2] == ">" {
			return sub.Subject
		}
	}
	return ""
}

func routes(server *natsserver.Server, to, account, subject string) bool {
	known, err := server.Routez(&natsserver.RoutezOptions{Subscriptions: true})
	return err == nil && slices.ContainsFunc(known.Routes, func(route *natsserver.RouteInfo) bool {
		return route.RemoteName == to && route.Account == account && slices.Contains(route.Subs, subject)
	})
}

func (h *Hub) admitSystem(options *natsserver.Options) {
	if len(h.settings.System) == 0 {
		return
	}
	account := natsserver.NewAccount(natsserver.DEFAULT_SYSTEM_ACCOUNT)
	options.Accounts = append(options.Accounts, account)
	for _, user := range h.settings.System {
		options.AuthCallout.AuthUsers = append(options.AuthCallout.AuthUsers, user.NKey)
		options.Nkeys = append(options.Nkeys, &natsserver.NkeyUser{Nkey: user.NKey, Account: account, Permissions: &natsserver.Permissions{
			Publish:   &natsserver.SubjectPermission{Allow: user.Publish},
			Subscribe: &natsserver.SubjectPermission{Allow: user.Subscribe},
		}})
	}
}

const poll = 20 * time.Millisecond

func (h *Hub) until(ctx context.Context, what string, holds func() bool) error {
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for !holds() {
		select {
		case <-ctx.Done():
			return fmt.Errorf("waited for %s: %w", what, ctx.Err())
		case <-ticker.C:
		}
	}
	return nil
}

func (h *Hub) running() []*natsserver.Server {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(h.servers), func(s *natsserver.Server) bool { return s == nil })
}

// StopServers stops the servers of the indexes in which, all at once.
func (h *Hub) StopServers(which ...int) {
	var stopping sync.WaitGroup
	for _, i := range which {
		if server, start := h.take(i); server != nil {
			stopping.Go(func() {
				<-start.returned
				server.Shutdown()
				server.WaitForShutdown()
			})
		}
	}
	stopping.Wait()
}

func (h *Hub) take(i int) (*natsserver.Server, *serverStart) {
	h.mu.Lock()
	defer h.mu.Unlock()
	server, start := h.servers[i], h.starts[i]
	h.servers[i], h.starts[i] = nil, nil
	return server, start
}

// RetireServer stops server i as an update of the hub does: it tells its clients first, and closes
// them after the grace.
func (h *Hub) RetireServer(i int) {
	server, start := h.take(i)
	<-start.returned
	server.LameDuckShutdown()
	server.WaitForShutdown()
}

// ClientsOf are the names of the servers that hold a connection of the client name, one for each
// connection.
func (h *Hub) ClientsOf(name string) []string {
	var on []string
	h.eachConnection(name, func(server string, _ time.Time) { on = append(on, server) })
	return on
}

// LastStart is when the newest connection of the client name started.
func (h *Hub) LastStart(name string) time.Time {
	var last time.Time
	h.eachConnection(name, func(_ string, start time.Time) {
		if start.After(last) {
			last = start
		}
	})
	return last
}

func (h *Hub) eachConnection(name string, take func(server string, start time.Time)) {
	for _, server := range h.running() {
		connections, err := server.Connz(&natsserver.ConnzOptions{Limit: 10_000})
		if err != nil {
			continue
		}
		for _, connection := range connections.Conns {
			if connection.Name == name {
				take(server.Name(), connection.Start)
			}
		}
	}
}

// Refuse makes the callout refuse the service name from now on, until it is called with "".
func (h *Hub) Refuse(name string) { h.refused.Store(&name) }

// Refusals is how many connections Refuse has refused.
func (h *Hub) Refusals() int { return int(h.refusals.Load()) }

func (h *Hub) decide(ctx context.Context, deps natscallout.Deps, services []config.NATSService, req natscallout.Request) (natscallout.Decision, error) {
	decision, err := natscallout.Decide(ctx, deps, services, req)
	if err != nil {
		return decision, err
	}
	if refused := h.refused.Load(); refused != nil && *refused == decision.Name {
		h.refusals.Add(1)
		return natscallout.Decision{}, errors.New("the hub was told to refuse the service")
	}
	if grant, given := h.settings.Granted[decision.Name]; given {
		decision.Grant = grant
	}
	if h.settings.UserLife > 0 {
		if end := req.Received.Add(h.settings.UserLife); end.Before(decision.Expires) {
			decision.Expires = end
		}
	}
	return decision, nil
}

type tokenClaims struct {
	Account string `json:"sub"`
	Issued  int64  `json:"iat"`
	Expiry  int64  `json:"exp"`
}

// Token is a platform token of service's account that ends after life.
func (h *Hub) Token(service config.NATSService, life time.Duration) string {
	now := time.Now()
	claims, err := json.Marshal(tokenClaims{Account: service.Account.Address, Issued: now.Unix(), Expiry: now.Add(life).Unix()})
	if err != nil {
		panic(err)
	}
	text := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256"}`)) + "." + base64.RawURLEncoding.EncodeToString(claims)
	return text + "." + h.signature(text)
}

func (h *Hub) signature(text string) string {
	mac := hmac.New(sha256.New, h.secret)
	mac.Write([]byte(text))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (h *Hub) verify(_ context.Context, raw string) (identity.Caller, error) {
	cut := strings.LastIndex(raw, ".")
	if cut < 0 || !hmac.Equal([]byte(raw[cut+1:]), []byte(h.signature(raw[:cut]))) {
		return identity.Caller{}, errors.New("the token is not one of the hub's")
	}
	_, encoded, _ := strings.Cut(raw[:cut], ".")
	text, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return identity.Caller{}, err
	}
	var claims tokenClaims
	if err := json.Unmarshal(text, &claims); err != nil {
		return identity.Caller{}, err
	}
	i := slices.IndexFunc(h.settings.Services, func(s config.NATSService) bool { return s.Account.Address == claims.Account })
	if i < 0 {
		return identity.Caller{}, errors.New("the token's account has no service")
	}
	return identity.Caller{Account: h.settings.Services[i].Account, IssuedAt: time.Unix(claims.Issued, 0), Expiry: time.Unix(claims.Expiry, 0)}, nil
}

// Service is the entry of the hub's callout with the kind given, and false where it has none.
func (h *Hub) Service(kind config.NATSServiceKind) (config.NATSService, bool) {
	i := slices.IndexFunc(h.settings.Services, func(s config.NATSService) bool { return s.Kind == kind })
	if i < 0 {
		return config.NATSService{}, false
	}
	return h.settings.Services[i], true
}

// AsService is the credential of service, by a token that ends in an hour.
func (h *Hub) AsService(service config.NATSService) nats.Option {
	return nats.UserInfoHandler(func() (string, string) { return service.User(), h.Token(service, time.Hour) })
}

// StaticKey is the key pair of the static user name. It is the same in each process, so a set of
// makers can hold its public key before the hub starts.
func StaticKey(name string) nkeys.KeyPair {
	raw := sha256.Sum256([]byte("envoy audit reader's test hub: " + name))
	pair, err := nkeys.FromRawSeed(nkeys.PrefixByteUser, raw[:])
	if err != nil {
		panic(err)
	}
	return pair
}

func StaticPublic(name string) string {
	public, err := StaticKey(name).PublicKey()
	if err != nil {
		panic(err)
	}
	return public
}

func AsStatic(name string) nats.Option { return nats.Nkey(StaticPublic(name), StaticKey(name).Sign) }

// FlowUser is the static user KeepAsking connects as.
const FlowUser = "flow"

// Flow is the static user that KeepAsking connects as, for Settings.Static.
func Flow() testnats.StaticUser {
	return testnats.StaticUser{NKey: StaticPublic(FlowUser), Publish: []string{flowSubject, "$JS.API.STREAM.NAMES"}, Subscribe: []string{"_INBOX.>"}}
}

const observerUser = "observer"

// ObserverUser is the static user that Observe connects as, for Settings.Static.
func ObserverUser() testnats.StaticUser {
	return testnats.StaticUser{NKey: StaticPublic(observerUser), Publish: []string{"_INBOX.>"}, Subscribe: []string{natsgrant.AuditSubject}}
}

// Observer reads the hub's audit events on a connection of its own, so what a reader wrote is
// compared with what the hub sent.
type Observer struct {
	hub    *Hub
	conn   *nats.Conn
	mu     sync.Mutex
	events []natsserver.JSAPIAudit
	read   int
}

// AwaitAuditInterest waits for every other running server to route audit events to subscriber.
// The caller must first flush its audit subscription on subscriber.
func (h *Hub) AwaitAuditInterest(ctx context.Context, subscriber string) error {
	return h.until(ctx, "audit interest routed to "+subscriber+" from every other running server", func() bool {
		present := false
		for _, server := range h.running() {
			if server.Name() == subscriber {
				present = true
				continue
			}
			if !routes(server, subscriber, "", natsgrant.AuditSubject) {
				return false
			}
		}
		return present
	})
}

// Observe starts an observer, which outlives any stop of the servers.
func (h *Hub) Observe(ctx context.Context) (*Observer, error) {
	conn, err := nats.Connect(strings.Join(h.URLs(0), ","), AsStatic(observerUser), nats.Name("audithub "+observerUser),
		nats.MaxReconnects(-1), nats.ReconnectWait(askEvery), nats.IgnoreAuthErrorAbort(),
		nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
	if err != nil {
		return nil, err
	}
	o := &Observer{hub: h, conn: conn}
	_, err = conn.Subscribe(natsgrant.AuditSubject, func(msg *nats.Msg) {
		var event natsserver.JSAPIAudit
		if err := json.Unmarshal(msg.Data, &event); err != nil {
			return
		}
		o.mu.Lock()
		defer o.mu.Unlock()
		o.read++
		if event.Subject != flowSubject {
			o.events = append(o.events, event)
		}
	})
	if err == nil {
		err = o.Ready(ctx)
	}
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("observe the hub's audit events: %w", err)
	}
	return o, nil
}

// Ready confirms the observer's audit subscription and its routed interest on a running server.
func (o *Observer) Ready(ctx context.Context) error {
	if err := o.hub.until(ctx, "the observer's connection on a running server", func() bool {
		server := o.conn.ConnectedServerName()
		return o.conn.IsConnected() && slices.ContainsFunc(o.hub.running(), func(s *natsserver.Server) bool { return s.Name() == server })
	}); err != nil {
		return err
	}
	if err := o.conn.FlushWithContext(ctx); err != nil {
		return fmt.Errorf("flush the observer's audit subscription: %w", err)
	}
	return o.hub.AwaitAuditInterest(ctx, o.conn.ConnectedServerName())
}

func (o *Observer) Close() { o.conn.Close() }

// Events are the events read so far, but for the answers to KeepAsking.
func (o *Observer) Events() []natsserver.JSAPIAudit {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.events)
}

// Read is how many events the observer read so far, the answers to KeepAsking included.
func (o *Observer) Read() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.read
}

// Restored is how many times the hub answered that a restore of stream is done.
func (o *Observer) Restored(stream string) int {
	done := 0
	for _, event := range o.Events() {
		var answer natsserver.ApiResponse
		if event.Subject == "$JS.API.STREAM.RESTORE."+stream && json.Unmarshal([]byte(event.Response), &answer) == nil && answer.Error == nil {
			done++
		}
	}
	return done
}

// AwaitRestored returns once the hub answered more than before times that a restore of stream is
// done. A cluster tells the client so in a reply that it does not audit, and the stream's leader gives
// the audited answer after that, or never where the stream is deleted first.
func (h *Hub) AwaitRestored(ctx context.Context, o *Observer, stream string, before int) error {
	return h.until(ctx, "the hub's audited answer to the end of the restore of "+stream, func() bool { return o.Restored(stream) > before })
}

// AwaitDeleted returns once the hub's JetStream leader holds no stream of the name given. A delete
// is answered by the stream's own leader, and a restore of the name is refused until then.
func (h *Hub) AwaitDeleted(ctx context.Context, stream string) error {
	conn, err := nats.Connect(strings.Join(h.URLs(0), ","), AsStatic(FlowUser), nats.Name("audithub names"))
	if err != nil {
		return err
	}
	defer conn.Close()
	return h.until(ctx, "the hub's leader to hold no stream "+stream, func() bool {
		answer, err := conn.Request("$JS.API.STREAM.NAMES", nil, time.Second)
		var names struct {
			Streams []string        `json:"streams"`
			Error   json.RawMessage `json:"error"`
		}
		return err == nil && json.Unmarshal(answer.Data, &names) == nil && names.Error == nil && !slices.Contains(names.Streams, stream)
	})
}

const (
	askEvery    = 50 * time.Millisecond
	flowSubject = "$JS.API.INFO"
)

// KeepAsking maintains background API traffic across server stops without guaranteeing replies during a transition.
// The function it returns stops the traffic.
func (h *Hub) KeepAsking() (stop func(), err error) {
	conn, err := nats.Connect(strings.Join(h.URLs(0), ","), AsStatic(FlowUser), nats.Name("audithub "+FlowUser),
		nats.MaxReconnects(-1), nats.ReconnectWait(askEvery), nats.IgnoreAuthErrorAbort(), nats.ReconnectBufSize(-1),
		nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
	if err != nil {
		return nil, err
	}
	stopped, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(askEvery)
		defer ticker.Stop()
		for {
			select {
			case <-stopped:
				return
			case <-ticker.C:
				_ = conn.PublishRequest(flowSubject, nats.NewInbox(), nil)
			}
		}
	}()
	return sync.OnceFunc(func() {
		close(stopped)
		<-done
		conn.Close()
	}), nil
}
