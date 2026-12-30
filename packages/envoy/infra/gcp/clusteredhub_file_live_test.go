//go:build natslive

package gcp_test

import (
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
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

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	renewals   = 20
	configLoad = "Reloaded server configuration"
)

type renewalHub struct {
	servers  []*hubServer
	certDirs []string
	wsPorts  []int
	host     string
	seeds    map[string]string
}

func editedOnce(t *testing.T, text, from, to string) string {
	t.Helper()
	require.Equal(t, 1, strings.Count(text, from), "the text holds %q once", from)
	return strings.Replace(text, from, to, 1)
}

func startRenewalHub(t *testing.T) *renewalHub {
	t.Helper()
	args := accountLayoutArgs()
	args.AccountLayout = string(natslayout.StepFirstHold)
	require.NoError(t, json.Unmarshal([]byte(`{"websocket":{"hostname":"nats.internal.example","tlsSecretName":"nats-websocket-tls"}}`), args))
	r := renderClusteredHubArgs(t, liveHubKeys{}, args)
	h := &renewalHub{host: testport.LoopbackIP().String(), seeds: map[string]string{}}
	jetStreamSeed, jetStreamUser := testnats.User(t)
	clientsSeed, clientsUser := testnats.User(t)
	h.seeds["JETSTREAM"], h.seeds["CLIENTS"] = jetStreamSeed, clientsSeed
	r.authConf = editedOnce(t, r.authConf, "  JETSTREAM {\n", fmt.Sprintf("  JETSTREAM {\n    users: [\n      {\"nkey\": %q}\n    ]\n", jetStreamUser))
	r.authConf = editedOnce(t, r.authConf, "  CLIENTS {\n    users: [\n", fmt.Sprintf("  CLIENTS {\n    users: [\n      {\"nkey\": %q}\n", clientsUser))
	r.authConf = editedOnce(t, r.authConf, "auth_users: [", fmt.Sprintf("auth_users: [%q, %q, ", jetStreamUser, clientsUser))
	natsServer := hubFixturePath(t, natsServerTool)
	h.wsPorts = reservePortsOn(t, h.host, 3)
	for range 3 {
		dir, _ := websocketTLS(t)
		h.certDirs = append(h.certDirs, dir)
	}
	h.servers = startHubServers(t, "the hub's three servers", h.host, 3, func(ports []int) []*hubServer {
		servers := make([]*hubServer, 3)
		for i := range servers {
			text := strings.ReplaceAll(r.natsConf, "/etc/nats-certs/websocket", h.certDirs[i])
			text = editedOnce(t, text, `"port": 8080`, fmt.Sprintf(`"host": %q, "port": %d`, h.host, h.wsPorts[i]))
			servers[i] = r.newHubServer(t, fmt.Sprintf("%s-%d", r.release, i), natsServer, text, h.host, ports[3*i:3*i+3])
			servers[i].peers = servers
		}
		return servers
	})
	for _, s := range h.servers {
		within(t, s.name+" to have a route to each of the two others", func() error {
			remotes, err := s.routeRemotes()
			if err == nil && len(remotes) != 2 {
				return fmt.Errorf("routes to %v", remotes)
			}
			return err
		})
	}
	return h
}

func (h *renewalHub) accounts(t *testing.T) [3][]string {
	t.Helper()
	var accounts [3][]string
	for i, s := range h.servers {
		var held struct {
			Accounts []string `json:"accounts"`
		}
		require.NoError(t, s.monitorJSON("/accountz", &held))
		require.Contains(t, held.Accounts, "CLIENTS")
		accounts[i] = slices.Sorted(slices.Values(held.Accounts))
	}
	return accounts
}

func (h *renewalHub) renewCertificate(t *testing.T, i int) []byte {
	t.Helper()
	fresh, _ := websocketTLS(t)
	var certificate []byte
	for _, name := range []string{"tls.key", "tls.crt"} {
		text, err := os.ReadFile(filepath.Join(fresh, name))
		require.NoError(t, err)
		writeAtomically(t, filepath.Join(h.certDirs[i], name), string(text))
		if name == "tls.crt" {
			block, _ := pem.Decode(text)
			require.NotNil(t, block)
			certificate = block.Bytes
		}
	}
	return certificate
}

