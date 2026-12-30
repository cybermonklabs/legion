//go:build linux

package holddriver

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
)

const (
	maxReplicaProbeDials = 48
	decisionsMetric      = "broker_nats_callout_decisions_total"
)

func (s *stack) scrapeCounters(ctx context.Context, rep *brokerReplica, metric string, key func(string) string) (map[string]uint64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+rep.metricsAddr+"/metrics", nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("scrape metrics from %s (%s): %w", rep.name, rep.metricsAddr, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("metrics %s HTTP %d", rep.name, resp.StatusCode)
	}
	out := map[string]uint64{}
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cut := strings.LastIndexByte(line, ' ')
		if cut < 0 {
			continue
		}
		series := line[:cut]
		inner, ok := strings.CutPrefix(series, metric+"{")
		if !ok || !strings.HasSuffix(inner, "}") {
			continue
		}
		labels := strings.TrimSuffix(inner, "}")
		val, err := strconv.ParseFloat(strings.TrimSpace(line[cut+1:]), 64)
		if err != nil {
			continue
		}
		out[key(labels)] = uint64(val)
	}
	return out, nil
}

func normalizeDecisionLabels(raw string) string {
	var kind, outcome, reason string
	for _, part := range strings.Split(raw, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		v = strings.Trim(v, `"`)
		switch k {
		case "kind":
			kind = v
		case "outcome":
			outcome = v
		case "reason":
			reason = v
		}
	}
	return fmt.Sprintf("kind=%s,outcome=%s,reason=%s", kind, outcome, reason)
}

func (s *stack) snapshotDecisions(ctx context.Context) (map[string]map[string]uint64, error) {
	return s.snapshotCounters(ctx, decisionsMetric, normalizeDecisionLabels)
}

func (s *stack) snapshotDrops(ctx context.Context) (map[string]map[string]uint64, error) {
	return s.snapshotCounters(ctx, "broker_nats_callout_dropped_total", func(labels string) string { return labels })
}

func (s *stack) snapshotCounters(ctx context.Context, metric string, key func(string) string) (map[string]map[string]uint64, error) {
	out := make(map[string]map[string]uint64, len(s.replicas))
	for _, rep := range s.replicas {
		d, err := s.scrapeCounters(ctx, rep, metric, key)
		if err != nil {
			return nil, err
		}
		out[rep.name] = d
	}
	return out, nil
}

func diffDecisions(before, after map[string]map[string]uint64) map[string]map[string]uint64 {
	deltas := map[string]map[string]uint64{}
	for rep, am := range after {
		bm := before[rep]
		dm := map[string]uint64{}
		for k, av := range am {
			bv := bm[k]
			if av > bv {
				dm[k] = av - bv
			}
		}
		deltas[rep] = dm
	}
	return deltas
}

func decisionDelta(deltas map[string]map[string]uint64, replica, kind, outcome, reason string) uint64 {
	key := fmt.Sprintf("kind=%s,outcome=%s,reason=%s", kind, outcome, reason)
	return deltas[replica][key]
}

func replicaTotalDelta(deltas map[string]map[string]uint64, replica string) uint64 {
	var total uint64
	for _, v := range deltas[replica] {
		total += v
	}
	return total
}

func (s *stack) readServerVarz(ctx context.Context, idx int) (writerhold.Varz, error) {
	var v writerhold.Varz
	mon := writerhold.NewHTTPMonitor(fmt.Sprintf("http://127.0.0.1:%d", s.servers[idx].monitorPort), s.httpClient)
	if err := mon.Get(ctx, "/varz", &v); err != nil {
		return writerhold.Varz{}, fmt.Errorf("read /varz on %s: %w", s.servers[idx].name, err)
	}
	return v, nil
}

func (s *stack) readServerConnz(ctx context.Context, idx int) (writerhold.Connz, error) {
	var c writerhold.Connz
	mon := writerhold.NewHTTPMonitor(fmt.Sprintf("http://127.0.0.1:%d", s.servers[idx].monitorPort), s.httpClient)
	if err := mon.Get(ctx, "/connz?auth=1&state=open&limit=1024&offset=0", &c); err != nil {
		return writerhold.Connz{}, fmt.Errorf("read /connz on %s: %w", s.servers[idx].name, err)
	}
	return c, nil
}

