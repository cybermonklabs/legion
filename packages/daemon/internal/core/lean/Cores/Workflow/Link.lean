import Cores.Workflow.Codec
import Cores.Workflow.Step
import Cores.Workflow.Faults.Compare

/-!
# `Workflow.Link`: the exports Go's `internal/core/workflow/leancopy` links

`load` decodes the state a comparison starts from; `stepBytes` applies one encoded event to the
state Lean keeps and answers the next state with the encoding of it and the effects; `roundtrip`
decodes, marks and encodes a value of one workflow type for the codec's test. The two fault exports
are `stepBytes` over the planted comparison faults of `Faults/Compare.lean`.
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

/-- The type numbers of `leancopy`'s `KindState` to `KindWorkPoint`. -/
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
  | _ => none

end Workflow.Link
