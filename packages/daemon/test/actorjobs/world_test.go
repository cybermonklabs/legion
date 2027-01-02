//go:build actorjobs

package actorjobs

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/sjawhar/legion/atefake"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const (
	worldProject = "AJOBS"

	streamHost        = "stream.actorjobs.test"
	launcherTokenHost = "launcher-token.actorjobs.test"
	modelTokenHost    = "model-token.actorjobs.test"
	cipherTokenHost   = "cipher-token.actorjobs.test"
	envoyHost         = "envoy.actorjobs.test"
	listenerHost      = "envoy-listener.actorjobs.test"
	dispatchHost      = "dispatch.actorjobs.test"
	cipherHost        = "cipher.actorjobs.test"
	airlockHost       = "airlock.actorjobs.test"
	poolerHost        = "pooler.actorjobs.test"
	poolerPort        = 6432
	modelGatewayHost  = "model-gateway.internal.theorem.dev"

	issueTemplate          = "legion-issue"
	controllerTemplate     = "legion-controller"
	issueColdTemplate      = "legion-issue-cold"
	controllerColdTemplate = "legion-controller-cold"

	imageCAFile         = "/opt/legion/ca/ca.pem"
	imageSessionDSNFile = "/opt/legion/session/dsn"
	imageRolesDir       = "/run/legion/roles"
	imageMetadataDir    = "/run/ate"
	imageLegion         = "/opt/legion/bin/legion"
	imageOMP            = "/opt/omp/bin/omp"

	actorTemplateEnv = "ACTORJOBS_TEMPLATE"
)

const (
	routeLauncher = "launcher"
	routeModel    = "model_gateway"
	routeCipher   = "cipher"
)

type worldOptions struct {
	coldTemplates    bool
	extraYAML        string
	extraActorsYAML  string
	daemonEnv        []string
	launcherEnv      []string
	tokenLife        time.Duration
	tokenHook        func(a *actorRecord, route string, w http.ResponseWriter) bool
	legionByTemplate map[string]string
	ompByTemplate    map[string]string
	noDaemon         bool
}

type world struct {
	t         *testing.T
	dir       string
	opts      worldOptions
	index     int
	ca        *testCA
	nats      *natsServer
	broker    *broker
	dispatch  *dispatchServer
	github    *githubFake
	listener  *testenvoy.Listener
	issuer    *actorIssuer
	substrate *substrateFake
	gateway   *tokenVerifier
	cipher    *tokenVerifier
	airlock   *tokenVerifier
	egress    map[string]*tlsEndpoint
	pooler    *forwarder
	control   string
	daemon    *daemonProcess

	project, atespace                 string
	daemonPort                        int
	daemonURL, daemonCert, daemonKey  string
	legionDSN, operatorTokenFile      string
	operatorToken, omp, pluginVersion string

	mu     sync.Mutex
	actors map[string]*actorRecord
	book   addressBook
}

var worldCount atomic.Int64

func newWorld(t *testing.T, opts worldOptions) *world {
	t.Helper()
	dir, err := os.MkdirTemp("", "actorjobs-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the world's files are kept at %s", dir)
			return
		}
		_ = os.RemoveAll(dir)
	})
	w := &world{t: t, dir: dir, opts: opts, index: int(worldCount.Add(1)), project: worldProject, actors: map[string]*actorRecord{}, egress: map[string]*tlsEndpoint{}}
	if w.atespace, err = actors.Atespace(w.project); err != nil {
		t.Fatal(err)
	}
	w.pluginVersion = strconv.Itoa(api.DaemonAPIVersion())
	w.ca = newTestCA(t, dir)
	w.nats = startNATS(t, dir)
	w.broker = startBroker(t, dir)
	w.dispatch = startDispatch(t, dir, w.broker, w.nats.url)
	w.dispatch.createProject(t, w.project)
	w.dispatch.asPerson(t, http.MethodPatch, "/api/v2/projects/"+w.project, map[string]string{"default_repository": githubOwner + "/" + githubRepo}, http.StatusOK)
	w.github = startGitHub(t, dir, w.ca)
	w.listener = testenvoy.Start(t, testbuild.EnvoyBinary(t, "./cmd/listener"), w.nats.url, testenvoy.Options{MachineID: fmt.Sprintf("actorjobs-%d", w.index)})
	w.issuer = startIssuer(t, w.ca)
	w.startEgress()
	w.control = w.startControl()
	w.substrate = startSubstrate(t, dir, w.ca, w.templates())
	w.omp = ompStandin(t)
	w.legionDSN = testdb.PlainDatabase(t, "actorjobs_legion")
	w.operatorToken = "actorjobs-operator-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	w.operatorTokenFile = writeFile(t, filepath.Join(dir, "operator-token"), w.operatorToken+"\n")
	w.daemonPort = freePort(t, "127.0.0.1")
	w.daemonURL = "https://localhost:" + strconv.Itoa(w.daemonPort)
	w.daemonCert, w.daemonKey = w.ca.leafFiles(dir, "daemon", "localhost", "127.0.0.1", streamHost)
	if !opts.noDaemon {
		w.daemon = w.startDaemon()
	}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, a := range w.actorsOf("") {
			t.Logf("actor %s (template %s, %d image starts), PID 1 log:\n%s", a.key, a.template, a.images.Load(), a.pid1Log())
		}
	})
	return w
}

