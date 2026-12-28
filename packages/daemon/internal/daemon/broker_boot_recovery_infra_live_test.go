//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	bootRegistrarAccount  = "system:serviceaccount:fixture-system:fixture-daemon"
	bootUnlistedAccount   = "system:serviceaccount:fixture-system:fixture-unlisted"
	bootWorkerAccount     = "system:serviceaccount:fixture-workers:fixture-worker"
	bootDispatchAccount   = "system:serviceaccount:fixture-dispatch:fixture-dispatch"
	bootBrokerAudience    = "fixture-broker"
	bootExchangeAudience  = "fixture-exchange"
	bootFixtureProject    = "EXAMPLE"
	bootOperator          = "operator@example.com"
	bootRegistrationPath  = "/v1/oauth/exchange/pod-sessions"
	bootIntrospectionPath = "/v1/oauth/introspect"
	bootTokenPath         = "/v1/oauth/token"
	bootDaemonSource      = "198.18.0.1"
	bootDispatchSource    = "198.18.0.2"
	bootControlSource     = "198.18.0.3"
	bootDispatchDeadline  = 5 * time.Second
	bootDeadlineSlack     = 500 * time.Millisecond
)

type bootRequest struct {
	ID                                              int64
	Phase, Operation, Caller, Process, Source, Code string
	Pod, Session, Key                               string
	Generation                                      uint64
	Start, End, Deadline                            time.Time
	Status                                          int
	Held, DeadlineReached                           bool
}

type bootTraffic struct {
	mu       sync.Mutex
	requests []bootRequest
	next     atomic.Int64
}

func (b *bootTraffic) add(request bootRequest) {
	b.mu.Lock()
	b.requests = append(b.requests, request)
	b.mu.Unlock()
}

func (b *bootTraffic) snapshot() []bootRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]bootRequest(nil), b.requests...)
}

func (b *bootTraffic) save(t *testing.T, path string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Error(err)
		return
	}
	w := csv.NewWriter(f)
	_ = w.Write([]string{"operation", "caller", "start", "duration_seconds", "deadline", "status", "phase", "id", "code",
		"deadline_reached", "held", "process", "source", "pod", "session", "generation", "key"})
	for _, r := range b.snapshot() {
		deadline := ""
		if !r.Deadline.IsZero() {
			deadline = r.Deadline.UTC().Format(time.RFC3339Nano)
		}
		_ = w.Write([]string{r.Operation, r.Caller, r.Start.UTC().Format(time.RFC3339Nano),
			strconv.FormatFloat(r.End.Sub(r.Start).Seconds(), 'f', 6, 64), deadline, strconv.Itoa(r.Status),
			r.Phase, strconv.FormatInt(r.ID, 10), r.Code, strconv.FormatBool(r.DeadlineReached), strconv.FormatBool(r.Held),
			r.Process, r.Source, r.Pod, r.Session, strconv.FormatUint(r.Generation, 10), r.Key})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		t.Error(err)
	}
	if err := f.Close(); err != nil {
		t.Error(err)
	}
}

func bootOperation(path string) string {
	switch path {
	case bootRegistrationPath:
		return "registration"
	case bootIntrospectionPath:
		return "introspection"
	case bootTokenPath:
		return "exchange"
	default:
		return strings.TrimPrefix(path, "/")
	}
}

type bootTransport struct {
	base                                  http.RoundTripper
	traffic                               *bootTraffic
	diagnostics                           *bootDiagnostics
	caller, process, source, session, key string
	limit                                 time.Duration
	failed                                func(error)
}

