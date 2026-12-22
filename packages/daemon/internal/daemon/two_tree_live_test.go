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
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type twoTreeBuild struct {
	Ref            string              `json:"ref"`
	Commit         string              `json:"commit"`
	Tree           string              `json:"tree"`
	Stamp          string              `json:"stamp"`
	Contract       int                 `json:"contract"`
	SourceContract int                 `json:"sourceContract"`
	Root           string              `json:"root"`
	Legion         string              `json:"legion"`
	Seed           string              `json:"seed"`
	Version        string              `json:"version"`
	Entries        string              `json:"entries"`
	SourceEvidence string              `json:"sourceEvidence"`
	SeedSources    *twoTreeSeedSources `json:"seedSources,omitempty"`
	Digests        map[string]string   `json:"digests"`
}

type twoTreeSeedSources struct {
	SourceSha256 string `json:"sourceSha256"`
	Templates    []struct {
		Path   string `json:"path"`
		File   string `json:"file"`
		Sha256 string `json:"sha256"`
	} `json:"templates"`
}

type twoTreeInputs struct {
	Server, Client                           twoTreeBuild
	Old                                      *twoTreeBuild
	ViaSupport                               bool `json:"viaSupport"`
	Row, Backend, Receipts                   string
	ExpectedServerCommit, ExpectedServerTree string
	ExpectedClientCommit, ExpectedClientTree string
	ExpectedOldCommit, ExpectedOldTree       string
	Controls                                 map[string]string
	ObservedBuilds                           []map[string]any `json:"-"`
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
	if input.ViaSupport && (input.Old == nil || input.Server.Ref != "legion-v27.6.0" ||
		input.Server.Commit != "6cece6d2631cdcae657df24b08c873a9acc6e08d" ||
		os.Getenv("LEGION_E2E_TWO_TREE_MODE") == "rollback") {
		t.Fatal("via-support: requires actual OLD plugins and canonical legion-v27.6.0 as the intermediate server, outside rollback mode")
	}
	expected := []struct {
		build        *twoTreeBuild
		commit, tree string
	}{
		{&input.Server, input.ExpectedServerCommit, input.ExpectedServerTree},
		{&input.Client, input.ExpectedClientCommit, input.ExpectedClientTree},
	}
	if input.Old != nil {
		expected = append(expected, struct {
			build        *twoTreeBuild
			commit, tree string
		}{input.Old, input.ExpectedOldCommit, input.ExpectedOldTree})
	}
	for _, want := range expected {
		if want.commit == "" || want.tree == "" || want.build.Commit != want.commit || want.build.Tree != want.tree {
			t.Fatalf("tree-identities: selected %s commit=%s tree=%s, independently declared commit=%s tree=%s",
				want.build.Ref, want.build.Commit, want.build.Tree, want.commit, want.tree)
		}
	}
	if status := twoTreeCommandOutput(t, "git", "-C", input.Client.Root, "status", "--porcelain=v1", "--untracked-files=all"); status != "" {
		t.Fatalf("dirty-source: the client/plugin source is not its committed tree:\n%s", status)
	}
	if commit := strings.TrimSpace(twoTreeCommandOutput(t, "git", "-C", input.Client.Root, "rev-parse", "HEAD")); commit != input.ExpectedClientCommit {
		t.Fatalf("dirty-source: client HEAD moved to %s, declared %s", commit, input.ExpectedClientCommit)
	}
	builds := []*twoTreeBuild{&input.Server, &input.Client}
	if input.Old != nil {
		builds = append(builds, input.Old)
	}
	for _, build := range builds {
		if build.Stamp == "" || build.Commit == "" || build.Tree == "" || build.Contract == 0 || build.SourceContract == 0 || build.SourceEvidence == "" {
			t.Fatalf("tree-identities: incomplete build identity: %+v", build)
		}
		if build.SeedSources != nil {
			sum := sha256.New()
			for _, template := range build.SeedSources.Templates {
				if template.Path == "" || template.File == "" || template.Sha256 == "" {
					t.Fatalf("release-owned-seed-prerequisite: %s selected seed source differs: %+v", build.Ref, template)
				}
				file, err := os.Open(template.File)
				if err != nil {
					t.Fatal(err)
				}
				part := sha256.New()
				_, copyErr := io.Copy(io.MultiWriter(sum, part), file)
				closeErr := file.Close()
				if copyErr != nil || closeErr != nil {
					t.Fatalf("release-owned-seed-prerequisite: hash %s: %v, close: %v", template.File, copyErr, closeErr)
				}
				if actual := hex.EncodeToString(part.Sum(nil)); actual != template.Sha256 {
					t.Fatalf("release-owned-seed-prerequisite: %s selected seed source %s has digest %s, want %s",
						build.Ref, template.File, actual, template.Sha256)
				}
			}
			actual := hex.EncodeToString(sum.Sum(nil))
			if len(build.SeedSources.Templates) != 2 || actual != build.Digests["seed-source"] ||
				actual != build.SeedSources.SourceSha256 {
				t.Fatalf("release-owned-seed-prerequisite: %s combined selected seed source %s differs from %+v", build.Ref, actual, build.SeedSources)
			}
		} else if input.ViaSupport && build.Seed != "" {
			t.Fatalf("release-owned-seed-prerequisite: %s has no selected native adapter provenance", build.Ref)
		}
		digest := twoTreeDigest(t, build.Legion)
		if digest != build.Digests["legion"] {
			t.Fatalf("tree-identities: %s binary digest %s, declared %s", build.Ref, digest, build.Digests["legion"])
		}
		if got := twoTreeDigest(t, build.SourceEvidence); got != build.Digests["source-contracts"] {
			t.Fatalf("tree-identities: %s source evidence digest %s, declared %s", build.Ref, got, build.Digests["source-contracts"])
		}
		body, err := os.ReadFile(build.SourceEvidence)
		if err != nil {
			t.Fatal(err)
		}
		var source struct {
			Commit, Tree, Stamp, Entries, MainBasis string
			Contract                                int
		}
		if err := json.Unmarshal(body, &source); err != nil {
			t.Fatalf("tree-identities: decode %s: %v", build.SourceEvidence, err)
		}
		if source.Commit != build.Commit || source.Tree != build.Tree || source.Stamp != build.Stamp ||
			source.Contract != build.SourceContract || source.MainBasis == "" {
			t.Fatalf("tree-identities: %s source evidence %+v differs from build %+v", build.Ref, source, build)
		}
		version := twoTreeCommandOutput(t, build.Legion, "version")
		first := strings.Fields(strings.SplitN(version, "\n", 2)[0])
		if len(first) != 4 || first[0] != "legion" || first[2] != "commit" || first[3] != build.Commit || version != build.Version {
			t.Fatalf("tree-identities: %s executable version %q, declared %q at source %s", build.Ref, version, build.Version, build.Commit)
		}
		entries := twoTreeCommandOutput(t, build.Legion, "version", "--contracts")
		header := strings.Fields(strings.SplitN(entries, "\n", 2)[0])
		observedContract := 0
		if len(header) == 2 && header[0] == "contract" {
			observedContract, err = strconv.Atoi(header[1])
			if err != nil {
				t.Fatalf("tree-identities: %s executable contract header %q: %v", build.Ref, header, err)
			}
		}
		if entries != build.Entries || entries != source.Entries || observedContract != build.Contract ||
			observedContract != build.SourceContract || !strings.HasPrefix(entries, fmt.Sprintf("contract %d\norder stamped\n", observedContract)) {
			t.Fatalf("tree-identities: %s executable contract map differs from its declared/source map\nactual:\n%s\ndeclared:\n%s\nsource:\n%s",
				build.Ref, entries, build.Entries, source.Entries)
		}
		input.ObservedBuilds = append(input.ObservedBuilds, map[string]any{
			"ref": build.Ref, "commit": first[3], "sourceTree": source.Tree, "executable": build.Legion,
			"sha256": digest, "version": version, "contract": observedContract, "entries": entries,
			"sourceContract": source.Contract, "sourceEvidence": build.SourceEvidence,
			"sourceEvidenceSha256": build.Digests["source-contracts"],
		})
		fmt.Printf("   build ref=%s commit=%s tree=%s observed-contract=%d source-contract=%d stamp=%s legion=%s observed-sha256=%s source-evidence=%s source-sha256=%s\n%s%s",
			build.Ref, build.Commit, build.Tree, observedContract, source.Contract, build.Stamp, build.Legion, digest,
			build.SourceEvidence, build.Digests["source-contracts"], version, entries)
	}
	return &input
}

