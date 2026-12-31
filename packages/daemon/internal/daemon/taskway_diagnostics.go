package daemon

import (
	"errors"
	"log/slog"
	"net/http"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

type taskwayDiagnostics struct {
	mu     sync.Mutex
	claims map[claim.Token]*taskwayClaimDiagnostic
}

type taskwayClaimDiagnostic struct {
	dropped    map[taskway.Run]bool
	agent      taskway.AgentState
	pod        string
	registered taskwayRegisteredSession
	mismatches map[taskwaySessionMismatch]bool
}

type taskwaySessionMismatch struct {
	generation uint64
	registered string
	reported   string
}

type taskwayRegisteredSession struct {
	generation uint64
	session    string
}

func (d *taskwayDiagnostics) of(token claim.Token) *taskwayClaimDiagnostic {
	if d.claims == nil {
		d.claims = map[claim.Token]*taskwayClaimDiagnostic{}
	}
	if d.claims[token] == nil {
		d.claims[token] = &taskwayClaimDiagnostic{dropped: map[taskway.Run]bool{}, mismatches: map[taskwaySessionMismatch]bool{}}
	}
	return d.claims[token]
}

func (d *taskwayDiagnostics) droppedState(log *slog.Logger, token claim.Token, pod string, generation uint64) {
	if log == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	held := d.of(token)
	run := taskway.Run{Generation: generation, PodUID: pod}
	if held.dropped[run] {
		return
	}
	held.dropped[run] = true
	log.Warn("taskway: dropped a state of another run", "claim", token, "generation", generation, "pod", pod)
}

func (d *taskwayDiagnostics) agentState(log *slog.Logger, token claim.Token, pod string, state taskway.AgentState) {
	d.mu.Lock()
	defer d.mu.Unlock()
	held := d.of(token)
	if held.agent.Generation > state.Generation || held.agent.Generation == state.Generation && held.agent.Connection > state.Connection {
		return
	}
	held.agent, held.pod = state, pod
	held.compare(log, token)
}

func (t *taskwayRuns) registered(c supervise.Claim) {
	_, runs, _ := t.held()
	if runs == nil || c.Session == "" {
		return
	}
	run, ordered := runs.AgentRun(c.Token)
	if !ordered || run.Generation != c.Generation {
		return
	}
	d := &t.diagnostics
	d.mu.Lock()
	defer d.mu.Unlock()
	registered := taskwayRegisteredSession{generation: c.Generation, session: c.Session}
	held := d.of(c.Token)
	if held.registered.generation > c.Generation || held.registered == registered {
		return
	}
	held.registered = registered
	held.compare(t.logger(), c.Token)
	t.wakeTask(c.Token)
}

func (d *taskwayClaimDiagnostic) compare(log *slog.Logger, token claim.Token) {
	a, c := d.agent, d.registered
	if log == nil || a.Generation != c.generation || a.Session == "" || c.session == "" || a.Session == c.session {
		return
	}
	key := taskwaySessionMismatch{generation: a.Generation, registered: c.session, reported: a.Session}
	if d.mismatches[key] {
		return
	}
	d.mismatches[key] = true
	log.Warn("taskway: the agent session differs from its registration", "claim", token, "generation", a.Generation,
		"pod", d.pod, "registered", c.session, "reported", a.Session)
}

func (d *taskwayDiagnostics) forgot(token claim.Token) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.claims, token)
}

func dispatchForbidden(err error) bool {
	var refused *dispatch.Error
	return errors.As(err, &refused) && refused.Status == http.StatusForbidden
}
