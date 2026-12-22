import Cores.Workflow.Codec
import Cores.Workflow.Step
import Cores.Workflow.Fact
import Cores.Workflow.Faults.Compare
import Cores.Workflow.ChildStart
import Cores.Workflow.ParentStatus
import Cores.Workflow.TreeClose

/-!
# `Workflow.Link`: the exports Go's `internal/core/workflow/leancopy` links

`load` decodes the state a comparison starts from; `stepBytes` applies one encoded event to the
state Lean keeps and answers the next state with the encoding of it and the effects; `roundtrip` decodes,
marks and encodes a value of one workflow type for the codec's test. The three fault exports are
`stepBytes` over the planted comparison faults of `Faults/Compare.lean`.
-/

namespace Workflow.Link

open Codec

@[export cores_workflow_load]
def load (b : ByteArray) : Option State := decode b

/-- The step's answer over bytes: the next state, kept by Go's handle, and `put next (put effects [])`. -/
def answer (stepFn : State → Event → State × List Effect) (s : State) (b : ByteArray) :
    Option (State × ByteArray) :=
  (decode (α := Event) b).map fun e =>
    let (next, effects) := stepFn s e
    (next, ⟨(Wire.put next (Wire.put effects [])).toArray⟩)

@[export cores_workflow_step]
def stepBytes (s : State) (b : ByteArray) : Option (State × ByteArray) := answer step s b

@[export cores_workflow_step_fault_moved_at]
def stepMovedAtBytes (s : State) (b : ByteArray) : Option (State × ByteArray) :=
  answer Faults.Compare.stepMovedAt s b

@[export cores_workflow_step_fault_moved_back]
def stepMovedBackBytes (s : State) (b : ByteArray) : Option (State × ByteArray) :=
  answer Faults.Compare.stepMovedBack s b

@[export cores_workflow_step_fault_unspent_dropped]
def stepUnspentDroppedBytes (s : State) (b : ByteArray) : Option (State × ByteArray) :=
  answer Faults.Compare.stepUnspentDropped s b

/-- The copy's models of a read, by `kind`, from the encoding of the state and a task's id, then:
- kind 0, the answer's inputs, the digest and the compared inputs' value: the task the engine's write of a read's
  answer leaves (`answeredTask`, `Fact.lean`);
- kind 1 or 2, nothing more: the task as the loader leaves a digest-only read of it (`loadedDigestOnly`), the digest
  of its found inputs being the read's (1) or not (2).
Each answers the task encoded; none where the bytes are no such encoding or the state holds no task of that id. The
export has the round trip's shape, so Go calls it through `leanlink.Module.RoundTrip`. -/
@[export cores_workflow_read_answer]
def readAnswerBytes (kind : UInt32) (b : ByteArray) : Option ByteArray := do
  let (s, bs) ← Wire.get (α := State) b.data.toList
  let (id, bs) ← Wire.get (α := String) bs
  let t ← s.tasks.find? (·.id == id)
  if kind == 1 || kind == 2 then
    guard bs.isEmpty
    return encode (Progress.loadedDigestOnly t (kind == 1))
  let (inputs, bs) ← Wire.get (α := List Input) bs
  let (digest, bs) ← Wire.get (α := String) bs
  let (compared, bs) ← Wire.get (α := String) bs
  guard bs.isEmpty
  pure (encode (Progress.answeredTask s t inputs digest compared))

/-- The round-trip convention carries a phase and two booleans in, and the decision word out. -/
@[export cores_workflow_child_todo]
def childTodoBytes (_kind : UInt32) (b : ByteArray) : Option ByteArray := do
  let (phase, bs) ← Wire.get (α := String) b.data.toList
  let (byArchitect, bs) ← Wire.get (α := Bool) bs
  let (inWorkflow, bs) ← Wire.get (α := Bool) bs
  guard bs.isEmpty
  let result := match ChildStart.childTodoOf phase byArchitect inWorkflow with
    | .firstStart => "first_start"
    | .keep => "keep"
    | .observe => "observe"
    | .reenter => "reenter"
  pure (encode result)

