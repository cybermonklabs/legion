//go:build e2e

// The real-process proof that a worker which acknowledges prompts and neither answers them nor
// takes a turn is retired, relaunched on its session and, at the retirement bound, stopped, and
// that an answer and a started turn each end its run of silent prompt failures as the budgets say
// (supervise/budgets.go: chargePrompt, answeredLive, beginTurn and confirmCarrying):
// scripts/e2e/silent-worker-stopped.sh builds this driver with `-tags e2e` and runs its one test.
//
// The backend is the idle rig (idle_rig_test.go): the real daemon `run` over its own PostgreSQL and
// the NATS testnats.URL hands it, the real Envoy listener, the real Sandbox runtime over the rig's
// Kubernetes API stand-in (issueSandboxAPI), and one real single-role `launcher.Run` per role of
// each pod the stand-in reports Ready. Each launcher starts the launch adapter
// (testdata/launch-adapter, launch_adapter_rig_test.go) as the role's `legion`, which puts the pod
// root of that role in front of each pod path of the start command and execs the real
// `legion worker-shim` built from this checkout. The shim starts the scripted agent
// (testdata/silent-worker-agent), which the driver builds once, as its Oh My Pi, and carries the
// daemon's frames to it and its frames back, deduplicating a delivery as it does in a pod
// (shimwire.Dedupe). The daemon's own configuration is the shipped limits, prompt_failure_limit 3
// and prompt_retire_limit 2, with worker_rpc_timeout_seconds, probe_interval_seconds and the wake
// pacing set for the run and printed; its clock is the real one. Nothing hooks the daemon's
// budgets, timers or launches: only the agent's inputs to the protocol are scripted.
//
// The scripted agent registers on this daemon's contract, reports ready, and tells the driver's
// control endpoint (an httptest server, silentProofControl) its pid, its parent's pid (the shim's),
// its session and whether it resumed. It reports every prompt the shim forwards it, with its
// request id and delivery id, and answers it only once the row answers that report: silent
// (acknowledged and nothing more), refuse (answered with a failure), or take-turn (acknowledged,
// then agent_start, then, once the row ends it, agent_end and the prompt's result). Outside any
// prompt the row may signal it: own-turn, agent_start and, once the row ends it, agent_end, naming
// no delivery; late-turn, the turn of the prompt it last answered silent, which Oh My Pi starts
// once an admitted prompt's pre-turn work is over, ended with that prompt's result; and
// no-turn-result, that prompt's result saying it ran no turn, Oh My Pi's completion of an admitted
// prompt that finished locally. While the agent holds a prompt unanswered the daemon charges
// nothing, since it waits for the acknowledgement before it arms the wait for the turn (stream's
// Conn.Prompt, TimerTurn), so what a row reads at a prompt's arrival is what the last charge or
// answer left, and it cannot move before the row answers.
//
// A task keeps one delivery id for its whole life, and the shim answers a send of an id it holds
// from its record (shimwire.Dedupe): once the agent has acknowledged a prompt of the task and said
// nothing more, every later send of the task to that process is acknowledged by the shim and never
// reaches the agent. The record ends only where the agent's answer says no turn ran (a refusal, a
// result that ran no turn) or that its turn ended in an error, where another task's send replaces
// it, or where the process is relaunched, whose shim holds none. So the first send of a task to a
// process reaches the agent, and so does the first send after such an answer, and a row reads each
// of those at its arrival; every other charge of a run comes from a send the shim answered, which
// the agent never sees, and a row reads it from the daemon. The daemon charges each of those as it
// charges the first: at the shim's acknowledgement it asks the agent whether it is streaming, the
// scripted agent says it is not, and the acknowledgement arms the wait for the turn again
// (supervise's acked).
//
// What each row reads:
//
//   - the counters: budgets.promptFailures and budgets.promptRetires of
//     GET /legion/v1/operator/claims?token=, with the claim's generation, session and failure, read
//     at a prompt's arrival before its answer, at each charge and while a turn runs, and compared
//     exactly;
//   - a charge: the daemon's `supervise: acknowledged, and no turn started within the wait` record
//     of the claim, held to the pending task's delivery and the outcome of silence, and then the
//     counters once the daemon has taken the acknowledgement of the send after it (the pending
//     task's deliveredAt later than the record), which only the shim gave, since no prompt reached
//     the agent. That decision follows the charge's, so the claim read there holds what the charge
//     left; and the wait that acknowledgement arms holds every send back for its length, so an
//     answer or a turn a row signals there meets no send in flight;
//   - the processes: the agent's reported pid and its shim's, the old ones gone and the new ones
//     running (kill -0, which a zombie still answers, so a zombie counts as gone), and the session
//     the new process reports it resumed;
//   - a turn's attribution: the pending task's ConfirmedAt as the store holds it (store.ReadClaim)
//     and the daemon's `supervise: a turn started` record, which names the delivery only for a
//     start that takes the task (beginTurn, dateStart);
//   - an answer: the daemon's `supervise: a prompt whose wait for its turn ran out was answered
//     with no turn; nothing more is charged` and `supervise: the agent refused the prompt` records
//     of the delivery, and no `supervise: a turn started` record of the claim where no turn may
//     start;
//   - the end: the claim failed, and for two relaunch pacings after it no process started for the
//     claim and no launcher for its pod, and no prompt arrived.
//
// The rows, each on a claim of its own issue, each a subtest of its own, so one that fails ends
// there and the next still runs:
//
//   - silent-retire: the task's send reaches the agent at 0/0 failures/retirements and is answered
//     silent, and the next two charges read 1/0 and 2/0 with no prompt reaching the agent; the
//     third retires the process and relaunches its session, whose first send reaches the new
//     process at 0/1, and after charges at 1/1 and 2/1 the third fails the claim at the retirement
//     bound with nothing relaunched after it;
//   - answer-between: after two silent charges the agent writes the result of the prompt it
//     acknowledged, saying it ran no turn, which ends the run and the shim's record: the next send
//     reaches the same process at 0/0, and only the third silent charge after it retires; after
//     the retirement, one silent charge and the same answer read 0/1 at the next send, on the same
//     process, and the third silent charge after it fails the claim; no turn starts in the row;
//   - task-turn-resets: after one retirement and one more silent charge, the agent starts the turn
//     of the prompt it acknowledged, past the wait for it, which the daemon attributes to that
//     prompt, still outstanding; while it runs both counters read zero; a new task then retires
//     its process only at its third silent charge;
//   - own-turn-resets: after one retirement, the relaunch's first send is refused, which ends the
//     shim's record of it, so no prompt of the task is outstanding, and the agent starts a turn of
//     its own; while it runs both counters read zero and the task stays unconfirmed; the task,
//     sent again at the turn's end, reaches the agent and retires its process only at its third
//     silent charge, and the claim does not fail.
//
// A row records every checkpoint that reads another value than the one it is held to, goes on with
// its sequence where the sequence can go on, and fails at its end naming each mismatch, so a
// negative control's run shows every observation the control reaches. Each row prints `== <row>`,
// what it read and `ok <row> (<s>s)`, or `FAIL <row> at <checkpoints> (<s>s)`. The run's evidence,
// the directory that holds LEGION_E2E_DAEMON_LOG, gets the adapter's redacted diffs
// (launch-adapter/), the agent's every report and the driver's every answer (agent-reports.json)
// and the daemon's own log.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// The issues of the rows, by the name the rig calls each, which is also the row's name.
const (
	silentProofRetire   = "silent-retire"
	silentProofAnswer   = "answer-between"
	silentProofTaskTurn = "task-turn-resets"
	silentProofOwnTurn  = "own-turn-resets"
)

// The daemon's own configuration the run sets, each value printed as a note line. The two limits
// are the shipped daemon's: three silent prompt failures in a row retire a process, and the second
// retirement fails the claim. worker_rpc_timeout_seconds is also the daemon's wait for an
// acknowledged prompt's turn (TimerTurn), so it is how long each silent charge takes; it is far
// above the milliseconds the driver takes to read the claim and answer a prompt, which the agent
// holds unanswered meanwhile. probe_interval_seconds is how often the runtime's sweep sends a task
// again after a charge or a refusal. worker_wakes_per_minute paces the relaunch a retirement makes;
// the test configuration turns the pacing off, and this run paces it as a deployment does, at the
// daemon's own burst of one, so that the bound in which no relaunch may follow a failed claim is
// two of its pacings.
const (
	silentProofFailureLimit   = 3
	silentProofRetireLimit    = 2
	silentProofRPCTimeout     = 8 * time.Second
	silentProofProbeInterval  = 2 * time.Second
	silentProofWakesPerMinute = 12
	silentProofWakeBurst      = 1
)

