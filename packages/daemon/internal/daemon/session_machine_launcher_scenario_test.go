package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/claudecode"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// sessionLauncherTries is how many new tries the launchers of these tests make after a model error.
const sessionLauncherTries = 2

// launcherDaemon carries a launcher's ends of turns to the daemon's taskway runs, as the launcher's
// connection does, while the daemon is reachable.
type launcherDaemon struct {
	runs       *taskwayRuns
	token      claim.Token
	pod        string
	generation uint64

	mu     sync.Mutex
	away   bool
	ends   []journal.End
	turns  []string
	idle   bool
	opened chan struct{}
	once   sync.Once
}

func newLauncherDaemon(runs *taskwayRuns, token claim.Token, pod string, generation uint64) *launcherDaemon {
	return &launcherDaemon{runs: runs, token: token, pod: pod, generation: generation, opened: make(chan struct{})}
}

func (d *launcherDaemon) TurnEnded(ctx context.Context, end journal.End) error {
	d.mu.Lock()
	away := d.away
	d.mu.Unlock()
	if away {
		return errors.New("the daemon is out of reach")
	}
	line := shimwire.LauncherTurnEnd{Turn: end.Turn, Number: end.Number, Reason: end.Reason, At: end.At, Saved: end.Saved,
		Model: end.Model, CostUSD: end.CostUSD, Compaction: end.Compaction, Unasked: !end.Work()}
	if end.Reason == launcherwire.EndReasonFailed {
		line.Error = &shimwire.LauncherTurnError{Code: end.Error.Code, Message: end.Error.Message, Retryable: end.Error.Retryable, RetryAt: end.Error.RetryAt}
		line.NextTry, line.LastTry = end.NextTry, end.LastTry
	}
	frame := shimwire.LauncherTurnEnded{ID: uuid.NewString(), Generation: d.generation, Session: end.Conversation, End: line}
	if err := frame.Validate(); err != nil {
		return err
	}
	if err := d.runs.TurnEnded(ctx, d.token, d.pod, frame); err != nil {
		return err
	}
	d.mu.Lock()
	d.ends = append(d.ends, end)
	d.mu.Unlock()
	return nil
}

func (d *launcherDaemon) Opened(agentrun.Orders) {}

func (d *launcherDaemon) Changed(state agentrun.State) {
	d.mu.Lock()
	if state.Turn != "" && (len(d.turns) == 0 || d.turns[len(d.turns)-1] != state.Turn) {
		d.turns = append(d.turns, state.Turn)
	}
	d.idle = state.Turn == ""
	d.mu.Unlock()
	if state.Conversation != "" {
		d.once.Do(func() { close(d.opened) })
	}
}

func (d *launcherDaemon) reach(reachable bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.away = !reachable
}

// settled says that the launcher began n turns and is in none now.
func (d *launcherDaemon) settled(n int) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.turns) >= n && d.idle
}

func (d *launcherDaemon) got() []journal.End {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.ends)
}

func (d *launcherDaemon) begun() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.turns)
}

// savedRequestsDispatch answers each saved request of a launcher as Dispatch does, and keeps what it got.
type savedRequestsDispatch struct {
	mu   sync.Mutex
	sent map[string]launcherwire.SavedRequest
	keys []string
}

func (d *savedRequestsDispatch) Send(_ context.Context, key string, request launcherwire.SavedRequest) (int, string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sent == nil {
		d.sent = map[string]launcherwire.SavedRequest{}
	}
	d.sent[key] = request
	d.keys = append(d.keys, key)
	if _, wait := request.(launcherwire.SavedWait); wait {
		return 200, `{"task_wait":{}}`, nil
	}
	return 200, `{"id": "r1", "status": "applied"}`, nil
}

func (d *savedRequestsDispatch) request(key string) (launcherwire.SavedRequest, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sent[key], len(d.keys)
}

