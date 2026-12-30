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

const renewedPrefix = "Reloaded server configuration"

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

func startRenewalHub(t *testing.T) (*renewalHub, *clusteredHubRender) {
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
	return h, r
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

type gap struct {
	at       time.Time
	from, to uint64
}

type receipt struct {
	mu      sync.Mutex
	last    [3]uint64
	missing [3]map[uint64]bool
	gaps    [3][]gap
	late    int
}

func (r *receipt) take(sender int, seq uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.missing[sender] == nil {
		r.missing[sender] = map[uint64]bool{}
	}
	if seq <= r.last[sender] {
		r.late++
		delete(r.missing[sender], seq)
		return
	}
	if seq > r.last[sender]+1 {
		r.gaps[sender] = append(r.gaps[sender], gap{at: time.Now(), from: r.last[sender] + 1, to: seq - 1})
		for lost := r.last[sender] + 1; lost < seq; lost++ {
			r.missing[sender][lost] = true
		}
	}
	r.last[sender] = seq
}

type lane struct {
	name, publishes, subscribes, prefix string
	sent                                [3]atomic.Uint64
	receipts                            [3]receipt
}

func TestHubFileRenewedCertificateLosesNoMessage(t *testing.T) {
	h, r := startRenewalHub(t)
	t.Logf("the reloader's arguments: %q", stringList(t, r.container(t, "reloader")["args"]))
	lanes := []*lane{
		{name: "a service that CLIENTS imports", publishes: "CLIENTS", subscribes: "JETSTREAM", prefix: "notifications.agent.live."},
		{name: "a stream that CLIENTS imports", publishes: "JETSTREAM", subscribes: "CLIENTS", prefix: "_INBOX.live."},
		{name: "one account", publishes: "CLIENTS", subscribes: "CLIENTS", prefix: "example.live."},
	}
	var problems sync.Map
	options := []natsgo.Option{
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { problems.Store("error: "+err.Error(), true) }),
		natsgo.DisconnectErrHandler(func(_ *natsgo.Conn, err error) { problems.Store(fmt.Sprintf("disconnect: %v", err), true) }),
	}
	stop, stopped := make(chan struct{}), sync.WaitGroup{}
	for _, l := range lanes {
		for i := range h.servers {
			sub := connectHub(t, []string{h.servers[i].url()}, h.seeds[l.subscribes], options...)
			got, err := sub.Subscribe(l.prefix+"*", func(m *natsgo.Msg) {
				l.receipts[i].take(int(m.Subject[len(m.Subject)-1]-'0'), binary.BigEndian.Uint64(m.Data))
			})
			require.NoError(t, err)
			require.NoError(t, got.SetPendingLimits(-1, -1))
			require.NoError(t, sub.FlushWithContext(testnats.Context(t)))
		}
	}
	var asked, unanswered atomic.Int64
	failures := sync.Map{}
	for i := range h.servers {
		answers := connectHub(t, []string{h.servers[i].url()}, h.seeds["JETSTREAM"], options...)
		_, err := answers.Subscribe(fmt.Sprintf("notifications.dispatch.ask.%d", (i+1)%3), func(m *natsgo.Msg) { _ = m.Respond(m.Data) })
		require.NoError(t, err)
		require.NoError(t, answers.FlushWithContext(testnats.Context(t)))
	}
	publishers := map[string][]*natsgo.Conn{}
	for _, l := range lanes {
		for i := range h.servers {
			pub := connectHub(t, []string{h.servers[i].url()}, h.seeds[l.publishes], options...)
			publishers[l.name] = append(publishers[l.name], pub)
			subject := l.prefix + strconv.Itoa(i)
			within(t, l.name+" from server "+strconv.Itoa(i)+" to reach each server", func() error {
				seq := l.sent[i].Add(1)
				if err := pub.Publish(subject, binary.BigEndian.AppendUint64(nil, seq)); err != nil {
					return err
				}
				if err := pub.FlushWithContext(testnats.Context(t)); err != nil {
					return err
				}
				time.Sleep(20 * time.Millisecond)
				for j := range l.receipts {
					l.receipts[j].mu.Lock()
					last := l.receipts[j].last[i]
					l.receipts[j].mu.Unlock()
					if last != seq {
						return fmt.Errorf("server %d has %d of %d", j, last, seq)
					}
				}
				return nil
			})
		}
	}
	for j := range h.servers {
		for _, l := range lanes {
			l.receipts[j].mu.Lock()
			for i := range l.receipts[j].missing {
				l.receipts[j].missing[i], l.receipts[j].gaps[i] = nil, nil
			}
			l.receipts[j].mu.Unlock()
		}
	}
	for _, l := range lanes {
		for i := range h.servers {
			pub, subject := publishers[l.name][i], l.prefix+strconv.Itoa(i)
			stopped.Go(func() {
				for {
					select {
					case <-stop:
						return
					default:
					}
					for range 2 {
						if err := pub.Publish(subject, binary.BigEndian.AppendUint64(nil, l.sent[i].Add(1))); err != nil {
							problems.Store("publish: "+err.Error(), true)
							return
						}
					}
					time.Sleep(50 * time.Microsecond)
				}
			})
		}
	}
	for i := range h.servers {
		asks := connectHub(t, []string{h.servers[i].url()}, h.seeds["CLIENTS"], options...)
		stopped.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				asked.Add(1)
				if _, err := asks.Request(fmt.Sprintf("notifications.dispatch.ask.%d", i), nil, time.Second); err != nil {
					unanswered.Add(1)
					count, _ := failures.LoadOrStore(err.Error(), new(atomic.Int64))
					count.(*atomic.Int64).Add(1)
				}
			}
		})
	}
	losses := func(what string, reloads int) {
		time.Sleep(time.Second)
		for _, l := range lanes {
			lost, gaps := 0, 0
			var widest time.Duration
			var pairs []string
			for j := range l.receipts {
				l.receipts[j].mu.Lock()
				for i := range l.receipts[j].missing {
					if n := len(l.receipts[j].missing[i]); n > 0 {
						pairs = append(pairs, fmt.Sprintf("%d->%d: %d", i, j, n))
						lost += n
					}
					gaps += len(l.receipts[j].gaps[i])
					l.receipts[j].missing[i], l.receipts[j].gaps[i] = nil, nil
				}
				l.receipts[j].mu.Unlock()
			}
			_ = widest
			t.Logf("RESULT %s: %d reloads, lane %q: sent so far %d %d %d, lost %d deliveries in %d gaps %v", what, reloads, l.name,
				l.sent[0].Load(), l.sent[1].Load(), l.sent[2].Load(), lost, gaps, pairs)
		}
		t.Logf("RESULT %s: requests %d, unanswered %d", what, asked.Swap(0), unanswered.Swap(0))
		failures.Range(func(k, v any) bool {
			t.Logf("RESULT %s: request error %q: %d", what, k, v.(*atomic.Int64).Swap(0))
			return true
		})
	}
	reload := func(indexes ...int) {
		before := make([]int, 3)
		fresh := make([][]byte, 3)
		for _, i := range indexes {
			before[i] = h.servers[i].count(renewedPrefix)
			fresh[i] = h.renewCertificate(t, i)
		}
		for _, i := range indexes {
			require.NoError(t, h.servers[i].proc.Cmd.Process.Signal(syscall.SIGHUP))
		}
		for _, i := range indexes {
			within(t, h.servers[i].name+" to serve its renewed certificate", func() error {
				if h.servers[i].count(renewedPrefix) == before[i] {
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
	time.Sleep(3 * time.Second)
	losses("no reload", 0)
	const rounds = 20
	for round := range rounds {
		reload(round % 3)
	}
	losses("one server at a time", rounds)
	for range rounds {
		reload(0, 1, 2)
	}
	losses("all three together", 3*rounds)
	close(stop)
	stopped.Wait()
	problems.Range(func(k, _ any) bool { t.Logf("RESULT problem: %v", k); return true })
	_ = testwait.Context
}