// silentProofWithin bounds each wait of a row: a prompt, a charge, a relaunch, an old process's
// exit, a turn's start, an answer's record or a claim settling. A silent charge takes the RPC
// timeout and the next sweep, and a relaunch up to two pacings and a process's start, so the bound
// is a fault's and no measure: a row whose prompt never comes stops at it, by name, and the next
// row runs.
const silentProofWithin = 3 * time.Minute

// The actions a row answers a prompt with, and the signals it sends outside a prompt, as the
// scripted agent reads them (testdata/silent-worker-agent).
const (
	silentProofSilent             = "silent"
	silentProofRefuse             = "refuse"
	silentProofTakeTurn           = "take-turn"
	silentProofOwnTurnSignal      = "own-turn"
	silentProofLateTurnSignal     = "late-turn"
	silentProofNoTurnResultSignal = "no-turn-result"
)

// silentProofSignalWait is how long the control endpoint holds an agent's wait for a signal open
// before it answers that none came, and the agent asks again.
const silentProofSignalWait = 20 * time.Second

// The daemon's records a row reads, by their message: a turn's start, a refusal, the wait for an
// acknowledged prompt's turn running out (noTurn), and the answer of a prompt whose wait ran out
// (waitedOutAnswer).
const (
	silentProofTurnStarted = "supervise: a turn started"
	silentProofRefused     = "supervise: the agent refused the prompt"
	silentProofWaitRanOut  = "supervise: acknowledged, and no turn started within the wait"
	silentProofAnsweredOut = "supervise: a prompt whose wait for its turn ran out was answered with no turn; nothing more is charged"
)

// silentProof is one run of the proof: the rig, the launch adapter's half, the control endpoint the
// scripted agent reports to, the store the rows read a turn's attribution from, and the files the
// run built.
type silentProof struct {
	t        *testing.T
	rig      *idleWakeRig
	adapter  *launchAdapterRig
	control  *silentProofControl
	store    *store.Store
	evidence string
	// adapterTool and agentTool are the launch adapter and the scripted agent; sessions is the
	// directory every agent writes its session file under; image is the directory every pod root's
	// /opt/legion plugin roots link to.
	adapterTool, agentTool, sessions, image string
	// quietFor is two relaunch pacings at the run's worker_wakes_per_minute: how long a row holds
	// that no process starts and no prompt arrives once its claim failed.
	quietFor time.Duration
}

// TestASilentWorkerIsRetiredRelaunchedAndStoppedLive runs the four rows over one rig, each on a
// claim of its own issue.
func TestASilentWorkerIsRetiredRelaunchedAndStoppedLive(t *testing.T) {
	// Not parallel: it names the launch adapter's mapping in the process's environment, which every in-process launcher hands its role (t.Setenv, newLaunchAdapterRig).
	p := newSilentProof(t)
	p.row(silentProofRetire, (*silentProofRow).silentRetire)
	p.row(silentProofAnswer, (*silentProofRow).answerBetween)
	p.row(silentProofTaskTurn, (*silentProofRow).taskTurnResets)
	p.row(silentProofOwnTurn, (*silentProofRow).ownTurnResets)
}

// newSilentProof builds what every role needs before the daemon boots — `legion`, the launch
// adapter and the scripted agent — then boots the rig with one issue per row, waits until every
// row's implementer registered, and prints the server and the configuration the run reads.
// Each issue's first task, its phase's, is served by a turn the control ends at once, as every
// prompt is that no row answers.
func newSilentProof(t *testing.T) *silentProof {
	t.Helper()
	root := proofCheckoutRoot(t)
	work := t.TempDir()
	p := &silentProof{t: t, sessions: filepath.Join(work, "sessions"), image: filepath.Join(work, "image")}
	p.evidence = launchAdapterEvidence(t, work)
	legion := buildProofLegion(t, root, work)
	p.adapterTool = buildLaunchAdapter(t, root, work)
	p.agentTool = buildTestdataMain(t, root, "silent-worker-agent", filepath.Join(work, "agent", "silent-worker-agent"))
	silentProofNote("legion %s, the launch adapter %s and the scripted agent %s, each built from %s; evidence %s",
		legion, p.adapterTool, p.agentTool, root, p.evidence)
	// The scripted agent loads no plugin, so the image directory every pod root links holds two empty
	// package roots, which the start command names as --extension roots and the agent ignores.
	for _, pkg := range []string{"pi-envoy", "pi-legion"} {
		if err := os.MkdirAll(filepath.Join(p.image, pkg), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Its start installs no plugin pair, so no start command names bun, and no root links one.
	p.adapter = newLaunchAdapterRig(t, legion, filepath.Join(p.evidence, "launch-adapter"), "")
	p.control = newSilentProofControl(t)
	p.quietFor = 2 * wakepace.New(silentProofWakesPerMinute, silentProofWakeBurst, rand.N[time.Duration]).Pace()

	// Registered before the rig, so it runs after the rig's own cleanups have stopped the daemon
	// and every pod: the evidence it writes is the whole run's.
	t.Cleanup(p.keepEvidence)
	p.rig = newIdleWakeRigWith(t, idleRigOptions{Tune: p.tune}, nil, silentProofRetire, silentProofAnswer, silentProofTaskTurn, silentProofOwnTurn)
	cfg := p.rig.cfg
	silentProofNote("nats-server %s, the server testnats.URL handed the rig", p.rig.natsVersion())
	silentProofNote("prompt_failure_limit %d", cfg.PromptFailureLimit)
	silentProofNote("prompt_retire_limit %d", cfg.PromptRetireLimit)
	silentProofNote("worker_rpc_timeout_seconds %d", int(cfg.WorkerRPCTimeout/time.Second))
	silentProofNote("probe_interval_seconds %d", int(cfg.ProbeInterval/time.Second))
	silentProofNote("worker_wakes_per_minute %d, worker_wake_burst %d: two relaunch pacings are %s", cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst, p.quietFor)
	st, err := store.Open(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the rig's store: %v", err)
	}
	t.Cleanup(st.Close)
	p.store = st
	return p
}

// tune is the rig's Tune: the daemon's configuration and real clock, the tools every role runs —
// the launch adapter as its `legion`, the scripted agent as its Oh My Pi, which the agent command
// tells the control endpoint, the rig's own service and the directory of its session files — and
// the record of each pod root the launch adapter reads.
func (p *silentProof) tune(r *idleWakeRig) {
	// The stand-in reports each pod Ready during the rig's boot, before newIdleWakeRigWith answers
	// the rig, and podReady reads the rig's issues.
	p.rig = r
	r.cfg.PromptFailureLimit = silentProofFailureLimit
	r.cfg.PromptRetireLimit = silentProofRetireLimit
	r.cfg.WorkerRPCTimeout = silentProofRPCTimeout
	r.cfg.ProbeInterval = silentProofProbeInterval
	r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = silentProofWakesPerMinute, silentProofWakeBurst
	// Real timers: the wait for an acknowledged prompt's turn, the sweep and the wake pacing are the
	// daemon's own.
	r.clock = supervise.RealClock{}
	agent := []string{p.agentTool, "--control", p.control.url, "--rig", r.agents.url, "--sessions", p.sessions}
	r.launchTools = func(o *sandbox.Options) {
		o.Tools.Legion = p.adapterTool
		o.Agent = slices.Clone(agent)
	}
	r.kube.mu.Lock()
	r.kube.onPodReady = p.podReady
	r.kube.mu.Unlock()
}

// podReady is the stand-in's onPodReady: it starts a launcher for the implementer and the
// architect of the pod as the rig's own podReady does, recording, before each launcher starts, the
// pod root the launch adapter runs that role in.
func (p *silentProof) podReady(pod, uid string, roles map[string]string) {
	r := p.rig
	at := slices.IndexFunc(r.issues, func(issue idleRigIssue) bool { return issue.pod == pod })
	if at < 0 {
		// A pod of no issue, the repository cache's, gets what the rig's own podReady gives it.
		r.podReady(pod, uid, roles)
		return
	}
	issue := r.issues[at]
	workspace, err := sandbox.WorkspaceDir(ghrepo.MustParse(liveRepo), issue.key)
	if err != nil {
		p.t.Errorf("the workspace of %s: %v", issue.key, err)
		return
	}
	wanted := map[string]string{}
	for role, token := range roles {
		if role == string(claim.RoleImplementer) || role == string(claim.RoleArchitect) {
			wanted[role] = token
		}
	}
	root := launchAdapterPod{issue: issue.key, image: p.image, workspace: workspace, workspaceDir: r.pods.issueWorkspace(issue.key)}
	r.pods.podReady(pod, uid, issue.key, wanted, func(role, dir string, _ *idleRigPodProcesses) {
		r.agents.setPrivate(issue.key, role, dir)
		if err := p.adapter.record(root, role, dir); err != nil {
			p.t.Errorf("record the pod root of %s/%s for the launch adapter: %v", pod, role, err)
		}
	})
}

// keepEvidence writes what the run keeps beyond the adapter's diffs: the agent's every report and
// the driver's every answer, and the daemon's own log, into the file LEGION_E2E_DAEMON_LOG names
// where the script names one.
func (p *silentProof) keepEvidence() {
	if p.control != nil {
		encoded, err := json.MarshalIndent(p.control.kept(), "", "  ")
		if err == nil {
			err = os.WriteFile(filepath.Join(p.evidence, "agent-reports.json"), append(encoded, '\n'), 0o644)
		}
		if err != nil {
			p.t.Errorf("write the agent's reports into the evidence: %v", err)
		}
	}
	if log := os.Getenv(liveDaemonLogEnv); log != "" && p.rig != nil {
		if err := os.WriteFile(log, []byte(p.rig.logs.String()), 0o644); err != nil {
			p.t.Errorf("write the daemon's log into the evidence: %v", err)
		}
	}
}

// silentProofNote prints what the run built or a row read, under its heading.
func silentProofNote(format string, args ...any) {
	fmt.Printf("   "+format+"\n", args...)
}

// ---- the control endpoint --------------------------------------------------------------------------

// silentProofControl is the endpoint the scripted agent reports to and takes its actions from:
//
//   - POST /agent/start: a process started, with its pid, its parent's, its session and whether it
//     resumed;
//   - POST /agent/prompt: a prompt reached the process; the answer is the action, which the row
//     reading the issue gives (silentProofRow.answer), or, for an issue no row reads, take-turn;
//   - POST /agent/turn: the process started a scripted turn; the answer ends it, which the row gives
//     (endTurn), or, for an issue no row reads, at once;
//   - GET /agent/signal?pid=: the process waits for a signal; the answer is the one the row gave
//     (signal): own-turn, late-turn or no-turn-result, or nothing after silentProofSignalWait.
//
// An issue no row reads has every prompt served by a turn ended at once, which is how each issue's
// phase task is served before its row and how a row's claim is given back when the row ends.
type silentProofControl struct {
	url  string
	done chan struct{}

	mu     sync.Mutex
	issues map[string]*silentProofIssue
	// ends and signals are each process's turn end and signal, by its pid, made at its start report;
	// each holds one at a time, so a row that ends a turn before the agent waits on it still ends it.
	ends    map[int]chan struct{}
	signals map[int]chan string
	reports []silentProofReport
}

// silentProofIssue is what the control holds of one issue: every process its agent reported, in
// order, the prompts waiting for its row's answer, and whether a row reads it.
type silentProofIssue struct {
	processes []silentProofProcess
	arrivals  chan *silentProofPrompt
	scripted  bool
}

// silentProofProcess is one start report of the scripted agent.
type silentProofProcess struct {
	Issue       string    `json:"issue"`
	Role        string    `json:"role"`
	Generation  uint64    `json:"generation"`
	PID         int       `json:"pid"`
	PPID        int       `json:"ppid"`
	Session     string    `json:"session"`
	SessionFile string    `json:"sessionFile"`
	Resumed     bool      `json:"resumed"`
	At          time.Time `json:"at"`
}

// silentProofPrompt is one prompt report of the scripted agent, waiting for its action: the process
// it reached, the prompt's request id and delivery id, and, once a row read it, the claim as the row
// read it at the prompt's arrival.
type silentProofPrompt struct {
	Issue      string `json:"issue"`
	Role       string `json:"role"`
	Generation uint64 `json:"generation"`
	PID        int    `json:"pid"`
	ID         string `json:"id"`
	Delivery   string `json:"delivery"`

	read   api.OperatorClaim
	action chan string
}

// silentProofReport is one entry of the evidence's agent-reports.json: when, which call or answer,
// and what it carried.
type silentProofReport struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"`
	Report any       `json:"report"`
}

func newSilentProofControl(t *testing.T) *silentProofControl {
	t.Helper()
	c := &silentProofControl{done: make(chan struct{}), issues: map[string]*silentProofIssue{},
		ends: map[int]chan struct{}{}, signals: map[int]chan string{}}
	server := httptest.NewServer(c)
	// Every call the control holds open returns once done is closed, so the server's close waits
	// for no agent.
	t.Cleanup(func() {
		close(c.done)
		server.Close()
	})
	c.url = server.URL
	return c
}

func (c *silentProofControl) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	switch req.URL.Path {
	case "/agent/start":
		c.started(w, req)
	case "/agent/prompt":
		c.prompted(w, req)
	case "/agent/turn":
		c.turning(w, req)
	case "/agent/signal":
		c.signalled(w, req)
	default:
		http.Error(w, "unexpected "+req.URL.Path, http.StatusNotFound)
	}
}

