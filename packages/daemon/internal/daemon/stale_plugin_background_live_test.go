//go:build e2e

// The live proof that an automatic plugin-contract refresh does not replace a worker's process
// while the background work that process reported still runs, that the refresh comes once that
// work ends, that the project controller keeps its immediate refresh, and that an old plugin is
// served its re-registration, its ready and its activity reports while its refresh waits.
// scripts/e2e/stale-plugin-background.sh builds the two daemons (the old side and the fixed side)
// with .github/scripts/release-build-legion.sh, packs and installs each side's two plugins into
// the Oh My Pi profiles `old` and `new`, checks the two contracts, and then builds this driver, or
// takes the one its caller built (STALE_PLUGIN_BACKGROUND_DRIVER), and runs it twice through
// scripts/e2e/lib/live-daemon-proof.sh, which owns each run's nats-server:
// TestStalePluginBackgroundLive, the main run, and TestStalePluginActivityReadFaultLive, the
// failed-read run, whose fixed side carries the fault overlay
// scripts/e2e/lib/stale-plugin-fault-activity-read.go.txt.
//
// Both daemons of a run are external `legion start` processes under the tmux runtime, one after
// the other, over one legion.yaml but for how each side's build presents itself to Dispatch
// (writeConfig), one store, one state directory, one TMUX_TMPDIR and one API socket the driver
// holds from start to end (LEGION_LISTEN_FD, as startBase in delivery_rank_base_live_test.go hands
// its archived binary). Each daemon gets its own
// LEGION_OMP_PATH, a wrapper that runs the real Oh My Pi under that side's profile: the tmux server
// the old daemon forks keeps the old daemon's environment for every later pane, OMP_PROFILE among
// it, so a profile read from the daemon's environment alone would put the fixed daemon's panes on
// the old plugin. The old side's wrapper also holds the Oh My Pi start of claim I until the driver
// creates I's flag, so I's first registration reaches the fixed daemon from the old plugin.
//
// The panes are real Oh My Pi processes. Their model is one scripted stand-in for the workers and
// one for the daemon-launched controller (scriptedStandin, busy_relaunch_live_test.go), whose
// `async` bash calls start the children: each child is `bash -c` that writes its own pid, waits
// for a flag file the driver creates, and then writes a marker that holds its finish time. The
// Envoy listener the daemon and its panes are told is one server, envoyFront
// (live_agent_proof_test.go), routed by path: the daemon's publishes and role reads go to the
// noticeListener, and every call of a pane to paneListenerHandler, which answers a registration
// with the session's own consumer subject, the subject the race's message is published on. The
// Dispatch the daemon is told is the run's liveDispatch board; a pane's own Dispatch call is
// answered 404 and logged to dispatch-pane-requests.log, since the board answers the daemon's
// calls alone. A side on dispatch_token_broker trades its Dispatch token at the package's scratch
// broker, whose answers to that daemon's whoami and controller publication the board gives
// (servedBootCall). GitHub is loopbackGitHub (delivery_rank_base_live_test.go) over a bare
// acme/widgets that holds main and each issue's branch.
//
// The main run ends with the limit case (stale_plugin_background_limit_live_test.go): a hold past
// the run's short `worker_background_hours` tells its owner, once for the hold and once more for a
// waiting task that no telling named, once it has waited past the limit, and the held work goes on.
//
// The proof prints one line `check <name>: pass|fail <detail>` for each check, in the order its
// test calls them, and stops at the first check that fails: a control arm of
// scripts/e2e/stale-plugin-background-controls.sh or of
// scripts/e2e/stale-plugin-background-limit-controls.sh reads which check failed first. A race the
// pacing did not give (race's or race-report's reading after R's dueAt), or a wait on pass lines
// before the limit case that ends past the fixed boot plus the limit (awaitPassesInTime), prints
// `check <name>: void <detail>`, which the script answers with exit 2. Every wait is on a fact — a
// store row, a log line, a file, a field of the daemon's state or of its claim listing, a publish
// the listener took — bounded by the wait's own limit; no sleep decides an order.
//
// Its evidence, in the directory STALE_PLUGIN_BACKGROUND_EVIDENCE_DIR names: checks.txt (each
// check's line), old-daemon.log and fixed-daemon.log (each daemon's JSON log), daemon-lines.jsonl
// (each hold, pass, wake and relaunch line read from them), lifecycle.jsonl (from each child's
// flag on, every 200 ms read of the claim's row and of the processes bound to that child;
// watchLifecycle), rows.jsonl (each claim row a check read that differs from that claim's last
// one there), markers/ (each child's pid file, flag and marker), host-requests.jsonl and host.log
// (the host's request log and its stderr), dispatch-pane-requests.log, and what takeDown keeps
// before it ends the panes (keepDiagnostics): model-requests.jsonl and model-rules.jsonl (every
// request each model stand-in took, and each scripted answer with whether a request took it),
// sessions/ (every Oh My Pi session file of the run) and panes/ (each tmux pane's screen). The
// limit case adds tellings.jsonl (each refresh-held notice the listener took, when the driver first
// read it), pass-waits.jsonl (when each wait on pass lines before it ended), and, where L is
// relaunched before its child ends, limit-child-observations.jsonl and limit-interrupted-work.jsonl.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	staleRefusalCode      = "STALE_PLUGIN_CONTRACT"
	staleGrantRoute       = "/legion/v1/grants"
	staleLaunchFailedLine = "supervise: launch failed"
)

