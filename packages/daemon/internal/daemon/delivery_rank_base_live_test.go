//go:build e2e

package daemon

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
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
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sync/errgroup"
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

// buildBase makes the base of the proof this step's: DELIVERY_RANK_BASE_COMMIT, else main's first
// commit before the delivery-rank reader (resolveBase).
func (p *deliveryRankProof) buildBase() {
	p.buildBaseAt(os.Getenv("DELIVERY_RANK_BASE_COMMIT"))
}

// resolveBase answers the commit rev names; an empty rev is main's first commit before the
// delivery-rank reader.
func (p *deliveryRankProof) resolveBase(rev string) string {
	t := p.t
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
	return rankRun(t, p.root, "git", "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
}

// buildBaseAt makes rev's archived legion and Dispatch, the old processes a step runs beside the
// current build's, this step's base, and builds the fixture seed; an empty rev is main's first
// commit before the delivery-rank reader. The proof builds each release once (rankArchives).
func (p *deliveryRankProof) buildBaseAt(rev string) {
	t := p.t
	asked := time.Now()
	a := p.archives.await(t, p.resolveBase(rev))
	p.baseRoot, p.baseLegion, p.baseDispatch = a.root, a.legion, a.dispatch
	p.baseStandin, p.baseContract = a.standin, a.contract

	// Build the fixture seed without relying on objects in the proof checkout.
	work := t.TempDir()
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
	p.note("archived %s: its legion and Dispatch built in %s, ready %s after this step asked", a.commit,
		a.took.Round(time.Millisecond), time.Since(asked).Round(time.Millisecond))
}

// rankArchives builds each archived release the proof runs once, in the background from the
// moment the proof names it (start), so on a cold Go build cache the releases build at the same
// time as each other, as this build's legion and as the steps before theirs. Each go build is
// -trimpath: an archive's directory is new on every run, and without -trimpath Go keys each of the
// archive's packages by that directory, so no run reused another's compiled packages; with it, a
// run with a warm cache compiles nothing of a release it built before.
type rankArchives struct {
	ctx       context.Context
	root, dir string
	mu        sync.Mutex
	builds    map[string]*rankArchive
}

type rankArchive struct {
	commit                                    string
	done                                      chan struct{}
	err                                       error
	took                                      time.Duration
	root, legion, dispatch, standin, contract string
}

func newRankArchives(t *testing.T, root string) *rankArchives {
	s := &rankArchives{ctx: t.Context(), root: root, dir: t.TempDir(), builds: map[string]*rankArchive{}}
	// The test's context ends before its cleanups, which stops each build's commands; this cleanup,
	// registered after the directory's, runs before its removal and waits for every build to end.
	t.Cleanup(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, a := range s.builds {
			<-a.done
		}
	})
	return s
}

// start begins commit's build unless it has begun, and answers it.
func (s *rankArchives) start(commit string) *rankArchive {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.builds[commit]; a != nil {
		return a
	}
	work := filepath.Join(s.dir, commit)
	a := &rankArchive{commit: commit, done: make(chan struct{}), root: filepath.Join(work, "base"),
		legion: filepath.Join(work, "legion"), dispatch: filepath.Join(work, "dispatch"), standin: filepath.Join(work, "omp-standin")}
	s.builds[commit] = a
	go func() {
		defer close(a.done)
		started := time.Now()
		a.err = s.build(a)
		a.took = time.Since(started)
	}()
	return a
}

// await answers commit's build once it has ended, starting it if nothing has.
func (s *rankArchives) await(t *testing.T, commit string) *rankArchive {
	t.Helper()
	a := s.start(commit)
	<-a.done
	if a.err != nil {
		t.Fatalf("archived %s: %v", commit, a.err)
	}
	return a
}

// build archives a.commit and, at the same time as each other, builds its legion and Dispatch and
// this checkout's omp stand-in, and reads its daemon contract.
func (s *rankArchives) build(a *rankArchive) error {
	if err := os.MkdirAll(a.root, 0o700); err != nil {
		return err
	}
	run := func(dir string, argv ...string) (string, error) {
		cmd := exec.CommandContext(s.ctx, argv[0], argv[1:]...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("%s: %v\n%s", strings.Join(argv, " "), err, out)
		}
		return strings.TrimSpace(string(out)), nil
	}
	if _, err := run(s.root, "env", "GIT_ALLOW_PROTOCOL=https:file", "bash", "-o", "pipefail", "-c",
		`git archive "$1" | tar -xf - -C "$2"`, "archive", a.commit, a.root); err != nil {
		return err
	}
	var g errgroup.Group
	build := func(dir, out, pkg string, flags ...string) {
		g.Go(func() error {
			_, err := run(dir, append(append([]string{"go", "build", "-trimpath"}, flags...), "-o", out, pkg)...)
			return err
		})
	}
	build(filepath.Join(a.root, "packages/daemon"), a.legion, "./cmd/legion")
	build(filepath.Join(a.root, "packages/envoy"), a.dispatch, "./cmd/dispatch", "-tags", "testhooks")
	build(filepath.Join(s.root, "packages/daemon"), a.standin, "./internal/runtime/tmux/testdata/omp-standin.go")
	g.Go(func() (err error) {
		a.contract, err = run(a.root, "bash", "scripts/daemon-contract.sh")
		return err
	})
	return g.Wait()
}