func (c *silentProofControl) started(w http.ResponseWriter, req *http.Request) {
	var process silentProofProcess
	if err := json.NewDecoder(req.Body).Decode(&process); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	process.At = time.Now().UTC()
	c.mu.Lock()
	issue := c.issueLocked(process.Issue)
	issue.processes = append(issue.processes, process)
	c.ends[process.PID] = make(chan struct{}, 1)
	c.signals[process.PID] = make(chan string, 1)
	c.reportLocked("start", process)
	c.mu.Unlock()
	writeIdleRigJSON(w, map[string]string{})
}

// prompted hands the prompt to the row reading its issue and answers the action the row gives; the
// hand-over is made under mu, so a row that stops reading (script) leaves no prompt behind it. An
// issue no row reads, or one whose waiting prompts fill the queue, takes a turn.
func (c *silentProofControl) prompted(w http.ResponseWriter, req *http.Request) {
	p := &silentProofPrompt{action: make(chan string, 1)}
	if err := json.NewDecoder(req.Body).Decode(p); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	c.mu.Lock()
	issue := c.issueLocked(p.Issue)
	handed := false
	if issue.scripted {
		select {
		case issue.arrivals <- p:
			handed = true
		default:
		}
	}
	c.reportLocked("prompt", p)
	c.mu.Unlock()
	if !handed {
		p.action <- silentProofTakeTurn
	}
	select {
	case action := <-p.action:
		c.report("answer", map[string]any{"pid": p.PID, "id": p.ID, "delivery": p.Delivery, "action": action})
		writeIdleRigJSON(w, map[string]string{"action": action})
	case <-c.done:
		writeIdleRigJSON(w, map[string]string{"action": silentProofSilent})
	case <-req.Context().Done():
	}
}

// turning holds a scripted turn open until the row reading its issue ends it, and ends one of an
// issue no row reads at once.
func (c *silentProofControl) turning(w http.ResponseWriter, req *http.Request) {
	var turn struct {
		Issue  string `json:"issue"`
		Role   string `json:"role"`
		PID    int    `json:"pid"`
		Prompt string `json:"prompt"`
	}
	if err := json.NewDecoder(req.Body).Decode(&turn); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	c.mu.Lock()
	scripted, end := c.issueLocked(turn.Issue).scripted, c.ends[turn.PID]
	c.reportLocked("turn", turn)
	c.mu.Unlock()
	if scripted && end != nil {
		select {
		case <-end:
		case <-c.done:
		case <-req.Context().Done():
			return
		}
	}
	c.report("turn-end", turn)
	writeIdleRigJSON(w, map[string]string{})
}