func twoTreeCommandOutput(t *testing.T, path string, args ...string) string {
	t.Helper()
	cmd := exec.Command(path, args...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("tree-identities: %s %v: %v", path, args, err)
	}
	return string(out)
}

type twoTreePane struct {
	Session                     string
	PanePID, ShimPID, BridgePID int
	ShimDigest, BridgeDigest    string
	HostPID                     int
	HostStart, PluginCommit     string
	PluginPaths                 map[string]string
	Packages                    map[string]twoTreePackage
	// PluginDigests hashes launch-selected files, not bytes attested by the loaded JavaScript.
	PluginDigests map[string]string
	Claim         api.OperatorClaim
}

type twoTreeObservation struct {
	Kind         string    `json:"kind"`
	Subcase      string    `json:"subcase,omitempty"`
	At           time.Time `json:"at"`
	Boot         int       `json:"boot"`
	ServerCommit string    `json:"serverCommit"`
	ServerPID    int       `json:"serverPID"`
	Data         any       `json:"data"`
}

type twoTreeSeenPane struct {
	boot int
	pane twoTreePane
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
	environment                    []string
	socket                         *os.File
	currentServer                  twoTreeBuild
	profiles                       map[string]twoTreeProfile
	ompLauncher, claudeLauncher    string
	initialPause                   bool
	claude                         tmux.ClaudeLaunch
	bootCount, logCursor           int
	subcase                        string
	wakeRate                       int
	observations                   []twoTreeObservation
	seenPanes                      map[claim.Token]twoTreeSeenPane
	store                          *store.Store
	viaSupport                     bool
	issue                          string
	tmuxPath, tmuxDir              string
}