func (p *deliveryRankProof) oldBoard() *rankBoardRig {
	return p.withBoard(startScratchDispatchOn(p.t, scratchDispatchOptions{
		root: p.baseRoot, binary: p.baseDispatch, natsURL: p.broker, log: p.dispatchLog,
	}))
}

// boardOverBase is this build's Dispatch on a database built in production's order: the archived
// Dispatch migrates it from empty and stops, then this build's migrates it forward. An archived
// release refuses a database this build created from empty once a migration it holds was edited
// after it (packages/envoy/cmd/dispatch/README.md, "The limit"), while it boots on one it created.
func (p *deliveryRankProof) boardOverBase() *rankBoardRig {
	base := startScratchDispatchOn(p.t, scratchDispatchOptions{
		root: p.baseRoot, binary: p.baseDispatch, natsURL: p.broker, log: p.dispatchLog,
	})
	if !base.stop() {
		p.t.Fatal("the archived Dispatch that migrated the step's database did not stop")
	}
	return p.withBoard(startScratchDispatchOn(p.t, scratchDispatchOptions{
		root: p.root, natsURL: p.broker, log: p.dispatchLog, database: base.database,
	}))
}

// startBase runs the archived executable on an empty database of r's own, which its boot migrates
// to its release's schema, as a daemon of that release does. The clone the project began with holds
// this build's schema, which the archived statements need not read: every daemon of one database
// moves to a release together (docs/rollbacks/20261207052831_step_runs.md), and that release drops
// plan_tasks columns the archived build reads. A step that boots this build on r after the archived
// one stops upgrades that database, as a deployment's roll does. An isolated tmux server runs the
// repository's OMP stand-in, not a model.
func (p *deliveryRankProof) startBase(r *rankProject) func() {
	t := p.t
	r.useDatabase(testdb.Database(t, "legion_rank_base"))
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
	cert, pem := githubFixtureCert(t)
	ca := rankWriteFile(t, "github-fixture.pem", string(pem))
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
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	t.Cleanup(server.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || (r.Host != "api.github.com:443" && r.Host != "github.com:443") {
			http.Error(w, "only the fixture GitHub address is available", http.StatusBadGateway)
			return
		}
		relayConnect(w, server.Listener.Addr().String(), "fixture GitHub did not answer")
	}))
	t.Cleanup(proxy.Close)
	return proxy.URL, ca
}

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
	a.boot()
	p.waitProjectSubject(js, a, a.cfg.Project)
	after, err := consumer.Info(p.t.Context())
	if err != nil {
		p.t.Fatal(err)
	}
	if !after.Created.Equal(before.Created) || after.AckFloor.Stream < before.AckFloor.Stream || after.AckFloor.Consumer < before.AckFloor.Consumer {
		p.t.Fatalf("durable %s was replaced or rewound: before %s %+v, after %s %+v", name, before.Created, before.AckFloor, after.Created, after.AckFloor)
	}
	p.note("branch daemon uses the same durable, with ack floor %+v and project subject", after.AckFloor)
}

// legionState runs this checkout's `legion state` with args against r's daemon, as an operator's
// shell runs it, and answers what it printed; a run that fails fails the step. It presents the
// daemon's operator bearer (--operator-token-file), which every state read needs (contract entry
// 20261130025255).
func (p *deliveryRankProof) legionState(r *rankProject, args ...string) string {
	p.t.Helper()
	argv := []string{"env", "LEGION_DAEMON_URL=" + r.d.base, p.legion, "state", "--operator-token-file", r.d.cfg.OperatorTokenFile}
	return rankRun(p.t, p.root, append(argv, args...)...)
}

func (p *deliveryRankProof) cliRank(r *rankProject) json.RawMessage {
	out := p.legionState(r, "--json")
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