const (
	staleOldLegionEnv     = "STALE_PLUGIN_OLD_LEGION"
	staleFixedLegionEnv   = "STALE_PLUGIN_FIXED_LEGION"
	staleOldContractEnv   = "STALE_PLUGIN_OLD_CONTRACT"
	staleFixedContractEnv = "STALE_PLUGIN_FIXED_CONTRACT"
	staleOmpHomeEnv       = "STALE_PLUGIN_OMP_HOME"
	staleHostBundlesEnv   = "STALE_PLUGIN_HOST_BUNDLES"
	staleEvidenceEnv      = "STALE_PLUGIN_BACKGROUND_EVIDENCE_DIR"
	staleOldMigrationsEnv = "STALE_PLUGIN_OLD_MIGRATIONS"
	staleFaultFileEnv     = "LEGION_E2E_ACTIVITY_READ_FAULT_FILE"
	staleFaultFile        = "activity-read-fails"
)

const (
	staleOldProfile = "old"
	staleNewProfile = "new"
)

const (
	staleWorkerProvider     = "workerpane"
	staleControllerProvider = "controllerpane"
)

const (
	staleOldBootWithin  = 15 * time.Minute
	staleReportWithin   = time.Minute
	staleSweepWithin    = 2 * time.Minute
	staleRelaunchWithin = 2*time.Minute + paneReady
	staleHostWithin     = 2 * time.Minute
	staleHostAliveFor   = 10 * time.Second
	staleNoChildWithin  = 15 * time.Second
	staleDiagnosticText = 4000
)

type staleWorkerSpec struct{ name, child string }

var (
	staleMainWorkers  = []staleWorkerSpec{{"B", "B0"}, {"L", "L0"}, {"W", "W"}, {"R", "R0"}, {"D", "D0"}, {"H", "H1"}, {"I", ""}, {"M", ""}}
	staleFaultWorkers = []staleWorkerSpec{{"B", "B0"}, {"F", "F1"}}
)

type staleWorker struct {
	name     string
	issue    string
	token    claim.Token
	marker   string
	child    *staleChild
	original staleChildIdentity
	served   *heldRequest
}

type staleChild struct {
	name                          string
	pidFile, flagFile, markerFile string
}

type staleDaemon struct {
	cmd    *exec.Cmd
	env    []string
	exited chan struct{}
	err    error
	log    *recordingLog
	file   *os.File
}

type staleBackgroundLive struct {
	liveAgentProof

	root, work, evidence   string
	oldLegion, fixedLegion string
	oldContract            int
	fixedContract          int
	home                   string
	wrappers               map[string]string
	socket                 *os.File
	tmuxDir                string
	configs                map[string]string
	broker                 map[string]bool
	proxyEnv               []string
	faultFile              string

	workers    *scriptedStandin
	controller *scriptedStandin

	byName          map[string]*staleWorker
	order           []*staleWorker
	controllerToken claim.Token
	controllerTask  string
	iFlag           string

	old, fixed          *staleDaemon
	before              map[claim.Token]staleRow
	holdMark, faultMark int
	rDueAt              time.Time
	raceChild           *staleChild
	raceOriginal        staleChildIdentity
	raceHeld            *heldRequest
	f1Marked            time.Time
	f1Watch             *replacement
	rWatch              *replacement
	limitFrom           time.Time
	limitTask           *api.DeliveryView
	laterTask           *api.DeliveryView
	limitChecks         bool
	tellings            []staleTelling
	tellingsRead        int

	current string
	printed bool

	host        *staleHost
	evidenceMu  sync.Mutex
	rowsWritten map[claim.Token]string
}

