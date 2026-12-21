import Cores.Workflow.MergedGateCore
import Cores.Workflow.Witnesses.MergedGate
import Cores.Workflow.Witnesses.MergedGateEvents
set_option maxErrors 100000

/-!
# MergedGateUnloaded: a Settle that loads no pull request takes the merge already made

LEGION's decision of 2026-12-17 05:01Z (INFRA-3570): the `Settle` loads the task's own pull request whenever the task
stands at its merge's gate, so a merge already made is taken at once and no merger start is owed. In the copy that is
the loader's contract on the state a `Settle` steps (`MergedGate.GatePullLoaded`), and `merged_gate_takes_merge` proves
the move takes the merge under it. Before LEGION's decision of 2026-12-18 01:51Z the move into a merge read the state's
pull request, so a `Settle` with no pull request loaded owed the merger here instead (this module was then the planted
fault `Faults/MergedGateUnloaded.lean`, which showed the contract was needed). The move now reads the moving task's own
pull request (`takesMergeAtMove s t`), so the take needs no pull request loaded in the state.

`unloadedCase` is `Witnesses.MergedGate`'s gate (`m` merges, waits at the gate, its own pull request merged to main,
the read of its head lacking `a`; `a` done) with no pull request in the state: the contract is broken, and the move
still takes `m`'s own merge, named by `m`'s own pull request #7 (`unloaded_takes_merge`). `control` is the contract-met
case, `loadedCase` (the same with `m`'s pull request loaded), which takes the same merge.
-/

namespace Workflow.Witnesses.MergedGateUnloaded

open Workflow Workflow.MergedGate Workflow.Witnesses.MergedGate

/-- The settle's stepping at `m`'s move with `m`'s own pull request loaded (the contract met). -/
def loadedCase : Stepping := { s := mergedLacking, effects := [], «at» := 100 }

/-- The same with no pull request in the state (the contract broken). -/
def unloadedCase : Stepping := { s := atGate lackingRead PullRequestMerged false default, effects := [], «at» := 100 }

/-- The broken contract: no pull request loaded for `m`, which waits at its merge's gate; the move takes `m`'s own merge
already made: `m` is verifying at its merge and `take_merge` names `m`'s own pull request #7. -/
theorem unloaded_takes_merge :
    MergedAtGate unloadedCase 1 ∧ ¬ GatePullLoaded unloadedCase.s ∧
    ((moveOn unloadedCase 1 default default default).s.tasks.getD 1 default).state = TaskVerifying ∧
    ((moveOn unloadedCase 1 default default default).effects.any fun f =>
      f.kind == EffectTakeMerge && f.step.task == "m" && f.merge.number == 7) = true ∧
    TakesMerge unloadedCase 1 default default default := by
  decide +kernel

/-- The control, the contract met: the same gate with `m`'s own pull request loaded; the move takes the merge. -/
theorem control :
    MergedAtGate loadedCase 1 ∧ GatePullLoaded loadedCase.s ∧ TakesMerge loadedCase 1 default default default := by
  decide +kernel

/-- A synthetic active take only records the move. The real settle starts from `loadedCase`, without the take. -/
theorem grouped_does_not_take :
    let x := { loadedCase with group := some { place := 1 } }
    MergedAtGate x 1 ∧ GatePullLoaded x.s ∧
      (moveOn x 1 default default default).group = some { place := 1, reported := true } ∧
      ¬ TakesMerge x 1 default default default := by
  decide +kernel

/-- info: 'Workflow.Witnesses.MergedGateUnloaded.grouped_does_not_take' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grouped_does_not_take

/-- info: 'Workflow.Witnesses.MergedGateUnloaded.unloaded_takes_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unloaded_takes_merge
/-- info: 'Workflow.Witnesses.MergedGateUnloaded.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Witnesses.MergedGateUnloaded
