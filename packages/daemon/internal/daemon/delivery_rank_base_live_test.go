//go:build e2e

package daemon

import (
	"bytes"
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
	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/envoy/testgo"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// rankFixtureSpan is the span of a command of rankRunLong, one that builds a fixture or fetches
// history (a go build, a Dispatch build, a git fetch): a cold build or an unshallow fetch on a
// loaded machine takes minutes. Every other command, `legion state` against a rank daemon among
// them, runs under rankRun and ends at the default span.
const rankFixtureSpan = testwait.Span(30 * time.Minute)

// rankRun runs argv in dir and answers its trimmed output, failing t where it fails or has not
// ended by the end of the default span (testwait.Context).
func rankRun(t *testing.T, dir string, argv ...string) string {
	t.Helper()
	return rankRunWithin(t, nil, dir, argv)
}

// rankRunLong is rankRun at rankFixtureSpan.
func rankRunLong(t *testing.T, dir string, argv ...string) string {
	t.Helper()
	return rankRunWithin(t, []testwait.Span{rankFixtureSpan}, dir, argv)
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

// rankGo runs go with args in dir, with env added to the test's own, at rankFixtureSpan as
// rankRunLong runs a build, through testgo.Output, which streams go's standard error to the test's
// as go writes it. A child go leaves holding the output has a second after go exits or the span
// ends; then its pipe is closed and t fails.
func rankGo(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t, rankFixtureSpan), "go", args...)
	cmd.WaitDelay = time.Second
	cmd.Dir = dir
	if len(env) != 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	if _, err := testgo.Output(cmd); err != nil {
		t.Fatal(err)
	}
}