func (s *stack) readAllConnz(ctx context.Context) (map[string]writerhold.Connz, error) {
	out := make(map[string]writerhold.Connz, len(s.servers))
	for i, srv := range s.servers {
		c, err := s.readServerConnz(ctx, i)
		if err != nil {
			return nil, err
		}
		out[srv.name] = c
	}
	return out, nil
}

type serverProbeObservation struct {
	Server         string `json:"server"`
	Dials          int    `json:"dials"`
	Admitted       int    `json:"admitted"`
	Refused        int    `json:"refused"`
	AuthorizedUser string `json:"authorized_user,omitempty"`
	WriteSucceeded bool   `json:"write_succeeded"`
	WriteSeq       uint64 `json:"write_seq,omitempty"`
	LastError      string `json:"last_error,omitempty"`
}

type clusterProbeResult struct {
	Servers             map[string]*serverProbeObservation `json:"servers"`
	ReplicaDeltas       map[string]map[string]uint64       `json:"replica_deltas"`
	AllServersProbed    bool                               `json:"all_servers_probed"`
	AllServersRefused   bool                               `json:"all_servers_refused"`
	AllReplicasObserved bool                               `json:"all_replicas_observed"`
	AnyAdmitted         bool                               `json:"any_admitted"`
	AnyWriteSucceeded   bool                               `json:"any_write_succeeded"`
	AnyRefused          bool                               `json:"any_refused"`
	TotalDials          int                                `json:"total_dials"`
}

// summarize sets the aggregate of r's observations: AllServersProbed when every declared server
// was dialled; AllServersRefused when every declared server was dialled and refused every dial, so
// a dial that failed without an authorization refusal (a server that is down, a refused TCP
// connect) refuses nothing; and AllReplicasObserved when every auth replica's decisions advanced.
func (r *clusterProbeResult) summarize(servers, replicas []string) {
	r.AllServersProbed, r.AllServersRefused = true, true
	for _, name := range servers {
		obs := r.Servers[name]
		if obs == nil || obs.Dials == 0 {
			r.AllServersProbed, r.AllServersRefused = false, false
			continue
		}
		if obs.Refused != obs.Dials {
			r.AllServersRefused = false
		}
	}
	r.AllReplicasObserved = allReplicasDecided(r.ReplicaDeltas, replicas)
}

// unrefused names each server of r that did not refuse every dial: its refusals, its dials and its
// last dial's error.
func (r *clusterProbeResult) unrefused() string {
	var named []string
	for _, name := range sortedMapKeys(r.Servers) {
		if obs := r.Servers[name]; obs.Dials == 0 || obs.Refused != obs.Dials {
			named = append(named, fmt.Sprintf("%s refused %d of %d dials (last error %q)", name, obs.Refused, obs.Dials, obs.LastError))
		}
	}
	return strings.Join(named, "; ")
}

// allReplicasDecided reports whether each of replicas made a decision in deltas.
func allReplicasDecided(deltas map[string]map[string]uint64, replicas []string) bool {
	for _, replica := range replicas {
		if replicaTotalDelta(deltas, replica) == 0 {
			return false
		}
	}
	return true
}

func (s *stack) serverNames() []string {
	names := make([]string, len(s.servers))
	for i, srv := range s.servers {
		names[i] = srv.name
	}
	return names
}

func (s *stack) replicaNames() []string {
	names := make([]string, len(s.replicas))
	for i, rep := range s.replicas {
		names[i] = rep.name
	}
	return names
}

