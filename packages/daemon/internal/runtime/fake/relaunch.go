package fake

import (
	"context"
	"encoding/json"
	"math"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// ContinueResult is one scripted answer to ContinueRelaunchStop. Kind chooses the finding; the
// fake fills what only the call knows. Ended answers Observation with the plan's target and the
// fake's time where they are zero, and Gone where Kind is zero. NotSent is
// runtime.FirstDispatchNotSent with NoSend as its reason, so a replay authorization answers
// unresolved as a runtime does. Outlived answers runtime.ErrProcessOutlivedStop unless Err is set.
// NeedsPodSuspension answers the plan's own pod-suspension proposal. Unresolved answers
// Observation as scripted, with Err.
type ContinueResult struct {
	Kind        runtime.RelaunchStopFindingKind
	Observation runtime.Observation
	NoSend      error
	Err         error
}

// FailPrepareRelaunchStop makes every later PrepareRelaunchStop return err, having frozen
// nothing; nil clears it.
func (r *Runtime) FailPrepareRelaunchStop(err error) { r.fail("PrepareRelaunchStop", err) }

// ScriptContinueRelaunchStop queues answers to ContinueRelaunchStop, one per call, in order.
// Once the script runs out, a call that may send ends the target, unless FailSuspend set an
// error, which answers unresolved with that error as a stop with a possible effect does; a call
// that may not send observes the target alive.
func (r *Runtime) ScriptContinueRelaunchStop(results ...ContinueResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.continues = append(r.continues, results...)
}

// PrepareRelaunchStop records its call and freezes a plan as the runtime that owns loc's shape
// would: a tmux target's private server and grace, or a Sandbox target's original Sandbox UID,
// launcher and attempt-specific LauncherStop.
func (r *Runtime) PrepareRelaunchStop(_ context.Context, loc runtime.Locator, storedRole claim.Role, generation uint64, backend runtime.Backend, mayReplacePod bool, attemptID string) (runtime.RelaunchStopPlan, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	call := Call{Method: "PrepareRelaunchStop", Locator: loc, Role: storedRole, Generation: generation, Backend: backend,
		MayReplacePod: mayReplacePod, AttemptID: attemptID}
	if err := r.failures["PrepareRelaunchStop"]; err != nil {
		r.calls = append(r.calls, call)
		return runtime.RelaunchStopPlan{}, err
	}
	grace := r.RelaunchStopGrace
	if grace == 0 {
		grace = 10 * time.Second
	}
	data := runtime.RelaunchStopPlanData{AttemptID: attemptID, Target: loc, Role: storedRole, Generation: generation,
		Backend: backend, StopGrace: grace, MayReplacePod: mayReplacePod}
	if loc.Sandbox != nil {
		data.SandboxUID, data.LauncherID, data.RequestWait = "fake-sandbox-"+loc.Sandbox.PodUID, "fake-launcher", grace
		data.LauncherStop = shimwire.LauncherStop{ID: "reach-" + attemptID, Generation: generation,
			GraceMs: int(math.Ceil(grace.Seconds() * 1000))}
	} else {
		data.TmuxServer, data.MayReplacePod = "fake", false
	}
	plan, err := runtime.NewRelaunchStopPlan(data)
	if err == nil {
		call.Plan, _ = json.Marshal(plan)
	}
	r.calls = append(r.calls, call)
	return plan, err
}

// ContinueRelaunchStop records its call with the plan's bytes and dispatch identity, runs
// OnContinueRelaunchStop, and answers its script.
func (r *Runtime) ContinueRelaunchStop(ctx context.Context, plan runtime.RelaunchStopPlan, maySend bool) (runtime.RelaunchStopFinding, error) {
	unresolved := runtime.RelaunchStopFinding{Kind: runtime.RelaunchStopUnresolved}
	encoded, err := json.Marshal(plan)
	data := plan.Data()
	r.mu.Lock()
	r.calls = append(r.calls, Call{Method: "ContinueRelaunchStop", Locator: data.Target, Plan: encoded, MaySend: maySend,
		DispatchID: data.DispatchID, DispatchSequence: data.DispatchSequence})
	hook := r.OnContinueRelaunchStop
	r.mu.Unlock()
	if err != nil {
		return unresolved, err
	}
	if hook != nil {
		if err := hook(ctx, plan, maySend); err != nil {
			return unresolved, err
		}
	}
	r.mu.Lock()
	next := ContinueResult{Kind: runtime.RelaunchStopUnresolved, Observation: runtime.Observation{Kind: runtime.Alive}}
	if maySend {
		next = ContinueResult{Kind: runtime.RelaunchStopEnded}
		if err := r.failures["Suspend"]; err != nil {
			next = ContinueResult{Kind: runtime.RelaunchStopUnresolved, Observation: runtime.Observation{Kind: runtime.Alive}, Err: err}
		}
	}
	if len(r.continues) > 0 {
		next, r.continues = r.continues[0], r.continues[1:]
	}
	observation := next.Observation
	if observation.Locator.Claim == "" {
		observation.Locator = data.Target
	}
	if observation.At.IsZero() {
		observation.At = r.Now()
	}
	r.mu.Unlock()
	switch next.Kind {
	case runtime.RelaunchStopEnded:
		if observation.Kind == "" {
			observation.Kind = runtime.Gone
		}
		return runtime.RelaunchStopFinding{Kind: runtime.RelaunchStopEnded, Observation: observation}, next.Err
	case runtime.RelaunchStopNotSent:
		return runtime.FirstDispatchNotSent(plan, next.NoSend), next.NoSend
	case runtime.RelaunchStopOutlived:
		if observation.Kind == "" {
			observation.Kind = runtime.Alive
		}
		if next.Err == nil {
			next.Err = runtime.ErrProcessOutlivedStop
		}
		return runtime.RelaunchStopFinding{Kind: runtime.RelaunchStopOutlived, Observation: observation}, next.Err
	case runtime.RelaunchStopNeedsPodSuspension:
		armed, err := plan.WithPodSuspension()
		if err != nil {
			return unresolved, err
		}
		return runtime.RelaunchStopFinding{Kind: runtime.RelaunchStopNeedsPodSuspension, NextPlan: &armed}, next.Err
	}
	return runtime.RelaunchStopFinding{Kind: runtime.RelaunchStopUnresolved, Observation: observation}, next.Err
}
