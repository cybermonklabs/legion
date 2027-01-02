//go:build e2e

package daemon

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const twoReleasesStandinEnv = "LEGION_E2E_TWO_RELEASES_STANDIN"

const twoReleasesDaemonAContract = 490

const (
	twoReleasesABoot        = 20 * time.Second
	twoReleasesAFirstLaunch = 25 * time.Second
	twoReleasesAWait        = 15 * time.Second
)

var twoReleasesVersionLine = regexp.MustCompile(`^legiond (v\S+) commit ([0-9a-f]{40})$`)

type twoReleasesDaemonA struct {
	r          *twoReleasesRun
	t          *testing.T
	proof      liveProof
	dir        string
	release    string
	revision   string
	cfg        config.Config
	board      *scratchDispatch
	reads      *dispatch.HTTPClient
	db         *pgxpool.Pool
	home       string
	boots      string
	standinLog string
	logs       *syncBuffer
	cmd        *exec.Cmd
	env        []string
	tmux       string
	exited     chan struct{}
	exit       error
	base       string
	key        string
	spec       string
	head       string
	fixture    fixturegit.Runner
}

type twoReleasesPane struct {
	dir         string
	pid         int
	session     string
	sessionFile string
	token       claim.Token
	secret      string
	bootToken   string
}

