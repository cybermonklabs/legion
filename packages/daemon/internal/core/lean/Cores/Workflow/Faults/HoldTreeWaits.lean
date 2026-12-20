import Cores.Workflow.Faults.HoldRetroChildren

/-! # A retro release held for tree promotion

INFRA-3570 R29 and R39 remove the guard that keeps a retro held while the tree waits for promotion. The first fact
plants the child hold; the next removes the child while the promotion wait remains. -/
namespace Workflow.Faults.HoldTreeWaits
open Workflow Workflow.NoObsoleteHold Workflow.Faults.HoldsToday Workflow.Faults.HoldRetroChildren

def plant : State → Event → State × List Effect :=
  fun s e => stepToday (if e.«at» < 200 then { beneath := ["LEG-2"] } else { treeWaits := true }) s e

def holdTwoAlone : State → Event → State × List Effect :=
  fun s e => stepToday (if e.«at» < 200 then { beneath := ["LEG-2"] } else {}) s e

def run : List (List Progress.Act × Core.Time × List Progress.Act × List Progress.Act) :=
  [([.event (pullAt "t")], 100, [], []), ([.event (NewSettle 200)], 200, [], [])]

/-- Without the promotion wait, the held retro is released; the copy also leaves no obsolete hold. -/
theorem control : NoObsoleteHold (Progress.runFacts holdTwoAlone s0 run) ∧
    ((Progress.runFacts holdTwoAlone s0 run).tasks.getD 0 default).state = TaskRunning ∧
    NoObsoleteHold (Progress.runFacts step s0 run) := by
  decide +kernel

/-- The promotion wait leaves the retro held with no reason. -/
theorem fires : ((Progress.runFacts plant s0 run).tasks.getD 0 default).state = TaskHeldForChildren ∧
    ¬ NoObsoleteHoldExcept (Progress.runFacts plant s0 run) := by
  decide +kernel

theorem refutes : ¬ RunKeepsNoObsoleteHoldExcept plant := by
  intro h
  have hok : RunOK plant ForeignRow s0 run := by
    simp only [run, RunOK, HoldActsOK, HoldCloseOK, Progress.runActs, List.foldl, Progress.applyAct,
      Progress.factOf, Progress.closeFact, and_true, true_and]
    decide +kernel
  exact fires.2 (h s0 run s0_contract hok (by simp [run]))

/-- info: 'Workflow.Faults.HoldTreeWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.HoldTreeWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
end Workflow.Faults.HoldTreeWaits
