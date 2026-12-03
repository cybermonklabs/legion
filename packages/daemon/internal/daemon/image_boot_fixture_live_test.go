//go:build e2e

// The fixture driver of scripts/e2e/test-daemon-image-boot.sh: the stand-ins a released Legion
// worker image's daemon boots against when it runs as itself in a container, and the observer of
// that boot. The script builds this file inside a `git archive` of the image's own source revision,
// so its seed is written by the subject's own record package and its stand-ins are that revision's
// live fixtures; it runs the binary in a container that shares one network namespace with the
// subject's, on a Docker network with no route out. Nothing here starts, builds or replaces the
// daemon: the subject is the image's /opt/legion/bin/legion.
//
// What it serves on the namespace's loopback: Dispatch (liveDispatch, behind the daemon's bearer),
// Envoy's listener (noticeListener), and GitHub's REST API as api.github.com on 443 over TLS from a
// certificate authority made for the run, which the subject trusts through SSL_CERT_FILE alone. Every
// request is logged; one a stand-in does not model is answered 404 and named as unexpected, and the
// run's verdict fails on it.
//
// The run proceeds by files under the shared directory: control/<phase> the script writes, out/<file>
// this driver writes. A setup boot first migrates the store with the subject's own path; the driver
// then seeds the case's state, the script starts the qualifying process once, and the driver observes
// it: /readyz, the operator route with and without the operator bearer, the restoration of the
// seeded held catch-ups, and the daemon controller's start task through acknowledgement,
// confirmation and retirement. It judges nothing: lib/image-boot-verdict.jq does.
package daemon

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

// The loopback ports of the run's network namespace. The namespace is the run's own, so fixed
// ports collide with nothing.
const (
	imageBootDaemonPort   = 13370
	imageBootDispatchPort = 18080
	imageBootEnvoyPort    = 18081
	imageBootGitHubPort   = 443
	// imageBootHeldLock is the advisory lock the read gate's function waits on in the case that
	// blocks the held read.
	imageBootHeldLock = 674201
	// imageBootUID is the image's runtime user, which reads the configuration files.
	imageBootUID = 1000
	// imageBootBacklogSuffix is the issue the admission cases list as new, whose insert the trigger
	// delays.
	imageBootBacklogSuffix = "-900"
	// imageBootInstallation is the one installation the GitHub stand-in names for both Apps.
	imageBootInstallation = 77
	imageBootPermissions  = `{"actions":"write","checks":"write","contents":"write","metadata":"read","pull_requests":"write","statuses":"write","workflows":"write"}`
)

// imageBootCase is what one case of the script asks of the driver's seed.
type imageBootCase struct {
	seedHeld  bool
	admission bool
	gate      bool
	blockRead bool
}

var imageBootCases = map[string]imageBootCase{
	"released-image-serves-and-retires-task": {seedHeld: true},
	"withheld-confirmation":                  {seedHeld: true},
	"empty-store":                            {},
	"held-read-unblocked":                    {seedHeld: true, gate: true},
	"held-read-blocked":                      {seedHeld: true, gate: true, blockRead: true},
	"old-admission-blocked":                  {seedHeld: true, admission: true},
	"admission-delayed-serves":               {seedHeld: true, admission: true},
}

type imageBootFixture struct {
	t        *testing.T
	dir      string
	caseName string
	spec     imageBootCase
	project  string
	adminDSN string
	held     int
	wait     time.Duration

	board         *liveDispatch
	notices       *noticeListener
	dispatchToken string
	operatorToken string

	mu         sync.Mutex
	unexpected []map[string]string
	requests   *os.File

	heldIDs []int64
	// bootStarted is when the script started the qualifying process: the scripted agent's lines
	// from before it are the setup process's, and say nothing of the qualifying task.
	bootStarted time.Time
	keys        []string
	lock        *pgx.Conn
}

func TestImageBootFixture(t *testing.T) {
	// Not parallel: it serves one run's stand-ins on fixed ports of the run's own network namespace and lives as long as the run.
	dir := os.Getenv("LEGION_E2E_IMAGE_BOOT_DIR")
	if dir == "" {
		t.Skip("LEGION_E2E_IMAGE_BOOT_DIR is unset: scripts/e2e/test-daemon-image-boot.sh runs this driver inside its fixture network")
	}
	f := newImageBootFixture(t, dir)
	f.serve()
	f.awaitSetupBoot()
	f.seed()
	f.observe()
}