func (c *silentProofControl) signalled(w http.ResponseWriter, req *http.Request) {
	pid, err := strconv.Atoi(req.URL.Query().Get("pid"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	c.mu.Lock()
	signals := c.signals[pid]
	c.mu.Unlock()
	if signals == nil {
		http.Error(w, "no process "+strconv.Itoa(pid)+" reported its start", http.StatusNotFound)
		return
	}
	wait := time.NewTimer(silentProofSignalWait)
	defer wait.Stop()
	select {
	case signal := <-signals:
		c.report("signal", map[string]any{"pid": pid, "signal": signal})
		writeIdleRigJSON(w, map[string]string{"signal": signal})
	case <-wait.C:
		writeIdleRigJSON(w, map[string]string{"signal": ""})
	case <-c.done:
		writeIdleRigJSON(w, map[string]string{"signal": ""})
	case <-req.Context().Done():
	}
}

// issueLocked is the control's record of issue, made where it has none. The caller holds mu.
func (c *silentProofControl) issueLocked(key string) *silentProofIssue {
	issue, ok := c.issues[key]
	if !ok {
		issue = &silentProofIssue{arrivals: make(chan *silentProofPrompt, 256)}
		c.issues[key] = issue
	}
	return issue
}

// script has a row read issue's prompts from here, where on is true, and the control serve them
// itself again where it is false, and answers the queue the row reads them from.
func (c *silentProofControl) script(key string, on bool) chan *silentProofPrompt {
	c.mu.Lock()
	defer c.mu.Unlock()
	issue := c.issueLocked(key)
	issue.scripted = on
	return issue.arrivals
}

// processesOf is every process the agent of issue reported, in order.
func (c *silentProofControl) processesOf(key string) []silentProofProcess {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.issueLocked(key).processes)
}

// endTurn ends the scripted turn the process pid runs, or the next it starts.
func (c *silentProofControl) endTurn(pid int) {
	c.mu.Lock()
	end := c.ends[pid]
	c.mu.Unlock()
	if end == nil {
		return
	}
	select {
	case end <- struct{}{}:
	default:
	}
}

// signal has the process pid act outside any prompt: start a turn of its own (own-turn), start the
// turn of the prompt it last answered silent (late-turn), or write that prompt's result with no
// turn run (no-turn-result).
func (c *silentProofControl) signal(pid int, signal string) {
	c.mu.Lock()
	signals := c.signals[pid]
	c.mu.Unlock()
	if signals == nil {
		return
	}
	select {
	case signals <- signal:
	default:
	}
}

func (c *silentProofControl) report(kind string, report any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reportLocked(kind, report)
}

// reportLocked keeps one entry of the evidence. The caller holds mu.
func (c *silentProofControl) reportLocked(kind string, report any) {
	c.reports = append(c.reports, silentProofReport{At: time.Now().UTC(), Kind: kind, Report: report})
}

// kept is every entry of the evidence so far.
func (c *silentProofControl) kept() []silentProofReport {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.reports)
}

// ---- how a row runs and fails ----------------------------------------------------------------------

// silentProofRow is one row as it runs: its own testing.T, the daemon's API read through it, the
// issue and claim it reads, the queue its prompts arrive on, the process it reads them at now, and
// what it read other than it holds it to.
type silentProofRow struct {
	*silentProof
	t        *testing.T
	name     string
	api      *daemon
	issue    idleRigIssue
	token    claim.Token
	arrivals chan *silentProofPrompt
	// early is a prompt a wait took off the queue before the row asked for it: the new process's
	// first, which can reach the row before its start report does.
	early   *silentProofPrompt
	process silentProofProcess
	// turnsAtStart is how many turn starts the daemon had logged of the claim when the row began.
	turnsAtStart int
	// waits is how many of the daemon's records of the claim's wait for a turn running out
	// (silentProofWaitRanOut) the row has read: each charge's (charged), and the last of a run's,
	// which a relaunch or the claim's failure answers.
	waits int
	// mismatches is each checkpoint that read another value, with what it read, in order, and
	// checkpoints their names; stopped says the sequence cannot go on.
	mismatches  []string
	checkpoints []string
	stopped     bool
}

// row runs one row as a subtest of its own on the issue of its name, between its `== name` line and
// its verdict (end); a row that fails does not keep the next from running.
func (p *silentProof) row(name string, body func(*silentProofRow)) {
	p.t.Run(name, func(t *testing.T) {
		started := time.Now()
		issue := p.rig.issue(name)
		r := &silentProofRow{silentProof: p, t: t, name: name, issue: issue, token: p.rig.token(issue),
			api: &daemon{t: t, cfg: p.rig.cfg, ctx: p.rig.api.ctx, transport: p.rig.api.transport, client: p.rig.api.client, base: p.rig.api.base}}
		defer r.end(started)
		fmt.Printf("== %s\n", name)
		r.begin()
		body(r)
	})
}

// begin settles the row's claim, so it holds no task and runs no turn, has the control hand the
// row its prompts from here, and reads what the row is measured from: the process the claim runs,
// which records the claim's session and generation, and how many turn starts and waits for a turn
// running out the daemon has logged of the claim.
func (r *silentProofRow) begin() {
	r.t.Helper()
	held := r.settle("before the row")
	r.arrivals = r.control.script(r.issue.key, true)
	processes := r.control.processesOf(r.issue.key)
	if len(processes) == 0 {
		r.fatal("before the row", "the scripted agent of %s reported no process", r.issue.key)
	}
	r.process = processes[len(processes)-1]
	if held.Session != r.process.Session || held.Generation != r.process.Generation {
		r.fatal("before the row", "%s records session %q at generation %d, and its agent process %d runs session %q at generation %d",
			r.token, held.Session, held.Generation, r.process.PID, r.process.Session, r.process.Generation)
	}
	r.turnsAtStart = len(r.turnStarts())
	r.waits = len(r.records(silentProofWaitRanOut))
	silentProofNote("%s is %s at generation %d in session %s: agent process %d under the shim %d; %d turn starts and %d waits for a turn running out logged",
		r.token, held.State, held.Generation, held.Session, r.process.PID, r.process.PPID, r.turnsAtStart, r.waits)
}

// end gives the row's claim back to the control (quiet) and prints the row's verdict: `ok <row>
// (<s>s)`, or `FAIL <row> at <checkpoints> (<s>s)` with each mismatch in the order the row read it.
func (r *silentProofRow) end(started time.Time) {
	r.quiet()
	seconds := int(time.Since(started).Seconds())
	if len(r.mismatches) == 0 && !r.t.Failed() {
		fmt.Printf("ok %s (%ds)\n", r.name, seconds)
		return
	}
	at := "none of its checkpoints (a wait or a read of its own)"
	if len(r.checkpoints) > 0 {
		at = strings.Join(r.checkpoints, "; ")
	}
	fmt.Printf("FAIL %s at %s (%ds)\n", r.name, at, seconds)
	for _, mismatch := range r.mismatches {
		r.t.Error(mismatch)
	}
	r.t.Log(r.rig.diagnose())
}

// quiet hands the row's claim back to the control: each prompt from here takes a turn the control
// ends at once, which serves its task. It answers each prompt the row left waiting the same way and
// ends a turn the row left running, so the claim runs nothing of the row's while the next row reads
// its own.
func (r *silentProofRow) quiet() {
	r.control.script(r.issue.key, false)
	if r.early != nil {
		r.early.action <- silentProofTakeTurn
		r.early = nil
	}
	for {
		select {
		case p := <-r.arrivals:
			p.action <- silentProofTakeTurn
		default:
			r.control.endTurn(r.process.PID)
			return
		}
	}
}

// mismatch records a checkpoint that read another value than the row holds it to, and the row goes
// on.
func (r *silentProofRow) mismatch(checkpoint, format string, args ...any) {
	text := checkpoint + ": " + fmt.Sprintf(format, args...)
	r.mismatches = append(r.mismatches, text)
	if !slices.Contains(r.checkpoints, checkpoint) {
		r.checkpoints = append(r.checkpoints, checkpoint)
	}
	silentProofNote("MISMATCH %s", text)
}

// stop records a mismatch after which the row's sequence cannot go on: every step after it does
// nothing, and the row ends with what it has read.
func (r *silentProofRow) stop(checkpoint, format string, args ...any) {
	r.mismatch(checkpoint, format, args...)
	r.stopped = true
}

// fatal records a mismatch and ends the row at once: a read the row cannot make.
func (r *silentProofRow) fatal(checkpoint, format string, args ...any) {
	r.t.Helper()
	r.mismatch(checkpoint, format, args...)
	r.t.FailNow()
}

// within waits for condition under the row's bound, and ends the row at checkpoint when it passes.
func (r *silentProofRow) within(checkpoint, what string, condition func() bool) {
	r.t.Helper()
	if !testwait.Holds(silentProofWithin, idleRigPoll, condition) {
		r.fatal(checkpoint, "timed out after %s waiting for %s", silentProofWithin, what)
	}
}

// claim is the row's claim as GET /legion/v1/operator/claims?token= answers it.
func (r *silentProofRow) claim() api.OperatorClaim {
	r.t.Helper()
	status, body := r.api.request(http.MethodGet, "/legion/v1/operator/claims?token="+url.QueryEscape(string(r.token)), nil, true)
	if status != http.StatusOK {
		r.fatal("the claim", "GET the claim %s = %d %s", r.token, status, body)
	}
	var listed api.OperatorClaims
	if err := json.Unmarshal(body, &listed); err != nil {
		r.fatal("the claim", "decode the claim %s from %s: %v", r.token, body, err)
	}
	for _, held := range listed.Claims {
		if held.Token == r.token {
			return held
		}
	}
	r.fatal("the claim", "the daemon holds no claim %s", r.token)
	return api.OperatorClaim{}
}