// TestStalePluginBackgroundLive is the main run: the Oh My Pi and tmux part's twelve checks, from
// boot-hold to initial-registration, the host part's eight, from host-register to no-refusal,
// and the limit case's five, from limit-child-alive to limit-marker.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestStalePluginBackgroundLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newStaleBackgroundLive(t, staleMainWorkers, false)
	r.underTheOldDaemon()
	r.swapDaemons()

	r.step("boot-hold", r.bootHold)
	r.step("controller-relaunch", r.controllerRelaunch)
	r.step("missing-report", r.missingReport)
	r.step("paced-take", r.pacedTake)
	r.step("paced-park", r.pacedPark)
	r.step("race", r.race)
	r.step("race-report", r.raceReport)
	r.step("race-child-alive", r.raceChildAlive)
	r.step("sweep-hold", r.sweepHold)
	r.step("w-refresh-once", func() {
		w := r.byName["W"]
		r.refreshOnce(w, w.child, r.watchLifecycle(w, w.child))
	})
	r.step("r-refresh-once", func() { r.refreshOnce(r.byName["R"], r.raceChild, r.rWatch) })
	r.step("initial-registration", r.initialRegistration)

	r.step("host-register", r.hostRegister)
	r.step("host-activity", r.hostActivity)
	r.step("host-fences", r.hostFences)
	r.step("host-read-record", r.hostReadRecord)
	r.step("host-grant-refused", r.hostGrantRefused)
	r.step("host-refresh-once", r.hostRefreshOnce)
	r.step("host-old-generation", r.hostOldGeneration)
	r.step("no-refusal", r.noRefusal)
	r.host.close(r)

	r.step("limit-child-alive", r.limitChildAlive)
	r.step("limit-told", r.limitTold)
	r.step("limit-told-once", r.limitToldOnce)
	r.step("limit-later-task", r.limitLaterTask)
	r.step("limit-marker", func() {
		l := r.byName["L"]
		r.refreshOnce(l, l.child, r.watchLifecycle(l, l.child))
	})
}

// TestStalePluginActivityReadFaultLive is the failed-read run: one worker F, child F1, and a fixed
// daemon whose machine's activity read fails while the run's fault file exists, the sweep's own
// claim read and every store write untouched.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestStalePluginActivityReadFaultLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newStaleBackgroundLive(t, staleFaultWorkers, true)
	r.underTheOldDaemon()
	r.swapDaemons()

	r.step("fault-boot-hold", r.faultBootHold)
	r.step("read-failed-hold", r.readFailedHold)
	r.step("read-failed-marker", r.readFailedMarker)
	r.step("read-recovered", r.readRecovered)
}