func newTwoTreeHarness(t *testing.T, cfg config.Config, home, profile, proxy, ca string) *twoTreeHarness {
	t.Helper()
	tmuxPath, err := hosttool.Path("tmux")
	if err != nil {
		t.Fatal(err)
	}
	h := &twoTreeHarness{t: t, cfg: cfg, home: home, profile: profile + "-active", proxy: proxy, ca: ca, work: t.TempDir(),
		socket:   takeHeldSocket(t, "127.0.0.1:"+strconv.Itoa(cfg.Port)),
		profiles: map[string]twoTreeProfile{}, seenPanes: map[claim.Token]twoTreeSeenPane{}, tmuxPath: tmuxPath, tmuxDir: tmuxOnlyDir(t, tmuxPath)}
	t.Cleanup(h.close)
	return h
}

// Older daemon builds ignore LEGION_TMUX_PATH, so their PATH must bypass mise shims under the
// test's HOME while keeping the daemon's launcher directory first.
func tmuxOnlyDir(t *testing.T, program string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Symlink(program, filepath.Join(dir, "tmux")); err != nil {
		t.Fatal(err)
	}
	return dir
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
	h.bootCount++
	h.logCursor = 0
	var storeBefore map[string]any
	if h.viaSupport {
		storeBefore = h.storeEvidence()
	}
	h.predictFreshRegistrations(server, helpers, runtime.Of(h.cfg.BackendFor(claim.RoleImplementer)))
	gate := h.prepareProfile(server)
	client := h.prepareProfile(helpers)
	h.prepareLaunchers()
	h.activateProfile(gate)
	for _, name := range []string{"jj", "bun"} {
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
		"nats_urls": h.cfg.NatsURLs, "admission_cap": h.cfg.AdmissionCap, "worker_wakes_per_minute": h.wakeRate,
		"projects": map[string]any{h.cfg.Project: map[string]any{}}, "runtime": "tmux",
		"github_apps": map[string]any{"implement": map[string]any{"app_id": "1", "token_command": app("implement")},
			"review": map[string]any{"app_id": "2", "token_command": app("review")}},
	}
	if h.wakeRate > 0 {
		value["worker_wake_burst"] = 1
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
	// The daemon writes Dispatch on dispatch_token_broker, as workflowConfig gives it: it trades the
	// machine identity of the package's broker (sharedScratchBroker), which its scratch Dispatch reads
	// the token back at, and its panes keep dispatch_token_file.
	if h.cfg.DispatchTokenBroker {
		value["dispatch_token_broker"] = true
	}
	body, err := json.Marshal(value)
	if err != nil {
		h.t.Fatal(err)
	}
	cfg := filepath.Join(h.work, "legion.yaml")
	if err := os.WriteFile(cfg, body, 0600); err != nil {
		h.t.Fatal(err)
	}
	// Only the driver writes pairing receipts; tmux would copy this JSON into its command arguments.
	env := slices.DeleteFunc(fixtureenv.Isolated(h.home), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return key == "LATE_COMPLETION_PROMISE_RESOLUTIONS"
	})
	env = append(env, "PATH="+strings.Join([]string{workerbin.LauncherDir(h.cfg.StateDir), h.tmuxDir, bin, os.Getenv("PATH")}, string(os.PathListSeparator)),
		"HOME="+h.home, "OMP_PROFILE="+h.profile, "TMUX_TMPDIR="+h.cfg.StateDir, "TMUX=",
		"HTTPS_PROXY="+h.proxy, "HTTP_PROXY="+h.proxy, "NO_PROXY=127.0.0.0/8,localhost,::1", "SSL_CERT_FILE="+h.ca,
		"GIT_SSL_CAINFO="+h.ca, "LEGION_OMP_PATH="+h.ompLauncher)
	if extraEnvironment != nil {
		h.environment = extraEnvironment
	}
	env = append(env, h.environment...)
	if h.cfg.DispatchTokenBroker {
		env = sharedScratchBroker().withDaemonIdentity(env)
	}
	env = append(env, "LEGION_LISTEN_FD=3", toolEnv("gh")+"="+gh)
	if h.claude.Binary != "" {
		env = append(env, "LEGION_CLAUDE_PATH="+h.claudeLauncher, "LEGION_BUN_PATH="+h.claude.Bun,
			"LEGION_CLAUDE_PLUGIN_DIR="+filepath.Join(h.work, "claude-active"))
	}
	// The selected build's own `legion config check` reads the file start reads, in start's
	// environment, so the build names a refusal of the file this harness writes before it runs.
	check := exec.Command(path, "config", "check", "--config", cfg)
	check.Dir, check.Env = h.home, env
	check.ExtraFiles = []*os.File{h.socket}
	checked, err := check.CombinedOutput()
	if err != nil {
		h.t.Fatalf("config-check: %s refused the harness's legion.yaml: %v\n%s", server.Commit, err, checked)
	}
	h.observe("config-check", map[string]any{"commit": server.Commit, "output": string(checked)})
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
		if resp.StatusCode != http.StatusOK {
			return false
		}
		contract, err := strconv.Atoi(resp.Header.Get("Legion-Daemon-Contract"))
		if err != nil || contract != server.Contract {
			h.t.Fatalf("tree-identities: running daemon /healthz states contract %q, executable reports %d: %v",
				resp.Header.Get("Legion-Daemon-Contract"), server.Contract, err)
		}
		var health api.Health
		if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
			h.t.Fatalf("tree-identities: decode daemon /healthz: %v", err)
		}
		// /healthz names the project by its token (daemon's claim.ProjectToken of `project`), the
		// spelling every claim and store row carries, not the Dispatch key the file gives.
		project, err := claim.ProjectToken(h.cfg.Project)
		if err != nil {
			h.t.Fatal(err)
		}
		if health.Project != project || health.Status != "ok" {
			h.t.Fatalf("tree-identities: running daemon health %+v, want project %s", health, project)
		}
		// The launch helpers are the build each launch from this boot on loads. A pane already
		// running keeps the build it launched with, which its own pane event reads.
		h.observe("daemon-boot", map[string]any{"pid": cmd.Process.Pid, "executableSha256": actual,
			"binaryContract": server.Contract, "sourceContract": server.SourceContract, "healthContract": contract,
			"health": health, "launchHelpersCommit": helpers.Commit, "launchHelpersContract": helpers.Contract,
			"launchHelpersSha256": helpers.Digests["legion"], "launchPackages": client.packages})
		return true
	})
	if h.viaSupport {
		h.observe("store-transition", map[string]any{"before": storeBefore, "after": h.storeEvidence()})
	}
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
	h.captureServerObservations()
	h.process = nil
}

