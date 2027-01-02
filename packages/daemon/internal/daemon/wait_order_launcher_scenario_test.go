package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/claudecode"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const waitOrderTask = "ci"

// TestTheWaitOrderStoryAnArchitectsAskIsSettled follows one issue whose architect waits on its own ask until the
// person settles that ask, against a real Dispatch and a real daemon.
func TestTheWaitOrderStoryAnArchitectsAskIsSettled(t *testing.T) {
	t.Parallel()
	s := newWaitOrderStory(t)
	s.architectPart(t, waitOrderStep{"the person settles the ask an architect already waits on", s.architectSettlesItsAsk})
}

// TestTheWaitOrderStoryAnArchitectIsAnsweredAgainWithoutAProcess follows one issue whose person replaces the answer to
// its architect's ask after the architect's process ended.
func TestTheWaitOrderStoryAnArchitectIsAnsweredAgainWithoutAProcess(t *testing.T) {
	t.Parallel()
	s := newWaitOrderStory(t)
	s.architectPart(t, waitOrderStep{"the person replaces the answer after the architect process ended", s.architectAnsweredAgain})
}

// TestTheWaitOrderStoryAWorkerSavesAndSendsItsWaits follows the waits that one task worker of one issue saves under the
// agent launcher and sends to Dispatch.
func TestTheWaitOrderStoryAWorkerSavesAndSendsItsWaits(t *testing.T) {
	t.Parallel()
	s := newWaitOrderStory(t)
	s.workerSteps(t,
		waitOrderStep{"the next turn ends a wait that Dispatch has not committed", s.nextTurnEndsAnUncommittedWait},
		waitOrderStep{"a saved wait outlives a launcher restart", s.savedWaitOutlivesALauncherRestart},
		waitOrderStep{"a refused wait is settled and the agent hears of it", s.refusedWaitIsSettled},
		waitOrderStep{"a wait whose time passed before Dispatch answered is never sent", s.passedWaitIsNeverSent},
	)
}

// TestTheWaitOrderStoryAWorkersWaitHoldsItsNextLaunch follows the launches of one task of one issue after its worker
// dies with a standing wait, with no wait, and with a wait that never reached Dispatch.
func TestTheWaitOrderStoryAWorkersWaitHoldsItsNextLaunch(t *testing.T) {
	t.Parallel()
	s := newWaitOrderStory(t)
	s.workerSteps(t,
		waitOrderStep{"a standing wait holds the next launch and no wait does not", s.standingWaitHoldsTheNextLaunch},
		waitOrderStep{"a wait that never reached Dispatch holds no launch", s.unsentWaitHoldsNoLaunch},
	)
}

// TestTheWaitOrderStoryAWaitRunsOutWhileTheDaemonRuns follows the deadlines of the waits of one task worker of one
// issue while the daemon runs.
func TestTheWaitOrderStoryAWaitRunsOutWhileTheDaemonRuns(t *testing.T) {
	t.Parallel()
	s := newWaitOrderStory(t)
	s.expiryPart(t,
		waitOrderStep{"the live holder hears once that its wait ran out", s.expiryLiveOnline},
		waitOrderStep{"a later turn ends the wait and its deadline stays silent", s.expiryInterrupted},
		waitOrderStep{"a holder that exits while the daemon runs gets one successor after its deadline", s.expiryExitOnline},
	)
}

// TestTheWaitOrderStoryAWaitHoldsBackATaskMessage follows a task message of one issue that the standing wait of its
// worker holds back until the wait ends.
func TestTheWaitOrderStoryAWaitHoldsBackATaskMessage(t *testing.T) {
	t.Parallel()
	s := newWaitOrderStory(t)
	s.expiryPart(t, waitOrderStep{"a task message held back by a standing wait goes out after the wait ends", s.expiryHeldTaskMessage})
}

// TestTheWaitOrderStoryALiveHolderHearsOfADeadlineThatPassedWhileTheDaemonWasStopped follows a wait of the live
// worker of one issue whose deadline passes while the daemon is stopped.
func TestTheWaitOrderStoryALiveHolderHearsOfADeadlineThatPassedWhileTheDaemonWasStopped(t *testing.T) {
	t.Parallel()
	s := newWaitOrderStory(t)
	s.expiryPart(t, waitOrderStep{"the live holder hears once that its wait ran out while the daemon was stopped", s.expiryLiveOffline})
}

// TestTheWaitOrderStoryAWaitDeclaredWhileTheDaemonWasStoppedReachesItsHolder follows a wait that the worker of one issue
// declared in Dispatch while the daemon was stopped and whose deadline passed before the daemon came back.
func TestTheWaitOrderStoryAWaitDeclaredWhileTheDaemonWasStoppedReachesItsHolder(t *testing.T) {
	t.Parallel()
	s := newWaitOrderStory(t)
	s.expiryPart(t, waitOrderStep{"a wait that reached Dispatch while the daemon was stopped still reaches its live holder", s.expiryUnreadOffline})
}

// TestTheWaitOrderStoryAHolderThatExitsWhileTheDaemonIsStoppedGetsOneSuccessor follows the worker of one issue that
// exits after the deadline of its wait while the daemon is stopped.
func TestTheWaitOrderStoryAHolderThatExitsWhileTheDaemonIsStoppedGetsOneSuccessor(t *testing.T) {
	t.Parallel()
	s := newWaitOrderStory(t)
	s.expiryPart(t, waitOrderStep{"a holder that exits while the daemon is stopped gets one successor and no deadline message", s.expiryExitOffline})
}

type waitOrderStep struct {
	name string
	run  func(*testing.T)
}

func (s *waitOrderStory) steps(t *testing.T, steps ...waitOrderStep) {
	for _, step := range steps {
		if !t.Run(step.name, step.run) {
			return
		}
	}
}

type waitOrderStory struct {
	*acceptedTaskWaits
	top           *testing.T
	cfg           config.Config
	options       overrides
	clock         *hourClock
	rt            *fake.Runtime
	mounted       *built
	dispatchBase  string
	dispatchToken string
	natsURL       string
	github        string
	task          string
	architect     waitOrderArchitect
	worker        waitOrderWorker
	mu            sync.Mutex
	messages      []acceptedWaitDelivery
	dispatchRead  *store.Pool
	agentRuns     *taskwayRuns
}

type waitOrderArchitect struct {
	claim   claim.Token
	launch  runtime.SpawnSpec
	session string
	secret  string
	shim    *shim
}

type waitOrderWorker struct {
	claim    claim.Token
	spawn    runtime.SpawnSpec
	launch   store.SavedTaskLaunch
	session  string
	secret   string
	shim     *shim
	launcher *waitOrderLauncher
}

