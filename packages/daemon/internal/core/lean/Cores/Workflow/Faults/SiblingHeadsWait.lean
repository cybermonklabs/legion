import Cores.Workflow.AttestHeadScope
import Cores.Workflow.Witnesses.SiblingTesters

/-!
# SiblingHeadsWait: two sibling testers each wait forever for the other's head

LEGION's decision of 2026-12-18 08:34Z (#10082): the attestation-head fence applies only to a task that implements or
merges (`AttestHeadScope.lean`). Before it, the finish read the fence for every task (`oldFinishAttested`: #10082's
`finishAttested` with the unscoped fence, `heldAttestationHeads`). On `routeCase`, the state fact 3 of
`Witnesses/SiblingTesters.lean` leaves before its close (both testers passed, both reads answered), the plant leaves
the tester `t` passed: its head does not hold `v`'s read head `r`, which no read of its head ever writes.

`refutes` reads `TesterFinishes` (`tester_finishes`). `control`: `t` passed, implements nothing, does not merge, and is
complete but for the fence; the copy's finish makes it done and the plant leaves it passed; on #9982's holding case
(`OwnHeadRead.holdingCase`, a task that implements, whose fence the rule keeps) the plant is the copy's finish.
-/

namespace Workflow.Faults.SiblingHeadsWait

open Workflow Workflow.SettleAttest Workflow.AttestHeadScope Workflow.Witnesses.SiblingTesters

/-- One pass of #10082's finish before the scope: the fence read for every task. -/
def oldFinishPass (st : Stepping) : Stepping := Id.run do
  let round := st.s
  let mut st := st
  for t in round.tasks do
    if !implements t || !stepsPassed t then
      continue
    for a in round.evidence do
      if a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass then
        st := tellInputHead st t.id t.passedHead "passed" a.readHead
  let mut i := 0
  for t in round.tasks do
    if t.state != TaskPassed then
      i := i + 1
      continue
    st := queueAttestationRead st round t
    if !inputsDone round.tasks t || !joinedCurrent round.tasks t || !taskAttested round t.id ||
        !attesterCovered round t || !heldAttestationHeads round t || !passedHeadCurrent round t then
      i := i + 1
      continue
    let done := st.s.tasks.getD i default
    st := { st with s.tasks := putTask st.s.tasks i { done with state := TaskDone, wait := "" } }
    i := i + 1
  return st

def oldFinishRounds : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let round := st.s
    let st := oldFinishPass st
    if doneTasks st.s.tasks == doneTasks round.tasks then st else oldFinishRounds fuel st

/-- #10082's finish before the scope. -/
def oldFinishAttested (st : Stepping) : Stepping := oldFinishRounds (st.s.tasks.length + 1) st

/-- Fact 3's state before its close: both testers passed, both reads answered. -/
def routeCase : Stepping := { s := readAnswer (readAnswer p2 1 "rt") 2 "r", effects := [], «at» := 300 }

/-- The control. -/
theorem control :
    (routeCase.s.tasks.getD 1 default).state = TaskPassed ∧ implements (routeCase.s.tasks.getD 1 default) = false ∧
    merges (routeCase.s.tasks.getD 1 default) = false ∧
    CompleteButFence routeCase.s (routeCase.s.tasks.getD 1 default) ∧
    ((finishAttested routeCase).s.tasks.getD 1 default).state = TaskDone ∧
    ((oldFinishAttested routeCase).s.tasks.getD 1 default).state = TaskPassed ∧
    heldAttestationHeads routeCase.s (routeCase.s.tasks.getD 1 default) = false ∧
    (oldFinishAttested OwnHeadRead.holdingCase).s = (finishAttested OwnHeadRead.holdingCase).s ∧
    ((finishAttested OwnHeadRead.holdingCase).s.tasks.getD 1 default).state = TaskDone := by
  decide +kernel

/-- `tester_finishes` refuses the plant: `t` is in the rule's case and the plant leaves it passed. -/
theorem refutes : ¬ TesterFinishes oldFinishAttested := by
  intro h
  obtain ⟨hp, hi, hm, hc, -, hold, -⟩ := control
  have := h routeCase 1 (by decide +kernel) hp hi hm hc
  rw [hold] at this
  exact absurd this (by decide)

/-- info: 'Workflow.Faults.SiblingHeadsWait.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.SiblingHeadsWait.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.SiblingHeadsWait