func newStaleBackgroundLive(t *testing.T, specs []staleWorkerSpec, fault bool) *staleBackgroundLive {
	t.Helper()
	omp := os.Getenv(liveOmpPathEnv)
	if omp == "" {
		t.Skipf("%s is unset, so there is no Oh My Pi for a pane to run; scripts/e2e/stale-plugin-background.sh requires it", liveOmpPathEnv)
	}
	need := func(name string) string {
		value := os.Getenv(name)
		if value == "" {
			t.Fatalf("%s is unset; scripts/e2e/stale-plugin-background.sh sets it", name)
		}
		return value
	}
	number := func(name string) int {
		n, err := strconv.Atoi(need(name))
		if err != nil {
			t.Fatalf("%s=%q is no contract number: %v", name, os.Getenv(name), err)
		}
		return n
	}
	proof := newLiveProofWith(t, liveNATSURL(t, "scripts/e2e/stale-plugin-background.sh"), true, false)
	r := &staleBackgroundLive{
		liveAgentProof: liveAgentProof{liveProof: proof, omp: omp},
		root:           proofCheckoutRoot(t),
		work:           t.TempDir(),
		evidence:       need(staleEvidenceEnv),
		oldLegion:      need(staleOldLegionEnv),
		fixedLegion:    need(staleFixedLegionEnv),
		oldContract:    number(staleOldContractEnv),
		fixedContract:  number(staleFixedContractEnv),
		home:           need(staleOmpHomeEnv),
		byName:         map[string]*staleWorker{},
	}
	if r.oldContract == r.fixedContract {
		t.Fatalf("both sides speak contract %d; the script's preflight refuses that", r.oldContract)
	}
	if fault {
		r.faultFile = filepath.Join(r.work, staleFaultFile)
	}
	version, err := exec.Command(omp, "--version").Output()
	if err != nil {
		t.Fatalf("read the Oh My Pi version of %s: %v", omp, err)
	}
	r.note("Oh My Pi %s at %s; old legion %s (contract %d), fixed legion %s (contract %d)",
		strings.TrimSpace(string(version)), omp, r.oldLegion, r.oldContract, r.fixedLegion, r.fixedContract)

	suffix := randomSuffix(t)
	for i, spec := range specs {
		issue := fmt.Sprintf("%s-%d", r.cfg.Project, i+1)
		token, err := claim.NewToken(r.project, issue, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		w := &staleWorker{name: spec.name, issue: issue, token: token, marker: "STALE-" + spec.name + "-" + suffix}
		if spec.child != "" {
			w.child = r.newChild(spec.child)
		}
		r.byName[spec.name] = w
		r.order = append(r.order, w)
	}
	r.controllerToken = claim.ControllerToken(r.project)
	r.controllerTask = "STALE-C-" + suffix
	r.iFlag = filepath.Join(r.work, "i-starts")

	mark := deepWorkerSystemLine(t, r.root)
	r.workers = newScriptedStandin(t, staleWorkerProvider, mark)
	r.controller = newScriptedStandin(t, staleControllerProvider, mark)
	for _, w := range r.order {
		switch {
		case w.child != nil:
			r.workers.callTool(turnHolding(w.marker), "bash", w.child.bashCall())
		case w.name == "M":
			w.served = r.workers.hold(turnHolding(w.marker))
			w.served.let()
		}
	}
	envoy := httptest.NewServer(envoyFront{notices: r.notices})
	t.Cleanup(envoy.Close)
	r.cfg.EnvoyURL = envoy.URL
	dispatch := httptest.NewServer(&staleDispatchFront{board: r.board, log: filepath.Join(r.evidence, "dispatch-pane-requests.log")})
	t.Cleanup(dispatch.Close)
	r.cfg.DispatchURL = dispatch.URL

	r.writeProfiles()
	overlays := r.writeOverlays()
	r.writeWrappers(omp)
	proxy, ca := r.serveGitHub()
	r.proxyEnv = []string{
		"HTTPS_PROXY=" + proxy, "HTTP_PROXY=" + proxy, "ALL_PROXY=", "https_proxy=" + proxy, "http_proxy=", "all_proxy=",
		"NO_PROXY=127.0.0.0/8,localhost,::1", "no_proxy=", "SSL_CERT_FILE=" + ca, "GIT_SSL_CAINFO=" + ca,
	}
	r.holdSocket()
	r.tmuxDir = testtmp.Dir(t, filepath.Join(fmt.Sprintf("tmux-%d", os.Getuid()), "legion-"+strings.ToLower(r.cfg.Project)))
	r.configs, r.broker = map[string]string{}, map[string]bool{}
	for side, legion := range map[string]string{"old": r.oldLegion, "fixed": r.fixedLegion} {
		r.broker[side] = archivedRefusesTheSharedBearer(t, legion)
		r.configs[side] = r.writeConfig(overlays, r.broker[side])
	}
	migrateAsTheOlderSide(t, r.st, need(staleOldMigrationsEnv))
	r.seed()
	t.Cleanup(r.takeDown)
	return r
}

func (r *staleBackgroundLive) newChild(name string) *staleChild {
	dir := filepath.Join(r.evidence, "markers", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	return &staleChild{name: name, pidFile: filepath.Join(dir, "pid"), flagFile: filepath.Join(dir, "flag"), markerFile: filepath.Join(dir, "marker")}
}

func (c *staleChild) command() string {
	marker := shellQuote(c.markerFile)
	script := fmt.Sprintf(`echo $$ > %s; while [ ! -e %s ]; do sleep 0.2; done; date -u +%%Y-%%m-%%dT%%H:%%M:%%S.%%NZ > %s.part && mv %s.part %s; echo CHILD-%s-DONE`,
		shellQuote(c.pidFile), shellQuote(c.flagFile), marker, marker, marker, c.name)
	return "bash -c " + shellQuote(script)
}

func (c *staleChild) bashCall() map[string]any {
	return map[string]any{"command": c.command(), "async": true, "timeout": 0}
}

func (r *staleBackgroundLive) writeProfiles() {
	t := r.t
	var models strings.Builder
	models.WriteString("# Written by packages/daemon/internal/daemon/stale_plugin_background_live_test.go.\nproviders:\n")
	for _, s := range []*scriptedStandin{r.workers, r.controller} {
		fmt.Fprintf(&models, "  %s:\n    baseUrl: %s\n    api: anthropic-messages\n    apiKey: a-literal-key-no-endpoint-checks\n"+
			"    models:\n      - id: %s\n        name: %s\n        contextWindow: 200000\n        maxTokens: 8192\n",
			s.name, s.url, s.name+standinModelID, s.name)
	}
	settings := "# Written by packages/daemon/internal/daemon/stale_plugin_background_live_test.go.\n" +
		"enabledModels:\n  - " + standinModel(staleWorkerProvider) + "\n  - " + standinModel(staleControllerProvider) + "\n" +
		"startup:\n  setupWizard: false\n"
	for _, profile := range []string{staleOldProfile, staleNewProfile} {
		agent := filepath.Join(r.home, ".omp", "profiles", profile, "agent")
		if err := os.MkdirAll(agent, 0o700); err != nil {
			t.Fatalf("make the profile's agent directory %s: %v", agent, err)
		}
		writeProofFile(t, filepath.Join(agent, "models.yml"), models.String())
		writeProofFile(t, filepath.Join(agent, "config.yml"), settings)
	}
}

func (r *staleBackgroundLive) writeOverlays() map[string]string {
	dir := filepath.Join(r.work, "overlays")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	overlays := map[string]string{
		"operator":        filepath.Join(dir, "operator.yml"),
		"operator-models": filepath.Join(dir, "operator-models.yml"),
		"implementer":     filepath.Join(dir, staleWorkerProvider+".yml"),
		"controller":      filepath.Join(dir, staleControllerProvider+".yml"),
	}
	writeProofFile(r.t, overlays["operator"],
		"# The operator's pane overlay (runtime.tmux.pi_config_files), which every pane names first.\nretry:\n  enabled: false\n")
	writeRoleOverlay(r.t, overlays["operator-models"], standinModel(staleWorkerProvider))
	writeRoleOverlay(r.t, overlays["implementer"], standinModel(staleWorkerProvider))
	writeRoleOverlay(r.t, overlays["controller"], standinModel(staleControllerProvider))
	return overlays
}

func (r *staleBackgroundLive) writeWrappers(omp string) {
	r.wrappers = map[string]string{}
	for side, profile := range map[string]string{"old": staleOldProfile, "fixed": staleNewProfile} {
		dir := filepath.Join(r.work, "wrappers", side)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			r.t.Fatal(err)
		}
		hold := ""
		if i, seeded := r.byName["I"]; seeded && side == "old" {
			hold = fmt.Sprintf("if [ \"${LEGION_ISSUE:-}\" = %s ]; then\n  while [ ! -e %s ]; do sleep 0.2; done\nfi\n",
				shellQuote(i.issue), shellQuote(r.iFlag))
		}
		path := filepath.Join(dir, "omp")
		body := "#!/bin/sh\n# Written by packages/daemon/internal/daemon/stale_plugin_background_live_test.go.\n" +
			"OMP_PROFILE=" + profile + "\nexport OMP_PROFILE\n" + hold + "exec " + shellQuote(omp) + " \"$@\"\n"
		if err := testexec.WriteFile(path, []byte(body), 0o700); err != nil {
			r.t.Fatal(err)
		}
		r.wrappers[side] = path
	}
}

func (r *staleBackgroundLive) serveGitHub() (string, string) {
	t := r.t
	gitHome := filepath.Join(r.work, "git-home")
	if err := os.MkdirAll(gitHome, 0o700); err != nil {
		t.Fatal(err)
	}
	git := fixturegit.Isolated(t, gitHome).With("GIT_ALLOW_PROTOCOL=file")
	seed := filepath.Join(r.work, "seed")
	git.Run(r.work, fixturegit.InitWorkTree(seed, "main")...)
	writeProofFile(t, filepath.Join(seed, "README"), "Stale plugin background fixture\n")
	git.Run(seed, "git", "add", "README")
	tree := git.Run(seed, "git", "write-tree")
	head := git.Run(seed, "git", "commit-tree", tree, "-m", "Seed the stale plugin background fixture")
	git.Run(seed, "git", "update-ref", "refs/heads/main", head)
	gitRoot := filepath.Join(r.work, "github")
	bare := filepath.Join(gitRoot, "acme", "widgets")
	if err := os.MkdirAll(filepath.Dir(bare), 0o700); err != nil {
		t.Fatal(err)
	}
	git.Run(r.work, fixturegit.InitBare(bare, "main")...)
	git.Run(bare, "git", "fetch", "--depth=1", seed, "refs/heads/main:refs/heads/main")
	for _, w := range r.order {
		git.Run(bare, "git", "update-ref", "refs/heads/"+claim.IssueBranch(w.issue), head)
	}
	return loopbackGitHub(t, gitRoot, head, nil)
}

func (r *staleBackgroundLive) holdSocket() {
	t := r.t
	ln, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	listener := ln.(*net.TCPListener)
	t.Cleanup(func() { _ = listener.Close() })
	r.socket, err = listener.File()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.socket.Close() })
	host, port, _ := net.SplitHostPort(listener.Addr().String())
	r.cfg.Bind = host
	r.cfg.Port, _ = strconv.Atoi(port)
	r.cfg.DaemonURL = "http://" + listener.Addr().String()
}

