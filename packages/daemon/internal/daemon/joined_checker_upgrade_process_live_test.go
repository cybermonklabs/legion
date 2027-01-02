//go:build e2e && linux

package daemon

import (
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	installedJoinedACommit = "ceeda70da5f8dcc88578b69a9d0ae689110b6314"
	installedJoinedATree   = "c862c03f34d459258f75501d6ba45651f127ac51"
)

type installedJoinedBuild struct {
	Commit   string `json:"commit"`
	Tree     string `json:"tree"`
	Stamp    string `json:"stamp"`
	dir      string
	contract int
	entries  []string
}

func loadInstalledJoinedBuild(t *testing.T, side, commit, tree string) installedJoinedBuild {
	t.Helper()
	if len(commit) != 40 || len(tree) != 40 {
		t.Fatalf("build %s needs independently declared full commit and tree identities", side)
	}
	name := "LEGION_TEST_JOINED_UPGRADE_" + side
	dir := os.Getenv(name)
	if dir == "" {
		t.Fatalf("installed joined checker requires %s", name)
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(os.Getenv("TEST_SRCDIR"), dir)
	}
	manifest, err := os.ReadFile(filepath.Join(dir, "writer.json"))
	if err != nil {
		t.Fatal(err)
	}
	build := installedJoinedBuild{dir: dir}
	if err := json.Unmarshal(manifest, &build); err != nil {
		t.Fatal(err)
	}
	if build.Commit != commit || build.Tree != tree || build.Stamp == "" {
		t.Fatalf("build %s manifest names commit %s tree %s, want %s tree %s and a contract stamp", side, build.Commit, build.Tree, commit, tree)
	}
	for _, name := range []string{"legion", "legiond", "dispatch"} {
		path := build.binary(name)
		verifyInstalledJoinedTree(t, path, tree)
		if name == "dispatch" {
			continue
		}
		version := twoTreeCommandOutput(t, path, "version")
		first, _, _ := strings.Cut(version, "\n")
		if !strings.HasSuffix(first, " commit "+commit) {
			t.Fatalf("build %s %s reports %q, want commit %s", side, name, first, commit)
		}
		lines := strings.Split(strings.TrimSpace(twoTreeCommandOutput(t, path, "version", "--contracts")), "\n")
		contract, err := strconv.Atoi(strings.TrimPrefix(lines[0], "contract "))
		if err != nil || contract == 0 || len(lines) < 3 || lines[1] != "order stamped" {
			t.Fatalf("build %s %s did not report a stamped daemon API order", side, name)
		}
		if build.contract == 0 {
			build.contract, build.entries = contract, lines[2:]
		} else if build.contract != contract || strings.Join(build.entries, "\n") != strings.Join(lines[2:], "\n") {
			t.Fatalf("build %s CLI and daemon use different daemon API orders", side)
		}
	}
	t.Logf("build %s commit=%s tree=%s contract=%d entries=%d", side, build.Commit, build.Tree, build.contract, len(build.entries))
	return build
}

func (b installedJoinedBuild) binary(name string) string {
	return filepath.Join(b.dir, name)
}

func verifyInstalledJoinedTree(t *testing.T, path, tree string) {
	t.Helper()
	binary, err := elf.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer binary.Close()
	section := binary.Section(".note.gnu.build-id")
	if section == nil {
		t.Fatalf("%s has no ELF build identity", path)
	}
	note, err := section.Data()
	if err != nil {
		t.Fatal(err)
	}
	order := binary.ByteOrder
	if len(note) < 36 || order.Uint32(note[:4]) != 4 || order.Uint32(note[4:8]) != 20 || order.Uint32(note[8:12]) != 3 || string(note[12:16]) != "GNU\x00" {
		t.Fatalf("%s has no 20-byte Git tree in its ELF build identity", path)
	}
	if actual := hex.EncodeToString(note[16:36]); actual != tree {
		t.Fatalf("installed %s has tree %s, want %s", path, actual, tree)
	}
}

type installedJoinedProfile struct {
	name, omp, dispatch string
}