// sessionLauncher runs the real agent runner of one role, one launcher after another, on one journal
// and one directory of saved requests, with a program that the test plays.
type sessionLauncher struct {
	t        *testing.T
	dir      string
	agent    *agentruntest.Agent
	settings agentrun.Settings
	runs     int
	stop     context.CancelFunc
	over     chan struct{}
	returned chan error
	host     *sessionHost
}

func newSessionLauncher(t *testing.T, token claim.Token) *sessionLauncher {
	t.Helper()
	conversation := uuid.NewString()
	dir := testtmp.Dir(t, "agent.sock")
	for _, name := range []string{"config", "work", "saved"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "role.md"), []byte("You do the task."), 0o600); err != nil {
		t.Fatal(err)
	}
	agent := &agentruntest.Agent{ConfigDir: filepath.Join(dir, "config")}
	agent.Put(conversation, "The task begins.")
	return &sessionLauncher{t: t, dir: dir, agent: agent, settings: agentrun.Settings{
		Agent: agentrun.Agent{Issue: custodyTestIssue, Role: string(token)}, Conversation: conversation,
		Directory: filepath.Join(dir, "work"), Environment: []string{"PATH=/usr/bin"},
		SkillInstaller: "/opt/legion/bin/activate-role", RoleType: "implementer", NewTries: sessionLauncherTries,
		Socket: filepath.Join(dir, "agent.sock"), Clients: filepath.Join(dir, "acp.sock"),
		Journal: filepath.Join(dir, "journal"), Saved: filepath.Join(dir, "saved"), Log: quietLogger(),
	}}
}

// launch starts a launcher of its own run, as a launcher that starts again does.
func (l *sessionLauncher) launch(daemon *launcherDaemon, to agentrun.Dispatch) {
	l.t.Helper()
	program, err := claudecode.Prepare(claudecode.Settings{
		Adapter: []string{"claude-agent-acp"}, Claude: "/usr/bin/claude", Directory: l.settings.Directory,
		Environment: l.settings.Environment, ConfigDir: l.agent.ConfigDir, Temporary: l.dir,
		Socket: l.settings.Socket, RoleText: filepath.Join(l.dir, "role.md"),
	})
	if err != nil {
		l.t.Fatal(err)
	}
	l.runs++
	l.settings.Run = "g" + strconv.Itoa(l.runs)
	l.host = &sessionHost{agent: l.agent}
	ctx, stop := context.WithCancel(context.Background())
	over, returned, settings, host := make(chan struct{}), make(chan error, 1), l.settings, l.host
	l.stop, l.over, l.returned = stop, over, returned
	go func() {
		defer close(over)
		returned <- agentrun.Run(ctx, settings, program, host, daemon, to)
	}()
	l.t.Cleanup(func() {
		stop()
		<-over
	})
}

// opens waits until the launcher opened its conversation.
func (l *sessionLauncher) opens(daemon *launcherDaemon) {
	l.t.Helper()
	select {
	case <-daemon.opened:
	case err := <-l.returned:
		l.t.Fatalf("the runner of launcher %s returned %v before it opened its conversation", l.settings.Run, err)
	case <-time.After(taskCutoverObservation):
		l.t.Fatalf("launcher %s did not open its conversation", l.settings.Run)
	}
}

// end ends the launcher and waits until its runner returned.
func (l *sessionLauncher) end() {
	l.t.Helper()
	l.stop()
	testwait.Receive(l.t, "the runner of launcher "+l.settings.Run+" to return", l.over)
}

// ask sends the agent a message on the launcher's socket, as a plugin does.
func (l *sessionLauncher) ask(text string) {
	l.t.Helper()
	var conn net.Conn
	testwait.Eventually(l.t, "the socket of launcher "+l.settings.Run+" to take a message", func() bool {
		var err error
		conn, err = net.Dial("unix", l.settings.Socket)
		return err == nil
	})
	line, err := json.Marshal(launcherwire.TurnRequest{ID: uuid.NewString(), Conversation: l.settings.Conversation,
		Message: uuid.NewString(), Blocks: []acp.ContentBlock{acp.TextBlock(text)}})
	if err != nil {
		l.t.Fatal(err)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		l.t.Fatal(err)
	}
	go func() {
		defer conn.Close()
		lines := bufio.NewScanner(conn)
		for lines.Scan() {
		}
	}()
}

