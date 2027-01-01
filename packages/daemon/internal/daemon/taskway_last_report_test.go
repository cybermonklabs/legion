package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/agentruntest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/claudecode"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/journal"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestTheLastReportOfAProgramThatDiedCountsBeforeItsLaunchIsRetired(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clock := &heldClock{}
	r.rt.Now = clock.Now
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Clock, r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = clock, st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = &secondDeathSpecs{Specs: specs{project: r.project, stateDir: t.TempDir(), prompts: composer}}

	workspace := "worktree"
	placement := report.Placement{Workspace: workspace, PlaceKey: custodyTestIssue + "/" + secondDeathTask,
		Repository: secondDeathRepo, PullRequest: secondDeathPull, Revision: secondDeathHead}
	board := &reportingDispatch{away: true, counted: map[uint64]*report.Receipt{},
		secondDeathDispatch: &secondDeathDispatch{store: st, placement: placement, confirmed: make(map[uint64]report.Binding)}}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: board, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{{Repository: secondDeathRepo, Number: secondDeathPull, Head: secondDeathHead}}}
	slot := dispatch.WorkflowTaskSlot{Key: secondDeathTask, Ready: true, ReadinessRevision: 5}
	reconcile := func(stage string) {
		t.Helper()
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
	}

	reconcile("take the selected task")
	snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: secondDeathTask, TeamRun: board.team, Current: true,
		Definition: dispatch.WorkflowTask{ID: secondDeathTask, Role: "implementer", Workspace: &workspace,
			Repository: secondDeathRepo, PullRequest: secondDeathPull}}}
	slot = dispatch.WorkflowTaskSlot{Key: secondDeathTask, TeamRun: board.team, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	reconcile("start the task's process")
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, secondDeathTask, custodyTestAttempt)
	if err != nil || !found || launch.ProcessLocator == nil {
		t.Fatalf("the task's launch = %+v, found %t, err %v, want one with a process", launch, found, err)
	}
	m, unpin, found, err := r.sup.MachineOf(ctx, launch.Claim)
	if err != nil || !found {
		t.Fatalf("load the launch's machine: found=%t err=%v", found, err)
	}
	defer unpin()
	r.conns.Register(launch.Claim, fake.NewConn())
	r.sayReady(launch.Claim, m)
	if err := st.RecordTaskSession(ctx, launch, "ses-1"); err != nil {
		t.Fatal(err)
	}
	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: 1, Placement: &placement}}
	reconcile("give the process its task")
	m.Wait()

	worker := runWorker(t, &roleDaemon{role: launch.Claim, open: make(chan struct{})}, workerDispatch{board})
	answer := worker.save(savedReportFile(t, 1, func(*launcherwire.SavedReport) {}))
	worker.kill()

	ended := false
	step := func() bool {
		select {
		case err := <-worker.returned:
			if !errors.Is(err, agentrun.ErrProgramEnded) {
				t.Fatalf("the runner returned %v, want ErrProgramEnded", err)
			}
			ended = true
			clock.advance(time.Second)
			r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			gone := runtime.Observation{Locator: *launch.ProcessLocator, Kind: runtime.Gone, At: clock.Now()}
			if err := m.Handle(ctx, supervise.RuntimeObservation{Observation: gone}); err != nil {
				t.Fatal(err)
			}
		default:
		}
		reconcile("look at the task again")
		return ended
	}
	testwait.Eventually(t, "the launcher tries to send the report", func() bool { step(); return board.tries() > 0 })
	for range 20 {
		step()
		time.Sleep(10 * time.Millisecond)
	}
	board.comesBack()
	testwait.Eventually(t, "the launcher tells the end of the program", step)

	if got, want := board.seen(), []string{"report of launch 1: applied", "retire launch 1"}; !slices.Equal(got, want) {
		t.Errorf("Dispatch got %q, want %q: a report after the retirement does not count, and nobody sends this one again", got, want)
	}
	if starts := len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")); starts != 1 {
		t.Errorf("the task's process started %d times, want 1: its work is done", starts)
	}
	if _, err := os.Stat(answer); err != nil {
		t.Errorf("the report has no final answer on the worker's disk: %v", err)
	}
}

const savedReportKey = "8e6bf817-2eff-481a-a548-19e2b661c673"

func savedReportFile(t *testing.T, launch uint64, change func(*launcherwire.SavedReport)) json.RawMessage {
	t.Helper()
	saved := launcherwire.SavedReport{
		Key: savedReportKey, Method: http.MethodPut, Path: "/api/v2/issues/" + custodyTestIssue + "/runs/" + custodyTestAttempt + "/reports",
		Body:  fmt.Sprintf(`{"summary":"Done.","body":"{}","launch":%d,"binding_id":"saved-binding"}`, launch),
		Issue: custodyTestIssue, Attempt: custodyTestAttempt, Launch: launch, BindingID: "saved-binding", Session: "saved-session",
		SavedAt: time.Now(),
	}
	change(&saved)
	file, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

// workerDispatch is Dispatch as the launcher of a worker reaches it, with the login of that worker.
type workerDispatch struct{ to reportBodies }

type reportBodies interface {
	SubmitRunReportBody(ctx context.Context, issue, run, key string, body []byte) (dispatch.ReportAnswer, error)
}

func (d workerDispatch) Send(ctx context.Context, key string, saved launcherwire.SavedReport) (int, string, error) {
	answer, err := d.to.SubmitRunReportBody(ctx, saved.Issue, saved.Attempt, key, []byte(saved.Body))
	return answer.Status, string(answer.Body), err
}

type reportingDispatch struct {
	*secondDeathDispatch

	mu      sync.Mutex
	away    bool
	tried   int
	events  []string
	counted map[uint64]*report.Receipt
}

func (d *reportingDispatch) SubmitRunReportBody(_ context.Context, issue, run, _ string, body []byte) (dispatch.ReportAnswer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tried++
	if d.away {
		return dispatch.ReportAnswer{}, errors.New("Dispatch is away")
	}
	receipt := report.Receipt{ID: "r1", Issue: issue, Run: run, Status: report.Applied}
	var sent struct{ Launch uint64 }
	if err := json.Unmarshal(body, &sent); err != nil {
		return dispatch.ReportAnswer{}, err
	}
	receipt.Launch = sent.Launch
	if slices.Contains(d.retired, sent.Launch) {
		receipt.Status = "historical"
	} else {
		d.counted[sent.Launch] = &receipt
	}
	d.events = append(d.events, fmt.Sprintf("report of launch %d: %s", sent.Launch, receipt.Status))
	answer, err := json.Marshal(receipt)
	return dispatch.ReportAnswer{Status: http.StatusOK, Body: answer, Receipt: receipt, Echoed: true}, err
}

func (d *reportingDispatch) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	retirement, err := d.secondDeathDispatch.RetireReportLaunch(ctx, issue, attempt, number)
	if err == nil {
		d.events = append(d.events, fmt.Sprintf("retire launch %d", number))
		retirement.Receipt = d.counted[number]
	}
	return retirement, err
}

