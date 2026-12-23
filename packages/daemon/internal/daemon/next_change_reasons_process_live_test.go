//go:build e2e

// This driver judges only a supplied normal legion process, never the in-process run helper.
// scripts/e2e/next-change-reasons.sh checks external prerequisites and passes inputs to this driver.
package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/hosttool"
	envoytestwait "github.com/sjawhar/envoy/testwait"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var reasonCases = []string{"decisive", "persistent", "repeated-result", "resolved", "own-PR", "accepted"}

type reasonRun struct {
	t        *testing.T
	root     string
	shared   string
	evidence string
	expect   string
	contract int
	version  string
	// python is the python3 the wrapper and each keeper run (hosttool.Path).
	python string

	// localEnded is the local wrapper's reasonProcess ended. It is nil in image mode, whose
	// wrapper runs in another container.
	localEnded func() error
}

//nolint:paralleltest // each case exclusively takes and empties the external testnats broker.
func TestANewCheckJoinsTheSameChangeProcessLive(t *testing.T) {
	if os.Getenv("NEXT_CHANGE_REASONS_EXTERNAL") != "1" {
		t.Skip("run scripts/e2e/next-change-reasons.sh in an isolated external Job")
	}
	r := &reasonRun{t: t, root: liveCLICheckout(t), expect: os.Getenv("NEXT_CHANGE_REASONS_EXPECT"), evidence: os.Getenv("NEXT_CHANGE_REASONS_EVIDENCE")}
	if r.expect != "joined" && r.expect != "missed" {
		t.Fatal("NEXT_CHANGE_REASONS_EXPECT must be joined or missed")
	}
	if !filepath.IsAbs(r.evidence) {
		t.Fatal("NEXT_CHANGE_REASONS_EVIDENCE must be an absolute directory")
	}
	selected := strings.Split(os.Getenv("NEXT_CHANGE_REASONS_CASES"), ",")
	if len(selected) == 1 && selected[0] == "all" {
		selected = reasonCases
	}
	seen := map[string]bool{}
	for _, name := range selected {
		valid := false
		for _, allowed := range reasonCases {
			valid = valid || name == allowed
		}
		if !valid || seen[name] {
			t.Fatalf("unknown or repeated case %q", name)
		}
		seen[name] = true
	}
	if len(seen) == 0 {
		t.Fatal("no replay cases selected")
	}
	python, err := hosttool.Path("python3")
	if err != nil {
		t.Fatal(err)
	}
	r.python = python
	r.startWrapper()
	for _, name := range selected {
		if !t.Run(name, func(t *testing.T) { newReasonFixture(t, r, name).exercise() }) {
			break
		}
	}
}

func reasonWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".tmp", data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		t.Fatal(err)
	}
}

func reasonJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	reasonWrite(t, path, append(data, '\n'))
}

func reasonCopy(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	reasonWrite(t, to, data)
}

// Every process is stopped and waited by its exact exec.Cmd. No process-group sweep runs.
// ended answers nil while the process runs and, once it has exited, an error that names it and
// its cmd.Wait result, so a reasonOutput wait for its missing or empty file ends at that exit.
func reasonProcess(t *testing.T, cmd *exec.Cmd, output io.Writer) (stop func(), ended func() error) {
	t.Helper()
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var waited error
	go func() { waited = cmd.Wait(); close(done) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			select {
			case <-done:
				return
			default:
			}
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(30 * time.Second):
				_ = cmd.Process.Kill()
				<-done
				t.Errorf("owned process %d required SIGKILL", cmd.Process.Pid)
			}
		})
	}
	ended = func() error {
		select {
		case <-done:
		default:
			return nil
		}
		shown := fmt.Sprintf("owned process %d (%s)", cmd.Process.Pid, strings.Join(cmd.Args, " "))
		if waited == nil {
			return fmt.Errorf("%s exited with status 0", shown)
		}
		return fmt.Errorf("%s exited: %w", shown, waited)
	}
	t.Cleanup(stop)
	return stop, ended
}

