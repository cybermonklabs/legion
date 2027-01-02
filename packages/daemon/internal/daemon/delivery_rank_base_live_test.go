//go:build e2e

package daemon

import (
	"bytes"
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
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/envoy/testgo"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sync/errgroup"
)

const rankFixtureSpan = testwait.Span(30 * time.Minute)

func rankRun(t *testing.T, dir string, argv ...string) string {
	t.Helper()
	return rankRunWithin(t, nil, dir, argv)
}

func rankRunLong(t *testing.T, dir string, argv ...string) string {
	t.Helper()
	return rankRunWithin(t, []testwait.Span{rankFixtureSpan}, dir, argv)
}

func rankRunWithin(t *testing.T, spans []testwait.Span, dir string, argv []string) string {
	t.Helper()
	out, err := rankRunIn(testwait.Context(t, spans...), dir, argv)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func rankRunIn(ctx context.Context, dir string, argv []string) (string, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.WaitDelay = time.Second
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s: %v\n%s", strings.Join(argv, " "), err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func rankGo(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	if err := rankGoIn(testwait.Context(t, rankFixtureSpan), dir, env, args...); err != nil {
		t.Fatal(err)
	}
}

func rankGoIn(ctx context.Context, dir string, env []string, args ...string) error {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.WaitDelay = time.Second
	cmd.Dir = dir
	if len(env) != 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	_, err := testgo.Output(cmd)
	return err
}