func (b bootTransport) RoundTrip(in *http.Request) (*http.Response, error) {
	id := b.traffic.next.Add(1)
	returned := &atomic.Bool{}
	trace := &bootCallTrace{}
	out := in.Clone(trace.withContext(context.WithValue(in.Context(), bootDiagnosticCallKey{}, bootDiagnosticCall{
		requestID: id, caller: b.caller, process: b.process, returned: returned,
	})))
	if requestID, ok := in.Context().Value(bootDiagnosticRequestIDKey{}).(*atomic.Int64); ok {
		requestID.Store(id)
	}
	start := time.Now()
	deadline, ok := in.Context().Deadline()
	if !ok && b.limit > 0 {
		deadline = start.Add(b.limit)
	}
	out.Header.Set("X-Forwarded-For", b.source)
	out.Header.Set("X-K9-Id", strconv.FormatInt(id, 10))
	out.Header.Set("X-K9-Caller", b.caller)
	out.Header.Set("X-K9-Process", b.process)
	if !deadline.IsZero() {
		out.Header.Set("X-K9-Deadline", deadline.UTC().Format(time.RFC3339Nano))
	}
	response, err := b.base.RoundTrip(out)
	returned.Store(true)
	stage, usedLocalTCPPort := trace.stage(), trace.usedLocalTCPPort()
	entry := bootRequest{ID: id, Phase: "offered", Operation: bootOperation(out.URL.Path), Caller: b.caller,
		Process: b.process, Source: b.source, Session: b.session, Key: b.key, Start: start, End: time.Now(), Deadline: deadline}
	if response != nil {
		entry.Status = response.StatusCode
	}
	entry.DeadlineReached = err != nil && !deadline.IsZero() && !entry.End.Before(deadline.Add(-bootDeadlineSlack))
	b.traffic.add(entry)
	if err != nil {
		caller := "caller"
		if b.caller == "dispatch" {
			caller = "dispatch"
		}
		side := bootDiagnosticErrorSide(in.Context(), err, caller)
		b.diagnostics.record(bootDiagnostic{Component: "transport", Operation: "round-trip", Side: side,
			Direction: "caller-to-broker", RequestID: id, Caller: b.caller, Process: b.process,
			Context: bootDiagnosticContext(in.Context()), Stage: stage, UsedLocalTCPPort: usedLocalTCPPort}, err)
		if b.failed != nil {
			b.failed(err)
		}
	}
	return response, err
}

type bootFault struct {
	mode    string
	release <-chan struct{}
	arrived chan<- string
}

type bootBrokerHop struct {
	traffic *bootTraffic
	mu      sync.Mutex
	faults  map[string]bootFault
	stall   bool
}

func (b *bootBrokerHop) fault(session string, fault bootFault) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if fault.mode == "" {
		delete(b.faults, session)
		return
	}
	b.faults[session] = fault
}

func (b *bootBrokerHop) stalling(on bool) {
	b.mu.Lock()
	b.stall = on
	b.mu.Unlock()
}

