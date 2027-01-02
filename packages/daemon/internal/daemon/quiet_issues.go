package daemon

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/quiet"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// quietConfig is the quiet decision's config for the runtime, or false when the runtime cannot suspend an actor with
// its agents kept. An actor's hold is the runtime's SuspendHold, which reads the daemon's own-job read; the launchers
// of an actor runtime say whether an agent takes the orders of a suspend. The sandbox runtime implements no
// IssueSleeper, so a Legion v2 pod on it never sleeps.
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
		cfg.Release, cfg.Hold = rt.Launchers().Agents(), rt.SuspendHold
	case runtime.ReleaseTaker:
		cfg.Release = rt
	}
	return cfg, true
}

// quietOwe writes a wake of a quiet key into the actor's owner record in the wake's transaction, and answers whether
// the record owes a resume now (store.OweActorResume).
type quietOwe func(ctx context.Context, tx pgx.Tx, key string) (bool, error)

// quietBootRetry bounds the wait between two boot reads of the issues recorded asleep that failed: each wait is
// between half of it and all of it. It is a variable so that a test can shorten it.
var quietBootRetry = 30 * time.Second

// quietBootFailed is the log line of a boot read of the owner records that failed.
const quietBootFailed = "quiet: the boot read of the owner records failed; it is tried again, and until then a wake only writes the resume it owes into the owner record, which the boot read finds"

// startQuiet starts the quiet decision of the runtime's issues, fed by the agents' launchers and the own-job read,
// and reads what is recorded of their sleep, again after each failure until it is read or life ends. Until then the
// decision arms no timer and starts no settle: a wake is acknowledged once its transaction has written the resume
// that it owes into the owner record (issueWake), and the boot read resumes that actor. It ends with life.
func startQuiet(life context.Context, cfg quiet.Config, own *ownJobPods, runs *taskwayRuns, owe quietOwe) *quiet.Decider {
	if runs == nil {
		return nil
	}
	decider := quiet.New(cfg)
	context.AfterFunc(life, decider.Close)
	own.onChange(func(issue string, _ bool) { decider.HoldChanged(issue) })
	runs.setQuiet(decider, owe)
	go func() {
		for {
			err := decider.Boot(life)
			if err == nil || errors.Is(err, quiet.ErrClosed) {
				return
			}
			cfg.Log.Error(quietBootFailed, "error", err)
			if backoff.Sleep(life, backoff.Wait(quietBootRetry, 1)) != nil {
				return
			}
		}
	}()
	return decider
}

func (t *taskwayRuns) setQuiet(decider *quiet.Decider, owe quietOwe) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.quiet, t.quietOwe = decider, owe
}

func (t *taskwayRuns) quietDecider() (*quiet.Decider, quietOwe) {
	if t == nil {
		return nil, nil
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.quiet, t.quietOwe
}

// quietTold gives the quiet decision what an agent's launcher reported on its connection. An agent in a turn or a
// compaction, with an end of a turn, a declared wait or a report still to send, or with work outside a turn (a job
// that runs, a result that the model has not read, owed work), is busy; so is one whose launcher runs work of its
// own. The launcher reports each change of them, so the quiet period starts when the last of them ends. A run that the
// daemon did not order, or of another generation or pod than the one it ordered, holds the issue awake: no
// transition can close it. A launcher that runs no agent reports the end of its agent's run.
func (t *taskwayRuns) quietTold(token claim.Token, podUID string, connection uint64, child shimwire.LauncherChild) {
	decider, _ := t.quietDecider()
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

// issueWake writes a wake of the actor of key, an issue or the controller's claim token, into its owner record in the
// wake's transaction tx, and applies it to the quiet decision once tx commits: the record owes the resume of an actor
// that it holds suspended or in a transition, so the wake stands when the daemon stops before the resume, and the
// next daemon resumes the actor at its boot. A commit whose outcome is not known applies it too: the wake comes again
// when tx did not commit, and an actor that runs needs no resume.
func (w *workflowRuntime) issueWake(ctx context.Context, tx pgx.Tx, key string) error {
	decider, owe := w.agentRuns.quietDecider()
	if decider == nil || key == "" {
		return nil
	}
	owed := false
	if owe != nil {
		var err error
		if owed, err = owe(ctx, tx, key); err != nil {
			return err
		}
	}
	wake := func() { decider.Wake(key, owed) }
	pg.OnCommit(ctx, wake)
	pg.OnCommitOutcomeUnknown(ctx, wake)
	return nil
}
