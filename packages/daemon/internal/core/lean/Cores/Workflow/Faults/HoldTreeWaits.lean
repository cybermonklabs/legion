import Cores.Workflow.Faults.HoldRetroChildren

/-!
# HoldTreeWaits: a held retro's release waits for the tree's promotion (hold 6)

Today's rule (`releaseHeldRetro`'s guard, `Step.lean:833` at `324e7d84`; `State.treeWaits`, read from the engine's
`TreeWaits`, `workflow/core_doors.go:131-145` on `infra-3570/daemon-cutover`): the settle's release of a retro held for
children waits while the tree's root waits in the line for the promotion that opens its tree. INFRA-3570 R29 and R39
delete it; LEGION's decision of 2026-12-17 22:45Z.

It guards only the release of hold 2, so its plant carries hold 2 too, and the record's tree changes between two facts:
`plant` reads an issue beneath before time 200 and, from then, none beneath while the tree waits for its promotion. The
run is `HoldRetroChildren.s0`, the fact of `t`'s pull request at 100, then a settle at 200. The plant leaves `t` held for
its children at the end of the run, with no reason the spec names (`refutes`). The control: today's hold 2 alone, with
the same issue beneath before 200 and no tree wait after it, releases `t` at the second fact and ends the run with no
obsolete hold, so the guard is what fails; and the copy ends the run with no obsolete hold.
-/

namespace Workflow.Faults.HoldTreeWaits

open Workflow Workflow.NoObsoleteHold Workflow.Faults.HoldsToday Workflow.Faults.HoldRetroChildren

/-- Today's step on a tree whose issue beneath leaves the workflow at 200, while the tree waits for its promotion. -/
def plant : State → Event → State × List Effect :=
  fun s e => stepToday (if e.«at» < 200 then { beneath := ["LEG-2"] } else { treeWaits := true }) s e

/-- Hold 2 alone: the same issue beneath before 200, and no wait for the promotion. -/
def holdTwoAlone : State → Event → State × List Effect :=
  fun s e => stepToday (if e.«at» < 200 then { beneath := ["LEG-2"] } else {}) s e

/-- The run: a fact of `t`'s pull request at 100, then a fact of a settle at 200, each closed at its event's time with
no engine write or act. -/
def run : List (List Progress.Act × Core.Time × List Progress.Act) :=
  [([.event (pullAt "t")], 100, []), ([.event (NewSettle 200)], 200, [])]

/-- The control: hold 2 alone ends the run with `t` running again and no obsolete hold, and so does the copy. -/
theorem control : NoObsoleteHold (Progress.runFacts holdTwoAlone s0 run) ∧
    ((Progress.runFacts holdTwoAlone s0 run).tasks.getD 0 default).state = TaskRunning ∧
    NoObsoleteHold (Progress.runFacts step s0 run) := by
  decide +kernel

/-- The plant ends the run with `t` held for its children and no reason the spec names. -/
theorem fires : ((Progress.runFacts plant s0 run).tasks.getD 0 default).state = TaskHeldForChildren ∧
    ¬ NoObsoleteHoldExcept (Progress.runFacts plant s0 run) := by
  decide +kernel

theorem refutes : ¬ RunKeepsNoObsoleteHoldExcept plant := by
  intro h
  have hok : RunOK plant s0 run := by
    simp only [run, RunOK, HoldActsOK, HoldCloseOK, Progress.runActs, List.foldl, Progress.applyAct,
      Progress.factOf, Progress.closeFact, and_true, true_and]
    decide +kernel
  exact fires.2 (h s0 run s0_contract hok (by simp [run]))

/-- info: 'Workflow.Faults.HoldTreeWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.HoldTreeWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.HoldTreeWaits
