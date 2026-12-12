//go:build e2e

package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
)

type twoTreeBuild struct {
	Ref      string            `json:"ref"`
	Commit   string            `json:"commit"`
	Tree     string            `json:"tree"`
	Stamp    string            `json:"stamp"`
	Contract int               `json:"contract"`
	Root     string            `json:"root"`
	Legion   string            `json:"legion"`
	Seed     string            `json:"seed"`
	Entries  string            `json:"entries"`
	Digests  map[string]string `json:"digests"`
}

type twoTreeInputs struct {
	Server, Client                                                 twoTreeBuild
	Old                                                            *twoTreeBuild
	Row, Backend, ExpectedServerTree, ExpectedClientTree, Receipts string
}

func loadTwoTreeInputs(t *testing.T) *twoTreeInputs {
	t.Helper()
	path := os.Getenv("LEGION_E2E_TWO_TREE_INPUT")
	if path == "" {
		return nil
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var input twoTreeInputs
	if err := json.Unmarshal(body, &input); err != nil {
		t.Fatalf("read two-tree input %s: %v", path, err)
	}
	if input.Server.Tree != input.ExpectedServerTree || input.Client.Tree != input.ExpectedClientTree {
		t.Fatalf("tree-identities: server %s tree %s, declared %s; client %s tree %s, declared %s",
			input.Server.Commit, input.Server.Tree, input.ExpectedServerTree, input.Client.Commit, input.Client.Tree, input.ExpectedClientTree)
	}
	for _, build := range []twoTreeBuild{input.Server, input.Client} {
		if build.Stamp == "" || build.Commit == "" || build.Tree == "" || build.Contract == 0 {
			t.Fatalf("tree-identities: incomplete build identity: %+v", build)
		}
		if got := twoTreeDigest(t, build.Legion); got != build.Digests["legion"] {
			t.Fatalf("tree-identities: %s binary digest %s, declared %s", build.Ref, got, build.Digests["legion"])
		}
		fmt.Printf("   build ref=%s commit=%s tree=%s contract=%d stamp=%s legion=%s sha256=%s\n%s\n",
			build.Ref, build.Commit, build.Tree, build.Contract, build.Stamp, build.Legion, build.Digests["legion"], build.Entries)
	}
	return &input
}

type twoTreePane struct {
	Session                     string
	PanePID, ShimPID, BridgePID int
	ShimDigest, BridgeDigest    string
	PluginDigests               map[string]string
	Claim                       api.OperatorClaim
}

type twoTreeHarness struct {
	t                              *testing.T
	cfg                            config.Config
	home, profile, proxy, ca, work string
	process                        *exec.Cmd
	exited                         chan struct{}
	logs                           *syncBuffer
	daemon                         *daemon
	helper                         twoTreeBuild
	pluginDigests                  map[string]string
	environment                    []string
	socket                         *os.File
	currentServer                  twoTreeBuild
	profiles                       map[string]twoTreeProfile
	loaded                         map[int]map[string]string
	active                         twoTreeProfile
	initialPause                   bool
	claude                         tmux.ClaudeLaunch
}

func newTwoTreeHarness(t *testing.T, cfg config.Config, home, profile, proxy, ca string) *twoTreeHarness {
	t.Helper()
	h := &twoTreeHarness{t: t, cfg: cfg, home: home, profile: profile + "-active", proxy: proxy, ca: ca, work: t.TempDir(),
		socket:   takeHeldSocket(t, "127.0.0.1:"+strconv.Itoa(cfg.Port)),
		profiles: map[string]twoTreeProfile{}, loaded: map[int]map[string]string{}}
	t.Cleanup(h.close)
	return h
}

func twoTreeDigest(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("read identity %s: %v", path, err)
	}
	defer file.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		t.Fatalf("digest %s: %v", path, err)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

func (h *twoTreeHarness) boot(server, helpers twoTreeBuild, extraEnvironment []string) *daemon {
	h.t.Helper()
	if h.process != nil {
		h.t.Fatal("two-tree boot: stop the current daemon first")
	}
	h.currentServer = server
	h.predictFreshRegistrations(server, helpers, runtime.Of(h.cfg.BackendFor(claim.RoleImplementer)))
	gate := h.prepareProfile(server)
	client := h.prepareProfile(helpers)
	h.activateProfile(gate)
	for _, name := range []string{"tmux", "jj", "bun"} {
		if _, err := exec.LookPath(name); err != nil {
			h.t.Fatal(err)
		}
	}
	gh := os.Getenv(toolEnv("gh"))
	if gh == "" {
		var err error
		gh, err = exec.LookPath("gh")
		if err != nil {
			h.t.Fatal(err)
		}
	}
	bin := filepath.Join(h.work, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		h.t.Fatal(err)
	}
	path := filepath.Join(bin, "legion")
	h.copyExecutable(server.Legion, path+".server-next")
	if err := os.Rename(path+".server-next", path); err != nil {
		h.t.Fatal(err)
	}
	h.helper = helpers
	app := func(role string) string {
		body := fmt.Sprintf(`{"installations":{"acme":{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`,
			role, time.Now().Add(6*time.Hour).UTC().Format(time.RFC3339))
		return "printf '%s\\n' " + shellQuote(body)
	}
	value := map[string]any{
		"project": h.cfg.Project, "bind": "127.0.0.1", "port": h.cfg.Port, "daemon_url": h.cfg.DaemonURL,
		"postgres_dsn": h.cfg.PostgresDSN, "state_dir": h.cfg.StateDir,
		"operator_token_file": h.cfg.OperatorTokenFile, "dispatch_url": h.cfg.DispatchURL,
		"dispatch_token_file": h.cfg.DispatchTokenFile, "envoy_url": h.cfg.EnvoyURL,
		"nats_urls": h.cfg.NatsURLs, "admission_cap": h.cfg.AdmissionCap, "worker_wakes_per_minute": 0,
		"projects": map[string]any{h.cfg.Project: map[string]any{}}, "runtime": "tmux",
		"github_apps": map[string]any{"implement": map[string]any{"app_id": "1", "token_command": app("implement")},
			"review": map[string]any{"app_id": "2", "token_command": app("review")}},
	}
	if len(h.cfg.RoleConfigFiles) != 0 {
		value["role_config_files"] = h.cfg.RoleConfigFiles
	}
	if len(h.cfg.WorkerBackends) != 0 {
		value["worker_backends"] = h.cfg.WorkerBackends
	}
	if block := h.cfg.Runtime.Tmux; block != nil {
		value["runtime"] = map[string]any{"tmux": map[string]any{"pane_env": block.PaneEnv, "pi_config_files": block.PiConfigFiles}}
	}
	body, err := json.Marshal(value)
	if err != nil {
		h.t.Fatal(err)
	}
	cfg := filepath.Join(h.work, "legion.yaml")
	if err := os.WriteFile(cfg, body, 0600); err != nil {
		h.t.Fatal(err)
	}
	env := append(fixtureenv.Isolated(h.home), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"HOME="+h.home, "OMP_PROFILE="+h.profile, "TMUX_TMPDIR="+h.cfg.StateDir, "TMUX=",
		"HTTPS_PROXY="+h.proxy, "HTTP_PROXY="+h.proxy, "NO_PROXY=127.0.0.0/8,localhost,::1", "SSL_CERT_FILE="+h.ca,
		"GIT_SSL_CAINFO="+h.ca, "LEGION_OMP_PATH="+os.Getenv(liveOmpPathEnv))
	if extraEnvironment != nil {
		h.environment = extraEnvironment
	}
	env = append(env, h.environment...)
	env = append(env, "LEGION_LISTEN_FD=3", toolEnv("gh")+"="+gh)
	if h.claude.Binary != "" {
		env = append(env, "LEGION_CLAUDE_PATH="+h.claude.Binary, "LEGION_BUN_PATH="+h.claude.Bun,
			"LEGION_CLAUDE_PLUGIN_DIR="+filepath.Join(h.work, "claude-active"))
	}
	cmd := exec.Command(path, "start", "--config", cfg)
	cmd.Dir, cmd.Env = h.home, env
	cmd.ExtraFiles = []*os.File{h.socket}
	h.logs = &syncBuffer{}
	cmd.Stdout = h.logs
	if log := os.Getenv(liveDaemonLogEnv); log != "" {
		cmd.Stdout = io.MultiWriter(h.logs, evidenceFile(h.t, log))
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		h.t.Fatal(err)
	}
	h.process, h.exited = cmd, make(chan struct{})
	exited := h.exited
	go func() { _ = cmd.Wait(); close(exited) }()
	proc := fmt.Sprintf("/proc/%d/exe", cmd.Process.Pid)
	h.await("the selected daemon executable", func() bool {
		got, err := os.Readlink(proc)
		return err == nil && strings.TrimSuffix(got, " (deleted)") == path
	})
	actual := twoTreeDigest(h.t, proc)
	if actual != server.Digests["legion"] {
		h.t.Fatalf("tree-identities: daemon PID %d digest %s, want server %s", cmd.Process.Pid, actual, server.Digests["legion"])
	}
	fmt.Printf("   daemon pid=%d commit=%s tree=%s contract=%d /proc/exe-sha256=%s\n", cmd.Process.Pid, server.Commit, server.Tree, server.Contract, actual)
	// The running daemon retains its inode; future worker-shim and claude-bridge execs use the client build.
	h.copyExecutable(helpers.Legion, path+".next")
	if err := os.Rename(path+".next", path); err != nil {
		h.t.Fatal(err)
	}
	if actual := twoTreeDigest(h.t, proc); actual != server.Digests["legion"] {
		h.t.Fatalf("tree-identities: swapping helpers changed daemon %s", actual)
	}
	h.daemon = &daemon{t: h.t, cfg: h.cfg, base: h.cfg.DaemonURL, client: &http.Client{Timeout: 10 * time.Second}}
	h.await("the selected daemon's /healthz", func() bool {
		resp, err := h.daemon.client.Get(h.cfg.DaemonURL + "/healthz")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	h.activateProfile(client)
	if h.initialPause {
		status, body := h.daemon.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
		if status != http.StatusOK {
			h.t.Fatalf("two-tree resume after plugin selection: %d %s", status, body)
		}
		h.initialPause = false
	}
	h.t.Cleanup(h.close)
	return h.daemon
}

func (h *twoTreeHarness) await(what string, ready func() bool) {
	h.t.Helper()
	until := time.Now().Add(2 * time.Minute)
	for time.Now().Before(until) {
		if ready() {
			return
		}
		select {
		case <-h.exited:
			h.t.Fatalf("two-tree %s: daemon exited\n%s", what, h.logs.String())
		default:
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.t.Fatalf("two-tree %s: wait expired\n%s", what, h.logs.String())
}

func (h *twoTreeHarness) copyExecutable(from, to string) {
	h.t.Helper()
	body, err := os.ReadFile(from)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := execfile.Write(to, body, 0700); err != nil {
		h.t.Fatal(err)
	}
}

func (h *twoTreeHarness) stop() {
	h.t.Helper()
	if h.process == nil {
		return
	}
	stopLegion(h.process, h.exited)
	h.process = nil
}

func (h *twoTreeHarness) close() {
	h.stop()
	cmd := exec.Command("tmux", "-L", "legion-"+strings.ToLower(h.cfg.Project), "kill-server")
	cmd.Env = append(fixtureenv.Isolated(h.home), "TMUX_TMPDIR="+h.cfg.StateDir)
	_ = cmd.Run()
}

func (h *twoTreeHarness) pane(token claim.Token) twoTreePane {
	h.t.Helper()
	var found api.OperatorClaim
	for _, c := range h.daemon.claims() {
		if c.Token == token {
			found = c
			break
		}
	}
	if found.Session == "" || found.Locator == nil || found.Locator.Tmux == nil {
		h.t.Fatalf("pane-identities: %s has no registered tmux pane: %+v", token, found)
	}
	cmd := exec.Command("tmux", "-L", "legion-"+strings.ToLower(h.cfg.Project), "display-message", "-p", "-t", found.Locator.Tmux.Pane, "#{pane_pid}")
	cmd.Env = append(fixtureenv.Isolated(h.home), "TMUX_TMPDIR="+h.cfg.StateDir)
	out, err := cmd.Output()
	if err != nil {
		h.t.Fatalf("read %s's tmux PID: %v", token, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		h.t.Fatal(err)
	}
	pane := twoTreePane{Session: found.Session, PanePID: pid, Claim: found, PluginDigests: h.pluginDigests}
	for _, process := range h.descendants(pid) {
		body, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", process))
		if err != nil {
			continue
		}
		args := strings.Split(string(body), "\x00")
		if len(args) < 2 {
			continue
		}
		switch args[1] {
		case "worker-shim":
			pane.ShimPID = process
			pane.ShimDigest = twoTreeDigest(h.t, fmt.Sprintf("/proc/%d/exe", process))
		case "claude-bridge":
			pane.BridgePID = process
			pane.BridgeDigest = twoTreeDigest(h.t, fmt.Sprintf("/proc/%d/exe", process))
		}
	}
	if previous := h.loaded[pane.ShimPID]; previous != nil {
		pane.PluginDigests = previous
	} else {
		pane.PluginDigests = h.active.digests
		h.loaded[pane.ShimPID] = pane.PluginDigests
	}
	want := pane.PluginDigests["helper-legion"]
	if pane.ShimPID == 0 || pane.ShimDigest != want {
		h.t.Fatalf("pane-identities: %s shim %+v, want helper %s", token, pane, want)
	}
	if pane.BridgePID != 0 && pane.BridgeDigest != want {
		h.t.Fatalf("pane-identities: %s bridge digest %s, want %s", token, pane.BridgeDigest, want)
	}
	fmt.Printf("   pane claim=%s session=%s panePID=%d shimPID=%d shim-sha256=%s bridgePID=%d bridge-sha256=%s plugins=%v\n", token, pane.Session, pane.PanePID, pane.ShimPID, pane.ShimDigest, pane.BridgePID, pane.BridgeDigest, pane.PluginDigests)
	return pane
}

func (h *twoTreeHarness) descendants(pid int) []int {
	found := []int{pid}
	for i := 0; i < len(found); i++ {
		body, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%d/children", found[i], found[i]))
		if err != nil {
			continue
		}
		for _, word := range strings.Fields(string(body)) {
			if child, err := strconv.Atoi(word); err == nil {
				found = append(found, child)
			}
		}
	}
	return found
}

func (h *twoTreeHarness) completionLogs(want func(loggedRecord) bool) []loggedRecord {
	h.t.Helper()
	var found []loggedRecord
	for _, entry := range loggedMessages(h.t, h.logs.String(), lateCompletionAnswered) {
		at, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(entry["time"]))
		record := loggedRecord{Message: fmt.Sprint(entry["msg"]), Attrs: entry, at: at}
		if want(record) {
			found = append(found, record)
		}
	}
	return found
}

// recordTwoTreePairing appends this row's receipt once its assertions passed. It judges no
// coverage: one row cannot cover the rollback-promise inventory, so two-tree-required-pairings.py
// reads every row's receipts together once the matrix has run.
func (r *lateCompletionLive) recordTwoTreePairing() {
	input := r.twoTreeInputs
	if input == nil {
		return
	}
	resolutions := json.RawMessage("[]")
	if supplied := os.Getenv("LATE_COMPLETION_PROMISE_RESOLUTIONS"); supplied != "" {
		resolutions = json.RawMessage(supplied)
	}
	client := input.Client
	if input.Old != nil {
		client = *input.Old
	}
	body, err := json.Marshal(map[string]any{"row": input.Row, "status": "pass", "backend": input.Backend,
		"server": input.Server, "client": client, "nextClient": input.Client, "resolutions": resolutions,
		"evidenceKind": "source-rebuild", "daemonLog": os.Getenv(liveDaemonLogEnv)})
	if err != nil {
		r.t.Fatal(err)
	}
	file, err := os.OpenFile(input.Receipts, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		r.t.Fatal(err)
	}
	_, err = file.Write(append(body, '\n'))
	closeErr := file.Close()
	if err != nil {
		r.t.Fatal(err)
	}
	if closeErr != nil {
		r.t.Fatal(closeErr)
	}
	r.note("receipt %s appended to %s", input.Row, input.Receipts)
}