func newImageBootFixture(t *testing.T, dir string) *imageBootFixture {
	t.Helper()
	caseName := os.Getenv("LEGION_E2E_IMAGE_BOOT_CASE")
	spec, ok := imageBootCases[caseName]
	if !ok {
		t.Fatalf("LEGION_E2E_IMAGE_BOOT_CASE %q names no case of this driver", caseName)
	}
	held, err := strconv.Atoi(os.Getenv("LEGION_E2E_IMAGE_BOOT_HELD_ROWS"))
	if err != nil || held < 1 {
		t.Fatalf("LEGION_E2E_IMAGE_BOOT_HELD_ROWS must be a positive number, not %q", os.Getenv("LEGION_E2E_IMAGE_BOOT_HELD_ROWS"))
	}
	wait, err := strconv.Atoi(os.Getenv("LEGION_E2E_IMAGE_BOOT_WAIT_SECONDS"))
	if err != nil || wait < 1 {
		t.Fatalf("LEGION_E2E_IMAGE_BOOT_WAIT_SECONDS must be a positive number, not %q", os.Getenv("LEGION_E2E_IMAGE_BOOT_WAIT_SECONDS"))
	}
	f := &imageBootFixture{
		t: t, dir: dir, caseName: caseName, spec: spec, held: held, wait: time.Duration(wait) * time.Second,
		project:  os.Getenv("LEGION_E2E_IMAGE_BOOT_PROJECT"),
		adminDSN: os.Getenv("LEGION_E2E_IMAGE_BOOT_ADMIN_DSN"),
	}
	if f.project == "" || f.adminDSN == "" || os.Getenv("LEGION_E2E_IMAGE_BOOT_DAEMON_DSN") == "" || os.Getenv(liveNATSURLEnv) == "" {
		t.Fatal("LEGION_E2E_IMAGE_BOOT_PROJECT, LEGION_E2E_IMAGE_BOOT_ADMIN_DSN, LEGION_E2E_IMAGE_BOOT_DAEMON_DSN and LEGION_E2E_NATS_URL are required")
	}
	if f.requests, err = os.OpenFile(filepath.Join(dir, "out", "requests.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.requests.Close() })
	return f
}

// path is name under the run's shared directory.
func (f *imageBootFixture) path(name ...string) string {
	return filepath.Join(append([]string{f.dir}, name...)...)
}

// writeJSON writes value to out/name through a rename, so the script never reads half a file.
func (f *imageBootFixture) writeJSON(name string, value any) {
	f.t.Helper()
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		f.t.Fatal(err)
	}
	target := f.path("out", name)
	if err := os.WriteFile(target+".tmp", append(encoded, '\n'), 0o644); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Rename(target+".tmp", target); err != nil {
		f.t.Fatal(err)
	}
}

// writeSecret writes a file the subject reads, owned by the image's runtime user and readable by it
// alone.
func (f *imageBootFixture) writeSecret(name, content string) string {
	f.t.Helper()
	target := f.path("config", name)
	if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Chown(target, imageBootUID, imageBootUID); err != nil {
		f.t.Fatalf("give %s to the image's runtime user: %v", target, err)
	}
	return target
}

// control reports whether the script has written control/name.
func (f *imageBootFixture) control(name string) bool {
	_, err := os.Stat(f.path("control", name))
	return err == nil
}

// awaitControl waits for control/name, and reports false when control/stop does first or the
// wait runs out.
func (f *imageBootFixture) awaitControl(name string) bool {
	deadline := time.Now().Add(f.wait)
	for time.Now().Before(deadline) {
		if f.control(name) {
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

// record logs one request a stand-in answered, and keeps it as unexpected where the stand-in does
// not model it.
func (f *imageBootFixture) record(service string, r *http.Request, status int, expected bool) {
	entry := map[string]string{"service": service, "method": r.Method, "host": r.Host, "path": r.URL.Path, "status": strconv.Itoa(status)}
	f.mu.Lock()
	defer f.mu.Unlock()
	encoded, _ := json.Marshal(map[string]any{"at": time.Now().UTC().Format(time.RFC3339Nano), "request": entry, "expected": expected})
	_, _ = f.requests.Write(append(encoded, '\n'))
	if !expected {
		f.unexpected = append(f.unexpected, entry)
	}
}

// statusWriter keeps the status a handler wrote, for the request log.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (f *imageBootFixture) serveEnvoy(w http.ResponseWriter, r *http.Request) {
	if id, ok := strings.CutPrefix(r.URL.Path, "/v1/registry/"); r.Method == http.MethodGet && ok && id != "" {
		// The scripted worker registers with the daemon, not with Envoy.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(listenerwire.NoLiveSessionRefusal{Error: "no live session " + id, State: "gone"})
		f.record("envoy", r, http.StatusNotFound, true)
		return
	}
	recorded := &statusWriter{ResponseWriter: w, status: http.StatusOK}
	f.notices.ServeHTTP(recorded, r)
	role, rolePath := strings.CutPrefix(r.URL.Path, "/v1/roles/")
	modeled := r.Method == http.MethodGet && rolePath && role != "" ||
		r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish"
	f.record("envoy", r, recorded.status, modeled)
}

func TestTheImageBootFixtureRejectsUnmodeledEnvoyRoutes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		method     string
		path       string
		unexpected bool
	}{
		{name: "unclaimed role is modeled", method: http.MethodGet, path: "/v1/roles/absent"},
		{name: "the scripted worker has no Envoy registration", method: http.MethodGet, path: "/v1/registry/imageboot-test?include=unresponsive&view=registration"},
		{name: "unsupported path", method: http.MethodGet, path: "/v1/unknown", unexpected: true},
		{name: "unsupported method", method: http.MethodDelete, path: "/v1/roles/absent", unexpected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests, err := os.Create(filepath.Join(t.TempDir(), "requests.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = requests.Close() })
			f := &imageBootFixture{t: t, requests: requests, notices: newNoticeListener()}
			r := httptest.NewRequest(tc.method, tc.path, nil)
			w := httptest.NewRecorder()
			f.serveEnvoy(w, r)
			if w.Code != http.StatusNotFound {
				t.Errorf("response status = %d, want 404", w.Code)
			}
			if got := len(f.unexpected) != 0; got != tc.unexpected {
				t.Errorf("unexpected request = %t, want %t: %v", got, tc.unexpected, f.unexpected)
			}
		})
	}
}

// serve starts the three stand-ins, the stream the daemon's intake consumes, the run's TLS
// authority and the daemon's configuration, and writes out/fixtures-ready.json.
func (f *imageBootFixture) serve() {
	t := f.t
	f.dispatchToken = randomSuffix(t) + randomSuffix(t)
	f.operatorToken = randomSuffix(t) + randomSuffix(t)
	f.board = newLiveDispatch(t, f.project)
	f.board.lists = true
	f.notices = newNoticeListener()

	dispatch := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+f.dispatchToken {
			f.record("dispatch", r, http.StatusNotFound, false)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		recorded := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		f.board.ServeHTTP(recorded, r)
		f.record("dispatch", r, recorded.status, recorded.status < http.StatusInternalServerError)
	})
	envoy := http.HandlerFunc(f.serveEnvoy)
	f.listen(imageBootDispatchPort, dispatch, nil)
	f.listen(imageBootEnvoyPort, envoy, nil)
	f.listen(imageBootGitHubPort, http.HandlerFunc(f.github), f.tlsConfig())

	js, err := jetstream.New(testnats.Connect(t, os.Getenv(liveNATSURLEnv)))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})

	f.writeConfig()
	f.writeJSON("fixtures-ready.json", map[string]any{
		"dispatch": fmt.Sprintf("http://127.0.0.1:%d", imageBootDispatchPort),
		"envoy":    fmt.Sprintf("http://127.0.0.1:%d", imageBootEnvoyPort),
		"github":   "https://api.github.com (127.0.0.1:443 in the run's network namespace)",
		"nats":     os.Getenv(liveNATSURLEnv),
	})
}