func bootPodOf(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Kubernetes struct {
			Pod struct {
				UID string `json:"uid"`
			} `json:"pod"`
		} `json:"kubernetes.io"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	return claims.Kubernetes.Pod.UID
}

func (b *bootBrokerHop) handler(target string) http.Handler {
	upstream, err := url.Parse(target)
	if err != nil {
		panic(err)
	}
	forward := &httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(upstream)
			p.Out.Header["X-Forwarded-For"] = p.In.Header["X-Forwarded-For"]
		},
		Transport:    &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 256},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) { w.WriteHeader(http.StatusBadGateway) },
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entry := bootRequest{Phase: "received", Operation: bootOperation(r.URL.Path), Caller: r.Header.Get("X-K9-Caller"),
			Process: r.Header.Get("X-K9-Process"), Source: r.Header.Get("X-Forwarded-For"), Start: time.Now()}
		entry.ID, _ = strconv.ParseInt(r.Header.Get("X-K9-Id"), 10, 64)
		entry.Deadline, _ = time.Parse(time.RFC3339Nano, r.Header.Get("X-K9-Deadline"))
		if entry.Operation == "registration" {
			raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
			var body struct {
				PodToken   string `json:"pod_token"`
				Session    string `json:"session"`
				Thumbprint string `json:"thumbprint"`
				Generation uint64 `json:"generation"`
			}
			if json.Unmarshal(raw, &body) == nil {
				entry.Pod, entry.Session, entry.Key, entry.Generation = bootPodOf(body.PodToken), body.Session, body.Thumbprint, body.Generation
			}
		}
		b.mu.Lock()
		fault := b.faults[entry.Session]
		stall := b.stall && entry.Operation == "introspection"
		b.mu.Unlock()
		if entry.Operation != "registration" {
			fault = bootFault{}
		}
		answer := &answerRecorder{ResponseWriter: w}
		defer func() {
			entry.End, entry.Status = time.Now(), answer.status
			entry.DeadlineReached = r.Context().Err() != nil && !entry.Deadline.IsZero() && !entry.End.Before(entry.Deadline.Add(-bootDeadlineSlack))
			if entry.Status >= 400 {
				var refusal struct {
					Code string `json:"code"`
				}
				_ = json.Unmarshal(answer.body.Bytes(), &refusal)
				entry.Code = refusal.Code
			}
			b.traffic.add(entry)
		}()
		switch {
		case stall:
			entry.Held = true
			select {
			case <-r.Context().Done():
				return
			case <-time.After(2 * bootDispatchDeadline):
			}
		case fault.mode == "hold":
			entry.Held = true
			select {
			case fault.arrived <- entry.Session:
			default:
			}
			select {
			case <-r.Context().Done():
				return
			case <-fault.release:
			}
		case fault.mode == "outage":
			answer.Header().Set("Content-Type", "application/json")
			answer.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(answer, `{"code":"FIXTURE_OUTAGE","error":"the fixture's hop answered for the broker"}`)
			return
		}
		forward.ServeHTTP(answer, r)
	})
}

type bootProcess struct {
	name        string
	command     *exec.Cmd
	output      *syncBuffer
	done        chan struct{}
	err         error
	diagnostics *bootDiagnostics
	exitEvent   bootDiagnostic
	exitOnce    sync.Once
	stopping    atomic.Bool
}

func bootStartProcess(t *testing.T, diagnostics *bootDiagnostics, sidecar *int, dir, name, binary string, args, env []string) *bootProcess {
	t.Helper()
	log := bootEvidenceFile(t, dir, name+".log")
	p := &bootProcess{name: name, output: &syncBuffer{}, done: make(chan struct{}), diagnostics: diagnostics}
	p.command = exec.Command(binary, args...)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "BROKER_") || strings.HasPrefix(key, "DISPATCH_") || key == "KUBERNETES_SERVICE_HOST" {
			continue
		}
		p.command.Env = append(p.command.Env, entry)
	}
	p.command.Env = append(p.command.Env, env...)
	p.command.Stdout = io.MultiWriter(p.output, log)
	p.command.Stderr = p.command.Stdout
	if err := p.command.Start(); err != nil {
		diagnostics.record(bootDiagnostic{Component: name, Operation: "start", Side: "component", Direction: "process", Sidecar: sidecar}, err)
		t.Fatalf("setup: start %s: %v", name, err)
	}
	go func() {
		p.err = p.command.Wait()
		p.exitEvent = diagnostics.event(bootDiagnostic{Component: name, Operation: "exit", Side: "component",
			Direction: "process", Sidecar: sidecar, CleanupRequested: p.stopping.Load()}, p.err)
		if p.err == nil {
			p.exitEvent.Error = bootDiagnosticProcessState(p.command.ProcessState)
		}
		close(p.done)
	}()
	t.Cleanup(func() {
		select {
		case <-p.done:
			p.observeExit()
			return
		default:
		}
		p.stopping.Store(true)
		diagnostics.record(bootDiagnostic{Component: name, Operation: "cleanup", Side: "harness",
			Direction: "process", Sidecar: sidecar, Intentional: true, CleanupRequested: true}, nil)
		_ = p.command.Process.Signal(syscall.SIGTERM)
		select {
		case <-p.done:
		case <-time.After(10 * time.Second):
			_ = p.command.Process.Kill()
			<-p.done
		}
		p.observeExit()
	})
	return p
}

func (p *bootProcess) observeExit() {
	p.exitOnce.Do(func() {
		p.diagnostics.capture(p.exitEvent)
	})
}

func (p *bootProcess) exited() (bool, error) {
	select {
	case <-p.done:
		p.observeExit()
		return true, p.err
	default:
		return false, nil
	}
}

func (p *bootProcess) await(t *testing.T, what string, found func(output string) string) string {
	t.Helper()
	var value string
	if !testwait.Holds(2*time.Minute, 25*time.Millisecond, func() bool {
		if value = found(p.output.String()); value != "" {
			return true
		}
		if ended, err := p.exited(); ended {
			t.Fatalf("setup: %s ended before it logged %s: %v\n%s", p.name, what, err, p.output.String())
		}
		return false
	}) {
		t.Fatalf("setup: %s logged no %s in two minutes\n%s", p.name, what, p.output.String())
	}
	return value
}

func bootJSONLines(output string) []map[string]any {
	var lines []map[string]any
	for _, line := range strings.Split(output, "\n") {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) == nil {
			lines = append(lines, fields)
		}
	}
	return lines
}

func bootEvidenceFile(t *testing.T, dir, name string) *os.File {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	})
	return f
}

func bootWriteFile(t *testing.T, dir, name, value string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
		t.Fatalf("setup: %v", err)
	}
	return path
}

func bootTLS(t *testing.T, dir string) *tls.Config {
	t.Helper()
	now := time.Now()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "broker boot recovery fixture CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	bootWriteFile(t, dir, "tls.crt", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})))
	bootWriteFile(t, dir, "tls.key", string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})))
	roots := x509.NewCertPool()
	authority, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	roots.AddCert(authority)
	return &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
}

type bootInfrastructure struct {
	origin, issuer, database, registrar, dispatchToken string
	tls                                                *tls.Config
	hop                                                *bootBrokerHop
	minter                                             *http.Client
	brokers                                            []*bootProcess
	issuerProcess                                      *bootProcess
	containers, samplers                               []string
	binaries                                           map[string]string
	diagnostics                                        *bootDiagnostics
	guard                                              *bootOriginGuard
	dialer                                             *bootSidecarDialer
}

var bootBinaries = []struct{ name, setting string }{
	{"cipherd", "BROKER_BOOT_RECOVERY_CIPHERD_BIN"},
	{"dispatch", "BROKER_BOOT_RECOVERY_DISPATCH_BIN"},
	{"dev-oidc-issuer", "BROKER_BOOT_RECOVERY_ISSUER_BIN"},
}

func newBootInfrastructure(t *testing.T, dir string, traffic *bootTraffic, diagnostics *bootDiagnostics) *bootInfrastructure {
	t.Helper()
	owner, err := startBootDockerOwner(filepath.Join(dir, "docker-objects"))
	if err != nil {
		t.Fatalf("setup: start Docker owner: %v", err)
	}
	t.Cleanup(func() {
		var err error
		testwait.Returns(t, "the Docker reaper to exit after its removals", func() { err = owner.close() })
		if err != nil {
			t.Errorf("close Docker owner: %v", err)
		}
	})
	prefix := os.Getenv("BROKER_BOOT_RECOVERY_CONTAINERS")
	if prefix == "" {
		t.Fatal("setup: BROKER_BOOT_RECOVERY_CONTAINERS is unset")
	}
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("setup: LEGION_TEST_PG_DSN is unset; the run fails rather than skips without it")
	}
	work := t.TempDir()
	b := &bootInfrastructure{hop: &bootBrokerHop{traffic: traffic, faults: map[string]bootFault{}}, binaries: map[string]string{},
		minter: &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 10 * time.Second}, diagnostics: diagnostics}
	networkID, gateway, hopPort, routes := b.bridge(t, owner, prefix)
	for _, binary := range bootBinaries {
		path := os.Getenv(binary.setting)
		if path == "" {
			t.Fatalf("setup: %s is unset: broker-boot-recovery.sh builds %s once and names it to both sides", binary.setting, binary.name)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("setup: read %s: %v", binary.name, err)
		}
		sum := sha256.Sum256(data)
		fmt.Printf("K9_BINARY %s %s %s\n", os.Getenv("BROKER_BOOT_RECOVERY_ARM"), binary.name, hex.EncodeToString(sum[:]))
		b.binaries[binary.name] = path
	}
	b.issuerProcess = bootStartProcess(t, diagnostics, nil, dir, "issuer", b.binaries["dev-oidc-issuer"], nil, nil)
	issuerLine := regexp.MustCompile(`issuer listening url=(http://127\.0\.0\.1:[0-9]+)`)
	b.issuer = b.issuerProcess.await(t, "its URL", func(output string) string {
		if match := issuerLine.FindStringSubmatch(output); match != nil {
			return match[1]
		}
		return ""
	})
	b.registrar = bootWriteFile(t, work, "registrar-token", b.mint(t, bootRegistrarAccount, bootBrokerAudience, "fixture-daemon-pod"))
	b.dispatchToken = bootWriteFile(t, work, "dispatch-token", b.mint(t, bootDispatchAccount, bootBrokerAudience, "fixture-dispatch-pod"))
	b.tls = bootTLS(t, work)
	b.database = testdb.PlainDatabase(t, "broker_boot_recovery")
	database, err := url.Parse(b.database)
	if err != nil {
		t.Fatal(err)
	}
	query := database.Query()
	query.Set("pool_max_conns", "10")
	database.RawQuery = query.Encode()
	memory := bootWriteFile(t, work, "memory-secrets.json", `{"secrets":[]}`+"\n")
	front, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b.guard = newBootOriginGuard(front, diagnostics)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), bootDiagnosticDrainBound)
		defer cancel()
		if !b.guard.closeAndWait(ctx) {
			t.Error("transport evidence: the origin guard did not drain within the cleanup bound")
		}
	})
	b.origin = "https://" + front.Addr().String()
	var sidecars []string
	for i := range 2 {
		broker := bootStartProcess(t, diagnostics, &i, dir, fmt.Sprintf("cipherd-%d", i), b.binaries["cipherd"], nil, []string{
			"BROKER_DATABASE_URL=" + database.String(),
			"BROKER_PUBLIC_URL=" + b.origin,
			"BROKER_LISTEN_ADDR=127.0.0.1:0",
			"BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0",
			"BROKER_DRAIN_SECONDS=0",
			"BROKER_SIGNIN=off",
			"BROKER_SECRETS_STORE=memory",
			"BROKER_SECRETS_PREFIX=fixture/agent-secrets/",
			"BROKER_MEMORY_SECRETS_FILE=" + memory,
			"BROKER_K8S_OIDC_ISSUER=" + b.issuer,
			"BROKER_K8S_OIDC_AUDIENCE=" + bootBrokerAudience,
			"BROKER_EXCHANGE_K8S_AUDIENCE=" + bootExchangeAudience,
			"BROKER_API_ACCOUNTS=dispatch=" + bootDispatchAccount,
			"BROKER_SERVICE_LOGINS=fixture-daemon=" + bootRegistrarAccount + " fixture-unlisted=" + bootUnlistedAccount,
			"BROKER_POD_REGISTRARS=" + bootRegistrarAccount + "=" + bootWorkerAccount,
			"BROKER_EXCHANGE_ACCOUNTS=" + bootWorkerAccount + "=" + bootFixtureProject + "=" + bootOperator,
			"BROKER_TRUSTED_PROXY_HEADER=X-Forwarded-For",
		})
		b.brokers = append(b.brokers, broker)
		address := broker.await(t, "its listening address", func(output string) string {
			for _, line := range bootJSONLines(output) {
				if line["message"] == "broker listening" {
					address, _ := line["addr"].(string)
					return address
				}
			}
			return ""
		})
		container, sidecar := b.nginx(t, dir, work, i, owner, prefix, networkID, gateway, hopPort)
		b.containers = append(b.containers, container)
		host, _, _ := net.SplitHostPort(sidecar)
		routes.add(host, b.hop.handler("http://"+address))
		sidecars = append(sidecars, sidecar)
	}
	for i, container := range b.containers {
		b.sampler(t, i, owner, prefix, container)
	}
	b.dialer = &bootSidecarDialer{origin: front.Addr().String(), sidecars: sidecars, diagnostics: diagnostics}
	transport := &http.Transport{Proxy: nil, TLSClientConfig: b.tls, DisableKeepAlives: true, DialContext: b.dialer.DialContext}
	diagnostics.registerTransport(transport)
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second}
	if !testwait.Holds(time.Minute, 50*time.Millisecond, func() bool {
		for range 2 {
			returned := &atomic.Bool{}
			ctx := context.WithValue(context.Background(), bootDiagnosticCallKey{}, bootDiagnosticCall{caller: "readiness", returned: returned})
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, b.origin+"/healthz", nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := client.Do(request)
			returned.Store(true)
			if err != nil {
				return false
			}
			_ = response.Body.Close()
			if response.StatusCode != http.StatusOK {
				return false
			}
		}
		return true
	}) {
		t.Fatalf("setup: waited %s for both sidecars at TCP addresses %v to serve the broker's /healthz", time.Minute, sidecars)
	}
	ctx := testwait.Context(t)
	for i, sampler := range b.samplers {
		read, output := bootReadNet(ctx, sampler)
		evidence := bootEvidenceFile(t, dir, fmt.Sprintf("nginx-%d-net-setup.stat", i))
		if _, err := evidence.Write(output); err != nil {
			t.Fatalf("setup: write sidecar %d kernel observation: %v", i, err)
		}
		if read.err != nil {
			t.Fatalf("setup: sidecar %d kernel observation failed (raw output in %s): %v", i, evidence.Name(), read.err)
		}
	}
	return b
}

