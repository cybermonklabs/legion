package tmux

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var _ runtime.InPlaceRelauncher = (*Runtime)(nil)

func (r *Runtime) PrepareRelaunchStop(ctx context.Context, loc runtime.Locator, storedRole claim.Role, generation uint64, backend runtime.Backend, _ bool, attemptID string) (runtime.RelaunchStopPlan, error) {
	if _, _, err := r.paneOf(loc); err != nil {
		return runtime.RelaunchStopPlan{}, err
	}
	if err := ctx.Err(); err != nil {
		return runtime.RelaunchStopPlan{}, err
	}
	return runtime.NewRelaunchStopPlan(runtime.RelaunchStopPlanData{
		AttemptID: attemptID, Target: loc, Role: storedRole, Generation: generation, Backend: backend,
		StopGrace: r.stopGrace, TmuxServer: r.socket,
	})
}

// probeRelaunchTarget verifies the original process even after its pane disappears. A tmux kill
// that returned need not have reaped the shim yet, and a moved pane is not permission to signal it
// at its new address.
func (r *Runtime) probeRelaunchTarget(ctx context.Context, plan runtime.RelaunchStopPlan) (runtime.Observation, error) {
	data := plan.Data()
	loc := data.Target
	pane, inc, err := r.paneOf(loc)
	if err != nil {
		return runtime.Observation{}, err
	}
	obs, err := r.Probe(ctx, loc)
	if err != nil {
		return obs, err
	}
	if obs.Kind == runtime.Gone || obs.Kind == runtime.NotRecordedProcess {
		ticks, alive, err := r.startTicks(inc.pid)
		if err != nil {
			return runtime.Observation{Locator: loc, Kind: runtime.Uncertain, At: r.now()}, err
		}
		if alive && ticks == inc.ticks {
			obs.Kind = runtime.Uncertain
			obs.Detail = "the original PID/start-ticks incarnation still runs, but no longer verifies at its original pane"
		}
		return obs, nil
	}
	if obs.Kind != runtime.Alive {
		return obs, nil
	}
	res, err := r.run(ctx, tmuxArgv(data.TmuxServer, "display-message", "-p", "-t", pane, "#{window_id}"))
	if err != nil {
		return runtime.Observation{Locator: loc, Kind: runtime.Uncertain, At: r.now()}, err
	}
	if res.exitCode != 0 || strings.TrimSpace(res.stdout) != loc.Tmux.Window {
		obs.Kind = runtime.Uncertain
		obs.Detail = "the original pane no longer verifies in its recorded window"
	}
	return obs, nil
}

func (r *Runtime) ContinueRelaunchStop(ctx context.Context, plan runtime.RelaunchStopPlan, maySend bool) (runtime.RelaunchStopFinding, error) {
	unresolved := runtime.RelaunchStopFinding{Kind: runtime.RelaunchStopUnresolved}
	if err := plan.Validate(); err != nil {
		return unresolved, err
	}
	data := plan.Data()
	if data.Target.Runtime != runtime.RuntimeTmux || data.TmuxServer != r.socket {
		return unresolved, errors.New("relaunch stop targets a different private tmux server")
	}
	observe := func() (runtime.RelaunchStopFinding, error) {
		obs, err := r.probeRelaunchTarget(ctx, plan)
		finding := runtime.RelaunchStopFinding{Kind: runtime.RelaunchStopUnresolved, Observation: obs}
		if err == nil && (obs.Kind == runtime.Gone || obs.Kind == runtime.NotRecordedProcess) {
			if err := r.endServicesBefore(data.Target.Claim, data.Generation, data.StopGrace); err != nil {
				return finding, err
			}
			r.untrack(data.Target)
			finding.Kind = runtime.RelaunchStopEnded
		}
		return finding, err
	}
	finding, err := observe()
	if err != nil || finding.Kind == runtime.RelaunchStopEnded || !maySend || finding.Observation.Kind != runtime.Alive {
		return finding, err
	}
	if data.DispatchID == "" || data.DispatchSequence == 0 {
		return unresolved, errors.New("relaunch stop has no durable dispatch identity")
	}
	pane, inc, err := r.paneOf(data.Target)
	if err != nil {
		return runtime.FirstDispatchNotSent(plan, err), err
	}
	conn, connected := r.conns.Conn(data.Target.Claim)
	if process, ok := conn.(runtime.ProcessConn); connected && ok && process.Generation() == data.Generation {
		if err := conn.Shutdown(ctx); err != nil {
			return unresolved, err
		}
		if _, err := r.awaitNotRunning(ctx, pane, inc, data.StopGrace); err != nil {
			return unresolved, err
		}
		finding, err = observe()
		if err != nil || finding.Kind == runtime.RelaunchStopEnded || finding.Observation.Kind != runtime.Alive {
			return finding, err
		}
	}
	// Re-read the full target immediately before the command; a newer connection never receives
	// the old Shutdown, and a newer occupant never receives the old kill-pane.
	finding, err = observe()
	if err != nil || finding.Kind == runtime.RelaunchStopEnded || finding.Observation.Kind != runtime.Alive {
		return finding, err
	}
	res, err := r.run(ctx, killPaneArgv(data.TmuxServer, pane))
	if err != nil {
		return unresolved, err
	}
	if res.exitCode != 0 && !paneGoneStderr.MatchString(res.stderr) {
		return unresolved, fmt.Errorf("relaunch stop: kill-pane %s%s", pane, exited(res))
	}
	return observe()
}