func (h *twoTreeHarness) close() {
	h.stop()
	cmd := exec.Command(h.tmuxPath, "-L", "legion-"+strings.ToLower(h.cfg.Project), "kill-server")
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
	cmd := exec.Command(h.tmuxPath, "-L", "legion-"+strings.ToLower(h.cfg.Project), "display-message", "-p", "-t", found.Locator.Tmux.Pane, "#{pane_pid}")
	cmd.Env = append(fixtureenv.Isolated(h.home), "TMUX_TMPDIR="+h.cfg.StateDir)
	out, err := cmd.Output()
	if err != nil {
		h.t.Fatalf("read %s's tmux PID: %v", token, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		h.t.Fatal(err)
	}
	pane := twoTreePane{Session: found.Session, PanePID: pid, Claim: found}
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
	h.observePaneProfile(&pane)
	want := pane.PluginDigests["helper-legion"]
	if pane.ShimPID == 0 || pane.ShimDigest != want {
		h.t.Fatalf("pane-identities: %s shim %+v, want helper %s", token, pane, want)
	}
	if pane.BridgePID != 0 && pane.BridgeDigest != want {
		h.t.Fatalf("pane-identities: %s bridge digest %s, want %s", token, pane.BridgeDigest, want)
	}
	fmt.Printf("   pane claim=%s session=%s panePID=%d shimPID=%d shim-sha256=%s bridgePID=%d bridge-sha256=%s hostPID=%d host-start=%s launch-plugin-commit=%s launch-package-paths=%v launch-package-sha256=%v registered-contract=%d loaded-bundle-sha256=unavailable\n",
		token, pane.Session, pane.PanePID, pane.ShimPID, pane.ShimDigest, pane.BridgePID, pane.BridgeDigest,
		pane.HostPID, pane.HostStart, pane.PluginCommit, pane.PluginPaths, pane.PluginDigests, found.PluginContract)
	h.observe("pane", twoTreePaneEvidence(pane))
	seen := h.seenPanes[token]
	if seen.pane.ShimPID != pane.ShimPID || seen.pane.Session != pane.Session {
		seen.boot = h.bootCount
	}
	seen.pane = pane
	h.seenPanes[token] = seen
	return pane
}

func twoTreePaneEvidence(pane twoTreePane) map[string]any {
	return map[string]any{
		"claim": twoTreeClaimEvidence(pane.Claim), "panePID": pane.PanePID, "shimPID": pane.ShimPID,
		"shimSha256": pane.ShimDigest, "bridgePID": pane.BridgePID, "bridgeSha256": pane.BridgeDigest,
		"hostPID": pane.HostPID, "hostStart": pane.HostStart, "launchPluginCommit": pane.PluginCommit,
		"packagePaths": pane.PluginPaths, "installedFileSha256": pane.PluginDigests, "packages": pane.Packages,
		"loadedBundleSha256": nil,
	}
}

// descendants is pid and every process below it, read as scripts/e2e/lib/process-tree.sh's
// proc_children reads one process's children (docs/testing/a-test-that-looks-for-a-process-it-started.md):
// from every thread's /proc/<pid>/task/<tid>/children, since a Go shim or a Node host forks from
// whichever thread runs the call, keeping only an id that leads its own thread group, since
// gVisor's children file also names a child's threads. It reads only the processes below pid.
func (h *twoTreeHarness) descendants(pid int) []int {
	found := []int{pid}
	seen := map[int]bool{pid: true}
	for i := 0; i < len(found); i++ {
		lists, err := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/children", found[i]))
		if err != nil {
			h.t.Fatal(err)
		}
		for _, list := range lists {
			body, err := os.ReadFile(list)
			if err != nil {
				continue
			}
			for _, word := range strings.Fields(string(body)) {
				child, err := strconv.Atoi(word)
				if err != nil || seen[child] || !threadGroupLeader(child) {
					continue
				}
				seen[child] = true
				found = append(found, child)
			}
		}
	}
	return found
}

// threadGroupLeader is whether id is a process rather than another thread of one: the Tgid of
// /proc/<id>/status is id. An id whose status cannot be read has ended, and is neither.
func threadGroupLeader(id int) bool {
	body, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", id))
	if err != nil {
		return false
	}
	for line := range strings.Lines(string(body)) {
		if tgid, ok := strings.CutPrefix(line, "Tgid:"); ok {
			return strings.TrimSpace(tgid) == strconv.Itoa(id)
		}
	}
	return false
}

func (h *twoTreeHarness) completionLogs(want func(loggedRecord) bool) []loggedRecord {
	h.t.Helper()
	var found []loggedRecord
	for _, entry := range daemonMessages(h.t, h.logs.String(), lateCompletionAnswered) {
		at, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(entry["time"]))
		record := loggedRecord{Message: fmt.Sprint(entry["msg"]), Attrs: entry, at: at}
		if want(record) {
			found = append(found, record)
		}
	}
	return found
}

