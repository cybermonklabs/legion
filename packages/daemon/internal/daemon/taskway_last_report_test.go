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
	stepplan "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// lastReportRig has a task whose one process runs, and a Dispatch that answers no report yet.
type lastReportRig struct {
	*issueRig
	t         *testing.T
	board     *reportingDispatch
	clock     *heldClock
	w         *workflowRuntime
	m         *supervise.Machine
	launch    store.SavedTaskLaunch
	reconcile func(stage string)
}

func newLastReportRig(t *testing.T) *lastReportRig {
	t.Helper()
	return newLastReportRigOf(t, dispatch.WorkflowTask{Role: "implementer"})
}

// newLastReportRigOf gives the task the role that definition names.
func newLastReportRigOf(t *testing.T, definition dispatch.WorkflowTask) *lastReportRig {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := &lastReportRig{issueRig: newIssueRig(t), t: t, clock: &heldClock{}}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.rt.Now = r.clock.Now
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Clock, r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = r.clock, st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = &secondDeathSpecs{Specs: specs{project: r.project, stateDir: t.TempDir(), prompts: composer}}

	workspace := "worktree"
	placement := report.Placement{Workspace: workspace, PlaceKey: custodyTestIssue + "/" + secondDeathTask,
		Repository: secondDeathRepo, PullRequest: secondDeathPull, Revision: secondDeathHead}
	r.board = &reportingDispatch{away: true, counted: map[uint64]*report.Receipt{},
		secondDeathDispatch: &secondDeathDispatch{store: st, placement: placement, confirmed: make(map[uint64]report.Binding)}}
	r.w = r.workflow(st)
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{{Repository: secondDeathRepo, Number: secondDeathPull, Head: secondDeathHead}}}
	definition.ID, definition.Workspace = secondDeathTask, &workspace
	definition.Repository, definition.PullRequest = secondDeathRepo, secondDeathPull
	slot := dispatch.WorkflowTaskSlot{Key: secondDeathTask, Ready: true, ReadinessRevision: 5}
	r.reconcile = func(stage string) {
		t.Helper()
		if err := r.w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
	}

	r.reconcile("take the selected task")
	snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: secondDeathTask, TeamRun: r.board.team, Current: true,
		Definition: definition}}
	slot = dispatch.WorkflowTaskSlot{Key: secondDeathTask, TeamRun: r.board.team, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	r.reconcile("start the task's process")
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, secondDeathTask, custodyTestAttempt)
	if err != nil || !found || launch.ProcessLocator == nil {
		t.Fatalf("the task's launch = %+v, found %t, err %v, want one with a process", launch, found, err)
	}
	m, unpin, found, err := r.sup.MachineOf(ctx, launch.Claim)
	if err != nil || !found {
		t.Fatalf("load the launch's machine: found=%t err=%v", found, err)
	}
	t.Cleanup(unpin)
	r.m, r.launch = m, launch
	r.conns.Register(launch.Claim, fake.NewConn())
	r.sayReady(launch.Claim, m)
	if err := st.RecordTaskSession(ctx, launch, "ses-1"); err != nil {
		t.Fatal(err)
	}
	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: 1, Placement: &placement}}
	r.reconcile("give the process its task")
	m.Wait()
	return r
}

func (r *lastReportRig) workflow(st *store.Store) *workflowRuntime {
	return &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: r.board, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}, log: quietLogger(), now: r.clock.Now, issueReconcileWake: make(chan struct{}, 1)}
}

func (r *lastReportRig) restart() {
	r.t.Helper()
	ctx := r.t.Context()
	st := r.w.bootStore
	stored, err := snapshotClaims(ctx, st, "legion")
	if err != nil {
		r.t.Fatalf("read the stored claims: %v", err)
	}
	deps := r.sup.deps
	r.sup.stop()
	r.sup = newIssueRig(r.t).sup
	r.sup.store, r.sup.deps = st, deps
	r.w = r.workflow(st)
	r.owesNoRead()
	if _, err := r.sup.restore(ctx, stored); err != nil {
		r.t.Fatalf("restore the stored claims: %v", err)
	}
	m, unpin, found, err := r.sup.MachineOf(ctx, r.launch.Claim)
	if err != nil || !found {
		r.t.Fatalf("load the launch's machine after restart: found=%t err=%v", found, err)
	}
	r.t.Cleanup(unpin)
	r.m = m
}

func (r *lastReportRig) processEnds() {
	r.t.Helper()
	r.clock.advance(time.Second)
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	gone := runtime.Observation{Locator: *r.launch.ProcessLocator, Kind: runtime.Gone, At: r.clock.Now()}
	if err := r.m.Handle(r.t.Context(), supervise.RuntimeObservation{Observation: gone}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *lastReportRig) saw(starts int, events ...string) {
	r.t.Helper()
	if got := r.board.seen(); !slices.Equal(got, events) {
		r.t.Errorf("Dispatch got %q, want %q: a report after the retirement does not count, and nobody sends this one again", got, events)
	}
	if got := len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")); got != starts {
		r.t.Errorf("the task's process started %d times, want %d", got, starts)
	}
}