func rankWriteFile(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// buildBase builds the base of the proof: DELIVERY_RANK_BASE_COMMIT, else main's first commit
// before the delivery-rank reader (buildBaseAt).
func (p *deliveryRankProof) buildBase() {
	p.buildBaseAt(os.Getenv("DELIVERY_RANK_BASE_COMMIT"))
}

// buildBaseAt archives rev and builds its legion and Dispatch, the old processes a step runs
// beside the current build's; an empty rev is main's first commit before the delivery-rank reader.
func (p *deliveryRankProof) buildBaseAt(rev string) {
	t := p.t
	if dir := os.Getenv("RANK_PRE_READER"); dir != "" {
		if rev == dispatchWithoutRankRevisions {
			dir = os.Getenv("RANK_NO_REVISIONS")
		}
		p.baseRoot = p.root
		p.baseDispatch = filepath.Join(dir, "dispatch")
		p.base = rankSuppliedDaemon(t, p.root, dir, t.TempDir())
		return
	}
	started := time.Now()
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
			rankRunLong(t, p.root, append(fetch, "refs/heads/main:"+main)...)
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
	p.base.legion = filepath.Join(work, "legion")
	p.baseDispatch = filepath.Join(work, "dispatch")
	rankGo(t, filepath.Join(p.baseRoot, "packages/daemon"), nil, "build", "-o", p.base.legion, "./cmd/legion")
	rankGo(t, filepath.Join(p.baseRoot, "packages/envoy"), nil, "build", "-tags", "testhooks", "-o", p.baseDispatch, "./cmd/dispatch")
	p.base.standin, p.base.seedRepo, p.base.seedSHA = rankStandinAndSeed(t, p.root, work)
	p.base.contract = rankRun(t, p.baseRoot, "bash", "scripts/daemon-contract.sh")
	p.note("archived %s and built its legion and Dispatch serially in %s", rev, time.Since(started).Round(time.Millisecond))
}

// rankStandinAndSeed builds the repository's OMP stand-in from root, which an archived daemon's
// panes run in place of a model, and the fixture seed each such daemon's repository fetches, a
// commit made in work without relying on objects in the proof checkout.
func rankStandinAndSeed(t *testing.T, root, work string) (standin, seedRepo, seedSHA string) {
	t.Helper()
	standin = os.Getenv("RANK_STANDIN")
	if standin == "" {
		standin = filepath.Join(work, "omp-standin")
		rankGo(t, filepath.Join(root, "packages/daemon"), nil, "build", "-o", standin, "./internal/runtime/tmux/testdata/omp-standin.go")
	}
	seedRepo = filepath.Join(work, "seed")
	git := fixturegit.Isolated(t, work).With("GIT_ALLOW_PROTOCOL=file")
	git.Run(work, fixturegit.InitWorkTree(seedRepo, "main")...)
	if err := os.WriteFile(filepath.Join(seedRepo, "README"), []byte("Delivery rank fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git.Run(seedRepo, "git", "add", "README")
	tree := git.Run(seedRepo, "git", "write-tree")
	seedSHA = git.Run(seedRepo, "git", "commit-tree", tree, "-m", "Seed delivery rank fixture")
	git.Run(seedRepo, "git", "update-ref", "refs/heads/main", seedSHA)
	return standin, seedRepo, seedSHA
}

// rankDaemonBuild is an archived `legion` a step starts in place of the branch's daemon
// (startLegion): the executable, the plugin contract its archive declares
// (scripts/daemon-contract.sh), the OMP stand-in its panes run and the fixture seed its
// repository fetches.
type rankDaemonBuild struct {
	legion, contract, standin, seedRepo, seedSHA string
}

func rankSuppliedDaemon(t *testing.T, root, dir, work string) rankDaemonBuild {
	t.Helper()
	contract, err := os.ReadFile(filepath.Join(dir, "contract"))
	if err != nil {
		t.Fatal(err)
	}
	standin, repo, sha := rankStandinAndSeed(t, root, work)
	return rankDaemonBuild{
		legion: filepath.Join(dir, "legion"), contract: strings.TrimSpace(string(contract)),
		standin: standin, seedRepo: repo, seedSHA: sha,
	}
}

func (p *deliveryRankProof) oldBoard() *rankBoardRig {
	return p.withBoard(startScratchDispatchOn(p.t, scratchDispatchOptions{
		root: p.baseRoot, binary: p.baseDispatch, natsURL: p.broker, log: p.dispatchLog,
	}))
}

// startBase runs the archived pre-reader executable (buildBase) with the same daemon database the
// new build can open after it stops.
func (p *deliveryRankProof) startBase(r *rankProject) func() {
	return p.startLegion(r, p.base)
}

// startLegion runs the archived executable of build for r's project, with r's daemon database
// and configuration. An isolated tmux server runs the repository's OMP stand-in, not a model.
func (p *deliveryRankProof) startLegion(r *rankProject, build rankDaemonBuild) func() {
	t := p.t
	archivedDatabase(r)
	home := shortTempDir(t)
	wrapper, standinLog := standinOMP(t, home, build.contract, build.standin)

	// Each archived daemon gets its own bare repository, fetched from its build's fixture seed.
	gitRoot := filepath.Join(home, "git")
	local := filepath.Join(gitRoot, "acme", "widgets")
	if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil {
		t.Fatal(err)
	}
	git := fixturegit.Isolated(t, home).With("GIT_ALLOW_PROTOCOL=file")
	git.Run(home, fixturegit.InitBare(local, "main")...)
	git.Run(local, "git", "fetch", "--depth=1", build.seedRepo, "refs/heads/main:refs/heads/main")
	proxy, ca := loopbackGitHub(t, gitRoot, build.seedSHA, nil)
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
	// The archived build says how its daemon presents itself to Dispatch (archivedRefusesTheSharedBearer).
	broker := ""
	if archivedRefusesTheSharedBearer(t, build.legion) {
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
	tmuxLinkDir, tmuxPath := hosttool.LinkDir(t, "tmux")
	env := archivedDaemonEnv(home, r.cfg.StateDir, tmuxLinkDir, build.legion, wrapper, proxy, ca)
	if broker != "" {
		env = sharedScratchBroker().withDaemonIdentity(env)
	}
	p.note("archived legion %s: dispatch_token_broker %t", build.legion, broker != "")
	cmd := exec.Command(build.legion, "start", "--config", cfg)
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
			stopLegion(t, cmd, exited)
			cleanup := exec.Command(tmuxPath, "-L", "legion-"+strings.ToLower(r.cfg.Project), "kill-server")
			cleanup.Env = env
			_ = cleanup.Run()
		})
	}
	t.Cleanup(stop)
	if !testwait.Holds(35*time.Second, 50*time.Millisecond, func() bool {
		select {
		case <-exited:
			t.Fatalf("archived daemon %s exited: %v\n%s", build.legion, exit, logs.String())
		default:
		}
		resp, err := pollClient.Get(base + "/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}) {
		t.Fatalf("archived daemon %s did not serve /healthz:\n%s", build.legion, logs.String())
	}
	r.d = &daemon{t: t, cfg: r.cfg, base: base, client: &http.Client{Timeout: 10 * time.Second}}
	p.note("archived %s start serves %s at %s on its own database", build.legion, r.cfg.Project, base)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("archived daemon %s log:\n%s", build.legion, logs.String())
			if out, err := os.ReadFile(standinLog); err == nil {
				t.Logf("archived daemon %s OMP stand-in stderr:\n%s", build.legion, out)
			}
		}
	})
	return stop
}