func (r *staleBackgroundLive) writeConfig(overlays map[string]string, broker bool) string {
	app := func(role string) string {
		release := fmt.Sprintf(`{"installations":{"acme":{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`,
			role, time.Now().Add(3*time.Hour).UTC().Format(time.RFC3339))
		return `printf '%s\n' ` + shellQuote(release)
	}
	brokerSetting := ""
	if broker {
		brokerSetting = "dispatch_token_broker: true\n"
	}
	body := fmt.Sprintf(`# Written by packages/daemon/internal/daemon/stale_plugin_background_live_test.go.
project: %s
bind: %s
port: %d
daemon_url: %q
postgres_dsn: %q
state_dir: %q
operator_token_file: %q
dispatch_url: %q
dispatch_token_file: %q
%senvoy_url: %q
nats_urls: [%q]
admission_cap: %d
controller: daemon
worker_wakes_per_minute: 1
worker_wake_burst: 1
worker_boot_registration_deadline_intervals: 30
worker_silence_minutes: %g
worker_background_hours: %g
projects: {%s: {}}
runtime:
  tmux:
    pi_config_files: [%q, %q]
role_config_files:
  implementer: [%q]
  controller: [%q]
github_apps:
  implement: {app_id: "1", token_command: %q}
  review: {app_id: "2", token_command: %q}
`, r.cfg.Project, r.cfg.Bind, r.cfg.Port, r.cfg.DaemonURL, r.cfg.PostgresDSN, r.cfg.StateDir, r.cfg.OperatorTokenFile,
		r.cfg.DispatchURL, r.cfg.DispatchTokenFile, brokerSetting, r.cfg.EnvoyURL, r.cfg.NatsURLs[0], len(r.order), staleSilence.Minutes(), staleLimit.Hours(), r.cfg.Project,
		overlays["operator"], overlays["operator-models"], overlays["implementer"], overlays["controller"], app("implement"), app("review"))
	name := "legion.yaml"
	if broker {
		name = "legion-broker.yaml"
	}
	path := filepath.Join(r.work, name)
	writeProofFile(r.t, path, body)
	return path
}

