import Cores.Workflow.RetroStart
import Cores.Workflow.ProgressReportOpen

/-!
# The retro beside the merge left open under a task waiting at no act: M3 no longer counts its report (INFRA-6532)

RunStartCheck's 1f, Main's decision of 2026-12-20. Go ends the retro beside the merge where a task moves back out of
merging (`endRetroAtReturn`, `workflow/retro.go:803-817` at daemon-cutover 1f57adef, from `transition`,
`engine_transition.go:113-121`, and from a stopped task's start, `plan_stop.go:492-499`). It does not end it where a
stopped task whose needs are not done waits at no act (`waitAtNoAct`, `plan_stop.go:484-491`), nor where a later version
then removes that waiting task (`DeleteTasks`, `record/plan.go:1615-1649`, from `plan_given.go:528`): a named gap,
pending t-retro-end (`infra-6532/retro-end-main` 1c68939d, `Engine.endRetroBesideMerge`, the function above renamed, which ends the retro at a stopped task's
start before its needs are read and where a version moves the merge away from the task that merges). The retro's run
stays open at place 0, in the issue's generation, under a task that has not started
and so stands at place 0 too.

M3 before the decision read, verbatim:
`| report {t : Task} : Idle t → ReportOwed s t → NextMove reaches s t`.
M3 now reads:
`| report {t : Task} : Idle t → ¬ Unstarted t → ReportOwed s t → NextMove reaches s t`.

- `old_counts`: the old M3's premises hold of `a`: the retro's open run is at `a`'s place in the issue's generation, so
  the old M3 counted the retro's report as `a`'s next move. But `a` stands at no step at place 0
  (`Retro.place_zero_no_step`), and the retro's report moves no step of `a` (`retro_no_step`).
- `new_refuses`: the new M3's premises are false of `a`, which has not started.
- `moves_by_need`: `a` still has a next move: M6 on its need `b` (`needsWait`), which moves by its own report. The proofs
  give a task that has not started M9 or M6 (`Close.byRank_next`) and M3 only a task that has started
  (`Close.idle_direct`, its premise `¬ Unstarted t`).
- `control`: of `b`, which has started and whose run at its step is open, both forms of M3 hold, and M3 gives its move.
- `before_inv`: the state keeps `Inv`, so the guarantee speaks of it.

Only a retro's run stays open at place 0 at a fact's end, so the restatement needs no Go guard for merge runs. Go's
`runOver` (`core/workflow/settle.go:164-184` at 1f57adef, `:175-195` at #10082's head 73d2c816; the copy's `runOver`,
`Step.lean:947-958`) keeps open, of the issue's generation, only a run whose retro is open or whose task stands at its
place, and no task stands at place 0 (`stepStanding`). The loader puts a merge's run at place 0 only on a line that holds
no merge (`l.after(Merging)`, `corerun/workflowcore/line.go:86-87, 92-100`; a merge's record place is 0,
`record/plan.go:107-110`); that run's retro is not open, so the settle ends it.
-/

namespace Workflow.Faults.RetroAtNoAct

open Workflow Workflow.Progress

/-- Unfold the parts of a statement that carry no `Decidable` instance, then decide. -/
local macro "kdecide" : tactic => `(tactic| (
  try unfold Rows.Contract
  try unfold Rows.ImplementsAtSteps
  try unfold OneMerge
  try unfold OwesApart
  try unfold EntriesBelow
  try unfold RunsApart
  try unfold NoHolds
  try unfold Ledger
  try unfold Occupants
  try unfold IdsPositive
  repeat' apply And.intro
  all_goals decide +kernel))

/-! ## The state -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-- `b` runs at its implementation, place 1, waiting for nothing. -/
def needTask : Task := { (default : Task) with id := "b", line := [implStep], «at» := 1, state := TaskRunning }

/-- `a` needs `b` and merges; stopped out of its merge while `b` is not done, it waits at no act (place 0). -/
def stoppedTask : Task :=
  { (default : Task) with id := "a", line := [implStep, mergeStep], needs := ["b"], state := TaskRunning }

/-- `b`'s run at its implementation. -/
def needRun : Run :=
  { (default : Run) with task := "b", place := 1, role := Implementer, claim := "i", entry := 1, phase := Implementing }

/-- The open run of `b`'s step: its report is owed. -/
def needOpenRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "b", place := 1, role := Implementer, claim := "i", entry := 1 }

/-- `a`'s retro beside its merge, left open: place 0, role `implementer`, entry 0 (`retro.go:300`), its retro open. -/
def retroRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "a", place := 0, role := Implementer, claim := "r", entry := 0,
                             retroOpen := true }

/-- The state the gap leaves: `a` waits at no act under its open retro; `b` runs its step. -/
def atNoAct : State :=
  { (default : State) with
    generation := 3, owner := "L-1/architect", tasks := [stoppedTask, needTask], runningAgentsKnown := true,
    lastEffect := 2, runs := [needRun], openRuns := [retroRun, needOpenRun] }

local instance (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩
local instance (s : State) (t : Task) : Decidable (IdleCarried s t) := by unfold IdleCarried; infer_instance
local instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried; infer_instance

/-- `atNoAct` keeps `Inv`: its needs lower the rank `a` above `b`. -/
theorem before_inv : Inv atNoAct := by
  repeat' apply And.intro
  all_goals first
    | exact ⟨fun x => if x = "a" then 1 else 0, by kdecide⟩
    | exact ⟨fun _ => 0, by kdecide⟩
    | kdecide

/-! ## M3, old and new, at the retro -/

/-- **The old M3 counted the retro's report as `a`'s move**: its premises, `Idle` and `ReportOwed`, hold of `a`. -/
theorem old_counts : Idle stoppedTask ∧ ReportOwed atNoAct stoppedTask := by decide +kernel

/-- **The retro's report moves no step of `a`**: `a` has not started, the run is the retro's (at place 0, its retro
open), and no step stands at place 0. -/
theorem retro_no_step :
    Unstarted stoppedTask ∧ retroRun ∈ atNoAct.openRuns ∧ retroRun.task = stoppedTask.id ∧
      retroRun.place = stoppedTask.«at» ∧ retroRun.retroOpen = true ∧ stepAt stoppedTask 0 = (default, false) :=
  ⟨by decide +kernel, by decide +kernel, rfl, rfl, rfl, Retro.place_zero_no_step _⟩

/-- **The new M3 does not count it**: its premises are false of `a`. -/
theorem new_refuses : ¬ (Idle stoppedTask ∧ ¬ Unstarted stoppedTask ∧ ReportOwed atNoAct stoppedTask) := by
  decide +kernel

/-- **The control**: `b` has started and its run at its step is open: both forms of M3 hold of it, and M3 gives its next
move. -/
theorem control (reaches : Notice → Prop) :
    (Idle needTask ∧ ReportOwed atNoAct needTask) ∧ (Idle needTask ∧ ¬ Unstarted needTask ∧ ReportOwed atNoAct needTask) ∧
      NextMove reaches atNoAct needTask :=
  ⟨by decide +kernel, by decide +kernel,
    .report (by decide +kernel) (by decide +kernel) (Progress.Close.reportOpen_of_by (by decide +kernel))⟩

/-- **`a` still moves, by its need** (M6, `needsWait`): `b` is not done and moves by its report. -/
theorem moves_by_need (reaches : Notice → Prop) : NextMove reaches atNoAct stoppedTask :=
  .needsWait (u := needTask) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (control reaches).2.2

/-- info: 'Workflow.Faults.RetroAtNoAct.before_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms before_inv
/-- info: 'Workflow.Faults.RetroAtNoAct.old_counts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_counts
/-- info: 'Workflow.Faults.RetroAtNoAct.retro_no_step' depends on axioms: [propext] -/
#guard_msgs in #print axioms retro_no_step
/-- info: 'Workflow.Faults.RetroAtNoAct.new_refuses' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms new_refuses
/-- info: 'Workflow.Faults.RetroAtNoAct.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RetroAtNoAct.moves_by_need' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moves_by_need

end Workflow.Faults.RetroAtNoAct
