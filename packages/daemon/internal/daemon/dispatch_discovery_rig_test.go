//go:build e2e

package daemon

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const discoveryDaemonConfigEnv = "LEGION_E2E_DISCOVERY_DAEMON_CONFIG"
const discoveryDaemonReplyOriginEnv = "LEGION_E2E_DISCOVERY_REPLY_ORIGIN"
const discoveryLegionPath = "/api/v2/projects/" + discoveryProject + "/legion"
const discoveryCheckInPath = discoveryLegionPath + "/check-in"
const discoveryReadPrefix = discoveryLegionPath + "/state-reads/"

type discoveryProxy struct {
	origin          string
	routes          atomic.Pointer[discoveryRoutes]
	checkInGate     atomic.Pointer[discoveryGate]
	uploadGate      atomic.Pointer[discoveryGate]
	exchanges       chan discoveryExchange
	separateOrigins atomic.Bool
	stateCalls      atomic.Int64
}

type discoveryRoutes struct {
	ordinary, oldAPI, readAPI *httputil.ReverseProxy
	firstOldCheckIn           atomic.Bool
	firstOldUpload            atomic.Bool
}

type discoveryExchange struct {
	path, id, backend string
	status            int
	proved            bool
	uploadBy          time.Time
	snapshot          *api.ObservedState
	uploadBody        []byte
}

type discoveryGate struct {
	owner   *atomic.Pointer[discoveryGate]
	arrived chan discoveryExchange
	release chan struct{}
	once    sync.Once
}

func newDiscoveryProxy(t *testing.T) (string, *discoveryProxy) {
	t.Helper()
	p := &discoveryProxy{exchanges: make(chan discoveryExchange, 16)}
	ca, cert := upgradeCertificates(t, net.IPv4(127, 0, 0, 1))
	p.origin = startDiscoveryHTTPS(t, cert, http.HandlerFunc(p.serve)).URL
	return writeSecret(t, "discovery-ca.pem", string(ca)), p
}