// settle waits until the row's claim holds no task and is ready or idle, and has stayed so for
// liveSettle, and answers it.
func (r *silentProofRow) settle(checkpoint string) api.OperatorClaim {
	r.t.Helper()
	var held api.OperatorClaim
	var since time.Time
	r.within(checkpoint, string(r.token)+" to hold no task and run no turn", func() bool {
		held = r.claim()
		switch {
		case held.Pending != nil || (held.State != string(supervise.StateReady) && held.State != string(supervise.StateIdle)):
			since = time.Time{}
		case since.IsZero():
			since = time.Now()
		default:
			return time.Since(since) >= liveSettle
		}
		return false
	})
	return held
}

// deliver gives the row's claim one task of the operator's own, through the route `legion claims
// deliver` posts to.
func (r *silentProofRow) deliver(task string) {
	r.t.Helper()
	if r.stopped {
		return
	}
	status, body := r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.token)+"/deliver", api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		r.fatal("deliver", "deliver %q to %s = %d %s", task, r.token, status, body)
	}
	silentProofNote("delivered %q to %s", task, r.token)
}

// prompt waits for the next prompt that reaches the row's claim, and reads at its arrival, before
// it is answered, the claim's counters, which it holds to failures and retires, and the process it
// reached, which it holds to the process the row reads, its session and generation the claim's. A
// prompt that reached another process is read on: the row reads that process from here. It answers
// nil, and stops the row, where no prompt arrives within the row's bound or the claim fails first.
func (r *silentProofRow) prompt(checkpoint string, failures, retires int) *silentProofPrompt {
	r.t.Helper()
	if r.stopped {
		return nil
	}
	p := r.await(checkpoint)
	if p == nil {
		return nil
	}
	held := r.claim()
	p.read = held
	silentProofNote("%s: delivery %s reached agent process %d at generation %d: %d failures, %d retirements; %s %s at generation %d in session %s",
		checkpoint, p.Delivery, p.PID, p.Generation, held.Budgets.PromptFailures, held.Budgets.PromptRetires,
		r.token, held.State, held.Generation, held.Session)
	r.counters(checkpoint, held, failures, retires)
	if p.PID != r.process.PID {
		r.mismatch(checkpoint, "the prompt reached agent process %d, want %d, the process the row reads: a retirement the row does not hold came first",
			p.PID, r.process.PID)
		processes := r.control.processesOf(r.issue.key)
		if at := slices.IndexFunc(processes, func(process silentProofProcess) bool { return process.PID == p.PID }); at >= 0 {
			r.process = processes[at]
		}
	}
	if held.Session != r.process.Session || held.Generation != p.Generation {
		r.mismatch(checkpoint, "the claim records session %q at generation %d, and the prompt reached a process of session %q at generation %d",
			held.Session, held.Generation, r.process.Session, p.Generation)
	}
	return p
}

// await is the next prompt that reaches the row's claim, nil, with the row stopped, where none
// arrives within the row's bound or the claim fails first.
func (r *silentProofRow) await(checkpoint string) *silentProofPrompt {
	r.t.Helper()
	if p := r.early; p != nil {
		r.early = nil
		return p
	}
	deadline := time.Now().Add(silentProofWithin)
	tick := time.NewTicker(idleRigPoll)
	defer tick.Stop()
	for {
		select {
		case p := <-r.arrivals:
			return p
		case <-tick.C:
		}
		if held := r.claim(); held.State == string(supervise.StateFailed) {
			r.stop(checkpoint, "the claim failed (%s) before the prompt arrived", silentProofFailure(held))
			return nil
		}
		if time.Now().After(deadline) {
			r.stop(checkpoint, "no prompt arrived within %s", silentProofWithin)
			return nil
		}
	}
}

// answer answers p with action, which the scripted agent then gives the prompt.
func (r *silentProofRow) answer(p *silentProofPrompt, action string) {
	if p == nil {
		return
	}
	p.action <- action
	silentProofNote("answered delivery %s at agent process %d: %s", p.Delivery, p.PID, action)
}

// counters holds held's two prompt counters to failures and retires.
func (r *silentProofRow) counters(checkpoint string, held api.OperatorClaim, failures, retires int) {
	if got := held.Budgets; got.PromptFailures != failures || got.PromptRetires != retires {
		r.mismatch(checkpoint, "read %d failures and %d retirements, want %d and %d", got.PromptFailures, got.PromptRetires, failures, retires)
	}
}

// silentRun is one run of silent charges at the process the row reads: the task's send reaches it,
// held to 0 failures beside retires retirements at its arrival, and is answered silent, and the
// run's next two charges, of sends the shim answers from its record of that prompt, are read from
// the daemon at 1 and 2 failures (charged): neither retires anything. The run's third charge is
// its caller's to read, a relaunch or the claim failed at the retirement bound.
func (r *silentProofRow) silentRun(run string, retires int) {
	p := r.prompt(run+", the send that reaches the agent", 0, retires)
	r.answer(p, silentProofSilent)
	for failures := 1; failures < silentProofFailureLimit; failures++ {
		r.charged(fmt.Sprintf("%s, charge %d", run, failures), failures, retires)
	}
}

// charged reads one silent charge of the prompt the process the row reads acknowledged last. No
// arrival shows it: the shim answers every send of the task after that prompt from its record, so
// the agent sees none of them. It waits for the daemon's next record of the claim's wait for a
// turn running out (silentProofWaitRanOut, waitRanOut), and then for the daemon to take the
// acknowledgement of the send after it: the pending task's deliveredAt later than the record, an
// acknowledgement only the shim gave, since no prompt reached the agent. That acknowledgement's
// decision comes after the charge's, so the claim read there holds what the charge left, which it
// holds to failures and retires at the process the row reads; and the wait it arms for the turn
// holds every send back for its length (sendPending), the window in which a row signals an answer
// or a turn.
//
// A prompt that reaches the process meanwhile is answered silent and recorded: the shim forwarded
// a send of a delivery it holds acknowledged. One that reaches a process the claim started since
// stops the row, kept for its end to serve (early): a charge before the run's last retired the
// process. So does the claim failing, or no charge within the row's bound.
func (r *silentProofRow) charged(checkpoint string, failures, retires int) {
	r.t.Helper()
	if r.stopped {
		return
	}
	var ranOut time.Time
	deadline := time.Now().Add(silentProofWithin)
	tick := time.NewTicker(idleRigPoll)
	defer tick.Stop()
	for {
		select {
		case p := <-r.arrivals:
			if p.PID != r.process.PID {
				r.early = p
				r.stop(checkpoint, "delivery %s reached agent process %d, which started after agent process %d: a charge before the run's last retired the process",
					p.Delivery, p.PID, r.process.PID)
				return
			}
			p.action <- silentProofSilent
			r.mismatch(checkpoint, "delivery %s reached agent process %d, whose shim holds it acknowledged: the shim forwarded a send it answers from its record",
				p.Delivery, p.PID)
			continue
		case <-tick.C:
		}
		held := r.claim()
		if held.State == string(supervise.StateFailed) {
			r.stop(checkpoint, "the claim failed (%s) before the charge was read", silentProofFailure(held))
			return
		}
		if ranOut.IsZero() {
			if records := r.records(silentProofWaitRanOut); len(records) > r.waits {
				ranOut = r.waitRanOut(checkpoint, records[r.waits], held)
				r.waits++
			}
		} else if at := silentProofDeliveredAt(held); at.After(ranOut) {
			silentProofNote("%s: the wait for the turn ran out at %s, and the daemon took the shim's acknowledgement of the next send at %s: %d failures, %d retirements; %s %s at generation %d in session %s",
				checkpoint, ranOut.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano), held.Budgets.PromptFailures, held.Budgets.PromptRetires,
				r.token, held.State, held.Generation, held.Session)
			r.counters(checkpoint, held, failures, retires)
			if held.Session != r.process.Session || held.Generation != r.process.Generation {
				r.mismatch(checkpoint, "the claim records session %q at generation %d, and the row reads agent process %d of session %q at generation %d",
					held.Session, held.Generation, r.process.PID, r.process.Session, r.process.Generation)
			}
			return
		}
		if time.Now().After(deadline) {
			if ranOut.IsZero() {
				r.stop(checkpoint, "the daemon's wait for the turn did not run out within %s", silentProofWithin)
			} else {
				r.stop(checkpoint, "the daemon took no acknowledgement of a send within %s after its wait for the turn ran out", silentProofWithin)
			}
			return
		}
	}
}

