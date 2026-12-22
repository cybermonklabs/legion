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

// The fixed daemon's lines the checks read are the untagged unit tests' own (replacementHeldLine
// and stalePassLine of stale_plugin_hold_test.go, and the kind driver's noInstallStaleRefused for
// api's logStaleRefusal): literals, because the fixed side is the binary the script built, and a
// line whose words change fails the check that reads it, naming the words it looked for. The two
// below are what the host's request log reads of the grant the old bundle asks for, and
// staleLaunchFailedLine is supervise's line for a launch try the runtime refused, which a check
// that finds a claim past its relaunch's generation names (awaitRegistered).
const (
	staleRefusalCode      = "STALE_PLUGIN_CONTRACT"
	staleGrantRoute       = "/legion/v1/grants"
	staleLaunchFailedLine = "supervise: launch failed"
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
	// staleOldMigrationsEnv names the directory holding the old side's own store migration files,
	// which the script took from the old side's commit (migrateAsTheOlderSide).
	staleOldMigrationsEnv = "STALE_PLUGIN_OLD_MIGRATIONS"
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
	// staleOldBootWithin bounds the old daemon's boot wave: up to eight seeded launches through a
	// pacing of one wake a minute, each pane starting Oh My Pi, taking its task and starting its
	// child.
	staleOldBootWithin = 15 * time.Minute
	// staleReportWithin bounds a pane's activity report: it reads its jobs every five seconds
	// (SESSION_ACTIVITY_PERIOD_MS, pi-legion/src/session-activity-period.ts) and at each turn's end.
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
	// staleNoChildWithin is how long underTheOldDaemon waits, once a worker's start turn has ended
	// on a settled report naming no job, for its child's pid before it fails at once rather than at
	// staleOldBootWithin: a child starts within milliseconds of the `bash` call that starts it.
	staleNoChildWithin = 15 * time.Second
	// staleDiagnosticText is how much of a model request's last message model-requests.jsonl keeps.
	staleDiagnosticText = 4000
)

// staleWorkerSpec is one worker a run seeds: its name and the name of the child its start task
// starts, "" for none.
type staleWorkerSpec struct{ name, child string }

// The workers of each run, in the order the old daemon launches them. The main run's W, R, D and
// H each run a child under the old daemon, I's start is held, and M runs none; the failed-read
// run's F runs child F1, as W does.
//
// B, in both runs, is the sweep's beacon: its child B0 is never let end, so B is held background
// at every pass of the fixed daemon and posted uncredited, and every pass writes its pass line.
// A pass writes that line only where it posts a claim (daemon's refreshStalePlugins), so a wait
// for "N more pass lines" after the last other stale claim has refreshed would wait for a line no
// sweep writes; the beacon makes every sweep a fact the waits can count. In the main run B is a
// limit role too: held with no task past the limit, then given a task that waits past it.
//
// L, in the main run, is the limit case's held role: its child L0 runs until limit-marker, and a
// task of the operator's waits for it from the fixed boot on.
//
// M is launched last, so the phase reminder timer its start turn arms fires five minutes later,
// well after missing-report's two passes. It starts no turn: the fixed daemon refuses its owed
// check (claims/owed) of M's stale claim, so the timer sends no reminder, clears M's wake and has
// the pane report that wake's change, and that activity report between turns is what ends M's
// unreported hold.
var (
	staleMainWorkers  = []staleWorkerSpec{{"B", "B0"}, {"L", "L0"}, {"W", "W"}, {"R", "R0"}, {"D", "D0"}, {"H", "H1"}, {"I", ""}, {"M", ""}}
	staleFaultWorkers = []staleWorkerSpec{{"B", "B0"}, {"F", "F1"}}
)

// staleWorker is one seeded worker claim: the issue it is the only role of, its token, the
// marker its start task carries, the child that task starts (nil for M and I), and that child's
// process as pinned before the fixed daemon's boot (pinChildren). served is M's alone: the
// stand-in's hold on its start turn's first request, let go at once, which says the task reached
// the model.
type staleWorker struct {
	name     string
	issue    string
	token    claim.Token
	marker   string
	child    *staleChild
	original staleChildIdentity
	served   *heldRequest
}

// staleChild is one background child: its name, and the three files it reads and writes.
type staleChild struct {
	name                          string
	pidFile, flagFile, markerFile string
}