func newWaitOrderStory(t *testing.T) *waitOrderStory {
	t.Helper()
	ctx := t.Context()
	s := &waitOrderStory{top: t, clock: new(hourClock), task: waitOrderTask}
	born := time.Now()
	defer func() { t.Logf("TIMING setup %.1fs", time.Since(born).Seconds()) }()
	s.natsURL = testnats.URL(t)
	s.github = blockersGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: s.natsURL, github: s.github})
	s.dispatchBase, s.dispatchToken = board.base, board.token
	t.Logf("TIMING board %.1fs", time.Since(born).Seconds())
	cfg := workflowConfigOn(t, s.natsURL, func(*testing.T, string) string { return board.base })
	cfg.Gates.Design = config.DesignGateOff.Steps()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	w := &acceptedTaskWaits{t: t, project: project, listener: newNoticeListener(), now: s.clock.Now,
		sent: make(chan acceptedWaitDelivery, 8), workers: make(map[string]waitWorker)}
	s.acceptedTaskWaits = w
	envoy := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			w.listener.ServeHTTP(rw, r)
			return
		}
		var message listenerwire.SendRequest
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			http.Error(rw, err.Error(), http.StatusBadRequest)
			return
		}
		delivery := acceptedWaitDelivery{request: message, at: s.clock.Now()}
		s.mu.Lock()
		s.messages = append(s.messages, delivery)
		s.mu.Unlock()
		if strings.HasPrefix(message.Message, "The time of your wait ") {
			w.sent <- delivery
		}
		_, _ = io.WriteString(rw, `{}`)
	}))
	t.Cleanup(envoy.Close)
	cfg.EnvoyURL = envoy.URL
	scratchProject(t, board.base, cfg.Project, "acme/widgets")
	var issue scratchIssue
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": cfg.Project, "title": "One issue whose architect and worker wait", "labels": []string{"legion"}}, &issue)
	w.issue = issue.Key
	w.dispatchDB = board.database
	w.held.hold(w.issue, record.OutboxKindWaitDue)
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	w.client = daemonDispatchClient(cfg, transport, "")
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.client.PutTaskPlan(ctx, w.issue, workflow.PlanID(w.issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner",
		Tasks: []dispatch.WorkflowTask{{ID: s.task, Role: "tester", Type: "testing", Agent: "tester-" + s.task, Needs: []string{}, Merges: new(false)}},
	}); err != nil {
		t.Fatalf("select the plan of %s: %v", w.issue, err)
	}
	s.rt, s.mounted = fake.NewRuntime(), &built{}
	s.rt.InPod = true
	cfg.ACPRoles = []claim.Role{claim.RoleTester}
	o := fakeRuntime(agentProgramRuntime{Runtime: s.rt}, s.mounted)
	o.githubAPI, o.workflowTokens = s.github, &workflowTokenRecorder{}
	o.holdOutbox = w.held.holds
	o.bootAgentRuns = func(runs *taskwayRuns) {
		s.mu.Lock()
		s.agentRuns = runs
		s.mu.Unlock()
	}
	o.outboxSweep = 100 * time.Millisecond
	o.outboxNow = s.clock.Now
	s.options = o
	s.cfg = cfg
	w.d = startDaemon(t, cfg, o)
	w.d.storePool()
	w.pool = openGuardedPool(t, cfg.PostgresDSN)
	recordOutboxWrites(t, w.pool)
	s.dispatchRead = openGuardedPool(t, board.database)
	t.Logf("TIMING daemon %.1fs", time.Since(born).Seconds())
	setDispatchStatus(t, board.base, w.issue, "todo")
	s.architect = s.readyArchitect(t)
	t.Logf("TIMING architect %.1fs", time.Since(born).Seconds())
	s.worker = s.readyWorker(t)
	return s
}

func (s *waitOrderStory) readyArchitect(t *testing.T) waitOrderArchitect {
	t.Helper()
	token, err := claim.NewToken(s.project, s.issue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the daemon to launch the architect of "+s.issue, func() bool {
		return slices.ContainsFunc(s.rt.Calls(), func(call fake.Call) bool {
			return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token
		})
	})
	launch := lastLaunch(t, s.rt, token)
	session, secret := registerLaunch(t, s.d, launch)
	sh := dialShim(s.top, s.mounted.address, launch.BootToken)
	if status, body := s.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("the ready of the architect of %s = %d; body %s", s.issue, status, body)
	}
	prompt := sh.prompt()
	sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	sh.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	sh.send(shimwire.AgentEnd{})
	sh.send(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true})
	testwait.Eventually(t, "Dispatch to know the architect of "+s.issue, func() bool {
		return slices.ContainsFunc(scratchRoleHolders(t, s.dispatchBase, s.dispatchToken, s.issue), func(h dispatch.RoleHolder) bool {
			return h.Role == "architect" && h.Session == session && h.Claim == string(token)
		})
	})
	return waitOrderArchitect{claim: token, launch: launch, session: session, secret: secret, shim: sh}
}

func (s *waitOrderStory) readyWorker(t *testing.T) waitOrderWorker {
	t.Helper()
	ctx := t.Context()
	var saved store.SavedTaskLaunch
	testwait.Eventually(t, "Dispatch custody and a live process for task "+s.task, func() bool {
		snapshot, err := s.client.WorkflowSnapshot(ctx, s.issue)
		if err != nil {
			t.Fatal(err)
		}
		for _, slot := range snapshot.Tasks {
			if slot.ID != s.task || slot.Attempt == "" {
				continue
			}
			launch, found, err := s.mounted.store.LatestTaskLaunch(ctx, s.issue, slot.Key, slot.Attempt)
			if err != nil {
				t.Fatal(err)
			}
			if found && launch.ProcessGeneration != 0 && slices.ContainsFunc(s.rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Claim == launch.Claim }) {
				saved = launch
				return true
			}
		}
		return false
	})
	launcher := newWaitOrderLauncher(t, s, saved.Claim)
	return s.attachWorker(t, saved, launcher)
}

func (s *waitOrderStory) attachWorker(t *testing.T, saved store.SavedTaskLaunch, launcher *waitOrderLauncher) waitOrderWorker {
	t.Helper()
	ctx := t.Context()
	spawn := lastLaunch(t, s.rt, saved.Claim)
	if spawn.Generation != saved.ProcessGeneration {
		t.Fatalf("the last launch of %s has generation %d, want %d", saved.Claim, spawn.Generation, saved.ProcessGeneration)
	}
	sh := dialShim(s.top, s.mounted.address, spawn.BootToken)
	launcher.start(t, shimwire.GenerationDir(spawn.Generation))
	session := launcher.conversation()
	secret := waitOrderRegister(t, s.d, spawn, session)
	if status, body := s.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: saved.Claim, SessionID: session, Secret: secret, Generation: spawn.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s", saved.Claim, status, body)
	}
	prompt := sh.prompt()
	sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	sh.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	sh.send(shimwire.AgentEnd{})
	sh.send(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true})
	testwait.Eventually(t, "the claim of task "+s.task+" to rest after its first prompt", func() bool {
		worker, found, err := s.mounted.store.ReadClaim(ctx, saved.Claim)
		if err != nil {
			t.Fatal(err)
		}
		return found && worker.Generation == spawn.Generation && (worker.State == supervise.StateIdle || worker.State == supervise.StateReady)
	})
	s.orderRun(t, saved, launcher)
	testwait.Eventually(t, fmt.Sprintf("Dispatch to bind launch %d to session %s", saved.Launch, session), func() bool {
		return s.dispatchLaunchSession(t, saved) == session
	})
	saved.Session = session
	launcher.giveTask(t, saved)
	s.workers[s.task] = waitWorker{launch: saved, request: api.WaitRequest{ClaimToken: saved.Claim, SessionID: session, Secret: secret}}
	return waitOrderWorker{claim: saved.Claim, spawn: spawn, launch: saved, session: session, secret: secret, shim: sh, launcher: launcher}
}

func (s *waitOrderStory) orderRun(t *testing.T, saved store.SavedTaskLaunch, launcher *waitOrderLauncher) {
	t.Helper()
	runs := s.turnEnds()
	if runs == nil {
		t.Fatal("the daemon named no agent runs")
	}
	pod := ""
	if saved.ProcessLocator != nil {
		pod = saved.ProcessLocator.LauncherID()
	}
	if err := runs.Ordered(t.Context(), saved.Claim, pod, saved.ProcessGeneration, launcher.started); err != nil {
		t.Fatalf("order the agent run of launch %d: %v", saved.Launch, err)
	}
	launcher.daemon.orderedAs(pod, saved.ProcessGeneration)
}

