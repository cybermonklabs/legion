//go:build e2e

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
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

const (
	silentProofRetire   = "silent-retire"
	silentProofAnswer   = "answer-between"
	silentProofTaskTurn = "task-turn-resets"
	silentProofOwnTurn  = "own-turn-resets"
)

const (
	silentProofFailureLimit   = 3
	silentProofRetireLimit    = 2
	silentProofRPCTimeout     = 8 * time.Second
	silentProofProbeInterval  = 2 * time.Second
	silentProofWakesPerMinute = 12
	silentProofWakeBurst      = 1
)

const silentProofWithin = 3 * time.Minute

const (
	silentProofSilent             = "silent"
	silentProofRefuse             = "refuse"
	silentProofTakeTurn           = "take-turn"
	silentProofOwnTurnSignal      = "own-turn"
	silentProofLateTurnSignal     = "late-turn"
	silentProofNoTurnResultSignal = "no-turn-result"
)

const silentProofSignalWait = 20 * time.Second

const (
	silentProofTurnStarted = "supervise: a turn started"
	silentProofRefused     = "supervise: the agent refused the prompt"
	silentProofWaitRanOut  = "supervise: acknowledged, and no turn started within the wait"
	silentProofAnsweredOut = "supervise: a prompt whose wait for its turn ran out was answered with no turn; it was charged when the wait ran out, so nothing more is charged"
)

type silentProof struct {
	t        *testing.T
	rig      *idleWakeRig
	adapter  *launchAdapterRig
	control  *silentProofControl
	store    *store.Store
	evidence string

	adapterTool, agentTool, sessions, image string

	quietFor time.Duration
}

