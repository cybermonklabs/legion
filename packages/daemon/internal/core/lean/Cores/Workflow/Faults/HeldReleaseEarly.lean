import Cores.Workflow.HeldRelease

/-!
# HeldReleaseEarly: the hand-on before the hand-offs (#10082 at 1b239bf6)

`closeToday` is the close of a fact in the order #10082's head 1b239bf6 gives it: the core's `Settle` and its
`agent_available` together (`Events.Settle`, `corerun/workflowcore/events.go:65-81`: the settle at `:74`, the hand-on
at `:77`), then each start the settle handed the core, given (`SettleFact`, `workflow/run_end.go:187`, then
`giveStarts("")` at `:194`).

The input is the case of G1On10082's `TestAHeldStartWhoseAgentAReadyTaskHeldIsStartedWhenTheAgentIsFree`
(`HeldRelease.Witness`): `a` holds its start for agent `x` (episode 1) since `h`'s step held `x`; `h`'s step has left
`x`; the fact's settle starts `u`, whose step the next load reads as running under `x`. The hand-on finds `x` held by
`u` and keeps `a` waiting; `u`'s start, given after it, finds `a` an earlier waiter of `x` and waits behind it, which
frees `x`. The close leaves `a`'s held start ready, `x` held by no running step and `a` first in the queue, and starts
nothing (`fires`), so `ReleasesHeld` does not hold of it (`refutes`). The control: the close in `HeldRelease.closeFact`'s
order, on the same input, starts `a` and leaves no held start ready (`fixed`).

The two controls of the Go test:
- `control_point`: `a`'s start work point, still due after today's close, starts `a`: today's order holds `a` until
  its own work point, as G1On10082's control case passes on #10082.
- `control_join`: where `u`'s step waits for the join of its needs, no running step holds `x` at the hand-on and the
  settle hands no start: both orders start `a` at the close.

Ported from LEGION's HeldReleaseFix (216cc20f on #10082's line, `Faults/HeldReleaseEarly.lean`) word for word.
-/

namespace Workflow.Faults.HeldReleaseEarly

open Workflow HeldRelease HeldRelease.Witness

/-- The close in #10082's order at 1b239bf6: the settle, the engine's writes, the hand-on, then each hand-off. -/
def closeToday (s : State) («at» : Core.Time) (mid : State → State) (hs : List Owe) : State × List Effect :=
  gives (handOn (settled s «at» mid) «at») «at» hs

/-- The work point of `a`'s held start (episode 1), due after the close. -/
def aPoint : Event :=
  NewWorkPoint 1200 "start" (agentWaitSubject before.issue (before.agentWaiters.getD 0 default)) 1

/-- The fault fires at the case: the hand-on keeps `a` waiting while the load reads `u`'s step as running under `x`;
then `u` waits behind `a`, no running step holds `x`, and the close has started nothing: `a`'s held start is ready. -/
theorem fires :
    (handOn (settled before 300 startU) 300).1.agentWaiters.map (·.task) = ["a"] ∧
    (handOn (settled before 300 startU) 300).1.runningAgents.map (·.task) = ["u"] ∧
    startsEpisode (closeToday before 300 startU [uStart]).2 1 = false ∧
    (closeToday before 300 startU [uStart]).1.agentWaiters.map (·.task) = ["a", "u"] ∧
    (closeToday before 300 startU [uStart]).1.runningAgents = [] ∧
    StartReady (closeToday before 300 startU [uStart]).1 0 := by
  decide +kernel

/-- The control: on the same input the close in this step's order starts `a` and leaves no held start ready. -/
theorem fixed :
    startsEpisode (closeFact before 300 startU [uStart]).2 1 = true ∧
      ∀ j, ¬ StartReady (closeFact before 300 startU [uStart]).1 j :=
  ⟨by decide +kernel, fixed_releases⟩

theorem refutes : ¬ ReleasesHeld closeToday := by
  intro h
  exact h before 300 startU [uStart] (by decide +kernel) (by decide +kernel) 0 fires.2.2.2.2.2

/-- The Go test's control with `a`'s work point still due: after today's close, the point starts `a`. -/
theorem control_point :
    startsEpisode (step (closeToday before 300 startU [uStart]).1 aPoint).2 1 = true ∧
    ((step (closeToday before 300 startU [uStart]).1 aPoint).2.filter (·.kind == EffectOweTask)).map (·.owe.task) =
      ["a"] := by
  decide +kernel

/-- The Go test's control with `u` waiting for its join: both orders start `a` at the close, which is one close. -/
theorem control_join :
    startsEpisode (closeToday before 300 joinU []).2 1 = true ∧
    startsEpisode (closeFact before 300 joinU []).2 1 = true ∧
    closeToday before 300 joinU [] = closeFact before 300 joinU [] := by
  refine ⟨by decide +kernel, by decide +kernel, rfl⟩

/-- info: 'Workflow.Faults.HeldReleaseEarly.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.HeldReleaseEarly.fixed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fixed
/-- info: 'Workflow.Faults.HeldReleaseEarly.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.HeldReleaseEarly.control_point' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_point
/-- info: 'Workflow.Faults.HeldReleaseEarly.control_join' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_join

end Workflow.Faults.HeldReleaseEarly
