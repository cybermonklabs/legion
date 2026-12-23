package daemon

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// releasedDaemon runs an unmodified release over the same external boundaries as the current
// in-process daemon. Its binaries are inputs; launching one never builds or overlays sources.
// The delivery-rank and admission-rollout proofs share this tmux/RPC-stand-in launcher.
type releasedDaemon struct {
	t                                     *testing.T
	baseLegion, baseStandin, baseContract string
	seedRepo, seedSHA, broker             string
	daemonLog                             io.Writer
	extraConfig                           string
	dispatchTokenBroker                   bool
	// warning asks this exact file to pass config check and boot with the same warning.
	// Only the current-build legacy-key proof sets it; archived launches stay unchanged.
	warning string
	// documents, when set before startBase, is the file a root architect's stand-in reads its
	// issue's primary document from (LEGION_STANDIN_GATE_ARTIFACTS) and registers in its first
	// turn through its own registration's grant. registerGateDocument fills it; unset keeps
	// every stand-in's default turn, which registers nothing.
	documents  string
	documented map[string]string
	// logs is everything the daemon startBase launched last has written to its stdout and stderr,
	// which a proof reads while that daemon runs. startBase replaces it at each launch.
	logs *syncBuffer
}

func (p *releasedDaemon) note(format string, args ...any) { fmt.Printf("   "+format+"\n", args...) }
func rankWriteFile(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// rankRun runs argv in dir and answers its trimmed output, failing t where it fails or has not
// ended by the end of the default span (testwait.Context).
func rankRun(t *testing.T, dir string, argv ...string) string {
	t.Helper()
	return rankRunWithin(t, nil, dir, argv)
}

// rankRunWithin is rankRun under testwait.Context of spans, which begins as argv starts. A child
// argv leaves holding the output, such as a build that a script the span killed had started, has
// a second after argv exits or the span ends; then its pipe is closed and t fails.
func rankRunWithin(t *testing.T, spans []testwait.Span, dir string, argv []string) string {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t, spans...), argv[0], argv[1:]...)
	cmd.WaitDelay = time.Second
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(argv, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// registerGateDocument has issue's root architect register the issue's primary document at version
// 1 in its first turn. The file is replaced whole before the caller hands the issue over, so the
// stand-in never reads a partial map.
func (p *releasedDaemon) registerGateDocument(issue scratchIssue) {
	p.t.Helper()
	if p.documents == "" {
		p.t.Fatal("releasedDaemon.documents names no gate-document file; set it before startBase")
	}
	if p.documented == nil {
		p.documented = map[string]string{}
	}
	p.documented[issue.Key] = issue.PrimaryArtifactID
	p.writeGateDocuments()
}

// clearGateDocuments names no issue again, once each root's registration is recorded, so an
// architect the release relaunches later resumes without registering its gate a second time.
func (p *releasedDaemon) clearGateDocuments() {
	p.t.Helper()
	p.documented = nil
	p.writeGateDocuments()
}

func (p *releasedDaemon) writeGateDocuments() {
	p.t.Helper()
	encoded, err := json.Marshal(p.documented)
	if err != nil {
		p.t.Fatal(err)
	}
	if p.documented == nil {
		encoded = []byte("{}")
	}
	written := p.documents + ".next"
	if err := os.WriteFile(written, encoded, 0o600); err != nil {
		p.t.Fatal(err)
	}
	if err := os.Rename(written, p.documents); err != nil {
		p.t.Fatal(err)
	}
}

// startBase runs the archived executable with the same daemon database the new build can open
// after it stops. An isolated tmux server runs the repository's OMP stand-in, not a model
// (standinOMP).
func (p *releasedDaemon) startBase(r *personHandoverRig) func() {
	t := p.t
	home := shortTempDir(t)
	gateDocuments := ""
	if p.documents != "" {
		p.writeGateDocuments()
		gateDocuments = "export LEGION_STANDIN_GATE_ARTIFACTS=" + shellQuote(p.documents) + "\n"
	}
	wrapper, standinLog := standinOMP(t, home, p.baseContract, p.baseStandin, gateDocuments)

	// Each base daemon gets its own bare repository with the same fixture seed.
	gitRoot := filepath.Join(home, "git")
	local := filepath.Join(gitRoot, "acme", "widgets")
	if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil {
		t.Fatal(err)
	}
	git := fixturegit.Isolated(t, home).With("GIT_ALLOW_PROTOCOL=file")
	git.Run(home, fixturegit.InitBare(local, "main")...)
	git.Run(local, "git", "fetch", "--depth=1", p.seedRepo, "refs/heads/main:refs/heads/main")
	proxy, ca := p.baseGitHub(gitRoot, p.seedSHA)
	ln, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	listener := ln.(*net.TCPListener)
	defer listener.Close()
	fd, err := listener.File()
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	host, port, _ := net.SplitHostPort(listener.Addr().String())
	base := "http://" + listener.Addr().String()
	app := func(role string) string {
		release := fmt.Sprintf(`{"installations":{"acme":{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`, role, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		return `printf '%s\n' ` + shellQuote(release)
	}
	broker := ""
	if p.dispatchTokenBroker {
		broker = "dispatch_token_broker: true\n"
	}
	cfg := rankWriteFile(t, "legion.yaml", fmt.Sprintf(`project: %s
bind: %s
port: %s
daemon_url: %q
postgres_dsn: %q
state_dir: %q
operator_token_file: %q
dispatch_url: %q
dispatch_token_file: %q
%senvoy_url: %q
nats_urls: [%q]
admission_cap: %d
worker_wakes_per_minute: 0
projects: {%s: {}}
omp_invocation: %q
github_apps:
  implement: {app_id: "1", token_command: %q}
  review: {app_id: "2", token_command: %q}
`, r.cfg.Project, host, port, base, r.cfg.PostgresDSN, r.cfg.StateDir, r.cfg.OperatorTokenFile, r.cfg.DispatchURL, r.cfg.DispatchTokenFile, broker, r.cfg.EnvoyURL, p.broker, r.cfg.AdmissionCap, r.cfg.Project, wrapper, app("implement"), app("review")))
	if p.extraConfig != "" {
		file, err := os.OpenFile(cfg, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, writeErr := io.WriteString(file, p.extraConfig)
		closeErr := file.Close()
		if writeErr != nil || closeErr != nil {
			t.Fatalf("append released-daemon configuration: write %v, close %v", writeErr, closeErr)
		}
	}
	tmuxLinkDir, tmuxPath := hosttool.LinkDir(t, "tmux")
	env := archivedDaemonEnv(home, r.cfg.StateDir, tmuxLinkDir, p.baseLegion, wrapper, proxy, ca)
	if p.dispatchTokenBroker {
		env = sharedScratchBroker().withDaemonIdentity(env)
	}
	if p.warning != "" {
		check := exec.CommandContext(t.Context(), p.baseLegion, "config", "check", "--config", cfg)
		check.Dir, check.Env = home, env
		output, err := check.CombinedOutput()
		if err != nil || !strings.Contains(string(output), p.warning) {
			t.Fatalf("legacy configuration check: %v\n%s\nwant warning %q", err, output, p.warning)
		}
		p.note("real legion config check: %s", strings.TrimSpace(string(output)))
	}
	cmd := exec.Command(p.baseLegion, "start", "--config", cfg)
	cmd.Dir = home
	cmd.Env = env
	cmd.ExtraFiles = []*os.File{fd}
	logs := &syncBuffer{}
	p.logs = logs
	cmd.Stdout = logs
	if p.daemonLog != nil {
		cmd.Stdout = io.MultiWriter(logs, p.daemonLog)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	var exit error
	go func() { exit = cmd.Wait(); close(exited) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-exited:
			case <-time.After(25 * time.Second):
				_ = cmd.Process.Kill()
				<-exited
			}
			cleanup := exec.Command(tmuxPath, "-L", "legion-"+strings.ToLower(r.cfg.Project), "kill-server")
			cleanup.Env = env
			_ = cleanup.Run()
		})
	}
	t.Cleanup(stop)
	if !testwait.Holds(35*time.Second, 50*time.Millisecond, func() bool {
		select {
		case <-exited:
			t.Fatalf("base daemon exited: %v\n%s", exit, logs.String())
		default:
		}
		resp, err := pollClient.Get(base + "/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}) {
		t.Fatalf("base daemon did not serve /healthz:\n%s", logs.String())
	}
	if p.warning != "" && !strings.Contains(logs.String(), p.warning) {
		t.Fatalf("the daemon served after reading its legacy file but logged no warning %q:\n%s", p.warning, logs.String())
	}
	r.d = &daemon{t: t, cfg: r.cfg, base: base, client: &http.Client{Timeout: 10 * time.Second}}
	p.note("base legion start serves %s at %s on its own database", r.cfg.Project, base)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("base daemon log:\n%s", logs.String())
			if out, err := os.ReadFile(standinLog); err == nil {
				t.Logf("base OMP stand-in stderr:\n%s", out)
			}
		}
	})
	return stop
}

