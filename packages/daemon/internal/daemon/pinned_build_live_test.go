//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	pinnedBuildEnv       = "LEGION_TEST_PINNED_BUILD"
	candidateRevisionEnv = "LEGION_TEST_CANDIDATE_REVISION"
	pinnedBuildRef       = "legion-v61.4.1"
	pinnedBuildCommit    = "8cb167e785c52954d9a8638c13e8686293668d9c"
)

type pinnedBuildIdentity struct {
	Ref     string `json:"ref"`
	Commit  string `json:"commit"`
	Stamp   string `json:"stamp"`
	Patches []struct {
		Name   string `json:"name"`
		Sha256 string `json:"sha256"`
	} `json:"patches"`
}

type pinnedBuild struct {
	*daemon
	identity    pinnedBuildIdentity
	dir         string
	contract    int
	projectFile string
	home        string
	omp         string
	tmuxPath    string
	env         []string
	start       *exec.Cmd
	exited      chan struct{}
	logs        *syncBuffer
	stopped     bool
	secrets     map[claim.Token]string
}

var (
	commitPattern  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	loggedRevision = regexp.MustCompile(`"?revision"?[=:]"?([0-9a-f]{40})`)
)

func pinnedBuildOf(t *testing.T) (string, pinnedBuildIdentity) {
	t.Helper()
	if os.Getenv(pinnedBuildEnv) == "" {
		t.Skip(pinnedBuildEnv + " names no build of " + pinnedBuildRef + "; a part of //packages/daemon/internal/daemon that lists :pinned_release_v61_4_1 supplies one")
	}
	dir := gateRouteRunfile(t, pinnedBuildEnv)
	var identity pinnedBuildIdentity
	if body, err := os.ReadFile(filepath.Join(dir, "build.json")); err != nil || json.Unmarshal(body, &identity) != nil {
		t.Fatalf("read the identity of the pinned build %s: %v", dir, err)
	}
	if identity.Ref != pinnedBuildRef || identity.Commit != pinnedBuildCommit {
		t.Fatalf("the pinned build %s is %s at %s, want %s at %s", dir, identity.Ref, identity.Commit, pinnedBuildRef, pinnedBuildCommit)
	}
	return dir, identity
}

