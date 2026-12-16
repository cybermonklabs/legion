import Cores.Workflow.Rows.SettleWake

/-!
# A head that settles red twice (LEGION, 2026-12-16 00:01Z)

A head settles again as each of its checks finishes, so one red head of task T can reach the runner as two red
settlements. LEGION's rule: T keeps the head of its last `head_failed` return; a later `head_failed` at that head
makes no second return and counts no round; the owed start not yet delivered carries the union of the failing
checks, and a running fix run's worker is told the new ones, not restarted.

`RepeatRule` states it across the core and the wake, for any core step: after two red settlements of T's current
head, back to back, the claim of T's return is started once in all, T's pass rose by one and one round is counted.
The settlement wake is `ruleWake` (`Rows/SettleWake.lean`). `Faults/SettleWakeRepeatToday.lean` refutes it for the
copy at ce5315f7, whose `head_failed` returns T again.

A start is any `owe_task`, `await_agent` or `await_children` of the claim (`coreStart`): the runner queues a start
for each `owe_task` it carries, so the union of the checks must reach the owed start without a second one.
-/

namespace Workflow.Rows.SettleWake

open Workflow Workflow.Rows Workflow.Rows.HeadFailed

/-- The core's part of a settlement under the core step `stepFn`: `head_failed` where the runner raises it. -/
def coreWith (stepFn : StepFn) (s : State) (at_ : Core.Time) (r : Read) : State × List Effect :=
  if raises r then stepFn s (NewHeadFailed at_ (failedOf r)) else (s, [])

/-- A settlement under the core step `stepFn`: the core's part, then the wake. -/
def composeWith (stepFn : StepFn) (wake : WakeFn) (s : State) (at_ : Core.Time) (r : Read) : Composed :=
  { core := coreWith stepFn s at_ r, wakes := wake r (coreWith stepFn s at_ r) }

theorem composeWith_step (wake : WakeFn) (s : State) (at_ : Core.Time) (r : Read) :
    composeWith step wake s at_ r = compose wake s at_ r := rfl

/-- info: 'Workflow.Rows.SettleWake.composeWith_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms composeWith_step

/-- `r2` is a red settlement of the head and task of `r1`, which the runner raises. -/
def SameHead (r1 r2 : Read) : Prop := raises r2 = true ∧ r2.prTask = r1.prTask ∧ r2.head = r1.head

instance (r1 r2 : Read) : Decidable (SameHead r1 r2) := by unfold SameHead; infer_instance

/-- LEGION's rule for a head that settles red twice, under the core step `stepFn` and the settlement wake
`wake`: across both settlements the claim of T's return is started once, T's pass rose by one, and one round is
counted. -/
def RepeatRule (stepFn : StepFn) (wake : WakeFn) : Prop :=
  ∀ (s : State) (at1 at2 : Core.Time) (r1 r2 : Read), PlanContract s → CIFailure s r1 → SameHead r1 r2 →
    let x1 := composeWith stepFn wake s at1 r1
    let x2 := composeWith stepFn wake x1.core.1 at2 r2
    startsOf (returnClaim s r1) x1 + startsOf (returnClaim s r1) x2 = 1 ∧
      (taskAfter x2.core.1 r1.prTask).pass = (named s (failedOf r1)).pass + 1 ∧
      (taskAfter x2.core.1 r1.prTask).rounds = (named s (failedOf r1)).rounds + 1

end Workflow.Rows.SettleWake