// waitRanOut reads record, the daemon's record of the claim's wait for a turn running out, as a
// charge of the pending task's prompt (charged): it holds the record to the delivery of the task
// the claim holds pending and to the outcome of the agent's silence, and answers when the daemon
// wrote it.
func (r *silentProofRow) waitRanOut(checkpoint string, record map[string]any, held api.OperatorClaim) time.Time {
	r.t.Helper()
	delivery, _ := record["delivery"].(string)
	if held.Pending == nil || held.Pending.ID != delivery {
		pending := "no pending task"
		if held.Pending != nil {
			pending = "the pending task " + held.Pending.ID
		}
		r.mismatch(checkpoint, "the wait that ran out names delivery %q, and the claim holds %s", delivery, pending)
	}
	if outcome, _ := record["outcome"].(string); outcome != string(runtime.OutcomeNoTurnStarted) {
		r.mismatch(checkpoint, "the wait that ran out names outcome %q, want %s, the agent's silence", outcome, runtime.OutcomeNoTurnStarted)
	}
	at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(record["time"]))
	if err != nil {
		r.fatal(checkpoint, "the daemon's record of the wait for the turn running out carries no time the row can read: %v", err)
	}
	return at
}

// answered has the process the row reads write the result of p, the prompt it acknowledged last,
// saying it ran no turn (no-turn-result), in the window after a charge (charged), and waits for
// the daemon's record that it took that result for the answer of the prompt whose wait for its
// turn ran out (waitedOutAnswer), charging nothing more. The result ends the shim's record of the
// delivery too, so the task's next send reaches the agent, and the row reads what the answer left
// at that send's arrival.
func (r *silentProofRow) answered(checkpoint string, p *silentProofPrompt) {
	r.t.Helper()
	if p == nil || r.stopped {
		return
	}
	records := r.answers(p.Delivery)
	r.control.signal(r.process.PID, silentProofNoTurnResultSignal)
	silentProofNote("signalled agent process %d to write the result of request %s with no turn run", r.process.PID, p.ID)
	r.within(checkpoint, "the daemon's record of the answer", func() bool { return r.answers(p.Delivery) > records })
	silentProofNote("%s: the daemon took the result for the answer of delivery %s's prompt, whose wait for its turn ran out, and charged nothing more",
		checkpoint, p.Delivery)
}

// relaunched holds what follows the charge that spends a run's last silent failure: the process the
// row reads gone, its shim gone, and a new process of the same session, resumed, running under a
// new shim. It stops the row where a prompt reaches the old process instead, where the daemon's
// wait for the turn runs out again there, where the claim fails instead, or where no process
// starts within the row's bound. Every wait for a turn that ran out so far was the old process's,
// that charge's among them, so the row has read them all from here.
func (r *silentProofRow) relaunched(checkpoint string) {
	r.t.Helper()
	if r.stopped {
		return
	}
	old := r.process
	next, ok := r.awaitProcess(checkpoint, old)
	if !ok {
		return
	}
	if !r.gone(old) {
		r.mismatch(checkpoint, "agent process %d or its shim %d still runs after process %d started for the claim", old.PID, old.PPID, next.PID)
	}
	if silentProofGone(next.PID) || silentProofGone(next.PPID) {
		r.mismatch(checkpoint, "the new agent process %d or its shim %d is not running", next.PID, next.PPID)
	}
	if next.Session != old.Session || next.SessionFile != old.SessionFile || !next.Resumed {
		r.mismatch(checkpoint, "the new process runs session %q from %s (resumed %t), want session %q from %s, resumed",
			next.Session, next.SessionFile, next.Resumed, old.Session, old.SessionFile)
	}
	silentProofNote("%s: agent process %d and its shim %d are gone; agent process %d under the shim %d runs session %s at generation %d (resumed %t)",
		checkpoint, old.PID, old.PPID, next.PID, next.PPID, next.Session, next.Generation, next.Resumed)
	r.process = next
	r.waits = len(r.records(silentProofWaitRanOut))
}

// awaitProcess waits for a process of the row's claim that started after old, and answers it. A
// prompt of that process is kept for the row's next read (early). It stops the row, answering
// false, where a prompt reaches old instead, which it answers silent, where the claim fails, where
// the daemon's wait for the turn runs out on old a second time since the row's last charge (the
// charge that was to retire it retired nothing), or where no process starts within the row's
// bound.
func (r *silentProofRow) awaitProcess(checkpoint string, old silentProofProcess) (silentProofProcess, bool) {
	r.t.Helper()
	deadline := time.Now().Add(silentProofWithin)
	tick := time.NewTicker(idleRigPoll)
	defer tick.Stop()
	for {
		select {
		case p := <-r.arrivals:
			if p.PID == old.PID {
				p.action <- silentProofSilent
				r.stop(checkpoint, "delivery %s reached agent process %d, which the charge was to retire: the charge retired nothing", p.Delivery, p.PID)
				return silentProofProcess{}, false
			}
			r.early = p
		case <-tick.C:
		}
		processes := r.control.processesOf(r.issue.key)
		if at := slices.IndexFunc(processes, func(process silentProofProcess) bool { return process.At.After(old.At) && process.PID != old.PID }); at >= 0 {
			return processes[len(processes)-1], true
		}
		if held := r.claim(); held.State == string(supervise.StateFailed) {
			r.stop(checkpoint, "the claim failed (%s) instead of being relaunched", silentProofFailure(held))
			return silentProofProcess{}, false
		}
		if ranOut := len(r.records(silentProofWaitRanOut)); ranOut > r.waits+1 {
			r.stop(checkpoint, "the daemon's wait for the turn ran out %d times on agent process %d since the row's last charge, and no process started: the charge retired nothing",
				ranOut-r.waits, old.PID)
			return silentProofProcess{}, false
		}
		if time.Now().After(deadline) {
			r.stop(checkpoint, "no process of %s started within %s", r.token, silentProofWithin)
			return silentProofProcess{}, false
		}
	}
}

// gone waits, under the row's bound, until process and its shim have both ended, and answers
// whether they did.
func (r *silentProofRow) gone(process silentProofProcess) bool {
	return testwait.Holds(silentProofWithin, idleRigPoll, func() bool {
		return silentProofGone(process.PID) && silentProofGone(process.PPID)
	})
}

// failedAtBound holds what follows the charge that spends the last retirement: the claim failed with
// failure.cause prompt_retires_exhausted and failure.attempts at the prompt failure limit and the
// retirement limit, the process the row read and its shim gone, and, for two relaunch pacings, no
// process started for the claim, no launcher started for its pod and no prompt arrived. It stops the
// row where a prompt arrives, a process starts or the daemon's wait for the turn runs out a second
// time since the row's last charge before the claim fails.
func (r *silentProofRow) failedAtBound(checkpoint string) {
	r.t.Helper()
	if r.stopped {
		return
	}
	old := r.process
	var held api.OperatorClaim
	deadline := time.Now().Add(silentProofWithin)
	tick := time.NewTicker(idleRigPoll)
	defer tick.Stop()
	for {
		select {
		case p := <-r.arrivals:
			p.action <- silentProofSilent
			r.stop(checkpoint, "delivery %s reached agent process %d: the claim was not failed at the retirement bound", p.Delivery, p.PID)
			return
		case <-tick.C:
		}
		processes := r.control.processesOf(r.issue.key)
		if next := processes[len(processes)-1]; next.At.After(old.At) && next.PID != old.PID {
			r.stop(checkpoint, "agent process %d started in session %s (resumed %t): the claim was relaunched instead of failed at the retirement bound",
				next.PID, next.Session, next.Resumed)
			return
		}
		if held = r.claim(); held.State == string(supervise.StateFailed) {
			break
		}
		if ranOut := len(r.records(silentProofWaitRanOut)); ranOut > r.waits+1 {
			r.stop(checkpoint, "the daemon's wait for the turn ran out %d times on agent process %d since the row's last charge, and the claim is %s: the charge did not fail it at the retirement bound",
				ranOut-r.waits, old.PID, held.State)
			return
		}
		if time.Now().After(deadline) {
			r.stop(checkpoint, "the claim did not fail within %s; it is %s", silentProofWithin, held.State)
			return
		}
	}
	if f := held.Failure; f == nil || f.Cause != supervise.CausePromptRetiresExhausted ||
		f.Attempts.PromptFailures != silentProofFailureLimit || f.Attempts.PromptRetires != silentProofRetireLimit {
		r.mismatch(checkpoint, "the claim failed with %s, want cause %s with attempts of %d failures and %d retirements",
			silentProofFailure(held), supervise.CausePromptRetiresExhausted, silentProofFailureLimit, silentProofRetireLimit)
	}
	if !r.gone(old) {
		r.mismatch(checkpoint, "agent process %d or its shim %d still runs after the claim failed", old.PID, old.PPID)
	}
	starts, processes := r.rig.pods.starts(r.issue.pod), len(r.control.processesOf(r.issue.key))
	quiet := time.Now().Add(r.quietFor)
	for wait := time.Until(quiet); wait > 0; wait = time.Until(quiet) {
		select {
		case p := <-r.arrivals:
			p.action <- silentProofSilent
			r.mismatch(checkpoint, "delivery %s reached agent process %d after the claim failed", p.Delivery, p.PID)
		case <-time.After(wait):
		}
	}
	if started := len(r.control.processesOf(r.issue.key)) - processes; started != 0 {
		r.mismatch(checkpoint, "%d processes of the claim started within %s of its failure, want none", started, r.quietFor)
	}
	if launched := r.rig.pods.starts(r.issue.pod) - starts; launched != 0 {
		r.mismatch(checkpoint, "the pod's launchers started %d more times within %s of the claim's failure, want none", launched, r.quietFor)
	}
	silentProofNote("%s: %s; agent process %d and its shim %d are gone; for %s no process started, no launcher started and no prompt arrived",
		checkpoint, silentProofFailure(held), old.PID, old.PPID, r.quietFor)
}

