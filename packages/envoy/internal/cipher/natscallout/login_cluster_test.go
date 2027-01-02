//go:build unix

package natscallout

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
)

// levelFiles are the hub files of infra/core's goldens under keys of the test's own. unleveled names the
// golden of a hub without a level.
type levelFiles struct {
	unleveled string
	keys      testnats.CalloutKeys
	readySeed string
	readyKey  string
}

func newLevelFiles(t *testing.T) levelFiles {
	t.Helper()
	files := levelFiles{unleveled: "none-queued", keys: testnats.NewCalloutKeys(t)}
	files.readySeed, files.readyKey = testnats.User(t)
	return files
}

func (f levelFiles) text(t *testing.T, level int, changed bool) string {
	t.Helper()
	name := f.unleveled
	if level != noLevel {
		name = fmt.Sprint(level)
	}
	golden, err := os.ReadFile("../../../infra/core/testdata/authorization-login-level-" + name + ".golden")
	require.NoError(t, err)
	text := string(golden)
	for pattern, key := range map[string]string{
		`(?m)^\s*issuer: "(A[A-Z2-7]{55})"$`:                     f.keys.IssuerPublic,
		`(?m)^\s*xkey: "(X[A-Z2-7]{55})"$`:                       f.keys.XKeyPublic,
		`(?m)# example-auth\n\s*\{"nkey": "(U[A-Z2-7]{55})"`:     f.keys.ServicePublic,
		`(?m)# example-dispatch\n\s*\{"nkey": "(U[A-Z2-7]{55})"`: f.readyKey,
	} {
		found := regexp.MustCompile(pattern).FindAllStringSubmatch(text, -1)
		require.Len(t, found, 1, "the golden's lines that match %s", pattern)
		text = strings.ReplaceAll(text, found[0][1], key)
	}
	if changed {
		const granted = `"publish": {"allow": ["notifications.>"`
		require.Contains(t, text, granted)
		text = strings.Replace(text, granted, granted+`, "other.b"`, 1)
	}
	return text
}

type levelHubs struct {
	levelFiles
	cluster     *testnats.Cluster
	probe       testnats.RouteProbeUsers
	moves       atomic.Int64
	loginTraces *loginFallbackTraces
	signInsHeld sync.RWMutex
}

func startLevelHubs(t *testing.T, level int) *levelHubs {
	t.Helper()
	files := newLevelFiles(t)
	h := &levelHubs{levelFiles: files, probe: testnats.NewRouteProbeUsers(t)}
	h.cluster = testnats.StartClusterConfigWithRouteProbe(t, 3, h.clusterConfig(t, level, false), files.readySeed, h.probe)
	h.requireLevels(t, level, level, level)
	return h
}

func (h *levelHubs) clusterConfig(t *testing.T, level int, changed bool) string {
	t.Helper()
	config := h.text(t, level, changed)
	probe := h.probe.Probe
	var user strings.Builder
	encoder := json.NewEncoder(&user)
	encoder.SetEscapeHTML(false)
	require.NoError(t, encoder.Encode(map[string]any{
		"nkey": probe.NKey,
		"permissions": map[string]map[string][]string{
			"publish":   {"allow": probe.Publish},
			"subscribe": {"allow": probe.Subscribe},
		},
	}))
	const users = "  users: [\n"
	const calloutUsers = "    auth_users: ["
	require.Equal(t, 1, strings.Count(config, users))
	require.Equal(t, 1, strings.Count(config, calloutUsers))
	config = strings.Replace(config, users, users+"    "+strings.TrimSpace(user.String())+",\n", 1)
	return strings.Replace(config, calloutUsers, fmt.Sprintf("%s%q, %q, ", calloutUsers, probe.NKey, h.probe.SystemName), 1)
}

func (h *levelHubs) urls(first int) []string {
	urls := h.cluster.URLs()
	return slices.Concat(urls[first:], urls[:first])
}

func readMonitor(t *testing.T, server *testnats.Server, path string, into any) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.MonitorURL()+path, nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.NoError(t, json.NewDecoder(response.Body).Decode(into))
}

func (h *levelHubs) requireLevels(t *testing.T, want ...int) {
	t.Helper()
	levels := make([]int, len(h.cluster.Servers))
	for index, server := range h.cluster.Servers {
		var varz natsserver.Varz
		readMonitor(t, server, "/varz", &varz)
		levels[index] = noLevel
		if text, set := varz.Metadata[natslevel.MetadataKey]; set {
			level, ok := natslevel.ParseNumber(text)
			require.True(t, ok, text)
			levels[index] = level
		}
	}
	require.Equal(t, want, levels, "the level that each server's /varz reports")
}