func migrateAsTheOlderSide(t *testing.T, st *store.Store, dir string) {
	t.Helper()
	older, err := migrations.Load(os.DirFS(dir))
	if err != nil {
		t.Fatalf("read the older side's store migrations in %s: %v", dir, err)
	}
	if len(older) == 0 {
		t.Fatalf("%s holds no store migration of the older side", dir)
	}
	head, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	set, added, err := olderSideStore(older, head, seedMigrations)
	if err != nil {
		t.Fatalf("the seed's migrations: %v", err)
	}
	applyMigrations(t, st, set)
	seeds := "none of the head's"
	if len(added) > 0 {
		seeds = "the head's " + strings.Join(added, ", ")
	}
	fmt.Printf("   the store holds the older side's %d migrations, the newest %s, and %s for the seed\n",
		len(older), older[len(older)-1].Name, seeds)
}

func (r *staleBackgroundLive) seed() {
	t := r.t
	ctx := context.Background()
	for _, w := range r.order {
		r.board.show(w.issue, "in_progress")
	}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		keys := make([]string, 0, len(r.order))
		for _, w := range r.order {
			if _, err := recordtest.SeedAt(ctx, tx, r.records, record.Issue{
				Key: w.issue, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: w.issue,
				Project: r.cfg.Project, Title: "the stale plugin proof's worker " + w.name, Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true,
			}, phase.Implementing); err != nil {
				return err
			}
			keys = append(keys, w.issue)
		}
		return r.admit(ctx, tx, keys...)
	}); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	for _, w := range r.order {
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, w.issue, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", w.issue, err)
		}
		seedOlderLaunch(t, r.st, w.token, r.project, w.issue)
		writePrompt(t, r.cfg, w.token)
		if _, err := r.st.Pool().Exec(ctx, `insert into pending_task_deliveries
			(claim_token, delivery_id, task, generation, phase, queued_at) values ($1, $2, $3, 1, 'implementing', $4)`,
			string(w.token), "seeded-start-"+randomSuffix(t), "Start the background check of this issue. "+w.marker, time.Now()); err != nil {
			t.Fatalf("record %s's start task: %v", w.token, err)
		}
		r.note("seeded %s as worker %s, its claim %s mid-launch with its start task %s", w.issue, w.name, w.token, w.marker)
	}
}

func seedOlderLaunch(t *testing.T, st *store.Store, token claim.Token, project, issue string) {
	t.Helper()
	if _, err := st.Pool().Exec(context.Background(), `insert into claims
		(token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
		boot_token_hash, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select $1, $2, $3, $3, 'implementer', 1, epoch, '', '', 'launching', $4, 1, 0, 0, 0, 0
		from tree_lifecycles where project = $2 and tree = $3`,
		string(token), project, issue, supervise.HashBootToken("seeded-"+randomSuffix(t))); err != nil {
		t.Fatalf("record the older daemon's interrupted launch of %s: %v", token, err)
	}
}