func startDiscoveryHTTPS(t *testing.T, cert tls.Certificate, handler http.Handler) *httptest.Server {
	t.Helper()
	s := httptest.NewUnstartedServer(handler)
	s.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

func (p *discoveryProxy) workflowOrigin(t *testing.T) string {
	t.Helper()
	p.separateOrigins.Store(true)
	s := httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(s.Close)
	return s.URL
}

func (p *discoveryProxy) route(ordinary, oldAPI, readAPI string) {
	build := func(base string) *httputil.ReverseProxy {
		if base == "" {
			return nil
		}
		upstream, err := url.Parse(base)
		if err != nil {
			panic(err)
		}
		return &httputil.ReverseProxy{Rewrite: func(req *httputil.ProxyRequest) {
			req.SetURL(upstream)
		}}
	}
	p.routes.Store(&discoveryRoutes{ordinary: build(ordinary), oldAPI: build(oldAPI), readAPI: build(readAPI)})
}

func holdDiscoveryRequest(t *testing.T, owner *atomic.Pointer[discoveryGate]) *discoveryGate {
	t.Helper()
	g := &discoveryGate{owner: owner, arrived: make(chan discoveryExchange, 1), release: make(chan struct{})}
	if !owner.CompareAndSwap(nil, g) {
		t.Fatal("the fixture already holds this route")
	}
	t.Cleanup(g.letThrough)
	return g
}

func (g *discoveryGate) letThrough() {
	g.once.Do(func() {
		close(g.release)
		g.owner.CompareAndSwap(g, nil)
	})
}

func waitForDiscoveryGate(r *http.Request, gate *discoveryGate, x discoveryExchange) bool {
	if gate == nil {
		return true
	}
	select {
	case gate.arrived <- x:
	default:
	}
	select {
	case <-r.Context().Done():
		return false
	case <-gate.release:
		return true
	}
}

func (p *discoveryProxy) serve(w http.ResponseWriter, r *http.Request) {
	routes := p.routes.Load()
	if routes == nil {
		http.Error(w, "Dispatch backend is starting", http.StatusServiceUnavailable)
		return
	}
	id, upload := strings.CutPrefix(r.URL.Path, discoveryReadPrefix)
	checkIn := r.URL.Path == discoveryCheckInPath
	if checkIn || upload {
		p.stateCalls.Add(1)
	}
	fenceRead := r.Method == http.MethodGet && r.URL.Path == discoveryLegionPath+"/fence"
	if p.separateOrigins.Load() && (checkIn || upload || fenceRead) != (r.TLS != nil) {
		http.Error(w, "Dispatch request used the wrong fixture origin", http.StatusMisdirectedRequest)
		return
	}
	if !checkIn && !upload {
		routes.ordinary.ServeHTTP(w, r)
		return
	}
	if r.Method != http.MethodPut || (upload && (id == "" || strings.Contains(id, "/"))) {
		http.Error(w, "invalid fixture discovery route", http.StatusMethodNotAllowed)
		return
	}
	x := discoveryExchange{path: r.URL.Path, id: id, backend: "candidate API",
		proved: r.TLS != nil && strings.HasPrefix(r.Header.Get("Authorization"), "DPoP ") && r.Header.Get("DPoP") != ""}
	upstream := routes.readAPI
	if routes.oldAPI != nil && (upstream == nil || (upload && routes.firstOldUpload.CompareAndSwap(false, true))) {
		upstream, x.backend = routes.oldAPI, "old API"
	}
	if upstream == nil {
		upstream = routes.ordinary
	}
	if checkIn && !waitForDiscoveryGate(r, p.checkInGate.Load(), x) {
		return
	}
	if upload {
		const maxFixtureBody = 1 << 20
		body, err := io.ReadAll(io.LimitReader(r.Body, maxFixtureBody+1))
		if err != nil || len(body) > maxFixtureBody || json.Unmarshal(body, &x.snapshot) != nil || x.snapshot == nil {
			http.Error(w, "invalid fixture snapshot upload", http.StatusBadRequest)
			return
		}
		x.uploadBody = body
		r.Body = io.NopCloser(bytes.NewReader(body))
		if !waitForDiscoveryGate(r, p.uploadGate.Load(), x) {
			return
		}
	}
	forward := *upstream
	forward.ModifyResponse = func(response *http.Response) error {
		x.status = response.StatusCode
		if checkIn && x.status == http.StatusOK {
			var grant struct {
				RequestID string    `json:"requestId"`
				UploadBy  time.Time `json:"uploadBy"`
			}
			body, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil {
				return err
			}
			response.Body = io.NopCloser(bytes.NewReader(body))
			if json.Unmarshal(body, &grant) == nil {
				x.id, x.uploadBy = grant.RequestID, grant.UploadBy
			}
		}
		record := !checkIn || x.status != http.StatusNoContent
		if checkIn && x.backend == "old API" {
			record = routes.firstOldCheckIn.CompareAndSwap(false, true)
		}
		if record {
			select {
			case p.exchanges <- x:
			case <-r.Context().Done():
			}
		}
		return nil
	}
	forward.ServeHTTP(w, r)
}

func (p *discoveryProxy) awaitExchange(t *testing.T, path, backend string, status int) discoveryExchange {
	t.Helper()
	x := testwait.ReceiveWithin(t, 2*time.Minute, fmt.Sprintf("the daemon's PUT %s at the %s to return %d", path, backend, status),
		"the fixture allows several check-in intervals and one upload window", p.exchanges)
	if x.path != path || x.backend != backend || x.status != status || !x.proved {
		t.Fatalf("discovery exchange = PUT %s through %s, TLS with DPoP %t, HTTP %d; want PUT %s through %s, TLS with DPoP and HTTP %d",
			x.path, x.backend, x.proved, x.status, path, backend, status)
	}
	t.Logf("authenticated HTTPS PUT %s through %s returned HTTP %d", x.path, x.backend, x.status)
	return x
}

func (p *discoveryProxy) awaitGrant(t *testing.T) discoveryExchange {
	t.Helper()
	grant := p.awaitExchange(t, discoveryCheckInPath, "candidate API", http.StatusOK)
	id, err := uuid.Parse(grant.id)
	if err != nil || id == uuid.Nil || grant.uploadBy.IsZero() {
		t.Fatalf("successful check-in returned an invalid request ID or no upload deadline: %q, %s", grant.id, grant.uploadBy)
	}
	return grant
}

func (p *discoveryProxy) awaitRead(t *testing.T, mixed bool) discoveryExchange {
	t.Helper()
	grant := p.awaitGrant(t)
	path := discoveryReadPrefix + grant.id
	if mixed {
		old := p.awaitExchange(t, path, "old API", http.StatusNotFound)
		retry := p.awaitExchange(t, path, "candidate API", http.StatusNoContent)
		if len(old.uploadBody) == 0 || !bytes.Equal(old.uploadBody, retry.uploadBody) {
			t.Fatalf("the upload retry changed the body for request %s", grant.id)
		}
		return retry
	}
	return p.awaitExchange(t, path, "candidate API", http.StatusNoContent)
}

func writeDiscoveryProofKey(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return writeSecret(t, cipherclient.RoleKeyFile, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})))
}