// daemonMessages is each JSON record of a running `legion start`'s combined output, logs, whose
// message starts with msg. The daemon writes its slog records and plain notes, such as the
// codegraph warm-up's "[legion] ..." line (workspace's warmCodegraphIndexOn), to one stderr, so a
// line that opens no JSON object is a note and no record. The text after the last newline is a
// line the daemon is still writing, which a later read decodes whole.
func daemonMessages(t *testing.T, logs, msg string) []map[string]any {
	t.Helper()
	lines := strings.Split(logs, "\n")
	var records []map[string]any
	for _, line := range lines[:len(lines)-1] {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			t.Fatalf("decode the daemon's log record %q: %v", line, err)
		}
		if text, _ := fields["msg"].(string); strings.HasPrefix(text, msg) {
			records = append(records, fields)
		}
	}
	return records
}

// twoTreeClaimEvidence is a receipt's record of a claim as the running server's operator view serves
// it. A server at or above the claim-words entry serves a claim word as `state` and `inTurn` beside
// it; one below the entry serves the stored state and no `inTurn`, which decodes as false and which
// the receipt checker reads only beside the word `running` (scripts/e2e/lib/two-tree-required-pairings.py).
func twoTreeClaimEvidence(c api.OperatorClaim) map[string]any {
	return map[string]any{"token": c.Token, "tree": c.Tree, "issue": c.Issue, "role": c.Role,
		"generation": c.Generation, "state": c.State, "inTurn": c.InTurn, "session": c.Session, "sessionFile": c.SessionFile,
		"pluginContract": c.PluginContract, "locator": c.Locator, "updateRound": c.UpdateRound,
		"processGone": c.ProcessGone}
}