// listen serves handler on the namespace's loopback port, over TLS when config is set, until the
// test ends.
func (f *imageBootFixture) listen(port int, handler http.Handler, config *tls.Config) {
	t := f.t
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("listen on %d: %v", port, err)
	}
	if config != nil {
		listener = tls.NewListener(listener, config)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
}

// tlsConfig makes the run's certificate authority, writes it to tls/ca.pem for the subject's
// SSL_CERT_FILE, and answers the server configuration of api.github.com and uploads.github.com
// under it. The authority's key lives in this process alone.
func (f *imageBootFixture) tlsConfig() *tls.Config {
	t := f.t
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "legion image-boot fixture authority"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "api.github.com"},
		DNSNames:  []string{"api.github.com", "uploads.github.com"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.path("tls", "ca.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o644); err != nil {
		t.Fatal(err)
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER, caDER}, PrivateKey: leafKey}}}
}

// github answers GitHub's REST API as the subject's boot and its launches read it: the App calls a
// real token manager makes (installation discovery, the installation's permissions, a token mint,
// the App's slug and its bot user), a repository read and its installation, the rate limit, an
// installation's repositories and a repository's workflows, which the daemon's rate reading reads
// the core counter from (rate_reading.go's core: GET /repos/OWNER/REPO/actions/workflows?per_page=1,
// whose X-RateLimit-Resource, -Used, -Limit and -Reset headers githubrate.CoreBucket reads). Every
// answer carries those headers, as each of GitHub's REST answers does, with the core counter far
// from its limit. Each answer's shape is the package's own stand-ins' (appmint_test.go's
// appTokens, provisioning_lease_test.go's mintedToken). Anything else is 404 and unexpected.
func (f *imageBootFixture) github(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-RateLimit-Resource", "core")
	w.Header().Set("X-RateLimit-Limit", "5000")
	w.Header().Set("X-RateLimit-Used", "1")
	w.Header().Set("X-RateLimit-Remaining", "4999")
	w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
	path := r.URL.Path
	answered := true
	switch {
	case r.Method == http.MethodGet && path == "/app/installations":
		fmt.Fprintf(w, `[{"id":%d,"app_slug":"legion-fixture-%s","account":{"login":"acme"},"permissions":%s}]`,
			imageBootInstallation, jwtIssuer(f.t, r), imageBootPermissions)
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/app/installations/") && strings.HasSuffix(path, "/access_tokens"):
		mintedToken(w, "fixture-installation-token", exchangeBody(f.t, r))
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/app/installations/"):
		fmt.Fprintf(w, `{"id":%d,"permissions":%s}`, imageBootInstallation, imageBootPermissions)
	case r.Method == http.MethodGet && path == "/app":
		fmt.Fprintf(w, `{"slug":"legion-fixture-%s"}`, jwtIssuer(f.t, r))
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/users/"):
		fmt.Fprint(w, `{"id":42}`)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/") && strings.HasSuffix(path, "/installation"):
		fmt.Fprintf(w, `{"id":%d}`, imageBootInstallation)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/") && strings.HasSuffix(path, "/actions/workflows") && strings.Count(path, "/") == 5:
		fmt.Fprint(w, `{"total_count":0,"workflows":[]}`)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/") && strings.Count(path, "/") == 3:
		parts := strings.Split(strings.TrimPrefix(path, "/repos/"), "/")
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main","private":false}`, parts[0]+"/"+parts[1])
	case r.Method == http.MethodGet && path == "/rate_limit":
		reset := time.Now().Add(time.Hour).Unix()
		fmt.Fprintf(w, `{"resources":{"core":{"limit":5000,"used":0,"remaining":5000,"reset":%d},"graphql":{"limit":5000,"used":0,"remaining":5000,"reset":%d}},"rate":{"limit":5000,"used":0,"remaining":5000,"reset":%d}}`, reset, reset, reset)
	case r.Method == http.MethodGet && path == "/installation/repositories":
		fmt.Fprintf(w, `{"total_count":1,"repositories":[{"full_name":%q}]}`, liveRepo)
	default:
		answered = false
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	}
	status := http.StatusOK
	if !answered {
		status = http.StatusNotFound
	}
	f.record("github", r, status, answered)
}

