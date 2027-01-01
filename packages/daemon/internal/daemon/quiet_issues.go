package daemon

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/quiet"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// quietWakeRetry is how soon a wake that came during a transition comes again.
const quietWakeRetry = 15 * time.Second

// quietConfig is the quiet decision's config for the runtime, or false when the runtime cannot put an issue to
// sleep with its agents kept, or cannot give its agents admission orders. An actor's hold is the runtime's
// SuspendHold, which reads the daemon's own-job read; a pod's is that read itself. The sandbox runtime implements
// no IssueSleeper, so a Legion v2 pod on it never sleeps.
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
		cfg.Admit, cfg.Hold = rt.Launchers().Agents(), rt.SuspendHold
	case runtime.AgentAdmitter:
		cfg.Admit = rt
	default:
		return quiet.Config{}, false
	}
	return cfg, true
}

// startQuiet starts the quiet decision of the runtime's issues, fed by the agents' launchers and the own-job read,
// and reads what is recorded of their sleep. It ends with life.
func startQuiet(life context.Context, cfg quiet.Config, own *ownJobPods, runs *taskwayRuns) *quiet.Decider {
	if runs == nil {
		return nil
	}
	decider := quiet.New(cfg)
	context.AfterFunc(life, decider.Close)
	own.onChange(func(issue string, _ bool) { decider.HoldChanged(issue) })
	runs.setQuiet(decider)
	go func() {
		if err := decider.Boot(life); err != nil {
			cfg.Log.Error("quiet: the boot read of the issues recorded asleep failed; none of them is woken until it is read", "error", err)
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

// quietTold gives the quiet decision what an agent's launcher reported of the run that the daemon ordered: an agent
// in a turn or a compaction, or with an end of a turn still to send, is busy.
func (t *taskwayRuns) quietTold(token claim.Token, podUID string, child shimwire.LauncherChild) {
	decider := t.quietDecider()
	if decider == nil {
		return
	}
	if child.Generation == 0 {
		decider.Gone(token)
		return
	}
	if _, runs, _ := t.held(); runs != nil {
		if run, ordered := runs.AgentRun(token); !ordered || run.Generation != child.Generation || run.PodUID != podUID {
			return
		}
	}
	report := quiet.Report{Agent: quiet.Agent{Token: token, PodUID: podUID, Generation: child.Generation}, Admits: child.Agent != nil}
	if agent := child.Agent; agent != nil {
		report.Busy = agent.Turn != "" || agent.Compacting || agent.EndsUnsent
	}
	decider.Told(report)
}

// issueWake applies a wake to the quiet decision of the issue before it is acknowledged. A wake that comes during a
// transition stays unacknowledged and comes again.
func (w *workflowRuntime) issueWake(ctx context.Context, issue string) error {
	decider := w.agentRuns.quietDecider()
	if decider == nil || issue == "" {
		return nil
	}
	err := decider.Wake(ctx, issue)
	if errors.Is(err, quiet.ErrInTransition) {
		return &intake.RetryLater{After: quietWakeRetry, Waiting: true, Err: err}
	}
	return err
}
