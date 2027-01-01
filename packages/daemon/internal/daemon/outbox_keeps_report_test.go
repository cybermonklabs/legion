package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/claudecode"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAWorkersSavedReportReplayedAfterRestartsIsRecordedInDispatchOnce cuts the report of a worker
// after its owner records it and before Dispatch has it. The daemon keeps no intent of its own for
// a worker's report: the launcher in the agent's pod keeps the report the agent saved, as a file,
// until it has Dispatch's final answer, and the daemon forwards it under the launch it recorded.
//
// One daemon against a real Dispatch launches the worker's task. The daemon stops, the agent saves
// its report, and the launcher tries to send it while it cannot reach any daemon: the intent is on
// the launcher's disk, and Dispatch has no report. The launcher stops too. Both start again. The launcher sends
// the same saved report to the restarted daemon, which forwards it, and Dispatch records it: one
// accepted receipt on the attempt, one workflow.report.accepted event. Then the launcher loses
// that answer, and the launcher and the daemon restart once more: the launcher sends the same
// saved report again, and Dispatch answers with the first receipt and records nothing new.
func TestAWorkersSavedReportReplayedAfterRestartsIsRecordedInDispatchOnce(t *testing.T) {
	r := newKeepsRig(t, "Outbox keeps a report")
	r.cfg.ACPRoles = []claim.Role{claim.RoleImplementer}
	r.o.runtime = fakeRuntime(agentProgramRuntime{Runtime: r.rt}, r.built).runtime
	runs := &keepsRuns{}
	r.o.bootAgentRuns = runs.set
	issue := r.issue("A worker reports across restarts")
	r.plan(issue, dispatch.WorkflowTask{ID: "own", Role: "planner", Type: "planning", Agent: "planner", Needs: []string{}, Merges: new(false)})
	r.boot()
	r.status(issue, "todo")
	r.answerArchitect(issue)
	worker := r.startTask(issue, "own")
	var launch store.SavedTaskLaunch
	testwait.Eventually(t, "the daemon to record the session of the worker's launch", func() bool {
		var found bool
		var err error
		launch, found, err = r.built.store.AttemptLaunch(t.Context(), issue, worker.launch.Attempt, worker.launch.Launch)
		if err != nil {
			t.Fatal(err)
		}
		return found && launch.Session == worker.session && launch.Claim == worker.token
	})
	saved := launcherwire.SavedReport{
		Key: uuid.NewString(), Method: http.MethodPut, Path: "/api/v2/issues/" + issue + "/runs/" + launch.Attempt + "/reports",
		Body:  `{"summary":"The own task is planned.","body":"{\"note\":\"The own task is planned.\"}"}`,
		Issue: issue, Attempt: launch.Attempt, Launch: launch.Launch, BindingID: launch.BindingID, Session: worker.session,
		SavedAt: time.Now().UTC().Truncate(time.Second),
	}
	t.Logf("the daemon recorded launch %d of attempt %s in session %s", launch.Launch, launch.Attempt, launch.Session)
	launcher := newKeepsLauncher(t, issue, worker.token, runs)

	r.d.stop()
	runs.set(nil)
	launcher.save(saved)
	stop := launcher.start()
	testwait.Eventually(t, "the launcher to try to send the saved report while no daemon is up", func() bool { return launcher.tries.Load() > 0 })
	stop()
	if _, err := os.Stat(launcher.answerPath(saved.Key)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the launcher holds an answer to the report although no daemon was up: %v", err)
	}
	if attempt := keepsAttempt(t, r.client, issue, launch.Attempt); attempt.Report != nil {
		t.Fatalf("Dispatch holds the report %+v before any daemon forwarded it", attempt.Report)
	}

	rebindHeldPorts(t, &r.cfg)
	r.boot()
	worker.reconnect()
	stop = launcher.start()
	testwait.WithinPolling(t, 30*time.Second, 200*time.Millisecond, "Dispatch to show the worker's report after the daemon and the launcher restarted",
		func() bool { return keepsAttempt(t, r.client, issue, launch.Attempt).Report != nil })
	first := launcher.answer(t, saved.Key, "the launcher's first final answer after both restarts")
	stop()
	if first.Status != http.StatusOK || first.receipt.ID == "" || first.receipt.Status != "accepted" {
		t.Fatalf("Dispatch answered the replayed report with %d %s, want 200 and an accepted receipt", first.Status, first.Body)
	}
	r.recordedOnce(issue, launch.Attempt, first.receipt.ID, "after the first restart")

	if err := os.Remove(launcher.answerPath(saved.Key)); err != nil {
		t.Fatal(err)
	}
	r.restart(nil)
	worker.reconnect()
	stop = launcher.start()
	again := launcher.answer(t, saved.Key, "the launcher's final answer to the same report after it lost the first")
	stop()
	if again.Status != http.StatusOK || again.receipt.ID != first.receipt.ID {
		t.Fatalf("Dispatch answered the same report again with %d %s, want 200 and the first receipt %s", again.Status, again.Body, first.receipt.ID)
	}
	r.recordedOnce(issue, launch.Attempt, first.receipt.ID, "after the same report came again")
	if tries := launcher.daemonSends.Load(); tries < 2 {
		t.Fatalf("the launcher sent the saved report to a daemon %d times, want both restarts to send it", tries)
	}
}