func (h *levelHubs) reload(t *testing.T, level int, changed bool, runs ...int) {
	t.Helper()
	for index := range h.cluster.Servers {
		h.signInsHeld.Lock()
		err := h.cluster.ReloadMember(t, index, h.clusterConfig(t, level, changed))
		h.signInsHeld.Unlock()
		if runs[index] == level {
			require.NoError(t, err)
		} else {
			require.ErrorIs(t, err, natsserver.ErrConfigReloadNotSupported)
			require.ErrorContains(t, err, "AuthCallout")
		}
		require.NoError(t, h.signIn(index), "after the reload of server %d", index)
	}
	h.requireLevels(t, runs...)
}

func (h *levelHubs) restart(t *testing.T, index, level int) {
	t.Helper()
	h.traceLoginRestart(t, index, level, "before stop")
	h.moves.Add(1)
	h.cluster.RestartMember(t, index, h.clusterConfig(t, level, false))
	h.traceLoginRestart(t, index, level, "listener ready")
	h.cluster.AwaitReady(t)
	h.traceLoginRestart(t, index, level, "routes ready")
	h.cluster.AwaitInterest(t, authSubject)
	h.traceLoginRestart(t, index, level, "auth interest ready")
	h.moves.Add(1)
}

func (h *levelHubs) traceLoginRestart(t *testing.T, index, level int, phase string) {
	t.Helper()
	if t.Name() != "TestLoginLevelFollowARaiseAndALowering" {
		return
	}
	now := time.Now()
	counts := make([]int, len(h.cluster.Servers))
	for i, server := range h.cluster.Servers {
		var list natsserver.Connz
		readMonitor(t, server, "/connz?subs=1&limit=4096", &list)
		for _, conn := range list.Conns {
			if strings.HasPrefix(conn.Name, "envoy-broker-callout") && slices.Contains(conn.Subs, authSubject) {
				counts[i]++
			}
		}
	}
	t.Logf("rollout %d %s: server %d level %d, %s, signer subscriptions %v", h.moves.Load(), now.Format(time.RFC3339Nano), index, level, phase, counts)
}

func (h *levelHubs) requireQuiet(t *testing.T, when string) {
	t.Helper()
	taken := func() []int64 {
		counts := make([]int64, len(h.cluster.Servers))
		for index, server := range h.cluster.Servers {
			var routes natsserver.Routez
			readMonitor(t, server, "/routez", &routes)
			for _, route := range routes.Routes {
				counts[index] += route.InMsgs
			}
		}
		return counts
	}
	var last []int64
	for range 4 {
		before := taken()
		testwait.Pause(2 * time.Second)
		last = taken()
		for index := range last {
			last[index] -= before[index]
		}
		if slices.Max(last) <= 10 {
			return
		}
	}
	t.Fatalf("%s: with every client stopped, the servers took %v messages from their routes in 2 seconds, want at most 10 each", when, last)
}

func levelClient(name string) []nats.Option {
	return []nats.Option{nats.Name(name), nats.UserInfo(name, ""), nats.NoReconnect(), nats.Timeout(5 * time.Second)}
}

func (h *levelHubs) requireSignIns(t *testing.T, when string) {
	t.Helper()
	for index, server := range h.cluster.Servers {
		for range 4 {
			client, err := nats.Connect(server.URL(), levelClient("client")...)
			require.NoError(t, err, "%s: a sign-in at server %d", when, index)
			client.Close()
		}
	}
}