func startDiscoveryDaemon(t *testing.T, cfg config.Config, origin, ca, broker, subject string) (*daemon, func()) {
	t.Helper()
	socket, port := heldSocket(t)
	cfg.Port, cfg.DaemonURL = port, "http://127.0.0.1:"+strconv.Itoa(port)
	cfg.DispatchTokenBroker = true
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	configFile := writeSecret(t, "daemon-config.json", string(encoded))
	driver, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	keyFile := writeDiscoveryProofKey(t)
	cmd := exec.Command(driver, "-test.run", "^TestDispatchDiscoveryDaemonProcess$", "-test.v")
	cmd.ExtraFiles = []*os.File{socket}
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "AGENT_SECRETS_") })
	cmd.Env = append(env, discoveryDaemonConfigEnv+"="+configFile, discoveryDaemonReplyOriginEnv+"="+origin, "SSL_CERT_FILE="+ca,
		cipherclient.BrokerURLVar+"="+broker, cipherclient.IdentityVar+"="+cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar+"="+subject, cipherclient.KeyDirVar+"="+filepath.Dir(keyFile))
	logs := &syncBuffer{}
	var logged io.Writer = logs
	if path := os.Getenv(liveDaemonLogEnv); path != "" {
		logged = io.MultiWriter(logs, evidenceFile(t, path))
	}
	cmd.Stdout, cmd.Stderr = logged, logged
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = socket.Close()
	exited := make(chan struct{})
	var exit error
	go func() {
		exit = cmd.Wait()
		close(exited)
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			stopLegion(t, cmd, exited)
			if exit != nil {
				t.Errorf("daemon at %s exited: %v\n%s", cfg.DaemonURL, exit, logs.String())
			} else if t.Failed() {
				t.Logf("daemon at %s:\n%s", cfg.DaemonURL, logs.String())
			}
		})
	}
	t.Cleanup(stop)
	testwait.WithinPolling(t, 45*time.Second, 50*time.Millisecond, "the discovery daemon at "+cfg.DaemonURL+" to serve /healthz", func() bool {
		select {
		case <-exited:
			t.Fatalf("daemon exited during boot: %v\n%s", exit, logs.String())
		default:
		}
		response, err := pollClient.Get(cfg.DaemonURL + "/healthz")
		if err != nil {
			return false
		}
		response.Body.Close()
		return response.StatusCode == http.StatusOK
	})
	return &daemon{t: t, cfg: cfg, base: cfg.DaemonURL, client: &http.Client{Timeout: 5 * time.Second}, logs: logs}, stop
}

func TestDispatchDiscoveryDaemonProcess(t *testing.T) {
	path := os.Getenv(discoveryDaemonConfigEnv)
	if path == "" {
		t.Skip("the live discovery test starts this daemon in a child process with the fixture CA")
	}
	encoded, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg config.Config
	if err := json.Unmarshal(encoded, &cfg); err != nil {
		t.Fatal(err)
	}
	stopping, cancel := signal.NotifyContext(t.Context(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	socket := os.NewFile(3, "discovery daemon listener")
	t.Cleanup(func() { _ = socket.Close() })
	r := personHandoverRig{t: t, cfg: cfg, logs: &syncBuffer{}, daemonLog: os.Stdout,
		github: admissionIssuesGitHub(t)}
	r.tune = func(o *overrides) {
		o.listen = heldSocketListen(socket, cfg.Port)
		o.environ = append(os.Environ(), tmuxBootEnviron(cfg.StateDir,
			"LEGION_DISPATCH_STATE_READ_ORIGIN="+os.Getenv(discoveryDaemonReplyOriginEnv))...)
	}
	r.boot()
	<-stopping.Done()
	r.d.stop()
}
