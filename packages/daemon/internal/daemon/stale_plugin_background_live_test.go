//go:build e2e

// The live proof that an automatic plugin-contract refresh does not replace a worker's process
// while the background work that process reported still runs, that the refresh comes once that
// work ends, that the project controller keeps its immediate refresh, and that an old plugin is
// served its re-registration, its ready and its activity reports while its refresh waits.
// scripts/e2e/stale-plugin-background.sh builds the two daemons (the old side and the fixed side)
// with .github/scripts/release-build-legion.sh, packs and installs each side's two plugins into
// the Oh My Pi profiles `old` and `new`, checks the two contracts, and then builds this driver and
// runs it twice through scripts/e2e/lib/live-daemon-proof.sh, which owns each run's nats-server:
// TestStalePluginBackgroundLive, the main run, and TestStalePluginActivityReadFaultLive, the
// failed-read run, whose fixed side carries the fault overlay
// scripts/e2e/lib/stale-plugin-fault-activity-read.go.txt.
//
// Both daemons of a run are external `legion start` processes under the tmux runtime, one after
// the other, over one legion.yaml, one store, one state directory, one TMUX_TMPDIR and one API
// socket the driver holds from start to end (LEGION_LISTEN_FD, as startBase in
// delivery_rank_base_live_test.go hands its archived binary). Each daemon gets its own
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
// Envoy listener the daemon and its panes are told is one server: the daemon's own calls go to the
// noticeListener, and every call of a pane to paneListenerHandler, which answers a registration
// with the session's own consumer subject, the subject the race's message is published on. The
// Dispatch the daemon is told is the run's liveDispatch board; a pane's own Dispatch call is
// answered 404 and logged to dispatch-pane-requests.log, since the board answers the daemon's
// calls alone. GitHub is loopbackGitHub (delivery_rank_base_live_test.go) over a bare acme/widgets
// that holds main and each issue's branch.
//
// The proof prints one line `check <name>: pass|fail <detail>` for each check, in the plan's
// order, and stops at the first check that fails: a control arm of
// scripts/e2e/stale-plugin-background-controls.sh reads which check failed first. A race the
// pacing did not give (step 7's report or idle reading after R's dueAt) prints
// `check <name>: void <detail>`, which the script answers with exit 2. Every wait is on a fact — a
// store row, a log line, a file, a field of the daemon's state or of its claim listing — bounded
// by the wait's own limit; no sleep decides an order.
//
// Its evidence, in the directory STALE_PLUGIN_BACKGROUND_EVIDENCE_DIR names: checks.txt (each check's
// line), old-daemon.log and fixed-daemon.log (each daemon's JSON log), daemon-lines.jsonl (each
// hold, pass, wake and relaunch line read from them), lifecycle.jsonl (from each child's flag on,
// every 200 ms read of the claim's row and of the processes bound to that child; watchLifecycle),
// rows.jsonl (each claim row a check read), markers/ (each child's pid file, flag and marker),
// host-requests.jsonl and host.log (the host's request log and its stderr), and
// dispatch-pane-requests.log.
package daemon

import (
	"bufio"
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
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The fixed daemon's own lines the checks read: supervise's holdReplacement, the sweep's
// stale-plugin pass (daemon's refreshStalePlugins) and api's logStaleRefusal. They are literals
// because the fixed side is the binary the script built, and a line whose words change fails the
// check that reads it, naming the words it looked for.
const (
	staleHoldMessage    = "supervise: the process speaks another plugin contract; its relaunch waits for the work its process reported"
	stalePassMessage    = "daemon: the stale-plugin pass posted its claims"
	staleRefusalMessage = "api: refused a call from a process on another plugin contract"
	staleRefusalCode    = "STALE_PLUGIN_CONTRACT"
	staleGrantRoute     = "/legion/v1/grants"
)

// The inputs scripts/e2e/stale-plugin-background.sh hands the driver.
const (
	staleOldLegionEnv     = "STALE_PLUGIN_OLD_LEGION"
	staleFixedLegionEnv   = "STALE_PLUGIN_FIXED_LEGION"
	staleOldContractEnv   = "STALE_PLUGIN_OLD_CONTRACT"
	staleFixedContractEnv = "STALE_PLUGIN_FIXED_CONTRACT"
	staleOmpHomeEnv       = "STALE_PLUGIN_OMP_HOME"
	staleHostBundlesEnv   = "STALE_PLUGIN_HOST_BUNDLES"
	staleEvidenceEnv      = "STALE_PLUGIN_BACKGROUND_EVIDENCE_DIR"
	// staleFaultFileEnv is the variable the fault overlay
	// (scripts/e2e/lib/stale-plugin-fault-activity-read.go.txt) reads in the fixed daemon's
	// environment: the path of the file whose presence makes the machine's activity read fail.
	staleFaultFileEnv = "LEGION_E2E_ACTIVITY_READ_FAULT_FILE"
	// staleFaultFile is that file's name in the run's own directory.
	staleFaultFile = "activity-read-fails"
)

// The two Oh My Pi profiles the script installed each side's plugins into, under one home.
const (
	staleOldProfile = "old"
	staleNewProfile = "new"
)

// The two stand-in providers: one for every worker, one for the controller.
const (
	staleWorkerProvider     = "workerpane"
	staleControllerProvider = "controllerpane"
)

// The bounds of the proof's waits, each a span the fact it waits for may take.
const (
	// staleOldBootWithin bounds the old daemon's boot wave: up to six seeded launches through a
	// pacing of one wake a minute, each pane starting Oh My Pi, taking its task and starting its
	// child.
	staleOldBootWithin = 15 * time.Minute
	// staleReportWithin bounds a pane's activity report: it reads its jobs every five seconds
	// (pi-legion/extensions/legion.ts, SESSION_ACTIVITY_PERIOD_MS) and at each turn's end.
	staleReportWithin = time.Minute
	// staleSweepWithin bounds one sweep of the daemon: once a minute (daemon.go, the orphan
	// sweep's ticker), plus a minute of margin for a sweep that runs long.
	staleSweepWithin = 2 * time.Minute
	// staleRelaunchWithin bounds a refresh from the fact that raises it to the new process's
	// start: one sweep interval plus one pacing interval (worker_wakes_per_minute 1) plus the
	// start of a real pane.
	staleRelaunchWithin = 2*time.Minute + paneReady
	// staleHostWithin bounds one answer of the host.
	staleHostWithin = 2 * time.Minute
	// staleHostAliveFor is how long the host must still run after its boot ready: twice the five
	// seconds pi-legion's exitAfterHostStop gives a stopped client before process.exit(1).
	staleHostAliveFor = 10 * time.Second
)

// staleWorkerSpec is one worker a run seeds: its name and the name of the child its start task
// starts, "" for none.
type staleWorkerSpec struct{ name, child string }

// The workers of each run. The main run's W, R, D and H each run a child under the old daemon, M
// runs none, and I's start is held; the failed-read run's F runs child F1, as W does.
var (
	staleMainWorkers  = []staleWorkerSpec{{"W", "W"}, {"R", "R0"}, {"D", "D0"}, {"M", ""}, {"H", "H1"}, {"I", ""}}
	staleFaultWorkers = []staleWorkerSpec{{"F", "F1"}}
)

// staleWorker is one seeded worker claim: the issue it is the only role of, its token, the
// marker its start task carries, and the child that task starts (nil for M and I).
type staleWorker struct {
	name   string
	issue  string
	token  claim.Token
	marker string
	child  *staleChild
}

// staleChild is one background child: its name, and the three files it reads and writes.
type staleChild struct {
	name                          string
	pidFile, flagFile, markerFile string
}

// staleDaemon is one external `legion start` process.
type staleDaemon struct {
	side   string
	cmd    *exec.Cmd
	env    []string
	exited chan struct{}
	err    error
	log    *recordingLog
}

// staleBackgroundLive is one run of the proof.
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
	configPath             string
	natsURL                string
	proxyEnv               []string
	// faultFile is the failed-read run's fault file, "" in the main run.
	faultFile string

	workers    *scriptedStandin
	controller *scriptedStandin

	byName          map[string]*staleWorker
	order           []*staleWorker
	controllerToken claim.Token
	controllerTask  string
	iFlag           string

	old, fixed *staleDaemon
	// before is each claim's row as the old daemon left it, read once its process stopped.
	before map[claim.Token]staleRow
	// holdMark is the fixed daemon's log where boot-hold ended, faultMark where the failed-read run
	// created its fault file.
	holdMark, faultMark int
	// rDueAt is R's parked wake's due time, which the race must beat; raceChild is the child the
	// race's message starts in R's turn, and raceHeld that turn's held request.
	rDueAt    time.Time
	raceChild *staleChild
	raceHeld  *heldRequest
	// f1Marked is F1's finish time in the failed-read run, and f1Watch the lifecycle watch started
	// at F1's flag, which read-recovered binds F's relaunch with.
	f1Marked time.Time
	f1Watch  *replacement

	// current is the check in progress and printed whether its line has been printed, so a wait
	// that fails inside a check still prints that check's fail line (step).
	current string
	printed bool

	host *staleHost
	// evidenceMu orders the lines several goroutines append to one evidence file (appendEvidence).
	evidenceMu sync.Mutex
}

// TestStalePluginBackgroundLive is the main run: the Oh My Pi and tmux part's ten steps and the
// host part's six, each check by its name in the plan's order.
func TestStalePluginBackgroundLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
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
	r.step("w-refresh-once", func() { r.refreshOnce(r.byName["W"], r.byName["W"].child) })
	r.step("r-refresh-once", func() { r.refreshOnce(r.byName["R"], r.raceChild) })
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
}

// TestStalePluginActivityReadFaultLive is the failed-read run: one worker F, child F1, and a fixed
// daemon whose machine's activity read fails while the run's fault file exists, the sweep's own
// claim read and every store write untouched.
func TestStalePluginActivityReadFaultLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
	fixtureenv.Live(t)
	r := newStaleBackgroundLive(t, staleFaultWorkers, true)
	r.underTheOldDaemon()
	r.swapDaemons()

	r.step("fault-boot-hold", r.faultBootHold)
	r.step("read-failed-hold", r.readFailedHold)
	r.step("read-failed-marker", r.readFailedMarker)
	r.step("read-recovered", r.readRecovered)
}

// ---- the run's setup ---------------------------------------------------------------------------