func (b *bootInfrastructure) running() error {
	for i, container := range b.containers {
		output, err := exec.Command("docker", "inspect", "--format", "{{.State.Running}}", container).CombinedOutput()
		if err != nil || strings.TrimSpace(string(output)) != "true" {
			operation := "exit-observed"
			if err != nil {
				operation = "inspect"
			}
			b.diagnostics.record(bootDiagnostic{Component: "sidecar", Operation: operation, Side: "component",
				Direction: "process", Sidecar: &i}, err)
			return fmt.Errorf("sidecar %s is not running: %v %s", container, err, output)
		}
	}
	return nil
}

type bootCPUWatch struct {
	t                    *testing.T
	start                time.Time
	containers, samplers []string
	stopping             chan struct{}
	done                 sync.WaitGroup
	once                 sync.Once

	mu       sync.Mutex
	reads    [][]bootCPURead
	netReads [][]bootNetRead
}

func (b *bootInfrastructure) watchCPU(t *testing.T, dir string, start time.Time) *bootCPUWatch {
	t.Helper()
	w := &bootCPUWatch{t: t, start: start, containers: b.containers, samplers: b.samplers, stopping: make(chan struct{}),
		reads: make([][]bootCPURead, len(b.containers)), netReads: make([][]bootNetRead, len(b.containers))}
	files := make([]*os.File, len(b.containers))
	netFiles := make([]*os.File, len(b.containers))
	for i := range files {
		files[i] = bootEvidenceFile(t, dir, fmt.Sprintf("nginx-%d-cpu.stat", i))
		netFiles[i] = bootEvidenceFile(t, dir, fmt.Sprintf("nginx-%d-net.stat", i))
	}
	for i, evidence := range files {
		ticker := time.NewTicker(time.Minute)
		w.done.Add(1)
		go func() {
			defer w.done.Done()
			defer ticker.Stop()
			w.read(i, evidence, netFiles[i], false)
			for {
				select {
				case <-ticker.C:
					w.read(i, evidence, netFiles[i], false)
				case <-w.stopping:
					w.read(i, evidence, netFiles[i], true)
					return
				}
			}
		}()
	}
	return w
}