func (w *world) templates() map[string]atefake.Template {
	exe, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	names := []string{issueTemplate, controllerTemplate}
	if w.opts.coldTemplates {
		names = append(names, issueColdTemplate, controllerColdTemplate)
	}
	out := map[string]atefake.Template{}
	for _, name := range names {
		out[name] = atefake.Template{ExternalVolume: true, Command: []string{"/usr/bin/env", actorRootEnv + "=" + w.control, actorTemplateEnv + "=" + name, exe}}
	}
	return out
}

func (w *world) egressIP(service int) string {
	return fmt.Sprintf("127.%d.1.%d", 20+w.index, service)
}

func (w *world) actorIP(index, service int) string {
	return fmt.Sprintf("127.%d.%d.%d", 20+w.index, 10+index, service)
}

func (w *world) startEgress() {
	t := w.t
	w.gateway = newTokenVerifier(w.issuer, config.ModelGatewayAudience)
	w.cipher = newTokenVerifier(w.issuer, "https://"+cipherHost)
	w.airlock = newTokenVerifier(w.issuer, "https://"+cipherHost)
	w.egress[dispatchHost] = startTLSEndpoint(t, w.ca, w.egressIP(2)+":443", dispatchHost, reverseProxy(w.dispatch.base))
	w.egress[listenerHost] = startTLSEndpoint(t, w.ca, w.egressIP(3)+":443", listenerHost, reverseProxy(w.listener.BaseURL()))
	w.egress[envoyHost] = startTLSEndpoint(t, w.ca, w.egressIP(4)+":443", envoyHost, nil)
	w.egress[cipherHost] = startTLSEndpoint(t, w.ca, w.egressIP(5)+":443", cipherHost, w.cipher)
	w.egress[airlockHost] = startTLSEndpoint(t, w.ca, w.egressIP(6)+":443", airlockHost, w.airlock)
	w.egress[modelGatewayHost] = startTLSEndpoint(t, w.ca, w.egressIP(8)+":443", modelGatewayHost, w.gateway)
	pg, err := url.Parse(testdb.ServerDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	upstream := pg.Host
	if pg.Port() == "" {
		upstream = net.JoinHostPort(cmpOr(pg.Hostname(), "localhost"), "5432")
	}
	w.pooler = startForwarder(t, net.JoinHostPort(w.egressIP(7), strconv.Itoa(poolerPort)), upstream)
}

func (w *world) hostsFile(a *actorRecord) string {
	var b strings.Builder
	b.WriteString("127.0.0.1 localhost\n")
	for host, service := range map[string]int{streamHost: 2, launcherTokenHost: 3, modelTokenHost: 4, cipherTokenHost: 5} {
		fmt.Fprintf(&b, "%s %s\n", w.actorIP(a.index, service), host)
	}
	for host, service := range map[string]int{dispatchHost: 2, listenerHost: 3, envoyHost: 4, cipherHost: 5, airlockHost: 6, poolerHost: 7, modelGatewayHost: 8} {
		fmt.Fprintf(&b, "%s %s\n", w.egressIP(service), host)
	}
	return b.String()
}

type actorRecord struct {
	w                       *world
	key, atespace, name     string
	template                string
	index                   int
	metadata, volume, share string
	stream                  *forwarder
	routes                  map[string]*tlsEndpoint
	images                  atomic.Int64
	mu                      sync.Mutex
}

func (a *actorRecord) metadataFile(name string) string {
	a.mu.Lock()
	dir := a.metadata
	a.mu.Unlock()
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func (a *actorRecord) uid() string { return a.metadataFile("actor-uid") }

func (a *actorRecord) activation() string { return a.metadataFile("activation-uid") }

func (a *actorRecord) launcherPID() int {
	a.mu.Lock()
	share := a.share
	a.mu.Unlock()
	raw, err := os.ReadFile(filepath.Join(share, "launcher.pid"))
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	return pid
}

func (a *actorRecord) pid1Log() string {
	a.mu.Lock()
	share := a.share
	a.mu.Unlock()
	raw, _ := os.ReadFile(filepath.Join(share, "pid1.log"))
	return string(raw)
}

func (w *world) startControl() string {
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/image" {
			http.NotFound(rw, r)
			return
		}
		q := r.URL.Query()
		plan, err := w.imagePlan(q.Get("atespace"), q.Get("name"), q.Get("template"), q.Get("volume"), q.Get("share"), q.Get("metadata"))
		if err != nil {
			http.Error(rw, err.Error(), http.StatusInternalServerError)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(plan)
	}))
	w.t.Cleanup(server.Close)
	return server.URL
}