// reasonOutput waits for the first non-empty contents of path. ended is nil when this test
// process writes path itself. For another writer, ended answers nil while that writer may still
// write path, and otherwise why it cannot. If path is missing or empty, the wait then fails at
// once with that reason, not when testwait.Eventually gives up. ended is asked before path is
// read, so a readable non-empty file still passes even if its writer has ended.
func reasonOutput(t *testing.T, path string, ended func() error) []byte {
	t.Helper()
	var data []byte
	testwait.Eventually(t, "readable fixture file "+path, func() bool {
		var gone error
		if ended != nil {
			gone = ended()
		}
		var err error
		data, err = os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err == nil && len(data) > 0 {
			return true
		}
		if gone != nil {
			t.Fatalf("%s was not written, and nothing can write it now: %v", path, gone)
		}
		return false
	})
	return data
}

// wrapperEnded reports wrapper-failed or the local wrapper's exit to reasonOutput waits for
// ordinary output files in either mode. A readable non-empty file still passes that wait.
// The separate stopped handshake waits up to 40 seconds: a wrapper whose stop failed may
// leave its daemon running, and only a case's stopped acknowledges the stop.
func (r *reasonRun) wrapperEnded() error {
	// Asked before the marker is read: a local wrapper publishes its failure before it exits.
	var exited error
	if r.localEnded != nil {
		exited = r.localEnded()
	}
	reason, err := os.ReadFile(filepath.Join(r.shared, "wrapper-failed"))
	if err == nil {
		return fmt.Errorf("the wrapper failed: %s", strings.TrimSpace(string(reason)))
	}
	if !os.IsNotExist(err) {
		return err
	}
	return exited
}

func (r *reasonRun) startWrapper() {
	t := r.t
	binary, external := os.Getenv("NEXT_CHANGE_REASONS_DAEMON_BIN"), os.Getenv("NEXT_CHANGE_REASONS_EXTERNAL_DAEMON_DIR")
	if (binary == "") == (external == "") {
		t.Fatal("supply exactly one daemon binary or external daemon directory")
	}
	r.shared = external
	if r.shared == "" {
		var err error
		r.shared, err = os.MkdirTemp("", "ncr-")
		if err != nil {
			t.Fatal(err)
		}
		deferOnEnd := r.shared
		t.Cleanup(func() {
			if err := os.RemoveAll(deferOnEnd); err != nil {
				t.Error(err)
			}
		})
	}
	if !filepath.IsAbs(r.shared) {
		t.Fatal("external daemon directory must be absolute")
	}
	if err := os.MkdirAll(r.shared, 0700); err != nil {
		t.Fatal(err)
	}
	// This cleanup runs after every case's stop/stopped handshake and before removing local files.
	t.Cleanup(func() { reasonWrite(t, filepath.Join(r.shared, "finished"), []byte("finished\n")) })
	if binary != "" {
		if !filepath.IsAbs(binary) {
			t.Fatal("daemon binary must be absolute")
		}
		info, err := os.Stat(binary)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			t.Fatalf("unreadable or non-executable daemon binary %s: %v", binary, err)
		}
		// The wrapper and the daemon it starts run tmux by name under the case's own HOME, where a
		// mise shim of tmux exits before tmux starts.
		tmuxLinkDir, _ := hosttool.LinkDir(t, "tmux")
		wrapper := filepath.Join(r.root, "scripts/e2e/lib/next-change-reasons-image.py")
		cmd := exec.Command(r.python, wrapper, "--fixture-dir", r.shared, "--daemon-bin", binary)
		cmd.Dir = r.shared
		cmd.Env = []string{"PATH=" + tmuxLinkDir + string(os.PathListSeparator) + os.Getenv("PATH")}
		stop, ended := reasonProcess(t, cmd, evidenceFile(t, filepath.Join(r.evidence, "wrapper.log")))
		r.localEnded = ended
		// Request normal wrapper exit before its forced-stop fallback runs. A wrapper that has
		// already ended cannot acknowledge it, so the wait ends there and names that exit.
		t.Cleanup(func() {
			reasonWrite(t, filepath.Join(r.shared, "finished"), []byte("finished\n"))
			acknowledged := func() bool { _, err := os.Stat(filepath.Join(r.shared, "wrapper-stopped")); return err == nil }
			envoytestwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { return acknowledged() || ended() != nil })
			if !acknowledged() {
				if why := ended(); why != nil {
					t.Errorf("local wrapper did not acknowledge finished: %v", why)
				} else {
					t.Error("local wrapper did not acknowledge finished")
				}
			}
			stop()
		})
	}
	reasonOutput(t, filepath.Join(r.shared, "preflight-ready"), r.wrapperEnded)
	contracts := reasonOutput(t, filepath.Join(r.shared, "contracts.txt"), r.wrapperEnded)
	fields := strings.Fields(strings.SplitN(string(contracts), "\n", 2)[0])
	if len(fields) != 2 || fields[0] != "contract" {
		t.Fatalf("unexpected binary contract output %q", contracts)
	}
	var err error
	r.contract, err = strconv.Atoi(fields[1])
	if err != nil || r.contract < 1 {
		t.Fatalf("invalid binary contract %q", contracts)
	}
	r.version = string(reasonOutput(t, filepath.Join(r.shared, "version.txt"), r.wrapperEnded))
	reasonWrite(t, filepath.Join(r.evidence, "version.txt"), []byte(r.version))
	reasonCopy(t, filepath.Join(r.shared, "daemon-tools.txt"), filepath.Join(r.evidence, "daemon-tools.txt"))
	reasonWrite(t, filepath.Join(r.evidence, "contracts.txt"), contracts)
}

