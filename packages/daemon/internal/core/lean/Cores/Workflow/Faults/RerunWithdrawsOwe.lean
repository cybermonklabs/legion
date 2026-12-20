import Cores.Workflow.SettleRerun

/-!
# RerunWithdrawsOwe: today's settle before a start withdraws the owed start of the run it starts again

`step` is the copy's `step`, but a settle before a start reads no entry run again (`plainStart`): today's settle. On
the relaunch of the red test (`RelaunchSplit.relaunched`, the split's `SettleStart` of the run's own entry and role),
it withdraws the owed start as run end before the run's `end_step`: the lost start of
`TestARelaunchOnAnotherProfileKeepsTheOwedStartOfTheRunItStartsAgain`.

- `refutes`: `SettleStartKeepsRerunOwed` (the rule LEGION accepted at 2026-12-17T02:45Z) refuses it.
- `control`: the copy meets it (`settle_start_keeps_rerun_owed`); `control_here` reads it on the same state, where the
  copy keeps the owed start.
-/

namespace Workflow.Faults.RerunWithdrawsOwe

open Workflow Workflow.RelaunchSplit

/-- The copy's `step`, with today's settle before a start: the entry it runs again is not read. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventSettleStart then Workflow.step s (plainStart e) else Workflow.step s e

/-- The fault fires: on the relaunch it withdraws the owed start, which the settle of the state without it does not
write, so its effects are not today's settle's of that state. -/
theorem fires :
    (step relaunched split).1.owed = [] ∧
    (step relaunched split).2 ≠ (step (withoutRerunOwed relaunched split.starting) (plainStart split)).2 := by
  decide +kernel

/-- CLOSED: `SettleStartKeepsRerunOwed` refuses today's settle before a start. -/
theorem refutes : ¬ SettleStartKeepsRerunOwed step := fun h => fires.2 (h relaunched split rfl contract).1

/-- The control: the copy meets `SettleStartKeepsRerunOwed`. -/
theorem control : SettleStartKeepsRerunOwed Workflow.step := settle_start_keeps_rerun_owed

/-- The control on the same state: the copy keeps the owed start. -/
theorem control_here : (Workflow.step relaunched split).1.owed = [owedStart] := by
  decide +kernel

/-- info: 'Workflow.Faults.RerunWithdrawsOwe.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RerunWithdrawsOwe.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RerunWithdrawsOwe.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RerunWithdrawsOwe.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.RerunWithdrawsOwe
