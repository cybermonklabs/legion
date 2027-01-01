package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/quiet"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// quietWakeRetry is how soon a wake that the quiet decision could not apply yet comes again.
const quietWakeRetry = 15 * time.Second

// quietConfig is the quiet decision's config for the runtime, or false when the runtime cannot put an issue to
// sleep with its agents kept, or cannot give its agents admission orders. An actor's hold is the runtime's
// SuspendHold, which reads the daemon's own-job read; a pod's is that read itself. An actor's fence reads its
// launchers' connections. The sandbox runtime implements no IssueSleeper, so a Legion v2 pod on it never sleeps.
func quietConfig(rt runtime.Runtime, own *ownJobPods, log *slog.Logger) (quiet.Config, bool) {
	sleeper, ok := rt.(runtime.IssueSleeper)
	if !ok {
		return quiet.Config{}, false
	}
	cfg := quiet.Config{Sleeper: sleeper, Log: log, Hold: func(issue string) string {
		if own.holds(issue) {
			return actors.HoldOwnJob
		}
		return ""
	}}
	switch rt := rt.(type) {
	case *actors.Runtime:
		cfg.Admit, cfg.Hold, cfg.Fence = rt.Launchers().Agents(), rt.SuspendHold, launcherFence(rt.Launchers().PodRuns)
	case runtime.AgentAdmitter:
		cfg.Admit = rt
	default:
		return quiet.Config{}, false
	}
	return cfg, true
}

// launcherFence names a change of an issue's agents that its launchers' connections (podRuns) show and no report
// brought yet: a launcher in the pod of the agents that runs an agent the transition did not close, or an agent whose
// launcher no longer runs it on the connection it reported on. A launch that started through a launcher shows there
// before its report.
func launcherFence(podRuns func(podUID string) map[claim.Token]launcherconn.PodRun) func(issue string, agents []quiet.Agent) string {
	return func(_ string, agents []quiet.Agent) string {
		want := map[claim.Token]quiet.Agent{}
		pods := map[string]map[claim.Token]launcherconn.PodRun{}
		for _, agent := range agents {
			want[agent.Token] = agent
			if pods[agent.PodUID] == nil {
				pods[agent.PodUID] = podRuns(agent.PodUID)
			}
		}
		for pod, runs := range pods {
			for token, run := range runs {
				if _, known := want[token]; !known && run.Generation != 0 {
					return fmt.Sprintf("the launcher of %s in %s runs generation %d, which the transition did not close", token, pod, run.Generation)
				}
			}
		}
		for _, agent := range agents {
			run, ok := pods[agent.PodUID][agent.Token]
			if !ok || run.Generation != agent.Generation || run.Connection != agent.Connection {
				return fmt.Sprintf("the launcher of %s in %s no longer runs generation %d on connection %d", agent.Token, agent.PodUID, agent.Generation, agent.Connection)
			}
		}
		return ""
	}
}

// quietBootRetry bounds the wait between two boot reads of the issues recorded asleep that failed: each wait is
// between half of it and all of it. It is a variable so that a test can shorten it.
var quietBootRetry = 30 * time.Second

// startQuiet starts the quiet decision of the runtime's issues, fed by the agents' launchers and the own-job read,
// and reads what is recorded of their sleep, again after each failure until it is read or life ends. Until then the
// decision arms no timer and keeps each wake unacknowledged. It ends with life.
func startQuiet(life context.Context, cfg quiet.Config, own *ownJobPods, runs *taskwayRuns) *quiet.Decider {
	if runs == nil {
		return nil
	}
	decider := quiet.New(cfg)
	context.AfterFunc(life, decider.Close)
	own.onChange(func(issue string, _ bool) { decider.HoldChanged(issue) })
	runs.setQuiet(decider)
	go func() {
		for {
			err := decider.Boot(life)
			if err == nil || errors.Is(err, quiet.ErrClosed) {
				return
			}
			cfg.Log.Error("quiet: the boot read of the issues recorded asleep failed; it is tried again, and no wake is acknowledged until it is read", "error", err)
			if backoff.Sleep(life, backoff.Wait(quietBootRetry, 1)) != nil {
				return
			}
		}
	}()
	return decider
}

func (t *taskwayRuns) setQuiet(decider *quiet.Decider) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.quiet = decider
}

func (t *taskwayRuns) quietDecider() *quiet.Decider {
	if t == nil {
		return nil
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.quiet
}

// quietTold gives the quiet decision what an agent's launcher reported on its connection. An agent in a turn or a
// compaction, with an end of a turn, a declared wait or a report still to send, or with work outside a turn (a job
// that runs, a result that the model has not read, owed work), is busy; so is one whose launcher runs work of its
// own. The launcher reports each change of them, so the quiet period starts when the last of them ends. A run that the
// daemon did not order, or of another generation or pod than the one it ordered, holds the issue awake: no
// transition can close it. A launcher that runs no agent reports the end of its agent's run.
func (t *taskwayRuns) quietTold(token claim.Token, podUID string, connection uint64, child shimwire.LauncherChild) {
	decider := t.quietDecider()
	if decider == nil {
		return
	}
	agent := quiet.Agent{Token: token, PodUID: podUID, Generation: child.Generation, Connection: connection}
	if child.Generation == 0 {
		decider.Gone(agent)
		return
	}
	report := quiet.Report{Agent: agent, Admits: child.Agent != nil}
	if _, runs, _ := t.held(); runs != nil {
		if run, ordered := runs.AgentRun(token); !ordered || run.Generation != child.Generation || run.PodUID != podUID {
			report.Admits = false
		}
	}
	if agent := child.Agent; agent != nil {
		report.Busy = agent.Turn != "" || agent.Compacting || agent.EndsUnsent || agent.WaitsUnsent || agent.ReportsUnsent ||
			agent.JobsRunning || agent.ResultWaiting || agent.WorkOwed || child.LauncherWork != ""
	}
	decider.Told(report)
}

// issueWake applies a wake to the quiet decision of the issue before it is acknowledged. The resume and its record
// do not join the caller's transaction: they stand when the caller's write rolls back. A wake that comes during a
// transition or before the boot read, or whose resume failed, stays unacknowledged and comes again, and no count of
// deliveries gives it up: only the stream's retention does.
func (w *workflowRuntime) issueWake(ctx context.Context, issue string) error {
	decider := w.agentRuns.quietDecider()
	if decider == nil || issue == "" {
		return nil
	}
	err := decider.Wake(pg.ForConcurrentWorker(ctx), issue)
	if err == nil {
		return nil
	}
	return &intake.RetryLater{After: quietWakeRetry, Waiting: true, Keep: true, Err: err}
}