// writeConfig writes the subject's legion.yaml and its token files: the daemon's own controller,
// the tmux runtime with the scripted agent the script installs, the wake pacing on, and two GitHub
// Apps whose keys exist for this run alone.
func (f *imageBootFixture) writeConfig() {
	t := f.t
	apps := map[string]string{}
	for _, app := range []string{"implement", "review"} {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		block := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
		apps[app] = "      " + strings.ReplaceAll(strings.TrimSpace(block), "\n", "\n      ")
	}
	f.writeSecret("dispatch-token", f.dispatchToken+"\n")
	f.writeSecret("operator-token", f.operatorToken+"\n")
	config := fmt.Sprintf(`project: %[1]s
port: %[2]d
postgres_dsn: %[3]s
state_dir: /home/legion/legion-state
operator_token_file: /fixture/config/operator-token
dispatch_url: http://127.0.0.1:%[4]d
dispatch_token_file: /fixture/config/dispatch-token
envoy_url: http://127.0.0.1:%[5]d
nats_urls:
  - %[6]s
controller: daemon
worker_wakes_per_minute: 2
worker_wake_burst: 1
projects:
  %[1]s: {}
github_apps:
  implement:
    app_id: "1"
    private_key: |
%[7]s
  review:
    app_id: "2"
    private_key: |
%[8]s
`, f.project, imageBootDaemonPort, os.Getenv("LEGION_E2E_IMAGE_BOOT_DAEMON_DSN"), imageBootDispatchPort, imageBootEnvoyPort,
		os.Getenv(liveNATSURLEnv), apps["implement"], apps["review"])
	f.writeSecret("legion.yaml", config)
}