func (w *bootCPUWatch) read(i int, evidence, netEvidence *os.File, end bool) {
	read := bootCPURead{at: time.Now(), end: end}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "docker", "exec", w.containers[i], "cat", "/sys/fs/cgroup/cpu.stat").CombinedOutput()
	record := fmt.Sprintf("read %s second %.3f\n", read.at.UTC().Format("2006-01-02T15:04:05.000000000Z07:00"), read.at.Sub(w.start).Seconds())
	if err != nil {
		read.err = fmt.Errorf("docker exec %s cat /sys/fs/cgroup/cpu.stat: %v: %s", w.containers[i], err, bytes.TrimSpace(output))
		record += fmt.Sprintf("failed: %v\n", read.err)
	} else {
		if read.stat, read.err = bootCPUStat(string(output)); read.err != nil {
			record += fmt.Sprintf("failed: %v\n", read.err)
		}
		record += string(output)
		if !strings.HasSuffix(record, "\n") {
			record += "\n"
		}
	}
	w.mu.Lock()
	w.reads[i] = append(w.reads[i], read)
	w.mu.Unlock()
	if _, err := evidence.WriteString(record); err != nil {
		w.t.Errorf("write nginx-%d-cpu.stat: %v", i, err)
	}
	w.readNet(ctx, i, netEvidence)
}

