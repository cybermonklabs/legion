//go:build e2e

package daemon

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The released executable the way back boots on the paused copy: the `legion` of release
// legion-v28.13.1's asset legion-linux-amd64.tar.gz, by the digests the release published
// (its SHA256SUMS) and the one its binary has.
const (
	v28ReleaseTag           = "legion-v28.13.1"
	v28ReleaseArchiveSHA256 = "ddaa889a34225f2c9c62b54cf4f701b24a378af1ad348ed67980730fdb1af059"
	v28ReleaseBinarySHA256  = "e3e401688a99d9f525570e7894ac72b6373c5e20d13c4cad39f462ca95ef960c"
	// v28ReleaseDaemonAPIVersion is the daemon API contract the release's boot holds the installed
	// plugins' manifests to, as the release binary itself names it when a manifest is missing
	// ("this daemon requires a plugin speaking daemon API contract 344").
	v28ReleaseDaemonAPIVersion = "344"
	// v28ReleaseArchiveEnv names the release's legion-linux-amd64.tar.gz, which the script stages.
	v28ReleaseArchiveEnv = "LEGION_E2E_COMPOSED_V28_RELEASE_ARCHIVE"
	// v87EarlierBootWatch is how long the paused boot of the released binary is watched for a launch
	// once it serves.
	v87EarlierBootWatch = 30 * time.Second
)

// v87EarlierBoot is what the boot of the released binary on the paused copy showed.
type v87EarlierBoot struct {
	Version      string `json:"version"`
	BinarySHA256 string `json:"binary_sha256"`
	// Launches is each claim of the project whose recorded process the boot changed, and each pane
	// its tmux server held, in the order read: a launch, which the paused boot must not make.
	Launches []string `json:"launches"`
	Pause    int64    `json:"pause"`
	Session  string   `json:"pause_session"`
}

