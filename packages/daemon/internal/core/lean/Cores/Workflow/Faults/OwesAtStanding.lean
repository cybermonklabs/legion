import Cores.Workflow.OwesAtStandingStep
import Cores.Workflow.Faults.OweLeavesPlace

/-!
# OwesAtStanding: a move on that keeps the owes of the place it leaves

`step_keeps_owes_at_standing` (`OwesAtStandingStep.lean`) holds of the copy. `keepsLeft` is the copy with one change: a
taken report's move on keeps every start still owed to its task at the place it leaves (`moveOnBefore`: `moveOn` without
its moot, as at #10082's 0d2156a2); rule 7a and `runsAt` stay the copy's.

`left`: task `a` at its tester place 3, the tester's run of entry 2 in the record and its start owed (`owedT`, which the
report closes), and an older start of the tester owed there at entry 1 (`owed1`), below the run, so rule 7a takes the
report. The tester's report of entry 2 passes (`freshReport`). The copy moves `a` to place 4 and moots `owed1`, no longer
wanted; `keepsLeft` moves `a` to place 4 and keeps `owed1` at place 3 (`fires`), so after its step a start stays owed
where its task does not stand, from a state with distinct ids where none did (`refutes`).

Controls:

- `control_copy`: the copy's step from `left` leaves no start owed where its task does not stand, `a` at place 4 and
  `owed1` gone: the statement passes the run `keepsLeft` fails;
- `control_harness`: `reportWith` with the copy's `moveOn` is the copy on that run, so `keepsLeft` differs from the copy
  in the move on alone;
- `control_owe_stays`: an owe at the place its task stands at survives a step that does not move the task (a delivery of
  an effect no owe holds), and the statement holds with the owe in `Owed`: it does not pass by `Owed` being empty;
- `needs_distinct_ids`: without the loader's contract of distinct task ids the statement fails of the copy itself: two
  tasks of the id `a` at place 3, the report moves the first to place 4 and owes its reviewer's start there, while the
  second, of the same id, stands at place 3. So `step_owes_at_standing` reads distinct ids, as every step-wide
  statement of the copy does (`DoneKept.UnattestedDonePastLast`, `AgentInv`).
-/

namespace Workflow.Faults.OwesAtStanding

open Workflow
open Workflow.Faults.OweLeavesPlace (reportWith moveOnBefore fresh freshReport owedT)

instance (s : State) : Decidable (OwesAtStanding s) := by
  unfold OwesAtStanding
  infer_instance

/-- The copy, but a taken report's move on keeps the owes of the place it leaves (`moveOnBefore`). -/
def keepsLeft (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then reportWith true runsAt moveOnBefore s e.«at» e.report else Workflow.step s e

/-- The tester's start owed to task `a` at place 3, entry 1: older than the run the record holds there. -/
def owed1 : Owed := { owedT with effect := 8, entry := 1 }

/-- Task `a` at its tester place 3, the run of entry 2 and its owe (`owedT`), and `owed1`. -/
def left : State := { fresh with owed := fresh.owed ++ [owed1] }

/-- The tester's report of entry 2, a pass. -/
def passes : Event := NewReport 200 freshReport

theorem left_holds : (left.tasks.map (·.id)).Nodup ∧ OwesAtStanding left := by
  decide +kernel

/-- `keepsLeft` moves `a` to place 4 and keeps `owed1`, owed at place 3. -/
theorem fires :
    owed1 ∈ (keepsLeft left passes).1.owed ∧ owed1.place = 3 ∧
    ((keepsLeft left passes).1.tasks.getD 0 default).«at» = 4 ∧ ¬ OwesAtStanding (keepsLeft left passes).1 := by
  decide +kernel

/-- CLOSED: the statement refuses `keepsLeft`: from `left`, with distinct ids and no start owed where its task does not
stand, its step leaves `owed1` owed at place 3 with `a` at place 4. -/
theorem refutes : ¬ StepOwesAtStanding keepsLeft := fun h =>
  fires.2.2.2 (h left passes left_holds.1 left_holds.2)

/-- Control: the copy's step from `left` moots `owed1` with the move and leaves no start owed where its task does not
stand. -/
theorem control_copy :
    OwesAtStanding (Workflow.step left passes).1 ∧ owed1 ∉ (Workflow.step left passes).1.owed ∧
    ((Workflow.step left passes).1.tasks.getD 0 default).«at» = 4 := by
  decide +kernel

/-- Control: the harness with the copy's own move on is the copy on that run. -/
theorem control_harness : reportWith true runsAt moveOn left 200 freshReport = Workflow.step left passes := by
  decide +kernel

/-- Control: a step that does not move `a` (a delivery of an effect no owe holds) keeps `owed1` at the place `a` stands
at, and the statement holds with it owed. -/
theorem control_owe_stays :
    owed1 ∈ (Workflow.step left (NewDelivered 300 99)).1.owed ∧
    ((Workflow.step left (NewDelivered 300 99)).1.tasks.getD 0 default).«at» = 3 ∧
    OwesAtStanding (Workflow.step left (NewDelivered 300 99)).1 := by
  decide +kernel

/-- Two tasks of the id `a` at place 3, `fresh`'s runs and owe. -/
def twins : State := { fresh with tasks := fresh.tasks ++ fresh.tasks }

/-- Without distinct ids the statement fails of the copy itself: `twins` holds no start owed where a task of its id
does not stand, and the report moves the first `a` to place 4, owing its next start there, while the second stands at
place 3. -/
theorem needs_distinct_ids :
    ¬ (twins.tasks.map (·.id)).Nodup ∧ OwesAtStanding twins ∧ ¬ OwesAtStanding (Workflow.step twins passes).1 := by
  decide +kernel

/-- info: 'Workflow.Faults.OwesAtStanding.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.OwesAtStanding.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.OwesAtStanding.control_copy' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_copy
/-- info: 'Workflow.Faults.OwesAtStanding.control_harness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_harness
/-- info: 'Workflow.Faults.OwesAtStanding.control_owe_stays' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_owe_stays
/-- info: 'Workflow.Faults.OwesAtStanding.needs_distinct_ids' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms needs_distinct_ids

end Workflow.Faults.OwesAtStanding