func (l *sessionLauncher) prompts() int { return len(l.agent.Prompts()) }

// holds writes the task launch that the agent holds to the launcher's directory of saved requests, as the
// command that starts the task does.
func (l *sessionLauncher) holds(launch store.SavedTaskLaunch) {
	l.t.Helper()
	data, err := json.Marshal(launcherwire.TaskStarted{Issue: launch.Issue, TaskKey: launch.Task, Attempt: launch.Attempt,
		Launch: launch.Launch, BindingID: launch.BindingID, TeamRun: uuid.NewString(), Session: l.settings.Conversation,
		At: time.Now().UTC().Truncate(time.Millisecond)})
	path := filepath.Join(l.settings.Saved, launcherwire.TaskFile)
	if err := errors.Join(err, os.WriteFile(path+".tmp", data, 0o600), os.Rename(path+".tmp", path)); err != nil {
		l.t.Fatal(err)
	}
}

// save writes a request to the launcher's directory of saved requests, as the agent's tool does.
func (l *sessionLauncher) save(request launcherwire.SavedRequest) string {
	l.t.Helper()
	key := uuid.NewString()
	switch saved := request.(type) {
	case launcherwire.SavedReport:
		saved.Key, saved.Number = key, 1
		request = saved
	case launcherwire.SavedWait:
		saved.Key, saved.Number = key, 1
		request = saved
	}
	data, err := json.Marshal(request)
	if err != nil {
		l.t.Fatal(err)
	}
	path := filepath.Join(l.settings.Saved, key+launcherwire.SavedRequestSuffix)
	if err := errors.Join(os.WriteFile(path+".tmp", data, 0o600), os.Rename(path+".tmp", path)); err != nil {
		l.t.Fatal(err)
	}
	return key
}

// sessionHost starts the played program on a pipe for each start of the runner, and counts the starts.
type sessionHost struct {
	agent   *agentruntest.Agent
	mu      sync.Mutex
	started int
	end     func() error
}

func (h *sessionHost) Start(context.Context, agentrun.Command) (agentrun.Process, error) {
	client, agent := net.Pipe()
	exited := make(chan struct{})
	h.mu.Lock()
	h.started++
	h.end = agent.Close
	h.mu.Unlock()
	go func() {
		defer close(exited)
		_ = h.agent.Serve(agent)
		_ = agent.Close()
	}()
	return &sessionProcess{Conn: client, exited: exited, end: agent.Close}, nil
}

func (h *sessionHost) Run(context.Context, agentrun.Command) error { return nil }

func (h *sessionHost) starts() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.started
}

func (h *sessionHost) endProgram() {
	h.mu.Lock()
	end := h.end
	h.mu.Unlock()
	_ = end()
}

type sessionProcess struct {
	net.Conn
	exited chan struct{}
	end    func() error
}

func (p *sessionProcess) Wait() error {
	<-p.exited
	return errors.New("signal: killed")
}

func (p *sessionProcess) End(context.Context) error {
	_ = p.end()
	<-p.exited
	return nil
}

func overloadedTurns(turn *agentruntest.Turn) agentruntest.Outcome {
	turn.Show()
	return agentruntest.Overloaded()
}

func (r *lastTryRig) savedEnds(session string) []shimwire.LauncherTurnEnd {
	r.t.Helper()
	return r.savedEndsOf(r.launch.Claim, session)
}