//nolint:paralleltest // it names the launch adapter's mapping in the process's environment (t.Setenv), which every in-process launcher hands the role it starts.
func TestASilentWorkerIsRetiredRelaunchedAndStoppedLive(t *testing.T) {
	p := newSilentProof(t)
	p.row(silentProofRetire, (*silentProofRow).silentRetire)
	p.row(silentProofAnswer, (*silentProofRow).answerBetween)
	p.row(silentProofTaskTurn, (*silentProofRow).taskTurnResets)
	p.row(silentProofOwnTurn, (*silentProofRow).ownTurnResets)
}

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
	for _, pkg := range []string{"pi-envoy", "pi-legion"} {
		if err := os.MkdirAll(filepath.Join(p.image, pkg), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p.adapter = newLaunchAdapterRig(t, legion, filepath.Join(p.evidence, "launch-adapter"), "")
	p.control = newSilentProofControl(t)
	p.quietFor = 2 * wakepace.New(silentProofWakesPerMinute, silentProofWakeBurst, rand.N[time.Duration]).Pace()

	t.Cleanup(p.keepEvidence)
	newIdleWakeRigWith(t, idleRigOptions{
		configure:   p.configure,
		Clock:       supervise.RealClock{},
		launchTools: p.launchTools,
		// Each row's implementer reports its task before the row starts (silentProofRow.begin), and a plan with no
		// unfinished task makes the daemon ask Dispatch to close the issue (core/taskgraph/decide.go:79-80), which would
		// stop the claim the row works on. So its task merges its own work, as Dispatch takes an implementer's task that
		// no other task needs (envoy dispatch/workflowstore/task_dependency_graph.go:89-102): such a task stays
		// unfinished from its report until Dispatch shows its merge delivered (internal/daemon/task_reconcile.go:2813-2817).
		MergingRole: claim.RoleImplementer,
		BeforeBoot:  p.beforeBoot,
	}, nil, silentProofRetire, silentProofAnswer, silentProofTaskTurn, silentProofOwnTurn)
	cfg := p.rig.cfg
	silentProofNote("nats-server %s, the server testnats.URL handed the rig", p.rig.natsVersion())
	silentProofNote("prompt_failure_limit %d", cfg.PromptFailureLimit)
	silentProofNote("prompt_retire_limit %d", cfg.PromptRetireLimit)
	silentProofNote("worker_rpc_timeout_seconds %d", int(cfg.WorkerRPCTimeout/time.Second))
	silentProofNote("probe_interval_seconds %d", int(cfg.ProbeInterval/time.Second))
	silentProofNote("worker_wakes_per_minute %d, worker_wake_burst %d: two relaunch pacings are %s", cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst, p.quietFor)
	st, err := testpg.OpenStore(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the rig's store: %v", err)
	}
	t.Cleanup(st.Close)
	p.store = st
	return p
}

func (p *silentProof) configure(cfg *config.Config) {
	cfg.PromptFailureLimit = silentProofFailureLimit
	cfg.PromptRetireLimit = silentProofRetireLimit
	cfg.WorkerRPCTimeout = silentProofRPCTimeout
	cfg.ProbeInterval = silentProofProbeInterval
	cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = silentProofWakesPerMinute, silentProofWakeBurst
}

func (p *silentProof) beforeBoot(r *idleWakeRig) {
	p.rig = r
	r.kube.mu.Lock()
	r.kube.onPodReady = p.podReady
	r.kube.mu.Unlock()
}

func (p *silentProof) launchTools(o *sandbox.Options) {
	o.Tools.Legion = p.adapterTool
	o.Agent = []string{p.agentTool, "--control", p.control.url, "--rig", p.rig.agents.url, "--sessions", p.sessions}
}

func (p *silentProof) podReady(pod, uid string, roles map[string]string) {
	r := p.rig
	at := slices.IndexFunc(r.issues, func(issue idleRigIssue) bool { return issue.pod == pod })
	if at < 0 {
		r.podReady(r.kube, pod, uid, roles)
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
	root := launchAdapterPod{issue: issue.key, image: p.image, workspace: workspace, workspaceDir: r.pods.workspace}
	r.pods.podReady(r.kube.prefix, pod, uid, issue.key, wanted, nil, func(role, dir string, _ *idleRigPodProcesses) {
		r.agents.setPrivate(issue.key, role, dir)
		if err := p.adapter.record(root, role, dir); err != nil {
			p.t.Errorf("record the pod root of %s/%s for the launch adapter: %v", pod, role, err)
		}
	})
}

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

func silentProofNote(format string, args ...any) {
	fmt.Printf("   "+format+"\n", args...)
}

type silentProofControl struct {
	url  string
	done chan struct{}

	mu      sync.Mutex
	roles   map[string]*silentProofRole
	ends    map[int]chan struct{}
	signals map[int]chan string
	reports []silentProofReport
}

type silentProofRole struct {
	processes []silentProofProcess
	arrivals  chan *silentProofPrompt
	scripted  bool
}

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

type silentProofReport struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"`
	Report any       `json:"report"`
}

func newSilentProofControl(t *testing.T) *silentProofControl {
	t.Helper()
	c := &silentProofControl{done: make(chan struct{}), roles: map[string]*silentProofRole{},
		ends: map[int]chan struct{}{}, signals: map[int]chan string{}}
	server := httptest.NewServer(c)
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
	role := c.roleLocked(process.Issue, process.Role)
	role.processes = append(role.processes, process)
	c.ends[process.PID] = make(chan struct{}, 1)
	c.signals[process.PID] = make(chan string, 1)
	c.reportLocked("start", process)
	c.mu.Unlock()
	writeIdleRigJSON(w, map[string]string{})
}

func (c *silentProofControl) prompted(w http.ResponseWriter, req *http.Request) {
	p := &silentProofPrompt{action: make(chan string, 1)}
	if err := json.NewDecoder(req.Body).Decode(p); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	c.mu.Lock()
	role := c.roleLocked(p.Issue, p.Role)
	handed := false
	if role.scripted {
		select {
		case role.arrivals <- p:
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
	scripted, end := c.roleLocked(turn.Issue, turn.Role).scripted, c.ends[turn.PID]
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

func (c *silentProofControl) roleLocked(issue, role string) *silentProofRole {
	key := idleRigKey(issue, role)
	held, ok := c.roles[key]
	if !ok {
		held = &silentProofRole{arrivals: make(chan *silentProofPrompt, 256)}
		c.roles[key] = held
	}
	return held
}

func (c *silentProofControl) script(issue, role string, on bool) chan *silentProofPrompt {
	c.mu.Lock()
	defer c.mu.Unlock()
	held := c.roleLocked(issue, role)
	held.scripted = on
	return held.arrivals
}

func (c *silentProofControl) processesOf(issue, role string) []silentProofProcess {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.roleLocked(issue, role).processes)
}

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

func (c *silentProofControl) reportLocked(kind string, report any) {
	c.reports = append(c.reports, silentProofReport{At: time.Now().UTC(), Kind: kind, Report: report})
}

func (c *silentProofControl) kept() []silentProofReport {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.reports)
}

type silentProofRow struct {
	*silentProof
	t            *testing.T
	name         string
	api          *daemon
	issue        idleRigIssue
	role         string
	token        claim.Token
	arrivals     chan *silentProofPrompt
	early        *silentProofPrompt
	process      silentProofProcess
	turnsAtStart int
	waits        int
	mismatches   []string
	checkpoints  []string
	stopped      bool
}

func (p *silentProof) row(name string, body func(*silentProofRow)) {
	p.t.Run(name, func(t *testing.T) {
		started := time.Now()
		issue := p.rig.issue(name)
		r := &silentProofRow{silentProof: p, t: t, name: name, issue: issue, role: string(issue.role), token: p.rig.token(issue),
			api: &daemon{t: t, cfg: p.rig.cfg, transport: p.rig.api.transport, client: p.rig.api.client, base: p.rig.api.base}}
		defer r.end(started)
		fmt.Printf("== %s\n", name)
		r.begin()
		body(r)
	})
}

func (r *silentProofRow) begin() {
	r.t.Helper()
	// The implementer's task ends with its report before the row, as in a real run: until that report the claim keeps
	// its task launch's delivery and refuses every other delivery (reportTask), so it never holds no task. The report's
	// waits are the row's own, each bounded by silentProofWithin.
	r.rig.reportTask(r.t, r.api, r.issue, func(what func() string, done func() bool) { r.withinText("the report", what, done) })
	held := r.settle("before the row")
	r.arrivals = r.control.script(r.issue.key, r.role, true)
	processes := r.control.processesOf(r.issue.key, r.role)
	if len(processes) == 0 {
		r.fatal("before the row", "the scripted agent of %s/%s reported no process", r.issue.key, r.role)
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

func (r *silentProofRow) quiet() {
	r.control.script(r.issue.key, r.role, false)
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

func (r *silentProofRow) mismatch(checkpoint, format string, args ...any) {
	text := checkpoint + ": " + fmt.Sprintf(format, args...)
	r.mismatches = append(r.mismatches, text)
	if !slices.Contains(r.checkpoints, checkpoint) {
		r.checkpoints = append(r.checkpoints, checkpoint)
	}
	silentProofNote("MISMATCH %s", text)
}

func (r *silentProofRow) stop(checkpoint, format string, args ...any) {
	r.mismatch(checkpoint, format, args...)
	r.stopped = true
}

func (r *silentProofRow) fatal(checkpoint, format string, args ...any) {
	r.t.Helper()
	r.mismatch(checkpoint, format, args...)
	r.t.FailNow()
}

func (r *silentProofRow) within(checkpoint, what string, condition func() bool) {
	r.t.Helper()
	r.withinText(checkpoint, func() string { return what }, condition)
}

// withinText is within with a text read when the bound runs out, so the text can name what the last poll found.
func (r *silentProofRow) withinText(checkpoint string, what func() string, condition func() bool) {
	r.t.Helper()
	if !testwait.Holds(silentProofWithin, idleRigPoll, condition) {
		r.fatal(checkpoint, "timed out after %s waiting for %s", silentProofWithin, what())
	}
}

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

func (r *silentProofRow) settle(checkpoint string) api.OperatorClaim {
	r.t.Helper()
	var held api.OperatorClaim
	var since time.Time
	r.within(checkpoint, string(r.token)+" to hold no task and run no turn", func() bool {
		held = r.claim()
		switch {
		case held.Pending != nil || !claimHeldIn(held, supervise.StateIdle, nil):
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
		processes := r.control.processesOf(r.issue.key, r.role)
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
		if held := r.claim(); silentProofEnded(held) {
			r.stop(checkpoint, "the claim ended (%s) before the prompt arrived", silentProofFailure(held))
			return nil
		}
		if time.Now().After(deadline) {
			r.stop(checkpoint, "no prompt arrived within %s", silentProofWithin)
			return nil
		}
	}
}

func (r *silentProofRow) answer(p *silentProofPrompt, action string) {
	if p == nil {
		return
	}
	p.action <- action
	silentProofNote("answered delivery %s at agent process %d: %s", p.Delivery, p.PID, action)
}

func (r *silentProofRow) counters(checkpoint string, held api.OperatorClaim, failures, retires int) {
	if got := held.Budgets; got.PromptFailures != failures || got.PromptRetires != retires {
		r.mismatch(checkpoint, "read %d failures and %d retirements, want %d and %d", got.PromptFailures, got.PromptRetires, failures, retires)
	}
}

func (r *silentProofRow) silentRun(run string, retires int) {
	p := r.prompt(run+", the send that reaches the agent", 0, retires)
	r.answer(p, silentProofSilent)
	for failures := 1; failures < silentProofFailureLimit; failures++ {
		r.charged(fmt.Sprintf("%s, charge %d", run, failures), failures, retires)
	}
}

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
		if silentProofEnded(held) {
			r.stop(checkpoint, "the claim ended (%s) before the charge was read", silentProofFailure(held))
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

func (r *silentProofRow) answered(checkpoint string, p *silentProofPrompt) {
	r.t.Helper()
	if p == nil || r.stopped {
		return
	}
	records := r.answers(p.Delivery)
	r.control.signal(r.process.PID, silentProofNoTurnResultSignal)
	silentProofNote("signalled agent process %d to write the result of request %s with no turn run", r.process.PID, p.ID)
	r.within(checkpoint, "the daemon's record of the answer", func() bool { return r.answers(p.Delivery) > records })
	silentProofNote("%s: the daemon took the result for the answer of delivery %s's prompt, whose wait for its turn ran out",
		checkpoint, p.Delivery)
}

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
		processes := r.control.processesOf(r.issue.key, r.role)
		if slices.ContainsFunc(processes, func(process silentProofProcess) bool { return process.At.After(old.At) && process.PID != old.PID }) {
			return processes[len(processes)-1], true
		}
		if held := r.claim(); silentProofEnded(held) {
			r.stop(checkpoint, "the claim ended (%s) instead of being relaunched", silentProofFailure(held))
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

func (r *silentProofRow) gone(process silentProofProcess) bool {
	return testwait.Holds(silentProofWithin, idleRigPoll, func() bool {
		return silentProofGone(process.PID) && silentProofGone(process.PPID)
	})
}

// exhaustedAtBound reads the charge at the retirement bound: the daemon ends a task worker whose prompt retirements ran
// out as exhausted, with cause prompt_retires_exhausted (supervise/budgets.go:680-685), and starts nothing of it again.
// The bound does not fail the claim, so a failed claim stops the row.
func (r *silentProofRow) exhaustedAtBound(checkpoint string) {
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
			r.stop(checkpoint, "delivery %s reached agent process %d: the claim was not exhausted at the retirement bound", p.Delivery, p.PID)
			return
		case <-tick.C:
		}
		processes := r.control.processesOf(r.issue.key, r.role)
		if next := processes[len(processes)-1]; next.At.After(old.At) && next.PID != old.PID {
			r.stop(checkpoint, "agent process %d started in session %s (resumed %t): the claim was relaunched instead of exhausted at the retirement bound",
				next.PID, next.Session, next.Resumed)
			return
		}
		if held = r.claim(); claimHeldIn(held, supervise.StateExhausted, nil) {
			break
		}
		if claimHeldIn(held, supervise.StateFailed, nil) {
			r.stop(checkpoint, "the claim failed (%s) at the retirement bound, want it exhausted", silentProofFailure(held))
			return
		}
		if ranOut := len(r.records(silentProofWaitRanOut)); ranOut > r.waits+1 {
			r.stop(checkpoint, "the daemon's wait for the turn ran out %d times on agent process %d since the row's last charge, and the claim is %s: the charge did not exhaust it at the retirement bound",
				ranOut-r.waits, old.PID, held.State)
			return
		}
		if time.Now().After(deadline) {
			r.stop(checkpoint, "the claim was not exhausted within %s; it is %s", silentProofWithin, held.State)
			return
		}
	}
	if f := held.Failure; f == nil || f.Cause != supervise.CausePromptRetiresExhausted ||
		f.Attempts.PromptFailures != silentProofFailureLimit || f.Attempts.PromptRetires != silentProofRetireLimit {
		r.mismatch(checkpoint, "the claim is exhausted with %s, want cause %s with attempts of %d failures and %d retirements",
			silentProofFailure(held), supervise.CausePromptRetiresExhausted, silentProofFailureLimit, silentProofRetireLimit)
	}
	if !r.gone(old) {
		r.mismatch(checkpoint, "agent process %d or its shim %d still runs after the claim was exhausted", old.PID, old.PPID)
	}
	starts, processes := r.rig.pods.starts(r.issue.pod), len(r.control.processesOf(r.issue.key, r.role))
	quiet := time.Now().Add(r.quietFor)
	for wait := time.Until(quiet); wait > 0; wait = time.Until(quiet) {
		select {
		case p := <-r.arrivals:
			p.action <- silentProofSilent
			r.mismatch(checkpoint, "delivery %s reached agent process %d after the claim was exhausted", p.Delivery, p.PID)
		case <-time.After(wait):
		}
	}
	if started := len(r.control.processesOf(r.issue.key, r.role)) - processes; started != 0 {
		r.mismatch(checkpoint, "%d processes of the claim started within %s of its exhaustion, want none", started, r.quietFor)
	}
	if launched := r.rig.pods.starts(r.issue.pod) - starts; launched != 0 {
		r.mismatch(checkpoint, "the pod's launchers started %d more times within %s of the claim's exhaustion, want none", launched, r.quietFor)
	}
	silentProofNote("%s: %s; agent process %d and its shim %d are gone; for %s no process started, no launcher started and no prompt arrived",
		checkpoint, silentProofFailure(held), old.PID, old.PPID, r.quietFor)
}

func (r *silentProofRow) notFailed(checkpoint string, p *silentProofPrompt) {
	if p == nil {
		return
	}
	if held := p.read; silentProofEnded(held) || held.Failure != nil {
		r.mismatch(checkpoint, "the claim is %s, want it neither failed nor exhausted", silentProofFailure(held))
	}
}

func (r *silentProofRow) noTurnStarted(checkpoint string) {
	if started := len(r.turnStarts()) - r.turnsAtStart; started != 0 {
		r.mismatch(checkpoint, "the daemon logged %d turn starts of the claim since the row began, want none", started)
	}
}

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

func (r *silentProofRow) turnStarts() []map[string]any { return r.records(silentProofTurnStarted) }

func (r *silentProofRow) refusals(delivery string) int {
	return r.rig.logged(silentProofRefused, map[string]string{"claim": string(r.token), "delivery": delivery})
}

func (r *silentProofRow) answers(delivery string) int {
	answers := 0
	for _, record := range r.records(silentProofAnsweredOut) {
		if record["delivery"] == delivery {
			answers++
		}
	}
	return answers
}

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
		if starts = r.turnStarts(); len(starts) > mark {
			if held = r.claim(); claimHeldIn(held, supervise.StateWorking, nil) {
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

func (r *silentProofRow) ownTurn(p *silentProofPrompt) int {
	r.t.Helper()
	for p != nil && !r.stopped {
		checkpoint := "the refusal of delivery " + p.Delivery
		records, failures := r.refusals(p.Delivery), silentProofSendFailures(p.read)
		r.answer(p, silentProofRefuse)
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

func (r *silentProofRow) serve(p *silentProofPrompt) {
	r.t.Helper()
	if p == nil || r.stopped {
		return
	}
	r.answer(p, silentProofTakeTurn)
	r.control.endTurn(r.process.PID)
	r.settle("the task served after the row's last checkpoint")
}

func silentProofSendFailures(held api.OperatorClaim) int {
	if held.Pending == nil {
		return 0
	}
	return held.Pending.SendFailures
}

func silentProofDeliveredAt(held api.OperatorClaim) time.Time {
	if held.Pending == nil || held.Pending.DeliveredAt == nil {
		return time.Time{}
	}
	return *held.Pending.DeliveredAt
}

// silentProofEnded reports whether the daemon has ended the claim before the step a row waits for: failed, as a real
// failure ends it, or exhausted, as a budget that ran out too soon ends a task worker (supervise/budgets.go:680-685).
// Neither starts the claim again, so a row stops at either at once instead of at its deadline. It never passes a row:
// the claim at the retirement bound is read by exhaustedAtBound, which wants exhausted alone.
func silentProofEnded(held api.OperatorClaim) bool {
	return claimHeldIn(held, supervise.StateFailed, nil) || claimHeldIn(held, supervise.StateExhausted, nil)
}

func silentProofFailure(held api.OperatorClaim) string {
	f := held.Failure
	if f == nil {
		return "state " + held.State + " with no failure record"
	}
	return fmt.Sprintf("state %s, failure.cause %s, failure.attempts %d failures and %d retirements (%s)",
		held.State, f.Cause, f.Attempts.PromptFailures, f.Attempts.PromptRetires, f.Detail)
}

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

func (r *silentProofRow) silentRetire() {
	r.deliver("Silent-retire: acknowledge this task and take no turn.")
	r.silentRun("the first run", 0)
	r.relaunched("the first run's third charge")
	r.silentRun("the second run", 1)
	r.exhaustedAtBound("the second run's third charge")
}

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
	r.exhaustedAtBound("the third silent charge after the second answer")
	r.noTurnStarted("no turn started in the row")
}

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