func (h *levelHubs) signIns(t *testing.T) (stop func()) {
	t.Helper()
	h.cluster.AwaitInterest(t, authSubject)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	var (
		workers sync.WaitGroup
		mu      sync.Mutex
		faults  []error
	)
	for worker := range 4 {
		workers.Go(func() {
			ticker := time.NewTicker(20 * time.Millisecond)
			defer ticker.Stop()
			for turn := worker; ; turn++ {
				h.signInsHeld.RLock()
				err := h.signIn(turn % len(h.cluster.Servers))
				h.signInsHeld.RUnlock()
				if err != nil {
					mu.Lock()
					faults = append(faults, err)
					mu.Unlock()
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		})
	}
	return func() {
		t.Helper()
		cancel()
		workers.Wait()
		require.NoError(t, errors.Join(faults...))
	}
}

func (h *levelHubs) underSignIns(t *testing.T, when string, move func()) {
	t.Helper()
	stop := h.signIns(t)
	move()
	stop()
	h.requireQuiet(t, when)
}

func (h *levelHubs) signIn(server int) error {
	try := func(trace *loginFallbackTrace, urls ...string) (settled bool, err error) {
		before, began := h.moves.Load(), time.Now()
		options := levelClient("client")
		if trace != nil {
			options = append(options, trace.option)
		}
		client, err := nats.Connect(strings.Join(urls, ","), options...)
		if trace != nil {
			if err != nil {
				trace.record("", "fallback failed", err.Error())
			} else {
				trace.record(client.ConnectedUrl(), "fallback admitted", "")
			}
		}
		if err == nil {
			client.Close()
		} else {
			err = fmt.Errorf("after %s: %w", time.Since(began), err)
		}
		return before%2 == 0 && before == h.moves.Load(), err
	}
	settled, err := try(nil, h.cluster.Servers[server].URL())
	if err == nil {
		return nil
	}
	if settled {
		return fmt.Errorf("a sign-in failed at server %d while each server ran: %w", server, err)
	}
	retryAt, retryMove := time.Now(), h.moves.Load()
	var trace *loginFallbackTrace
	if h.loginTraces != nil {
		trace = h.loginTraces.begin(h, h.cluster.Servers[server].URL(), err.Error())
	}
	if _, retryErr := try(trace, h.urls(server)...); retryErr != nil {
		return fmt.Errorf("a client that a stop failed at server %d did not get in at its next try: %w (initial failure %v; retry at %s during rollout %d through %d)",
			server, retryErr, err, retryAt.Format(time.RFC3339Nano), retryMove, h.moves.Load())
	}
	return nil
}

type loginFallbackTraces struct {
	ctx    context.Context
	mu     sync.Mutex
	probes sync.WaitGroup
	calls  map[string]*loginFallbackTrace
	closed bool
}

type loginFallbackTrace struct {
	mu     sync.Mutex
	h      *levelHubs
	name   string
	dialer net.Dialer
	events []loginTraceEvent
}

type loginTraceEvent struct {
	At     time.Time
	Move   int64
	Server string
	Phase  string
	Detail string
}

func (all *loginFallbackTraces) begin(h *levelHubs, originalServer, originalError string) *loginFallbackTrace {
	all.mu.Lock()
	defer all.mu.Unlock()
	if all.closed {
		return nil
	}
	name := fmt.Sprintf("roll-login-%d", len(all.calls)+1)
	call := &loginFallbackTrace{h: h, name: name}
	all.calls[name] = call
	call.record(originalServer, "fallback began", originalError)
	for _, server := range h.cluster.Servers {
		all.probes.Go(func() { call.queues(all.ctx, server) })
	}
	return call
}

func (all *loginFallbackTraces) handler(signer int, name, server string, arrived time.Time) {
	all.mu.Lock()
	call := all.calls[name]
	all.mu.Unlock()
	if call != nil {
		call.record(server, "signer decoded request", fmt.Sprintf("signer %d, received %s", signer, arrived.Format(time.RFC3339Nano)))
	}
}

func (all *loginFallbackTraces) print(t *testing.T) {
	t.Helper()
	all.mu.Lock()
	all.closed = true
	calls := maps.Clone(all.calls)
	all.mu.Unlock()
	all.probes.Wait()
	for _, name := range slices.Sorted(maps.Keys(calls)) {
		call := calls[name]
		call.mu.Lock()
		events := slices.Clone(call.events)
		call.mu.Unlock()
		line, err := json.Marshal(events)
		if err != nil {
			t.Errorf("encode fallback trace %s: %v", name, err)
			continue
		}
		t.Logf("login fallback %s %s", name, line)
	}
}

func (call *loginFallbackTrace) record(server, phase, detail string) {
	at := time.Now()
	move := call.h.moves.Load()
	call.mu.Lock()
	call.events = append(call.events, loginTraceEvent{At: at, Move: move, Server: server, Phase: phase, Detail: detail})
	call.mu.Unlock()
}

func (call *loginFallbackTrace) option(opts *nats.Options) error {
	call.dialer = net.Dialer{Timeout: opts.Timeout}
	opts.Name = call.name
	opts.CustomDialer = call
	return nil
}

func (call *loginFallbackTrace) Dial(network, address string) (net.Conn, error) {
	call.record(address, "dial", "")
	conn, err := call.dialer.Dial(network, address)
	if err != nil {
		call.record(address, "dial error", err.Error())
		return nil, err
	}
	call.record(address, "TCP connected", "")
	return &tracedLoginSocket{Conn: conn, call: call, address: address}, nil
}

type tracedLoginSocket struct {
	net.Conn
	call           *loginFallbackTrace
	address        string
	prefix         [5]byte
	prefixLen      int
	handshakeEnded bool
}

func (sock *tracedLoginSocket) Read(buf []byte) (int, error) {
	n, err := sock.Conn.Read(buf)
	if !sock.handshakeEnded {
		sock.readHandshake(buf[:n])
	}
	if err != nil && !sock.handshakeEnded {
		sock.call.record(sock.address, "read error", err.Error())
	}
	return n, err
}

func (sock *tracedLoginSocket) readHandshake(raw []byte) {
	for _, b := range raw {
		if b != '\n' {
			if sock.prefixLen < len(sock.prefix) {
				sock.prefix[sock.prefixLen] = b
				sock.prefixLen++
			}
			continue
		}
		op := string(sock.prefix[:sock.prefixLen])
		sock.prefixLen = 0
		switch {
		case op == "INFO ":
			sock.call.record(sock.address, "read INFO", "")
		case strings.HasPrefix(op, "-ERR"):
			sock.call.record(sock.address, "read -ERR", "")
			sock.handshakeEnded = true
			return
		case strings.HasPrefix(op, "PONG"):
			sock.call.record(sock.address, "read PONG", "")
			sock.handshakeEnded = true
			return
		}
	}
}

func (sock *tracedLoginSocket) Write(buf []byte) (int, error) {
	if bytes.HasPrefix(buf, []byte("CONNECT ")) {
		sock.call.record(sock.address, "write CONNECT", "")
	}
	n, err := sock.Conn.Write(buf)
	if err != nil {
		sock.call.record(sock.address, "write error", err.Error())
	}
	return n, err
}

func (call *loginFallbackTrace) queues(ctx context.Context, server *testnats.Server) {
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	address := server.URL()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.MonitorURL()+"/connz?subs=detail&limit=4096", nil)
	if err != nil {
		call.record(address, "queue snapshot unavailable", err.Error())
		return
	}
	call.record(address, "queue snapshot requested", "")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		call.record(address, "queue snapshot unavailable", err.Error())
		return
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		call.record(address, "queue snapshot unavailable", response.Status)
		return
	}
	var list natsserver.Connz
	if err := json.NewDecoder(response.Body).Decode(&list); err != nil {
		call.record(address, "queue snapshot unavailable", err.Error())
		return
	}
	var queues []string
	for _, conn := range list.Conns {
		if !strings.HasPrefix(conn.Name, "envoy-broker-callout") {
			continue
		}
		for _, sub := range conn.SubsDetail {
			if sub.Subject == authSubject {
				queues = append(queues, sub.Queue)
			}
		}
	}
	slices.Sort(queues)
	call.record(address, "queue snapshot", fmt.Sprintf("%q", queues))
}

