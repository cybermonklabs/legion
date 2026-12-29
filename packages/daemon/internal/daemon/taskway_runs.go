package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

const startTaskUnwired = "The daemon does not decide tasks of this kind yet. Ask again."

var (
	errTurnEndsUnwired = errors.New("this daemon keeps no end of a turn yet")
	errReportsUnwired  = errors.New("this daemon sends no saved report yet")
)

// taskwayRuns answers the launcher of an agent run for the daemon. The sandbox runtime takes it when
// it is built, before any launcher connects, and the supervision gives it what it answers with as
// soon as it has it. Until then it answers as a daemon that decides nothing: the launcher waits and
// keeps what it saved.
type taskwayRuns struct {
	telling sync.Mutex

	mu       sync.RWMutex
	agents   *taskway.Agents
	runs     *taskway.Registry
	post     func(claim.Token, supervise.Event) bool
	log      *slog.Logger
	recorder taskwayRunRecorder
	reports  *savedReports
	now      func() time.Time
	waiting  map[claim.Token]agentStateOfPod
}

// agentStateOfPod is a state the daemon could not give a machine yet, with the pod it came from.
type agentStateOfPod struct {
	podUID string
	state  taskway.AgentState
}

func newTaskwayRuns() *taskwayRuns { return &taskwayRuns{} }

// taskwayRunRecorder keeps the run the daemon orders, so that the boot of a later daemon finds it.
// An order that goes on with a conversation keeps the session that opened it: the record then still
// says which session the launcher is to give back.
type taskwayRunRecorder interface {
	TaskwayRun(ctx context.Context, token claim.Token) (store.TaskwayRun, bool, error)
	RecordTaskwayRun(ctx context.Context, run store.TaskwayRun, at time.Time) error
}

func (t *taskwayRuns) serve(agents *taskway.Agents, runs *taskway.Registry, post func(claim.Token, supervise.Event) bool,
	recorder taskwayRunRecorder, now func() time.Time, log *slog.Logger,
) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.agents, t.runs, t.post, t.recorder, t.now, t.log = agents, runs, post, recorder, now, log
}

// sends gives the runs what sends a saved report, which the daemon has only once its workflow is open.
func (t *taskwayRuns) sends(reports savedReports) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reports = &reports
}

func (t *taskwayRuns) held() (*taskway.Agents, *taskway.Registry, func(claim.Token, supervise.Event) bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.agents, t.runs, t.post
}

// pumping tells again each state that came before the claims' machines were there. The daemon calls
// it once, where it begins to take events, so that a launcher that connected during the start does
// not wait for its agent's next change to be known.
func (t *taskwayRuns) pumping() {
	t.telling.Lock()
	defer t.telling.Unlock()
	t.mu.Lock()
	waiting := t.waiting
	t.waiting = nil
	t.mu.Unlock()
	for token, held := range waiting {
		t.told(token, held.podUID, held.state)
	}
}

// forget drops a state the daemon kept for the start, because a newer one has been read since.
func (t *taskwayRuns) forget(token claim.Token) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.waiting, token)
}

func (t *taskwayRuns) keep(token claim.Token, podUID string, state taskway.AgentState) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.waiting == nil {
		t.waiting = map[claim.Token]agentStateOfPod{}
	}
	t.waiting[token] = agentStateOfPod{podUID: podUID, state: state}
}

// AgentStateTold reads the agent of a run from the state its launcher sent, and gives the claim's
// machine the events a shim makes on its own connection.
func (t *taskwayRuns) AgentStateTold(token claim.Token, podUID string, connection uint64, child shimwire.LauncherChild) {
	state := taskway.AgentState{Connection: connection, Generation: child.Generation}
	if child.Agent != nil {
		state.Session, state.Conversation, state.Turn = child.Agent.Session, child.Agent.Conversation, child.Agent.Turn
	}
	if child.AgentSecrets != nil {
		state.Thumbprint, state.PodToken = child.AgentSecrets.Thumbprint, child.AgentSecrets.PodToken
	}
	t.telling.Lock()
	defer t.telling.Unlock()
	t.told(token, podUID, state)
}