func startPinnedBuild(t *testing.T, cfg config.Config, repository string) *pinnedBuild {
	t.Helper()
	fixtureenv.Live(t)
	dir, identity := pinnedBuildOf(t)
	legion := filepath.Join(dir, "legion")
	version, err := exec.Command(legion, "version").Output()
	if err != nil || !strings.Contains(string(version), "commit "+pinnedBuildCommit) {
		t.Fatalf("%s version says %q, want commit %s: %v", legion, version, pinnedBuildCommit, err)
	}
	entries, err := exec.Command(legion, "version", "--contracts").Output()
	header := strings.Fields(strings.SplitN(string(entries), "\n", 2)[0])
	if err != nil || len(header) != 2 || header[0] != "contract" {
		t.Fatalf("%s version --contracts says %q: %v", legion, entries, err)
	}
	contract, err := strconv.Atoi(header[1])
	if err != nil {
		t.Fatalf("the contract of %s: %v", pinnedBuildRef, err)
	}
	tmuxPath, err := hosttool.Path("tmux")
	if err != nil {
		t.Fatalf("the pinned build runs the tmux runtime: %v", err)
	}
	a := &pinnedBuild{identity: identity, dir: dir, contract: contract, tmuxPath: tmuxPath, logs: &syncBuffer{}, exited: make(chan struct{}), secrets: map[claim.Token]string{}}
	work := t.TempDir()
	a.home = filepath.Join(work, "home")
	head, gitRoot := pinnedBuildRepository(t, work, repository)
	for _, root := range []string{filepath.Join(a.home, ".omp"), filepath.Join(a.home, ".omp", "profiles", "legion")} {
		for _, pkg := range []string{"pi-legion", "pi-envoy"} {
			plugin := filepath.Join(root, "plugins", "node_modules", "@sjawhar", pkg)
			if err := os.MkdirAll(filepath.Join(plugin, "dist"), 0o700); err != nil {
				t.Fatal(err)
			}
			manifest := fmt.Sprintf(`{"name":%q,"version":"1.0.0","legion":{"daemonApiVersion":%d}}`, "@sjawhar/"+pkg, contract)
			if err := os.WriteFile(filepath.Join(plugin, "package.json"), []byte(manifest), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	a.omp = filepath.Join(work, "omp")
	if err := testexec.WriteFile(a.omp, []byte(`#!/bin/sh
root="$HOME/.omp"
[ -n "${OMP_PROFILE:-}" ] && root="$root/profiles/$OMP_PROFILE"
case "$1" in
--version) echo omp/18.18.6; exit 0 ;;
--help) printf '%s\n' '      --resume-in-cwd  Resume in the current working directory'; exit 0 ;;
models) printf '%s\n' LEGION_PLUGIN_LOADED=yes "LEGION_PLUGIN_LOADED_FROM=file://$root/plugins/node_modules/@sjawhar/pi-legion/dist/legion.js" LEGION_PLUGIN_ENVOY_INTERFACE=1 LEGION_ENVOY_INTERFACE=1 "LEGION_ENVOY_LOADED_FROM=file://$root/plugins/node_modules/@sjawhar/pi-envoy/dist/envoy.js" LEGION_PROMPT_AGENTS=resolved LEGION_AGENT_MODELS=resolved LEGION_PROMPT_SKILLS=resolved >&2; exit 0 ;;
esac
if [ "$#" -eq 4 ] && [ "$1" = config ] && [ "$2" = get ] && [ "$3" = retry.modelFallback ] && [ "$4" = --json ]; then
  printf '%s\n' '{"key":"retry.modelFallback","value":false,"type":"boolean"}'
  exit 0
fi
while read -r _; do :; done
`), 0o700); err != nil {
		t.Fatal(err)
	}
	notices := httptest.NewServer(newNoticeListener())
	t.Cleanup(notices.Close)
	app := func(role string) string {
		body := fmt.Sprintf(`{"installations":{%q:{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`,
			strings.Split(repository, "/")[0], role, time.Now().Add(6*time.Hour).UTC().Format(time.RFC3339))
		return "printf '%s\\n' " + shellQuote(body)
	}
	file, err := json.Marshal(map[string]any{
		"project": cfg.Project, "bind": "127.0.0.1", "port": cfg.Port, "daemon_url": cfg.DaemonURL,
		"postgres_dsn": cfg.PostgresDSN, "state_dir": cfg.StateDir, "operator_token_file": cfg.OperatorTokenFile,
		"dispatch_url": cfg.DispatchURL, "dispatch_token_file": cfg.DispatchTokenFile,
		"dispatch_token_broker": true, "envoy_url": notices.URL, "nats_urls": cfg.NatsURLs, "admission_cap": cfg.AdmissionCap,
		"projects": map[string]any{cfg.Project: map[string]any{}}, "runtime": "tmux",
		"github_apps": map[string]any{"implement": map[string]any{"app_id": "1", "token_command": app("implement")},
			"review": map[string]any{"app_id": "2", "token_command": app("review")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	a.projectFile = filepath.Join(work, "legion.yaml")
	if err := os.WriteFile(a.projectFile, file, 0o600); err != nil {
		t.Fatal(err)
	}
	proxy, ca := loopbackGitHub(t, gitRoot, head, nil)
	a.env = append(fixtureenv.Isolated(a.home),
		"PATH="+strings.Join([]string{workerbin.LauncherDir(cfg.StateDir), tmuxOnlyDir(t, tmuxPath), dir, os.Getenv("PATH")}, string(os.PathListSeparator)),
		"HOME="+a.home, "TMUX_TMPDIR="+cfg.StateDir, "TMUX=", "OMP_PROFILE=", "PI_PROFILE=", liveOmpPathEnv+"="+a.omp,
		"HTTPS_PROXY="+proxy, "HTTP_PROXY="+proxy, "ALL_PROXY=", "https_proxy="+proxy, "http_proxy=", "all_proxy=",
		"NO_PROXY=127.0.0.0/8,localhost,::1", "no_proxy=", "SSL_CERT_FILE="+ca, "GIT_SSL_CAINFO="+ca)
	if gh := os.Getenv(toolEnv("gh")); gh != "" {
		a.env = append(a.env, toolEnv("gh")+"="+gh)
	} else if gh, err := exec.LookPath("gh"); err == nil {
		a.env = append(a.env, toolEnv("gh")+"="+gh)
	}
	a.env = sharedScratchBroker().withDaemonIdentity(a.env)
	t.Cleanup(func() {
		kill := exec.Command(tmuxPath, "-L", "legion-"+strings.ToLower(cfg.Project), "kill-server")
		kill.Env = append(fixtureenv.Isolated(a.home), "TMUX_TMPDIR="+cfg.StateDir)
		_ = kill.Run()
	})
	socket := takeHeldSocket(t, "127.0.0.1:"+strconv.Itoa(cfg.Port))
	a.start = exec.Command(legion, "start", "--config", a.projectFile)
	a.start.Dir, a.start.Env, a.start.ExtraFiles = a.home, append(slices.Clone(a.env), "LEGION_LISTEN_FD=3"), []*os.File{socket}
	a.start.Stdout, a.start.Stderr = a.logs, a.logs
	if err := a.start.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = a.start.Wait(); close(a.exited) }()
	t.Cleanup(func() {
		if !a.stopped {
			stopLegion(t, a.start, a.exited)
		}
		if t.Failed() {
			t.Logf("the log of the pinned build %s:\n%s", pinnedBuildRef, a.logs.String())
		}
	})
	a.daemon = &daemon{t: t, cfg: cfg, base: cfg.DaemonURL, client: &http.Client{Timeout: 10 * time.Second}}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	if !testwait.Holds(2*time.Minute, 200*time.Millisecond, func() bool {
		select {
		case <-a.exited:
			return true
		default:
		}
		resp, err := a.client.Get(cfg.DaemonURL + "/healthz")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		var health api.Health
		return resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&health) == nil && health.Project == project
	}) {
		t.Fatalf("the pinned build %s did not serve project %s within 2m", pinnedBuildRef, project)
	}
	select {
	case <-a.exited:
		t.Fatalf("the pinned build %s exited before it served", pinnedBuildRef)
	default:
	}
	return a
}

func pinnedBuildRepository(t *testing.T, work, repository string) (string, string) {
	t.Helper()
	git := fixturegit.Isolated(t, work).With("GIT_ALLOW_PROTOCOL=file")
	seed := filepath.Join(work, "seed")
	git.Run(work, fixturegit.InitWorkTree(seed, "main")...)
	if err := os.WriteFile(filepath.Join(seed, "README"), []byte("The repository of the pinned build's issues\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(seed, "git", "add", "README")
	head := git.Run(seed, "git", "commit-tree", git.Run(seed, "git", "write-tree"), "-m", "Seed the repository")
	git.Run(seed, "git", "update-ref", "refs/heads/main", head)
	gitRoot := filepath.Join(work, "git")
	bare := filepath.Join(gitRoot, filepath.FromSlash(repository))
	if err := os.MkdirAll(filepath.Dir(bare), 0o700); err != nil {
		t.Fatal(err)
	}
	git.Run(work, fixturegit.InitBare(bare, "main")...)
	git.Run(bare, "git", "fetch", seed, "refs/heads/main:refs/heads/main")
	return head, gitRoot
}

func (a *pinnedBuild) registerWorker(token claim.Token) string {
	a.t.Helper()
	bootFile := filepath.Join(runtime.SecretsDir(a.cfg.StateDir), string(token))
	var boot []byte
	testwait.Eventually(a.t, "the pinned build to launch "+string(token), func() bool {
		var err error
		boot, err = os.ReadFile(bootFile)
		return err == nil && len(strings.TrimSpace(string(boot))) != 0
	})
	session := "ses_" + string(token)
	status, body := a.request(http.MethodPost, "/legion/v1/claims/register", map[string]any{
		"bootToken": strings.TrimSpace(string(boot)), "sessionId": session, "ompSessionFile": filepath.Join(a.cfg.StateDir, session+".jsonl"),
		"agentId": "agent-" + session, "pluginContract": a.contract,
	}, false)
	var registered struct {
		Secret string `json:"secret"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &registered) != nil || registered.Secret == "" {
		a.t.Fatalf("the pinned build refused the registration of %s: %d %s", token, status, body)
	}
	a.secrets[token] = registered.Secret
	return session
}

func (a *pinnedBuild) grant(token claim.Token, issue string) string {
	a.t.Helper()
	status, body := a.request(http.MethodPost, "/legion/v1/grants",
		map[string]any{"sessionId": "ses_" + string(token), "secret": a.secrets[token], "tree": issue, "issue": issue}, false)
	var granted struct {
		GrantID string `json:"grantId"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &granted) != nil || granted.GrantID == "" {
		a.t.Fatalf("the pinned build refused a grant to %s on %s: %d %s", token, issue, status, body)
	}
	return granted.GrantID
}

func (a *pinnedBuild) stop() {
	a.t.Helper()
	if a.stopped {
		return
	}
	a.stopped = true
	if err := a.start.Process.Signal(syscall.SIGTERM); err != nil {
		a.t.Fatalf("signal the pinned build to stop: %v", err)
	}
	select {
	case <-a.exited:
	case <-time.After(30 * time.Second):
		_ = a.start.Process.Kill()
		testwait.Receive(a.t, "the pinned build to exit after its kill", a.exited)
		a.t.Fatalf("the pinned build %s did not stop within 30s of its SIGTERM", pinnedBuildRef)
	}
	if code := a.start.ProcessState.ExitCode(); code != 0 {
		a.t.Fatalf("the pinned build %s exited %d after its SIGTERM", pinnedBuildRef, code)
	}
}

func (a *pinnedBuild) revision() string {
	a.t.Helper()
	for line := range strings.Lines(a.logs.String()) {
		if !strings.Contains(line, "legiond holds its state directory") {
			continue
		}
		if match := loggedRevision.FindStringSubmatch(line); match != nil {
			return match[1]
		}
	}
	a.t.Fatalf("the pinned build %s logged no revision as it took its state directory:\n%s", pinnedBuildRef, a.logs.String())
	return ""
}

func (a *pinnedBuild) replaceWithCandidate(o overrides) (*daemon, config.Config) {
	t := a.t
	t.Helper()
	if !a.stopped {
		t.Fatal("the candidate takes over only after the pinned build stopped")
	}
	getenv := func(name string) string {
		if value, ok := environLookup(a.env)(name); ok {
			return value
		}
		return ""
	}
	cfg, err := config.Load(a.projectFile, getenv)
	if err != nil {
		t.Fatalf("load the pinned build's project file %s for the candidate: %v", a.projectFile, err)
	}
	cfg.Revision = os.Getenv(candidateRevisionEnv)
	pinned := a.revision()
	if pinned != pinnedBuildCommit || !commitPattern.MatchString(cfg.Revision) || cfg.Revision == pinned {
		t.Fatalf("the pinned build ran at %s, want %s, and the candidate at %q, want the commit %s names and another one",
			pinned, pinnedBuildCommit, cfg.Revision, candidateRevisionEnv)
	}
	t.Logf("the pinned build %s ran at %s; the candidate runs at %s", pinnedBuildRef, pinned, cfg.Revision)
	rebindHeldPorts(t, &cfg)
	legion := buildLegion(t)
	if o.environ == nil {
		o.environ = slices.DeleteFunc(slices.Clone(a.env), func(entry string) bool { return strings.HasPrefix(entry, "PATH=") })
		o.environ = append(o.environ, "PATH="+strings.Join([]string{workerbin.LauncherDir(cfg.StateDir), tmuxOnlyDir(t, a.tmuxPath), filepath.Dir(legion), os.Getenv("PATH")}, string(os.PathListSeparator)))
	}
	if o.getenv == nil {
		o.getenv = getenv
	}
	if o.paneLegion == "" {
		o.paneLegion = legion
	}
	if o.listen == nil {
		o.listen = heldListen
	}
	return startDaemon(t, cfg, o), cfg
}