// bootV87ReleaseBinary boots the released legion-v28.13.1 executable on the paused copy after the
// ways back, with the archived v28.13.1 Dispatch holding the copy's issues, on the tmux runtime that
// release ships; it reads each launch the boot makes, then stops it. The pause must hold and no
// claim may launch.
func bootV87ReleaseBinary(t *testing.T, db earlyV87Databases) v87EarlierBoot {
	t.Helper()
	work := t.TempDir()
	legion, digest := extractV28Release(t, work)
	versionOut, err := exec.Command(legion, "version").CombinedOutput()
	version := strings.TrimSpace(string(versionOut))
	if err != nil || !strings.Contains(version, "legion v28.13.1 commit "+pausedV87Predecessor) {
		t.Fatalf("the %s executable says %q, want legion v28.13.1 commit %s: %v", v28ReleaseTag, version, pausedV87Predecessor, err)
	}
	tmuxPath, err := hosttool.Path("tmux")
	if err != nil {
		t.Fatalf("the released daemon runs the tmux runtime: %v", err)
	}
	nats := os.Getenv(liveNATSURLEnv)
	root, driver := os.Getenv("LEGION_E2E_COMPOSED_UNATTESTED_ROOT"), os.Getenv("LEGION_E2E_COMPOSED_UNATTESTED_DRIVER")
	if !filepath.IsAbs(root) || !filepath.IsAbs(driver) {
		t.Fatal("the released daemon's boot needs the archived v28.13.1 Dispatch")
	}
	board := newScratchDispatch(t, root, filepath.Join(filepath.Dir(driver), "bin", "dispatch"), db.pausedDispatch, t.TempDir())
	board.natsURL, board.env = nats, sharedScratchBroker().dispatchEnv()
	board.log = evidenceFile(t, filepath.Join(composedEvidence(t), "v87-earlier-binary-dispatch.log"))
	t.Cleanup(func() { board.stop() })
	board.start()
	notices := httptest.NewServer(newNoticeListener())
	t.Cleanup(notices.Close)

	cfg := workflowConfig(t, nats)
	cfg.Project, cfg.PostgresDSN, cfg.DispatchURL, cfg.EnvoyURL = db.project, db.pausedDaemon, board.base, notices.URL
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	app := func(role string) string {
		body := fmt.Sprintf(`{"installations":{"acme":{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`,
			role, time.Now().Add(6*time.Hour).UTC().Format(time.RFC3339))
		return "printf '%s\\n' " + shellQuote(body)
	}
	file, err := json.Marshal(map[string]any{
		"project": cfg.Project, "bind": "127.0.0.1", "port": cfg.Port, "daemon_url": cfg.DaemonURL,
		"postgres_dsn": cfg.PostgresDSN, "state_dir": cfg.StateDir, "operator_token_file": cfg.OperatorTokenFile,
		// No dispatch_token_broker: the release's config check refuses it on the tmux runtime (a tmux
		// daemon has no pod identity to trade), so the daemon reads the scratch board's bearer from
		// dispatch_token_file as written above.
		"dispatch_url": cfg.DispatchURL, "dispatch_token_file": cfg.DispatchTokenFile,
		"envoy_url": cfg.EnvoyURL, "nats_urls": cfg.NatsURLs, "admission_cap": 16,
		"projects": map[string]any{cfg.Project: map[string]any{}}, "runtime": "tmux",
		"github_apps": map[string]any{"implement": map[string]any{"app_id": "1", "token_command": app("implement")},
			"review": map[string]any{"app_id": "2", "token_command": app("review")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(work, "legion.yaml")
	if err := os.WriteFile(configFile, file, 0o600); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(work, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	// The paused boot must start no pane. Its Oh My Pi is a stand-in that answers the release's boot
	// reads (--version, --help, the plugin load probe `models`, the model-fallback read) behind
	// plugin manifests of the release's contract, in the default profile and in the `legion` profile
	// the daemon may name, and writes any other invocation, which is a pane's launch, to launched,
	// which the watch reads as a launch.
	launched := filepath.Join(work, "omp-launched")
	for _, root := range []string{filepath.Join(home, ".omp"), filepath.Join(home, ".omp", "profiles", "legion")} {
		for _, pkg := range []string{"pi-legion", "pi-envoy"} {
			dir := filepath.Join(root, "plugins", "node_modules", "@sjawhar", pkg)
			if err := os.MkdirAll(filepath.Join(dir, "dist"), 0o700); err != nil {
				t.Fatal(err)
			}
			manifest := fmt.Sprintf(`{"name":%q,"version":"1.0.0","legion":{"daemonApiVersion":%s}}`, "@sjawhar/"+pkg, v28ReleaseDaemonAPIVersion)
			if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(manifest), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	omp := filepath.Join(work, "omp")
	if err := testexec.WriteFile(omp, []byte(`#!/bin/sh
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
{ printf 'omp'; printf ' [%s]' "$@"; printf '\n'; } >>`+shellQuote(launched)+`
exit 97
`), 0o700); err != nil {
		t.Fatal(err)
	}
	// The release's config check requires the daemon's launcher directory first on PATH and a gh
	// that is the real binary (LEGION_GH_PATH), and its boot reads each GitHub App's bot login from
	// api.github.com; as archivedDaemonEnv gives the other archived boots, its GitHub is the loopback
	// stand-in (loopbackGitHub, no repository served) behind a CONNECT proxy, and every loopback
	// address (the scratch Dispatch, NATS, PostgreSQL) bypasses the proxy.
	proxy, ca := loopbackGitHub(t, t.TempDir(), "", nil)
	env := append(fixtureenv.Isolated(home),
		"PATH="+strings.Join([]string{workerbin.LauncherDir(cfg.StateDir), tmuxOnlyDir(t, tmuxPath), filepath.Dir(legion), os.Getenv("PATH")}, string(os.PathListSeparator)),
		"HOME="+home, "TMUX_TMPDIR="+cfg.StateDir, "TMUX=", liveOmpPathEnv+"="+omp, "LEGION_LISTEN_FD=3",
		"HTTPS_PROXY="+proxy, "HTTP_PROXY="+proxy, "ALL_PROXY=", "https_proxy="+proxy, "http_proxy=", "all_proxy=",
		"NO_PROXY=127.0.0.0/8,localhost,::1", "no_proxy=", "SSL_CERT_FILE="+ca, "GIT_SSL_CAINFO="+ca)
	gh := os.Getenv(toolEnv("gh"))
	if gh == "" {
		gh, _ = exec.LookPath("gh")
	}
	if gh != "" {
		env = append(env, toolEnv("gh")+"="+gh)
	}
	env = sharedScratchBroker().withDaemonIdentity(env)
	socket := takeHeldSocket(t, "127.0.0.1:"+strconv.Itoa(cfg.Port))
	secrets := []string{db.pausedDaemon, "<paused copy DSN>", board.token, "<Dispatch bearer>"}

	check := exec.Command(legion, "config", "check", "--config", configFile)
	check.Dir, check.Env, check.ExtraFiles = home, env, []*os.File{socket}
	checked, err := check.CombinedOutput()
	composedCapture(t, "v87-earlier-binary-config-check.log", string(checked), secrets...)
	if err != nil {
		t.Fatalf("the released v28.13.1 refused the boot's legion.yaml: %v; see v87-earlier-binary-config-check.log", err)
	}

	before := v87ClaimProcesses(t, db.pausedDaemon, db.project)
	logs := &syncBuffer{}
	start := exec.Command(legion, "start", "--config", configFile)
	start.Dir, start.Env, start.ExtraFiles = home, env, []*os.File{socket}
	start.Stdout, start.Stderr = logs, logs
	if err := start.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = start.Wait(); close(exited) }()
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			stopLegion(t, start, exited)
			kill := exec.Command(tmuxPath, "-L", "legion-"+strings.ToLower(cfg.Project), "kill-server")
			kill.Env = append(fixtureenv.Isolated(home), "TMUX_TMPDIR="+cfg.StateDir)
			_ = kill.Run()
			composedCapture(t, "v87-earlier-binary-boot.log", logs.String(), secrets...)
		}
	}
	t.Cleanup(stop)
	proc := fmt.Sprintf("/proc/%d/exe", start.Process.Pid)
	if running := v87FileDigest(t, proc); running != digest {
		t.Fatalf("the booted process runs an executable of sha256 %s, not the released %s", running, digest)
	}
	d := &daemon{t: t, cfg: cfg, base: cfg.DaemonURL, client: &http.Client{Timeout: 10 * time.Second}}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	var health api.Health
	served := testwait.Holds(2*time.Minute, 200*time.Millisecond, func() bool {
		select {
		case <-exited:
			return true
		default:
		}
		resp, err := d.client.Get(cfg.DaemonURL + "/healthz")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&health) == nil && health.Project == project
	})
	select {
	case <-exited:
		stop()
		t.Fatal("the released v28.13.1 daemon exited before it served the paused copy; see v87-earlier-binary-boot.log")
	default:
	}
	if !served || health.Status != "ok" {
		stop()
		t.Fatalf("the released v28.13.1 daemon did not serve project %s within 2m (health %+v); see v87-earlier-binary-boot.log", project, health)
	}
	// The paused project's claims stay as they stand: the watch reads the tmux server's panes, each
	// claim's recorded process and each pane command the stand-in ran, for the whole window, and
	// any change is a launch.
	var launches []string
	// Holds answers whether a launch showed within the window; none showing in the whole window is
	// the paused boot's pass.
	if !testwait.Holds(v87EarlierBootWatch, 500*time.Millisecond, func() bool {
		launches = v87EarlierLaunches(t, tmuxPath, home, cfg, before, v87ClaimProcesses(t, db.pausedDaemon, db.project))
		if ran, err := os.ReadFile(launched); err == nil && len(bytes.TrimSpace(ran)) != 0 {
			launches = append(launches, strings.Split(strings.TrimSpace(string(ran)), "\n")...)
		}
		return len(launches) != 0
	}) {
		launches = []string{}
	}
	status, state := d.request(http.MethodGet, "/legion/v1/state", nil, true)
	composedCapture(t, "v87-earlier-binary-state.json", map[string]any{"status": status, "state": json.RawMessage(v87JSONOrString(state))}, secrets...)
	var loaded struct {
		Issues map[string]json.RawMessage `json:"issues"`
	}
	if status != http.StatusOK || json.Unmarshal(state, &loaded) != nil {
		stop()
		t.Fatalf("the released v28.13.1 daemon's state read answered HTTP %d; see v87-earlier-binary-state.json", status)
	}
	for _, old := range db.issues {
		if _, ok := loaded.Issues[old.Issue]; !ok {
			stop()
			t.Fatalf("the released v28.13.1 daemon after the ways back did not load %s", old.Issue)
		}
	}
	stop()
	boot := v87EarlierBoot{Version: version, BinarySHA256: digest, Launches: launches}
	if err := v87PausedProject(t, db, &boot); err != nil {
		t.Fatalf("the released v28.13.1 daemon did not keep the original project paused: %v", err)
	}
	composedCapture(t, "v87-earlier-boot-launches.json", boot)
	if len(launches) != 0 {
		t.Fatalf("the released v28.13.1 daemon launched during the retained project pause: %v", launches)
	}
	return boot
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

// extractV28Release takes the release's legion out of the staged asset into work, after checking
// the asset's and the executable's published digests, and answers its path and digest.
func extractV28Release(t *testing.T, work string) (string, string) {
	t.Helper()
	asset := os.Getenv(v28ReleaseArchiveEnv)
	if !filepath.IsAbs(asset) {
		t.Fatalf("%s must name %s's legion-linux-amd64.tar.gz by its absolute path", v28ReleaseArchiveEnv, v28ReleaseTag)
	}
	body, err := os.ReadFile(asset)
	if err != nil {
		t.Fatalf("read %s's asset: %v", v28ReleaseTag, err)
	}
	if sum := sha256.Sum256(body); hex.EncodeToString(sum[:]) != v28ReleaseArchiveSHA256 {
		t.Fatalf("%s's legion-linux-amd64.tar.gz has sha256 %x, want the published %s", v28ReleaseTag, sum, v28ReleaseArchiveSHA256)
	}
	unzipped, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	archive := tar.NewReader(unzipped)
	path := filepath.Join(work, "release", "legion")
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			t.Fatalf("%s's asset holds no legion-linux-amd64/legion", v28ReleaseTag)
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Name != "legion-linux-amd64/legion" || header.Typeflag != tar.TypeReg {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(out, archive); err != nil {
			_ = out.Close()
			t.Fatal(err)
		}
		if err := out.Close(); err != nil {
			t.Fatal(err)
		}
		break
	}
	if digest := v87FileDigest(t, path); digest != v28ReleaseBinarySHA256 {
		t.Fatalf("%s's legion has sha256 %s, want %s", v28ReleaseTag, digest, v28ReleaseBinarySHA256)
	}
	return path, v28ReleaseBinarySHA256
}

func v87FileDigest(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	defer file.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		t.Fatalf("digest %s: %v", path, err)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// v87ClaimProcesses is each claim of project by its token, with its state and its recorded process.
func v87ClaimProcesses(t *testing.T, dsn, project string) map[string]string {
	t.Helper()
	conn, err := connectV87Database(t, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	rows, err := conn.Query(t.Context(), `select token, coalesce(locator::text, '') from claims where lower(project) = lower($1)`, project)
	if err != nil {
		t.Fatalf("read the paused copy's claims: %v", err)
	}
	defer rows.Close()
	processes := map[string]string{}
	for rows.Next() {
		var token, locator string
		if err := rows.Scan(&token, &locator); err != nil {
			t.Fatal(err)
		}
		processes[token] = locator
	}
	if err := rows.Err(); err != nil || len(processes) == 0 {
		t.Fatalf("the paused copy holds no claim to watch: %v", err)
	}
	return processes
}

// v87EarlierLaunches is each launch the released daemon made since before: a claim that records a
// process it did not record before (a cleared process is a probe's finding, not a launch), and each
// pane of the daemon's tmux server.
func v87EarlierLaunches(t *testing.T, tmuxPath, home string, cfg config.Config, before, now map[string]string) []string {
	t.Helper()
	var launches []string
	for _, token := range slices.Sorted(maps.Keys(now)) {
		if process := now[token]; process != "" && process != before[token] {
			launches = append(launches, "claim "+token+" process "+process)
		}
	}
	panes := exec.Command(tmuxPath, "-L", "legion-"+strings.ToLower(cfg.Project), "list-panes", "-a", "-F", "#{pane_id} #{pane_start_command}")
	panes.Env = append(fixtureenv.Isolated(home), "TMUX_TMPDIR="+cfg.StateDir)
	if out, err := panes.Output(); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if line != "" {
				launches = append(launches, "pane "+line)
			}
		}
	}
	return launches
}

// v87PausedProject reads the paused copy's open controller pause into boot and fails unless it is
// the earlier controller's original one.
func v87PausedProject(t *testing.T, db earlyV87Databases, boot *v87EarlierBoot) error {
	t.Helper()
	conn, err := connectV87Database(t, db.pausedDaemon, "")
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if err := conn.QueryRow(t.Context(), `select id, by_session from project_pauses
		where project = $1 and ended_at is null and by_kind = 'controller'`, db.project).Scan(&boot.Pause, &boot.Session); err != nil {
		return err
	}
	if boot.Pause != db.pause || boot.Session != db.pauseSession {
		return fmt.Errorf("open pause %d by %s, want %d by %s", boot.Pause, boot.Session, db.pause, db.pauseSession)
	}
	return nil
}

// v87JSONOrString is body where it is JSON, else body as a JSON string.
func v87JSONOrString(body []byte) []byte {
	if json.Valid(body) {
		return body
	}
	quoted, _ := json.Marshal(string(body))
	return quoted
}