func waitOrderRegister(t *testing.T, d *daemon, launch runtime.SpawnSpec, session string) string {
	t.Helper()
	status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: "agent", PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register session %s of %s = %d; body %s", session, launch.Claim, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s from %s: %v", launch.Claim, body, err)
	}
	return registered.Secret
}

func (s *waitOrderStory) turnEnds() *taskwayRuns {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.agentRuns
}

func (s *waitOrderStory) daemonStore() *store.Store {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.d.st
}

func (s *waitOrderStory) restartDaemon(t *testing.T) {
	t.Helper()
	s.d.stop()
	rebindHeldPorts(s.top, &s.cfg)
	next := startDaemonLoggingFor(s.top, t, s.cfg, s.options, quietLogger())
	next.storePool()
	s.mu.Lock()
	s.acceptedTaskWaits.d = next
	s.mu.Unlock()
	if s.architect.shim != nil {
		s.architect.shim = dialShim(s.top, s.mounted.address, s.architect.launch.BootToken)
	}
	if s.worker.shim != nil {
		s.worker.shim = dialShim(s.top, s.mounted.address, s.worker.spawn.BootToken)
	}
	if s.worker.launcher != nil && s.worker.launcher.runs() {
		if _, registry, _ := s.turnEnds().held(); registry != nil {
			if _, ordered := registry.AgentRun(s.worker.claim); !ordered {
				s.orderRun(t, s.worker.launch, s.worker.launcher)
			}
		}
	}
}

func (s *waitOrderStory) deliveries() []acceptedWaitDelivery {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.messages)
}

func (s *waitOrderStory) as(t *testing.T) func() {
	before := s.acceptedTaskWaits.t
	s.acceptedTaskWaits.t = t
	return func() { s.acceptedTaskWaits.t = before }
}

func (s *waitOrderStory) find(t *testing.T, id string) (report.TaskWait, bool) {
	t.Helper()
	snapshot, err := s.client.WorkflowSnapshot(t.Context(), s.issue)
	if err != nil {
		t.Fatal(err)
	}
	for _, wait := range snapshot.TaskWaits() {
		if wait.ID == id {
			return wait, true
		}
	}
	return report.TaskWait{}, false
}

func (s *waitOrderStory) dispatchHasWait(t *testing.T, id string) bool {
	t.Helper()
	if _, found := s.find(t, id); found {
		return true
	}
	var rows int
	if err := s.dispatchRead.QueryRow(t.Context(), `select count(*) from workflow_task_waits where id = $1::uuid`, id).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows > 0
}

func (s *waitOrderStory) dispatchLaunchSession(t *testing.T, launch store.SavedTaskLaunch) string {
	t.Helper()
	var session string
	err := s.dispatchRead.QueryRow(t.Context(), `select coalesce(session, '') from workflow_run_launches
		where issue_key = $1 and run_id = $2::uuid and launch = $3`, launch.Issue, launch.Attempt, launch.Launch).Scan(&session)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	return session
}

func (s *waitOrderStory) dispatchLaunches(t *testing.T) string {
	t.Helper()
	rows, err := s.dispatchRead.Query(t.Context(), `select launch, coalesce(session, ''), coalesce(binding_id::text, ''), worker_key_thumbprint is not null
		from workflow_run_launches where issue_key = $1 order by launch`, s.issue)
	if err != nil {
		return err.Error()
	}
	defer rows.Close()
	var said []string
	for rows.Next() {
		var launch int64
		var session, binding string
		var keyed bool
		if err := rows.Scan(&launch, &session, &binding, &keyed); err != nil {
			return err.Error()
		}
		said = append(said, fmt.Sprintf("%d session %q binding %s keyed %t", launch, session, binding, keyed))
	}
	return strings.Join(said, "; ")
}

func (s *waitOrderStory) dispatchRows(t *testing.T, id string) int {
	t.Helper()
	var rows int
	if err := s.dispatchRead.QueryRow(t.Context(), `select count(*) from workflow_task_waits where id = $1::uuid`, id).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func (s *waitOrderStory) savedEnds(t *testing.T, session, turn, key string) int {
	t.Helper()
	var rows int
	if err := s.pool.QueryRow(t.Context(), `select count(*) from taskway_turn_ends where session = $1 and turn = $2 and record->'saved' ? $3`,
		session, turn, key).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func (s *waitOrderStory) currentWaits(t *testing.T) []report.TaskWait {
	t.Helper()
	snapshot, err := s.client.WorkflowSnapshot(t.Context(), s.issue)
	if err != nil {
		t.Fatal(err)
	}
	var current []report.TaskWait
	for _, wait := range snapshot.TaskWaits() {
		if wait.Current {
			current = append(current, wait)
		}
	}
	return current
}

func (s *waitOrderStory) starts() int {
	count := 0
	for _, call := range s.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == s.worker.claim {
			count++
		}
	}
	return count
}

func (s *waitOrderStory) killWorker(t *testing.T) store.SavedTaskLaunch {
	t.Helper()
	ctx := t.Context()
	w := s.worker
	w.launcher.stop(t)
	current, found, err := s.mounted.store.LatestTaskLaunch(ctx, s.issue, w.launch.Task, w.launch.Attempt)
	if err != nil || !found || current.ProcessLocator == nil || current.Launch != w.launch.Launch {
		t.Fatalf("read launch %d of task %s before its process ends = %+v, %t, %v", w.launch.Launch, s.task, current, found, err)
	}
	if err := s.rt.Stop(ctx, *current.ProcessLocator); err != nil {
		t.Fatalf("end the process of launch %d: %v", current.Launch, err)
	}
	_ = w.shim.conn.Close()
	s.rt.Emit(runtime.Observation{Kind: runtime.Gone, Locator: *current.ProcessLocator})
	testwait.Eventually(t, fmt.Sprintf("the daemon to see the process of launch %d end", current.Launch), func() bool {
		c, found, err := s.mounted.store.ReadClaim(ctx, w.claim)
		if err != nil {
			t.Fatal(err)
		}
		return found && c.ProcessEnded.Generation == current.ProcessGeneration
	})
	return current
}

func (s *waitOrderStory) nextLaunch(t *testing.T, dead store.SavedTaskLaunch) store.SavedTaskLaunch {
	t.Helper()
	var next store.SavedTaskLaunch
	testwait.Eventually(t, fmt.Sprintf("launch %d of task %s with a live process", dead.Launch+1, s.task), func() bool {
		launch, found, err := s.mounted.store.LatestTaskLaunch(t.Context(), s.issue, dead.Task, dead.Attempt)
		if err != nil {
			t.Fatal(err)
		}
		if !found || launch.Launch != dead.Launch+1 || launch.ProcessGeneration <= dead.ProcessGeneration {
			return false
		}
		next = launch
		return slices.ContainsFunc(s.rt.Calls(), func(call fake.Call) bool {
			return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == launch.Claim && call.Spec.Generation == launch.ProcessGeneration
		})
	})
	return next
}

func (s *waitOrderStory) oneSuccessor(t *testing.T, dead store.SavedTaskLaunch, before int) store.SavedTaskLaunch {
	t.Helper()
	next := s.nextLaunch(t, dead)
	if !waitOrderStays(2*time.Second, func() bool { return s.starts() == before+1 }) {
		t.Fatalf("after launch %d of task %s ended the task was started %d times, want once, as launch %d", dead.Launch, s.task, s.starts()-before, next.Launch)
	}
	return next
}

func waitOrderStays(bound time.Duration, holds func() bool) bool {
	for end := time.Now().Add(bound); time.Now().Before(end); time.Sleep(testwait.Poll) {
		if !holds() {
			return false
		}
	}
	return holds()
}

type waitOrderBarrier struct {
	t      *testing.T
	db     *store.Pool
	lock   pgx.Tx
	holder int32
}

func (s *waitOrderStory) holdWaitWrites(t *testing.T) *waitOrderBarrier {
	t.Helper()
	b := &waitOrderBarrier{t: t, db: s.dispatchRead}
	lock, err := b.db.BeginTx(context.Background(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Rollback(context.Background()) })
	if _, err := lock.Exec(context.Background(), `lock table workflow_task_waits in share mode`); err != nil {
		t.Fatal(err)
	}
	if err := lock.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&b.holder); err != nil {
		t.Fatal(err)
	}
	b.lock = lock
	return b
}