// newStaleBackgroundLive readies everything before the old daemon boots: the stand-ins, the
// Envoy and Dispatch fronts, GitHub over a bare repository of its own, both profiles' models,
// the overlays, the two Oh My Pi wrappers, legion.yaml, the held API socket, and the seeded claims
// of specs. fault is the failed-read run, whose fixed daemon is told its fault file.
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
	proof := newLiveProof(t, "scripts/e2e/stale-plugin-background.sh")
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
		natsURL:        need(liveNATSURLEnv),
		byName:         map[string]*staleWorker{},
	}
	r.legion = r.fixedLegion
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
		if w.child != nil {
			r.workers.callTool(promptCarrying(w.marker), "bash", map[string]any{"command": w.child.command(), "async": true})
		}
	}
	envoy := httptest.NewServer(&staleEnvoy{notices: r.notices, panes: paneListenerHandler()})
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
	r.tmuxDir = shortTempDir(t)
	r.configPath = r.writeConfig(overlays)
	r.seed()
	t.Cleanup(r.takeDown)
	return r
}

// newChild names a child's three files under markers/<name> in the run's evidence directory, so
// its pid file and its marker stay with the run's evidence.
func (r *staleBackgroundLive) newChild(name string) *staleChild {
	dir := filepath.Join(r.evidence, "markers", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	return &staleChild{name: name, pidFile: filepath.Join(dir, "pid"), flagFile: filepath.Join(dir, "flag"), markerFile: filepath.Join(dir, "marker")}
}

// command is the `bash` tool's command that starts the child: `bash -c` that writes its own pid,
// waits for its flag, and writes its marker (the finish time, RFC 3339 with nanoseconds, UTC)
// through a rename, so a reader never sees half of it.
func (c *staleChild) command() string {
	marker := shellQuote(c.markerFile)
	script := fmt.Sprintf(`echo $$ > %s; while [ ! -e %s ]; do sleep 0.2; done; date -u +%%Y-%%m-%%dT%%H:%%M:%%S.%%NZ > %s.part && mv %s.part %s; echo CHILD-%s-DONE`,
		shellQuote(c.pidFile), shellQuote(c.flagFile), marker, marker, marker, c.name)
	return "bash -c " + shellQuote(script)
}

// writeProfiles writes both profiles' models and settings: the two stand-in providers, one model
// each, and no setup wizard, which a fresh profile opens and a pane waiting on never passes.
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

// writeOverlays writes the operator's two overlays every pane names, runtime.tmux.pi_config_files:
// one with retry off, so the host walks no chain of its own, and one routing every model role to
// the workers' stand-in (writeRoleOverlay). The boot gate's load probe reads those overlays alone
// (gateEnvironment), never a role's own, and refuses a boot where a task agent Legion's prompts
// dispatch has no model for its role (agentModelRefusal), so the roles must resolve there. Each
// role's own overlay comes after them in its panes: the one model its stand-in serves for every
// model role.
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

// writeWrappers writes each side's LEGION_OMP_PATH: the real Oh My Pi under that side's profile.
// Each sits at <side>/omp, so a pane's command line names `omp`, the marker the tmux runtime
// reads a pane's agent by (runsAgent). The old side's wrapper holds I's start until its flag
// exists; the probe the boot gate runs names no issue and is never held.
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
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			r.t.Fatal(err)
		}
		r.wrappers[side] = path
	}
}

// serveGitHub makes acme/widgets — a seed commit on main and each issue's branch at it, in a bare
// repository — and serves it through loopbackGitHub.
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
	return loopbackGitHub(t, gitRoot, head)
}

// holdSocket opens the API socket both daemons serve, on a port the kernel picks, and holds it
// until the test ends: between the old daemon's stop and the fixed daemon's boot a pane's call
// waits in its backlog rather than finding the port closed.
func (r *staleBackgroundLive) holdSocket() {
	t := r.t
	ln, err := testnats.ListenLoopback()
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

// writeConfig writes the one legion.yaml both daemons run on. The pacing holds one refresh credit
// and lets out one wake a minute (worker_wakes_per_minute 1, worker_wake_burst 1), which is what
// makes R's refresh park behind D's. The registration deadline is thirty boot timeouts, an hour,
// so I's held start is still adopted, not relaunched, when step 10 lets it go.
func (r *staleBackgroundLive) writeConfig(overlays map[string]string) string {
	app := func(role string) string {
		release := fmt.Sprintf(`{"installations":{"acme":{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`,
			role, time.Now().Add(3*time.Hour).UTC().Format(time.RFC3339))
		return `printf '%s\n' ` + shellQuote(release)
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
envoy_url: %q
nats_urls: [%q]
admission_cap: %d
controller: daemon
worker_wakes_per_minute: 1
worker_wake_burst: 1
worker_boot_registration_deadline_intervals: 30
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
		r.cfg.DispatchURL, r.cfg.DispatchTokenFile, r.cfg.EnvoyURL, r.natsURL, len(r.order), r.cfg.Project,
		overlays["operator"], overlays["operator-models"], overlays["implementer"], overlays["controller"], app("implement"), app("review"))
	path := filepath.Join(r.work, "legion.yaml")
	writeProofFile(r.t, path, body)
	return path
}

// seed records each issue as the daemon would hold it at the moment its implementer began, as
// busy_relaunch_live_test.go's seed does and for its reasons: a root handed to Legion,
// implementing, with its lifecycle open, an admission slot, and its implementer's claim mid-launch
// with no process, which the old daemon's boot launches. Each claim holds its start task,
// unconfirmed, carrying the worker's marker: the stand-in answers the task of a worker with a child
// with the `async` bash call that starts it.
func (r *staleBackgroundLive) seed() {
	t := r.t
	ctx := context.Background()
	for _, w := range r.order {
		r.board.show(w.issue, "in_progress")
	}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		keys := make([]string, 0, len(r.order))
		for _, w := range r.order {
			if err := r.records.PutIssue(ctx, tx, record.Issue{
				Key: w.issue, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: w.issue,
				Project: r.cfg.Project, Title: "the stale plugin proof's worker " + w.name, Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true,
			}); err != nil {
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
		if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
			Token: w.token, Project: r.project, Tree: w.issue, Issue: w.issue, Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateLaunching,
			BootTokenHash: supervise.HashBootToken("seeded-" + randomSuffix(t)), ServingGeneration: 1,
		}); err != nil {
			t.Fatalf("record the claim %s: %v", w.token, err)
		}
		writePrompt(t, r.cfg, w.token)
		if err := r.st.PutDelivery(ctx, w.token, supervise.Delivery{
			ID: "seeded-start-" + randomSuffix(t), Task: "Start the background check of this issue. " + w.marker,
			Generation: 1, Phase: phase.Implementing, QueuedAt: time.Now(),
		}); err != nil {
			t.Fatalf("record %s's start task: %v", w.token, err)
		}
		r.note("seeded %s as worker %s, its claim %s mid-launch with its start task %s", w.issue, w.name, w.token, w.marker)
	}
}

// ---- the two daemons -------------------------------------------------------------------------------