func (r *staleBackgroundLive) startDaemon(side, legion string, extra ...string) {
	t := r.t
	profile := staleOldProfile
	if side == "fixed" {
		profile = staleNewProfile
	}
	path := strings.Join([]string{workerbin.LauncherDir(r.cfg.StateDir), filepath.Dir(legion), os.Getenv("PATH")}, string(os.PathListSeparator))
	env := append(fixtureenv.Isolated(r.home), "PATH="+path, "LEGION_OMP_PATH="+r.wrappers[side], "LEGION_LISTEN_FD=3",
		"TMUX_TMPDIR="+r.tmuxDir, "TMUX=", "OMP_PROFILE="+profile, "PI_PROFILE=")
	if gh := os.Getenv("LEGION_GH_PATH"); gh != "" {
		env = append(env, "LEGION_GH_PATH="+gh)
	}
	env = append(append(env, r.proxyEnv...), extra...)
	if r.broker[side] {
		env = sharedScratchBroker().withDaemonIdentity(env)
	}
	file, err := os.OpenFile(filepath.Join(r.evidence, side+"-daemon.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	d := &staleDaemon{env: env, exited: make(chan struct{}), log: newRecordingLog(quietLogger()), file: file}
	tap := &daemonLogTap{r: r, side: side, file: file, kept: d.log}
	d.cmd = exec.Command(legion, "start", "--config", r.configs[side])
	d.cmd.Dir = r.home
	d.cmd.Env = env
	d.cmd.ExtraFiles = []*os.File{r.socket}
	d.cmd.Stdout, d.cmd.Stderr = tap, tap
	if err := d.cmd.Start(); err != nil {
		_ = file.Close()
		t.Fatalf("start the %s daemon: %v", side, err)
	}
	go func() { d.err = d.cmd.Wait(); close(d.exited) }()
	if side == "old" {
		r.old = d
	} else {
		r.fixed = d
	}
	r.d = &daemon{t: t, cfg: r.cfg, base: r.cfg.DaemonURL, client: &http.Client{Timeout: 10 * time.Second}}
	r.await(fmt.Sprintf("the %s daemon to serve /healthz", side), paneReady, func() bool {
		select {
		case <-d.exited:
			t.Fatalf("the %s daemon exited at its boot: %v; its log is %s-daemon.log in %s", side, d.err, side, r.evidence)
		default:
		}
		return answersHealthz(r.cfg.DaemonURL)
	})
	r.note("the %s daemon (%s, profile %s, dispatch_token_broker %t) serves %s", side, legion, profile, r.broker[side], r.cfg.DaemonURL)
}

func (r *staleBackgroundLive) stopOld() {
	t := r.t
	stop := exec.Command(r.oldLegion, "stop", "--config", r.configs["old"])
	stop.Dir = r.home
	stop.Env = r.old.env
	out, err := stop.CombinedOutput()
	if err != nil {
		t.Fatalf("legion stop of the old daemon: %v\n%s", err, out)
	}
	select {
	case <-r.old.exited:
	case <-time.After(time.Minute):
		t.Fatalf("the old daemon did not exit within a minute of `legion stop`: %s", strings.TrimSpace(string(out)))
	}
	r.note("%s; the old daemon exited (%v)", strings.TrimSpace(string(out)), r.old.err)
}

func (r *staleBackgroundLive) takeDown() {
	r.keepDiagnostics()
	for _, d := range []*staleDaemon{r.fixed, r.old} {
		if d == nil {
			continue
		}
		select {
		case <-d.exited:
		default:
			_ = d.cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-d.exited:
			case <-time.After(25 * time.Second):
				_ = d.cmd.Process.Kill()
				<-d.exited
			}
		}
		_ = d.file.Close()
	}
	_ = r.tmux("kill-server").Run()
	takeDownOmpHome(r.t, r.home)
}

func (r *staleBackgroundLive) underTheOldDaemon() {
	r.startDaemon("old", r.oldLegion)
	r.daemon = r.old.log
	for _, w := range r.order {
		if w.child == nil {
			continue
		}
		r.awaitChildReported(w)
		r.awaitChildRunning(w.child, time.Minute)
	}
	if m, seeded := r.byName["M"]; seeded {
		m.served.await(&r.liveAgentProof, string(m.token)+"'s start task to reach the model", staleOldBootWithin)
		r.await(string(m.token)+"'s start turn to end on its settled report", staleReportWithin, func() bool {
			row := r.row(m.token)
			return row.State == string(supervise.StateIdle) && row.LastTurnStart != nil && row.ActivityAt != nil &&
				!row.ActivityBackground && !row.ActivityAt.Before(row.LastTurnStart.Truncate(time.Microsecond))
		})
	}
	if i, seeded := r.byName["I"]; seeded {
		r.await(string(i.token)+"'s pane to connect its shim, its Oh My Pi held", staleOldBootWithin, func() bool {
			held := r.claim(i.token)
			return held.Locator != nil && (twoTreeClaimHeldIn(held, supervise.StateShimConnected) || twoTreeClaimHeldIn(held, supervise.StateLaunching))
		})
	}
	r.await("the controller to register", staleOldBootWithin, func() bool {
		c, ok := r.d.heldClaim(r.controllerToken)
		return ok && (twoTreeClaimHeldIn(c, supervise.StateReady) || twoTreeClaimHeldIn(c, supervise.StateWorking) || twoTreeClaimHeldIn(c, supervise.StateIdle))
	})
	if r.faultFile == "" {
		held := r.controller.hold(turnHolding(r.controllerTask))
		r.deliver(r.controllerToken, "Read the scratch status, then say "+r.controllerTask+".")
		held.await(&r.liveAgentProof, "the controller's turn's model request", paneReady)
	}
	r.note("under the old daemon: each worker with a child reports it running, and the controller is registered")
}

func (r *staleBackgroundLive) swapDaemons() {
	t := r.t
	if r.faultFile == "" {
		if c := r.claim(r.controllerToken); !twoTreeClaimHeldIn(c, supervise.StateWorking) {
			t.Fatalf("the controller is %s before the swap; its turn is held, so it is to be working", c.State)
		}
	}
	for _, w := range r.order {
		if w.child != nil && !r.childRunning(w.child) {
			t.Fatalf("child %s ended before the old daemon's stop; model-requests.jsonl names the job's end Oh My Pi reported, if any", w.child.name)
		}
	}
	r.stopOld()
	r.before = map[claim.Token]staleRow{}
	for _, token := range append(r.tokens(), r.controllerToken) {
		row := r.row(token)
		r.before[token] = row
		if i, seeded := r.byName["I"]; seeded && token == i.token {
			continue
		}
		if !procRunning(row.panePID, row.paneTicks) {
			t.Fatalf("%s's pane process %d ended with the old daemon's stop", token, row.panePID)
		}
	}
	for _, w := range r.order {
		if w.child != nil && !r.childRunning(w.child) {
			t.Fatalf("child %s ended with the old daemon's stop", w.child.name)
		}
	}
	if m, seeded := r.byName["M"]; seeded {
		tag, err := r.st.Pool().Exec(context.Background(), `update claims set activity_at = null, activity_background = false,
			activity_kinds = '', activity_next_reminder_at = null where token = $1 and generation = $2`,
			string(m.token), int64(r.before[m.token].Generation))
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("clear %s's activity at generation %d: %v (%d rows)", m.token, r.before[m.token].Generation, err, tag.RowsAffected())
		}
		r.note("M's report is cleared at generation %d", r.before[m.token].Generation)
	}
	r.note("the old daemon stopped; every pane and child runs")
	var extra []string
	if r.faultFile != "" {
		extra = append(extra, staleFaultFileEnv+"="+r.faultFile)
	}
	_, limit := r.byName["L"]
	r.pinChildren()
	if limit {
		r.limitFrom = time.Now()
	}
	r.startDaemon("fixed", r.fixedLegion, extra...)
	r.daemon = r.fixed.log
	if limit {
		r.queueLimitTask()
	}
}