func (h *twoTreeHarness) observe(kind string, data any) {
	observation := twoTreeObservation{Kind: kind, Subcase: string(h.subcase), At: time.Now().UTC(), Boot: h.bootCount,
		ServerCommit: h.currentServer.Commit, Data: data}
	if h.process != nil {
		observation.ServerPID = h.process.Process.Pid
	}
	h.observations = append(h.observations, observation)
	body, err := json.Marshal(observation)
	if err != nil {
		h.t.Fatal(err)
	}
	fmt.Printf("   two-tree-observation %s\n", body)
}

func (h *twoTreeHarness) captureServerObservations() {
	if h.logs == nil {
		return
	}
	lines := daemonMessages(h.t, h.logs.String(), "")
	for _, line := range lines[h.logCursor:] {
		var kind string
		switch line["msg"] {
		case "api: claim registered":
			kind = "registration-accepted"
		case "api: refused a claim request":
			if line["request"] == "register" {
				kind = "registration-refused"
			}
		case "supervise: the process speaks another plugin contract; relaunching it onto the current plugin":
			kind = "stale-plugin-relaunch"
		case "supervise: the process speaks another plugin contract; its relaunch waits for the agent's turn to end":
			kind = "stale-plugin-held"
		case "api: refused a call from a process on another plugin contract":
			kind = "stale-call-refused"
		case lateCompletionAnswered:
			kind = "completion-answer"
		}
		if kind == "" {
			continue
		}
		fields := map[string]any{}
		for _, key := range []string{"time", "msg", "claim", "generation", "session", "pluginContract", "daemonApiVersion",
			"request", "reason", "incarnation", "trigger", "route", "issue", "role", "handoffId", "handoffVersion", "commit", "status", "code", "took", "started"} {
			if value, ok := line[key]; ok {
				fields[key] = value
			}
		}
		h.observe(kind, fields)
	}
	h.logCursor = len(lines)
}