// startDaemon starts one side's `legion start` on the held socket, with that side's wrapper and
// profile, and waits for its /healthz. Its JSON log goes to <side>-daemon.log in the evidence
// directory and, line by line, to the daemon's recordingLog.
func (r *staleBackgroundLive) startDaemon(side, legion string, extra ...string) *staleDaemon {
	t := r.t
	profile := staleOldProfile
	if side == "fixed" {
		profile = staleNewProfile
	}
	path := filepath.Dir(legion) + string(os.PathListSeparator) + os.Getenv("PATH")
	env := append(fixtureenv.Isolated(r.home), "PATH="+path, "LEGION_OMP_PATH="+r.wrappers[side], "LEGION_LISTEN_FD=3",
		"TMUX_TMPDIR="+r.tmuxDir, "TMUX=", "OMP_PROFILE="+profile, "PI_PROFILE=")
	if gh := os.Getenv("LEGION_GH_PATH"); gh != "" {
		env = append(env, "LEGION_GH_PATH="+gh)
	}
	env = append(append(env, r.proxyEnv...), extra...)
	d := &staleDaemon{side: side, env: env, exited: make(chan struct{}), log: newRecordingLog(quietLogger())}
	file, err := os.OpenFile(filepath.Join(r.evidence, side+"-daemon.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	tap := &daemonLogTap{r: r, side: side, file: file, kept: d.log}
	d.cmd = exec.Command(legion, "start", "--config", r.configPath)
	d.cmd.Dir = r.home
	d.cmd.Env = env
	d.cmd.ExtraFiles = []*os.File{r.socket}
	d.cmd.Stdout, d.cmd.Stderr = tap, tap
	if err := d.cmd.Start(); err != nil {
		t.Fatalf("start the %s daemon: %v", side, err)
	}
	go func() { d.err = d.cmd.Wait(); close(d.exited) }()
	r.d = &daemon{t: t, cfg: r.cfg, base: r.cfg.DaemonURL, client: &http.Client{Timeout: 10 * time.Second}}
	r.await(fmt.Sprintf("the %s daemon to serve /healthz", side), paneReady, func() bool {
		select {
		case <-d.exited:
			t.Fatalf("the %s daemon exited at its boot: %v; its log is %s-daemon.log in %s", side, d.err, side, r.evidence)
		default:
		}
		resp, err := pollClient.Get(r.cfg.DaemonURL + "/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	r.note("the %s daemon (%s, profile %s) serves %s", side, legion, profile, r.cfg.DaemonURL)
	return d
}

// stopOld stops the old daemon with its own `legion stop`, under the same environment, so the
// same XDG_STATE_HOME, and waits for its process to end. The stop keeps every pane (daemon's
// supervision.stop).
func (r *staleBackgroundLive) stopOld() {
	t := r.t
	stop := exec.Command(r.oldLegion, "stop", "--config", r.configPath)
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

// takeDown stops whichever daemon still runs, ends the tmux server, and ends every process under
// the run's Oh My Pi home and removes it (takeDownOmpHome): the children of a pane the daemon let
// go among them. Each run has a home of its own, which the script copied from the one it
// installed.
func (r *staleBackgroundLive) takeDown() {
	for _, d := range []*staleDaemon{r.fixed, r.old} {
		if d == nil || d.cmd.Process == nil {
			continue
		}
		select {
		case <-d.exited:
			continue
		default:
		}
		_ = d.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-d.exited:
		case <-time.After(25 * time.Second):
			_ = d.cmd.Process.Kill()
			<-d.exited
		}
	}
	kill := exec.Command("tmux", "-L", "legion-"+strings.ToLower(r.cfg.Project), "kill-server")
	kill.Env = append(os.Environ(), "TMUX_TMPDIR="+r.tmuxDir, "TMUX=")
	_ = kill.Run()
	takeDownOmpHome(r.t, r.home)
}

// ---- steps 1 and 2 of both runs ----------------------------------------------------------------------

// underTheOldDaemon is step 1: the old daemon launches the workers and the controller; the task
// turn of each worker with a child starts it and ends, and its row reads running; M's task is
// served; I's start is held; in the main run the controller's turn is held at its model request.
func (r *staleBackgroundLive) underTheOldDaemon() {
	r.old = r.startDaemon("old", r.oldLegion)
	r.daemon = r.old.log
	for _, w := range r.order {
		if w.child == nil {
			continue
		}
		r.awaitReport(w, "async-job", time.Time{}, staleOldBootWithin)
		r.awaitChildRunning(w.child, time.Minute)
	}
	if m, seeded := r.byName["M"]; seeded {
		r.await(string(m.token)+"'s start task to be served", staleOldBootWithin, func() bool {
			return len(r.workers.promptsCarrying(m.marker)) > 0
		})
	}
	if i, seeded := r.byName["I"]; seeded {
		r.await(string(i.token)+"'s pane to connect its shim, its Oh My Pi held", staleOldBootWithin, func() bool {
			held := r.claim(i.token)
			return held.Locator != nil && (held.State == string(supervise.StateShimConnected) || held.State == string(supervise.StateLaunching))
		})
	}
	r.await("the controller to register", staleOldBootWithin, func() bool {
		c, ok := r.claimIfAny(r.controllerToken)
		return ok && live(c.State)
	})
	if r.faultFile == "" {
		held := r.controller.hold(promptCarrying(r.controllerTask))
		r.deliver(r.controllerToken, "Read the scratch status, then say "+r.controllerTask+".")
		r.awaitHeld(held, "the controller's turn's model request", paneReady)
	}
	r.note("under the old daemon: each worker with a child reports it running, and the controller is registered")
}

// swapDaemons is step 2 and the boot of step 3: the old daemon stops, every pane and child still
// runs, M's report is cleared at its generation, and the fixed daemon boots on profile `new`.
func (r *staleBackgroundLive) swapDaemons() {
	t := r.t
	if r.faultFile == "" {
		if c := r.claim(r.controllerToken); c.State != string(supervise.StateWorking) {
			t.Fatalf("the controller is %s before the swap; its turn is held, so it is to be working", c.State)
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
	r.fixed = r.startDaemon("fixed", r.fixedLegion, extra...)
	r.daemon = r.fixed.log
}

// ---- the main run's Oh My Pi and tmux part ---------------------------------------------------------

// bootHold is step 3's first check: the boot pass holds W, R, D and H as background and M as
// unreported, relaunching none of them, parking no wake for any, and ending no child. Every fail
// line names the claims that have no hold line with trigger=boot yet, the fact a build before the
// fix (no hold line at all) or one whose boot pass reads no hold (no line with trigger=boot) shows.
func (r *staleBackgroundLive) bootHold() {
	want := map[string]string{"W": "background", "R": "background", "D": "background", "H": "background", "M": "unreported"}
	names := []string{"W", "R", "D", "H", "M"}
	unheld := func() []string {
		var missing []string
		for _, name := range names {
			if len(r.daemon.matchingFrom(0, holdLine(r.byName[name].token, want[name], "boot"))) == 0 {
				missing = append(missing, name)
			}
		}
		return missing
	}
	deadline := time.Now().Add(staleSweepWithin)
	for {
		for _, name := range names {
			w := r.byName[name]
			if now := r.row(w.token); now.Generation != r.before[w.token].Generation {
				r.fail("no hold line with trigger=boot for %v; %s was relaunched at the boot: generation %d, was %d",
					unheld(), w.token, now.Generation, r.before[w.token].Generation)
			}
			if w.child != nil && !r.childRunning(w.child) {
				r.fail("no hold line with trigger=boot for %v; child %s ended before its marker", unheld(), w.child.name)
			}
		}
		missing := unheld()
		if len(missing) == 0 {
			break
		}
		if time.Now().After(deadline) {
			r.fail("no hold line with trigger=boot for %v within %s of the fixed daemon's boot", missing, staleSweepWithin)
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, wake := range r.d.state().WakesWaiting {
		for _, name := range names {
			if wake.Claim == r.byName[name].token {
				r.fail("%s waits on a %s wake due %s; a hold parks none", wake.Claim, wake.Kind, wake.DueAt.Format(time.RFC3339Nano))
			}
		}
	}
	for _, name := range names {
		w := r.byName[name]
		line := r.daemon.matchingFrom(0, holdLine(w.token, want[name], "boot"))[0]
		if !sameNumber(line.Attrs["generation"], r.before[w.token].Generation) {
			r.fail("%s's hold line names generation %v, and its row %d", w.token, line.Attrs["generation"], r.before[w.token].Generation)
		}
	}
	r.holdMark = r.daemon.count()
	r.pass("W, R, D and H held background and M unreported at the boot, at their generations, no wake waiting, children W, R0, D0 and H1 running")
}

// controllerRelaunch is step 3's second check: the controller, stale and in its turn, is
// relaunched at once, outside the pacing, and its new process registers at the fixed contract.
func (r *staleBackgroundLive) controllerRelaunch() {
	was := r.before[r.controllerToken]
	var now staleRow
	r.await("the controller's relaunch onto the fixed contract", paneReady, func() bool {
		for _, wake := range r.d.state().WakesWaiting {
			if wake.Claim == r.controllerToken {
				r.fail("the controller's relaunch waits on a %s wake due %s; it is outside the pacing", wake.Kind, wake.DueAt.Format(time.RFC3339Nano))
			}
		}
		now = r.row(r.controllerToken)
		return now.Generation == was.Generation+1 && now.PluginContract == r.fixedContract && live(now.State)
	})
	if lines := r.daemon.matchingFrom(0, holdLine(r.controllerToken, "", "")); len(lines) != 0 {
		r.fail("the controller was held: %v", recordAttrs(lines))
	}
	r.pass("relaunched in its turn from generation %d to %d, registered at contract %d, with no wake and no hold", was.Generation, now.Generation, now.PluginContract)
}

// missingReport is step 4: over two pass lines M stays held unreported, at its generation.
func (r *staleBackgroundLive) missingReport() {
	m := r.byName["M"]
	r.awaitPasses(0, 2)
	if now := r.row(m.token); now.Generation != r.before[m.token].Generation {
		r.fail("M was relaunched with no report: generation %d, was %d", now.Generation, r.before[m.token].Generation)
	}
	r.pass("M kept generation %d over %d pass lines, held unreported", r.before[m.token].Generation, len(r.daemon.matchingFrom(0, passLine)))
}

// pacedTake is step 5: D0 ends; the turn its result starts ends on a settled report; D's refresh
// takes the credit and runs at once; D is relaunched once, after D0's marker.
func (r *staleBackgroundLive) pacedTake() {
	d := r.byName["D"]
	watch := r.watchLifecycle(d, d.child)
	r.flag(d.child)
	marked := r.awaitMarker(d.child)
	seen := watch.await(r, staleRelaunchWithin)
	r.boundToMarker(d.token, seen, marked)
	r.pass("D0 ended at %s; D's old Oh My Pi was first read gone at %s and its row at generation %d at %s",
		marked.Format(time.RFC3339Nano), seen.firstGone.Format(time.RFC3339Nano), seen.oldGeneration+1, seen.firstNew.Format(time.RFC3339Nano))
}

// pacedPark is step 6: once D's new process has registered at the fixed contract, R0 ends and R's
// refresh parks its wake behind D's, waiting with a due time. The race's scripted answers are armed
// first (race), so step 7 starts the moment the wake parks.
func (r *staleBackgroundLive) pacedPark() {
	d, rw := r.byName["D"], r.byName["R"]
	r.awaitRegistered(d.token, r.before[d.token].Generation+1)
	r.raceChild = r.newChild("R")
	r.watchLifecycle(rw, rw.child, r.raceChild)
	r.flag(rw.child)
	r.awaitMarker(rw.child)
	var parked api.WakeWaiting
	r.await("R's plugin-refresh wake to park", staleSweepWithin, func() bool {
		if now := r.row(rw.token); now.Generation != r.before[rw.token].Generation {
			r.fail("R was relaunched rather than parked: generation %d", now.Generation)
		}
		for _, wake := range r.d.state().WakesWaiting {
			if wake.Claim == rw.token && wake.Kind == supervise.WakePluginRefresh {
				parked = wake
				return true
			}
		}
		return false
	})
	r.rDueAt = parked.DueAt
	r.pass("R's %s wake waits, due %s (%s from now)", parked.Kind, parked.DueAt.Format(time.RFC3339Nano), time.Until(parked.DueAt).Round(time.Second))
}

// race is step 7's message: one Envoy message carrying a new marker on R's session's consumer
// subject starts a turn whose `async` bash call starts child R, and the turn's next model request
// is held, so R stays in its turn.
func (r *staleBackgroundLive) race() {
	rw := r.byName["R"]
	marker := "STALE-RACE-" + randomSuffix(r.t)
	r.workers.callTool(promptCarrying(marker), "bash", map[string]any{"command": r.raceChild.command(), "async": true})
	r.raceHeld = r.workers.hold(turnContinuing(marker))
	r.publishMessage(r.claim(rw.token).Session, "Run the race check in the background. "+marker)
	r.awaitHeld(r.raceHeld, "the race turn's request after its bash call", time.Minute)
	r.awaitChildRunning(r.raceChild, time.Minute)
	waiting := false
	for _, wake := range r.d.state().WakesWaiting {
		waiting = waiting || (wake.Claim == rw.token && wake.Kind == supervise.WakePluginRefresh)
	}
	if !waiting {
		r.void("R's wake went before the race turn started child R (due %s, now %s)", r.rDueAt.Format(time.RFC3339Nano), time.Now().Format(time.RFC3339Nano))
	}
	r.pass("the message's turn started child R and is held at its next request; R's wake still waits, due in %s", time.Until(r.rDueAt).Round(time.Second))
}

// raceReport is the rest of step 7 before the wake's turn: the report naming child R running is
// recorded on R's row at its generation, at or after its last turn start; then the held request
// goes, the turn ends with child R running, and R reads idle. Both before R's dueAt, or the run
// is void.
func (r *staleBackgroundLive) raceReport() {
	rw := r.byName["R"]
	turn := r.row(rw.token).LastTurnStart
	since := time.Time{}
	if turn != nil {
		since = *turn
	}
	report := r.awaitReport(rw, "async-job", since, staleReportWithin)
	reported := time.Now()
	r.raceHeld.let()
	idle := r.awaitIdle(rw.token, time.Minute)
	if !reported.Before(r.rDueAt) || !idle.Before(r.rDueAt) {
		r.void("the report was recorded by %s and R read idle at %s, and R's wake was due at %s",
			reported.Format(time.RFC3339Nano), idle.Format(time.RFC3339Nano), r.rDueAt.Format(time.RFC3339Nano))
	}
	if !r.childRunning(r.raceChild) {
		r.fail("child R ended before the turn did")
	}
	r.pass("the report at %s (kinds %q) was recorded at generation %d; R read idle at %s; both before R's dueAt %s",
		report.ActivityAt.Format(time.RFC3339Nano), report.ActivityKinds, report.Generation, idle.Format(time.RFC3339Nano), r.rDueAt.Format(time.RFC3339Nano))
}

// raceChildAlive is the wake's turn: child R still runs, R is not relaunched, and R's hold line
// says trigger wake, hold background.
func (r *staleBackgroundLive) raceChildAlive() {
	rw := r.byName["R"]
	from := r.daemon.count()
	gen := r.before[rw.token].Generation
	var line *loggedRecord
	r.await("R's wake's turn", time.Until(r.rDueAt)+staleSweepWithin, func() bool {
		line = r.daemon.firstAfter(from, holdLine(rw.token, "", "wake"))
		return line != nil || r.row(rw.token).Generation != gen
	})
	if !r.childRunning(r.raceChild) {
		r.fail("child R ended at R's wake's turn, before its marker")
	}
	if now := r.row(rw.token); now.Generation != gen {
		r.fail("R was relaunched at its wake's turn: generation %d, was %d", now.Generation, gen)
	}
	if line == nil || line.Attrs["hold"] != "background" {
		r.fail("R's hold line at its wake's turn reads %v; it is to say hold background", line)
	}
	r.pass("child R runs, R kept generation %d, and its hold line says trigger wake, hold background", gen)
}

// sweepHold is step 8: over two pass lines after boot-hold, W keeps its generation, is not
// relaunched, and has no second hold line.
func (r *staleBackgroundLive) sweepHold() {
	w := r.byName["W"]
	r.awaitPasses(r.holdMark, 2)
	if now := r.row(w.token); now.Generation != r.before[w.token].Generation {
		r.fail("W was relaunched: generation %d, was %d", now.Generation, r.before[w.token].Generation)
	}
	if lines := r.daemon.matchingFrom(0, holdLine(w.token, "", "")); len(lines) != 1 {
		r.fail("W has %d hold lines, want the boot's alone: %v", len(lines), recordAttrs(lines))
	}
	r.pass("W kept generation %d and one hold line over %d pass lines", r.before[w.token].Generation, len(r.daemon.matchingFrom(r.holdMark, passLine)))
}

// refreshOnce is step 9 for W (child W) and for R (child R): the driver ends the child, and
// exactly one relaunch follows, bound to the marker; the same session resumes; the new process
// registers at the fixed contract; launch_failures stays; no relaunch follows over two more pass
// lines. It reads no ended_work: a settled, idle replacement records none (supervise's recordEnd).
func (r *staleBackgroundLive) refreshOnce(w *staleWorker, child *staleChild) {
	was := r.row(w.token)
	watch := r.watchLifecycle(w, child)
	r.flag(child)
	marked := r.awaitMarker(child)
	seen := watch.await(r, staleRelaunchWithin)
	r.boundToMarker(w.token, seen, marked)
	now := r.awaitRegistered(w.token, was.Generation+1)
	if now.Session != was.Session {
		r.fail("%s resumed session %q, not its own %q", w.token, now.Session, was.Session)
	}
	if now.LaunchFailures != was.LaunchFailures {
		r.fail("%s's launch_failures moved from %d to %d", w.token, was.LaunchFailures, now.LaunchFailures)
	}
	r.awaitPasses(r.daemon.count(), 2)
	if after := r.row(w.token); after.Generation != was.Generation+1 {
		r.fail("%s was relaunched again: generation %d", w.token, after.Generation)
	}
	r.pass("child %s ended at %s; the old Oh My Pi was first read gone at %s and generation %d first read at %s; it registered at contract %d in session %s; launch_failures %d; no further relaunch over two pass lines",
		child.name, marked.Format(time.RFC3339Nano), seen.firstGone.Format(time.RFC3339Nano), now.Generation, seen.firstNew.Format(time.RFC3339Nano),
		now.PluginContract, now.Session, now.LaunchFailures)
}

// initialRegistration is step 10: I's held start goes, and its first registration, from the old
// plugin, is refused and relaunched uncharged; its replacement registers at the fixed contract.
func (r *staleBackgroundLive) initialRegistration() {
	i := r.byName["I"]
	was := r.row(i.token)
	from := r.daemon.count()
	sawStale := false
	writeProofFile(r.t, r.iFlag, "go\n")
	r.await("I's relaunch after its stale first registration", staleRelaunchWithin, func() bool {
		now := r.row(i.token)
		if now.Generation == was.Generation && now.PluginContract == r.oldContract {
			sawStale = true
		}
		return now.Generation == was.Generation+1
	})
	for _, line := range r.daemon.matchingFrom(from, func(rec loggedRecord) bool { return rec.Attrs["claim"] == string(i.token) }) {
		sawStale = sawStale || sameNumber(line.Attrs["pluginContract"], uint64(r.oldContract))
	}
	if !sawStale {
		r.fail("no read of I's row and no line of the daemon shows its first registration at the old contract %d", r.oldContract)
	}
	now := r.awaitRegistered(i.token, was.Generation+1)
	if now.LaunchFailures != was.LaunchFailures {
		r.fail("I's relaunch was charged: launch_failures %d, was %d", now.LaunchFailures, was.LaunchFailures)
	}
	r.pass("I registered at contract %d at generation %d, was relaunched uncharged, and generation %d registered at contract %d",
		r.oldContract, was.Generation, now.Generation, now.PluginContract)
}

// ---- the main run's host part ----------------------------------------------------------------------

// hostRegister is the host part's step 1: the old bundles under the stand-in host re-register H's
// live claim with its session, and their boot ready is served; the host still runs 10 s later.
func (r *staleBackgroundLive) hostRegister() {
	h := r.byName["H"]
	was := r.row(h.token)
	env, workspace := r.paneEnvironment(h, was)
	r.host = r.startHost(env, workspace, r.claim(h.token))
	answer := r.host.call(r, map[string]any{"op": "start"})
	register, ready := statusOf(answer, "register"), statusOf(answer, "ready")
	if register != http.StatusOK || ready != http.StatusNoContent {
		r.fail("the bundles' register was answered %d and their ready %d; want 200 and 204", register, ready)
	}
	select {
	case <-r.host.exited:
		r.fail("the host exited after its ready: %v", r.host.err)
	case <-time.After(staleHostAliveFor):
	}
	if alive := r.host.call(r, map[string]any{"op": "alive"}); alive["alive"] != true {
		r.fail("the host answered alive %v", alive["alive"])
	}
	if now := r.row(h.token); now.Generation != was.Generation {
		r.fail("H was relaunched by the re-registration: generation %d, was %d", now.Generation, was.Generation)
	}
	r.pass("register 200, ready 204, the host still runs %s later, H kept generation %d", staleHostAliveFor, was.Generation)
}

// hostActivity is step 2: the bundle's own report names child H2, is answered 204, and H's row
// reads running.
func (r *staleBackgroundLive) hostActivity() {
	h := r.byName["H"]
	h2 := r.newChild("H2")
	r.host.h2 = h2
	r.host.call(r, map[string]any{"op": "child", "name": h2.name, "pidFile": h2.pidFile, "flagFile": h2.flagFile, "markerFile": h2.markerFile})
	r.awaitChildRunning(h2, time.Minute)
	sent := time.Now()
	answer := r.host.call(r, map[string]any{"op": "report"})
	if status := statusOf(answer, ""); status != http.StatusNoContent {
		r.fail("the bundle's report naming H2 was answered %d %v; want 204", status, answer["code"])
	}
	row := r.row(h.token)
	if !reportsRunning(row, sent) {
		r.fail("H's row reads %s after the report", row.describe())
	}
	r.pass("the bundle's report naming H2 was answered 204 and H's row reads %s", row.describe())
}

// hostFences is step 3's fences: a report with a wrong secret, another session or a malformed body
// is refused, and H's row still reads running.
func (r *staleBackgroundLive) hostFences() {
	h := r.byName["H"]
	before := r.row(h.token)
	for _, fence := range []struct {
		variant string
		status  int
	}{{"wrong-secret", http.StatusForbidden}, {"other-session", http.StatusForbidden}, {"malformed", http.StatusBadRequest}} {
		answer := r.host.call(r, map[string]any{"op": "raw-activity", "variant": fence.variant})
		if status := statusOf(answer, ""); status != fence.status {
			r.fail("a report with %s was answered %d %v; want %d", fence.variant, status, answer["code"], fence.status)
		}
	}
	after := r.row(h.token)
	if !after.ActivityBackground || !sameTime(after.ActivityAt, before.ActivityAt) || after.Generation != before.Generation {
		r.fail("H's row moved under the refused reports: was %s, now %s", before.describe(), after.describe())
	}
	r.pass("wrong secret 403, other session 403, malformed 400; H's row still reads %s", after.describe())
}

// hostReadRecord is step 3's record read: the bundle's `legion` tool's read_record, which requests
// no grant, is answered with H's issue record, as the record route answers every caller.
func (r *staleBackgroundLive) hostReadRecord() {
	read := r.host.call(r, map[string]any{"op": "tool", "name": "legion", "args": map[string]any{"op": "read_record"}})
	if statusOf(read, "") != http.StatusOK || read["isError"] != false {
		r.fail("read_record was answered %v %v (isError %v) at %v; want 200", read["status"], read["code"], read["isError"], read["route"])
	}
	if text, _ := read["text"].(string); !strings.Contains(text, r.byName["H"].issue) {
		r.fail("read_record's text does not name H's issue %s: %q", r.byName["H"].issue, text)
	}
	r.pass("read_record at %v answered 200 with H's issue record", read["route"])
}

// hostGrantRefused is step 3's grant: the bundle's `legion` tool's request_backward_move, with valid
// inputs, mints its grant first, which is refused 409 STALE_PLUGIN_CONTRACT, and it sends no
// request to the backward-move route.
func (r *staleBackgroundLive) hostGrantRefused() {
	logged := r.hostRequests()
	move := r.host.call(r, map[string]any{"op": "tool", "name": "legion", "args": map[string]any{
		"op": "request_backward_move", "to": "planning", "reason": "the stale plugin proof asks a move back to planning",
	}})
	requests := r.hostRequests()[len(logged):]
	grants := 0
	for _, request := range requests {
		route := fmt.Sprint(request["route"])
		switch {
		case route == staleGrantRoute && request["method"] == http.MethodPost:
			grants++
			if statusOf(request, "") != http.StatusConflict || request["code"] != staleRefusalCode {
				r.fail("POST %s was answered %v %v; want 409 %s", staleGrantRoute, request["status"], request["code"], staleRefusalCode)
			}
		case strings.Contains(route, "backward"):
			r.fail("the tool sent %v %s after its grant was refused", request["method"], route)
		}
	}
	if grants != 1 || move["isError"] != true {
		r.fail("the host's log holds %d grant requests for request_backward_move (isError %v): %v", grants, move["isError"], requests)
	}
	r.pass("POST %s answered 409 %s and no backward-move request: %v", staleGrantRoute, staleRefusalCode, requests)
}

// hostRefreshOnce is step 4: H1 ends; once the turn its result starts in H's pane has started and
// ended (last_turn_start past H1's marker, and H idle), the pane's own report from that turn, made
// with the secret the host's re-registration replaced, has changed nothing, and the driver ends
// H2, so the host's settled report is dated after H's last turn start. That report gives exactly
// one relaunch of H, bound to both markers.
func (r *staleBackgroundLive) hostRefreshOnce() {
	h := r.byName["H"]
	was := r.row(h.token)
	watch := r.watchLifecycle(h, h.child, r.host.h2)
	r.flag(h.child)
	h1 := r.awaitMarker(h.child)
	r.await("the turn H1's result starts in H's pane to start", staleReportWithin, func() bool {
		now := r.row(h.token)
		return now.LastTurnStart != nil && now.LastTurnStart.After(h1)
	})
	r.awaitIdle(h.token, staleReportWithin)
	if now := r.row(h.token); !now.ActivityBackground || !sameTime(now.ActivityAt, was.ActivityAt) || now.Generation != was.Generation {
		r.fail("the pane's report after H1, made with its replaced secret, reached H's row: was %s, now %s", was.describe(), now.describe())
	}
	r.flag(r.host.h2)
	h2 := r.awaitMarker(r.host.h2)
	if status := statusOf(r.host.call(r, map[string]any{"op": "report"}), ""); status != http.StatusNoContent {
		r.fail("the host's settled report was answered %d; want 204", status)
	}
	seen := watch.await(r, staleRelaunchWithin)
	r.boundToMarker(h.token, seen, h1)
	r.boundToMarker(h.token, seen, h2)
	now := r.awaitRegistered(h.token, was.Generation+1)
	r.awaitPasses(r.daemon.count(), 1)
	if after := r.row(h.token); after.Generation != was.Generation+1 {
		r.fail("H was relaunched again: generation %d", after.Generation)
	}
	r.pass("the pane's report after H1 changed nothing; H2 ended at %s; one relaunch to generation %d at contract %d, H's old Oh My Pi first read gone at %s and its next generation at %s, after both markers",
		h2.Format(time.RFC3339Nano), now.Generation, now.PluginContract, seen.firstGone.Format(time.RFC3339Nano), seen.firstNew.Format(time.RFC3339Nano))
}

// hostOldGeneration is step 5: the driver delivers H's new process one task, whose prompt the
// stand-in answers with an `async` bash call that starts child H3, and H's row reads running at its
// new generation. The host then emits one turn, whose session_stop makes the old bundle send its
// turn-end report naming no job, with the secret of H's old generation: 403, and the row still
// reads running, its activity_at unchanged.
func (r *staleBackgroundLive) hostOldGeneration() {
	h := r.byName["H"]
	gen := r.row(h.token).Generation
	h3 := r.newChild("H3")
	marker := "STALE-H3-" + randomSuffix(r.t)
	r.workers.callTool(promptCarrying(marker), "bash", map[string]any{"command": h3.command(), "async": true})
	r.awaitIdle(h.token, staleReportWithin)
	sent := time.Now()
	r.deliver(h.token, "Run the second background check. "+marker)
	r.awaitChildRunning(h3, time.Minute)
	running := r.awaitReport(h, "async-job", sent, staleReportWithin)
	if running.Generation != gen {
		r.fail("H's running report is at generation %d, not its new %d", running.Generation, gen)
	}
	answer := r.host.call(r, map[string]any{"op": "turn"})
	if status := statusOf(answer, ""); status != http.StatusForbidden {
		r.fail("the old generation's turn-end report was answered %d %v; want 403", status, answer["code"])
	}
	after := r.row(h.token)
	if after.Generation != gen || !reportsRunning(after, sent) || !sameTime(after.ActivityAt, running.ActivityAt) {
		r.fail("H's row at generation %d moved under the old generation's report: was %s, now %s", gen, running.describe(), after.describe())
	}
	r.watchLifecycle(h, h3)
	r.flag(h3)
	r.pass("the old generation's zero-work turn-end report was answered 403; generation %d's row still reads %s", gen, after.describe())
}

// noRefusal is step 6: from the fixed daemon's boot to now, it refused no ready and no activity
// report of W, R, D or H as a call on another plugin contract.
func (r *staleBackgroundLive) noRefusal() {
	tokens := map[string]bool{}
	for _, name := range []string{"W", "R", "D", "H"} {
		tokens[string(r.byName[name].token)] = true
	}
	refused := r.daemon.matchingFrom(0, func(rec loggedRecord) bool {
		route := fmt.Sprint(rec.Attrs["route"])
		return rec.Message == staleRefusalMessage && tokens[fmt.Sprint(rec.Attrs["claim"])] &&
			(route == "/legion/v1/claims/ready" || route == "/legion/v1/claims/activity")
	})
	if len(refused) != 0 {
		r.fail("%d refusals of a drained route: %v", len(refused), recordAttrs(refused))
	}
	r.pass("no refusal of claims/ready or claims/activity for W, R, D or H in the fixed daemon's %d lines", r.daemon.count())
}

// ---- the failed-read run ---------------------------------------------------------------------------

// faultBootHold is the failed-read run's step 1: under the old daemon F's task started child F1 and
// F's row read running (underTheOldDaemon); the faulted fixed daemon's boot holds F as background.
func (r *staleBackgroundLive) faultBootHold() {
	f := r.byName["F"]
	line := r.awaitLogFrom("F's boot hold line", 0, staleSweepWithin, holdLine(f.token, "background", "boot"))
	if now := r.row(f.token); now.Generation != r.before[f.token].Generation {
		r.fail("F was relaunched at the boot: generation %d, was %d", now.Generation, r.before[f.token].Generation)
	}
	if !r.childRunning(f.child) {
		r.fail("child F1 ended at the boot")
	}
	r.holdMark = r.daemon.count()
	r.pass("F's row read %s under the old daemon; the faulted daemon's boot held it: %v", r.before[f.token].describe(), line.Attrs)
}

// readFailedHold is step 2: once the fault file exists, F's hold line names read-failed and the
// overlay's error within two pass lines, which show the sweep still read the claims; F keeps its
// generation and child F1 runs.
func (r *staleBackgroundLive) readFailedHold() {
	f := r.byName["F"]
	r.faultMark = r.daemon.count()
	writeProofFile(r.t, r.faultFile, "the failed-read run's fault\n")
	var line *loggedRecord
	r.await("F's hold line naming read-failed", 2*staleSweepWithin, func() bool {
		line = r.daemon.firstAfter(r.faultMark, holdLine(f.token, "read-failed", ""))
		if line == nil && len(r.daemon.matchingFrom(r.faultMark, passLine)) >= 2 {
			r.fail("two pass lines went by after the fault file and F wrote no read-failed hold line")
		}
		return line != nil
	})
	if !strings.Contains(fmt.Sprint(line.Attrs["error"]), staleFaultFile) {
		r.fail("F's read-failed hold line names the error %v, not the overlay's", line.Attrs["error"])
	}
	if passes := len(r.daemon.matchingFrom(r.faultMark, passLine)); passes == 0 {
		r.await("a pass line after the fault file", staleSweepWithin, func() bool { return len(r.daemon.matchingFrom(r.faultMark, passLine)) > 0 })
	}
	if now := r.row(f.token); now.Generation != r.before[f.token].Generation {
		r.fail("F was relaunched while its activity read failed: generation %d", now.Generation)
	}
	if !r.childRunning(f.child) {
		r.fail("child F1 ended while F's read failed")
	}
	r.pass("F's hold line says read-failed with %q; F kept generation %d; child F1 runs; the sweep still posts its pass line", line.Attrs["error"], r.before[f.token].Generation)
}

// readFailedMarker is step 3: F1 ends and the turn its result starts records a settled report on F's
// row; over two pass lines after that turn's end F keeps its generation, and every hold line of F
// since the fault file names read-failed.
func (r *staleBackgroundLive) readFailedMarker() {
	f := r.byName["F"]
	r.f1Watch = r.watchLifecycle(f, f.child)
	r.flag(f.child)
	r.f1Marked = r.awaitMarker(f.child)
	var settled staleRow
	r.await("F's settled report after F1", staleReportWithin, func() bool {
		settled = r.row(f.token)
		return !settled.ActivityBackground && settled.ActivityAt != nil && settled.ActivityAt.After(r.f1Marked) && settled.Generation == r.before[f.token].Generation
	})
	r.awaitIdle(f.token, staleReportWithin)
	r.awaitPasses(r.daemon.count(), 2)
	if now := r.row(f.token); now.Generation != r.before[f.token].Generation {
		r.fail("F was relaunched while its activity read failed: generation %d", now.Generation)
	}
	for _, line := range r.daemon.matchingFrom(r.faultMark, holdLine(f.token, "", "")) {
		if line.Attrs["hold"] != "read-failed" {
			r.fail("F's hold line after the fault file says %v: %v", line.Attrs["hold"], line.Attrs)
		}
	}
	r.pass("F1 ended at %s; F's row reads %s; over two pass lines F kept generation %d, every hold line read-failed",
		r.f1Marked.Format(time.RFC3339Nano), settled.describe(), r.before[f.token].Generation)
}

// readRecovered is step 4: once the fault file goes, exactly one relaunch of F follows, bound to
// F1's marker through the lifecycle watch started at F1's flag, and F's new process registers at
// the fixed contract.
func (r *staleBackgroundLive) readRecovered() {
	f := r.byName["F"]
	was := r.row(f.token)
	if err := os.Remove(r.faultFile); err != nil {
		r.t.Fatal(err)
	}
	seen := r.f1Watch.await(r, staleRelaunchWithin)
	r.boundToMarker(f.token, seen, r.f1Marked)
	now := r.awaitRegistered(f.token, was.Generation+1)
	r.awaitPasses(r.daemon.count(), 1)
	if after := r.row(f.token); after.Generation != was.Generation+1 {
		r.fail("F was relaunched again: generation %d", after.Generation)
	}
	r.pass("one relaunch to generation %d at contract %d; F's old Oh My Pi first read gone at %s, after F1's marker %s",
		now.Generation, now.PluginContract, seen.firstGone.Format(time.RFC3339Nano), r.f1Marked.Format(time.RFC3339Nano))
}

// ---- how a check runs and fails ----------------------------------------------------------------------

// step runs one check. Its line is `check <name>: pass <detail>` (pass) or `... fail <detail>`
// (fail); a wait or read inside it that fails the test prints the fail line here, naming the
// test log, so every failed run names the check it stopped at.
func (r *staleBackgroundLive) step(name string, body func()) {
	r.current, r.printed = name, false
	defer func() {
		if r.t.Failed() && !r.printed {
			r.line("fail", "a wait or read inside the check failed; the test log above names it")
		}
	}()
	body()
	if !r.printed {
		r.t.Fatalf("check %s printed no line", name)
	}
}

func (r *staleBackgroundLive) pass(format string, args ...any) {
	r.line("pass", fmt.Sprintf(format, args...))
}

// fail ends the run at the check in progress.
func (r *staleBackgroundLive) fail(format string, args ...any) {
	r.t.Helper()
	detail := fmt.Sprintf(format, args...)
	r.line("fail", detail)
	r.t.Fatalf("check %s: %s", r.current, detail)
}

// void ends the run at the check in progress as a race the pacing did not give, which the script
// answers with exit 2 rather than a failure.
func (r *staleBackgroundLive) void(format string, args ...any) {
	r.t.Helper()
	detail := fmt.Sprintf(format, args...)
	r.line("void", detail)
	r.t.Fatalf("check %s: void: %s", r.current, detail)
}

// line prints one check line, to stdout and to checks.txt in the evidence directory.
func (r *staleBackgroundLive) line(verdict, detail string) {
	text := fmt.Sprintf("check %s: %s %s", r.current, verdict, detail)
	fmt.Println(text)
	r.printed = true
	if file, err := os.OpenFile(filepath.Join(r.evidence, "checks.txt"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		_, _ = fmt.Fprintln(file, text)
		_ = file.Close()
	}
}

// ---- what the steps drive -----------------------------------------------------------------------------

func (r *staleBackgroundLive) tokens() []claim.Token {
	tokens := make([]claim.Token, 0, len(r.order))
	for _, w := range r.order {
		tokens = append(tokens, w.token)
	}
	return tokens
}

// claimIfAny is token as the operator's claim listing shows it now, and whether the daemon holds it.
func (r *staleBackgroundLive) claimIfAny(token claim.Token) (api.OperatorClaim, bool) {
	for _, held := range r.d.claims() {
		if held.Token == token {
			return held, true
		}
	}
	return api.OperatorClaim{}, false
}

// deliver gives the claim one task of the operator's own, through the route `legion claims
// deliver` posts to, as busy_relaunch_live_test.go's deliver does.
func (r *staleBackgroundLive) deliver(token claim.Token, task string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver", api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK {
		r.t.Fatalf("deliver %q to %s = %d %s, want 200", task, token, status, body)
	}
}

// flag creates the child's flag, which lets it end.
func (r *staleBackgroundLive) flag(child *staleChild) {
	writeProofFile(r.t, child.flagFile, "end\n")
	r.note("created %s's flag at %s", child.name, time.Now().Format(time.RFC3339Nano))
}

// awaitMarker waits for the child's marker and answers the finish time it holds.
func (r *staleBackgroundLive) awaitMarker(child *staleChild) time.Time {
	r.t.Helper()
	var at time.Time
	r.await("child "+child.name+"'s marker", time.Minute, func() bool {
		data, err := os.ReadFile(child.markerFile)
		if err != nil {
			return false
		}
		at, err = time.Parse(time.RFC3339Nano, strings.TrimSpace(string(data)))
		if err != nil {
			r.t.Fatalf("child %s's marker %q is no time: %v", child.name, data, err)
		}
		return true
	})
	r.note("child %s's marker says %s", child.name, at.Format(time.RFC3339Nano))
	return at
}

// awaitChildRunning waits for the child to write its pid and answers once that process runs.
func (r *staleBackgroundLive) awaitChildRunning(child *staleChild, within time.Duration) {
	r.t.Helper()
	r.await("child "+child.name+" to run", within, func() bool { return r.childRunning(child) })
}

// childRunning is whether the child's process runs and has not written its marker.
func (r *staleBackgroundLive) childRunning(child *staleChild) bool {
	if _, err := os.Stat(child.markerFile); err == nil {
		return false
	}
	_, alive := childProcess(child)
	return alive
}

// childProcess is the pid the child wrote, 0 before it wrote one, and whether that process runs
// and is no zombie.
func childProcess(child *staleChild) (int, bool) {
	data, err := os.ReadFile(child.pidFile)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0, false
	}
	state, _, ok := procStat(pid)
	return pid, ok && state != "Z"
}

// awaitReport waits until the claim's row holds a report at its current generation, at or after
// since and at or after its last turn start, naming kind among its running kinds, as
// busy_relaunch_live_test.go's awaitReported reads one, and answers that row.
func (r *staleBackgroundLive) awaitReport(w *staleWorker, kind string, since time.Time, within time.Duration) staleRow {
	r.t.Helper()
	var row staleRow
	r.await(fmt.Sprintf("%s's report to name %s running", w.token, kind), within, func() bool {
		row = r.row(w.token)
		if !row.ActivityBackground || row.ActivityAt == nil || !slices.Contains(strings.Split(row.ActivityKinds, ","), kind) {
			return false
		}
		if row.LastTurnStart != nil && row.ActivityAt.Before(row.LastTurnStart.Truncate(time.Microsecond)) {
			return false
		}
		return !row.ActivityAt.Before(since.Truncate(time.Microsecond))
	})
	r.note("%s's row: %s", w.token, row.describe())
	return row
}

// awaitIdle waits until the claim reads ready or idle with no task, steadily for liveSettle (an
// implementer's turn can run on once past its prompt's result), and answers when it first read so.
func (r *staleBackgroundLive) awaitIdle(token claim.Token, within time.Duration) time.Time {
	r.t.Helper()
	var since time.Time
	r.await(string(token)+" to read idle", within, func() bool {
		held := r.claim(token)
		if held.Pending != nil || (held.State != string(supervise.StateReady) && held.State != string(supervise.StateIdle)) {
			since = time.Time{}
			return false
		}
		if since.IsZero() {
			since = time.Now()
		}
		return time.Since(since) >= liveSettle
	})
	return since
}

// awaitRegistered waits until the claim's process at generation gen has registered at the fixed
// contract, and answers its row.
func (r *staleBackgroundLive) awaitRegistered(token claim.Token, gen uint64) staleRow {
	r.t.Helper()
	var row staleRow
	r.await(fmt.Sprintf("%s's generation %d to register at contract %d", token, gen, r.fixedContract), paneReady, func() bool {
		row = r.row(token)
		if row.Generation > gen {
			r.fail("%s moved past generation %d to %d", token, gen, row.Generation)
		}
		return row.Generation == gen && row.PluginContract == r.fixedContract && live(row.State)
	})
	return row
}

// awaitPasses waits for n pass lines of the stale-plugin lane from the mark from on.
func (r *staleBackgroundLive) awaitPasses(from, n int) {
	r.t.Helper()
	r.await(fmt.Sprintf("%d pass lines of the stale-plugin lane", n), time.Duration(n)*staleSweepWithin, func() bool {
		return len(r.daemon.matchingFrom(from, passLine)) >= n
	})
}

// awaitHeld waits for the stand-in to take the held request.
func (r *staleBackgroundLive) awaitHeld(held *heldRequest, what string, within time.Duration) {
	r.t.Helper()
	select {
	case <-held.arrived:
	case <-time.After(within):
		r.t.Fatalf("timed out after %s waiting for %s", within, what)
	}
}

// publishMessage publishes one Envoy message to the session as its listener relays one: a frame of
// its durable consumer on the session's relay subject, the subject paneListenerHandler answered
// its registration with, and waits for the session's `done`, which says the message was written.
func (r *staleBackgroundLive) publishMessage(session, text string) {
	t := r.t
	conn := testnats.Connect(t, r.natsURL)
	id := "stale-race-" + randomSuffix(t)
	data, err := json.Marshal(map[string]any{
		"event_id": id, "source": "agent", "source_event_id": "agent.stale-plugin-driver." + id,
		"topic": idleRigAgentSubjectPrefix + session, "dedupe_key": "agent." + session + "." + id,
		"issued_at": time.Now().UnixMilli(), "payload_summary": text, "trace_id": id,
	})
	if err != nil {
		t.Fatal(err)
	}
	msg := nats.NewMsg(idleRigDeliverSubjectPrefix + session)
	msg.Data = data
	msg.Header.Set("Envoy-Subject", idleRigAgentSubjectPrefix+session)
	msg.Header.Set(idleRigStreamSeqHeader, "1")
	msg.Header.Set("Envoy-Stream-Id", "standin-stream")
	msg.Header.Set("Envoy-Delivered", "1")
	msg.Header.Set("Envoy-Stored-At", time.Now().UTC().Format(time.RFC3339Nano))
	msg.Reply = nats.NewInbox()
	replies, err := conn.SubscribeSync(msg.Reply)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.PublishMsg(msg); err != nil {
		t.Fatalf("publish the race's message to %s: %v", session, err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		reply, err := replies.NextMsg(time.Until(deadline))
		if err != nil {
			t.Fatalf("session %s did not answer the race's message done: %v", session, err)
		}
		if string(reply.Data) == idleRigRelayDone {
			r.note("published the race's message to session %s; it answered done", session)
			return
		}
	}
}

// replacement is what watchLifecycle read of one claim: the generation and the Oh My Pi process it
// watched, and the first read that found that process gone and the first read of the row at the
// next generation.
type replacement struct {
	oldGeneration uint64
	pid           int
	firstGone     time.Time
	firstNew      time.Time
	ahead         uint64
	moved         chan struct{}
	mu            sync.Mutex
}

// lifecycleRead is one line of lifecycle.jsonl: one read of a claim's row and of the processes a
// check binds to its children.
type lifecycleRead struct {
	At                     time.Time        `json:"at"`
	Claim                  claim.Token      `json:"claim"`
	Role                   claim.Role       `json:"role"`
	Worker                 string           `json:"worker"`
	Generation             uint64           `json:"generation"`
	State                  string           `json:"state"`
	PanePID                int              `json:"panePid"`
	OmpPID                 int              `json:"ompPid"`
	OmpAlive               bool             `json:"ompAlive"`
	Children               []lifecycleChild `json:"children"`
	ActivityAt             *time.Time       `json:"activityAt"`
	ActivityBackground     bool             `json:"activityBackground"`
	ActivityKinds          string           `json:"activityKinds"`
	ActivityNextReminderAt *time.Time       `json:"activityNextReminderAt"`
	ReadError              string           `json:"readError,omitempty"`
}

// lifecycleChild is one child as a lifecycle read finds it: its pid, whether that process runs,
// and whether it has written its marker.
type lifecycleChild struct {
	Name   string `json:"name"`
	PID    int    `json:"pid"`
	Alive  bool   `json:"alive"`
	Marked bool   `json:"marked"`
}

// watchLifecycle starts, before the driver creates a child's flag, the reads that bind that child
// to its claim's process: every 200 ms until the test ends it reads the claim's row and the
// processes (/proc/<pid>) of the claim's current Oh My Pi, found under the pane's recorded pid, and
// of each child, and appends each read to lifecycle.jsonl. It keeps the first read that found that
// Oh My Pi gone and the first read of the row at its next generation, so each comes within 200 ms
// of the change it reads; a marker whose time comes before both is a child that ended before the
// replacement.
func (r *staleBackgroundLive) watchLifecycle(w *staleWorker, children ...*staleChild) *replacement {
	row := r.row(w.token)
	pid, ticks := ompUnder(r.omp, row.panePID)
	if pid == 0 {
		pid, ticks = row.panePID, row.paneTicks
	}
	if !procRunning(pid, ticks) {
		r.t.Fatalf("%s's Oh My Pi process %d is not running when its lifecycle is to be watched", w.token, pid)
	}
	seen := &replacement{oldGeneration: row.Generation, pid: pid, moved: make(chan struct{})}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		for {
			now := time.Now()
			read := lifecycleRead{At: now, Claim: w.token, Role: claim.RoleImplementer, Worker: w.name, PanePID: row.panePID,
				OmpPID: pid, OmpAlive: procRunning(pid, ticks)}
			current, err := r.queryRow(w.token)
			if err != nil {
				read.ReadError = err.Error()
			} else {
				read.Generation, read.State = current.Generation, current.State
				read.ActivityAt, read.ActivityBackground = current.ActivityAt, current.ActivityBackground
				read.ActivityKinds, read.ActivityNextReminderAt = current.ActivityKinds, current.ActivityNextReminderAt
			}
			for _, child := range children {
				pid, alive := childProcess(child)
				_, marked := os.Stat(child.markerFile)
				read.Children = append(read.Children, lifecycleChild{Name: child.name, PID: pid, Alive: alive, Marked: marked == nil})
			}
			r.appendEvidence("lifecycle.jsonl", read)
			seen.mu.Lock()
			if seen.firstGone.IsZero() && !read.OmpAlive {
				seen.firstGone = now
			}
			if err == nil && seen.firstNew.IsZero() && current.Generation > seen.oldGeneration {
				seen.firstNew, seen.ahead = now, current.Generation-seen.oldGeneration
			}
			if !seen.firstGone.IsZero() && !seen.firstNew.IsZero() {
				select {
				case <-seen.moved:
				default:
					close(seen.moved)
				}
			}
			seen.mu.Unlock()
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
		}
	}()
	r.t.Cleanup(func() {
		close(stop)
		<-done
	})
	return seen
}

// await waits until the watch has read both the old process gone and the row at the next
// generation, and answers what it read.
func (w *replacement) await(r *staleBackgroundLive, within time.Duration) *replacement {
	r.t.Helper()
	select {
	case <-w.moved:
	case <-time.After(within):
		w.mu.Lock()
		gone, moved := w.firstGone, w.firstNew
		w.mu.Unlock()
		r.fail("no relaunch within %s from generation %d: Oh My Pi %d first read gone %v, next generation first read %v", within, w.oldGeneration, w.pid, gone, moved)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ahead != 1 {
		r.fail("the row moved from generation %d by %d, not by one relaunch", w.oldGeneration, w.ahead)
	}
	return w
}

// boundToMarker holds that the child's marker came before the replacement: the first read that
// found the old Oh My Pi process gone and the first read of the row at its next generation both
// come after the marker's time.
func (r *staleBackgroundLive) boundToMarker(token claim.Token, seen *replacement, marked time.Time) {
	r.t.Helper()
	if !seen.firstGone.After(marked) {
		r.fail("%s's old Oh My Pi %d was first read gone at %s, and the marker says %s", token, seen.pid, seen.firstGone.Format(time.RFC3339Nano), marked.Format(time.RFC3339Nano))
	}
	if !seen.firstNew.After(marked) {
		r.fail("%s's row was first read at generation %d at %s, and the marker says %s", token, seen.oldGeneration+1, seen.firstNew.Format(time.RFC3339Nano), marked.Format(time.RFC3339Nano))
	}
}

// ---- the claim row --------------------------------------------------------------------------------

// staleRow is one claim's row as the checks read it, through SQL: the columns the hold rule reads
// and the ones a relaunch moves.
type staleRow struct {
	Token                  string     `json:"token"`
	Generation             uint64     `json:"generation"`
	State                  string     `json:"state"`
	PluginContract         int        `json:"pluginContract"`
	LaunchFailures         int        `json:"launchFailures"`
	Session                string     `json:"session"`
	ActivityAt             *time.Time `json:"activityAt"`
	ActivityBackground     bool       `json:"activityBackground"`
	ActivityKinds          string     `json:"activityKinds"`
	ActivityNextReminderAt *time.Time `json:"activityNextReminderAt"`
	LastTurnStart          *time.Time `json:"lastTurnStart"`
	Locator                string     `json:"locator"`
	panePID                int
	paneTicks              uint64
}

func (s staleRow) describe() string {
	at, turn := "none", "none"
	if s.ActivityAt != nil {
		at = s.ActivityAt.Format(time.RFC3339Nano)
	}
	if s.LastTurnStart != nil {
		turn = s.LastTurnStart.Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("generation %d %s contract %d, report at %s running %t kinds %q, last turn start %s",
		s.Generation, s.State, s.PluginContract, at, s.ActivityBackground, s.ActivityKinds, turn)
}

// row reads the claim's row and appends it to rows.jsonl in the evidence directory.
func (r *staleBackgroundLive) row(token claim.Token) staleRow {
	r.t.Helper()
	row, err := r.queryRow(token)
	if err != nil {
		r.t.Fatalf("read %s's row: %v", token, err)
	}
	r.appendEvidence("rows.jsonl", struct {
		At time.Time `json:"at"`
		staleRow
	}{time.Now(), row})
	return row
}

// queryRow is the claim's row, read through SQL; lifecycle reads take it from a goroutine of their
// own, which may not end the test.
func (r *staleBackgroundLive) queryRow(token claim.Token) (staleRow, error) {
	var row staleRow
	var generation, contract, failures int64
	var session, locator *string
	if err := r.st.Pool().QueryRow(context.Background(), `select generation, state, plugin_contract, launch_failures, session,
		activity_at, activity_background, activity_kinds, activity_next_reminder_at, last_turn_start, locator::text
		from claims where token = $1`, string(token)).Scan(
		&generation, &row.State, &contract, &failures, &session, &row.ActivityAt, &row.ActivityBackground, &row.ActivityKinds,
		&row.ActivityNextReminderAt, &row.LastTurnStart, &locator); err != nil {
		return staleRow{}, err
	}
	row.Token, row.Generation, row.PluginContract, row.LaunchFailures = string(token), uint64(generation), int(contract), int(failures)
	if session != nil {
		row.Session = *session
	}
	if locator != nil {
		row.Locator = *locator
		var loc struct {
			Incarnation string `json:"incarnation"`
		}
		if json.Unmarshal([]byte(*locator), &loc) == nil {
			pid, ticks, _ := strings.Cut(loc.Incarnation, ":")
			row.panePID, _ = strconv.Atoi(pid)
			row.paneTicks, _ = strconv.ParseUint(ticks, 10, 64)
		}
	}
	return row, nil
}

// appendEvidence appends value, as one JSON line, to the file name in the run's evidence
// directory. Reads from several goroutines append through one lock, so no line is cut by another.
func (r *staleBackgroundLive) appendEvidence(name string, value any) {
	line, err := json.Marshal(value)
	if err != nil {
		return
	}
	r.evidenceMu.Lock()
	defer r.evidenceMu.Unlock()
	if file, err := os.OpenFile(filepath.Join(r.evidence, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		_, _ = file.Write(append(line, '\n'))
		_ = file.Close()
	}
}

// reportsRunning is whether the row holds a running async job's report at or after since.
func reportsRunning(row staleRow, since time.Time) bool {
	return row.ActivityBackground && row.ActivityAt != nil && !row.ActivityAt.Before(since.Truncate(time.Microsecond)) &&
		slices.Contains(strings.Split(row.ActivityKinds, ","), "async-job")
}

// live is whether a claim state is one of a registered process's.
func live(state string) bool {
	return state == string(supervise.StateReady) || state == string(supervise.StateIdle) || state == string(supervise.StateWorking)
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// sameNumber is whether a decoded log attribute (a float64, decodeAttr's rule) is n.
func sameNumber(attr any, n uint64) bool {
	number, ok := attr.(float64)
	return ok && number == float64(n)
}

// holdLine matches the fixed daemon's hold line of token, with hold and trigger where each is not "".
func holdLine(token claim.Token, hold, trigger string) func(loggedRecord) bool {
	return func(rec loggedRecord) bool {
		return rec.Message == staleHoldMessage && rec.Attrs["claim"] == string(token) &&
			(hold == "" || rec.Attrs["hold"] == hold) && (trigger == "" || rec.Attrs["trigger"] == trigger)
	}
}

// passLine matches the stale-plugin lane's pass line.
func passLine(rec loggedRecord) bool { return rec.Message == stalePassMessage }

// ---- processes -----------------------------------------------------------------------------------------

// procStat is the state letter, the parent and the start ticks of pid, from /proc/<pid>/stat, and
// whether it read.
func procStat(pid int) (string, uint64, bool) {
	state, _, ticks, ok := procStatParent(pid)
	return state, ticks, ok
}

func procStatParent(pid int) (string, int, uint64, bool) {
	if pid <= 0 {
		return "", 0, 0, false
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", 0, 0, false
	}
	end := bytes.LastIndexByte(data, ')')
	if end < 0 {
		return "", 0, 0, false
	}
	// After the comm, field 3 of the line (the state) is fields[0], the parent fields[1] and the
	// start ticks, field 22, fields[19].
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) < 20 {
		return "", 0, 0, false
	}
	parent, _ := strconv.Atoi(fields[1])
	ticks, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return "", 0, 0, false
	}
	return fields[0], parent, ticks, true
}

// procRunning is whether pid is the process started at ticks and is no zombie.
func procRunning(pid int, ticks uint64) bool {
	state, started, ok := procStat(pid)
	return ok && state != "Z" && started == ticks
}

// ompUnder is the process under the pane process panePID that runs the Oh My Pi binary omp (its
// /proc/<pid>/exe), and that process's start ticks; 0 where none runs.
func ompUnder(omp string, panePID int) (int, uint64) {
	real, err := filepath.EvalSymlinks(omp)
	if err != nil {
		return 0, 0
	}
	children := map[int][]int{}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, 0
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if _, parent, _, ok := procStatParent(pid); ok {
			children[parent] = append(children[parent], pid)
		}
	}
	queue := []int{panePID}
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		if exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); err == nil && exe == real {
			_, ticks, _ := procStat(pid)
			return pid, ticks
		}
		queue = append(queue, children[pid]...)
	}
	return 0, 0
}

// paneEnvironment is the environment H's Oh My Pi was launched with, read from that process under
// its pane (/proc/<pid>/environ of ompUnder), with this process's PATH, so the host finds bun; and
// the workspace it works in.
func (r *staleBackgroundLive) paneEnvironment(h *staleWorker, row staleRow) ([]string, string) {
	t := r.t
	pid, _ := ompUnder(r.omp, row.panePID)
	if pid == 0 {
		t.Fatalf("no process under %s's pane %d runs %s", h.token, row.panePID, r.omp)
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		t.Fatalf("read the environment of %s's Oh My Pi %d: %v", h.token, pid, err)
	}
	var env []string
	workspace := ""
	for _, entry := range strings.Split(string(data), "\x00") {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || name == "PATH" {
			continue
		}
		if name == "LEGION_WORKSPACE" {
			workspace = value
		}
		env = append(env, entry)
	}
	if workspace == "" {
		t.Fatalf("%s's Oh My Pi %d was launched with no LEGION_WORKSPACE", h.token, pid)
	}
	r.note("the host takes the launch environment of %s's Oh My Pi %d, %d variables", h.token, pid, len(env))
	return append(env, "PATH="+os.Getenv("PATH")), workspace
}

// ---- the daemon's JSON log -------------------------------------------------------------------------------

// daemonLogTap is an external daemon's stdout and stderr: each byte to its evidence file, and each
// JSON line (`legion start` logs through slog's JSON handler) decoded into a record a step reads
// back: the message, its attributes, numbers as float64 (decodeAttr's rule), and its own time.
// Each hold, pass, wake and relaunch line goes to daemon-lines.jsonl too, naming its side.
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
		var fields map[string]any
		if json.Unmarshal(d.pending[:end], &fields) == nil {
			at, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(fields["time"]))
			message := fmt.Sprint(fields["msg"])
			delete(fields, "time")
			delete(fields, "level")
			delete(fields, "msg")
			record := loggedRecord{Message: message, Attrs: fields, at: at}
			d.kept.keep(record)
			if lowered := strings.ToLower(message); message == staleHoldMessage || message == stalePassMessage ||
				strings.Contains(lowered, "wake") || strings.Contains(lowered, "relaunch") {
				d.r.appendEvidence("daemon-lines.jsonl", map[string]any{"at": at, "side": d.side, "msg": message, "attrs": fields})
			}
		}
		d.pending = d.pending[end+1:]
	}
}

// ---- the fronts the daemon and its panes share --------------------------------------------------------

// staleEnvoy is the one Envoy URL the tmux runtime tells the daemon and every pane: the daemon's
// own calls (Go's client, which names itself Go-http-client) go to the noticeListener, and every
// other call, a pane's plugin's or the host's, to paneListenerHandler.
type staleEnvoy struct {
	notices *noticeListener
	panes   http.Handler
}

func (e *staleEnvoy) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if strings.HasPrefix(req.UserAgent(), "Go-http-client/") {
		e.notices.ServeHTTP(w, req)
		return
	}
	e.panes.ServeHTTP(w, req)
}

// staleDispatchFront is the Dispatch URL the tmux runtime tells the daemon and every pane: the
// daemon's own calls (its client names itself `legion-daemon/<release>`) go to the run's board,
// which answers the calls a workflow daemon makes; a pane's call is answered 404, as Dispatch
// answers what it does not hold, and logged, since the board fails the test on a call it does not
// model and the proof reads nothing a pane asks Dispatch.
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

// ---- the host -------------------------------------------------------------------------------------------

// staleHost is scripts/e2e/stale-plugin-background-host.ts, the old side's packed pi-envoy and
// pi-legion under the stand-in host, driven over its JSON lines: one request a line on stdin, one
// answer a line on stdout, matched by id.
type staleHost struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	lines  chan map[string]any
	exited chan struct{}
	err    error
	next   int
	// requestLog is the host's log of every request the bundles made of the daemon, one JSON line
	// each (method, route, status, code), and h2 the child its job snapshot names.
	requestLog string
	h2         *staleChild
}

// startHost starts the host with H's launch environment and the four variables of its own, in H's
// workspace, and waits for its first line, `{"ready":true}`.
func (r *staleBackgroundLive) startHost(env []string, workspace string, h api.OperatorClaim) *staleHost {
	t := r.t
	bundles := os.Getenv(staleHostBundlesEnv)
	if bundles == "" {
		t.Fatalf("%s is unset; scripts/e2e/stale-plugin-background.sh sets it", staleHostBundlesEnv)
	}
	host := &staleHost{lines: make(chan map[string]any, 16), exited: make(chan struct{}),
		requestLog: filepath.Join(r.evidence, "host-requests.jsonl")}
	host.cmd = exec.Command("bun", "--preload", filepath.Join(r.root, "scripts", "e2e", "lib", "stale-plugin-background-host-stub.ts"),
		filepath.Join(r.root, "scripts", "e2e", "stale-plugin-background-host.ts"))
	host.cmd.Dir = workspace
	host.cmd.Env = append(env,
		staleHostBundlesEnv+"="+bundles,
		"STALE_PLUGIN_HOST_REQUEST_LOG="+host.requestLog,
		"STALE_PLUGIN_HOST_SESSION_ID="+h.Session,
		"STALE_PLUGIN_HOST_SESSION_FILE="+h.SessionFile)
	stderr, err := os.OpenFile(filepath.Join(r.evidence, "host.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stderr.Close() })
	host.cmd.Stderr = stderr
	stdout, err := host.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if host.stdin, err = host.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := host.cmd.Start(); err != nil {
		t.Fatalf("start the host: %v", err)
	}
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 1<<20), 1<<20)
		for scanner.Scan() {
			var answer map[string]any
			if json.Unmarshal(scanner.Bytes(), &answer) == nil {
				host.lines <- answer
			}
		}
		host.err = host.cmd.Wait()
		close(host.exited)
	}()
	t.Cleanup(func() {
		_ = host.stdin.Close()
		select {
		case <-host.exited:
		case <-time.After(20 * time.Second):
			_ = host.cmd.Process.Kill()
		}
	})
	select {
	case first := <-host.lines:
		if first["ready"] != true {
			t.Fatalf("the host's first line is %v, not its ready", first)
		}
		r.note("the host runs as process %v in %s, session %s", first["pid"], workspace, h.Session)
	case <-host.exited:
		r.fail("the host exited before its first line: %v; see host.log in %s", host.err, r.evidence)
	case <-time.After(staleHostWithin):
		t.Fatalf("the host printed no ready line within %s", staleHostWithin)
	}
	return host
}

// call sends one request and answers the host's answer to it. A host that exits first fails the
// check in progress with its exit: the old bundle's stop callback ends it with status 1.
func (h *staleHost) call(r *staleBackgroundLive, request map[string]any) map[string]any {
	r.t.Helper()
	h.next++
	id := strconv.Itoa(h.next)
	request["id"] = id
	line, err := json.Marshal(request)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := h.stdin.Write(append(line, '\n')); err != nil {
		r.fail("write %v to the host: %v", request["op"], err)
	}
	deadline := time.After(staleHostWithin)
	for {
		select {
		case answer := <-h.lines:
			if answer["id"] != id {
				continue
			}
			if answer["ok"] != true {
				r.fail("the host failed %v: %v", request["op"], answer["error"])
			}
			r.note("host %v: %v", request["op"], answer)
			return answer
		case <-h.exited:
			r.fail("the host exited during %v: %v; see host.log in %s", request["op"], h.err, r.evidence)
		case <-deadline:
			r.t.Fatalf("the host did not answer %v within %s", request["op"], staleHostWithin)
		}
	}
}

// close closes the host's stdin, which runs its session_shutdown, and waits for it to exit.
func (h *staleHost) close(r *staleBackgroundLive) {
	if h == nil {
		return
	}
	_ = h.stdin.Close()
	select {
	case <-h.exited:
		r.note("the host exited: %v", h.err)
	case <-time.After(20 * time.Second):
		r.note("the host did not exit within 20 s of its stdin closing")
	}
}

// hostRequests is every line of the host's request log so far.
func (r *staleBackgroundLive) hostRequests() []map[string]any {
	data, err := os.ReadFile(r.host.requestLog)
	if err != nil && !os.IsNotExist(err) {
		r.t.Fatalf("read the host's request log: %v", err)
	}
	var requests []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var request map[string]any
		if line != "" && json.Unmarshal([]byte(line), &request) == nil {
			requests = append(requests, request)
		}
	}
	return requests
}

// statusOf is the HTTP status an answer names: the answer's own `status`, or, given key, the
// status of its member key.
func statusOf(answer map[string]any, key string) int {
	from := answer
	if key != "" {
		member, ok := answer[key].(map[string]any)
		if !ok {
			return 0
		}
		from = member
	}
	status, _ := from["status"].(float64)
	return int(status)
}