func rankWriteFile(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

const rankMain = "refs/remotes/origin/main"

func (p *deliveryRankProof) mergeBase() string {
	t := p.t
	t.Helper()
	shallow := rankRun(t, p.root, "git", "rev-parse", "--is-shallow-repository") == "true"
	if shallow || exec.Command("git", "-C", p.root, "show-ref", "--verify", "--quiet", rankMain).Run() != nil {
		fetch := []string{"env", "GIT_ALLOW_PROTOCOL=https:file", "git", "fetch", "--quiet", "--no-tags", "--filter=blob:none"}
		if shallow {
			fetch = append(fetch, "--unshallow", "origin", rankRun(t, p.root, "git", "rev-parse", "HEAD"))
		} else {
			fetch = append(fetch, "origin")
		}
		rankRunLong(t, p.root, append(fetch, "refs/heads/main:"+rankMain)...)
	}
	return rankRun(t, p.root, "git", "merge-base", "HEAD", rankMain)
}

func (p *deliveryRankProof) resolveBase(rev string) string {
	t := p.t
	if rev == "" {
		rev = p.mergeBase()
		const reader = "packages/envoy/internal/dispatch/deliveryrank"
		if exec.Command("git", "-C", p.root, "cat-file", "-e", rev+":"+reader).Run() == nil {
			history := rankRun(t, p.root, "git", "rev-list", "--first-parent", "--reverse", rankMain, "--", reader)
			added, _, _ := strings.Cut(history, "\n")
			if added == "" {
				t.Fatal("main has no first-parent history for the delivery rank reader")
			}
			rev = added + "^1"
		}
	}
	return rankRun(t, p.root, "git", "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
}

func (p *deliveryRankProof) buildBase() {
	t := p.t
	asked := time.Now()
	a := p.archives.await(t, p.resolveBase(os.Getenv("DELIVERY_RANK_BASE_COMMIT")))
	p.base.legion, p.base.contract = a.legion, a.contract
	p.base.standin, p.base.seedRepo, p.base.seedSHA = rankStandinAndSeed(t, p.root, t.TempDir())
	p.note("archived %s: its legion built in %s, ready %s after this step asked", a.commit,
		a.took.Round(time.Millisecond), time.Since(asked).Round(time.Millisecond))
}

func rankStandinAndSeed(t *testing.T, root, work string) (standin, seedRepo, seedSHA string) {
	t.Helper()
	standin = filepath.Join(work, "omp-standin")
	rankGo(t, filepath.Join(root, "packages/daemon"), nil, "build", "-o", standin, "./internal/runtime/tmux/testdata/omp-standin.go")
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

type rankDaemonBuild struct {
	legion, contract, standin, seedRepo, seedSHA string
}

type rankArchives struct {
	ctx       context.Context
	root, dir string
	mu        sync.Mutex
	builds    map[string]*rankArchive
}

type rankArchive struct {
	commit                 string
	done                   chan struct{}
	err                    error
	took                   time.Duration
	root, legion, contract string
}

func newRankArchives(t *testing.T, root string) *rankArchives {
	s := &rankArchives{root: root, dir: t.TempDir(), builds: map[string]*rankArchive{}}
	t.Cleanup(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, a := range s.builds {
			<-a.done
		}
	})
	s.ctx = testwait.Context(t, rankFixtureSpan)
	return s
}

func (s *rankArchives) start(commit string) *rankArchive {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.builds[commit]; a != nil {
		return a
	}
	work := filepath.Join(s.dir, commit)
	a := &rankArchive{commit: commit, done: make(chan struct{}), root: filepath.Join(work, "base"),
		legion: filepath.Join(work, "legion")}
	s.builds[commit] = a
	go func() {
		defer close(a.done)
		started := time.Now()
		a.err = s.build(a)
		a.took = time.Since(started)
	}()
	return a
}

func (s *rankArchives) await(t *testing.T, commit string) *rankArchive {
	t.Helper()
	a := s.start(commit)
	<-a.done
	if a.err != nil {
		t.Fatalf("archived %s: %v", commit, a.err)
	}
	return a
}

func (s *rankArchives) build(a *rankArchive) error {
	if err := os.MkdirAll(a.root, 0o700); err != nil {
		return err
	}
	if _, err := rankRunIn(s.ctx, s.root, []string{"env", "GIT_ALLOW_PROTOCOL=https:file", "bash", "-o", "pipefail", "-c",
		`git archive "$1" | tar -xf - -C "$2"`, "archive", a.commit, a.root}); err != nil {
		return err
	}
	var g errgroup.Group
	g.Go(func() error {
		return rankGoIn(s.ctx, filepath.Join(a.root, "packages/daemon"), nil, "build", "-trimpath", "-o", a.legion, "./cmd/legion")
	})
	if _, err := os.Stat(filepath.Join(a.root, "packages/daemon/cmd/legiond")); err == nil {
		g.Go(func() error {
			return rankGoIn(s.ctx, filepath.Join(a.root, "packages/daemon"), nil, "build", "-trimpath", "-o", filepath.Join(filepath.Dir(a.legion), "legiond"), "./cmd/legiond")
		})
	}
	g.Go(func() (err error) {
		a.contract, err = rankRunIn(s.ctx, a.root, []string{"bash", "scripts/daemon-contract.sh"})
		return err
	})
	return g.Wait()
}

func (p *deliveryRankProof) startBase(r *rankProject) func() {
	return p.startLegion(r, p.base)
}

func (p *deliveryRankProof) startLegion(r *rankProject, build rankDaemonBuild) func() {
	t := p.t
	archivedDatabase(r)
	tmuxServer := "legion-" + strings.ToLower(r.cfg.Project)
	home := testtmp.Dir(t, filepath.Join("tmux-"+strconv.Itoa(os.Getuid()), tmuxServer))
	wrapper, standinLog := standinOMP(t, home, build.contract, build.standin)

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
			cleanup := exec.Command(tmuxPath, "-L", tmuxServer, "kill-server")
			cleanup.Env = env
			_ = cleanup.Run()
			r.archived = false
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
	r.archived = true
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

func archivedDatabase(r *rankProject) {
	if r.ownMigrations {
		return
	}
	r.pool.Close()
	r.useDatabase(testdb.Database(r.t, "legion_rank_archived"))
	r.ownMigrations = true
}

func archivedDaemonEnv(home, stateDir, tmuxLinkDir, legion, wrapper, proxy, ca string) []string {
	path := strings.Join([]string{workerbin.LauncherDir(stateDir), tmuxLinkDir, filepath.Dir(legion), os.Getenv("PATH")}, string(os.PathListSeparator))
	return append(fixtureenv.Isolated(home), "PATH="+path, "LEGION_GH_PATH="+os.Getenv("LEGION_GH_PATH"), "LEGION_OMP_PATH="+wrapper,
		"LEGION_LISTEN_FD=3", "TMUX_TMPDIR="+home, "TMUX=", "OMP_PROFILE=", "PI_PROFILE=",
		"HTTPS_PROXY="+proxy, "HTTP_PROXY="+proxy, "ALL_PROXY=", "https_proxy="+proxy, "http_proxy=", "all_proxy=", "NO_PROXY=127.0.0.0/8,localhost,::1", "no_proxy=",
		"SSL_CERT_FILE="+ca, "GIT_SSL_CAINFO="+ca)
}

var sharedBearerSetting, _, _ = strings.Cut(sharedBearerRefusal, ":")

func archivedRefusesTheSharedBearer(t *testing.T, path string) bool {
	t.Helper()
	binary, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the archived legion %s: %v", path, err)
	}
	return bytes.Contains(binary, []byte(sharedBearerSetting))
}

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

func standinOMP(t *testing.T, home, contract, standin string) (string, string) {
	t.Helper()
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

func (p *deliveryRankProof) rollback() {
	before := p.archivedBuild("before", "the commit of main that this checkout starts from", p.mergeBase())
	unread := record.RankUnread{Reason: "Dispatch did not answer.", Since: time.Now().UTC()}
	for _, stored := range []struct {
		name   string
		change func(*record.RankDecision)
	}{
		{"the order that Dispatch committed", func(*record.RankDecision) {}},
		{"that order after a read that failed", func(d *record.RankDecision) { d.NoNewer = &unread }},
		{"the order of the ranks", func(d *record.RankDecision) {
			d.Ranks, d.Committed, d.NoOrder = d.Committed, nil, "RANK_BOUND: a cycle of links"
		}},
	} {
		a := p.board().project("A", 1)
		archivedDatabase(a)
		a.boot()
		roots := a.newRoots()
		p.stillHeld(a.line(roots.n2, roots.n1), roots.holder)
		a.d.stop()
		p.changeStoredOrder(a, stored.change)
		stop := p.startLegion(a, *before)
		waits := issueKeys([]scratchIssue{roots.n2, roots.n1})
		p.stillHeld(a.wait("the daemon of before to order the line from "+stored.name, func(s api.State) bool {
			return s.Admission.Rank != nil && s.Admission.Rank.Unread == nil && slices.Equal(s.Admission.Waiting, waits)
		}), roots.holder)
		a.free(roots.holder, "backlog")
		a.takesSlot(roots.n2, []scratchIssue{roots.n1})
		stop()
		a.boot()
		a.free(roots.n2, "backlog")
		a.takesSlot(roots.n1, nil)
		p.note("this checkout's daemon goes on with what the daemon of before stored")
		a.d.stop()
	}
}

func (p *deliveryRankProof) changeStoredOrder(a *rankProject, change func(*record.RankDecision)) {
	p.t.Helper()
	records := record.NewStore()
	if err := store.Transact(p.t.Context(), a.pool, func(ctx context.Context, tx pgx.Tx) error {
		state, err := records.RankState(ctx, tx, a.cfg.Project)
		if err != nil {
			return err
		}
		if state.Decision == nil || state.Decision.Committed == nil {
			return fmt.Errorf("the daemon stored %+v, want a committed order", state)
		}
		change(state.Decision)
		stored, err := json.Marshal(state.Decision)
		if err != nil {
			return err
		}
		p.note("the daemon of before gets the stored order %s", stored)
		return records.PutRankState(ctx, tx, a.cfg.Project, state)
	}); err != nil {
		p.t.Fatal(err)
	}
}