func (b *waitOrderBarrier) blocked() bool {
	var blocked bool
	if err := b.db.QueryRow(context.Background(), `select exists (select 1 from pg_stat_activity
		where datname = current_database() and $1 = any(pg_blocking_pids(pid))
		  and query like 'update workflow_task_waits set ended_at%')`, b.holder).Scan(&blocked); err != nil {
		b.t.Fatal(err)
	}
	return blocked
}

func (b *waitOrderBarrier) release() {
	if err := b.lock.Commit(context.Background()); err != nil {
		b.t.Fatal(err)
	}
}

func (s *waitOrderStory) workerSteps(t *testing.T, steps ...waitOrderStep) {
	l := s.worker.launcher
	if s.worker.session == "" || s.worker.launch.Session != s.worker.session || l.conversation() != s.worker.session {
		t.Fatalf("the worker's session is %q, its launch names %q and its launcher's conversation is %q, want one session",
			s.worker.session, s.worker.launch.Session, l.conversation())
	}
	s.steps(t, steps...)
}

func (s *waitOrderStory) nextTurnEndsAnUncommittedWait(t *testing.T) {
	defer s.as(t)()
	ctx := t.Context()
	l, launch := s.worker.launcher, s.worker.launch
	l.idle(t)
	barrier := s.holdWaitWrites(t)
	l.dispatch.bound.Store(int64(time.Second))
	defer l.dispatch.bound.Store(int64(waitOrderSendBound))
	deadline := s.clock.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	declaring, declared := l.declaringTurn(t, launch, "a check result", deadline)
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the launcher's send of the wait to reach the Dispatch write barrier", barrier.blocked)
	if s.dispatchHasWait(t, declared.key) {
		t.Fatalf("Dispatch holds wait %s while its write waits at the barrier", declared.key)
	}
	hold, shown := make(chan struct{}), make(chan struct{})
	l.queue(func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		close(shown)
		turn.Until(hold)
		turn.Say("Nothing new yet.")
		return agentruntest.Outcome{}
	})
	next, done := l.turn(t, "Look at the checks again.")
	defer done()
	testwait.Receive(t, "the next turn to show its prompt", shown)
	testwait.Eventually(t, "the daemon to save the end of the declaring turn while the next turn runs", func() bool {
		return s.savedEnds(t, launch.Session, declaring, declared.key) == 1
	})
	if running := l.daemon.running(); running != next || len(l.daemon.endsOf(next)) != 0 {
		t.Fatalf("the launcher runs turn %q and the daemon has %d ends of turn %s, want that turn running without an end", running, len(l.daemon.endsOf(next)), next)
	}
	interrupted, err := store.TurnStartedAfterRequest(ctx, s.d.storePool(), launch.Session, declared.key, next)
	if err != nil || !interrupted {
		t.Fatalf("the daemon's record says turn %s started after wait %s: %t, %v; want true while the turn runs", next, declared.key, interrupted, err)
	}
	if s.dispatchHasWait(t, declared.key) || !barrier.blocked() {
		t.Fatalf("while turn %s runs Dispatch has wait %s: %t, and its write still waits: %t; want no wait and a waiting write",
			next, declared.key, s.dispatchHasWait(t, declared.key), barrier.blocked())
	}
	close(hold)
	testwait.Eventually(t, "the daemon to save the end of the next turn", func() bool { return len(l.daemon.endsOf(next)) == 1 })
	if s.dispatchHasWait(t, declared.key) {
		t.Fatalf("Dispatch holds wait %s before its write was let through", declared.key)
	}
	barrier.release()
	var observed report.TaskWait
	if !testwait.Holds(8*time.Second, testwait.Poll, func() bool {
		found := false
		observed, found = s.find(t, declared.key)
		return found && !observed.Current && observed.EndedAt != nil && observed.EndReason == report.WaitEndInterrupted &&
			observed.Session == launch.Session && observed.Attempt == launch.Attempt && observed.Launch == launch.Launch && observed.WakeAt.Equal(deadline)
	}) {
		t.Fatalf("after the late commit Dispatch shows wait %+v, want it ended as interrupted", observed)
	}
	s.clock.pass(time.Hour)
	s.held.release(s.issue)
	s.timerFinished(observed)
	declaration := report.TaskWaitDeclaration{TaskWaitProof: launch.TaskWaitProof(), WaitingOn: "a check result", WakeAt: deadline}
	replayed, err := s.client.DeclareTaskWait(ctx, s.issue, declared.key, declaration)
	if err != nil || replayed.ID != declared.key || replayed.Current || replayed.EndReason != report.WaitEndInterrupted {
		t.Fatalf("the replay after the deadline returned %+v, %v, want the same interrupted wait", replayed, err)
	}
	s.noDelivery()
	l.idle(t)
	before := s.starts()
	dead := s.killWorker(t)
	s.worker = s.attachWorker(t, s.oneSuccessor(t, dead, before), l)
	l.idle(t)
}

func (s *waitOrderStory) savedWaitOutlivesALauncherRestart(t *testing.T) {
	defer s.as(t)()
	l, launch := s.worker.launcher, s.worker.launch
	l.idle(t)
	barrier := s.holdWaitWrites(t)
	wakeAt := s.clock.Now().UTC().Add(2 * time.Hour).Truncate(time.Microsecond)
	turn, declared := l.declaringTurn(t, launch, "the checks of the pushed revision", wakeAt)
	key := declared.key
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the launcher's first send of the wait to reach the Dispatch write barrier", barrier.blocked)
	if tries := l.dispatch.triesOf(key); tries != 1 || s.dispatchHasWait(t, key) || len(l.daemon.endsOf(turn)) != 0 {
		t.Fatalf("while the first send waits: %d sends, Dispatch has the wait: %t, the daemon has %d ends of turn %s; want one send, no wait and no end",
			tries, s.dispatchHasWait(t, key), len(l.daemon.endsOf(turn)), turn)
	}
	l.stop(t)
	if s.dispatchHasWait(t, key) {
		t.Fatalf("Dispatch holds wait %s after the launcher stopped during its write", key)
	}
	request, kept := l.savedRequests(t)[key]
	if !kept || request.Key != key || request.Issue != launch.Issue || request.Attempt != launch.Attempt ||
		request.Launch != launch.Launch || request.BindingID != launch.BindingID || request.Session != launch.Session {
		t.Fatalf("after the stop the saved request of wait %s is %+v (kept %t), want it for launch %+v", key, request, kept, launch)
	}
	if _, err := os.Stat(filepath.Join(l.saved(), key+launcherwire.SavedAnswerSuffix)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wait %s has an answer after a send that never returned (%v)", key, err)
	}
	l.daemon.refuse.Store(true)
	l.start(t, l.run)
	l.giveTask(t, launch)
	l.daemon.refuse.Store(false)
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the restarted launcher to send the same wait again", func() bool {
		return l.dispatch.triesOf(key) >= 2
	})
	if s.dispatchHasWait(t, key) {
		t.Fatalf("Dispatch holds wait %s before its writes were let through", key)
	}
	barrier.release()
	answer := l.answer(t, key)
	var body struct {
		ID       string           `json:"id"`
		Current  bool             `json:"current"`
		TaskWait *report.TaskWait `json:"task_wait"`
	}
	if err := json.Unmarshal([]byte(answer.Body), &body); err != nil || answer.Status != http.StatusOK || body.ID != key || !body.Current || body.TaskWait == nil {
		t.Fatalf("the launcher kept the answer %+v for wait %s (%v), want Dispatch's acceptance of that wait", answer, key, err)
	}
	wait, found := s.find(t, key)
	if !found || !wait.Current || wait.Session != launch.Session || wait.Attempt != launch.Attempt || wait.Launch != launch.Launch ||
		wait.Task != launch.Task || !wait.WakeAt.Equal(wakeAt) || s.dispatchRows(t, key) != 1 {
		t.Fatalf("Dispatch shows wait %+v (found %t, %d rows), want the one current wait of launch %+v", wait, found, s.dispatchRows(t, key), launch)
	}
	testwait.Eventually(t, "the daemon to save the end of the declaring turn once", func() bool {
		return s.savedEnds(t, launch.Session, turn, key) == 1
	})
	l.idle(t)
}