func TestAnImplementerReportsToDispatchWhileTheDaemonIsDown(t *testing.T) {
	r := newKeepsRig(t, "Implementation report during daemon outage")
	issue := r.issue("Test the work reported during the outage")
	r.plan(issue,
		dispatch.WorkflowTask{ID: "build", Role: "implementer", Type: "implementation", Agent: "implementer", Merges: new(false)},
		dispatch.WorkflowTask{ID: "verify", Role: "tester", Type: "testing", Agent: "tester", Needs: []string{"build"}, Attests: []string{"build"}, Merges: new(false)},
	)
	r.boot()
	r.status(issue, "todo")
	r.answerArchitect(issue)
	worker := r.startTask(issue, "build")
	launch := worker.launch
	facts := report.Facts{Summary: "Implemented the task.", Commit: keepsHead, Body: `{"note":"The change is ready to test."}`}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(worker.session, r.cfg.Project, false, keyThumbprint(t, key))
	client := &http.Client{Timeout: 5 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	path := "/api/v2/issues/" + issue + "/runs/" + launch.Attempt + "/reports"
	submission := report.Submission{Launch: launch.Launch, BindingID: launch.BindingID, Facts: facts}
	submit := func(write report.Submission) (int, []byte) {
		t.Helper()
		return dispatchAnswerWithClient(t, client, r.board.base, http.MethodPut, path, write, func(request *http.Request) {
			request.Header.Set("Authorization", "DPoP "+token)
			request.Header.Set("Idempotency-Key", uuid.NewString())
		})
	}

	var accepted report.Receipt
	r.restart(func() {
		if response, err := client.Get(r.d.base + "/healthz"); err == nil {
			response.Body.Close()
			t.Fatalf("the stopped daemon answered healthz: %s", response.Status)
		}
		wrong := submission
		wrong.BindingID = uuid.NewString()
		if status, body := submit(wrong); status != http.StatusConflict {
			t.Fatalf("the wrong binding returned %d %s, want a conflict", status, body)
		}
		if source := keepsAttempt(t, r.client, issue, launch.Attempt); source.Report != nil {
			t.Fatalf("the wrong binding left a report on the implementation: %+v", source.Report)
		}
		status, body := submit(submission)
		if err := json.Unmarshal(body, &accepted); status != http.StatusOK || err != nil ||
			accepted.Status != report.Accepted || accepted.ID == "" || accepted.HandoffID == "" ||
			!accepted.ForLaunch(issue, launch.Attempt, launch.Launch, worker.session) || !accepted.Facts.SameAs(facts) {
			t.Fatalf("report while daemon is down = %d %s (%v), want acceptance for launch %+v", status, body, err, launch.TaskLaunch)
		}
		r.recordedOnce(issue, launch.Attempt, accepted.ID, "while the daemon was stopped")
		if next := typedPlanSlot(t, readTypedPlan(t, r.client, issue), "verify"); !next.Ready || next.Attempt != "" {
			t.Fatalf("the stopped daemon left the successor %+v, want ready and unstarted", next)
		}
	})

	tester := r.startTask(issue, "verify")
	successor := keepsAttempt(t, r.client, issue, tester.launch.Attempt)
	if len(successor.Inputs) != 1 || successor.Inputs[0].Attempt != launch.Attempt || !successor.Inputs[0].Attests {
		t.Fatalf("the tester took inputs %+v, want the implementation attempt %s", successor.Inputs, launch.Attempt)
	}
	r.recordedOnce(issue, launch.Attempt, accepted.ID, "after the tester started")
}

// recordedOnce asserts that Dispatch holds the receipt as the attempt's report and one accepted
// event in all for it.
func (r *keepsRig) recordedOnce(issue, attempt, receipt, when string) {
	r.t.Helper()
	if got := keepsAttempt(r.t, r.client, issue, attempt); got.Report == nil || got.Report.ID != receipt {
		r.t.Fatalf("%s the attempt %s of %s holds the report %+v, want the receipt %s", when, attempt, issue, got.Report, receipt)
	}
	accepted := 0
	for _, event := range postEvents(r.t, r.board.base, r.board.token, issue) {
		if event.Type == "workflow.report.accepted" {
			accepted++
		}
	}
	if accepted != 1 {
		r.t.Fatalf("%s Dispatch holds %d workflow.report.accepted events of %s, want one", when, accepted, issue)
	}
}

func keepsAttempt(t *testing.T, client *dispatch.HTTPClient, issue, id string) dispatch.WorkflowAttempt {
	t.Helper()
	for _, attempt := range readTypedPlan(t, client, issue).Attempts {
		if attempt.ID == id {
			return attempt
		}
	}
	t.Fatalf("the workflow of %s has no attempt %s", issue, id)
	return dispatch.WorkflowAttempt{}
}

// keepsRuns holds the agent runs of the daemon that is up, or none while no daemon is up.
type keepsRuns struct {
	mu   sync.Mutex
	runs *taskwayRuns
}

func (k *keepsRuns) set(runs *taskwayRuns) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.runs = runs
}

