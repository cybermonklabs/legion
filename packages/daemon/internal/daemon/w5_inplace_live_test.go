//go:build e2e

// The rig's pods (podRuntime, w5_rig_live_test.go) as a runtime whose processes are started
// through a launcher of their own in a shared pod, the Sandbox runtime's shape
// (runtime.InPlaceRelauncher, runtime/sandbox's inplace_relaunch.go): the seam check w5 of this
// change's verification names for the sixth claim's three runs and for the controller whose
// launcher is not connected. A claim's launcher is connected unless a step has the rig report
// otherwise (podRuntime.setLauncher):
//
//   - not connected: the stop is refused before anything is stopped, as the Sandbox runtime
//     refuses it, unless the relaunch may replace the pod (the daemon's own of its controller),
//     whose stop then proposes the pod's suspension, which ends the pod, and whose next launch
//     runs in a new one;
//   - replaces the pod: the stop is refused before anything is stopped;
//   - outlives the stop: the stop is answered and the process runs on, so the finding is
//     runtime.RelaunchStopOutlived with runtime.ErrProcessOutlivedStop.
//
// Every call is recorded with whether the claim's process still ran when it was answered. This
// file names the head's own runtime symbols, so the negative control, which builds over the base,
// leaves it out; at the base podRuntime implements no InPlaceRelauncher, as the base's tmux
// runtime does not.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var _ runtime.InPlaceRelauncher = (*podRuntime)(nil)

// The calls podRelaunchCall records: the preflight, a stop the daemon allowed to be sent, and an
// observation of the original process with no send.
const (
	w5PrepareCall = "PrepareRelaunchStop"
	w5StopCall    = "StopForRelaunch"
	w5ObserveCall = "ObserveRelaunchStop"
)

// PrepareRelaunchStop freezes the stop of loc's process, refusing it as the Sandbox runtime's
// preflight refuses it for the launcher state the rig reports: nothing refuses a relaunch that may
// replace the pod. It stops nothing.
func (p *podRuntime) PrepareRelaunchStop(_ context.Context, loc runtime.Locator, storedRole claim.Role, generation uint64, backend runtime.Backend, mayReplacePod bool, attemptID string) (runtime.RelaunchStopPlan, error) {
	state := p.launcherOf(loc.Claim)
	var plan runtime.RelaunchStopPlan
	var err error
	switch {
	case loc.Sandbox == nil:
		err = fmt.Errorf("relaunch %s: the rig minted no pod locator %s", loc.Claim, loc.Label())
	case !mayReplacePod && state == w5LauncherNotConnected:
		err = fmt.Errorf("relaunch %s: no launcher of it in pod %s: %w", loc.Claim, podUIDOf(loc), runtime.ErrLauncherNotConnected)
	case !mayReplacePod && state == w5LauncherReplacesPod:
		err = fmt.Errorf("relaunch %s: the rig reports that its launch needs a new pod: %w", loc.Claim, runtime.ErrRelaunchReplacesPod)
	default:
		plan, err = runtime.NewRelaunchStopPlan(runtime.RelaunchStopPlanData{
			AttemptID: attemptID, Target: loc, Role: storedRole, Generation: generation, Backend: backend,
			StopGrace: localStopGrace, RequestWait: 3 * localStopGrace, SandboxUID: loc.Sandbox.PodUID,
			LauncherID:   "rig-launcher-" + loc.Sandbox.PodUID,
			LauncherStop: shimwire.LauncherStop{ID: "reach-" + attemptID, Generation: generation, GraceMs: int(localStopGrace / time.Millisecond)},
			MayReplacePod: mayReplacePod,
		})
	}
	p.noteRelaunch(podRelaunchCall{at: time.Now(), call: w5PrepareCall, claim: loc.Claim, mayReplacePod: mayReplacePod,
		launcher: state, answer: answerOf(err), running: p.runs(loc)})
	return plan, err
}