func (d *installedJoinedDaemon) installProfile(build installedJoinedBuild) installedJoinedProfile {
	t := d.t
	t.Helper()
	if p, ok := d.profiles[build.Commit]; ok {
		return p
	}
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatal(err)
	}
	omp := os.Getenv("LEGION_TEST_OMP")
	if omp == "" || !filepath.IsAbs(omp) {
		t.Fatal("the installed proof needs the pinned Oh My Pi executable")
	}
	work := t.TempDir()
	p := installedJoinedProfile{name: "joined-" + build.Commit[:12], omp: filepath.Join(work, "omp"),
		dispatch: filepath.Join(work, "dispatch")}
	makeProofHome(t, d.home, omp)
	for _, plugin := range []string{"pi-envoy", "pi-legion"} {
		if err := untarStripped(filepath.Join(build.dir, plugin+".tgz"), filepath.Join(work, plugin)); err != nil {
			t.Fatalf("unpack %s for worker image %s: %v", plugin, build.Commit, err)
		}
	}
	agent := filepath.Join(d.home, ".omp", "profiles", p.name, "agent")
	if err := os.MkdirAll(agent, 0700); err != nil {
		t.Fatal(err)
	}
	provider := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(provider.Close)
	writeProofFile(t, filepath.Join(agent, "models.yml"), roleProfileModels(provider.URL))
	writeProofFile(t, filepath.Join(agent, "config.yml"), roleProfileOverlay(roleProfileModel)+"startup:\n  setupWizard: false\n")
	launcher := "#!/bin/sh\nfor arg in \"$@\"; do\n  if [ \"$arg\" = rpc ]; then\n    exec env LEGION_JOINED_CHECKER_PLUGIN_CONTRACT=" +
		strconv.Itoa(build.contract) + " " + shellQuote(d.wrapper) + " \"$@\"\n  fi\ndone\nexec " + shellQuote(omp) + " \"$@\"\n"
	if err := execfile.Write(p.omp, []byte(launcher), 0700); err != nil {
		t.Fatal(err)
	}
	dispatchEntry := filepath.Join(work, "pi-envoy", "dist", "dispatch.js")
	if _, err := os.Stat(dispatchEntry); err != nil {
		t.Fatalf("the earlier plugin archive must contain its Dispatch CLI: %v", err)
	}
	command := "#!/bin/sh\nexec " + shellQuote(bun) + " " + shellQuote(dispatchEntry) + " \"$@\"\n"
	if err := execfile.Write(p.dispatch, []byte(command), 0700); err != nil {
		t.Fatal(err)
	}
	d.profiles[build.Commit] = p
	return p
}

type installedJoinedDaemon struct {
	t                     *testing.T
	cfg                   config.Config
	socket                *os.File
	streamReservation     net.Listener
	sandbox               *installedJoinedSandbox
	home, path, proxy, ca string
	wrapper               string
	environment           []string
	process               *exec.Cmd
	exited                chan struct{}
	exit                  error
	current               installedJoinedBuild
	logs                  *syncBuffer
	api                   *daemon
	profiles              map[string]installedJoinedProfile
}

func newInstalledJoinedDaemon(t *testing.T, cfg config.Config, host, home, proxy, ca, wrapper string, env []string) *installedJoinedDaemon {
	t.Helper()
	socket, port, err := takeSocket(net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	streamReservation, err := net.Listen("tcp4", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = streamReservation.Close() })
	cfg.Bind, cfg.Port = host, port
	cfg.DaemonURL = "http://" + net.JoinHostPort(host, strconv.Itoa(port))
	cfg.WorkerStreamPort = streamReservation.Addr().(*net.TCPAddr).Port
	cfg.Runtime = config.Runtime{Name: "kubernetes"}
	return &installedJoinedDaemon{t: t, cfg: cfg, home: home, proxy: proxy, ca: ca, wrapper: wrapper,
		path: filepath.Join(t.TempDir(), "legion.json"), socket: socket, environment: env,
		streamReservation: streamReservation, profiles: make(map[string]installedJoinedProfile)}
}