func (w *world) record(atespace, name, template string) *actorRecord {
	key := atespace + "/" + name
	w.mu.Lock()
	defer w.mu.Unlock()
	if a, ok := w.actors[key]; ok {
		a.template = template
		return a
	}
	a := &actorRecord{w: w, key: key, atespace: atespace, name: name, template: template, index: w.book.actorIndex(key), routes: map[string]*tlsEndpoint{}}
	w.actors[key] = a
	a.stream = startForwarder(w.t, w.actorIP(a.index, 2)+":443", net.JoinHostPort("127.0.0.1", strconv.Itoa(w.daemonPort)))
	for route, spec := range map[string]struct {
		service  int
		host     string
		audience string
	}{
		routeLauncher: {3, launcherTokenHost, "https://" + streamHost},
		routeModel:    {4, modelTokenHost, config.ModelGatewayAudience},
		routeCipher:   {5, cipherTokenHost, "https://" + cipherHost},
	} {
		a.routes[route] = startTLSEndpoint(w.t, w.ca, w.actorIP(a.index, spec.service)+":443", spec.host, w.tokenRoute(a, route, spec.audience))
	}
	return a
}

func (w *world) tokenRoute(a *actorRecord, route, audience string) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/actor-token" {
			http.Error(rw, "the token route serves GET /v1/actor-token alone", http.StatusNotFound)
			return
		}
		if w.opts.tokenHook != nil && w.opts.tokenHook(a, route, rw) {
			return
		}
		token, err := w.issuer.actorToken(a.atespace, a.name, a.uid(), audience, cmpOr(w.opts.tokenLife, 10*time.Minute))
		if err != nil {
			http.Error(rw, err.Error(), http.StatusInternalServerError)
			return
		}
		rw.Header().Set("Content-Type", "application/jwt")
		_, _ = rw.Write([]byte(token))
	})
}

func (w *world) imagePlan(atespace, name, template, volume, share, metadata string) (imagePlan, error) {
	if atespace == "" || name == "" || template == "" || volume == "" || share == "" || metadata == "" {
		return imagePlan{}, fmt.Errorf("the image request names no atespace, name, template, volume, share or metadata")
	}
	a := w.record(atespace, name, template)
	a.mu.Lock()
	a.metadata, a.volume, a.share = metadata, volume, share
	a.mu.Unlock()
	w.t.Logf("actor %s (template %s) asks for its image, start %d: volume %s, share %s", a.key, template, a.images.Add(1), volume, share)
	hosts := filepath.Join(share, "hosts")
	if err := os.WriteFile(hosts, []byte(w.hostsFile(a)), 0o644); err != nil {
		return imagePlan{}, err
	}
	bins := legionBinariesOf(w.t)
	legion := cmpOr(w.opts.legionByTemplate[template], bins.legion)
	omp := cmpOr(w.opts.ompByTemplate[template], w.omp)
	ca, err := os.ReadFile(w.ca.file)
	if err != nil {
		return imagePlan{}, err
	}
	env := []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/home/legion", "TMPDIR=/tmp", "LANG=C.UTF-8",
		"LEGION_WORKER_STREAM_CA_FILE=" + imageCAFile, "SSL_CERT_FILE=" + imageCAFile,
		"LEGION_STANDIN_PLUGIN_CONTRACT=" + w.pluginVersion,
	}
	env = append(env, w.opts.launcherEnv...)
	return imagePlan{
		Root: filepath.Join(share, "root"),
		Dirs: []string{"/run/legion/gh", "/run/legion/private", "/run/legion/state", "/run/legion/home", "/run/legion/providers",
			"/run/legion/agent-secrets", imageRolesDir, "/run/lock", "/home/legion", "/opt/legion/pi-envoy", "/opt/legion/pi-legion"},
		Files: []imageFile{
			{Target: imageCAFile, Body: string(ca), Mode: 0o644},
			{Target: imageSessionDSNFile, Body: testdb.ServerDSN(w.t) + "\n", Mode: 0o600},
		},
		Binds: []imageBind{
			{Source: legion, Target: imageLegion},
			{Source: omp, Target: imageOMP},
			{Source: metadata, Target: imageMetadataDir},
			{Source: volume, Target: "/legion"},
			{Source: hosts, Target: "/etc/hosts"},
		},
		Argv: []string{imageLegion, "launcher", "--actor", "--connect", "wss://" + streamHost + ":443/stream",
			"--actor-token-url", "https://" + launcherTokenHost, "--actor-token-ca-file", imageCAFile,
			"--actor-metadata", imageMetadataDir, "--roles-dir", imageRolesDir},
		Env: env,
		Dir: "/legion",
	}, nil
}

