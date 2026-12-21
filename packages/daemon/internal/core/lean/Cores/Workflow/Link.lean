import Cores.Workflow.Codec
import Cores.Workflow.Step
import Cores.Workflow.Fact
import Cores.Workflow.Faults.Compare
import Cores.Workflow.DesignOpening

/-!
# `Workflow.Link`: the exports Go's `internal/core/workflow/leancopy` links

`load` decodes the state a comparison starts from; `stepBytes` applies one encoded event to the
state Lean keeps and answers the next state with the encoding of it and the effects; `roundtrip` decodes,
marks and encodes a value of one workflow type for the codec's test. The two fault exports are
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

/-- Takes the four Boolean arguments in Go's order and returns the two Boolean answers.
Variant zero calls the copy; the other variants let the same comparison test exercise the faults. -/
@[export cores_workflow_design_opening]
def designOpeningBytes (kind : UInt32) (b : ByteArray) : Option ByteArray := do
  let (prior, bs) ← Wire.get (α := Bool) b.data.toList
  let (started, bs) ← Wire.get (α := Bool) bs
  let (required, bs) ← Wire.get (α := Bool) bs
  let (approved, bs) ← Wire.get (α := Bool) bs
  guard bs.isEmpty
  let opening ← match kind with
    | 0 => some designOpening
    | 1 => some DesignOpeningFaults.draftCloses
    | 2 => some DesignOpeningFaults.ignoresApproval
    | 3 => some DesignOpeningFaults.ignoresStart
    | _ => none
  let (opened, first) := opening prior started required approved
  pure ⟨(Wire.put opened (Wire.put first [])).toArray⟩

/-- The type numbers of `leancopy`'s `KindState` to `KindAgentWaitIdentity`. -/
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
  | 27 => marked RestingRoot b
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
  | _ => none

end Workflow.Link