// archivedDaemonEnv is the environment an archived `legion` runs in under home: the configured
// state's launcher directory first on PATH, then the isolated tmux directory, the binary's
// directory and the existing tool path, the OMP stand-in's wrapper, the held listen socket as fd 3,
// every HTTPS request through the loopback GitHub's CONNECT proxy, and the proxy's certificate
// authority trusted.
func archivedDaemonEnv(home, stateDir, tmuxDir, legion, wrapper, proxy, ca string) []string {
	path := strings.Join([]string{workerbin.LauncherDir(stateDir), tmuxDir, filepath.Dir(legion), os.Getenv("PATH")}, string(os.PathListSeparator))
	return append(fixtureenv.Isolated(home), "PATH="+path, "LEGION_GH_PATH="+os.Getenv("LEGION_GH_PATH"), "LEGION_OMP_PATH="+wrapper,
		"LEGION_LISTEN_FD=3", "TMUX_TMPDIR="+home, "TMUX=", "OMP_PROFILE=", "PI_PROFILE=",
		"HTTPS_PROXY="+proxy, "HTTP_PROXY="+proxy, "ALL_PROXY=", "https_proxy="+proxy, "http_proxy=", "all_proxy=", "NO_PROXY=127.0.0.0/8,localhost,::1", "no_proxy=",
		"SSL_CERT_FILE="+ca, "GIT_SSL_CAINFO="+ca)
}