func (k *keepsRuns) current() *taskwayRuns {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.runs
}

// keepsLauncher is the launcher of the worker's pod: agentrun runs the agent program over one
// directory, which keeps the saved reports, their answers and the journal across the launcher's
// restarts, and passes each saved report to the daemon that is up as the launcher's connection does.
type keepsLauncher struct {
	t           *testing.T
	issue       string
	token       claim.Token
	runs        *keepsRuns
	dir         string
	tries       atomic.Int64
	daemonSends atomic.Int64
}

func newKeepsLauncher(t *testing.T, issue string, token claim.Token, runs *keepsRuns) *keepsLauncher {
	t.Helper()
	dir := testtmp.Dir(t, "agent.sock")
	for _, name := range []string{"config", "work", "saved"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "role.md"), []byte("You are the planner."), 0o600); err != nil {
		t.Fatal(err)
	}
	return &keepsLauncher{t: t, issue: issue, token: token, runs: runs, dir: dir}
}

func (l *keepsLauncher) requestPath(key string) string {
	return filepath.Join(l.dir, "saved", key+launcherwire.SavedRequestSuffix)
}

func (l *keepsLauncher) answerPath(key string) string {
	return filepath.Join(l.dir, "saved", key+launcherwire.SavedAnswerSuffix)
}