func (d *installedJoinedDaemon) boot(build installedJoinedBuild) *daemon {
	t := d.t
	t.Helper()
	if d.process != nil {
		select {
		case <-d.exited:
		default:
			t.Fatalf("A and B overlap: starting %s while PID %d of %s can still serve %s", build.Commit, d.process.Process.Pid, d.current.Commit, d.cfg.Project)
		}
	}
	profile := d.installProfile(build)
	d.sandbox.useImage(build, profile.omp)
	if err := syscall.Listen(int(d.socket.Fd()), syscall.SOMAXCONN); err != nil {
		t.Fatalf("listen on the daemon's retained address: %v", err)
	}
	app := func(role string) map[string]string {
		token := fmt.Sprintf(`{"installations":{"example-org":{"installation_id":1,"token":"ghs_%s_fixture","expires_at":%q}}}`, role, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		id := "1"
		if role == "review" {
			id = "2"
		}
		return map[string]string{"app_id": id, "token_command": "printf '%s\\n' " + shellQuote(token)}
	}
	value := map[string]any{
		"project": d.cfg.Project, "bind": d.cfg.Bind, "port": d.cfg.Port, "daemon_url": d.cfg.DaemonURL,
		"postgres_dsn": d.cfg.PostgresDSN, "state_dir": d.cfg.StateDir, "operator_token_file": d.cfg.OperatorTokenFile,
		"dispatch_url": d.cfg.DispatchURL, "dispatch_token_broker": true,
		"envoy_url": d.cfg.EnvoyURL, "nats_urls": d.cfg.NatsURLs, "admission_cap": d.cfg.AdmissionCap,
		"worker_wakes_per_minute": 0, "projects": map[string]any{d.cfg.Project: map[string]any{}},
		"worker_stream_port": d.cfg.WorkerStreamPort, "runtime": d.sandbox.runtime(),
		"github_apps": map[string]any{"implement": app("implement"), "review": app("review")},
	}
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.path, body, 0600); err != nil {
		t.Fatal(err)
	}
	environ := archivedDaemonEnv(d.home, d.cfg.StateDir, "", build.binary("legion"), profile.omp, d.proxy, d.ca)
	environ = append(environ, d.environment...)
	cmd := exec.Command(build.binary("legiond"), "start", "--config", d.path)
	environ = append(environ, "OMP_PROFILE="+profile.name, "LEGION_OMP_PATH="+profile.omp,
		"NO_PROXY=127.0.0.0/8,localhost,::1,"+d.cfg.Bind)
	cmd.Dir, cmd.Env, cmd.ExtraFiles = d.home, environ, []*os.File{d.socket}
	logs := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = logs, logs
	if d.streamReservation != nil {
		if err := d.streamReservation.Close(); err != nil {
			t.Fatal(err)
		}
		d.streamReservation = nil
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	d.process, d.exited, d.logs, d.current = cmd, exited, logs, build
	go func() {
		d.exit = cmd.Wait()
		close(exited)
	}()
	pid := cmd.Process.Pid
	verifyInstalledJoinedTree(t, fmt.Sprintf("/proc/%d/exe", pid), build.Tree)
	client := &http.Client{Timeout: 5 * time.Second}
	if !testwait.Holds(60*time.Second, testwait.Poll, func() bool {
		select {
		case <-exited:
			t.Fatalf("installed daemon %s exited: %v\n%s", build.Commit, d.exit, logs.String())
		default:
		}
		response, err := client.Get(d.cfg.DaemonURL + "/healthz")
		if err != nil {
			return false
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return false
		}
		var health api.Health
		project, err := claim.ProjectToken(d.cfg.Project)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.NewDecoder(response.Body).Decode(&health); err != nil || health.Project != project || health.Status != "ok" || response.Header.Get("Legion-Daemon-Contract") != strconv.Itoa(build.contract) {
			t.Fatalf("installed daemon %s health=%+v contract=%q (%v)", build.Commit, health, response.Header.Get("Legion-Daemon-Contract"), err)
		}
		return true
	}) {
		t.Fatalf("installed daemon %s did not serve project %s:\n%s", build.Commit, d.cfg.Project, logs.String())
	}
	t.Logf("daemon serving project=%s pid=%d commit=%s tree=%s", d.cfg.Project, pid, build.Commit, build.Tree)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("installed daemon %s log:\n%s", build.Commit, logs.String())
		}
	})
	d.api = &daemon{t: t, cfg: d.cfg, base: d.cfg.DaemonURL, client: client}
	return d.api
}

func (d *installedJoinedDaemon) stop() {
	d.t.Helper()
	if d.process == nil {
		return
	}
	stopLegion(d.t, d.process, d.exited)
	if d.exit != nil {
		d.t.Errorf("installed daemon %s PID %d did not exit cleanly: %v", d.current.Commit, d.process.Process.Pid, d.exit)
	}
	d.t.Logf("daemon stopped project=%s pid=%d commit=%s", d.cfg.Project, d.process.Process.Pid, d.current.Commit)
	d.process = nil
}

func (d *installedJoinedDaemon) replace(build installedJoinedBuild) *daemon {
	d.t.Helper()
	d.stop()
	return d.boot(build)
}