// standinOMP is the `omp` an archived executable's tmux runtime launches under home: the
// repository's OMP stand-in (built at standin), declaring contract, the daemon API contract of
// the executable, behind the installed plugin manifests and loaded-extension markers the boot's
// probe checks, with extra, the wrapper's export lines, set before it starts the stand-in. The
// wrapper answers `--version` as the fork's 18.18.6 line does and `--help` with a flags table
// that defines --resume-in-cwd, which the boot gate of an executable that resumes with it reads
// (checkPaneResumeInCWD): the stand-in takes the flag on every resume and ignores it. An
// executable that predates the gate never asks. It answers the wrapper's path and the stand-in's
// stderr log beside it.
func standinOMP(t *testing.T, home, contract, standin, extra string) (string, string) {
	t.Helper()
	// The boot probe checks installed plugin package manifests and the loaded-extension markers.
	// The RPC stand-in handles the actual claim registration and ready requests.
	plugins := filepath.Join(home, ".omp/plugins/node_modules/@sjawhar")
	for _, pkg := range []string{"pi-legion", "pi-envoy"} {
		dir := filepath.Join(plugins, pkg)
		if err := os.MkdirAll(filepath.Join(dir, "dist"), 0700); err != nil {
			t.Fatal(err)
		}
		manifest := fmt.Sprintf(`{"name":%q,"version":"1.0.0","legion":{"daemonApiVersion":%s}}`, "@sjawhar/"+pkg, contract)
		if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(manifest), 0600); err != nil {
			t.Fatal(err)
		}
	}
	wrapper := filepath.Join(t.TempDir(), "omp")
	standinLog := filepath.Join(home, "omp-standin.log")
	if err := execfile.Write(wrapper, []byte(`#!/bin/sh
case "$1" in
--version)
  echo omp/18.18.6
  exit 0
  ;;
--help)
  printf '%s\n' '      --resume-in-cwd  Resume in the current working directory'
  exit 0
  ;;
esac
if [ "$1" = models ]; then
  printf '%s\n' LEGION_PLUGIN_LOADED=yes "LEGION_PLUGIN_LOADED_FROM=file://$HOME/.omp/plugins/node_modules/@sjawhar/pi-legion/dist/legion.js" LEGION_PLUGIN_ENVOY_INTERFACE=1 LEGION_ENVOY_INTERFACE=1 "LEGION_ENVOY_LOADED_FROM=file://$HOME/.omp/plugins/node_modules/@sjawhar/pi-envoy/dist/envoy.js" LEGION_PROMPT_AGENTS=resolved LEGION_AGENT_MODELS=resolved LEGION_PROMPT_SKILLS=resolved >&2
  exit 0
fi
export LEGION_STANDIN_PLUGIN_CONTRACT=`+contract+`
`+extra+`exec `+shellQuote(standin)+` "$@" 2>>`+shellQuote(standinLog)+`
`), 0700); err != nil {
		t.Fatal(err)
	}
	return wrapper, standinLog
}