/-- Reads the five Go arguments and returns the decision's string. Nonzero variants exercise the
faults through the same comparison as the copy. -/
@[export cores_workflow_parent_status]
def parentStatusBytes (kind : UInt32) (b : ByteArray) : Option ByteArray := do
  let (own, bs) ← Wire.get (α := Bool) b.data.toList
  let (graph, bs) ← Wire.get (α := Bool) bs
  let (descendants, bs) ← Wire.get (α := Bool) bs
  let (checks, bs) ← Wire.get (α := Bool) bs
  let (done, bs) ← Wire.get (α := Bool) bs
  guard bs.isEmpty
  let decide ← match kind with
    | 0 => some decideParentStatus
    | 1 => some ParentStatusFaults.doneWithOpenDescendant
    | 2 => some ParentStatusFaults.doneWithUnknownGraph
    | _ => none
  pure (encode (decide own graph descendants checks done).wireName)

@[export cores_workflow_incomplete_subtree]
def incompleteSubtreeBytes (kind : UInt32) (b : ByteArray) : Option ByteArray := do
  let (childDone, bs) ← Wire.get (α := Bool) b.data.toList
  let (subtreeDone, bs) ← Wire.get (α := Int64) bs
  let (subtreeTotal, bs) ← Wire.get (α := Int64) bs
  guard bs.isEmpty
  let incomplete ← match kind with
    | 0 => some incompleteSubtree
    | 1 => some ParentStatusFaults.ignoresIncompleteSubtree
    | _ => none
  pure (encode (incomplete childDone subtreeDone.toInt subtreeTotal.toInt))

/-- Kind 0 reads the two tree-close inputs; kind 1 reads whether the child's tree is live. -/
@[export cores_workflow_tree_close]
def treeCloseBytes (kind : UInt32) (b : ByteArray) : Option ByteArray := do
  let (flag, bs) ← Wire.get (α := Bool) b.data.toList
  match kind with
  | 0 =>
    let (checkOpen, bs) ← Wire.get (α := Bool) bs
    guard bs.isEmpty
    pure (encode (treeCloseOf flag checkOpen))
  | 1 =>
    guard bs.isEmpty
    pure (encode (childRequestOf flag))
  | _ => none

/-- The type numbers of `leancopy`'s `KindState` to `KindReadForward`. -/
@[export cores_workflow_roundtrip]
def roundtrip (kind : UInt32) (b : ByteArray) : Option ByteArray :=
  match kind with
  | 0 => marked State b
  | 1 => marked PullRequest b
  | 2 => marked Task b
  | 3 => marked LineStep b
  | 4 => marked Run b
  | 5 => marked Row b
  | 6 => marked Applied b
  | 7 => marked Owed b
  | 8 => marked Event b
  | 9 => marked Report b
  | 10 => marked Effect b
  | 11 => marked Owe b
  | 12 => marked Handoff b
  | 13 => marked Notice b
  | 14 => marked Refusal b
  | 15 => marked WorkPoint b
  | 16 => marked MergerReceipt b
  | 17 => marked Attestation b
  | 18 => marked Told b
  | 19 => marked MergeForward b
  | 20 => marked LandedMergeForward b
  | 21 => marked Push b
  | 22 => marked ReviewDecision b
  | 23 => marked DeferredStuck b
  | 24 => marked StuckTold b
  | 25 => marked ChildrenWait b
  | 26 => marked OpenChild b
  | 28 => marked Input b
  | 29 => marked ReviewRead b
  | 30 => marked AttestationRead b
  | 31 => marked PullRequestEvent b
  | 32 => marked StepRecord b
  | 33 => marked PullRequestKey b
  | 34 => marked Tell b
  | 35 => marked LateReview b
  | 36 => marked ReadInputs b
  | 37 => marked Join b
  | 38 => marked Message b
  | 39 => marked FailedInput b
  | 40 => marked AgentOccupant b
  | 41 => marked AgentWaiter b
  | 42 => marked AgentWaitIdentity b
  | 43 => marked Forward b
  | 44 => marked ReadForward b
  | _ => none

end Workflow.Link