// probeAllServersAndReplicas dials every declared NATS server as CONNECT user user with token and
// continues within a bounded dial count until every auth replica's broker_nats_callout_decisions_total
// counter has advanced. When a dial is admitted and writeKey is non-empty, it inspects /connz
// for authorized_user and attempts a KV write to bus.SessionBucket to establish observable state.
func (s *stack) probeAllServersAndReplicas(ctx context.Context, user, token, clientName, writeKey string) (clusterProbeResult, error) {
	before, err := s.snapshotDecisions(ctx)
	if err != nil {
		return clusterProbeResult{}, err
	}
	res := clusterProbeResult{
		Servers: make(map[string]*serverProbeObservation, len(s.servers)),
	}
	for _, srv := range s.servers {
		res.Servers[srv.name] = &serverProbeObservation{Server: srv.name}
	}
	replicas := s.replicaNames()

	var latestDeltas map[string]map[string]uint64
	for dial := range maxReplicaProbeDials {
		srvIdx := dial % len(s.servers)
		srv := s.servers[srvIdx]
		obs := res.Servers[srv.name]
		obs.Dials++
		res.TotalDials++

		nc, dialErr := s.connectWithToken(ctx, s.serverURL(srvIdx), token, clientName, nats.UserInfo(user, token), nats.NoReconnect())
		if dialErr == nil {
			obs.Admitted++
			res.AnyAdmitted = true
			if cid, cidErr := nc.GetClientID(); cidErr == nil {
				if cz, cerr := s.readServerConnz(ctx, srvIdx); cerr == nil {
					for _, c := range cz.Connections {
						if c.CID == cid {
							obs.AuthorizedUser = c.AuthorizedUser
							break
						}
					}
				}
			}
			if writeKey != "" {
				if js, jerr := jetstream.New(nc); jerr == nil {
					if kv, kerr := js.KeyValue(ctx, bus.SessionBucket); kerr == nil {
						key := fmt.Sprintf("%s-%s-%d", writeKey, srv.name, dial)
						if seq, perr := kv.Put(ctx, key, []byte("probe-write")); perr == nil {
							obs.WriteSucceeded = true
							obs.WriteSeq = seq
							res.AnyWriteSucceeded = true
						} else {
							obs.LastError = perr.Error()
						}
					} else {
						obs.LastError = kerr.Error()
					}
				} else {
					obs.LastError = jerr.Error()
				}
			}
			nc.Close()
		} else {
			if errors.Is(dialErr, nats.ErrAuthorization) {
				obs.Refused++
				res.AnyRefused = true
			}
			obs.LastError = dialErr.Error()
		}

		after, serr := s.snapshotDecisions(ctx)
		if serr != nil {
			return clusterProbeResult{}, serr
		}
		latestDeltas = diffDecisions(before, after)
		if dial+1 >= len(s.servers) && allReplicasDecided(latestDeltas, replicas) {
			break
		}
	}

	res.ReplicaDeltas = latestDeltas
	res.summarize(s.serverNames(), replicas)
	return res, nil
}

func readTokenFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

// pongForwarder proxies TCP connections to one NATS server and executes onFirstPong
// synchronously after the server emits its first PONG\r\n (confirming the auth callout
// has already authorized the connecting client) and before forwarding that PONG\r\n.
type pongForwarder struct {
	ln          net.Listener
	target      string
	onFirstPong func() error
	once        sync.Once
	triggered   atomic.Bool
	mu          sync.Mutex
	hookErr     error
	wg          sync.WaitGroup
}

func startPongForwarder(target string, onFirstPong func() error) (*pongForwarder, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen pong forwarder: %w", err)
	}
	f := &pongForwarder{
		ln:          ln,
		target:      target,
		onFirstPong: onFirstPong,
	}
	f.wg.Add(1)
	go f.acceptLoop()
	return f, nil
}

func (f *pongForwarder) addr() string {
	return f.ln.Addr().String()
}

func (f *pongForwarder) close() {
	_ = f.ln.Close()
	f.wg.Wait()
}

func (f *pongForwarder) result() (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.triggered.Load(), f.hookErr
}

func (f *pongForwarder) acceptLoop() {
	defer f.wg.Done()
	for {
		client, err := f.ln.Accept()
		if err != nil {
			return
		}
		f.wg.Add(1)
		go func(c net.Conn) {
			defer f.wg.Done()
			f.handleConn(c)
		}(client)
	}
}

func (f *pongForwarder) handleConn(client net.Conn) {
	defer func() { _ = client.Close() }()
	upstream, err := net.DialTimeout("tcp4", f.target, 5*time.Second)
	if err != nil {
		return
	}
	defer func() { _ = upstream.Close() }()

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(upstream, client)
		if tc, ok := upstream.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()

	reader := bufio.NewReader(upstream)
	for {
		line, rerr := reader.ReadBytes('\n')
		if len(line) > 0 {
			isPong := string(line) == "PONG\r\n"
			if isPong {
				f.once.Do(func() {
					err := f.onFirstPong()
					f.mu.Lock()
					f.hookErr = err
					f.mu.Unlock()
					f.triggered.Store(true)
				})
			}
			if _, werr := client.Write(line); werr != nil {
				break
			}
			if isPong {
				_, _ = io.Copy(client, reader)
				break
			}
		}
		if rerr != nil {
			break
		}
	}
	if tc, ok := client.(*net.TCPConn); ok {
		_ = tc.CloseWrite()
	}
	<-done
}

type connectObservation struct {
	Attempt int
	Deltas  map[string]map[string]uint64
}