// readyz answers the status of the subject's GET /readyz, 0 where it answered none.
func (f *imageBootFixture) readyz() int {
	client := http.Client{Timeout: 2 * time.Second}
	response, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/readyz", imageBootDaemonPort))
	if err != nil {
		return 0
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	return response.StatusCode
}

// awaitReady polls /readyz until it answers 200, the script writes control/exited (the process
// ended), or the wait runs out; it answers the last status it read.
func (f *imageBootFixture) awaitReady(exited string, sample func()) int {
	deadline := time.Now().Add(f.wait)
	last := 0
	for time.Now().Before(deadline) {
		if last = f.readyz(); last == http.StatusOK {
			return last
		}
		if sample != nil {
			sample()
		}
		if f.control(exited) {
			return last
		}
		time.Sleep(500 * time.Millisecond)
	}
	return last
}

// awaitSetupBoot waits for the setup process, which migrates the store with the subject's own path,
// to serve. It is setup, not qualification: the script stops it whatever it answers.
func (f *imageBootFixture) awaitSetupBoot() {
	if !f.awaitControl("setup-started") {
		f.t.Fatal("the script never started the setup process")
	}
	status := f.awaitReady("setup-exited", nil)
	f.writeJSON("setup.json", map[string]any{"readyz": status, "ready": status == http.StatusOK})
	if status != http.StatusOK {
		f.t.Fatalf("the setup process never served (last /readyz %d)", status)
	}
}

// seed writes the case's durable state once the setup process has stopped: issues, each with a held
// catch-up as the subject's own engine writes it (pacedCatchUp: workflow.QueueCatchUp, then the row
// held at record.CatchUpHeldAt), listed on the board as Dispatch holds them; the admission cases'
// new issue and the trigger that delays its insert past the old admission bound; and the held-read
// cases' gate, which logs each held row a read-only transaction reads and, in the blocked case, waits
// on a lock this driver holds.
func (f *imageBootFixture) seed() {
	t := f.t
	if !f.awaitControl("setup-stopped") {
		t.Fatal("the script never stopped the setup process")
	}
	ctx := context.Background()
	st, err := store.Open(ctx, f.adminDSN)
	if err != nil {
		t.Fatalf("open the run's store: %v", err)
	}
	defer st.Close()
	records := record.NewStore()
	now := time.Now().UTC()
	if f.spec.seedHeld {
		for i := 1; i <= f.held; i++ {
			key := fmt.Sprintf("%s-%d", f.project, i)
			putOutboxIssue(t, st.Pool(), records, record.Issue{
				Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: key, Project: f.project,
				Title: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
				Rank: "U", LastDispatchSeq: 1, HandedOver: true,
			})
			f.heldIDs = append(f.heldIDs, pacedCatchUp(t, st.Pool(), records, key, 1, now, record.CatchUpHeldAt))
			f.keys = append(f.keys, key)
			f.board.show(key, "in_progress")
		}
	}
	obstruction := "none"
	admin, err := pgx.Connect(ctx, f.adminDSN)
	if err != nil {
		t.Fatalf("connect to the run's store as its administrator: %v", err)
	}
	defer admin.Close(ctx)
	if f.spec.admission {
		obstruction = "admission-insert-delay"
		backlog := f.project + imageBootBacklogSuffix
		f.board.place(backlog, "backlog", "", false)
		if _, err := admin.Exec(ctx, fmt.Sprintf(`
			create function fixture_slow_dispatch_issue_insert() returns trigger language plpgsql as $$
			begin
				if new.key = '%s' then
					raise log 'fixture admission insert delayed for %%', new.key;
					perform pg_sleep(32);
				end if;
				return new;
			end;
			$$;
			create trigger fixture_slow_dispatch_issue_insert before insert on dispatch_issues
			for each row execute function fixture_slow_dispatch_issue_insert();`, backlog)); err != nil {
			t.Fatalf("install the admission delay: %v", err)
		}
	}
	if f.spec.gate {
		obstruction = "held-read-gate"
		// The earlier waiting-notice reader uses repeatable read. Gate only the
		// catch-up restore's read-committed query over the seeded rows.
		if _, err := admin.Exec(ctx, fmt.Sprintf(`
			create function fixture_held_read_gate(row_id bigint, row_next_at timestamptz) returns boolean
			language plpgsql volatile as $$
			begin
				if row_next_at = '2100-01-01 00:00:00+00'
					and current_setting('transaction_read_only') = 'on'
					and current_setting('transaction_isolation') = 'read committed'
					and position('next_at > $2' in current_query()) > 0 then
					raise log 'fixture held read row %%', row_id;
					perform pg_advisory_xact_lock_shared(%d);
				end if;
				return true;
			end;
			$$;
			alter table outbox enable row level security;
			alter table outbox force row level security;
			create policy fixture_rows on outbox using (true) with check (true);
			create policy fixture_held_read on outbox as restrictive for select using (fixture_held_read_gate(id, next_at));`, imageBootHeldLock)); err != nil {
			t.Fatalf("install the held-read gate: %v", err)
		}
	}
	if f.spec.blockRead {
		obstruction = "held-read-lock"
		if f.lock, err = pgx.Connect(ctx, f.adminDSN); err != nil {
			t.Fatalf("connect the held-read lock: %v", err)
		}
		if _, err := f.lock.Exec(ctx, "select pg_advisory_lock($1)", imageBootHeldLock); err != nil {
			t.Fatalf("take the held-read lock: %v", err)
		}
	}
	var heldBefore int
	if err := admin.QueryRow(ctx, `select count(*) from outbox where kind = $1 and next_at = $2 and split_part(issue, '-', 1) = $3`,
		string(record.OutboxKindNotice), record.CatchUpHeldAt, f.project).Scan(&heldBefore); err != nil {
		t.Fatalf("count the held catch-ups before the boot: %v", err)
	}
	f.writeJSON("seeded.json", map[string]any{
		"heldRows": heldBefore, "issues": len(f.keys), "heldIds": f.heldIDs, "keys": f.keys,
		"project":     f.project,
		"obstruction": map[string]any{"kind": obstruction, "installed": obstruction != "none"},
	})
}

// imageBootState is what the observer reads of GET /legion/v1/state.
type imageBootState struct {
	Daemon struct {
		Project       string `json:"project"`
		Boots         int    `json:"boots"`
		SchemaVersion int    `json:"schemaVersion"`
	} `json:"daemon"`
	WakesWaiting []struct {
		Claim string    `json:"claim"`
		Issue string    `json:"issue"`
		Kind  string    `json:"kind"`
		DueAt time.Time `json:"dueAt"`
	} `json:"wakesWaiting"`
}

// observe watches the qualifying process from its one start: readiness (sampling the database for
// the blocked held read while it waits), the operator route, the restoration of the seeded held
// rows and the controller's start task, and writes out/observed.json and out/driver-done.
func (f *imageBootFixture) observe() {
	t := f.t
	ctx := context.Background()
	if !f.awaitControl("boot-started") {
		t.Fatal("the script never started the qualifying process")
	}
	started, err := os.Stat(f.path("control", "boot-started"))
	if err != nil {
		t.Fatal(err)
	}
	f.bootStarted = started.ModTime()
	admin, err := pgx.Connect(ctx, f.adminDSN)
	if err != nil {
		t.Fatalf("connect the observer: %v", err)
	}
	defer admin.Close(ctx)
	obstruction := map[string]any{"blockedQuery": "", "blockedOnAdvisory": false, "blockedWaitEvent": ""}
	sample := func() {
		if !f.spec.blockRead || obstruction["blockedQuery"] != "" {
			return
		}
		var query, event string
		if err := admin.QueryRow(ctx, `select query, coalesce(wait_event_type, '') || ':' || coalesce(wait_event, '')
			from pg_stat_activity where `+lockwaittest.WaitingOn("advisory")+`
			and query like '%split_part(issue%' limit 1`).Scan(&query, &event); err == nil {
			obstruction["blockedQuery"], obstruction["blockedOnAdvisory"], obstruction["blockedWaitEvent"] = query, true, event
		}
	}
	status := f.awaitReady("boot-exited", sample)
	sample()
	if f.lock != nil {
		_ = f.lock.Close(ctx)
	}
	observed := map[string]any{"obstruction": obstruction, "ready": map[string]any{"readyz": status}}
	if status == http.StatusOK {
		f.observeServing(ctx, admin, observed)
	}
	f.mu.Lock()
	observed["fixture"] = map[string]any{"unexpectedRequests": append([]map[string]string{}, f.unexpected...)}
	f.mu.Unlock()
	f.writeJSON("observed.json", observed)
	f.writeJSON("driver-done.json", map[string]any{"at": time.Now().UTC().Format(time.RFC3339Nano)})
}

// operatorStatus answers the status of GET /legion/v1/operator/claims with bearer, none for "".
func (f *imageBootFixture) operatorStatus(bearer string) int {
	request, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/legion/v1/operator/claims", imageBootDaemonPort), nil)
	if err != nil {
		f.t.Fatal(err)
	}
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	client := http.Client{Timeout: 10 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return 0
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	return response.StatusCode
}

// observeServing reads a serving process: its state, the operator route, the restoration and the
// task, into observed.
func (f *imageBootFixture) observeServing(ctx context.Context, admin *pgx.Conn, observed map[string]any) {
	ready := observed["ready"].(map[string]any)
	ready["operatorAuthorized"] = f.operatorStatus(f.operatorToken)
	ready["operatorStranger"] = f.operatorStatus("")
	var state imageBootState
	client := http.Client{Timeout: 10 * time.Second}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/legion/v1/state", imageBootDaemonPort), nil)
	if err != nil {
		ready["stateReadError"] = err.Error()
		return
	}
	request.Header.Set("Authorization", "Bearer "+f.operatorToken)
	response, err := client.Do(request)
	if err != nil {
		ready["stateStatus"], ready["stateReadError"] = 0, err.Error()
		return
	}
	ready["stateStatus"] = response.StatusCode
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		return
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		ready["stateReadError"] = err.Error()
		return
	}
	if err := os.WriteFile(f.path("out", "state.json"), body, 0o644); err != nil {
		ready["stateReadError"] = err.Error()
		return
	}
	if err := json.Unmarshal(body, &state); err != nil {
		ready["stateReadError"] = err.Error()
		return
	}
	ready["project"] = state.Daemon.Project
	ready["boots"], ready["schemaVersion"] = state.Daemon.Boots, state.Daemon.SchemaVersion
	if state.Daemon.Project != f.project || state.Daemon.SchemaVersion <= 0 {
		return
	}

	// Restoration: each seeded held row is let out (no longer held) or holds a place the state
	// names with the pacer's estimate; a held row with neither was never restored.
	placed := map[string]bool{}
	for _, wake := range state.WakesWaiting {
		if wake.Kind == "catch-up" && !wake.DueAt.IsZero() {
			placed[wake.Issue] = true
		}
	}
	restoration := map[string]any{"gateInstalled": f.spec.gate}
	observed["restoration"] = restoration
	released, stillHeld, placedCount := 0, 0, 0
	for i, id := range f.heldIDs {
		var nextAt time.Time
		err := admin.QueryRow(ctx, `select next_at from outbox where id = $1`, id).Scan(&nextAt)
		if errors.Is(err, pgx.ErrNoRows) {
			released++
			continue
		}
		if err != nil {
			restoration["readError"] = fmt.Sprintf("read held outbox row %d: %v", id, err)
			return
		}
		switch {
		case !record.CatchUpIsHeld(nextAt.UTC()):
			released++
		case placed[f.keys[i]]:
			placedCount++
		default:
			stillHeld++
		}
	}
	restoration["released"], restoration["placed"], restoration["stillHeldUnplaced"] = released, placedCount, stillHeld
	observed["task"] = f.observeTask(ctx, admin)
}

// observeTask follows the daemon controller's start task: the delivery the daemon queued with
// ControllerStartMessage, its acknowledgement and the confirmation a turn gives it, the driver's
// release of the scripted agent's turn, and its retirement with the claim idle. It reads the
// subject's own pending_task_deliveries and claims rows, which hold the delivery while it is
// pending and drop it when it retires.
//
// The prompt's acknowledgement and its turn's agent_start reach the machine on two paths, in
// either order. Acknowledged first, the machine sets the read mark (delivered_at, supervise's
// acked and markRead); started first, the turn confirms the task (confirmed_at) and the later
// acknowledgement moves and writes nothing (ackedInTurn). So the task is taken once either column
// is set, and its acknowledgement is the read mark or, where the turn came first, the scripted
// agent's own logged answer to a prompt of that delivery. Both are recorded apart.
func (f *imageBootFixture) observeTask(ctx context.Context, admin *pgx.Conn) map[string]any {
	project, err := claim.ProjectToken(f.project)
	if err != nil {
		f.t.Fatal(err)
	}
	token := string(claim.ControllerToken(project))
	task := map[string]any{"claim": token, "delivered": false, "confirmed": false, "retired": false}
	var delivery, boundDelivery string
	var delivered, confirmed *time.Time
	read := func() bool {
		err := admin.QueryRow(ctx, `select delivery_id, delivered_at, confirmed_at from pending_task_deliveries
			where claim_token = $1 and position($2 in task) > 0
			and ($3::text = '' or delivery_id = $3)`, token, ControllerStartMessage, boundDelivery).Scan(&delivery, &delivered, &confirmed)
		return err == nil
	}
	until := func(bound time.Duration, done func() bool) bool {
		deadline := time.Now().Add(bound)
		for time.Now().Before(deadline) {
			if done() {
				return true
			}
			time.Sleep(250 * time.Millisecond)
		}
		return false
	}
	if !until(f.wait, func() bool { return read() && (delivered != nil || confirmed != nil) }) {
		task["claimState"] = f.claimState(ctx, admin, token)
		return task
	}
	boundDelivery = delivery
	task["deliveryId"], task["readMark"] = delivery, delivered != nil
	if until(time.Minute, func() bool { return read() && confirmed != nil }) {
		task["confirmed"] = true
		if err := os.WriteFile(f.path("turn", "release-"+delivery), nil, 0o644); err != nil {
			f.t.Fatal(err)
		}
		task["retired"] = until(2*time.Minute, func() bool {
			var pending int
			if err := admin.QueryRow(ctx, `select count(*) from pending_task_deliveries where delivery_id = $1`, delivery).Scan(&pending); err != nil {
				return false
			}
			return pending == 0 && f.claimState(ctx, admin, token) == "idle"
		})
	}
	task["claimState"] = f.claimState(ctx, admin, token)
	seen, acknowledged := f.agentDelivery(delivery)
	task["agentDeliveryId"], task["agentAcknowledged"] = seen, acknowledged
	task["delivered"] = task["readMark"] == true || acknowledged
	return task
}

// claimState is the state the subject's claims table holds for token, "" for none.
func (f *imageBootFixture) claimState(ctx context.Context, admin *pgx.Conn, token string) string {
	var state string
	if err := admin.QueryRow(ctx, `select state from claims where token = $1`, token).Scan(&state); err != nil {
		return ""
	}
	return state
}

// agentDelivery is delivery where the scripted agent logged a prompt of it, else the delivery of the
// last prompt it logged, "" for none; and whether it logged a successful answer to a prompt of
// delivery, which is its acknowledgement.
func (f *imageBootFixture) agentDelivery(delivery string) (string, bool) {
	file, err := os.Open(f.path("agent-out", "agent.jsonl"))
	if err != nil {
		return "", false
	}
	defer file.Close()
	last, seen := "", false
	prompts := map[string]bool{}
	acknowledged := false
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 1<<24)
	for scanner.Scan() {
		var line struct {
			At         float64 `json:"at"`
			Event      string  `json:"event"`
			ID         string  `json:"id"`
			DeliveryID string  `json:"deliveryId"`
			Frame      struct {
				Type    string `json:"type"`
				ID      string `json:"id"`
				Command string `json:"command"`
				Success bool   `json:"success"`
			} `json:"frame"`
		}
		if json.Unmarshal(scanner.Bytes(), &line) != nil || line.At < float64(f.bootStarted.UnixNano())/1e9 {
			continue
		}
		switch {
		case line.Event == "prompt" && line.DeliveryID == delivery:
			seen, prompts[line.ID] = true, true
		case line.Event == "prompt":
			last = line.DeliveryID
		case line.Event == "sent" && line.Frame.Type == "response" && line.Frame.Command == "prompt" && line.Frame.Success && prompts[line.Frame.ID]:
			acknowledged = true
		}
	}
	if seen {
		return delivery, acknowledged
	}
	return last, false
}