func (r *lastTryRig) savedEndsOf(token claim.Token, session string) []shimwire.LauncherTurnEnd {
	r.t.Helper()
	rows, err := r.st.Pool().Query(r.t.Context(), `select record from taskway_turn_ends where claim_token = $1 and session = $2 order by number`,
		string(token), session)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var ends []shimwire.LauncherTurnEnd
	for rows.Next() {
		var record []byte
		if err := rows.Scan(&record); err != nil {
			r.t.Fatal(err)
		}
		var end shimwire.LauncherTurnEnd
		if err := json.Unmarshal(record, &end); err != nil {
			r.t.Fatalf("decode the saved end %s: %v", record, err)
		}
		ends = append(ends, end)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return ends
}

// TestAConvertedWorkersNewTriesKeepTheirCountAcrossLauncherRestartsAndReachTheDaemonAndItsArchitect
// runs the real agent runners of a converted worker, which holds a task launch, and of its issue's
// architect against the daemon's taskway runs. Every turn fails with a model error. Each launcher starts
// again before each new try, and the daemon is out of reach for the first two. Each journal keeps the
// count of failed tries across the restarts: each wait is longer than the one before, the daemon saves
// each end once contact is back, and the third failure is the last try. The worker then ends exhausted,
// its process stops and its architect gets a worker-died notice. The architect keeps its process and
// its state, is never exhausted, and starts its next try on its next message.
func TestAConvertedWorkersNewTriesKeepTheirCountAcrossLauncherRestartsAndReachTheDaemonAndItsArchitect(t *testing.T) {
	r := newLastTryRig(t)
	ctx := t.Context()
	worker := r.stored()
	to := &savedRequestsDispatch{}
	workerDaemon := newLauncherDaemon(r.runs, r.launch.Claim, lastTryPod, r.launch.ProcessGeneration)
	workerLauncher := newSessionLauncher(t, r.launch.Claim)
	workerLauncher.agent.Play = overloadedTurns

	architect := mustClaimToken(t, custodyTestIssue, claim.RoleArchitect)
	const architectGeneration = 7
	architectPod := "pod-uid-" + string(architect)
	architectLauncher := newSessionLauncher(t, architect)
	var recovered atomic.Bool
	architectLauncher.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		if recovered.Load() {
			turn.Show()
			return agentruntest.Outcome{}
		}
		return overloadedTurns(turn)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the tree of %s for its architect: %v", custodyTestIssue, err)
	}
	m, _, err := createPinnedForTest(t, r.rig.sup, ctx, supervise.Claim{Token: architect, Project: r.rig.project, Tree: custodyTestIssue,
		Issue: custodyTestIssue, Role: claim.RoleArchitect, Session: architectLauncher.settings.Conversation, Generation: architectGeneration,
		State: supervise.StateReady, Locator: agentPodLocator(architect, architectGeneration)})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.runs.Ordered(ctx, architect, architectPod, architectGeneration, architectLauncher.settings.Conversation); err != nil {
		t.Fatal(err)
	}
	architectDaemon := newLauncherDaemon(r.runs, architect, architectPod, architectGeneration)

	type role struct {
		name     string
		token    claim.Token
		daemon   *launcherDaemon
		launcher *sessionLauncher
	}
	roles := []role{{"worker", r.launch.Claim, workerDaemon, workerLauncher}, {"architect", architect, architectDaemon, architectLauncher}}
	for _, it := range roles {
		it.daemon.reach(false)
		it.launcher.launch(it.daemon, to)
		it.launcher.opens(it.daemon)
		it.launcher.ask("Do your part of the issue.")
	}
	for try := 1; try <= sessionLauncherTries; try++ {
		for _, it := range roles {
			testwait.Eventually(t, "failed try "+strconv.Itoa(try)+" of the "+it.name, func() bool { return it.launcher.prompts() >= try })
			testwait.Eventually(t, "the "+it.name+"'s launcher to end failed try "+strconv.Itoa(try), func() bool { return it.daemon.settled(try) })
			if got := r.savedEndsOf(it.token, it.launcher.settings.Conversation); len(got) != 0 {
				t.Fatalf("the daemon saved the ends %+v of the %s while it was out of reach", got, it.name)
			}
			it.launcher.end()
			if try == sessionLauncherTries {
				it.daemon.reach(true)
			}
			it.launcher.launch(it.daemon, to)
		}
	}
	for _, it := range roles {
		session := it.launcher.settings.Conversation
		testwait.Eventually(t, "the daemon to save the end of each failed try of the "+it.name, func() bool {
			return len(r.savedEndsOf(it.token, session)) >= 1+sessionLauncherTries
		})
		ends := r.savedEndsOf(it.token, session)
		last := ends[len(ends)-1]
		if len(ends) != 1+sessionLauncherTries || !last.LastTry || !last.NextTry.IsZero() {
			t.Fatalf("the daemon saved the ends %+v of the %s, want %d failed tries whose last is the last try: the count of failed tries started over",
				ends, it.name, 1+sessionLauncherTries)
		}
		var waits []time.Duration
		for i, end := range ends {
			if end.Reason != launcherwire.EndReasonFailed || end.Error == nil || end.Error.Code != "529" || end.Number != uint64(i+1) {
				t.Fatalf("saved end %d of the %s is %+v, want failed try %d with the model's code 529", i+1, it.name, end, i+1)
			}
			if i < len(ends)-1 {
				waits = append(waits, end.NextTry.Sub(end.At))
			}
		}
		for i, wait := range waits {
			if wait <= 0 || i > 0 && wait <= waits[i-1] {
				t.Fatalf("the waits before the new tries of the %s were %v, want each longer than the one before: the count of failed tries started over", it.name, waits)
			}
		}
		if got := it.launcher.prompts(); got != 1+sessionLauncherTries {
			t.Fatalf("the %s's program got %d prompts over %d launchers, want %d", it.name, got, it.launcher.runs, 1+sessionLauncherTries)
		}
		t.Logf("the %s failed %d tries over %d launchers, with the waits %v", it.name, len(ends), it.launcher.runs, waits)
	}

	r.reconcile("look at the task after the last try")
	for until := time.Now().Add(taskCutoverObservation); r.stored().State != supervise.StateExhausted && time.Now().Before(until); {
		time.Sleep(20 * time.Millisecond)
	}
	if c := r.stored(); c.State != supervise.StateExhausted || c.FailureCause != supervise.CauseProviderError || c.Generation != worker.Generation {
		t.Fatalf("the worker is %s with the cause %q at generation %d after the last try, want %s with %q at %d",
			c.State, c.FailureCause, c.Generation, supervise.StateExhausted, supervise.CauseProviderError, worker.Generation)
	}
	stops := r.rig.rt.CallsOf("Stop")
	if len(stops) != 1 || stops[0].Locator.Claim != r.launch.Claim {
		t.Fatalf("the runtime stopped %+v when the worker's new tries ran out, want the worker's process alone", stops)
	}
	if died := r.workerDied(); len(died) != 1 || died[0].Role != worker.Role || died[0].Failure == nil ||
		died[0].Failure.Cause != string(supervise.CauseProviderError) {
		t.Fatalf("the architect has the worker-died notices %+v, want one of the %s with the cause %q", died, worker.Role, supervise.CauseProviderError)
	}
	if c := m.Claim(); c.State == supervise.StateExhausted || c.FailureCause != "" || c.Locator == nil || c.Generation != architectGeneration {
		t.Fatalf("the architect is %s with the cause %q after its last try, want it on its process of generation %d and never exhausted",
			c.State, c.FailureCause, architectGeneration)
	}
	recovered.Store(true)
	architectLauncher.ask("The worker is gone; plan again.")
	testwait.Eventually(t, "the architect's next try", func() bool { return architectLauncher.prompts() > 1+sessionLauncherTries })
	turns := architectDaemon.begun()
	r.runs.AgentStateTold(architect, architectPod, 1, shimwire.LauncherChild{Generation: architectGeneration, PID: 42,
		Agent: &shimwire.LauncherAgent{Session: architectLauncher.settings.Conversation, Conversation: architectLauncher.settings.Conversation, Turn: turns[len(turns)-1]}})
	wantMachineState(t, r.rig.sup, m, supervise.StateWorking, "the architect's next try after its last one")
}