func TestTheLastReportOfAProgramThatDiedCountsBeforeItsLaunchIsRetired(t *testing.T) {
	t.Parallel()
	r := newLastReportRig(t)
	worker := runWorker(t, &roleDaemon{role: r.launch.Claim, open: make(chan struct{})}, workerDispatch{r.board})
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
			r.processEnds()
		default:
		}
		r.reconcile("look at the task again")
		return ended
	}
	testwait.Eventually(t, "the launcher tries to send the report", func() bool { step(); return r.board.tries() > 0 })
	for range 20 {
		step()
		time.Sleep(10 * time.Millisecond)
	}
	r.board.comesBack()
	testwait.Eventually(t, "the launcher tells the end of the program", step)

	r.saw(1, "report of launch 1: applied", "retire launch 1")
	if _, err := os.Stat(answer); err != nil {
		t.Errorf("the report has no final answer on the worker's disk: %v", err)
	}
}

// launcherThatTells is the pods' runtime with a launcher that started again after its process had ended.
type launcherThatTells struct {
	*fake.Runtime
	unanswered int
	known      bool
	looked     func()
}

func (r *launcherThatTells) UnansweredReports(runtime.Locator) (int, bool) {
	if r.looked != nil {
		defer r.looked()
	}
	return r.unanswered, r.known
}

// startsAgain ends the process as a new start of its launcher does, and that launcher tells of unanswered reports.
func (r *lastReportRig) startsAgain(unanswered int) *launcherThatTells {
	r.t.Helper()
	launcher := &launcherThatTells{Runtime: r.rt, unanswered: unanswered, known: true}
	r.sup.deps.Runtime = launcher
	r.owesNoRead()
	r.processEnds()
	return launcher
}

func (r *lastReportRig) owesNoRead() {
	r.t.Helper()
	queue, err := newTaskIssueQueue(r.w, issueReads{}, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	r.w.taskIssues = queue
}

func TestALaunchStaysOpenUntilDispatchHasAnsweredTheReportThatItsProcessLeft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		restart bool
	}{
		{name: "same daemon"},
		{name: "restarted daemon", restart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLastReportRig(t)
			r.w.agentProgramOf = everyRoleOnClaudeCode
			launcher := r.startsAgain(1)
			if r.m.View().Claim.ProcessEndedAt().IsZero() {
				t.Fatal("the process still runs before the pending report is checked")
			}
			if tc.restart {
				r.restart()
				r.w.agentProgramOf = everyRoleOnClaudeCode
			}
			for _, elapsed := range []time.Duration{0, time.Minute, 5 * time.Minute} {
				r.clock.advance(elapsed)
				r.reconcile("Dispatch answers no report")
				r.saw(1)
				held, found, err := r.w.bootStore.LatestTaskLaunch(t.Context(), r.launch.Issue, r.launch.Task, r.launch.Attempt)
				if err != nil || !found || held.TaskLaunch != r.launch.TaskLaunch || held.EndedAt == nil || held.ExecutionEndedAt != nil || held.Settled {
					t.Fatalf("the saved launch is %+v, found %t, error %v; want launch %d with an ended process and unsettled work", held, found, err, r.launch.Launch)
				}
				if c := r.m.View().Claim; c.Budgets.LaunchFailures != 0 {
					t.Fatalf("the pending report charged %d failed starts to the worker", c.Budgets.LaunchFailures)
				}
			}
			if !r.w.taskIssues.owesRetry() {
				t.Error("the launch stays open, and nobody looks at the task again")
			}

			r.board.comesBack()
			if _, err := r.board.SubmitRunReportBody(t.Context(), custodyTestIssue, custodyTestAttempt, savedReportKey, []byte(`{"launch":1}`)); err != nil {
				t.Fatal(err)
			}
			launcher.unanswered = 0
			r.reconcile("the launcher tells that Dispatch has answered")
			r.saw(1, "report of launch 1: applied", "retire launch 1")
			if c := r.m.View().Claim; c.Budgets.LaunchFailures != 0 {
				t.Errorf("the wait for the answer counts as %d failed starts, want none", c.Budgets.LaunchFailures)
			}
		})
	}
}

func TestAnAnswerThatComesWhileTheDaemonLooksBringsTheNextLookAtOnce(t *testing.T) {
	t.Parallel()
	r := newLastReportRig(t)
	launcher := r.startsAgain(1)
	client := issueReads{read: make(chan string, 4)}
	r.w.taskIssues.client, r.w.taskIssues.life = client, t.Context()
	launcher.looked = func() { launcher.unanswered = 0 }
	r.reconcile("Dispatch answers while the daemon looks")
	r.saw(1)
	if issue := testwait.Receive(t, "the next read of the issue", client.read); issue != custodyTestIssue {
		t.Errorf("the daemon read %s, want %s", issue, custodyTestIssue)
	}
}