func newTwoReleasesDaemonA(r *twoReleasesRun) *twoReleasesDaemonA {
	t := r.t
	t.Helper()
	fixtureenv.Live(t)
	dir := os.Getenv(twoReleasesDaemonAEnv)
	if !filepath.IsAbs(dir) {
		t.Fatalf("%s must name the directory of daemon A's released legion and legiond (legion-v59.1.3, commit %s)", twoReleasesDaemonAEnv, twoReleasesDaemonACommit)
	}
	for _, name := range []string{"legion", "legiond"} {
		if info, err := os.Stat(filepath.Join(dir, name)); err != nil || info.Mode()&0o111 == 0 {
			t.Fatalf("daemon A's directory %s holds no executable %s: %v", dir, name, err)
		}
	}
	natsURL := os.Getenv(liveNATSURLEnv)
	if natsURL == "" {
		t.Fatalf("%s is unset: scripts/e2e/two-releases.sh starts the nats-server daemon A and Dispatch share", liveNATSURLEnv)
	}
	a := &twoReleasesDaemonA{r: r, t: t, dir: dir, home: testtmp.Dir(t, "two-releases-a"), logs: &syncBuffer{}}
	a.readRevision()
	proof := newLiveProofWith(t, natsURL, true, false)
	a.proof, a.cfg = proof, proof.cfg
	a.cfg.Project = "TR" + randomSuffix(t)[:6]
	a.cfg.Projects = map[string]config.Project{a.cfg.Project: {}}
	a.cfg.AdmissionCap = 2
	var err error
	if a.proof.project, err = claim.ProjectToken(a.cfg.Project); err != nil {
		t.Fatal(err)
	}
	options := scratchDispatchOptions{root: liveCLICheckout(t), natsURL: natsURL, env: createsStaged}
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		options.log = evidenceFile(t, filepath.Join(filepath.Dir(daemonLog), "dispatch.log"))
	}
	a.board = startScratchDispatchOn(t, options)
	a.cfg.DispatchURL, a.cfg.DispatchTokenBroker = a.board.base, true
	if err := os.WriteFile(a.cfg.DispatchTokenFile, []byte(a.board.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	a.fixture = fixturegit.Isolated(t, a.home)
	pool, err := pgxpool.New(t.Context(), a.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open daemon A's database: %v", err)
	}
	t.Cleanup(pool.Close)
	a.db = pool
	return a
}

func (a *twoReleasesDaemonA) readRevision() {
	t := a.t
	t.Helper()
	out, err := exec.CommandContext(testwait.Context(t), filepath.Join(a.dir, "legiond"), "version").Output()
	if err != nil {
		t.Fatalf("daemon A's legiond version: %v", err)
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	named := twoReleasesVersionLine.FindStringSubmatch(first)
	if named == nil || named[2] != twoReleasesDaemonACommit {
		t.Fatalf("daemon A's legiond reports %q, want legion-v59.1.3 at commit %s", first, twoReleasesDaemonACommit)
	}
	a.release, a.revision = named[1], named[2]
}

func (a *twoReleasesDaemonA) note(format string, args ...any) {
	fmt.Printf("   "+format+"\n", args...)
}

func (a *twoReleasesDaemonA) file(title string) {
	t := a.t
	t.Helper()
	dispatchCallAs(t, a.board.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": a.cfg.Project, "name": "Two releases A"}, nil, asPerson)
	dispatchCallAs(t, a.board.base, http.MethodPatch, "/api/v2/projects/"+a.cfg.Project, map[string]any{"default_repository": liveRepo}, nil, asPerson)
	var created scratchIssue
	dispatchCallAs(t, a.board.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": a.cfg.Project, "title": title,
		"spec": "The issue's change, as its owner states it.\n", "labels": []string{"legion"}, "force": true}, &created, asSession)
	if created.Key == "" || created.PrimaryArtifactID == "" {
		t.Fatalf("Dispatch created %+v with no key or primary document", created)
	}
	a.key, a.spec = created.Key, created.PrimaryArtifactID
	movedByPerson(t, a.board.base, a.key, "todo")
}

func (a *twoReleasesDaemonA) repository() (proxy, ca string) {
	t := a.t
	t.Helper()
	work := t.TempDir()
	seedRepo := filepath.Join(work, "seed")
	git := fixturegit.Isolated(t, work).With("GIT_ALLOW_PROTOCOL=file")
	git.Run(work, fixturegit.InitWorkTree(seedRepo, "main")...)
	if err := os.WriteFile(filepath.Join(seedRepo, "README"), []byte("Two releases fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(seedRepo, "git", "add", "README")
	tree := git.Run(seedRepo, "git", "write-tree")
	a.head = git.Run(seedRepo, "git", "commit-tree", tree, "-m", "Seed the two releases fixture")
	git.Run(seedRepo, "git", "update-ref", "refs/heads/main", a.head)
	gitRoot := filepath.Join(a.home, "git")
	local := filepath.Join(gitRoot, "acme", "widgets")
	if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil {
		t.Fatal(err)
	}
	git.Run(a.home, fixturegit.InitBare(local, "main")...)
	git.Run(local, "git", "fetch", seedRepo, "refs/heads/main:refs/heads/main")
	return loopbackGitHub(t, gitRoot, a.head, nil)
}

func (a *twoReleasesDaemonA) standin() string {
	t := a.t
	t.Helper()
	if path := os.Getenv(twoReleasesStandinEnv); path != "" {
		if !filepath.IsAbs(path) {
			path = filepath.Join(os.Getenv("TEST_SRCDIR"), path)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s names %s: %v", twoReleasesStandinEnv, path, err)
		}
		return path
	}
	built := filepath.Join(t.TempDir(), "omp-standin")
	rankGo(t, filepath.Join(liveCheckout(t), "packages/daemon"), nil, "build", "-o", built, "./internal/runtime/tmux/testdata/omp-standin.go")
	return built
}

func (a *twoReleasesDaemonA) wrapper(standin string) string {
	t := a.t
	t.Helper()
	plugins := filepath.Join(a.home, ".omp/plugins/node_modules/@sjawhar")
	for _, pkg := range []string{"pi-legion", "pi-envoy"} {
		dir := filepath.Join(plugins, pkg)
		if err := os.MkdirAll(filepath.Join(dir, "dist"), 0o700); err != nil {
			t.Fatal(err)
		}
		manifest := fmt.Sprintf(`{"name":%q,"version":"1.0.0","legion":{"daemonApiVersion":%d}}`, "@sjawhar/"+pkg, twoReleasesDaemonAContract)
		if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(manifest), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	a.boots = filepath.Join(a.home, "boots")
	if err := os.MkdirAll(a.boots, 0o700); err != nil {
		t.Fatal(err)
	}
	a.standinLog = filepath.Join(a.home, "omp-standin.log")
	wrapper := filepath.Join(t.TempDir(), "omp")
	boots := shellQuote(a.boots)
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
[ -n "${LEGION_BOOT_TOKEN_FILE:-}" ] || exit 1
env >`+boots+`/$$.env.next && mv `+boots+`/$$.env.next `+boots+`/$$.env
cp "$LEGION_BOOT_TOKEN_FILE" `+boots+`/$$.boot.next && mv `+boots+`/$$.boot.next `+boots+`/$$.boot
printf '%s\n' "$PWD" >`+boots+`/$$.cwd.next && mv `+boots+`/$$.cwd.next `+boots+`/$$.cwd
export LEGION_STANDIN_PLUGIN_CONTRACT=`+strconv.Itoa(twoReleasesDaemonAContract)+`
exec `+shellQuote(standin)+` "$@" 2>>`+shellQuote(a.standinLog)+`
`), 0o700); err != nil {
		t.Fatal(err)
	}
	return wrapper
}

func (a *twoReleasesDaemonA) start() {
	t := a.t
	t.Helper()
	proxy, ca := a.repository()
	wrapper := a.wrapper(a.standin())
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
	a.base = "http://" + listener.Addr().String()
	app := func(role string) string {
		token := fmt.Sprintf(`{"installations":{"acme":{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`, role, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		return `printf '%s\n' ` + shellQuote(token)
	}
	cfg := filepath.Join(t.TempDir(), "legion.yaml")
	body := fmt.Sprintf(`project: %s
bind: %s
port: %s
daemon_url: %q
postgres_dsn: %q
state_dir: %q
operator_token_file: %q
dispatch_url: %q
dispatch_token_file: %q
dispatch_token_broker: true
envoy_url: %q
nats_urls: [%q]
admission_cap: %d
worker_wakes_per_minute: 0
projects: {%s: {}}
omp_invocation: %q
github_apps:
  implement: {app_id: "1", token_command: %q}
  review: {app_id: "2", token_command: %q}
`, a.cfg.Project, host, port, a.base, a.cfg.PostgresDSN, a.cfg.StateDir, a.cfg.OperatorTokenFile, a.cfg.DispatchURL, a.cfg.DispatchTokenFile,
		a.cfg.EnvoyURL, a.cfg.NatsURLs[0], a.cfg.AdmissionCap, a.cfg.Project, wrapper, app("implement"), app("review"))
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	tmuxLinkDir, tmuxPath := hosttool.LinkDir(t, "tmux")
	legion := filepath.Join(a.dir, "legion")
	env := sharedScratchBroker().withDaemonIdentity(archivedDaemonEnv(a.home, a.cfg.StateDir, tmuxLinkDir, legion, wrapper, proxy, ca))
	cmd := exec.Command(filepath.Join(a.dir, "legiond"), "start", "--config", cfg)
	cmd.Dir, cmd.Env = a.home, env
	cmd.ExtraFiles = []*os.File{fd}
	cmd.Stdout = a.logs
	if log := os.Getenv(liveDaemonLogEnv); log != "" {
		cmd.Stdout = io.MultiWriter(a.logs, evidenceFile(t, log))
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	a.cmd, a.exited, a.env, a.tmux = cmd, make(chan struct{}), env, tmuxPath
	exited := a.exited
	go func() { a.exit = cmd.Wait(); close(exited) }()
	t.Cleanup(a.stop)
	var contract string
	a.awaitWithin(twoReleasesABoot, "daemon A to serve /healthz", nil, func() bool {
		resp, err := pollClient.Get(a.base + "/healthz")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		contract = resp.Header.Get("Legion-Daemon-Contract")
		return resp.StatusCode == http.StatusOK
	})
	if got, err := strconv.Atoi(contract); err != nil || got != twoReleasesDaemonAContract {
		t.Fatalf("daemon A serves contract %q, want %d, the contract of legion-v59.1.3", contract, twoReleasesDaemonAContract)
	}
	if twoReleasesContract < 407 || twoReleasesContract >= twoReleasesDaemonAContract {
		t.Fatalf("the earlier plugin's contract %d is outside daemon A's task window [407, %d)", twoReleasesContract, twoReleasesDaemonAContract)
	}
	a.reads = typedPlanDispatchClient(t, a.cfg)
	a.note("daemon A: %s (legiond %s, commit %s, contract %s) pid %d serves %s at %s on its own database, Dispatch %s",
		a.dir, a.release, a.revision, contract, a.cmd.Process.Pid, a.cfg.Project, a.base, a.board.base)
}

func (a *twoReleasesDaemonA) stop() {
	t := a.t
	stopLegion(t, a.cmd, a.exited)
	kill := exec.Command(a.tmux, "-L", "legion-"+strings.ToLower(a.cfg.Project), "kill-server")
	kill.Env = a.env
	_ = kill.Run()
	if t.Failed() {
		t.Logf("daemon A log:\n%s", a.logs.String())
		if out, err := os.ReadFile(a.standinLog); err == nil {
			t.Logf("daemon A's Oh My Pi stand-in stderr:\n%s", out)
		}
	}
}

func (a *twoReleasesDaemonA) await(what string, last *string, ready func() bool) {
	a.t.Helper()
	a.awaitWithin(twoReleasesAWait, what, last, ready)
}

func (a *twoReleasesDaemonA) awaitWithin(bound time.Duration, what string, last *string, ready func() bool) {
	t := a.t
	t.Helper()
	if !testwait.Holds(bound, 50*time.Millisecond, func() bool {
		select {
		case <-a.exited:
			t.Fatalf("waiting for %s: daemon A exited: %v", what, a.exit)
		default:
		}
		return ready()
	}) {
		if last != nil && *last != "" {
			t.Fatalf("waited %s for %s; last read: %s", bound, what, *last)
		}
		t.Fatalf("waited %s for %s", bound, what)
	}
}

func (a *twoReleasesDaemonA) panes() []twoReleasesPane {
	t := a.t
	t.Helper()
	entries, err := os.ReadDir(a.boots)
	if err != nil {
		t.Fatalf("read the stand-in's boots: %v", err)
	}
	var panes []twoReleasesPane
	for _, entry := range entries {
		name, isDir := strings.CutSuffix(entry.Name(), ".cwd")
		if !isDir {
			continue
		}
		pid, err := strconv.Atoi(name)
		if err != nil {
			continue
		}
		cwd, err := os.ReadFile(filepath.Join(a.boots, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		pane := twoReleasesPane{dir: strings.TrimSpace(string(cwd)), pid: pid}
		body, err := os.ReadFile(filepath.Join(pane.dir, fmt.Sprintf("standin-%d.json", pid)))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var registered struct {
			SessionID   string `json:"sessionId"`
			SessionFile string `json:"sessionFile"`
			ClaimToken  string `json:"claimToken"`
			Secret      string `json:"secret"`
		}
		if err := json.Unmarshal(body, &registered); err != nil {
			t.Fatalf("decode the stand-in's registration %s: %v", body, err)
		}
		boot, err := os.ReadFile(filepath.Join(a.boots, name+".boot"))
		if err != nil {
			t.Fatal(err)
		}
		pane.session, pane.sessionFile, pane.token, pane.secret = registered.SessionID, registered.SessionFile, claim.Token(registered.ClaimToken), registered.Secret
		pane.bootToken = strings.TrimSpace(string(boot))
		panes = append(panes, pane)
	}
	return panes
}

func (a *twoReleasesDaemonA) pane(what string, match func(twoReleasesPane) bool) twoReleasesPane {
	a.t.Helper()
	var found twoReleasesPane
	a.awaitWithin(twoReleasesAFirstLaunch, what, nil, func() bool {
		for _, pane := range a.panes() {
			if match(pane) {
				found = pane
				return true
			}
		}
		return false
	})
	return found
}

func (a *twoReleasesDaemonA) generation(token claim.Token) int64 {
	t := a.t
	t.Helper()
	var generation int64
	if err := a.db.QueryRow(t.Context(), `select generation from claims where token = $1`, string(token)).Scan(&generation); err != nil {
		t.Fatalf("read daemon A's generation of %s: %v", token, err)
	}
	return generation
}

func (a *twoReleasesDaemonA) earlier(pane twoReleasesPane, role claim.Role, call string, args map[string]any) clientOutcome {
	t := a.t
	t.Helper()
	request := map[string]any{
		"daemon": a.base,
		"claim": map[string]any{"sessionID": pane.session, "tree": a.key, "issue": a.key, "role": string(role),
			"secret": pane.secret, "claimToken": string(pane.token), "generation": a.generation(pane.token)},
		"call":  call,
		"args":  args,
		"state": filepath.Join(a.home, "hosts", pane.session),
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(a.r.client(), "scripts/e2e/owner-steps-client.ts")
	cmd := exec.CommandContext(testwait.Context(t), a.r.bun, driver)
	cmd.WaitDelay = time.Second
	cmd.Dir = pane.dir
	cmd.Env = append(slices.Clone(a.fixture.Env),
		"ENVOY_CONFIG_FILE="+filepath.Join(a.home, "envoy.json"),
		"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID="+pane.session, "DISPATCH_URL="+a.board.base,
		"LEGION_ISSUE="+a.key, "LEGION_WORKSPACE="+pane.dir, "LEGION_PROJECT="+a.cfg.Project,
		"OWNER_STEPS_CLIENT_REQUEST="+string(encoded), "OWNER_STEPS_CLIENT_ROOT="+a.r.client(),
		"DISPATCH_STATE_DIR="+filepath.Join(a.home, "earlier-dispatch-state"), "DISPATCH_TOKEN="+a.board.token)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("bun %s %s (client of %s): %v; stdout %q; stderr %q", driver, call, a.r.client(), err, out, stderr.String())
	}
	var last string
	for scanner := bufio.NewScanner(strings.NewReader(string(out))); scanner.Scan(); {
		if line := strings.TrimSpace(scanner.Text()); strings.HasPrefix(line, "{") {
			last = line
		}
	}
	var outcome clientOutcome
	if err := json.Unmarshal([]byte(last), &outcome); err != nil {
		t.Fatalf("decode what %s %s printed, %q: %v (stderr %q)", driver, call, out, err, stderr.String())
	}
	return outcome
}

func (a *twoReleasesDaemonA) earlierCLI(pane twoReleasesPane, args ...string) (string, error) {
	t := a.t
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), a.r.bun, filepath.Join(a.r.client(), "packages/envoy-client/bin/dispatch.ts"))
	cmd.Args = append(cmd.Args, args...)
	cmd.WaitDelay = time.Second
	cmd.Dir = pane.dir
	cmd.Env = append(slices.Clone(a.fixture.Env),
		"DISPATCH_URL="+a.board.base, "DISPATCH_TOKEN="+a.board.token, "DISPATCH_HOST=omp",
		"DISPATCH_SESSION_ID="+pane.session, "DISPATCH_STATE_DIR="+filepath.Join(a.home, "earlier-dispatch-state"),
		"ENVOY_CONFIG_FILE="+filepath.Join(a.home, "envoy.json"))
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	out := strings.TrimSpace(stdout.String())
	if err != nil {
		return out, fmt.Errorf("the earlier CLI %s: %v; stderr %q", strings.Join(args, " "), err, stderr.String())
	}
	return out, nil
}