func signerAt(t *testing.T, server *testnats.Server) string {
	t.Helper()
	client, err := nats.Connect(server.URL(), levelClient("client")...)
	require.NoError(t, err)
	defer client.Close()
	id, err := client.GetClientID()
	require.NoError(t, err)
	return authorizedUser(t, server, id)
}

type levelDecisions struct {
	signer string
	mu     sync.Mutex
	users  map[string]int
}

func (d *levelDecisions) decide(_ context.Context, _ Deps, _ []config.NATSService, req Request) (Decision, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.users == nil {
		d.users = map[string]int{}
	}
	d.users[req.User]++
	return Decision{
		Name:    sessionNamePrefix + d.signer + req.User,
		Grant:   natsgrant.Permissions{Publish: []string{"client.>"}, Subscribe: []string{"_INBOX.>"}},
		Expires: time.Now().Add(time.Hour),
	}, nil
}

func (d *levelDecisions) of(user string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.users[user]
}

func (d *levelDecisions) total() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	total := 0
	for count := range maps.Values(d.users) {
		total += count
	}
	return total
}

func startLevelService(t *testing.T, urls []string, keys testnats.CalloutKeys) (*Service, *levelDecisions) {
	t.Helper()
	return startLevelServiceAs(t, "", urls, keys)
}

func startLevelServiceAs(t *testing.T, signer string, urls []string, keys testnats.CalloutKeys, observe ...func(name, server string, received time.Time)) (*Service, *levelDecisions) {
	t.Helper()
	settings := serviceSettings(t, urls[0], keys)
	settings.URLs = urls
	decisions := &levelDecisions{signer: signer}
	deps := Deps{Metrics: NewMetrics(metrics.New())}
	if len(observe) != 0 {
		deps.observeLoginRequest = observe[0]
	}
	return startServiceWith(t, settings, deps, decisions.decide), decisions
}

func requireLoginLevel(t *testing.T, service *Service, want int) {
	t.Helper()
	require.NoError(t, service.Ready(testwait.Context(t)))
	require.Equal(t, LoginState{Level: want}, service.LoginState())
}

type olderService struct {
	conn         *nats.Conn
	queue        string
	issuer, xkey nkeys.KeyPair
	signed       atomic.Int64
	refused      atomic.Int64
	mu           sync.Mutex
	sub          *nats.Subscription
}

const olderUser = "older/service"

func startOlderService(t *testing.T, urls []string, keys testnats.CalloutKeys) *olderService {
	t.Helper()
	return startOlderServiceAt(t, urls, keys, 0)
}

func startOlderServiceAt(t *testing.T, urls []string, keys testnats.CalloutKeys, level int) *olderService {
	t.Helper()
	pair := func(seed string) nkeys.KeyPair {
		key, err := nkeys.FromSeed([]byte(seed))
		require.NoError(t, err)
		return key
	}
	o := &olderService{issuer: pair(keys.IssuerSeed), xkey: pair(keys.XKeySeed), queue: natslevel.Queue(level)}
	user := pair(keys.ServiceSeed)
	conn, err := nats.Connect(strings.Join(urls, ","), nats.Nkey(keys.ServicePublic, user.Sign), nats.DontRandomize(), nats.IgnoreDiscoveredServers(),
		nats.MaxReconnects(-1), nats.ReconnectWait(50*time.Millisecond), nats.Name("envoy-broker-callout older"),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			if errors.Is(err, nats.ErrPermissionViolation) {
				o.refused.Add(1)
				time.AfterFunc(200*time.Millisecond, o.ask)
			}
		}))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	o.conn = conn
	o.ask()
	return o
}