func (h *renewalHub) served(i int) ([]byte, error) {
	conn, err := tls.Dial("tcp", net.JoinHostPort(h.host, strconv.Itoa(h.wsPorts[i])), &tls.Config{InsecureSkipVerify: true, ServerName: "nats.internal.example"})
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	return conn.ConnectionState().PeerCertificates[0].Raw, nil
}

func (h *renewalHub) reload(t *testing.T, indexes ...int) {
	t.Helper()
	var before [3]int
	var fresh [3][]byte
	for _, i := range indexes {
		before[i], fresh[i] = h.servers[i].count(configLoad), h.renewCertificate(t, i)
	}
	for _, i := range indexes {
		require.NoError(t, h.servers[i].proc.Cmd.Process.Signal(syscall.SIGHUP))
	}
	for _, i := range indexes {
		within(t, h.servers[i].name+" to serve its renewed certificate", func() error {
			if h.servers[i].count(configLoad) == before[i] {
				return errors.New("no reload yet")
			}
			served, err := h.served(i)
			if err == nil && !bytes.Equal(served, fresh[i]) {
				err = errors.New("the old certificate")
			}
			return err
		})
	}
}

// faults holds what went wrong beside a test's own steps, so that the test ends at the first of them.
type faults struct {
	mu   sync.Mutex
	seen []string
}

func (f *faults) add(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, fmt.Sprintf(format, args...))
}

func (f *faults) requireNone(t *testing.T, during string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	require.Empty(t, f.seen[:min(len(f.seen), 10)], "%s: the first of %d", during, len(f.seen))
}

type renewalLane struct {
	name, publishes, subscribes, prefix string
	sent                                [3]atomic.Uint64
	last                                [3][3]atomic.Uint64
	again                               atomic.Int64
}