func (s *waitOrderStory) refusedWaitIsSettled(t *testing.T) {
	defer s.as(t)()
	l, launch := s.worker.launcher, s.worker.launch
	l.idle(t)
	refused, again := make(chan waitOrderDeclared, 1), make(chan waitOrderDeclared, 1)
	told := make(chan string, 1)
	tooFar := time.Now().UTC().Add(25 * time.Hour).Truncate(time.Microsecond)
	within := s.clock.Now().UTC().Add(3 * time.Hour).Truncate(time.Microsecond)
	retry := l.declaring(launch, "the weekly soak run", within, again)
	l.queue(l.declaring(launch, "the weekly soak run", tooFar, refused), func(turn *agentruntest.Turn) agentruntest.Outcome {
		told <- turn.Text()
		return retry(turn)
	})
	turn, done := l.turn(t, "Wait for the weekly soak run.")
	defer done()
	first := receiveSaved(t, refused)
	answer := l.answer(t, first.key)
	if answer.Status/100 == 2 {
		t.Fatalf("Dispatch took wait %s due more than a day ahead: %+v", first.key, answer)
	}
	prompt := testwait.Receive(t, "the launcher to tell the agent that Dispatch refused the wait", told)
	if file := filepath.Join(l.saved(), first.key+launcherwire.SavedRequestSuffix); !strings.Contains(prompt, file) {
		t.Fatalf("the turn after the refusal got %q, want it to name the refused wait's file %s", prompt, file)
	}
	second := receiveSaved(t, again)
	testwait.Eventually(t, "Dispatch to hold the wait that the agent declared after the refusal", func() bool {
		wait, found := s.find(t, second.key)
		return found && wait.Current && wait.Launch == launch.Launch && wait.WakeAt.Equal(within)
	})
	testwait.Eventually(t, "the daemon to save the end of the turn whose wait was refused", func() bool {
		return s.savedEnds(t, launch.Session, turn, first.key) == 1
	})
	l.idle(t)
	if tries := l.dispatch.triesOf(first.key); tries != 1 || s.dispatchHasWait(t, first.key) {
		t.Fatalf("the refused wait %s was sent %d times and Dispatch has it: %t; want one send and no wait", first.key, tries, s.dispatchHasWait(t, first.key))
	}
}

func (s *waitOrderStory) passedWaitIsNeverSent(t *testing.T) {
	defer s.as(t)()
	l, launch := s.worker.launcher, s.worker.launch
	l.idle(t)
	l.dispatch.away.Store(true)
	defer l.dispatch.away.Store(false)
	soon := time.Now().UTC().Add(3 * time.Second).Truncate(time.Microsecond)
	turn, declared := l.declaringTurn(t, launch, "a result due in seconds", soon)
	testwait.Eventually(t, "the launcher to try the wait while Dispatch is away", func() bool { return l.dispatch.triesOf(declared.key) > 0 })
	testwait.Eventually(t, "the time of the wait to pass", func() bool { return time.Now().After(soon) })
	tried := l.dispatch.triesOf(declared.key)
	l.dispatch.away.Store(false)
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the daemon to save the end of the turn whose wait ran out", func() bool {
		return s.savedEnds(t, launch.Session, turn, declared.key) == 1
	})
	if tries := l.dispatch.triesOf(declared.key); tries != tried || s.dispatchHasWait(t, declared.key) {
		t.Fatalf("after its time passed wait %s was sent %d more times and Dispatch has it: %t; want no send and no wait",
			declared.key, tries-tried, s.dispatchHasWait(t, declared.key))
	}
	l.idle(t)
}

func (s *waitOrderStory) standingWaitHoldsTheNextLaunch(t *testing.T) {
	defer s.as(t)()
	l := s.worker.launcher
	l.idle(t)
	carry, done := l.turn(t, "Carry on with the task.")
	testwait.Eventually(t, "the launcher to end turn "+carry, func() bool { return l.daemon.ran(carry) })
	done()
	l.idle(t)
	testwait.Eventually(t, "Dispatch to hold no current wait before the launch without a wait ends", func() bool {
		return len(s.currentWaits(t)) == 0
	})
	before := s.starts()
	dead := s.killWorker(t)
	s.worker = s.attachWorker(t, s.oneSuccessor(t, dead, before), l)
	wakeAt := s.clock.Now().UTC().Add(30 * time.Minute).Truncate(time.Microsecond)
	_, declared := l.declaringTurn(t, s.worker.launch, "the nightly benchmark", wakeAt)
	if !testwait.Holds(20*time.Second, testwait.Poll, func() bool { return l.dispatch.triesOf(declared.key) > 0 && l.dispatch.saidTo(declared.key) != "" }) {
		t.Fatalf("the launcher sent the wait of launch %d %d times, and the last send gave %q; Dispatch's launches: %s", s.worker.launch.Launch, l.dispatch.triesOf(declared.key), l.dispatch.saidTo(declared.key), s.dispatchLaunches(t))
	}
	answer, kept := launcherwire.SavedAnswer{}, false
	if !testwait.Holds(20*time.Second, testwait.Poll, func() bool {
		data, err := os.ReadFile(filepath.Join(l.saved(), declared.key+launcherwire.SavedAnswerSuffix))
		kept = err == nil && json.Unmarshal(data, &answer) == nil
		return kept
	}) {
		t.Fatalf("the launcher kept no answer to the wait of launch %d; the last send gave %q; Dispatch's launches: %s", s.worker.launch.Launch, l.dispatch.saidTo(declared.key), s.dispatchLaunches(t))
	}
	wait, found := s.find(t, declared.key)
	if answer.Status != http.StatusOK || !found || !wait.Current || wait.Launch != s.worker.launch.Launch {
		t.Fatalf("Dispatch answered %d %s to the wait of launch %d and shows %+v (found %t), want it current",
			answer.Status, answer.Body, s.worker.launch.Launch, wait, found)
	}
	l.idle(t)
	before = s.starts()
	dead = s.killWorker(t)
	if !waitOrderStays(3*time.Second, func() bool { return s.starts() == before }) {
		t.Fatalf("the task was started again while wait %s of its dead launch stood", wait.ID)
	}
	s.standing(wait)
	s.noDelivery()
	s.clock.pass(max(0, wakeAt.Sub(s.clock.Now())) + time.Second)
	s.held.release(s.issue)
	s.ended(wait, report.WaitEndDeadline)
	next := s.oneSuccessor(t, dead, before)
	s.timerFinished(wait)
	s.noDelivery()
	s.worker = s.attachWorker(t, next, l)
}