// told gives the claim's machine what follows from one state, and only for the run the daemon
// ordered this way. A launcher that runs an agent program tells the daemon of each child it holds,
// and a run of the old way in such a pod has a shim that tells the daemon itself: a hello from here
// would take that claim out of its launch before its shim connects.
//
// A state that no machine takes yet is kept, and told again where the daemon begins to take events.
func (t *taskwayRuns) told(token claim.Token, podUID string, state taskway.AgentState) {
	agents, runs, post := t.held()
	if agents == nil || post == nil || runs == nil {
		t.keep(token, podUID, state)
		return
	}
	run, ordered := runs.AgentRun(token)
	if !ordered || run.Generation != state.Generation || run.PodUID != podUID {
		return
	}
	events := agents.Took(token, state)
	t.forget(token)
	for _, ev := range events {
		if post(token, ev) {
			continue
		}
		// The machine is not there yet, so nothing of this state was taken. The agent forgets it,
		// and the whole state is told again as a state the daemon never saw.
		agents.Forget(token)
		t.keep(token, podUID, state)
		return
	}
}

func (t *taskwayRuns) StartTask(context.Context, claim.Token, shimwire.LauncherStartTask) shimwire.LauncherStartTaskAnswer {
	return shimwire.LauncherStartTaskAnswer{State: shimwire.StartTaskWait, Reason: startTaskUnwired}
}

func (t *taskwayRuns) TurnEnded(context.Context, claim.Token, shimwire.LauncherTurnEnded) error {
	return errTurnEndsUnwired
}

// SendReport sends a report that the agent of a claim saved. Until the daemon can send one it says so,
// and the launcher keeps the report.
func (t *taskwayRuns) SendReport(ctx context.Context, token claim.Token, file json.RawMessage) (int, string, error) {
	t.mu.RLock()
	reports := t.reports
	t.mu.RUnlock()
	if reports == nil {
		return 0, "", errReportsUnwired
	}
	return reports.send(ctx, token, file)
}

// Ordered writes the run the daemon is about to order, first to the store, which a later daemon
// reads at its boot, and then to the registry, which this daemon reads now. A run the store does not
// take is not ordered at all: a launcher would then hold a run that no daemon of a later boot knows.
func (t *taskwayRuns) Ordered(ctx context.Context, token claim.Token, podUID string, generation uint64, conversation string) error {
	t.mu.RLock()
	runs, recorder, now := t.runs, t.recorder, t.now
	t.mu.RUnlock()
	if runs == nil || recorder == nil {
		return fmt.Errorf("record the agent run of %s: this daemon holds no agent runs yet", token)
	}
	record := store.TaskwayRun{Claim: token, Generation: generation}
	if conversation != "" {
		held, kept, err := recorder.TaskwayRun(ctx, token)
		if err != nil {
			return err
		}
		if kept && held.Conversation == conversation {
			record.Session, record.Conversation = held.Session, held.Conversation
		} else {
			record.Conversation = conversation
		}
	}
	if err := recorder.RecordTaskwayRun(ctx, record, now()); err != nil {
		return err
	}
	runs.Ordered(token, taskway.Run{Generation: generation, PodUID: podUID})
	return nil
}

// Forgot drops a claim that no longer runs this way, so that its connection is its own again.
func (t *taskwayRuns) Forgot(token claim.Token) {
	agents, runs, _ := t.held()
	if runs != nil {
		runs.Forget(token)
	}
	if agents != nil {
		agents.Forget(token)
	}
}

type taskwayRunReader interface {
	TaskwayRun(ctx context.Context, token claim.Token) (store.TaskwayRun, bool, error)
}

// restoreAgentRuns fills the registry at the daemon's start from what the store recorded, so that a
// claim whose launcher runs its agent keeps that connection across a restart of the daemon. A record
// of a run whose pod is gone is left out: the claim's next order records the run that follows it.
func restoreAgentRuns(ctx context.Context, reader taskwayRunReader, claims []supervise.Claim, cfg config.Config,
	runs *taskway.Registry,
) error {
	for _, c := range claims {
		loc := c.Locator
		if !cfg.ACPRole(c.Role) || loc == nil || loc.Runtime != runtime.RuntimeSandbox || loc.Sandbox == nil {
			continue
		}
		run, held, err := reader.TaskwayRun(ctx, c.Token)
		switch {
		case err != nil:
			return fmt.Errorf("read the recorded agent run of %s: %w", c.Token, err)
		case held:
			runs.Ordered(c.Token, taskway.Run{Generation: run.Generation, PodUID: loc.Sandbox.PodUID})
		}
	}
	return nil
}
