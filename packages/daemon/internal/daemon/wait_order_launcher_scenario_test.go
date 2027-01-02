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

// TestTheWaitOrderStoryOfOneIssue follows the waits of one issue, its architect and one task worker that runs under the
// agent launcher, against a real Dispatch and a real daemon.
func TestTheWaitOrderStoryOfOneIssue(t *testing.T) {
	t.Parallel()
	s := newWaitOrderStory(t)
	t.Run("worker", s.workerPhase)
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
	s.natsURL = testnats.URL(t)
	s.github = blockersGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: s.natsURL, github: s.github})
	s.dispatchBase, s.dispatchToken = board.base, board.token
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
	o := fakeRuntime(s.rt, s.mounted)
	o.githubAPI, o.workflowTokens = s.github, &workflowTokenRecorder{}
	o.holdOutbox = w.held.holds
	o.outboxSweep = 100 * time.Millisecond
	o.outboxNow = s.clock.Now
	s.options = o
	s.cfg = cfg
	w.d = startDaemon(t, cfg, o)
	w.d.storePool()
	w.pool = openGuardedPool(t, cfg.PostgresDSN)
	recordOutboxWrites(t, w.pool)
	setDispatchStatus(t, board.base, w.issue, "todo")
	s.architect = s.readyArchitect(t)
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
	sh := dialShim(t, s.mounted.address, launch.BootToken)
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
	spawn := lastLaunch(t, s.rt, saved.Claim)
	sh := dialShim(t, s.mounted.address, spawn.BootToken)
	launcher := newWaitOrderLauncher(t, s, saved.Claim)
	launcher.start(t)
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
	testwait.Eventually(t, "the working claim of task "+s.task, func() bool {
		worker, found, err := s.mounted.store.ReadClaim(ctx, saved.Claim)
		if err != nil {
			t.Fatal(err)
		}
		return found && worker.State == supervise.StateWorking
	})
	saved.Session = session
	launcher.giveTask(t, saved)
	s.workers[s.task] = waitWorker{launch: saved, request: api.WaitRequest{ClaimToken: saved.Claim, SessionID: session, Secret: secret}}
	return waitOrderWorker{claim: saved.Claim, spawn: spawn, launch: saved, session: session, secret: secret, shim: sh, launcher: launcher}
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

func (s *waitOrderStory) daemonStore() *store.Store {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.d.st
}

func (s *waitOrderStory) restartDaemon(t *testing.T) {
	t.Helper()
	s.d.stop()
	next := startDaemonLoggingFor(s.top, t, s.cfg, s.options, quietLogger())
	next.storePool()
	s.mu.Lock()
	s.acceptedTaskWaits.d = next
	s.mu.Unlock()
}

func (s *waitOrderStory) deliveries() []acceptedWaitDelivery {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.messages)
}

func (s *waitOrderStory) dispatchHasWait(t *testing.T, id string) bool {
	t.Helper()
	snapshot, err := s.client.WorkflowSnapshot(t.Context(), s.issue)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(snapshot.TaskWaits(), func(wait report.TaskWait) bool { return wait.ID == id }) {
		return true
	}
	db := openGuardedPool(t, s.dispatchDB)
	var rows int
	if err := db.QueryRow(t.Context(), `select count(*) from workflow_task_waits where id = $1::uuid`, id).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows > 0
}

func (s *waitOrderStory) workerPhase(t *testing.T) {
	l := s.worker.launcher
	if s.worker.session == "" || s.worker.launch.Session != s.worker.session {
		t.Fatalf("the worker's session is %q and its launch names %q, want the launcher's conversation", s.worker.session, s.worker.launch.Session)
	}
	if got := l.conversation(); got != s.worker.session {
		t.Fatalf("the launcher's conversation is %q, want the registered session %q", got, s.worker.session)
	}
}

type waitOrderLauncher struct {
	story    *waitOrderStory
	token    claim.Token
	dir      string
	agent    *agentruntest.Agent
	daemon   *waitOrderLauncherDaemon
	dispatch *waitOrderLauncherDispatch
	play     atomic.Pointer[func(*agentruntest.Turn) agentruntest.Outcome]
	mu       sync.Mutex
	running  func()
	started  string
	number   uint64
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
		dispatch: &waitOrderLauncherDispatch{story: s, tries: make(map[string]int)}}
	l.dispatch.bound.Store(int64(15 * time.Second))
	l.agent = &agentruntest.Agent{ConfigDir: filepath.Join(dir, "config"), Play: func(turn *agentruntest.Turn) agentruntest.Outcome {
		if play := l.play.Load(); play != nil {
			return (*play)(turn)
		}
		return turn.Reply("Done.")
	}}
	return l
}

func (l *waitOrderLauncher) plays(play func(*agentruntest.Turn) agentruntest.Outcome) {
	l.play.Store(&play)
}

func (l *waitOrderLauncher) saved() string { return filepath.Join(l.dir, "saved") }

