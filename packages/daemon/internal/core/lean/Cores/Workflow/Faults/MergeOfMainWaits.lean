import Cores.Workflow.MergesOfMain

/-!
# MergeOfMainWaits: a merge's gate that needs the pull request at the joined head

`oldGate` plants a deliberately invalid gate: it is current only where the task's own pull request stands at its joined
head, the head of its last own pass. A merge of main pushed after that pass moves the pull request and leaves the joined
head, so that gate waits for good, against the carry (`MergesOfMain.GateCarries`).

`refutes` reads `GateCarries` (`MergesOfMain.gate_carries`); `control`: on `passedState carriedPair` (a passed task
joined at `h1`, its pull request open at `h2`, and Dispatch's answer that only merges of main lead from `h1` to `h2`)
the copy's gate is current and the plant's is not.
-/

namespace Workflow.Faults.MergeOfMainWaits

open Workflow Workflow.MergesOfMain

/-- The plant: the joined head not empty, the pull request, where it has one, at that same head, and the read of that
head standing. -/
def oldGate (s : State) (t : Task) : Bool :=
  t.joinedHead != "" && (t.pullState == "" || t.pullHead == t.joinedHead) && readStands s t

/-- The control: only merges of main lead from `a`'s joined head to its pull request's head; the copy's gate is current
on `a`, and the plant's is not. -/
theorem control :
    passedHeadCurrent (passedState carriedPair) (passedTask carriedPair) = true ∧
      oldGate (passedState carriedPair) (passedTask carriedPair) = false := by
  decide +kernel

/-- `gate_carries` refuses the plant. -/
theorem refutes : ¬ GateCarries oldGate := by
  intro h
  obtain ⟨hc, ho⟩ := control
  have := (h (passedState carriedPair) (passedTask carriedPair)).2 ((gate_carries _ _).1 hc)
  rw [ho] at this
  exact Bool.false_ne_true this

/-- info: 'Workflow.Faults.MergeOfMainWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.MergeOfMainWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.MergeOfMainWaits
