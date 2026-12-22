import Cores.Workflow.S6Cases

/-!
# S6RetellPassed: a later tell of a retro hold that forgets the move that held the parent

The copy's settle before `retroHeldMovedBack` was read by the re-tell: the release pass tells a hold that holds a parent
for the same run in the words of the pass of its last step, whatever move held it. `fires` is the plant after the
merger's move back out of merging (`S6Cases.retold`): the settle after the child's leave tells the open child's hold as a
pass. `control` is the copy on the same settle: it tells the move back. `refutes`: the plant does not answer the words of
`S6Cases.moved_back_hold_told`.
-/

namespace Workflow.Faults.S6RetellPassed

open Workflow Workflow.Witness Workflow.S6Cases

/-- The copy's `releaseHeldRetro`, whose re-tell words the hold as the pass of the task's last step. -/
def releasePassed (st : Stepping) : Stepping := Id.run do
  if st.s.outOfWorkflow || st.s.lingers || st.s.treeWaits then
    return st
  let mut st := st
  for ti in [0:st.s.tasks.length] do
    let t := st.s.tasks.getD ti default
    if !(stepAt t t.«at»).2 || t.state != TaskHeldForChildren then
      continue
    if !(heldBefore t).2 then
      continue
    let (hold, holds) := retroHoldOf st.s t
    if holds then
      st := holdRetro st ti { t with retroHeldMovedBack := false } hold default
      continue
    let t := { t with state := TaskRunning, retroHeldMovedBack := false }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := { st with s.movedAt := st.«at» }
    st := enter st t false (lastReport st.s t) "" default
  return st

/-- The copy's `settle` with that release pass: the release of the waits for a verifying first, then the attestation
settle, the run end, that release pass, the carried joins and the return pass. -/
def settle (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := returnLacking (joinCarried (releasePassed (endOverRuns (settleAttestations (releaseVerifying st)) none)))
  (st.s, st.effects)

/-- The copy, but a settle's later tell of a retro hold words it as a pass. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventSettle then settle s e.«at» else Workflow.step s e

/-- The open child's hold, told as the pass of the parent's last step. -/
def passedOpenWords : String :=
  "L-7 passed its last step, and Legion holds it before its retro while these Dispatch children of it are open: " ++
    "L-11 (backlog). A parent is accepted after its children, a child that runs as a tree of its own included: run " ++
    "each one to done, releasing one that was never released. A child of another project is not yours to release or " ++
    "end: it runs as the top of a tree of its own, in its own project, once it has the legion label, and its own " ++
    "architect or a person moves it. A child that runs as a tree of its own is moved by its own architect or a person. " ++
    heldParentRetroStarts ++ " " ++ endChildWords

/-- The plant tells the same run's second hold as a pass. -/
theorem fires : heldNoticeWords (step childLeft (NewSettle 300)).2 = [passedOpenWords] := by
  decide +kernel

/-- The control: the copy tells it as the move back that held the parent. -/
theorem control : heldNoticeWords (Workflow.step childLeft (NewSettle 300)).2 = [movedBackOpenWords] := by
  decide +kernel

/-- CLOSED: the plant does not answer the second notice of `moved_back_hold_told`. -/
theorem refutes : heldNoticeWords (step childLeft (NewSettle 300)).2 ≠ [movedBackOpenWords] := by
  decide +kernel

/-- info: 'Workflow.Faults.S6RetellPassed.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.S6RetellPassed.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.S6RetellPassed.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.S6RetellPassed