func (w *bootCPUWatch) readNet(ctx context.Context, i int, evidence *os.File) {
	read, output := bootReadNet(ctx, w.samplers[i])
	record := fmt.Sprintf("read %s second %.3f\n", read.at.UTC().Format("2006-01-02T15:04:05.000000000Z07:00"), read.at.Sub(w.start).Seconds())
	if read.err != nil {
		record += fmt.Sprintf("failed: %v\n", read.err)
	}
	record += string(output)
	if !strings.HasSuffix(record, "\n") {
		record += "\n"
	}
	w.mu.Lock()
	w.netReads[i] = append(w.netReads[i], read)
	w.mu.Unlock()
	if _, err := evidence.WriteString(record); err != nil {
		w.t.Errorf("write nginx-%d-net.stat: %v", i, err)
	}
}

func (w *bootCPUWatch) stop() {
	w.once.Do(func() {
		close(w.stopping)
		w.done.Wait()
	})
}

func (w *bootCPUWatch) snapshot() [][]bootCPURead {
	w.mu.Lock()
	defer w.mu.Unlock()
	reads := make([][]bootCPURead, len(w.reads))
	for i := range w.reads {
		reads[i] = append([]bootCPURead(nil), w.reads[i]...)
	}
	return reads
}

func (b *bootInfrastructure) mint(t *testing.T, subject, audience, pod string) string {
	t.Helper()
	body, err := json.Marshal(map[string]string{"subject": subject, "audience": audience, "pod_uid": pod})
	if err != nil {
		t.Fatal(err)
	}
	response, err := b.minter.Post(b.issuer+"/_dev/mint", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("setup: mint a fixture token: %v", err)
	}
	defer response.Body.Close()
	var answer struct {
		Token string `json:"token"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&answer) != nil || answer.Token == "" {
		t.Fatalf("setup: the issuer answered a mint %d with no token", response.StatusCode)
	}
	return answer.Token
}

func legionPlanted33() {
	x := 33
	x = x // planted 33
	_ = x
}