// notFailed holds that the claim as p's arrival read it is not failed and holds no failure record.
func (r *silentProofRow) notFailed(checkpoint string, p *silentProofPrompt) {
	if p == nil {
		return
	}
	if held := p.read; held.State == string(supervise.StateFailed) || held.Failure != nil {
		r.mismatch(checkpoint, "the claim is %s, want it not failed", silentProofFailure(held))
	}
}

// noTurnStarted holds that the daemon logged no turn start of the claim since the row began, so no
// turn's reset supplied what the row read. It holds whether or not the row stopped.
func (r *silentProofRow) noTurnStarted(checkpoint string) {
	if started := len(r.turnStarts()) - r.turnsAtStart; started != 0 {
		r.mismatch(checkpoint, "the daemon logged %d turn starts of the claim since the row began, want none", started)
	}
}

// records is every record the daemon logged of the row's claim with msg, in order. A wait reads
// the daemon's whole log at each of its ticks, so a line is decoded only where it holds msg.
func (r *silentProofRow) records(msg string) []map[string]any {
	var records []map[string]any
	for rest := r.rig.logs.String(); rest != ""; {
		var line string
		line, rest, _ = strings.Cut(rest, "\n")
		if !strings.Contains(line, msg) {
			continue
		}
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil || entry["msg"] != msg || entry["claim"] != string(r.token) {
			continue
		}
		records = append(records, entry)
	}
	return records
}

// turnStarts is every `supervise: a turn started` record of the row's claim, in order.
func (r *silentProofRow) turnStarts() []map[string]any { return r.records(silentProofTurnStarted) }

// refusals is how many `supervise: the agent refused the prompt` records the daemon logged of the
// row's claim and delivery.
func (r *silentProofRow) refusals(delivery string) int {
	return r.rig.logged(silentProofRefused, map[string]string{"claim": string(r.token), "delivery": delivery})
}

// answers is how many records the daemon logged of the row's claim that it took a result with no
// turn run for the answer of delivery's prompt whose wait for its turn ran out
// (silentProofAnsweredOut).
func (r *silentProofRow) answers(delivery string) int {
	answers := 0
	for _, record := range r.records(silentProofAnsweredOut) {
		if record["delivery"] == delivery {
			answers++
		}
	}
	return answers
}

// turn holds the turn the agent started after the daemon had logged mark turn starts of the claim,
// while it runs: the daemon's start record of it and the claim working, both counters at zero, and
// whom the daemon took the turn for. delivery is the task's delivery for a turn that takes the
// task, the late turn of its acknowledged prompt, which the daemon confirms (ConfirmedAt set, as
// store.ReadClaim reads it) and whose start record names it, and "" for the agent's own turn,
// which leaves the pending task unconfirmed and whose start record names no delivery. A prompt
// that reaches the agent before its own turn starts is refused, as one before the signal is. Then
// it has the agent end the turn.
func (r *silentProofRow) turn(checkpoint string, mark int, delivery string) {
	r.t.Helper()
	if r.stopped {
		return
	}
	var held api.OperatorClaim
	var starts []map[string]any
	deadline := time.Now().Add(silentProofWithin)
	tick := time.NewTicker(idleRigPoll)
	defer tick.Stop()
	for {
		select {
		case p := <-r.arrivals:
			if delivery == "" {
				r.answer(p, silentProofRefuse)
				silentProofNote("delivery %s reached agent process %d before its own turn started: refused first", p.Delivery, p.PID)
				continue
			}
			p.action <- silentProofSilent
			r.mismatch(checkpoint, "delivery %s reached agent process %d while its turn was to start", p.Delivery, p.PID)
		case <-tick.C:
		}
		// The view is published at the decision's end, after the record is logged: the claim reads
		// working once the start's whole decision has landed.
		if starts = r.turnStarts(); len(starts) > mark {
			if held = r.claim(); held.State == string(supervise.StateWorking) {
				break
			}
		}
		if time.Now().After(deadline) {
			r.stop(checkpoint, "no turn start of the claim was read within %s; the claim is %s", silentProofWithin, held.State)
			return
		}
	}
	named, _ := starts[mark]["delivery"].(string)
	r.counters(checkpoint, held, 0, 0)
	stored, found, err := r.store.ReadClaim(context.Background(), r.token)
	if err != nil || !found {
		r.fatal(checkpoint, "read the claim %s from the store: %v (found %t)", r.token, err, found)
	}
	confirmed := "no pending task"
	if p := stored.Pending; p != nil {
		confirmed = "pending task " + p.ID + " unconfirmed"
		if !p.ConfirmedAt.IsZero() {
			confirmed = "pending task " + p.ID + " confirmed at " + p.ConfirmedAt.UTC().Format(time.RFC3339Nano)
		}
	}
	silentProofNote("%s: the start record names delivery %q; %d failures, %d retirements while it runs; the store holds %s",
		checkpoint, named, held.Budgets.PromptFailures, held.Budgets.PromptRetires, confirmed)
	switch {
	case delivery != "":
		if stored.Pending == nil || stored.Pending.ConfirmedAt.IsZero() {
			r.mismatch(checkpoint, "the store holds %s: the daemon did not take the turn for the task", confirmed)
		}
		if named != delivery {
			r.mismatch(checkpoint, "the turn's start record names delivery %q, want %q, the task's", named, delivery)
		}
	default:
		if stored.Pending == nil {
			r.mismatch(checkpoint, "the claim holds no pending task, which the agent's own turn leaves pending")
		} else if !stored.Pending.ConfirmedAt.IsZero() {
			r.mismatch(checkpoint, "the store holds %s: the daemon took the agent's own turn for the task's (a send was in flight at its start)", confirmed)
		}
		if named != "" {
			r.mismatch(checkpoint, "the turn's start record names delivery %q: the daemon took the agent's own turn for that task's", named)
		}
	}
	r.control.endTurn(r.process.PID)
	silentProofNote("ended agent process %d's turn", r.process.PID)
}