func (d *reportingDispatch) comesBack() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.away = false
}

func (d *reportingDispatch) tries() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tried
}

func (d *reportingDispatch) seen() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.events)
}

type roleDaemon struct {
	role claim.Token
	once sync.Once
	open chan struct{}
}

func (d *roleDaemon) StartTask(context.Context) (agentrun.StartAnswer, error) {
	return agentrun.StartAnswer{}, nil
}

func (d *roleDaemon) TurnEnded(context.Context, journal.End) error { return nil }

func (d *roleDaemon) DeclareWait(context.Context, launcherwire.SavedWait) (int, string, error) {
	return 0, "", agentrun.ErrWaitNotTaken
}

func (d *roleDaemon) Opened(agentrun.Orders) {}

func (d *roleDaemon) Changed(agentrun.State) { d.once.Do(func() { close(d.open) }) }

type workerRun struct {
	t        *testing.T
	saved    string
	host     *workerHost
	returned chan error
}

type workerDaemon interface {
	agentrun.Daemon
	worker() *roleDaemon
}

func (d *roleDaemon) worker() *roleDaemon { return d }

func runWorker(t *testing.T, daemon workerDaemon, to agentrun.Dispatch) *workerRun {
	t.Helper()
	role := daemon.worker()
	dir := testtmp.Dir(t, "agent.sock")
	for _, name := range []string{"config", "work"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	roleText := filepath.Join(dir, "role.md")
	if err := os.WriteFile(roleText, []byte("You are the implementer."), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := agentrun.Settings{
		Agent: agentrun.Agent{Issue: custodyTestIssue, Role: string(role.role)}, Run: "g1",
		Directory: filepath.Join(dir, "work"), Environment: []string{"PATH=/usr/bin"},
		SkillInstaller: "/opt/legion/bin/activate-role", RoleType: "implementer",
		Socket: filepath.Join(dir, "agent.sock"), Clients: filepath.Join(dir, "acp.sock"), Journal: filepath.Join(dir, "journal"), Saved: filepath.Join(dir, "saved"),
		Log: quietLogger(),
	}
	program, err := claudecode.Prepare(claudecode.Settings{
		Adapter: []string{"claude-agent-acp"}, Claude: "/usr/bin/claude", Directory: settings.Directory,
		Environment: settings.Environment, ConfigDir: filepath.Join(dir, "config"), Temporary: dir,
		Socket: settings.Socket, RoleText: roleText,
	})
	if err != nil {
		t.Fatal(err)
	}
	host := &workerHost{agent: &agentruntest.Agent{ConfigDir: filepath.Join(dir, "config")}, exited: make(chan struct{})}
	run := &workerRun{t: t, saved: settings.Saved, host: host, returned: make(chan error, 1)}
	ctx, stop := context.WithCancel(context.Background())
	over := make(chan struct{})
	go func() {
		defer close(over)
		run.returned <- agentrun.Run(ctx, settings, program, host, daemon, to)
	}()
	t.Cleanup(func() {
		stop()
		<-over
	})
	testwait.Receive(t, "the agent program runs", role.open)
	return run
}

func (w *workerRun) save(file json.RawMessage) (answer string) {
	w.t.Helper()
	path := filepath.Join(w.saved, savedReportKey)
	if err := errors.Join(os.WriteFile(path+".tmp", file, 0o600), os.Rename(path+".tmp", path+launcherwire.SavedRequestSuffix)); err != nil {
		w.t.Fatal(err)
	}
	return path + launcherwire.SavedAnswerSuffix
}

func (w *workerRun) kill() { _ = w.host.end() }

type workerHost struct {
	agent  *agentruntest.Agent
	exited chan struct{}
	end    func() error
}

func (h *workerHost) Start(context.Context, agentrun.Command) (agentrun.Process, error) {
	client, agent := net.Pipe()
	h.end = agent.Close
	go func() {
		defer close(h.exited)
		_ = h.agent.Serve(agent)
		_ = agent.Close()
	}()
	return &workerProcess{Conn: client, host: h}, nil
}

func (h *workerHost) Run(context.Context, agentrun.Command) error { return nil }

type workerProcess struct {
	net.Conn
	host *workerHost
}

func (p *workerProcess) Wait() error {
	<-p.host.exited
	return errors.New("signal: killed")
}

func (p *workerProcess) End(context.Context) error {
	_ = p.host.end()
	<-p.host.exited
	return nil
}