// baseGitHub gives the archived binary's normal api.github.com client a loopback HTTPS stand-in.
// The fixture trusts only its ephemeral certificate and never forwards a CONNECT to the network.
func (p *releasedDaemon) baseGitHub(gitRoot, head string) (string, string) {
	t := p.t
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"api.github.com", "github.com"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true, IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca := rankWriteFile(t, "github-fixture.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})))
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + gitRoot, "GIT_HTTP_EXPORT_ALL=1"}}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "github.com" {
			backend.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/graphql":
			role := "implement"
			if strings.Contains(r.Header.Get("Authorization"), "ghs_review") {
				role = "review"
			}
			fmt.Fprintf(w, `{"data":{"viewer":{"login":"legion-%s[bot]"},"repository":null}}`, role)
		case "/apps/legion-implement":
			fmt.Fprint(w, `{"id":1,"slug":"legion-implement"}`)
		case "/apps/legion-review":
			fmt.Fprint(w, `{"id":2,"slug":"legion-review"}`)
		case "/users/legion-implement[bot]", "/users/legion-review[bot]":
			fmt.Fprint(w, `{"id":42}`)
		case "/installation/repositories":
			fmt.Fprint(w, `{"total_count":1,"repositories":[{"full_name":"acme/widgets"}]}`)
		case "/repos/acme/widgets":
			fmt.Fprint(w, `{"full_name":"acme/widgets","default_branch":"main","private":true}`)
		case "/repos/acme/widgets/git/ref/heads/main", "/repos/acme/widgets/branches/main":
			fmt.Fprintf(w, `{"object":{"sha":%q},"commit":{"sha":%q}}`, head, head)
		case "/repos/acme/widgets/git/refs":
			var ref struct{ Ref, SHA string }
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&ref) != nil ||
				!strings.HasPrefix(ref.Ref, "refs/heads/legion/") || ref.SHA != head {
				http.Error(w, "expected an issue branch at the fixture head", http.StatusBadRequest)
				return
			}
			// The archived daemon fetches the issue branch from Git before provisioning
			// its real tmux workspace. Its REST create and Git fetch must see the same refs.
			cmd := exec.CommandContext(r.Context(), git, "update-ref", ref.Ref, head)
			cmd.Dir = filepath.Join(gitRoot, "acme", "widgets")
			cmd.Env = fixtureenv.Isolated(filepath.Dir(gitRoot))
			if out, err := cmd.CombinedOutput(); err != nil {
				http.Error(w, fmt.Sprintf("create fixture branch: %v: %s", err, out), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"ref":%q,"object":{"sha":%q}}`, ref.Ref, head)
		case "/rate_limit":
			fmt.Fprint(w, `{"resources":{"core":{"limit":5000,"remaining":4999},"graphql":{"limit":5000,"remaining":4999}}}`)
		default:
			http.Error(w, "fixture does not serve "+r.URL.Path, http.StatusNotFound)
		}
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	server.StartTLS()
	t.Cleanup(server.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || (r.Host != "api.github.com:443" && r.Host != "github.com:443") {
			http.Error(w, "only the fixture GitHub address is available", http.StatusBadGateway)
			return
		}
		upstream, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
		if err != nil {
			http.Error(w, "fixture GitHub did not answer", http.StatusBadGateway)
			return
		}
		defer upstream.Close()
		downstream, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer downstream.Close()
		if _, err = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil || rw.Flush() != nil {
			return
		}
		done := make(chan struct{})
		go func() { _, _ = io.Copy(upstream, rw); _ = upstream.Close(); close(done) }()
		_, _ = io.Copy(downstream, upstream)
		_ = downstream.Close()
		<-done
	}))
	t.Cleanup(proxy.Close)
	return proxy.URL, ca
}