// ContinueRelaunchStop reads the original process and, where the daemon allows a send, stops it
// through its launcher (the local runtime's Suspend), proposes the controller's pod suspension
// where its launcher is not connected and then ends its pod, refuses a send through a launcher
// that is not connected before writing anything, and answers a stop the process outlives with
// runtime.ErrProcessOutlivedStop, leaving the process running. A stop that ends the process runs
// what the run left for it (podRuntime.liftOnStop).
func (p *podRuntime) ContinueRelaunchStop(ctx context.Context, plan runtime.RelaunchStopPlan, maySend bool) (runtime.RelaunchStopFinding, error) {
	data := plan.Data()
	target := data.Target
	state := p.launcherOf(target.Claim)
	finding, err := p.relaunchFinding(ctx, target)
	if err != nil || finding.Kind == runtime.RelaunchStopEnded || !maySend {
		p.noteRelaunch(podRelaunchCall{at: time.Now(), call: w5ObserveCall, claim: target.Claim, mayReplacePod: data.MayReplacePod,
			launcher: state, answer: findingAnswer(finding, err), running: p.runs(target)})
		return finding, err
	}
	switch {
	case data.PodSuspension:
		if err = p.localRuntime.Suspend(ctx, p.local(target)); err == nil {
			p.replacePod(p.podOf(target.Claim))
			p.setLauncher(target.Claim, "")
			finding, err = p.relaunchFinding(ctx, target)
		}
	case state == w5LauncherNotConnected && data.MayReplacePod:
		var next runtime.RelaunchStopPlan
		if next, err = plan.WithPodSuspension(); err == nil {
			finding = runtime.RelaunchStopFinding{Kind: runtime.RelaunchStopNeedsPodSuspension, NextPlan: &next}
		}
	case state == w5LauncherNotConnected:
		err = fmt.Errorf("stop %s for its relaunch: no launcher of it in pod %s: %w", target.Claim, podUIDOf(target), runtime.ErrLauncherNotConnected)
		finding = runtime.FirstDispatchNotSent(plan, err)
	case state == w5LauncherOutlivesStop:
		finding.Kind = runtime.RelaunchStopOutlived
		err = fmt.Errorf("stop %s for its relaunch: the rig's launcher answered the stop and the process still runs: %w", target.Claim, runtime.ErrProcessOutlivedStop)
	default:
		if err = p.localRuntime.Suspend(ctx, p.local(target)); err == nil {
			finding, err = p.relaunchFinding(ctx, target)
		}
	}
	p.noteRelaunch(podRelaunchCall{at: time.Now(), call: w5StopCall, claim: target.Claim, mayReplacePod: data.MayReplacePod,
		launcher: state, answer: findingAnswer(finding, err), running: p.runs(target)})
	if err == nil && finding.Kind == runtime.RelaunchStopEnded {
		p.stopped(target.Claim)
	}
	return finding, err
}

// relaunchFinding is what the rig's runtime can say of the original process now: ended, with the
// observation bound to the pod locator the daemon recorded, or unresolved.
func (p *podRuntime) relaunchFinding(ctx context.Context, target runtime.Locator) (runtime.RelaunchStopFinding, error) {
	o, err := p.Probe(ctx, target)
	if err != nil {
		return runtime.RelaunchStopFinding{Kind: runtime.RelaunchStopUnresolved}, err
	}
	if o.Kind == runtime.Gone {
		return runtime.RelaunchStopFinding{Kind: runtime.RelaunchStopEnded, Observation: o}, nil
	}
	return runtime.RelaunchStopFinding{Kind: runtime.RelaunchStopUnresolved, Observation: o}, nil
}

// findingAnswer is a finding as a note prints it: "ok" for a process the call saw end.
func findingAnswer(finding runtime.RelaunchStopFinding, err error) string {
	switch {
	case err != nil && !errors.Is(err, runtime.ErrProcessOutlivedStop):
		return err.Error()
	case finding.Kind == runtime.RelaunchStopEnded:
		return "ok"
	case err != nil:
		return string(finding.Kind) + ": " + err.Error()
	}
	return string(finding.Kind)
}

// runs is whether the local process loc stands for still runs.
func (p *podRuntime) runs(loc runtime.Locator) bool {
	launch := p.current(loc.Claim)
	if launch == nil {
		return false
	}
	return launch.running() && p.local(loc).Incarnation == launch.locator.Incarnation
}

func podUIDOf(loc runtime.Locator) string {
	if loc.Sandbox == nil {
		return ""
	}
	return loc.Sandbox.PodUID
}

func answerOf(err error) string {
	if err == nil {
		return "ok"
	}
	return err.Error()
}