func (l *waitOrderLauncher) socket() string { return filepath.Join(l.dir, "agent.sock") }

func (l *waitOrderLauncher) conversation() string {
	l.daemon.mu.Lock()
	defer l.daemon.mu.Unlock()
	return l.daemon.state.Conversation
}

func (l *waitOrderLauncher) start(t *testing.T) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.running != nil {
		t.Fatal("the launcher runs already")
	}
	settings := agentrun.Settings{
		Agent: agentrun.Agent{Issue: l.story.issue, Role: string(l.token)}, Run: "g1", Conversation: l.started,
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
	go func() {
		defer close(over)
		_ = agentrun.Run(ctx, settings, program, host, l.daemon, l.dispatch)
	}()
	stopped := sync.OnceFunc(func() {
		life()
		cancel()
		host.kill()
		testwait.Receive(l.story.top, "the launcher to stop", over)
	})
	l.story.top.Cleanup(stopped)
	l.running = stopped
	testwait.Receive(t, "the launcher's agent program to run", opened)
	if l.started == "" {
		l.started = l.conversation()
	}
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

func (l *waitOrderLauncher) giveTask(t *testing.T, launch store.SavedTaskLaunch) {
	t.Helper()
	data, err := json.Marshal(launcherwire.TaskStarted{Issue: launch.Issue, TaskKey: launch.Task, Attempt: launch.Attempt, Launch: launch.Launch,
		BindingID: launch.BindingID, TeamRun: launch.TeamRun, Session: launch.Session, At: time.Now().UTC().Truncate(time.Millisecond)})
	path := filepath.Join(l.saved(), launcherwire.TaskFile)
	if err := errors.Join(err, os.WriteFile(path+".tmp", data, 0o600), os.Rename(path+".tmp", path)); err != nil {
		t.Fatal(err)
	}
}

func (l *waitOrderLauncher) saveWait(launch store.SavedTaskLaunch, key, reason string, wakeAt time.Time) (string, error) {
	body, err := json.Marshal(struct {
		Wait report.TaskWaitDeclaration `json:"task_wait"`
	}{report.TaskWaitDeclaration{TaskWaitProof: launch.TaskWaitProof(), WaitingOn: reason, WakeAt: wakeAt}})
	if err != nil {
		return "", err
	}
	l.mu.Lock()
	l.number++
	number := l.number
	l.mu.Unlock()
	data, err := json.Marshal(launcherwire.SavedWait{Key: key, Method: http.MethodPut, Path: "/api/v2/issues/" + launch.Issue + "/workflow/waits/" + key,
		Body: string(body), Issue: launch.Issue, Attempt: launch.Attempt, Launch: launch.Launch, BindingID: launch.BindingID,
		Session: launch.Session, SavedAt: time.Now().UTC().Truncate(time.Millisecond), Number: number})
	path := filepath.Join(l.saved(), key)
	if err := errors.Join(err, os.WriteFile(path+".tmp", data, 0o600), os.Rename(path+".tmp", path+launcherwire.SavedRequestSuffix)); err != nil {
		return "", err
	}
	return string(body), nil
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

func (l *waitOrderLauncher) turn(t *testing.T, text string) (string, func()) {
	t.Helper()
	request := launcherwire.TurnRequest{ID: uuid.NewString(), Conversation: l.conversation(), Message: uuid.NewString()}
	blocks, err := json.Marshal([]map[string]string{{"type": "text", "text": text}})
	if err == nil {
		err = json.Unmarshal(blocks, &request.Blocks)
	}
	if err != nil {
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
	if _, err := conn.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(testwait.DefaultSpan)); err != nil {
		t.Fatal(err)
	}
	answer, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatalf("the launcher did not answer the turn %q: %v", text, err)
	}
	decoded, err := launcherwire.DecodeTurnAnswer(answer)
	started, ok := decoded.(launcherwire.TurnStarted)
	if err != nil || !ok {
		t.Fatalf("the launcher answered the turn %q with %s (%v), want a started turn", text, answer, err)
	}
	return started.Turn, func() { _ = conn.Close() }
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
}

func (d *waitOrderLauncherDaemon) opening() <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.opened = make(chan struct{})
	return d.opened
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
	if _, err := d.story.daemonStore().SaveTurnEnd(ctx, d.token, ended, time.Now()); err != nil {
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
	defer d.mu.Unlock()
	d.state = state
	d.history = append(d.history, state)
	if d.opened != nil {
		close(d.opened)
		d.opened = nil
	}
	d.notify()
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

func (d *waitOrderLauncherDispatch) Send(ctx context.Context, key string, request launcherwire.SavedRequest) (int, string, error) {
	d.mu.Lock()
	d.tries[key]++
	life := d.life
	d.mu.Unlock()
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
			return 0, "", got.err
		}
		return got.answer.Status, string(got.answer.Body), waitOrderUndecided(got.answer)
	case <-time.After(time.Duration(d.bound.Load())):
		return 0, "", errors.New("Dispatch has not answered the wait in time")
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