func (s *waitOrderStory) unsentWaitHoldsNoLaunch(t *testing.T) {
	defer s.as(t)()
	l := s.worker.launcher
	l.idle(t)
	gate := l.dispatch.holdSends()
	wakeAt := s.clock.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	_, declared := l.declaringTurn(t, s.worker.launch, "the release build", wakeAt)
	if key := testwait.Receive(t, "the launcher's send to stop before Dispatch", gate); key != declared.key {
		t.Fatalf("the launcher sent %s, want wait %s", key, declared.key)
	}
	before := s.starts()
	dead := s.killWorker(t)
	if s.dispatchHasWait(t, declared.key) {
		t.Fatalf("Dispatch holds wait %s that never reached it", declared.key)
	}
	next := s.oneSuccessor(t, dead, before)
	if !s.clock.Now().Before(wakeAt) {
		t.Fatalf("the successor launch %d started at %s, want it before the time %s of the unsent wait", next.Launch, s.clock.Now(), wakeAt)
	}
	l.dispatch.letSendsThrough()
	s.worker = s.attachWorker(t, next, l)
	l.idle(t)
	if !waitOrderStays(3*time.Second, func() bool {
		return !s.dispatchHasWait(t, declared.key) && !strings.HasPrefix(l.dispatch.saidTo(declared.key), "2")
	}) {
		t.Fatalf("Dispatch took the wait %s of the dead launch after the new launch attached (it answered %q)", declared.key, l.dispatch.saidTo(declared.key))
	}
}

const waitOrderSendBound = 15 * time.Second

type waitOrderLauncher struct {
	story    *waitOrderStory
	token    claim.Token
	dir      string
	agent    *agentruntest.Agent
	daemon   *waitOrderLauncherDaemon
	dispatch *waitOrderLauncherDispatch
	mu       sync.Mutex
	plays    []func(*agentruntest.Turn) agentruntest.Outcome
	running  func()
	started  string
	run      string
	number   uint64
}

type waitOrderDeclared struct {
	key    string
	answer launcherwire.DeclareWaitAnswer
	err    error
}

func newWaitOrderLauncher(t *testing.T, s *waitOrderStory, token claim.Token) *waitOrderLauncher {
	t.Helper()
	dir := testtmp.Dir(t, "agent.sock")
	for _, name := range []string{"config", "work", "saved"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "role.md"), []byte("You are the tester."), 0o600); err != nil {
		t.Fatal(err)
	}
	l := &waitOrderLauncher{story: s, token: token, dir: dir,
		daemon:   &waitOrderLauncherDaemon{story: s, token: token, changed: make(chan struct{})},
		dispatch: &waitOrderLauncherDispatch{story: s, tries: make(map[string]int), said: make(map[string]string)}}
	l.dispatch.bound.Store(int64(waitOrderSendBound))
	l.agent = &agentruntest.Agent{ConfigDir: filepath.Join(dir, "config"), Play: func(turn *agentruntest.Turn) agentruntest.Outcome {
		if play := l.next(); play != nil {
			return play(turn)
		}
		return turn.Reply("Done.")
	}}
	return l
}

func (l *waitOrderLauncher) queue(plays ...func(*agentruntest.Turn) agentruntest.Outcome) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.plays = append(l.plays, plays...)
}

func (l *waitOrderLauncher) next() func(*agentruntest.Turn) agentruntest.Outcome {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.plays) == 0 {
		return nil
	}
	play := l.plays[0]
	l.plays = l.plays[1:]
	return play
}

func (l *waitOrderLauncher) saved() string { return filepath.Join(l.dir, "saved") }

func (l *waitOrderLauncher) socket() string { return filepath.Join(l.dir, "agent.sock") }

func (l *waitOrderLauncher) conversation() string {
	l.daemon.mu.Lock()
	defer l.daemon.mu.Unlock()
	return l.daemon.state.Conversation
}

func (l *waitOrderLauncher) start(t *testing.T, run string) {
	t.Helper()
	l.mu.Lock()
	if l.running != nil {
		l.mu.Unlock()
		t.Fatal("the launcher runs already")
	}
	l.run = run
	conversation := l.started
	l.mu.Unlock()
	settings := agentrun.Settings{
		Agent: agentrun.Agent{Issue: l.story.issue, Role: string(l.token)}, Run: run, Conversation: conversation,
		Directory: filepath.Join(l.dir, "work"), Environment: []string{"PATH=/usr/bin"},
		SkillInstaller: "/opt/legion/bin/activate-role", RoleType: "tester",
		Socket: l.socket(), Journal: filepath.Join(l.dir, "journal"), Saved: l.saved(), Log: quietLogger(),
	}
	program, err := claudecode.Prepare(claudecode.Settings{
		Adapter: []string{"claude-agent-acp"}, Claude: "/usr/bin/claude", Directory: settings.Directory,
		Environment: settings.Environment, ConfigDir: filepath.Join(l.dir, "config"), Temporary: l.dir,
		Socket: settings.Socket, RoleText: filepath.Join(l.dir, "role.md"),
	})
	if err != nil {
		t.Fatal(err)
	}
	opened := l.daemon.opening()
	life := l.dispatch.begin()
	host := &waitOrderHost{agent: l.agent}
	ctx, cancel := context.WithCancel(context.Background())
	over := make(chan struct{})
	var returned error
	go func() {
		defer close(over)
		returned = agentrun.Run(ctx, settings, program, host, l.daemon, l.dispatch)
	}()
	stopped := sync.OnceFunc(func() {
		life()
		cancel()
		host.kill()
		testwait.Receive(l.story.top, "the launcher to stop", over)
	})
	l.story.top.Cleanup(stopped)
	l.mu.Lock()
	l.running = stopped
	l.mu.Unlock()
	select {
	case <-opened:
	case <-over:
		t.Fatalf("the launcher returned before its agent program ran: %v", returned)
	case <-time.After(testwait.DefaultSpan):
		t.Fatal("the launcher's agent program did not run")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.started == "" {
		l.started = l.daemon.conversation()
	}
}

func (l *waitOrderLauncher) runs() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.running != nil
}

func (l *waitOrderLauncher) stop(t *testing.T) {
	t.Helper()
	l.mu.Lock()
	stop := l.running
	l.running = nil
	l.mu.Unlock()
	if stop == nil {
		t.Fatal("the launcher does not run")
	}
	stop()
}

func (l *waitOrderLauncher) idle(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the launcher to rest between turns", func() bool {
		return waitOrderStays(300*time.Millisecond, func() bool { return l.daemon.running() == "" })
	})
}

func (l *waitOrderLauncher) giveTask(t *testing.T, launch store.SavedTaskLaunch) {
	t.Helper()
	data, err := json.Marshal(launcherwire.TaskStarted{Issue: launch.Issue, TaskKey: launch.Task, Attempt: launch.Attempt, Launch: launch.Launch,
		BindingID: launch.BindingID, TeamRun: launch.TeamRun, Session: launch.Session, At: time.Now().UTC().Truncate(time.Millisecond)})
	path := filepath.Join(l.saved(), launcherwire.TaskFile)
	if err := errors.Join(err, os.WriteFile(path+".tmp", data, 0o600), os.Rename(path+".tmp", path)); err != nil {
		t.Fatal(err)
	}
}