// TestHubFileRenewedCertificateLosesNoMessage renews the WebSocket certificate of a hub with accounts while
// clients on each server publish to, and ask, clients on each server, within an account and between two.
// The servers reload one at a time and then all together. Each message arrives, and arrives once: a server
// that holds the old and the new way to an account together sends it twice. Each question has its answer, no
// client loses its connection, and each server has the accounts that it had before.
func TestHubFileRenewedCertificateLosesNoMessage(t *testing.T) {
	h := startRenewalHub(t)
	accounts := h.accounts(t)
	wrong := &faults{}
	connect := func(server int, account string) *natsgo.Conn {
		return connectHub(t, []string{h.servers[server].url()}, h.seeds[account],
			natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
				wrong.add("a client of server %d: %v", server, err)
			}),
			natsgo.DisconnectErrHandler(func(c *natsgo.Conn, err error) {
				if !c.IsClosed() {
					wrong.add("a client of server %d lost its connection: %v", server, err)
				}
			}))
	}
	lanes := []*renewalLane{
		{name: "a service that CLIENTS imports", publishes: "CLIENTS", subscribes: "JETSTREAM", prefix: "notifications.agent.live."},
		{name: "a stream that CLIENTS imports", publishes: "JETSTREAM", subscribes: "CLIENTS", prefix: "_INBOX.live."},
		{name: "one account", publishes: "CLIENTS", subscribes: "CLIENTS", prefix: "example.live."},
	}
	for _, l := range lanes {
		for to := range h.servers {
			sub := connect(to, l.subscribes)
			got, err := sub.Subscribe(l.prefix+"*", func(m *natsgo.Msg) {
				from, seq := int(m.Subject[len(m.Subject)-1]-'0'), binary.BigEndian.Uint64(m.Data)
				switch last := l.last[to][from].Load(); {
				case seq <= last:
					l.again.Add(1)
					return
				case seq > last+1 && last > 0:
					wrong.add("%s: %d to %d of server %d did not reach server %d", l.name, last+1, seq-1, from, to)
				}
				l.last[to][from].Store(seq)
			})
			require.NoError(t, err)
			require.NoError(t, got.SetPendingLimits(-1, -1))
			require.NoError(t, sub.FlushWithContext(testnats.Context(t)))
		}
	}
	for i := range h.servers {
		answers := connect(i, "JETSTREAM")
		_, err := answers.Subscribe(fmt.Sprintf("notifications.dispatch.ask.%d", (i+1)%3), func(m *natsgo.Msg) { _ = m.Respond(m.Data) })
		require.NoError(t, err)
		require.NoError(t, answers.FlushWithContext(testnats.Context(t)))
	}

	requireClean := func(during string) {
		t.Helper()
		for _, l := range lanes {
			if again := l.again.Load(); again > 0 {
				t.Errorf("%s: %s: second copies: %d", during, l.name, again)
			}
		}
		wrong.requireNone(t, during)
		if t.Failed() {
			t.FailNow()
		}
	}
	arrived := func() error {
		for _, l := range lanes {
			for to := range l.last {
				for from := range l.last[to] {
					if last, sent := l.last[to][from].Load(), l.sent[from].Load(); last != sent {
						return fmt.Errorf("%s: server %d has %d of the %d of server %d", l.name, to, last, sent, from)
					}
				}
			}
		}
		return nil
	}
	stop, clients := make(chan struct{}), sync.WaitGroup{}
	running := func() bool {
		select {
		case <-stop:
			return false
		default:
			return true
		}
	}
	var publishing []func()
	for _, l := range lanes {
		for from := range h.servers {
			pub, subject := connect(from, l.publishes), l.prefix+strconv.Itoa(from)
			send := func() error { return pub.Publish(subject, binary.BigEndian.AppendUint64(nil, l.sent[from].Add(1))) }
			within(t, l.name+" from server "+strconv.Itoa(from)+" to reach each server", func() error {
				if err := errors.Join(send(), pub.FlushWithContext(testnats.Context(t))); err != nil {
					return err
				}
				testwait.Pause(20 * time.Millisecond)
				for to := range l.last {
					if last, sent := l.last[to][from].Load(), l.sent[from].Load(); last != sent {
						return fmt.Errorf("server %d has %d of %d", to, last, sent)
					}
				}
				return nil
			})
			publishing = append(publishing, func() {
				for running() {
					if err := errors.Join(send(), send()); err != nil {
						wrong.add("%s from server %d: %v", l.name, from, err)
						return
					}
					testwait.Pause(50 * time.Microsecond)
				}
				if err := pub.FlushWithContext(testnats.Context(t)); err != nil {
					wrong.add("%s from server %d: %v", l.name, from, err)
				}
			})
		}
	}
	var asked atomic.Int64
	for i := range h.servers {
		asks := connect(i, "CLIENTS")
		ask := func() error {
			_, err := asks.RequestWithContext(testnats.Context(t), fmt.Sprintf("notifications.dispatch.ask.%d", i), nil)
			return err
		}
		within(t, "an answer to a client of server "+strconv.Itoa(i), ask)
		publishing = append(publishing, func() {
			for running() {
				if err := ask(); err != nil {
					wrong.add("question %d, of server %d: %v", asked.Load(), i, err)
					return
				}
				asked.Add(1)
			}
		})
	}
	wrong.mu.Lock()
	wrong.seen = nil
	wrong.mu.Unlock()

	for _, run := range publishing {
		clients.Go(run)
	}
	ended := sync.OnceFunc(func() {
		close(stop)
		clients.Wait()
	})
	defer ended()
	testwait.Pause(time.Second)
	requireClean("before a certificate is renewed")
	for round := range renewals {
		h.reload(t, round%3)
		requireClean(fmt.Sprintf("renewal %d, of server %d alone", round, round%3))
	}
	for round := range renewals {
		h.reload(t, 0, 1, 2)
		requireClean(fmt.Sprintf("renewal %d, of all three together", round))
	}
	ended()
	within(t, "the last message of each client to arrive", arrived)
	testwait.Pause(time.Second)
	requireClean("after the last renewal")
	require.Equal(t, accounts, h.accounts(t))
	for _, l := range lanes {
		t.Logf("%s: %d, %d and %d messages", l.name, l.sent[0].Load(), l.sent[1].Load(), l.sent[2].Load())
	}
	t.Logf("%d questions, each with its answer", asked.Load())
}