func TestALaunchWhoseReportHasAnAnswerThatCanChangeHoldsNoNextAgent(t *testing.T) {
	t.Parallel()
	r := newLastReportRig(t)
	r.startsAgain(0)
	r.reconcile("the launcher tells of no report without an answer")
	r.saw(2, "retire launch 1")
}

func TestAStopEndsTheWaitOfALaunchForItsReport(t *testing.T) {
	t.Parallel()
	r := newLastReportRig(t)
	r.startsAgain(1)
	r.reconcile("Dispatch answers no report")
	if err := r.m.Handle(t.Context(), supervise.RequestStop{Claim: r.launch.Claim, By: supervise.AskedByOperator, Asked: true}); err != nil {
		t.Fatal(err)
	}
	r.owesNoRead()
	r.reconcile("a person has stopped the agent")
	r.saw(1)
	if r.w.taskIssues.owesRetry() {
		t.Error("a person has stopped the agent, and the task still waits for its report")
	}
}

func TestALaunchStaysOpenForFiveMinutesWhileNobodyKnowsOfAReport(t *testing.T) {
	t.Parallel()
	r := newLastReportRig(t)
	launcher := &launcherThatTells{Runtime: r.rt}
	r.sup.deps.Runtime = launcher
	now := time.Now()
	r.w.now = func() time.Time { return now }
	waits := func(after time.Duration, byCommand, want bool) {
		t.Helper()
		now = now.Add(after)
		if why := r.w.awaitsReport(r.launch, byCommand); (why != "") != want {
			t.Errorf("the launch waits: %q, want a wait: %t", why, want)
		}
	}
	waits(0, false, false) // No launcher runs this role's agent, so it left no report.
	waits(0, true, true)
	waits(runtime.UnknownReportsBound-time.Second, true, true)
	waits(time.Second, true, false)
	waits(time.Second, true, false)
	launcher.known = true
	waits(0, true, false)
	launcher.known = false
	waits(0, true, true)
}

func TestATaskWhoseLauncherIsAwayKeepsItsLaunchOpen(t *testing.T) {
	t.Parallel()
	r := newLastReportRig(t)
	r.startsAgain(0).known = false
	r.w.agentProgramOf = everyRoleOnClaudeCode
	r.reconcile("the launcher has not connected again")
	r.saw(1)
	if !r.w.taskIssues.owesRetry() {
		t.Error("the launch stays open, and nobody looks at the task again")
	}
}

func TestATaskOfAPlansRoleWaitsForItsLauncherWhereItsProcessRanByCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		byCommand bool
		starts    int
		events    []string
	}{
		{name: "its process read its task with a command", byCommand: true, starts: 1},
		{name: "its process got its task typed, so it left no report", starts: 2, events: []string{"retire launch 1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLastReportRigOf(t, ofPlan("tuner", stepplan.TypeImplementation))
			r.w.agentProgramOf = agentPrograms(claim.ByCommand, onClaudeCode)
			if tc.byCommand {
				run := store.TaskwayRun{Claim: r.launch.Claim, Generation: r.launch.ProcessGeneration}
				if err := r.w.bootStore.RecordTaskwayRun(t.Context(), run, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			r.startsAgain(0).known = false
			r.reconcile("the launcher has not connected again")
			r.saw(tc.starts, tc.events...)
			if owes := r.w.taskIssues.owesRetry(); owes != tc.byCommand {
				t.Errorf("the daemon looks at the task again: %t, want %t", owes, tc.byCommand)
			}
		})
	}
}

func TestALaterProcessOfTodaysWayIsNoneOfTheRecordedRun(t *testing.T) {
	t.Parallel()
	r := newLastReportRig(t)
	const recorded = 4
	run := store.TaskwayRun{Claim: r.launch.Claim, Generation: recorded}
	if err := r.w.bootStore.RecordTaskwayRun(t.Context(), run, time.Now()); err != nil {
		t.Fatal(err)
	}
	for generation, want := range map[uint64]bool{recorded - 1: true, recorded: true, recorded + 1: false} {
		launch := r.launch
		launch.ProcessGeneration = generation
		if got, err := r.w.ranByCommand(t.Context(), launch); err != nil || got != want {
			t.Errorf("the process of generation %d beside the record of run %d ran by command: %t, %v, want %t", generation, recorded, got, err, want)
		}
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

func (d workerDispatch) Send(ctx context.Context, key string, request launcherwire.SavedRequest) (int, string, error) {
	saved, is := request.(launcherwire.SavedReport)
	if !is {
		return 0, "", fmt.Errorf("the worker saved %T, want a report", request)
	}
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

func (d *reportingDispatch) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	confirmed, err := d.secondDeathDispatch.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err == nil && binding.TaskText != nil {
		now := time.Now()
		confirmed.TaskText = &report.SavedTaskText{Text: binding.TaskText.Text, BoundAt: &now}
	}
	return confirmed, err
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
	return dispatch.ReportAnswer{Status: http.StatusOK, Body: answer, Echoed: true}, err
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

func (d *roleDaemon) TurnEnded(context.Context, journal.End) error { return nil }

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
