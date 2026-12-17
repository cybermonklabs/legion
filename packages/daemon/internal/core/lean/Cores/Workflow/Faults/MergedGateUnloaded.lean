import Cores.Workflow.MergedGate
import Cores.Workflow.Witnesses.MergedGate

/-!
# MergedGateUnloaded: a Settle that loads no pull request owes the merger for a merge already made

LEGION's decision of 2026-12-17 05:01Z (INFRA-3570): the `Settle` loads the task's own pull request whenever the task
stands at its merge's gate, so a merge already made is taken at once and no merger start is owed. In the copy that is
the loader's contract on the state a `Settle` steps (`MergedGate.GatePullLoaded`), and `merged_gate_takes_merge` proves
the move takes the merge under it. Before the decision the runner loaded a `Settle`'s pull request only where a task was
held for its children (`corerun/workflowcore/load.go:149-152` at daemon-cutover `7717ec4f`).

`unloadedCase` is that load: `Witnesses.MergedGate`'s gate (`m` merges, waits at the gate, its own pull request merged
to main, the read of its head lacking `a`; `a` done) with no pull request in the state. `unloaded_owes_merger` is the
guarded case: the contract is broken there, and the gate lets `m` through to a merge entered as one not yet made, its
merger start owed. `control` is the contract-met case, `loadedCase` (the same with `m`'s pull request loaded): the move
takes the merge. `refutes`: the merged gate's statement without the contract (`TakesMergeUnguarded`) is false, so the
contract is a hypothesis the theorem needs, not a decoration.
-/

namespace Workflow.Faults.MergedGateUnloaded

open Workflow Workflow.MergedGate Workflow.Witnesses.MergedGate

/-- `merged_gate_takes_merge` without the loader's contract. -/
def TakesMergeUnguarded : Prop :=
  ∀ (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord), MergedAtGate x j → TakesMerge x j c n w

/-- The settle's stepping at `m`'s move with `m`'s own pull request loaded (the contract met). -/
def loadedCase : Stepping := { s := mergedLacking, effects := [], «at» := 100 }

/-- The same with no pull request in the state (the contract broken). -/
def unloadedCase : Stepping := { s := atGate lackingRead PullRequestMerged false default, effects := [], «at» := 100 }

/-- The broken contract: no pull request loaded for `m`, which waits at its merge's gate; the move enters the merge as
one not yet made: `m` runs at its merge and the merger's start is owed. -/
theorem unloaded_owes_merger :
    MergedAtGate unloadedCase 1 ∧ ¬ GatePullLoaded unloadedCase.s ∧
    ((moveOn unloadedCase 1 default default default).s.tasks.getD 1 default).state = TaskRunning ∧
    ((moveOn unloadedCase 1 default default default).s.tasks.getD 1 default).«at» = 2 ∧
    ((moveOn unloadedCase 1 default default default).effects.any fun f =>
      f.kind == EffectOweTask && f.owe.task == "m" && f.owe.role == Merger) = true ∧
    ¬ TakesMerge unloadedCase 1 default default default := by
  decide +kernel

/-- The control, the contract met: the same gate with `m`'s own pull request loaded; the move takes the merge. -/
theorem control :
    MergedAtGate loadedCase 1 ∧ GatePullLoaded loadedCase.s ∧ TakesMerge loadedCase 1 default default default := by
  decide +kernel

/-- The merged gate's statement without the loader's contract is false: `unloadedCase` meets every other hypothesis,
and its move owes the merger instead of taking the merge. -/
theorem refutes : ¬ TakesMergeUnguarded := by
  intro h
  obtain ⟨hcase, -, -, -, -, hnot⟩ := unloaded_owes_merger
  exact hnot (h unloadedCase 1 default default default hcase)

/-- info: 'Workflow.Faults.MergedGateUnloaded.unloaded_owes_merger' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unloaded_owes_merger
/-- info: 'Workflow.Faults.MergedGateUnloaded.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.MergedGateUnloaded.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.MergedGateUnloaded