// ownTurn refuses p and holds what follows before the agent's own turn: the daemon's record of the
// refusal, and the claim at 0 failures and 1 retirement. The refusal ends the shim's record of the
// delivery, so the sweep's next send of the task reaches the agent again: a send that reaches it
// before the signal is refused and held the same way first, so no prompt of the task is
// outstanding and no send unanswered when the agent starts its turn. Then it signals the turn, and
// answers how many turn starts the daemon had logged of the claim by then.
func (r *silentProofRow) ownTurn(p *silentProofPrompt) int {
	r.t.Helper()
	for p != nil && !r.stopped {
		checkpoint := "the refusal of delivery " + p.Delivery
		records, failures := r.refusals(p.Delivery), silentProofSendFailures(p.read)
		r.answer(p, silentProofRefuse)
		// The record is logged inside the refusal's decision and the view published at its end,
		// which the send failure it counts on the task shows.
		r.within(checkpoint, "the daemon's record of the refusal", func() bool {
			return r.refusals(p.Delivery) > records && silentProofSendFailures(r.claim()) > failures
		})
		held := r.claim()
		silentProofNote("%s: the daemon recorded it; %d failures, %d retirements", checkpoint, held.Budgets.PromptFailures, held.Budgets.PromptRetires)
		r.counters(checkpoint, held, 0, 1)
		p = r.take()
		if p != nil {
			p.read = r.claim()
			silentProofNote("delivery %s reached agent process %d before the signal: it is refused first", p.Delivery, p.PID)
			if p.PID != r.process.PID {
				r.mismatch(checkpoint, "delivery %s reached agent process %d, want %d", p.Delivery, p.PID, r.process.PID)
			}
		}
	}
	if r.stopped {
		return 0
	}
	mark := len(r.turnStarts())
	r.control.signal(r.process.PID, silentProofOwnTurnSignal)
	silentProofNote("signalled agent process %d's own turn", r.process.PID)
	return mark
}

// take is a prompt already waiting for the row, nil where none is.
func (r *silentProofRow) take() *silentProofPrompt {
	if p := r.early; p != nil {
		r.early = nil
		return p
	}
	select {
	case p := <-r.arrivals:
		return p
	default:
		return nil
	}
}

// serve answers p with a turn the row ends at once, which serves the claim's task, and waits for
// the claim to settle, so it runs nothing after its row's last checkpoint.
func (r *silentProofRow) serve(p *silentProofPrompt) {
	r.t.Helper()
	if p == nil || r.stopped {
		return
	}
	r.answer(p, silentProofTakeTurn)
	r.control.endTurn(r.process.PID)
	r.settle("the task served after the row's last checkpoint")
}

// silentProofSendFailures is the count of failed sends the claim's pending task carries.
func silentProofSendFailures(held api.OperatorClaim) int {
	if held.Pending == nil {
		return 0
	}
	return held.Pending.SendFailures
}

// silentProofDeliveredAt is the latest acknowledgement of a prompt of the claim's pending task as
// the daemon took it, the zero time where it holds none.
func silentProofDeliveredAt(held api.OperatorClaim) time.Time {
	if held.Pending == nil || held.Pending.DeliveredAt == nil {
		return time.Time{}
	}
	return *held.Pending.DeliveredAt
}

// silentProofFailure is the claim's state and failure record, as a mismatch names them.
func silentProofFailure(held api.OperatorClaim) string {
	f := held.Failure
	if f == nil {
		return "state " + held.State + " with no failure record"
	}
	return fmt.Sprintf("state %s, failure.cause %s, failure.attempts %d failures and %d retirements (%s)",
		held.State, f.Cause, f.Attempts.PromptFailures, f.Attempts.PromptRetires, f.Detail)
}

// silentProofGone is whether no process runs as pid: kill(pid, 0) finds none, or the one it finds
// has exited and waits for its parent to reap it (state Z in /proc/<pid>/stat), which kill -0 still
// finds.
func silentProofGone(pid int) bool {
	if pid <= 0 {
		return true
	}
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return true
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	text := string(stat)
	end := strings.LastIndexByte(text, ')')
	return end >= 0 && end+2 < len(text) && text[end+2] == 'Z'
}

// ---- the rows ----------------------------------------------------------------------------------------

// silentRetire is the row of a worker that acknowledges every prompt and answers none: the task's
// send reaches the agent at 0/0 and is answered silent, the next two charges, of sends the shim
// answers, read 1/0 and 2/0, and the third retires the process and relaunches its session; there
// the first send reaches the new process at 0/1, the next two charges read 1/1 and 2/1, and the
// third fails the claim at the retirement bound, with nothing relaunched after it.
func (r *silentProofRow) silentRetire() {
	r.deliver("Silent-retire: acknowledge this task and take no turn.")
	r.silentRun("the first run", 0)
	r.relaunched("the first run's third charge")
	r.silentRun("the second run", 1)
	r.failedAtBound("the second run's third charge")
}

// answerBetween is the row of a worker whose run of silent charges an answer interrupts. The
// answer is the result of the prompt the agent acknowledged, written after the run's second charge
// and saying it ran no turn: the prompt finished locally, as an extension's command does. Every
// send of the task since that prompt was the shim's to answer, so it is the one prompt the agent
// can answer. The daemon takes it for the answer of the prompt whose wait ran out and charges
// nothing more (waitedOutAnswer, answeredLive), and the result ends the shim's record, so the
// next send reaches the same process, at 0 failures, and only the third silent charge after it
// retires. After that retirement, one silent charge and the same answer read 0 failures and still
// 1 retirement at the next send, on the same process, and only the third silent charge after it
// reaches the second retirement and fails the claim. No turn starts in the row.
func (r *silentProofRow) answerBetween() {
	r.deliver("Answer-between: acknowledge this task and take no turn.")
	p := r.prompt("the first run, the send that reaches the agent", 0, 0)
	r.answer(p, silentProofSilent)
	r.charged("the first run, charge 1", 1, 0)
	r.charged("the first run, charge 2", 2, 0)
	r.answered("the result with no turn at 2 failures", p)
	r.silentRun("after the first answer", 0)
	r.relaunched("the third silent charge after the first answer")
	p = r.prompt("the relaunch's run, the send that reaches the agent", 0, 1)
	r.answer(p, silentProofSilent)
	r.charged("the relaunch's run, charge 1", 1, 1)
	r.answered("the result with no turn at 1 failure and 1 retirement", p)
	r.silentRun("after the second answer", 1)
	r.failedAtBound("the third silent charge after the second answer")
	r.noTurnStarted("no turn started in the row")
}

// taskTurnResets is the row of a turn that takes the task: after one retirement, the relaunch's
// first send reaches the agent at 0/1 and is answered silent, and its charge reads 1/1. The agent
// then starts the turn of that prompt, past the wait for it, as Oh My Pi does once a slow pre-turn
// is over; the prompt is still outstanding, so the daemon attributes the start, which names no
// delivery, to the task (turnAnswers: turnByPrompt), and while it runs both counters read zero.
// The turn ends with the prompt's result, which serves the task. A new task then reaches the agent
// at 0/0, its charges read 1/0 and 2/0, and only its third retires and relaunches the session,
// whose first send reads 0/1 with the claim not failed.
func (r *silentProofRow) taskTurnResets() {
	r.deliver("Task-turn-resets: the first task.")
	r.silentRun("the first task", 0)
	r.relaunched("the first task's third charge")
	p := r.prompt("the relaunch's send", 0, 1)
	r.answer(p, silentProofSilent)
	r.charged("the relaunch's charge", 1, 1)
	if p != nil && !r.stopped {
		mark := len(r.turnStarts())
		r.control.signal(r.process.PID, silentProofLateTurnSignal)
		silentProofNote("signalled agent process %d to start the turn of request %s", r.process.PID, p.ID)
		r.turn("the turn of the acknowledged prompt", mark, p.Delivery)
	}
	if !r.stopped {
		r.settle("the task served by its turn")
	}
	r.deliver("Task-turn-resets: the second task.")
	r.silentRun("the second task", 0)
	r.relaunched("the second task's third charge")
	checkpoint := "the relaunch's send after the turn"
	p = r.prompt(checkpoint, 0, 1)
	r.notFailed(checkpoint, p)
	r.serve(p)
}

// ownTurnResets is the row of a turn of the agent's own: after one retirement, the relaunch's first
// send reads 0/1 and is refused, so no prompt of the task is outstanding and no send unanswered;
// the agent then starts a turn that names no delivery, which the daemon attributes to no task
// (turnAnswers: turnNone); while it runs both counters read zero and the pending task stays
// unconfirmed. The task, sent again at the turn's end, reaches the agent at 0/0, its charges read
// 1/0 and 2/0, and only its third retires and relaunches the session, whose first send reads 0/1
// with the claim not failed.
func (r *silentProofRow) ownTurnResets() {
	r.deliver("Own-turn-resets: acknowledge this task and take no turn.")
	r.silentRun("the first run", 0)
	r.relaunched("the first run's third charge")
	p := r.prompt("the relaunch's send, refused", 0, 1)
	mark := r.ownTurn(p)
	r.turn("the agent's own turn", mark, "")
	r.silentRun("the task sent again after the own turn", 0)
	r.relaunched("the third silent charge after the own turn")
	checkpoint := "the relaunch's send after the own turn"
	p = r.prompt(checkpoint, 0, 1)
	r.notFailed(checkpoint, p)
	r.serve(p)
}
