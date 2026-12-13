//go:build e2e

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
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func rankRun(t *testing.T, dir string, argv ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(argv, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func rankWriteFile(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (p *deliveryRankProof) buildBase() {
	t := p.t
	started := time.Now()
	rev := os.Getenv("DELIVERY_RANK_BASE_COMMIT")
	if rev == "" {
		main := "refs/remotes/origin/main"
		shallow := rankRun(t, p.root, "git", "rev-parse", "--is-shallow-repository") == "true"
		if shallow || exec.Command("git", "-C", p.root, "show-ref", "--verify", "--quiet", main).Run() != nil {
			fetch := []string{"env", "GIT_ALLOW_PROTOCOL=https:file", "git", "fetch", "--quiet", "--no-tags", "--filter=blob:none"}
			if shallow {
				fetch = append(fetch, "--unshallow", "origin", rankRun(t, p.root, "git", "rev-parse", "HEAD"))
			} else {
				fetch = append(fetch, "origin")
			}
			rankRun(t, p.root, append(fetch, "refs/heads/main:"+main)...)
		}
		rev = rankRun(t, p.root, "git", "merge-base", "HEAD", main)
		const reader = "packages/envoy/internal/dispatch/deliveryrank"
		if exec.Command("git", "-C", p.root, "cat-file", "-e", rev+":"+reader).Run() == nil {
			// The reader stays on main after its first addition. The parent of
			// that first path change is therefore the first pre-reader commit
			// the backward first-parent walk would reach.
			history := rankRun(t, p.root, "git", "rev-list", "--first-parent", "--reverse", main, "--", reader)
			added, _, _ := strings.Cut(history, "\n")
			if added == "" {
				t.Fatal("main has no first-parent history for the delivery rank reader")
			}
			rev = added + "^1"
		}
	}
	rev = rankRun(t, p.root, "git", "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	work := t.TempDir()
	p.baseRoot = filepath.Join(work, "base")
	if err := os.Mkdir(p.baseRoot, 0700); err != nil {
		t.Fatal(err)
	}
	rankRun(t, p.root, "env", "GIT_ALLOW_PROTOCOL=https:file", "bash", "-o", "pipefail", "-c",
		`git archive "$1" | tar -xf - -C "$2"`, "archive", rev, p.baseRoot)
	p.baseLegion = filepath.Join(work, "legion")
	p.baseDispatch = filepath.Join(work, "dispatch")
	rankRun(t, filepath.Join(p.baseRoot, "packages/daemon"), "go", "build", "-o", p.baseLegion, "./cmd/legion")
	rankRun(t, filepath.Join(p.baseRoot, "packages/envoy"), "go", "build", "-o", p.baseDispatch, "./cmd/dispatch")
	p.baseStandin = filepath.Join(work, "omp-standin")
	rankRun(t, filepath.Join(p.root, "packages/daemon"), "go", "build", "-o", p.baseStandin, "./internal/runtime/tmux/testdata/omp-standin.go")
	p.baseContract = rankRun(t, p.baseRoot, "bash", "scripts/daemon-contract.sh")

	// Build the fixture seed without relying on objects in the proof checkout.
	p.seedRepo = filepath.Join(work, "seed")
	git := fixturegit.Isolated(t, work).With("GIT_ALLOW_PROTOCOL=file")
	git.Run(work, fixturegit.InitWorkTree(p.seedRepo, "main")...)
	if err := os.WriteFile(filepath.Join(p.seedRepo, "README"), []byte("Delivery rank fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git.Run(p.seedRepo, "git", "add", "README")
	tree := git.Run(p.seedRepo, "git", "write-tree")
	p.seedSHA = git.Run(p.seedRepo, "git", "commit-tree", tree, "-m", "Seed delivery rank fixture")
	git.Run(p.seedRepo, "git", "update-ref", "refs/heads/main", p.seedSHA)
	p.note("archived %s and built its legion and Dispatch serially in %s", rev, time.Since(started).Round(time.Millisecond))
}

func (p *deliveryRankProof) oldBoard() *rankBoardRig {
	return p.withBoard(startScratchDispatchOn(p.t, scratchDispatchOptions{
		root: p.baseRoot, binary: p.baseDispatch, natsURL: p.broker, log: p.dispatchLog,
	}))
}

// startBase runs the archived executable with the same daemon database the new build can open
// after it stops. An isolated tmux server runs the repository's OMP stand-in, not a model.
func (p *deliveryRankProof) startBase(r *rankProject) func() {
	t := p.t
	home := shortTempDir(t)
	wrapper, standinLog := standinOMP(t, home, p.baseContract, p.baseStandin)

	// Each base daemon gets its own bare repository with the same fixture seed.
	gitRoot := filepath.Join(home, "git")
	local := filepath.Join(gitRoot, "acme", "widgets")
	if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil {
		t.Fatal(err)
	}
	git := fixturegit.Isolated(t, home).With("GIT_ALLOW_PROTOCOL=file")
	git.Run(home, fixturegit.InitBare(local, "main")...)
	git.Run(local, "git", "fetch", "--depth=1", p.seedRepo, "refs/heads/main:refs/heads/main")
	proxy, ca := loopbackGitHub(t, gitRoot, p.seedSHA, nil)
	ln, err := testnats.ListenLoopback()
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
	cfg := rankWriteFile(t, "legion.yaml", fmt.Sprintf(`project: %s
bind: %s
port: %s
daemon_url: %q
postgres_dsn: %q
state_dir: %q
operator_token_file: %q
dispatch_url: %q
dispatch_token_file: %q
envoy_url: %q
nats_urls: [%q]
admission_cap: %d
worker_wakes_per_minute: 0
projects: {%s: {}}
omp_invocation: %q
github_apps:
  implement: {app_id: "1", token_command: %q}
  review: {app_id: "2", token_command: %q}
`, r.cfg.Project, host, port, base, r.cfg.PostgresDSN, r.cfg.StateDir, r.cfg.OperatorTokenFile, r.cfg.DispatchURL, r.cfg.DispatchTokenFile, r.cfg.EnvoyURL, p.broker, r.cfg.AdmissionCap, r.cfg.Project, wrapper, app("implement"), app("review")))
	env := archivedDaemonEnv(home, r.cfg.StateDir, p.baseLegion, wrapper, proxy, ca)
	cmd := exec.Command(p.baseLegion, "start", "--config", cfg)
	cmd.Dir = home
	cmd.Env = env
	cmd.ExtraFiles = []*os.File{fd}
	logs := &syncBuffer{}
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
			stopLegion(cmd, exited)
			cleanup := exec.Command("tmux", "-L", "legion-"+strings.ToLower(r.cfg.Project), "kill-server")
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
// state's launcher directory first on PATH, then the binary's directory and the existing tool
// path, the OMP stand-in's wrapper, the held listen socket as fd 3, a tmux server of home's own,
// every HTTPS request through the loopback GitHub's CONNECT proxy, and the proxy's certificate
// authority trusted.
func archivedDaemonEnv(home, stateDir, legion, wrapper, proxy, ca string) []string {
	path := strings.Join([]string{workerbin.LauncherDir(stateDir), filepath.Dir(legion), os.Getenv("PATH")}, string(os.PathListSeparator))
	return append(fixtureenv.Isolated(home), "PATH="+path, "LEGION_GH_PATH="+os.Getenv("LEGION_GH_PATH"), "LEGION_OMP_PATH="+wrapper,
		"LEGION_LISTEN_FD=3", "TMUX_TMPDIR="+home, "TMUX=", "OMP_PROFILE=", "PI_PROFILE=",
		"HTTPS_PROXY="+proxy, "HTTP_PROXY="+proxy, "ALL_PROXY=", "https_proxy="+proxy, "http_proxy=", "all_proxy=", "NO_PROXY=127.0.0.0/8,localhost,::1", "no_proxy=",
		"SSL_CERT_FILE="+ca, "GIT_SSL_CAINFO="+ca)
}

// stopLegion ends a started `legion` with SIGTERM, as a deployment's restart does, kills it after
// 25 s, and returns once it has exited (exited closes when its Wait returns).
func stopLegion(cmd *exec.Cmd, exited <-chan struct{}) {
	_ = cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-exited:
	case <-time.After(25 * time.Second):
		_ = cmd.Process.Kill()
		<-exited
	}
}

// standinOMP is the `omp` an archived executable's tmux runtime launches under home: the
// repository's OMP stand-in (built at standin), declaring contract, the daemon API contract of
// the executable, behind the installed plugin manifests and loaded-extension markers the boot's
// probe checks. It answers `--version` as the fork's 18.18.6 line does and `--help` with the
// --resume-in-cwd line the tmux boot gate reads (checkPaneResumeInCWD), and every pane's resume
// carries that flag, which the stand-in ignores. It answers the wrapper's path and the
// stand-in's stderr log beside it.
func standinOMP(t *testing.T, home, contract, standin string) (string, string) {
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
	if err := testexec.WriteFile(wrapper, []byte(`#!/bin/sh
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
exec `+shellQuote(standin)+` "$@" 2>>`+shellQuote(standinLog)+`
`), 0700); err != nil {
		t.Fatal(err)
	}
	return wrapper, standinLog
}

// loopbackGitHub gives an archived binary's normal api.github.com client a loopback HTTPS
// stand-in, serving the repositories under gitRoot over Git at head. The fixture trusts only its
// ephemeral certificate and never forwards a CONNECT to the network. answer may serve the caller's
// additional API records. It answers the CONNECT proxy's URL and the certificate's file.
func loopbackGitHub(t *testing.T, gitRoot, head string, answer func(http.ResponseWriter, *http.Request) bool) (string, string) {
	t.Helper()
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
		if answer != nil && answer(w, r) {
			return
		}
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

// upgrade boots the branch daemon over a pre-reader base's Dispatch durable. The durable keeps
// its creation time and its acknowledgement floor, and its filter narrows to Dispatch's issue
// events alone. The new project consumer hears every project's update and starts just after the
// durable's floor as the base left it once stopped, which the branch daemon reads at its boot, so
// no update the base left pending is lost. That floor is read once the base has stopped: the
// pulse issue and its patch each publish an event, and the base may still deliver and acknowledge
// one of them after the first read, which gives only the creation time and the floor the durable
// must not fall below.
func (p *deliveryRankProof) upgrade() {
	a := p.board().project("A", rankPriority, 1)
	stop := p.startBase(a)
	pulse := a.file("Cursor advance", 2, nil)
	a.patch(pulse.Key, asPerson, map[string]any{"title": "Cursor advances again"})
	js := workflowJetStream(p.t, p.broker)
	name := "legion-go-" + a.cfg.Project + "-dispatch"
	consumer, err := js.Consumer(p.t.Context(), "ENVOY_NOTIFICATIONS", name)
	if err != nil {
		p.t.Fatal(err)
	}
	var before *jetstream.ConsumerInfo
	testwait.WithinPolling(p.t, 15*time.Second, 50*time.Millisecond, "base durable to acknowledge a Dispatch event", func() bool {
		before, err = consumer.Info(p.t.Context())
		return err == nil && before.AckFloor.Consumer > 0 && before.NumAckPending == 0
	})
	subject := "notifications.dispatch.project." + a.cfg.Project + ".project.updated"
	if slices.Contains(before.Config.FilterSubjects, subject) {
		p.t.Fatal("base durable already has the project subject; use a pre-reader base")
	}
	p.note("base durable %s created %s, ack floor %+v", name, before.Created, before.AckFloor)
	stop()
	stopped, err := consumer.Info(p.t.Context())
	if err != nil {
		p.t.Fatal(err)
	}
	p.note("base stopped with durable %s's ack floor %+v", name, stopped.AckFloor)
	a.boot()
	const issues, updates = "notifications.dispatch.issue.>", "notifications.dispatch.project.*.project.updated"
	projectName := "legion-go-" + a.cfg.Project + "-project"
	var project *jetstream.ConsumerInfo
	testwait.WithinPolling(p.t, 15*time.Second, 50*time.Millisecond, "project consumer "+projectName+" to exist", func() bool {
		projectConsumer, err := js.Consumer(p.t.Context(), "ENVOY_NOTIFICATIONS", projectName)
		if err != nil {
			return false
		}
		project = projectConsumer.CachedInfo()
		return true
	})
	if start := stopped.AckFloor.Stream + 1; project.Config.FilterSubject != updates || len(project.Config.FilterSubjects) != 0 ||
		project.Config.DeliverPolicy != jetstream.DeliverByStartSequencePolicy || project.Config.OptStartSeq != start {
		p.t.Fatalf("project consumer %s filters %q %v from %v at %d, want %s alone from stream sequence %d, just after %s's floor once the base stopped",
			projectName, project.Config.FilterSubject, project.Config.FilterSubjects, project.Config.DeliverPolicy, project.Config.OptStartSeq, updates, start, name)
	}
	after, err := consumer.Info(p.t.Context())
	if err != nil {
		p.t.Fatal(err)
	}
	if !after.Created.Equal(before.Created) || after.AckFloor.Stream < before.AckFloor.Stream || after.AckFloor.Consumer < before.AckFloor.Consumer {
		p.t.Fatalf("durable %s was replaced or rewound: before %s %+v, after %s %+v", name, before.Created, before.AckFloor, after.Created, after.AckFloor)
	}
	if after.Config.FilterSubject != issues || len(after.Config.FilterSubjects) != 0 {
		p.t.Fatalf("durable %s filters %q %v after the upgrade, want %s alone", name, after.Config.FilterSubject, after.Config.FilterSubjects, issues)
	}
	p.note("branch daemon keeps durable %s, created %s, with ack floor %+v and the filter %s alone; %s hears %s from stream sequence %d",
		name, after.Created, after.AckFloor, issues, projectName, updates, project.Config.OptStartSeq)
}

func (p *deliveryRankProof) cliRank(r *rankProject) json.RawMessage {
	out := rankRun(p.t, p.root, "env", "LEGION_DAEMON_URL="+r.d.base, p.legion, "state", "--json")
	var s struct {
		Admission struct {
			Rank json.RawMessage `json:"rank"`
		} `json:"admission"`
	}
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		p.t.Fatalf("legion state output: %v", err)
	}
	return s.Admission.Rank
}
