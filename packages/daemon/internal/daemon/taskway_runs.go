package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

const startTaskUnwired = "The daemon does not decide tasks of this kind yet. Ask again."

var errTurnEndsUnwired = errors.New("this daemon keeps no end of a turn yet")

// taskwayRuns answers the launcher of an agent run for the daemon. The sandbox runtime takes it when
// it is built, before any launcher connects, and the supervision gives it what it answers with as
// soon as it has it. Until then it answers as a daemon that decides nothing: the launcher waits and
// keeps what it saved.
type taskwayRuns struct {
	mu      sync.RWMutex
	agents  *taskway.Agents
	runs    *taskway.Registry
	post    func(claim.Token, supervise.Event) bool
	log     *slog.Logger
	waiting map[claim.Token]agentStateOfPod
}

// agentStateOfPod is a state the daemon could not give a machine yet, with the pod it came from.
type agentStateOfPod struct {
	podUID string
	state  taskway.AgentState
}

func newTaskwayRuns() *taskwayRuns { return &taskwayRuns{} }

func (t *taskwayRuns) serve(agents *taskway.Agents, runs *taskway.Registry, post func(claim.Token, supervise.Event) bool, log *slog.Logger) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.agents, t.runs, t.post, t.log = agents, runs, post, log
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
	t.mu.Lock()
	waiting := t.waiting
	t.waiting = nil
	t.mu.Unlock()
	for token, held := range waiting {
		t.told(token, held.podUID, held.state)
	}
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
	for _, ev := range agents.Took(token, state) {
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

// Ordered records a run the daemon is about to order, so that the claim's connection is the
// launcher's from the moment the order goes out.
func (t *taskwayRuns) Ordered(token claim.Token, run taskway.Run) {
	if _, runs, _ := t.held(); runs != nil {
		runs.Ordered(token, run)
	}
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