func (f *reasonFixture) startDaemon() {
	t, r := f.t, f.run
	caseDir := filepath.Join(r.shared, f.name)
	f.dir = caseDir
	if len(filepath.Join(caseDir, "state", streamSocket)) >= 104 {
		t.Fatalf("shared fixture path is too long for worker-stream.sock: %s", caseDir)
	}
	if err := os.Mkdir(caseDir, 0700); err != nil {
		t.Fatal(err)
	}
	reasonCopy(t, filepath.Join(r.root, "scripts/e2e/lib/held-port.py"), filepath.Join(caseDir, "held-port.py"))
	keeper := exec.Command(r.python, filepath.Join(caseDir, "held-port.py"), "keep", "--port-file", filepath.Join(caseDir, "daemon.port"), "--socket", filepath.Join(caseDir, "daemon.sock"))
	keeper.Dir = caseDir
	keeper.Env = []string{"PATH=" + os.Getenv("PATH")}
	stopKeeper, keeperEnded := reasonProcess(t, keeper, evidenceFile(t, filepath.Join(f.evidence, "keeper.log")))
	port, err := strconv.Atoi(strings.TrimSpace(string(reasonOutput(t, filepath.Join(caseDir, "daemon.port"), keeperEnded))))
	if err != nil || port < 1 {
		t.Fatalf("invalid held API port: %v", err)
	}
	f.base = fmt.Sprintf("http://127.0.0.1:%d", port)
	proxy, ca := f.githubTLS(caseDir)
	home := filepath.Join(caseDir, "home")
	for _, pkg := range []string{"pi-legion", "pi-envoy"} {
		path := filepath.Join(home, ".omp/plugins/node_modules/@sjawhar", pkg)
		if err := os.MkdirAll(filepath.Join(path, "dist"), 0700); err != nil {
			t.Fatal(err)
		}
		reasonJSON(t, filepath.Join(path, "package.json"), map[string]any{"name": "@sjawhar/" + pkg, "version": "1.0.0", "legion": map[string]int{"daemonApiVersion": r.contract}})
	}
	omp := filepath.Join(caseDir, "omp")
	if err := execfile.Write(omp, []byte(`#!/bin/sh
if [ "$1" = models ]; then
  printf '%s\n' LEGION_PLUGIN_LOADED=yes "LEGION_PLUGIN_LOADED_FROM=file://$HOME/.omp/plugins/node_modules/@sjawhar/pi-legion/dist/legion.js" LEGION_PLUGIN_ENVOY_INTERFACE=1 LEGION_ENVOY_INTERFACE=1 "LEGION_ENVOY_LOADED_FROM=file://$HOME/.omp/plugins/node_modules/@sjawhar/pi-envoy/dist/envoy.js" LEGION_PROMPT_AGENTS=resolved LEGION_AGENT_MODELS=resolved LEGION_PROMPT_SKILLS=resolved >&2
  exit 0
fi
# The boot's model-fallback read (capabilities.ReadModelFallback), in Oh My Pi's answer shape.
if [ "$#" -eq 4 ] && [ "$1" = config ] && [ "$2" = get ] && [ "$3" = retry.modelFallback ] && [ "$4" = --json ]; then
  printf '%s\n' '{"key":"retry.modelFallback","value":false,"type":"boolean"}'
  exit 0
fi
# The boot gate's reads of Oh My Pi (capabilities.ReadOmpSessionFlags, ReadOmpVersion): its help
# defines the --resume-in-cwd that every pane resume carries.
if [ "$#" -eq 1 ] && [ "$1" = --help ]; then
  printf 'omp v18.18.6\n\nFLAGS\n      --resume-in-cwd       Resume in the current working directory\n'
  exit 0
fi
if [ "$#" -eq 1 ] && [ "$1" = --version ]; then
  printf 'omp/18.18.6\n'
  exit 0
fi
{ printf 'unexpected omp invocation, argv:'; printf ' [%s]' "$@"; printf '\n'; } >> "$HOME/agent-launch-refused"
exit 97
`), 0700); err != nil {
		t.Fatal(err)
	}
	reasonWrite(t, filepath.Join(caseDir, "operator-token"), []byte("next-change-operator\n"))
	// The panes' bearer: the daemon's own calls present the token it trades at the package's broker
	// (sharedScratchBroker), whose identity file it reads from the shared case directory.
	reasonWrite(t, filepath.Join(caseDir, "dispatch-token"), []byte(f.scratch.token+"\n"))
	reasonWrite(t, filepath.Join(caseDir, "machine-token"), []byte("next-change-daemon-subject\n"))
	app := func(role string) string {
		body := fmt.Sprintf(`{"installations":{"acme":{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`, role, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		return "printf '%s\\n' " + shellQuote(body)
	}
	cfg := fmt.Sprintf(`project: %s
bind: 127.0.0.1
port: %d
worker_stream_port: %d
daemon_url: %q
controller: operator
runtime: tmux
postgres_dsn: %q
state_dir: %q
operator_token_file: %q
dispatch_url: %q
dispatch_token_file: %q
dispatch_token_broker: true
envoy_url: %q
nats_urls: [%q]
admission_cap: 1
worker_wakes_per_minute: 0
projects: {%s: {production_check: tester}}
omp_invocation: %q
github_apps:
  implement: {app_id: "1", token_command: %q}
  review: {app_id: "2", token_command: %q}
`, f.project, port, 1, f.base, f.dsn, filepath.Join(caseDir, "state"), filepath.Join(caseDir, "operator-token"), f.gate.url, filepath.Join(caseDir, "dispatch-token"), f.listenerURL, f.natsURL, f.project, omp, app("implement"), app("review"))
	if port == 1 {
		t.Fatal("held API port must differ from worker_stream_port")
	}
	reasonWrite(t, filepath.Join(caseDir, "legion.yaml"), []byte(cfg))
	// The tmux runtime uses a Unix worker socket. The positive stream port is configuration only.
	env := map[string]string{"HOME": home, "TMPDIR": caseDir, "XDG_CONFIG_HOME": filepath.Join(home, "config"), "XDG_STATE_HOME": filepath.Join(home, "state"), "XDG_CACHE_HOME": filepath.Join(home, "cache"),
		"LEGION_OMP_PATH": omp, "TMUX_TMPDIR": caseDir, "TMUX": "", "OMP_PROFILE": "", "PI_PROFILE": "", "OMP_SESSION_STORAGE": "jsonl",
		"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null", "JJ_CONFIG": "", "GIT_ALLOW_PROTOCOL": "https:file",
		"HTTPS_PROXY": proxy, "HTTP_PROXY": proxy, "https_proxy": proxy, "NO_PROXY": "127.0.0.0/8,localhost,::1", "SSL_CERT_FILE": ca, "GIT_SSL_CAINFO": ca,
		"AGENT_SECRETS_URL": sharedScratchBroker().url, "AGENT_SECRETS_MACHINE_IDENTITY": "kubernetes", "AGENT_SECRETS_MACHINE_TOKEN_FILE": filepath.Join(caseDir, "machine-token"),
		"NEXT_CHANGE_REASONS_TMUX": "legion-" + strings.ToLower(f.project)}
	reasonJSON(t, filepath.Join(caseDir, "environment.json"), env)
	// Last registered means first cleaned: release gates, stop/wait daemon, then keeper/dependencies.
	var stopped sync.Once
	f.stopDaemon = func() {
		stopped.Do(func() {
			f.gate.cancel()
			// Until the wrapper confirms the stop, nothing here may t.Fatal: that would run the later
			// cleanups, which drop what the daemon may still use. An unconfirmed stop ends the driver.
			err := os.WriteFile(filepath.Join(caseDir, "stop"), []byte("stop\n"), 0600)
			if err != nil || !envoytestwait.Holds(40*time.Second, 20*time.Millisecond, func() bool { _, err := os.Stat(filepath.Join(caseDir, "stopped")); return err == nil }) {
				why := "the wrapper did not acknowledge stopped"
				if err != nil {
					why = "the stop request failed: " + err.Error()
				}
				t.Errorf("%s; %s and the daemon's dependencies must remain until the Job ends", why, caseDir)
				for _, name := range []string{"daemon.log", "argv.json", "started", "exit-status"} {
					data, err := os.ReadFile(filepath.Join(caseDir, name))
					if err == nil {
						err = os.WriteFile(filepath.Join(f.evidence, name), data, 0600)
					}
					if err != nil {
						fmt.Fprintf(os.Stderr, "keep the unconfirmed daemon's %s in the evidence: %v\n", name, err)
					}
				}
				fmt.Fprintf(os.Stderr, "the daemon did not acknowledge stopped; its diagnostics are in %s; aborting without dropping its dependencies\n", f.evidence)
				os.Exit(1)
			}
			status := strings.TrimSpace(string(reasonOutput(t, filepath.Join(caseDir, "exit-status"), r.wrapperEnded)))
			if status != "0" {
				t.Errorf("daemon exit-status = %s", status)
			}
			for _, name := range []string{"daemon.log", "argv.json", "exit-status"} {
				reasonCopy(t, filepath.Join(caseDir, name), filepath.Join(f.evidence, name))
			}
			if refused, err := os.ReadFile(filepath.Join(home, "agent-launch-refused")); err == nil {
				t.Errorf("the daemon attempted an agent launch: %s", refused)
			} else if !os.IsNotExist(err) {
				t.Error(err)
			}
			stopKeeper()
		})
	}
	t.Cleanup(f.stopDaemon)
	reasonWrite(t, filepath.Join(caseDir, "config-ready"), []byte("ready\n"))
	reasonWrite(t, filepath.Join(r.shared, "active-case"), []byte(caseDir+"\n"))
	reasonOutput(t, filepath.Join(caseDir, "started"), r.wrapperEnded)
	var why string
	if !envoytestwait.Holds(90*time.Second, 50*time.Millisecond, func() bool {
		if data, err := os.ReadFile(filepath.Join(caseDir, "stopped")); err == nil {
			t.Fatalf("daemon stopped before readiness: %s", data)
		}
		for _, path := range []string{"/healthz", "/readyz"} {
			resp, err := pollClient.Get(f.base + path)
			if err != nil {
				why = err.Error()
				return false
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				why = path + " HTTP " + resp.Status
				return false
			}
		}
		return true
	}) {
		t.Fatalf("normal daemon did not become ready: %s", why)
	}
	f.gate.arm(t)
	seed := f.save("seed", nil, 0)
	if seed.Issue.Generation != 2 || seed.Issue.TreeGeneration != 1 || seed.Issue.NextChange != 2 || seed.Issue.NextChanges != 1 || !seed.Issue.Merge.Complete() || len(seed.Defects) != 1 || len(seed.Production) != 0 || seed.Endings != 0 {
		t.Fatalf("boot changed the seed before results: %+v", seed)
	}
	for _, raw := range seed.Rows["outbox"] {
		var row record.OutboxRow
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatal(err)
		}
		if row.Kind == record.OutboxKindIssueBranch || row.Kind == record.OutboxKindTaskBranch {
			t.Fatalf("seed has pending branch work: %s", raw)
		}
		if row.Kind == record.OutboxKindSupervise {
			var request record.SuperviseRequest
			if err := json.Unmarshal(row.Payload, &request); err != nil {
				t.Fatal(err)
			}
			if request.Op == "start" {
				t.Fatalf("seed has pending launch work: %s", raw)
			}
		}
	}
	if len(seed.Claims) != 3 {
		t.Fatalf("seed has %d claims, want architect, implementer and tester", len(seed.Claims))
	}
	for _, held := range seed.Claims {
		if held.State != "suspended" || held.SuspendedBy != "operator" || held.Pending != nil {
			t.Fatalf("seed claim is not operator-suspended without pending work: %+v", held)
		}
	}
}