type twoTreeRun struct {
	Subcase            string                    `json:"subcase,omitempty"`
	DaemonLog          string                    `json:"daemonLog"`
	ClientPackages     map[string]twoTreePackage `json:"clientPackages"`
	NextClientPackages map[string]twoTreePackage `json:"nextClientPackages"`
	NextClient         twoTreeBuild              `json:"nextClient"`
	events             []twoTreeObservation
}

// recordTwoTreePairing appends the receipt of a row this run alone proves.
func (r *lateCompletionLive) recordTwoTreePairing() {
	if r.twoTreeInputs == nil {
		return
	}
	writeTwoTreePairing(r.t, r.twoTreeInputs, r.twoTreeRun())
}

func (r *lateCompletionLive) twoTreeRun() twoTreeRun {
	input, h := r.twoTreeInputs, r.twoTree
	controls := twoTreeControls(input)
	h.captureServerObservations()
	if len(controls) != 0 {
		h.observe("control-unexpected-pass", controls)
		r.t.Fatalf("control-unexpected-pass: %v reached the receipt boundary; no compatibility pass receipt written", controls)
	}
	if r.t.Failed() {
		r.t.Fatal("pairing-receipt: a failed proof cannot write a pass receipt")
	}
	r.observeTwoTreeRuntimeBuild()
	var claims []map[string]any
	for _, c := range h.daemon.claims() {
		claims = append(claims, twoTreeClaimEvidence(c))
	}
	h.observe("claims-snapshot", claims)
	h.captureServerObservations()
	client := input.Client
	if input.Old != nil {
		client = *input.Old
	}
	return twoTreeRun{Subcase: h.subcase, DaemonLog: os.Getenv(liveDaemonLogEnv),
		ClientPackages:     h.profiles[client.Digests["legion"]].packages,
		NextClientPackages: h.profiles[h.helper.Digests["legion"]].packages, NextClient: h.helper, events: h.observations}
}

func twoTreeControls(input *twoTreeInputs) map[string]string {
	controls := map[string]string{}
	for name, value := range input.Controls {
		if value != "" {
			controls[name] = value
		}
	}
	for _, name := range []string{"TWO_TREE_CONTROL", "COMPLETION_ROLLBACK_CONTROL"} {
		if value := os.Getenv(name); value != "" {
			controls[name] = value
		}
	}
	return controls
}