func (o *olderService) ask() {
	o.mu.Lock()
	defer o.mu.Unlock()
	before := o.sub
	o.sub, _ = o.conn.QueueSubscribe(authSubject, o.queue, o.answer)
	if before != nil {
		_ = before.Drain()
	}
}

func (o *olderService) answer(msg *nats.Msg) {
	o.signed.Add(1)
	server := msg.Header.Get(serverXKeyHeader)
	opened, err := o.xkey.Open(msg.Data, server)
	if err != nil {
		return
	}
	claims, err := jwt.DecodeAuthorizationRequestClaims(string(opened))
	if err != nil {
		return
	}
	user := jwt.NewUserClaims(claims.UserNkey)
	user.Name, user.Audience = olderUser, config.GlobalNATSAccount
	text, err := sign(o.issuer, Request{UserNkey: claims.UserNkey, ServerID: claims.Server.ID}, user, nil)
	if err != nil {
		return
	}
	if sealed, err := o.xkey.Seal([]byte(text), server); err == nil {
		_ = msg.Respond(sealed)
	}
}

func (o *olderService) awaitRefused(t *testing.T, what string) {
	t.Helper()
	before := o.refused.Load()
	testwait.Until(t, what, func() (int64, bool) {
		refused := o.refused.Load() - before
		return refused, refused > 0
	})
}

// TestLoginLevelHubChangesALevel moves a hub of three servers from one level to another as a deploy does:
// the new file reaches every running server, and then one server after another restarts. Two login
// services of this build and two older ones keep their connections through it, under steady sign-ins.
func TestLoginLevelHubChangesALevel(t *testing.T) {
	t.Parallel()
	type move struct {
		name     string
		from, to int
	}
	moves := []move{{"the first level", noLevel, 0}, {"a first raise", noLevel, natslevel.Newest()}, {"a raise", 0, 1}, {"a lowering", 1, 0}}
	for level := 2; level <= natslevel.Newest(); level++ {
		moves = append(moves, move{fmt.Sprintf("level %d to %d", level-1, level), level - 1, level})
	}
	for _, move := range moves {
		t.Run(move.name, func(t *testing.T) {
			t.Parallel()
			h := startLevelHubs(t, move.from)
			current := make([]*Service, 2)
			for index := range current {
				current[index], _ = startLevelService(t, h.urls(index), h.keys)
			}
			olderLevel := 0
			if move.from > 0 && move.to > move.from {
				olderLevel = move.from
			}
			older := []*olderService{startOlderServiceAt(t, h.urls(1), h.keys, olderLevel), startOlderServiceAt(t, h.urls(2), h.keys, olderLevel)}
			signed := func() (total int64) {
				for _, service := range older {
					total += service.signed.Load()
				}
				return total
			}
			if olderLevel > 0 {
				testwait.Until(t, "a previous-level service to sign a client in before the roll", func() (int64, bool) {
					h.requireSignIns(t, "before the roll")
					count := signed()
					return count, count > 0
				})
			}
			levels := []int{move.from, move.from, move.from}

			h.underSignIns(t, "the new file reached every running server", func() { h.reload(t, move.to, false, levels...) })
			for index := range levels {
				h.underSignIns(t, fmt.Sprintf("server %d restarted", index), func() { h.restart(t, index, move.to) })
				levels[index] = move.to
				h.requireLevels(t, levels...)
				if index == 0 {
					h.underSignIns(t, "another change was reloaded in the middle", func() { h.reload(t, move.to, true, levels...) })
				}
			}
			for _, service := range current {
				requireLoginLevel(t, service, move.to)
			}

			before := signed()
			h.requireSignIns(t, "after the last restart")
			if move.to == 0 {
				testwait.Until(t, "an older service to sign a client in at level 0", func() (int64, bool) {
					h.requireSignIns(t, "at level 0")
					return signed() - before, signed() > before
				})
				return
			}

			for index, service := range older {
				require.NoError(t, service.conn.ForceReconnect())
				service.awaitRefused(t, fmt.Sprintf("the hub to refuse older service %d on its next connection", index))
			}
			h.requireSignIns(t, "after the older services connected again")
			older = append(older, startOlderServiceAt(t, h.urls(0), h.keys, olderLevel))
			older[2].awaitRefused(t, "the hub to refuse an older service that starts late")
			h.requireSignIns(t, "after an older service started late")
			require.Equal(t, before, signed(), "older services signed clients in at level %d", move.to)
		})
	}
}