func (w *world) actorsOf(template string) []*actorRecord {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []*actorRecord
	for _, a := range w.actors {
		if template == "" || a.template == template {
			out = append(out, a)
		}
	}
	return out
}

func (w *world) waitActor(template string, within time.Duration) *actorRecord {
	w.t.Helper()
	deadline := time.Now().Add(within)
	for {
		for _, a := range w.actorsOf(template) {
			if a.launcherPID() != 0 && strings.Contains(a.pid1Log(), pidOneLine) {
				return a
			}
		}
		if w.daemon != nil {
			w.daemon.requireRunning()
		}
		if time.Now().After(deadline) {
			listed, err := w.substrate.actors(context.Background(), w.atespace)
			var logs strings.Builder
			for _, a := range w.actorsOf("") {
				fmt.Fprintf(&logs, "actor %s (template %s) PID 1 log:\n%s\n", a.key, a.template, a.pid1Log())
			}
			w.t.Fatalf("no actor of template %s started its PID 1 within %s; Agent Substrate lists %d actors in %s (%v)\n%sdaemon output:\n%s",
				template, within, len(listed), w.atespace, err, logs.String(), w.daemonOutput())
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (w *world) daemonOutput() string {
	if w.daemon == nil || w.daemon.proc == nil {
		return "(no daemon)"
	}
	return w.daemon.output.String()
}

type standinReport struct {
	Pid        int      `json:"pid"`
	Argv       []string `json:"argv"`
	SessionID  string   `json:"sessionId"`
	ClaimToken string   `json:"claimToken"`
	path       string
}

func (a *actorRecord) standins() []standinReport {
	a.mu.Lock()
	volume := a.volume
	a.mu.Unlock()
	var out []standinReport
	_ = filepath.WalkDir(volume, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && strings.Count(strings.TrimPrefix(path, volume), string(filepath.Separator)) > 4 {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasPrefix(d.Name(), "standin-") && strings.HasSuffix(d.Name(), ".json") {
			raw, err := os.ReadFile(path)
			var r standinReport
			if err == nil && json.Unmarshal(raw, &r) == nil {
				r.path = path
				out = append(out, r)
			}
		}
		return nil
	})
	return out
}

func (a *actorRecord) waitStandin(t *testing.T, within time.Duration) standinReport {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		if reports := a.standins(); len(reports) > 0 {
			return reports[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("no role of actor %s registered with the daemon within %s (no stand-in report in its volume); PID 1 log:\n%s\ndaemon output:\n%s",
				a.key, within, a.pid1Log(), a.w.daemonOutput())
		}
		time.Sleep(200 * time.Millisecond)
	}
}

type tokenVerifier struct {
	issuer   *actorIssuer
	audience string
	mu       sync.Mutex
	accepted []string
	refused  []string
}

func newTokenVerifier(issuer *actorIssuer, audience string) *tokenVerifier {
	return &tokenVerifier{issuer: issuer, audience: audience}
}

func (v *tokenVerifier) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	subject, err := v.verify(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	v.mu.Lock()
	if err != nil {
		v.refused = append(v.refused, err.Error())
	} else {
		v.accepted = append(v.accepted, subject)
	}
	v.mu.Unlock()
	if err != nil {
		http.Error(w, "refused: "+err.Error(), http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"subject": subject, "path": r.URL.Path})
}

func (v *tokenVerifier) verify(raw string) (string, error) {
	token, err := jwt.ParseSigned(raw, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return "", err
	}
	var claims jwt.Claims
	if err := token.Claims(v.issuer.key.Public(), &claims); err != nil {
		return "", err
	}
	if err := claims.ValidateWithLeeway(jwt.Expected{Issuer: v.issuer.url, AnyAudience: jwt.Audience{v.audience}, Time: time.Now()}, time.Minute); err != nil {
		return "", err
	}
	return claims.Subject, nil
}

func (v *tokenVerifier) seen() (accepted, refused []string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]string(nil), v.accepted...), append([]string(nil), v.refused...)
}
