import Cores.Workflow.ApprovalKept
import Cores.Workflow.Witnesses.Round

/-!
# ApprovalLineWritten: a writer of a task's line breaks the approval's frame

Since S3's Go c2101c3a `tellMerger` merges a line with no reviewer's step whatever the approval reads (Go
`core/workflow/approval.go:150` and `:156`), so `ApprovalKept.lean`'s frame `Ak` keeps the lines of the walk's input
(`LinesOk`): no function of the step writes a task's line, and a merge on no stands only on a line of the input with no
reviewer's step (`MarkOk`). The planted fault is a writer that does write a task's line: it gives the reviewer's step of
the task's line the implementer's role. The task's merger is then told merge with the approval reading no, on a line
that had a reviewer's step.

Task `a` of `Witnesses/Round.lean` at its merge (3), its own pull request `acme/app#7` open at `h2`, the approval
reading no.

- `KeepsFrame`: a writer of the stepping keeps every frame `Ak` holds before it.
- `fires`: the planted writer leaves a task on a line that is not the input's (`LinesOk` fails), and the merger told
  merge on no. `refutes`: the planted writer breaks `KeepsFrame`.
- `control`: the copy's writer of the task (`clearReruns`) meets it; `control_here`: on the same state it keeps the
  input's lines, and the merger is told nothing (a never-reset no, `approval.go:151-155`).
-/

namespace Workflow.Faults.ApprovalLineWritten

open Workflow Workflow.Witnesses.Round

/-- The planted writer: the task at `ti` written back with its reviewer's step given the implementer's role. -/
def unreview (st : Stepping) (ti : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  let line := t.line.map fun step => if step.role == Reviewer then { step with role := Implementer } else step
  { st with s.tasks := putTask st.s.tasks ti { t with line } }

/-- A writer of the stepping keeps every frame `Ak` holds before it. -/
def KeepsFrame (w : Stepping → Nat → Stepping) : Prop :=
  ∀ (A : Frame) (st : Stepping) (ti : Nat), Ak A st → Ak A (w st ti)

/-- Task `a` at its merge, the approval reading no. -/
def reviewed : State := atMerge (approval false)

/-- The fault fires: the written task stands on a line that is not the input's, and its merger is told merge on no. -/
theorem fires :
    ¬ LinesOk (Frame.of reviewed).lines (unreview (stepping reviewed) 0).s.tasks ∧
      (tellMerger (unreview (stepping reviewed) 0) 0).s.pullRequest.mergerTold = "merge@h2" ∧
      (tellMerger (unreview (stepping reviewed) 0) 0).s.pullRequest.approval.yes = false := by
  refine ⟨?_, by decide +kernel⟩
  unfold LinesOk LineOk
  decide +kernel

/-- CLOSED: `KeepsFrame` refuses the planted writer. -/
theorem refutes : ¬ KeepsFrame unreview := fun h => fires.1 (h _ _ 0 (ak_init reviewed 300)).2.2

/-- The control: the copy's writer of the task's reruns keeps the frame. -/
theorem control : KeepsFrame clearReruns := fun _ _ _ h => Ak.clearReruns h

/-- The control on the same state: the copy's writer keeps the input's lines, and the merger is told nothing. -/
theorem control_here :
    LinesOk (Frame.of reviewed).lines (clearReruns (stepping reviewed) 0).s.tasks ∧
      (tellMerger (clearReruns (stepping reviewed) 0) 0).s.pullRequest.mergerTold = "" := by
  refine ⟨?_, by decide +kernel⟩
  unfold LinesOk LineOk
  decide +kernel

/-- info: 'Workflow.Faults.ApprovalLineWritten.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ApprovalLineWritten.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ApprovalLineWritten.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ApprovalLineWritten.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.ApprovalLineWritten