// TestLoginLevelHubTakesAFirstRaiseBack restarts one of three servers with the newest level, and then
// takes the level out of the file again. Where all servers read one file, another one that restarts by
// itself in between takes the level too, and keeps it until it restarts again. The login service on the
// third server signs the first server's clients in too, so a second one connects to the first server
// alone: only its own sign-ins show that a service works at the level.
func TestLoginLevelHubTakesAFirstRaiseBack(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name      string
		restarted []int
	}{
		{"one server restarted", []int{0}},
		{"another server restarted by itself", []int{0, 1}},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			h := startLevelHubs(t, noLevel)
			const own = "first-"
			first, _ := startLevelServiceAs(t, own, h.cluster.URLs()[:1], h.keys)
			third, _ := startLevelServiceAs(t, "third-", h.cluster.URLs()[2:], h.keys)
			levels := []int{noLevel, noLevel, noLevel}
			move := func(name string, level, answersAt int) {
				h.underSignIns(t, name+": the file reached every running server", func() { h.reload(t, level, false, levels...) })
				for _, index := range run.restarted {
					h.underSignIns(t, fmt.Sprintf("%s: server %d restarted", name, index), func() { h.restart(t, index, level) })
					levels[index] = level
					h.requireLevels(t, levels...)
				}
				requireLoginLevel(t, first, answersAt)
				require.Equal(t, h.cluster.URLs()[0], hubConn(t, first).ConnectedUrl())
				requireLoginLevel(t, third, 0)
				h.requireSignIns(t, name)
				testwait.Until(t, name+": the first server's own login service to sign a client in", func() (string, bool) {
					signer := signerAt(t, h.cluster.Servers[0])
					return signer, signer == sessionNamePrefix+own+"client"
				})
			}
			move("the raise", natslevel.Newest(), natslevel.Newest())
			move("the way back", noLevel, 0)
			h.requireLevels(t, noLevel, noLevel, noLevel)
		})
	}
}

func TestLoginLevelHubGivesAnOlderServiceNothingBesideTheOthersOnOneServer(t *testing.T) {
	t.Parallel()
	h := startLevelHubs(t, 1)
	only := h.cluster.URLs()[:1]
	_, decisions := startLevelService(t, only, h.keys)
	older := startOlderService(t, only, h.keys)
	older.awaitRefused(t, "the hub to refuse the older service")
	h.cluster.AwaitInterest(t, authSubject)
	h.requireSignIns(t, "with every login service on one server")
	require.Zero(t, older.signed.Load(), "the older service signed clients in at level 1")

	name := natslevel.UserName(1)
	client, err := nats.Connect(h.cluster.Servers[1].URL(), levelClient(name)...)
	require.NoError(t, err, "a client that signs in under the level's name")
	client.Close()
	require.Equal(t, 1, decisions.of(name), "the login service's decisions on the client that took the level's name")
}

// TestLoginLevelFollowARaiseAndALowering has only login services that offer both levels, as a stack does
// before its first raise.
func TestLoginLevelFollowARaiseAndALowering(t *testing.T) {
	t.Parallel()
	h := startLevelHubs(t, 0)
	h.loginTraces = &loginFallbackTraces{ctx: t.Context(), calls: map[string]*loginFallbackTrace{}}
	services := make([]*Service, 2)
	decisions := make([]*levelDecisions, 2)
	for index := range services {
		services[index], decisions[index] = startLevelServiceAs(t, "", h.urls(index), h.keys, func(name, server string, received time.Time) {
			h.loginTraces.handler(index, name, server, received)
		})
		require.Equal(t, h.cluster.URLs()[index], hubConn(t, services[index]).ConnectedUrl())
	}
	t.Cleanup(func() { h.loginTraces.print(t) })
	stop := h.signIns(t)
	for _, level := range []int{1, 0} {
		for index := range h.cluster.Servers {
			h.restart(t, index, level)
			h.requireSignIns(t, fmt.Sprintf("after server %d restarted at level %d", index, level))
		}
		for _, service := range services {
			requireLoginLevel(t, service, level)
		}
	}
	stop()
	for index, each := range decisions {
		require.Positive(t, each.total(), "login service %d signed no client in", index)
	}
}

// TestLoginLevelFollowAHubWithoutALevel has one server, since what a service holds there does not
// depend on the others.
func TestLoginLevelFollowAHubWithoutALevel(t *testing.T) {
	t.Parallel()
	for _, unleveled := range []string{"none", "none-queued"} {
		t.Run(unleveled, func(t *testing.T) {
			t.Parallel()
			followAHubWithoutALevel(t, unleveled)
		})
	}
}