// staleDaemon is one external `legion start` process. file is its evidence log, which takeDown
// closes once the process has ended, so the daemon's shutdown lines are kept.
type staleDaemon struct {
	cmd    *exec.Cmd
	env    []string
	exited chan struct{}
	err    error
	log    *recordingLog
	file   *os.File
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
	// configs is the legion.yaml each side boots on, by side ("old", "fixed"), and broker the
	// sides on dispatch_token_broker (writeConfig).
	configs  map[string]string
	broker   map[string]bool
	proxyEnv []string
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
	// rDueAt is R's parked wake's due time, which the race must beat. raceChild is the child the
	// race's message starts in R's turn; raceOriginal pins it before the wake, and raceHeld holds
	// that turn's request.
	rDueAt       time.Time
	raceChild    *staleChild
	raceOriginal staleChildIdentity
	raceHeld     *heldRequest
	// f1Marked is F1's finish time in the failed-read run, and f1Watch the lifecycle watch started
	// at F1's flag, which read-recovered binds F's relaunch with.
	f1Marked time.Time
	f1Watch  *replacement
	// rWatch is paced-park's lifecycle watch of R, binding R0 and child R, which r-refresh-once
	// awaits.
	rWatch *replacement
	// limitFrom is when the main run started the fixed daemon (zero in the failed-read run): the
	// limit case counts from it. limitTask is L's task, queued right after it, and laterTask B's,
	// queued once B's first telling is read. limitChecks is set once the limit case starts
	// (awaitPassesInTime).
	limitFrom   time.Time
	limitTask   *api.DeliveryView
	laterTask   *api.DeliveryView
	limitChecks bool
	// tellings is every refresh-held notice the listener took, as followTellings first read it,
	// and tellingsRead how many of the listener's publishes it has read.
	tellings     []staleTelling
	tellingsRead int

	// current is the check in progress and printed whether its line has been printed, so a wait
	// that fails inside a check still prints that check's fail line (step).
	current string
	printed bool

	host *staleHost
	// evidenceMu orders the lines several goroutines append to one evidence file (appendEvidence),
	// and guards rowsWritten, each claim's last row written to rows.jsonl (row).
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

// ---- the run's setup ---------------------------------------------------------------------------

// newStaleBackgroundLive readies everything before the old daemon boots: the stand-ins, the
// Envoy and Dispatch fronts, GitHub over a bare repository of its own, both profiles' models,
// the overlays, the two Oh My Pi wrappers, each side's legion.yaml, the held API socket, a store
// migrated as the old side's (migrateAsTheOlderSide), and the seeded claims of specs. fault is the
// failed-read run, whose fixed daemon is told its fault file.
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
	// The daemon's tmux server binds its socket at $TMUX_TMPDIR/tmux-<uid>/legion-<project>, which
	// is longer than the worker stream's socket shortTempDir budgets for: the directory is measured
	// against that name, and testtmp.Dir falls back to /tmp, saying so, where TMPDIR leaves no room.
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

// bashCall is the `bash` tool's input the stand-in answers a turn with to start the child: its
// command, `async`, and `timeout: 0`, which the pinned Oh My Pi reads as no deadline at all. A call
// that names no timeout runs under the tool's default of 300 s (tool-timeouts.ts of the pin), and
// Oh My Pi then kills the job ("[Command timed out after 300 seconds]"): a child the old daemon
// starts long before the swap would end before its flag, and a check would read that end as the
// daemon's.
func (c *staleChild) bashCall() map[string]any {
	return map[string]any{"command": c.command(), "async": true, "timeout": 0}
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
		if err := testexec.WriteFile(path, []byte(body), 0o700); err != nil {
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
	return loopbackGitHub(t, gitRoot, head, nil)
}

// holdSocket opens the API socket both daemons serve, on a port the kernel picks, and holds it
// until the test ends: between the old daemon's stop and the fixed daemon's boot a pane's call
// waits in its backlog rather than finding the port closed.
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

// writeConfig writes the legion.yaml a side boots on. With broker, which a side's build decides
// (archivedRefusesTheSharedBearer), the file is legion-broker.yaml and adds dispatch_token_broker,
// the one line that sets it apart. The pacing holds one refresh credit and lets out one wake a
// minute (worker_wakes_per_minute 1, worker_wake_burst 1), which is what makes R's refresh park
// behind D's. The registration deadline is thirty boot timeouts, an hour, so I's held start is
// still adopted, not relaunched, when initial-registration lets it go.
// `worker_background_hours` is the limit case's short limit (staleLimit), and
// `worker_silence_minutes` a value under that limit, as the loader requires (staleSilence).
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

// migrateAsTheOlderSide takes st through the store migrations of the older side, by name: the files
// in dir, which the script took from that side's commit (stale_plugin_migrations,
// scripts/e2e/lib/stale-plugin-baseline.sh), and then the head's seedMigrations that side does not
// hold, which the seed needs (olderSideStore). The older daemon then reads and writes the store as
// it does the schema its own release made, and the fixed side's boot applies each migration its
// build embeds that the store does not record, as a deployment's upgrade does: every other head
// migration the older side lacks, such as one that drops a column the older daemon reads, never
// runs under it, whatever its version.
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
// profile, as r.old or r.fixed, and waits for its /healthz. Its JSON log goes to <side>-daemon.log
// in the evidence directory, which takeDown closes once the daemon has ended, and, line by line,
// to the daemon's recordingLog. A side on dispatch_token_broker trades its token at the package's
// scratch broker (withDaemonIdentity). The daemon is r's from its start, so a boot that fails is
// still stopped and its log still closed by takeDown.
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

// stopOld stops the old daemon with its own `legion stop`, under the same environment, so the
// same XDG_STATE_HOME, and waits for its process to end. The stop keeps every pane (daemon's
// supervision.stop).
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

// takeDown keeps what a reader of a failed run needs (keepDiagnostics), stops whichever daemon
// still runs and closes its log once it has ended, ends the tmux server, and ends every process
// under the run's Oh My Pi home and removes it (takeDownOmpHome): the children of a pane the
// daemon let go among them. Each run has a home of its own, which the script copied from the one
// it installed.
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

// ---- under the old daemon, and the swap: both runs, before their first check -----------------------

// underTheOldDaemon readies both runs' first check: the old daemon launches the workers and the
// controller; the task turn of each worker with a child starts it and ends, and its row reads
// running; M's task is served; I's start is held; in the main run the controller's turn is held at
// its model request.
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
		// M is launched last, close to the swap: its start turn's own settled report reaches the old
		// daemon before the swap clears it, so nothing of M's reports again before its reminder.
		r.await(string(m.token)+"'s start turn to end on its settled report", staleReportWithin, func() bool {
			row := r.row(m.token)
			return row.State == string(supervise.StateIdle) && row.LastTurnStart != nil && row.ActivityAt != nil &&
				!row.ActivityBackground && !row.ActivityAt.Before(row.LastTurnStart.Truncate(time.Microsecond))
		})
	}
	if i, seeded := r.byName["I"]; seeded {
		r.await(string(i.token)+"'s pane to connect its shim, its Oh My Pi held", staleOldBootWithin, func() bool {
			held := r.claim(i.token)
			return held.Locator != nil && (held.State == string(supervise.StateShimConnected) || held.State == string(supervise.StateLaunching))
		})
	}
	r.await("the controller to register", staleOldBootWithin, func() bool {
		c, ok := r.d.heldClaim(r.controllerToken)
		return ok && supervise.SaidReady(supervise.ClaimState(c.State))
	})
	if r.faultFile == "" {
		held := r.controller.hold(turnHolding(r.controllerTask))
		r.deliver(r.controllerToken, "Read the scratch status, then say "+r.controllerTask+".")
		held.await(&r.liveAgentProof, "the controller's turn's model request", paneReady)
	}
	r.note("under the old daemon: each worker with a child reports it running, and the controller is registered")
}

// swapDaemons ends the setup before boot-hold: the old daemon stops, every pane and child still
// runs, M's report is cleared at its generation, each child is pinned (pinChildren), and the
// fixed daemon boots on profile `new`. In the main run, the limit case's clock starts just before
// that boot and L's task is queued right after it.
func (r *staleBackgroundLive) swapDaemons() {
	t := r.t
	if r.faultFile == "" {
		if c := r.claim(r.controllerToken); c.State != string(supervise.StateWorking) {
			t.Fatalf("the controller is %s before the swap; its turn is held, so it is to be working", c.State)
		}
	}
	// A child that ended before the stop is no fact of the stop's: it is named apart.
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

// pinChildren pins each worker's child while it runs with no marker, before the fixed daemon
// boots: an interruption witness of boot-hold or limit-child-alive names that process alone,
// never a later one its pid file names.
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
		d.decode(d.pending[:end])
		d.pending = d.pending[end+1:]
	}
}

// decode keeps one line of the daemon's log as a record, and writes it to daemon-lines.jsonl
// where it is a hold, pass, wake or relaunch line; a line that is no JSON is kept in the evidence
// file alone.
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

// ---- the fronts the daemon and its panes share --------------------------------------------------------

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