// writeTwoTreePairing appends the row's one receipt once every run of it passed. It judges no
// coverage: one row cannot cover the rollback-promise inventory, so two-tree-required-pairings.py
// reads every row's receipts together once the matrix has run.
func writeTwoTreePairing(t *testing.T, input *twoTreeInputs, runs ...twoTreeRun) {
	t.Helper()
	if t.Failed() {
		t.Fatal("pairing-receipt: a failed proof cannot write a pass receipt")
	}
	var events []twoTreeObservation
	for _, run := range runs {
		events = append(events, run.events...)
	}
	resolutions := json.RawMessage("[]")
	if supplied := os.Getenv("LATE_COMPLETION_PROMISE_RESOLUTIONS"); supplied != "" {
		resolutions = json.RawMessage(supplied)
	}
	client := input.Client
	if input.Old != nil {
		client = *input.Old
	}
	nextClient := input.Client
	if strings.HasPrefix(input.Row, "rollback:") {
		nextClient = input.Server
	}
	server := input.Server
	if input.ViaSupport {
		server = input.Client
	}
	receipt := map[string]any{"row": input.Row, "status": "pass", "backend": input.Backend,
		"server": server, "client": client, "nextClient": nextClient, "resolutions": resolutions,
		"evidenceKind": "source-rebuild", "runs": runs,
		"pluginDigestEvidence": "launch-selected package files; no runtime bundle digest surface", "controls": twoTreeControls(input),
		"expectedBuilds": map[string]any{
			"server": map[string]string{"commit": input.ExpectedServerCommit, "tree": input.ExpectedServerTree},
			"client": map[string]string{"commit": input.ExpectedClientCommit, "tree": input.ExpectedClientTree},
			"old":    map[string]string{"commit": input.ExpectedOldCommit, "tree": input.ExpectedOldTree},
		},
		"observations": map[string]any{"schemaVersion": 1, "executables": input.ObservedBuilds, "events": events}}
	if input.ViaSupport {
		receipt["viaSupport"], receipt["intermediateSupport"] = true, input.Server
	}
	body, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(input.Receipts, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.Write(append(body, '\n'))
	closeErr := file.Close()
	if err != nil {
		t.Fatal(err)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	fmt.Printf("   receipt %s of %d run(s) appended to %s\n", input.Row, len(runs), input.Receipts)
}

func (r *lateCompletionLive) observeTwoTreeRuntimeBuild() {
	h := r.twoTree
	token := r.token(claim.RoleImplementer)
	// After a daemon swap the implementer can still be in the relaunch the current daemon's own
	// supervision started for a pane of another contract; its build is read once it has registered
	// on the current helpers and its turn has ended.
	r.await("the implementer to register on the current helpers", 2*time.Minute, func() bool {
		return slices.ContainsFunc(h.daemon.claims(), func(c api.OperatorClaim) bool {
			return c.Token == token && c.Session != "" && c.Locator != nil && c.Locator.Tmux != nil &&
				c.PluginContract == h.helper.Contract &&
				(twoTreeClaimHeldIn(c, supervise.StateIdle) || twoTreeClaimHeldIn(c, supervise.StateReady))
		})
	})
	before := h.pane(token)
	result, _ := r.repeatCompletion(claim.RoleImplementer, "record the actual plugin runtime build for this pairing", map[string]any{"op": "read_build"})
	h.observe("read-build-result", map[string]any{"claim": twoTreeClaimEvidence(before.Claim),
		"hostPID": before.HostPID, "hostStart": before.HostStart, "toolError": result.isError, "raw": result.text})
	pane := h.pane(r.token(claim.RoleImplementer))
	if pane.Session != before.Session || pane.PanePID != before.PanePID || pane.ShimPID != before.ShimPID ||
		pane.BridgePID != before.BridgePID || pane.HostPID != before.HostPID || pane.HostStart != before.HostStart ||
		pane.ShimDigest != before.ShimDigest || pane.BridgeDigest != before.BridgeDigest ||
		!reflect.DeepEqual(pane.PluginPaths, before.PluginPaths) || !reflect.DeepEqual(pane.PluginDigests, before.PluginDigests) {
		r.t.Fatalf("runtime-build-identity: the pane changed while read_build ran: before %+v after %+v", before, pane)
	}
	var read struct {
		Plugin         string `json:"plugin"`
		Version        string `json:"version"`
		PluginContract int    `json:"pluginContract"`
		DaemonContract *int   `json:"daemonContract"`
	}
	if result.isError {
		r.t.Fatalf("runtime-build-identity: read_build failed: %s", result.text)
	}
	if err := json.Unmarshal([]byte(result.text), &read); err != nil {
		r.t.Fatalf("runtime-build-identity: decode captured read_build result: %v", err)
	}
	pkg := "pi-legion"
	if pane.BridgePID != 0 {
		pkg = "claude-envoy"
	}
	installed := pane.Packages[pkg]
	if read.Plugin != installed.Name || read.Version != installed.Version ||
		read.PluginContract != pane.Claim.PluginContract || installed.ManifestContract == nil ||
		read.PluginContract != *installed.ManifestContract || read.DaemonContract == nil || *read.DaemonContract != h.currentServer.Contract {
		r.t.Fatalf("runtime-build-identity: actual read_build %+v, launch-selected manifest %+v, registered contract %d, server contract %d",
			read, installed, pane.Claim.PluginContract, h.currentServer.Contract)
	}
	h.observe("runtime-build-identity", map[string]any{"claim": twoTreeClaimEvidence(pane.Claim),
		"plugin": read.Plugin, "version": read.Version, "pluginContract": read.PluginContract,
		"daemonContract": *read.DaemonContract, "launchSelectedPackage": installed, "loadedBundleSha256": nil})
}