func followAHubWithoutALevel(t *testing.T, unleveled string) {
	t.Helper()
	files := newLevelFiles(t)
	files.unleveled = unleveled
	server, url := testnats.StartConfig(t, "jetstream {}\n"+files.text(t, noLevel, false), []string{"-js"}, false, testnats.AwaitSeed(files.readySeed))
	service, _ := startLevelService(t, []string{url}, files.keys)
	older := startOlderService(t, []string{url}, files.keys)
	held := func(when string) {
		t.Helper()
		requireLoginLevel(t, service, 0)
		var queues []string
		for _, sub := range service.hub.left() {
			queues = append(queues, sub.sub.Queue)
		}
		require.Equal(t, []string{natslevel.Queue(0)}, queues, "%s: the queues that a ready service holds", when)
	}
	held("at first")
	require.NoError(t, hubConn(t, service).ForceReconnect())
	testwait.Until(t, "the service to connect again", func() (uint64, bool) {
		epoch, connected, _ := service.hub.Connection()
		return epoch, connected && epoch > 0
	})
	held("after a reconnect")
	require.Zero(t, older.refused.Load(), "a hub without a level refused the older service")

	require.ErrorIs(t, server.Reload(t, "jetstream {}\n"+files.text(t, 0, false)), natsserver.ErrConfigReloadNotSupported)
	held("after a reload of the first file with a level")
	server.Restart(t, "jetstream {}\n"+files.text(t, 0, false))
	held("after the restart")
}

// TestLoginLevelFollowShowsTheTag reads what the check of a raise reads: which release of the login
// service signed a client in.
func TestLoginLevelFollowShowsTheTag(t *testing.T) {
	t.Parallel()
	files := newLevelFiles(t)
	server, url := testnats.StartConfig(t, "jetstream {}\n"+files.text(t, 0, false), []string{"-js"}, false, testnats.AwaitSeed(files.readySeed))
	startLevelService(t, []string{url}, files.keys)
	older := startOlderService(t, []string{url}, files.keys)
	require.NoError(t, older.conn.FlushWithContext(testnats.Context(t)))

	services := 0
	for _, connection := range server.Connections(t) {
		if name := fmt.Sprintf("envoy-broker-callout levels=0-%d", natslevel.Newest()); connection.Name == name || strings.HasPrefix(connection.Name, name+" ") {
			services++
		}
	}
	require.Equal(t, 1, services, "the connections whose name shows the levels of this build")

	signers := func(state string) map[string]int {
		var connz natsserver.Connz
		readMonitor(t, server, "/connz?auth=1&state="+state, &connz)
		names := map[string]int{}
		for _, connection := range connz.Conns {
			if connection.Name != "client" {
				continue
			}
			names[connection.AuthorizedUser]++
			if connection.AuthorizedUser == olderUser {
				require.Empty(t, connection.Tags, "a client that the older service signed in")
				continue
			}
			require.Equal(t, sessionNamePrefix+"client", connection.AuthorizedUser)
			require.Equal(t, []string{natslevel.Tag(natslevel.Newest())}, []string(connection.Tags), "a client that this build signed in on a hub at level 0")
		}
		return names
	}
	var open []*nats.Conn
	testwait.Until(t, "each of the two services to sign a client in", func() (map[string]int, bool) {
		client, err := nats.Connect(url, levelClient("client")...)
		require.NoError(t, err)
		t.Cleanup(client.Close)
		open = append(open, client)
		names := signers("open")
		return names, len(names) == 2
	})
	want := signers("open")
	for _, client := range open {
		client.Close()
	}
	testwait.Until(t, "each client to show, once it has ended, who signed it in", func() (map[string]int, bool) {
		names := signers("closed")
		return names, maps.Equal(names, want)
	})
}

// TestLoginLevelFollowNamesEachKind signs a client of each kind in: the check of a raise reads a name of
// the form <kind>/<id> as a client that the login service admitted.
func TestLoginLevelFollowNamesEachKind(t *testing.T) {
	t.Parallel()
	files := newLevelFiles(t)
	hub := withHubTimeout(t, "jetstream {}\n"+files.text(t, 1, false), patientTimeout(t))
	server, url := testnats.StartConfig(t, hub, []string{"-js"}, false, testnats.AwaitSeed(files.readySeed))
	r := newPlacementRig(t, config.NATSServiceKinds()...)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	settings := serviceSettings(t, url, files.keys)
	settings.Services = r.services
	startServiceWith(t, settings, r.deps, Decide)

	_, err := connectSession(t, url, r.session, nil)
	require.NoError(t, err)
	users := map[string]nats.Option{natsgrant.KindClickHouse: nats.UserInfo(natscred.ClickHouseUser, r.clickHouse)}
	for _, kind := range config.NATSServiceKinds() {
		users[string(kind)] = nats.UserInfo(config.NATSService{Kind: kind}.User(), string(kind)+"-token")
	}
	for kind, user := range users {
		client, err := nats.Connect(url, user, nats.Name(kind), nats.NoReconnect(), nats.Timeout(testwait.UntilGiveUp(t)))
		require.NoError(t, err, kind)
		t.Cleanup(client.Close)
	}
	var connz natsserver.Connz
	readMonitor(t, server, "/connz?auth=1", &connz)
	admitted := 0
	for _, connection := range connz.Conns {
		if len(connection.Tags) == 0 {
			continue
		}
		admitted++
		require.Regexp(t, `^[a-z][a-z-]*/.+$`, connection.AuthorizedUser, connection.Name)
	}
	require.Equal(t, len(users)+1, admitted, "the clients that the login service signed in")
}

