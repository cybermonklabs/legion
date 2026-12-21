import Cores.Workflow.Main9982Rules
import Cores.Workflow.Witnesses.Main9982

/-!
# LackingNamesNothing: the start of a returned task names only its own head

Main's merged #9982 (22fa0ba1, `workflow/attestation.go:787-808`, `lackingInputs` `:830-840`): the start of a task the
settle returns names what its head lacks ("inputs not contained: key=head", and tells the implementer to merge them),
or, where no read can serve it, says its step has no run in this generation. The copy before carried only the task's id
and passed head (`oldLackingWhy`), so the runner wrote "task c step 1 failed input c at head-c". On `lackingState`
(`c` needs `a` and `b`, both done, and the read of `head-c` found neither) the plant's start names no input.

`refutes` reads `NamesLacking` (`Main9982Rules.start_names_lacking`); `control`: the read lacks inputs, the copy's start
names both, and the plant's none.
-/

namespace Workflow.Faults.LackingNamesNothing

open Workflow Workflow.Main9982Rules Workflow.Witnesses.OwnHeadRead Workflow.Witnesses.Main9982

/-- The copy's `lackingWhy` before main's 22fa0ba1: the task's own head as the one that failed, and nothing else. -/
def oldLackingWhy (_ : State) (t u : Task) : FailedInput :=
  { (default : FailedInput) with task := t.id, place := t.«at», input := t.id, head := u.passedHead }

/-- `c` needs `a` and `b`, both done; the read of `head-c` compared both and found neither. -/
def lackingState : State := { (default : State) with attests := true, tasks := [aTask, bTask, cLackingBoth], runs := [cRun] }

/-- The control: the read of `head-c` lacks inputs; the copy's start names `a@head-a` and `b@head-b`; the plant's none. -/
theorem control :
    readLacksInput lackingState cLackingBoth = true ∧ lackingInputs lackingState cLackingBoth = bothInputs ∧
    (lackingWhy lackingState cLackingBoth cLackingBoth).lacking = bothInputs ∧
    (oldLackingWhy lackingState cLackingBoth cLackingBoth).lacking = [] ∧ bothInputs ≠ [] := by
  decide +kernel

/-- `start_names_lacking` refuses the plant. -/
theorem refutes : ¬ NamesLacking oldLackingWhy := by
  intro h
  obtain ⟨hl, hli, -, ho, hne⟩ := control
  have := ((h lackingState cLackingBoth cLackingBoth).1 hl).1
  rw [ho, hli] at this
  exact hne this.symm

/-- info: 'Workflow.Faults.LackingNamesNothing.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.LackingNamesNothing.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.LackingNamesNothing