// save writes the report as the agent's report command does: whole, under its key.
func (l *keepsLauncher) save(saved launcherwire.SavedReport) {
	l.t.Helper()
	file, err := json.Marshal(saved)
	if err != nil {
		l.t.Fatal(err)
	}
	path := filepath.Join(l.dir, "saved", saved.Key)
	if err := errors.Join(os.WriteFile(path+".tmp", file, 0o600), os.Rename(path+".tmp", l.requestPath(saved.Key))); err != nil {
		l.t.Fatal(err)
	}
}

type keepsAnswer struct {
	launcherwire.SavedAnswer
	receipt struct{ ID, Status string }
}

func (l *keepsLauncher) answer(t *testing.T, key, what string) keepsAnswer {
	t.Helper()
	var got keepsAnswer
	testwait.Eventually(t, what, func() bool {
		data, err := os.ReadFile(l.answerPath(key))
		if err != nil {
			return false
		}
		if err := json.Unmarshal(data, &got.SavedAnswer); err != nil {
			t.Fatalf("the launcher's answer %s is no answer: %v", data, err)
		}
		_ = json.Unmarshal([]byte(got.Body), &got.receipt)
		return true
	})
	return got
}

// start runs the launcher's agent program over its directory until the returned stop.
func (l *keepsLauncher) start() (stop func()) {
	t := l.t
	t.Helper()
	_ = os.Remove(filepath.Join(l.dir, "agent.sock"))
	settings := agentrun.Settings{
		Agent: agentrun.Agent{Issue: l.issue, Role: string(l.token)}, Run: "g1",
		Directory: filepath.Join(l.dir, "work"), Environment: []string{"PATH=/usr/bin"},
		SkillInstaller: "/opt/legion/bin/activate-role", RoleType: "planner",
		Socket: filepath.Join(l.dir, "agent.sock"), Journal: filepath.Join(l.dir, "journal"), Saved: filepath.Join(l.dir, "saved"),
		Log: quietLogger(),
	}
	program, err := claudecode.Prepare(claudecode.Settings{
		Adapter: []string{"claude-agent-acp"}, Claude: "/usr/bin/claude", Directory: settings.Directory,
		Environment: settings.Environment, ConfigDir: filepath.Join(l.dir, "config"), Temporary: l.dir,
		Socket: settings.Socket, RoleText: filepath.Join(l.dir, "role.md"),
	})
	if err != nil {
		t.Fatal(err)
	}
	link := &keepsLink{roleDaemon: &roleDaemon{role: l.token, open: make(chan struct{})}, launcher: l}
	host := &workerHost{agent: &agentruntest.Agent{ConfigDir: filepath.Join(l.dir, "config")}, exited: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	over := make(chan struct{})
	go func() {
		defer close(over)
		_ = agentrun.Run(ctx, settings, program, host, link)
	}()
	stopped := sync.OnceFunc(func() {
		cancel()
		if host.end != nil {
			_ = host.end()
		}
		testwait.Receive(t, "the launcher to stop", over)
	})
	t.Cleanup(stopped)
	testwait.Receive(t, "the launcher's agent program to run", link.open)
	return stopped
}

// keepsLink is the launcher's connection to the daemon. It passes a saved report to the runs of
// the daemon that is up, as launcherconn does, and fails like a broken connection while no daemon
// is up.
type keepsLink struct {
	*roleDaemon
	launcher *keepsLauncher
}

func (k *keepsLink) SendReport(ctx context.Context, _ string, file json.RawMessage) (int, string, error) {
	k.launcher.tries.Add(1)
	runs := k.launcher.runs.current()
	if runs == nil {
		return 0, "", errors.New("the launcher's connection to the daemon is down")
	}
	k.launcher.daemonSends.Add(1)
	return runs.SendReport(ctx, k.role, file)
}