// TestLoginLevelFollowNamesWhomItAdmitted reads how the check of a raise tells an admitted client from a
// refused one, once each has ended: by the name tag alone, since both can present a name of the form
// <kind>/<id>. nats-server gives the user's name in the global account, and the account's in another.
func TestLoginLevelFollowNamesWhomItAdmitted(t *testing.T) {
	t.Parallel()
	files := newLevelFiles(t)
	const account = "EXAMPLE"
	server, url := testnats.StartConfig(t, "jetstream {}\naccounts { "+account+" {} }\n"+files.text(t, 1, false), []string{"-js"}, false, testnats.AwaitSeed(files.readySeed))
	settings := serviceSettings(t, url, files.keys)
	service := startServiceWith(t, settings, Deps{Metrics: NewMetrics(metrics.New())}, func(_ context.Context, _ Deps, _ []config.NATSService, req Request) (Decision, error) {
		place, admit := strings.CutSuffix(req.User, "/admitted")
		if !admit {
			return Decision{}, refuse(labelTokenNotLive, "the test refuses this client")
		}
		decision := Decision{Name: req.User, Grant: natsgrant.Permissions{Publish: []string{"client.>"}, Subscribe: []string{"_INBOX.>"}}, Expires: time.Now().Add(time.Hour)}
		if place == "listener" {
			decision.Account = account
		}
		return decision, nil
	})
	requireLoginLevel(t, service, 1)

	want := map[string]string{"session/admitted": "session/admitted", "listener/admitted": account, "session/refused": "", "listener/refused": ""}
	for user := range want {
		client, err := nats.Connect(url, levelClient(user)...)
		if strings.HasSuffix(user, "/refused") {
			require.ErrorIs(t, err, nats.ErrAuthorization, user)
			continue
		}
		require.NoError(t, err, user)
		client.Close()
	}
	ended := testwait.Until(t, "each client to end", func() (map[string]string, bool) {
		var connz natsserver.Connz
		readMonitor(t, server, "/connz?auth=1&state=closed", &connz)
		names := map[string]string{}
		for _, connection := range connz.Conns {
			if _, ours := want[connection.Name]; ours {
				require.Equal(t, connection.Name, connection.AuthorizedUser, "the user that an ended client shows")
				names[connection.Name] = connection.NameTag
			}
		}
		return names, len(names) == len(want)
	})
	require.Equal(t, want, ended, "the name tag of each ended client")
}

func TestLoginFallbackTraceControls(t *testing.T) {
	h := startLevelHubs(t, 0)
	traces := &loginFallbackTraces{ctx: t.Context(), calls: map[string]*loginFallbackTrace{}}
	startLevelServiceAs(t, "", h.urls(0), h.keys, func(name, server string, received time.Time) {
		traces.handler(0, name, server, received)
	})
	t.Cleanup(func() { traces.print(t) })
	h.cluster.AwaitInterest(t, authSubject)

	live := traces.begin(h, h.cluster.Servers[0].URL(), "control accepted by real authorization")
	options := append(levelClient("client"), live.option)
	client, err := nats.Connect(h.cluster.Servers[0].URL(), options...)
	require.NoError(t, err)
	client.Close()
	live.mu.Lock()
	observed := slices.Clone(live.events)
	live.mu.Unlock()
	var phases []string
	for _, event := range observed {
		if !strings.HasPrefix(event.Phase, "queue snapshot") {
			phases = append(phases, event.Phase)
		}
	}
	require.Equal(t, []string{"fallback began", "dial", "TCP connected", "read INFO", "write CONNECT", "signer decoded request", "read PONG"}, phases)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()
	closed := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			err = conn.Close()
		}
		closed <- err
	}()
	cut := traces.begin(h, listener.Addr().String(), "control closes before INFO")
	options = append(levelClient("client"), cut.option)
	_, err = nats.Connect("nats://"+listener.Addr().String(), options...)
	require.ErrorIs(t, err, io.EOF)
	require.NoError(t, <-closed)
	cut.mu.Lock()
	observed = slices.Clone(cut.events)
	cut.mu.Unlock()
	phases = phases[:0]
	for _, event := range observed {
		if !strings.HasPrefix(event.Phase, "queue snapshot") {
			phases = append(phases, event.Phase)
		}
	}
	require.Equal(t, []string{"fallback began", "dial", "TCP connected", "read error"}, phases)
}