func (l *waitOrderLauncher) saveWait(launch store.SavedTaskLaunch, key, reason string, wakeAt time.Time) error {
	body, err := json.Marshal(struct {
		Wait report.TaskWaitDeclaration `json:"task_wait"`
	}{report.TaskWaitDeclaration{TaskWaitProof: launch.TaskWaitProof(), WaitingOn: reason, WakeAt: wakeAt}})
	if err != nil {
		return err
	}
	l.mu.Lock()
	l.number++
	number := l.number
	l.mu.Unlock()
	data, err := json.Marshal(launcherwire.SavedWait{Key: key, Method: http.MethodPut, Path: "/api/v2/issues/" + launch.Issue + "/workflow/waits/" + key,
		Body: string(body), Issue: launch.Issue, Attempt: launch.Attempt, Launch: launch.Launch, BindingID: launch.BindingID,
		Session: launch.Session, SavedAt: time.Now().UTC().Truncate(time.Millisecond), Number: number})
	path := filepath.Join(l.saved(), key)
	return errors.Join(err, os.WriteFile(path+".tmp", data, 0o600), os.Rename(path+".tmp", path+launcherwire.SavedRequestSuffix))
}

func (l *waitOrderLauncher) declareWait(key string) (launcherwire.DeclareWaitAnswer, error) {
	conn, err := net.Dial("unix", l.socket())
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	line, err := launcherwire.DeclareWaitRequest{ID: uuid.NewString(), Key: key}.MarshalJSON()
	if err != nil {
		return nil, err
	}
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return nil, err
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return nil, err
	}
	answer, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	return launcherwire.DecodeDeclareWaitAnswer(answer)
}

func (l *waitOrderLauncher) declaring(launch store.SavedTaskLaunch, reason string, wakeAt time.Time, declared chan<- waitOrderDeclared) func(*agentruntest.Turn) agentruntest.Outcome {
	return func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		got := waitOrderDeclared{key: uuid.NewString()}
		if got.err = l.saveWait(launch, got.key, reason, wakeAt); got.err == nil {
			got.answer, got.err = l.declareWait(got.key)
		}
		declared <- got
		turn.Say("I wait for " + reason + ".")
		return agentruntest.Outcome{}
	}
}

func receiveSaved(t *testing.T, declared <-chan waitOrderDeclared) waitOrderDeclared {
	t.Helper()
	got := testwait.Receive(t, "the agent to save and declare its wait", declared)
	if _, saved := got.answer.(launcherwire.WaitSaved); got.err != nil || !saved {
		t.Fatalf("the launcher answered the declaration of wait %s with %#v (%v), want that it is saved", got.key, got.answer, got.err)
	}
	return got
}

func (l *waitOrderLauncher) declaringTurn(t *testing.T, launch store.SavedTaskLaunch, reason string, wakeAt time.Time) (string, waitOrderDeclared) {
	t.Helper()
	declared := make(chan waitOrderDeclared, 1)
	l.queue(l.declaring(launch, reason, wakeAt, declared))
	turn, done := l.turn(t, "Wait for "+reason+".")
	defer done()
	got := receiveSaved(t, declared)
	testwait.Eventually(t, "the launcher to end turn "+turn, func() bool { return l.daemon.ran(turn) })
	return turn, got
}

func (l *waitOrderLauncher) turn(t *testing.T, text string) (string, func()) {
	t.Helper()
	blocks, err := json.Marshal([]map[string]string{{"type": "text", "text": text}})
	if err != nil {
		t.Fatal(err)
	}
	return testwait.Until(t, "the launcher to start a turn for "+text, func() (waitOrderTurn, bool) {
		request := launcherwire.TurnRequest{ID: uuid.NewString(), Conversation: l.conversation(), Message: uuid.NewString()}
		if err := json.Unmarshal(blocks, &request.Blocks); err != nil {
			t.Fatal(err)
		}
		line, err := request.MarshalJSON()
		if err != nil {
			t.Fatal(err)
		}
		conn, err := net.Dial("unix", l.socket())
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Write(append(line, '\n'))
		if err == nil {
			err = conn.SetReadDeadline(time.Now().Add(testwait.DefaultSpan))
		}
		var answer []byte
		if err == nil {
			answer, err = bufio.NewReader(conn).ReadBytes('\n')
		}
		if err != nil {
			t.Fatalf("the launcher did not answer the turn %q: %v", text, err)
		}
		decoded, err := launcherwire.DecodeTurnAnswer(answer)
		switch started := decoded.(type) {
		case launcherwire.TurnStarted:
			return waitOrderTurn{id: started.Turn, conn: conn}, true
		case launcherwire.TurnBusy:
			_ = conn.Close()
			return waitOrderTurn{}, false
		}
		t.Fatalf("the launcher answered the turn %q with %s (%v), want a started turn", text, answer, err)
		return waitOrderTurn{}, false
	}).parts()
}

type waitOrderTurn struct {
	id   string
	conn net.Conn
}

func (w waitOrderTurn) parts() (string, func()) { return w.id, func() { _ = w.conn.Close() } }

func (l *waitOrderLauncher) savedRequests(t *testing.T) map[string]launcherwire.SavedWait {
	t.Helper()
	entries, err := os.ReadDir(l.saved())
	if err != nil {
		t.Fatal(err)
	}
	saved := map[string]launcherwire.SavedWait{}
	for _, entry := range entries {
		name := entry.Name()
		key, request := strings.CutSuffix(name, launcherwire.SavedRequestSuffix)
		if !request || name == launcherwire.TaskFile || strings.HasSuffix(name, launcherwire.SavedAnswerSuffix) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(l.saved(), name))
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := launcherwire.DecodeSavedRequest(data)
		wait, isWait := decoded.(launcherwire.SavedWait)
		if err != nil || !isWait {
			t.Fatalf("the saved request %s is %s (%v), want a saved wait", name, data, err)
		}
		saved[key] = wait
	}
	return saved
}

func (l *waitOrderLauncher) answer(t *testing.T, key string) launcherwire.SavedAnswer {
	t.Helper()
	return testwait.Until(t, "the launcher to keep Dispatch's answer to wait "+key, func() (launcherwire.SavedAnswer, bool) {
		data, err := os.ReadFile(filepath.Join(l.saved(), key+launcherwire.SavedAnswerSuffix))
		if err != nil {
			return launcherwire.SavedAnswer{}, false
		}
		var answer launcherwire.SavedAnswer
		if err := json.Unmarshal(data, &answer); err != nil {
			t.Fatalf("the answer of wait %s is %s: %v", key, data, err)
		}
		return answer, true
	})
}

type waitOrderLauncherDaemon struct {
	story   *waitOrderStory
	token   claim.Token
	refuse  atomic.Bool
	mu      sync.Mutex
	state   agentrun.State
	history []agentrun.State
	ends    []shimwire.LauncherTurnEnded
	opened  chan struct{}
	changed chan struct{}

	pod        string
	generation uint64
	connection uint64
	tells      bool
}

func (d *waitOrderLauncherDaemon) orderedAs(pod string, generation uint64) {
	d.mu.Lock()
	d.pod, d.generation, d.tells = pod, generation, true
	d.connection++
	state := d.state
	d.mu.Unlock()
	d.tellState(state)
}

func (d *waitOrderLauncherDaemon) tellState(state agentrun.State) {
	d.mu.Lock()
	pod, generation, connection, tells := d.pod, d.generation, d.connection, d.tells
	d.mu.Unlock()
	runs := d.story.turnEnds()
	if !tells || runs == nil {
		return
	}
	child := shimwire.LauncherChild{Generation: generation, PID: os.Getpid()}
	if state.Conversation != "" {
		child.Agent = &shimwire.LauncherAgent{Session: state.Conversation, Conversation: state.Conversation, Turn: state.Turn,
			EndsUnsent: state.EndsUnsent, Compacting: state.Compacting, Unasked: state.Unasked}
	}
	runs.AgentStateTold(d.token, pod, connection, child)
}

func (d *waitOrderLauncherDaemon) opening() <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.opened = make(chan struct{})
	return d.opened
}