// archivedDatabase moves r's daemon onto an empty database of its own, once, before an archived
// release's daemon first opens it, so that release migrates it to its own schema, as a daemon of
// that release does. A clone of the branch's template holds the branch's later migrations, which
// the archived statements need not read: every daemon of one database moves to a release together
// (docs/rollbacks/20261207052831_step_runs.md), and 20261207052831_step_runs drops
// plan_tasks.part_of, which the reader release's state read selects. The branch's daemon that
// replaces the archived one on that database migrates it forward, as a deployment's roll does.
func archivedDatabase(r *rankProject) {
	if r.ownMigrations {
		return
	}
	r.pool.Close()
	r.useDatabase(testdb.Database(r.t, "legion_rank_archived"))
	r.ownMigrations = true
}

// archivedDaemonEnv is the environment an archived `legion` runs in under home: the configured
// state's launcher directory first on PATH, then tmuxLinkDir (hosttool.LinkDir), the binary's
// directory and the existing tool path, the OMP stand-in's wrapper, the held listen socket as fd 3,
// a tmux server of home's own, every HTTPS request through the loopback GitHub's CONNECT proxy, and
// the proxy's certificate authority trusted.
func archivedDaemonEnv(home, stateDir, tmuxLinkDir, legion, wrapper, proxy, ca string) []string {
	path := strings.Join([]string{workerbin.LauncherDir(stateDir), tmuxLinkDir, filepath.Dir(legion), os.Getenv("PATH")}, string(os.PathListSeparator))
	return append(fixtureenv.Isolated(home), "PATH="+path, "LEGION_GH_PATH="+os.Getenv("LEGION_GH_PATH"), "LEGION_OMP_PATH="+wrapper,
		"LEGION_LISTEN_FD=3", "TMUX_TMPDIR="+home, "TMUX=", "OMP_PROFILE=", "PI_PROFILE=",
		"HTTPS_PROXY="+proxy, "HTTP_PROXY="+proxy, "ALL_PROXY=", "https_proxy="+proxy, "http_proxy=", "all_proxy=", "NO_PROXY=127.0.0.0/8,localhost,::1", "no_proxy=",
		"SSL_CERT_FILE="+ca, "GIT_SSL_CAINFO="+ca)
}

// sharedBearerSetting is the opening of the boot's refusal of a daemon on the shared
// dispatch_token_file bearer (sharedBearerRefusal): the words a build carrying that refusal holds.
var sharedBearerSetting, _, _ = strings.Cut(sharedBearerRefusal, ":")

// archivedRefusesTheSharedBearer reports whether the archived legion at path carries the boot's
// refusal of a daemon on the shared bearer. Such a build boots only on dispatch_token_broker, and a
// build from before it may not take the broker under tmux at all, so each arm of a comparison
// configures its daemon as its own build boots.
func archivedRefusesTheSharedBearer(t *testing.T, path string) bool {
	t.Helper()
	binary, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the archived legion %s: %v", path, err)
	}
	return bytes.Contains(binary, []byte(sharedBearerSetting))
}

// stopLegion ends a started `legion` with SIGTERM, as a deployment's restart does, kills it after
// 25 s, and returns once it has exited (exited closes when its Wait returns), failing t where it
// has not by the end of testwait.Receive's span after the kill.
func stopLegion(t *testing.T, cmd *exec.Cmd, exited <-chan struct{}) {
	t.Helper()
	_ = cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-exited:
	case <-time.After(25 * time.Second):
		_ = cmd.Process.Kill()
		testwait.Receive(t, "the legion to exit after its kill", exited)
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
	a := p.board().project("A", 1)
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

func (p *deliveryRankProof) cliRank(r *rankProject) json.RawMessage {
	out := rankRun(p.t, p.root, p.stateCommand(p.legion, r, "--json")...)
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