// TestANewTryThatSavedOnlyAReportOrOnlyAWaitIsNotRepeatedAndTheDaemonReplacesTheProgram runs the real
// agent runner of a converted worker in two trials. In each the first turn fails with a model error,
// and the new try saves only a report or only a wait for the worker's task launch before its own model
// error, while the daemon is out of reach. Contact comes back and the launcher starts again on the saved
// request, which still names the worker's launch. The daemon saves the end of that same turn with that
// key and no new try, the program gets no third turn, and Dispatch gets a saved report once by its key
// with the launch it names. Then the program ends by
// itself: the runner returns and leaves the replacement to the daemon, which launches the claim again.
func TestANewTryThatSavedOnlyAReportOrOnlyAWaitIsNotRepeatedAndTheDaemonReplacesTheProgram(t *testing.T) {
	for _, trial := range []struct {
		name  string
		saved func(savedLaunch) launcherwire.SavedRequest
	}{
		{"only a report", func(l savedLaunch) launcherwire.SavedRequest {
			return launcherwire.SavedReport{Method: "PUT", Path: "/api/v2/issues/" + l.issue + "/runs/" + l.attempt + "/reports", Body: "{}",
				Issue: l.issue, Attempt: l.attempt, Launch: l.number, BindingID: l.binding, Session: l.session, SavedAt: time.Now().UTC().Truncate(time.Millisecond)}
		}},
		{"only a wait", func(l savedLaunch) launcherwire.SavedRequest {
			return launcherwire.SavedWait{Body: `{"task_wait":{"waiting_on":"CI","wake_at":"` + time.Now().Add(7*24*time.Hour).UTC().Format(time.RFC3339Nano) + `"}}`,
				Issue: l.issue, Attempt: l.attempt, Launch: l.number, BindingID: l.binding, Session: l.session, SavedAt: time.Now().UTC().Truncate(time.Millisecond)}
		}},
	} {
		t.Run(trial.name, func(t *testing.T) {
			t.Parallel()
			r := newLastTryRig(t)
			launcher := newSessionLauncher(t, r.launch.Claim)
			session := launcher.settings.Conversation
			named := savedLaunch{issue: r.launch.Issue, attempt: r.launch.Attempt, number: r.launch.Launch, binding: r.launch.BindingID, session: session}
			to := &savedRequestsDispatch{}
			daemon := newLauncherDaemon(r.runs, r.launch.Claim, lastTryPod, r.launch.ProcessGeneration)
			launcher.holds(r.launch)
			var key string
			var mu sync.Mutex
			tries := 0
			launcher.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Show()
				mu.Lock()
				defer mu.Unlock()
				if tries++; tries == 2 {
					daemon.reach(false)
					key = launcher.save(trial.saved(named))
				}
				return agentruntest.Overloaded()
			}
			launcher.launch(daemon, to)
			launcher.opens(daemon)
			launcher.ask("Do the task.")
			testwait.Eventually(t, "the new try that saves "+trial.name, func() bool { return launcher.prompts() >= 2 })
			testwait.Eventually(t, "the launcher to end the new try", func() bool { return daemon.settled(2) })
			turns := daemon.begun()
			mu.Lock()
			saved := key
			mu.Unlock()
			launcher.end()
			daemon.reach(true)
			data, err := os.ReadFile(filepath.Join(launcher.settings.Saved, saved+launcherwire.SavedRequestSuffix))
			if err != nil {
				t.Fatalf("read the saved request %s that the restarted launcher finds: %v", saved, err)
			}
			request, err := launcherwire.DecodeSavedRequest(data)
			if err != nil {
				t.Fatal(err)
			}
			if got := savedLaunchOf(request); got != named {
				t.Fatalf("the saved request %s that the restarted launcher finds names %+v, want the launch %+v", saved, got, named)
			}
			launcher.launch(daemon, to)
			time.Sleep(journalRetryWait(sessionLauncherTries) + time.Second)
			if got := launcher.prompts(); got != 2 {
				t.Fatalf("the program got %d prompts, want 2: the launcher repeated the turn that saved %s", got, trial.name)
			}
			testwait.Eventually(t, "the daemon to save the end of the new try", func() bool { return len(r.savedEnds(session)) >= 2 })
			ends := r.savedEnds(session)
			second := ends[1]
			if len(ends) != 2 || second.Reason != launcherwire.EndReasonFailed || !second.NextTry.IsZero() || second.LastTry ||
				!slices.Equal(second.Saved, []string{saved}) {
				t.Fatalf("the daemon saved the ends %+v, want the new try's failure with %s saved and no new try", ends, saved)
			}
			if len(turns) < 2 || second.Turn != turns[1] {
				t.Fatalf("the daemon saved the end of turn %s, want turn %s, which the launcher began for the new try (turns %v)", second.Turn, turns[1], turns)
			}
			if _, report := request.(launcherwire.SavedReport); report {
				testwait.Eventually(t, "Dispatch to get "+saved, func() bool {
					request, _ := to.request(saved)
					return request != nil
				})
				sent, sends := to.request(saved)
				if got := savedLaunchOf(sent); got != named || sends != 1 {
					t.Fatalf("Dispatch got %+v for %s after %d sends, want the launch %+v once", sent, saved, sends, named)
				}
			}

			starts := len(r.rig.rt.CallsOf("Spawn")) + len(r.rig.rt.CallsOf("Resume"))
			launcher.host.endProgram()
			select {
			case err := <-launcher.returned:
				if !errors.Is(err, agentrun.ErrProgramEnded) {
					t.Fatalf("the runner returned %v after the program ended by itself, want ErrProgramEnded", err)
				}
			case <-time.After(taskCutoverObservation):
				t.Fatalf("the runner did not return after the program ended by itself, want ErrProgramEnded: the launcher started the program %d times in its run", launcher.host.starts())
			}
			if got := launcher.host.starts(); got != 1 {
				t.Fatalf("the launcher started the program %d times in its run, want once, want ErrProgramEnded: the replacement is the daemon's", got)
			}
			if got := len(r.rig.rt.CallsOf("Spawn")) + len(r.rig.rt.CallsOf("Resume")); got != starts {
				t.Fatalf("the runtime started %d processes before the daemon saw the end, want none", got-starts)
			}
			m, unpin, found, err := r.rig.sup.MachineOf(t.Context(), r.launch.Claim)
			if err != nil || !found {
				t.Fatalf("load the worker's machine: found=%t err=%v", found, err)
			}
			t.Cleanup(unpin)
			gone := runtime.Observation{Locator: *r.launch.ProcessLocator, Kind: runtime.Gone, At: time.Now()}
			r.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			if err := m.Handle(t.Context(), supervise.RuntimeObservation{Observation: gone}); err != nil {
				t.Fatal(err)
			}
			r.reconcile("look at the task after the program ended")
			testwait.Eventually(t, "the daemon to launch the claim again", func() bool {
				return len(r.rig.rt.CallsOf("Spawn"))+len(r.rig.rt.CallsOf("Resume")) > starts
			})
		})
	}
}

type savedLaunch struct {
	issue, attempt, binding, session string
	number                           uint64
}

func journalRetryWait(failures int) time.Duration { return 5 * time.Second << max(failures-1, 0) }

func savedLaunchOf(request launcherwire.SavedRequest) savedLaunch {
	switch request := request.(type) {
	case launcherwire.SavedReport:
		return savedLaunch{issue: request.Issue, attempt: request.Attempt, number: request.Launch, binding: request.BindingID, session: request.Session}
	case launcherwire.SavedWait:
		return savedLaunch{issue: request.Issue, attempt: request.Attempt, number: request.Launch, binding: request.BindingID, session: request.Session}
	}
	return savedLaunch{}
}