func (d *waitOrderLauncherDaemon) conversation() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.state.Conversation
}

func (d *waitOrderLauncherDaemon) TurnEnded(ctx context.Context, end journal.End) error {
	if d.refuse.Load() {
		return errors.New("the daemon does not answer")
	}
	generation, err := strconv.ParseUint(strings.TrimPrefix(end.Run, "g"), 10, 64)
	if err != nil || end.Conversation == "" {
		return fmt.Errorf("the end of turn %s names run %q and conversation %q", end.Turn, end.Run, end.Conversation)
	}
	line := shimwire.LauncherTurnEnd{Turn: end.Turn, Number: end.Number, Reason: end.Reason, At: end.At, Saved: end.Saved,
		Model: end.Model, CostUSD: end.CostUSD, Compaction: end.Compaction, Unasked: !end.Work()}
	for _, launch := range end.Launches {
		line.Launches = append(line.Launches, shimwire.LauncherTaskLaunch{
			TaskLaunch: claim.TaskLaunch{Issue: launch.Issue, Task: launch.Task, Attempt: launch.Attempt, Launch: launch.Number}, BindingID: launch.BindingID})
	}
	ended := shimwire.LauncherTurnEnded{ID: uuid.NewString(), Generation: generation, Session: end.Conversation, End: line}
	runs := d.story.turnEnds()
	if runs == nil {
		return errors.New("the daemon has named no agent runs yet")
	}
	pod := ""
	if _, registry, _ := runs.held(); registry != nil {
		if run, ordered := registry.AgentRun(d.token); ordered {
			pod = run.PodUID
		}
	}
	if err := runs.TurnEnded(ctx, d.token, pod, ended); err != nil {
		return err
	}
	d.mu.Lock()
	d.ends = append(d.ends, ended)
	d.notify()
	d.mu.Unlock()
	return nil
}

func (d *waitOrderLauncherDaemon) Opened(agentrun.Orders) {}

func (d *waitOrderLauncherDaemon) Changed(state agentrun.State) {
	d.mu.Lock()
	d.state = state
	d.history = append(d.history, state)
	if d.opened != nil {
		close(d.opened)
		d.opened = nil
	}
	d.notify()
	d.mu.Unlock()
	d.tellState(state)
}

func (d *waitOrderLauncherDaemon) notify() {
	close(d.changed)
	d.changed = make(chan struct{})
}

func (d *waitOrderLauncherDaemon) endsOf(turn string) []shimwire.LauncherTurnEnded {
	d.mu.Lock()
	defer d.mu.Unlock()
	var of []shimwire.LauncherTurnEnded
	for _, end := range d.ends {
		if end.End.Turn == turn {
			of = append(of, end)
		}
	}
	return of
}

func (d *waitOrderLauncherDaemon) running() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.state.Turn
}

func (d *waitOrderLauncherDaemon) ran(turn string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	seen := false
	for _, state := range d.history {
		if state.Turn == turn {
			seen = true
		} else if seen {
			return true
		}
	}
	return false
}

type waitOrderLauncherDispatch struct {
	story *waitOrderStory
	bound atomic.Int64
	away  atomic.Bool
	mu    sync.Mutex
	life  context.Context
	tries map[string]int
	said  map[string]string
	gate  chan string
}

func (d *waitOrderLauncherDispatch) begin() (end func()) {
	life, cancel := context.WithCancel(context.Background())
	d.mu.Lock()
	d.life = life
	d.mu.Unlock()
	return cancel
}

func (d *waitOrderLauncherDispatch) triesOf(key string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tries[key]
}

func (d *waitOrderLauncherDispatch) saidTo(key string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.said[key]
}

func (d *waitOrderLauncherDispatch) heard(key string, status int, body string, err error) (int, string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.said[key] = fmt.Sprintf("%d %s %v", status, body, err)
	return status, body, err
}

func (d *waitOrderLauncherDispatch) holdSends() <-chan string {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.gate = make(chan string, 8)
	return d.gate
}

func (d *waitOrderLauncherDispatch) letSendsThrough() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.gate = nil
}

func (d *waitOrderLauncherDispatch) Send(ctx context.Context, key string, request launcherwire.SavedRequest) (int, string, error) {
	d.mu.Lock()
	d.tries[key]++
	life, gate := d.life, d.gate
	d.mu.Unlock()
	if gate != nil {
		select {
		case gate <- key:
		default:
		}
		select {
		case <-ctx.Done():
		case <-life.Done():
		}
		return 0, "", errors.New("the launcher ended before it sent the wait")
	}
	if d.away.Load() {
		return 0, "", errors.New("Dispatch does not answer")
	}
	wait, isWait := request.(launcherwire.SavedWait)
	if !isWait {
		return 0, "", fmt.Errorf("the story saves no reports, and the launcher sent %T", request)
	}
	type sent struct {
		answer dispatch.ReportAnswer
		err    error
	}
	answered := make(chan sent, 1)
	go func() {
		answer, err := d.story.client.DeclareTaskWaitBody(life, wait.Issue, key, []byte(wait.Body))
		answered <- sent{answer, err}
	}()
	select {
	case got := <-answered:
		if got.err != nil {
			return d.heard(key, 0, "", got.err)
		}
		return d.heard(key, got.answer.Status, string(got.answer.Body), waitOrderUndecided(got.answer))
	case <-time.After(time.Duration(d.bound.Load())):
		return d.heard(key, 0, "", errors.New("Dispatch has not answered the wait in time"))
	case <-ctx.Done():
		return 0, "", ctx.Err()
	}
}

func waitOrderUndecided(answer dispatch.ReportAnswer) error {
	var said struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(answer.Body, &said)
	why := fmt.Errorf("Dispatch answered %d %s", answer.Status, said.Code)
	switch verdict := dispatch.KeyedVerdict(answer.Status, said.Code, answer.Echoed, answer.Replayed); {
	case said.Code == dispatch.IdempotencyKeyInFlight, answer.Status == http.StatusUnauthorized,
		answer.Status == http.StatusRequestTimeout, answer.Status == http.StatusTooManyRequests:
		return why
	case answer.Status == http.StatusForbidden && said.Code != "", said.Code == dispatch.IdempotencyAnswerNotKept:
		return fmt.Errorf("%w: %w", agentrun.ErrNotYet, why)
	case verdict == dispatch.Landed, verdict == dispatch.Refused:
		return nil
	case said.Code != "":
		return fmt.Errorf("%w: %w", agentrun.ErrNotYet, why)
	}
	return why
}

type waitOrderHost struct {
	agent *agentruntest.Agent
	mu    sync.Mutex
	end   func() error
}

func (h *waitOrderHost) Start(context.Context, agentrun.Command) (agentrun.Process, error) {
	client, agent := net.Pipe()
	exited := make(chan struct{})
	h.mu.Lock()
	h.end = agent.Close
	h.mu.Unlock()
	go func() {
		defer close(exited)
		_ = h.agent.Serve(agent)
		_ = agent.Close()
	}()
	return &waitOrderProcess{Conn: client, end: agent.Close, exited: exited}, nil
}

func (h *waitOrderHost) Run(context.Context, agentrun.Command) error { return nil }

func (h *waitOrderHost) kill() {
	h.mu.Lock()
	end := h.end
	h.mu.Unlock()
	if end != nil {
		_ = end()
	}
}

type waitOrderProcess struct {
	net.Conn
	end    func() error
	exited chan struct{}
}

func (p *waitOrderProcess) Wait() error {
	<-p.exited
	return errors.New("signal: killed")
}

func (p *waitOrderProcess) End(context.Context) error {
	_ = p.end()
	<-p.exited
	return nil
}