func (r *staleBackgroundLive) pinChildren() {
	for _, w := range r.order {
		if w.child == nil {
			continue
		}
		original, err := captureChildIdentity(w.child.pidFile, w.child.markerFile, os.ReadFile)
		if err != nil {
			r.t.Fatalf("pin child %s before the fixed daemon's boot: %v", w.child.name, err)
		}
		w.original = original
	}
}

type daemonLogTap struct {
	mu      sync.Mutex
	r       *staleBackgroundLive
	side    string
	file    *os.File
	kept    *recordingLog
	pending []byte
}

func (d *daemonLogTap) Write(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, _ = d.file.Write(p)
	d.pending = append(d.pending, p...)
	for {
		end := bytes.IndexByte(d.pending, '\n')
		if end < 0 {
			return len(p), nil
		}
		d.decode(d.pending[:end])
		d.pending = d.pending[end+1:]
	}
}

func (d *daemonLogTap) decode(line []byte) {
	var fields map[string]any
	if json.Unmarshal(line, &fields) != nil {
		return
	}
	at, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(fields["time"]))
	message := fmt.Sprint(fields["msg"])
	delete(fields, "time")
	delete(fields, "level")
	delete(fields, "msg")
	d.kept.keep(loggedRecord{Message: message, Attrs: fields, at: at})
	lowered := strings.ToLower(message)
	if message == replacementHeldLine || message == stalePassLine || strings.Contains(lowered, "wake") || strings.Contains(lowered, "relaunch") {
		d.r.appendEvidence("daemon-lines.jsonl", map[string]any{"at": at, "side": d.side, "msg": message, "attrs": fields})
	}
}

type staleDispatchFront struct {
	board *liveDispatch
	log   string
	mu    sync.Mutex
}

func (f *staleDispatchFront) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if strings.HasPrefix(req.UserAgent(), "legion-daemon/") {
		f.board.ServeHTTP(w, req)
		return
	}
	f.mu.Lock()
	if file, err := os.OpenFile(f.log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		fmt.Fprintf(file, "%s %s %s %s\n", time.Now().Format(time.RFC3339Nano), req.Method, req.URL.Path, req.UserAgent())
		_ = file.Close()
	}
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"code":"not_found","error":"the proof's Dispatch answers the daemon alone"}`)
}
