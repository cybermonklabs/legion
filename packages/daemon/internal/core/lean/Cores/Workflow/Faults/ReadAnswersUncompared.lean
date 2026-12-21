import Cores.Workflow.Main9982Rules
import Cores.Workflow.Witnesses.Main9982

/-!
# ReadAnswersUncompared: a read answers for inputs it never compared

Main's merged #9982 (22fa0ba1, `record/attestations.go:152-188`, `workflow/attestation.go:216-229` and `:246-253`): a
read answers only for the inputs it compared. The copy before read a read of a task's own head as standing wherever it
covered the joined head (`ownHeadCovered`), whatever inputs it compared: `oldReadLacksInput` and `oldPassedHeadCurrent`
plant it. On #9982's state with `a` passed again at `head-a2` after the read of `head-c` compared `a@head-a`
(`Witnesses.Main9982.inputsChanged`, the comparison's probe P2), the plant reads the old answer as lacking
`a@head-a2`, and the settle returned `c` on an answer the read never gave.

`refutes` reads `AnswersOnlyCompared` (`Main9982Rules.answers_only_compared`); `control`: the read did not compare what
`c` needs now, the copy's return test answers no, and the plant's yes.
-/

namespace Workflow.Faults.ReadAnswersUncompared

open Workflow Workflow.Main9982Rules Workflow.Witnesses.OwnHeadRead Workflow.Witnesses.Main9982

/-- The copy's `readLacksInput` before main's 22fa0ba1: a read stands wherever it covered the joined head. -/
def oldReadLacksInput (s : State) (t : Task) : Bool :=
  implements t && inputsDone s.tasks t && (joinInputs s.tasks t).2 && ownHeadCovered t &&
    (!joinedCurrent s.tasks t || !containsAttestationHeads s t)

/-- The copy's `passedHeadCurrent` before main's 22fa0ba1. -/
def oldPassedHeadCurrent (_ : State) (t : Task) : Bool :=
  t.joinedHead != "" && (t.pullState == "" || t.pullHead == t.joinedHead) && ownHeadCovered t

/-- The control: on P2's state the read of `head-c` did not compare the inputs `c` needs now; the copy's return test
answers no, the plant's yes. -/
theorem control :
    ¬ ComparedNow inputsChanged (cTask holding PullRequestOpen) ∧
    readLacksInput inputsChanged (cTask holding PullRequestOpen) = false ∧
    oldReadLacksInput inputsChanged (cTask holding PullRequestOpen) = true := by
  decide +kernel

/-- `answers_only_compared` refuses the plant. -/
theorem refutes : ¬ AnswersOnlyCompared oldReadLacksInput oldPassedHeadCurrent := by
  intro h
  obtain ⟨hc, -, ho⟩ := control
  have := (h inputsChanged (cTask holding PullRequestOpen) hc).1
  rw [ho] at this
  exact absurd this (by decide)

/-- info: 'Workflow.Faults.ReadAnswersUncompared.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ReadAnswersUncompared.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.ReadAnswersUncompared
