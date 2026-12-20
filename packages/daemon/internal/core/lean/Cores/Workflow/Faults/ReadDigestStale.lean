import Cores.Workflow.Main9982Rules
import Cores.Workflow.Witnesses.Main9982

/-!
# ReadDigestStale: the read's digest is an input of a completion

Main's merged #9982 (22fa0ba1, `record/attestations.go:121`): a step's completion inputs leave out the key
`read:<task>`, the digest of the inputs the read of the task's own head compared, as they leave out `head:` and
`attestation:` keys. The copy before dropped only those two (`oldCompletionInputs`). Once main's record writes
`read:<task>` beside a read's answer, the plant keeps it among the inputs a completion of the task's next step is held
to, the completion route's proof does not hold it, and the report is refused `ATTESTATION_STALE_READ` (the comparison's
probe P3, `Witnesses.Main9982.read_digest_is_no_input`).

`refutes` reads `CompletionReadsNoDigest` (`Main9982Rules.completion_reads_no_digest`); `control`: on Go's
`mergingTask` with `read:m`, the copy's inputs are `m@m1` with or without the key, and the plant's hold `read:m`.
-/

namespace Workflow.Faults.ReadDigestStale

open Workflow Workflow.Main9982Rules Workflow.Witnesses.Main9982

/-- The copy's `completionInputs` before main's 22fa0ba1: it drops `attestation:` and `head:` keys only. -/
def oldCompletionInputs (s : State) (t : Task) (place : Int64) : List Input × Bool := Id.run do
  let mut inputs : List Input := []
  if implements t then
    for «in» in t.joinedInputs do
      if !("attestation:".toList.isPrefixOf «in».key.toList) && !("head:".toList.isPrefixOf «in».key.toList) then
        inputs := inputs ++ [«in»]
  else
    let (joined, ready) := joinInputs s.tasks t
    inputs := joined
    if !ready then
      return ([], false)
  for id in attestedInputs s t place do
    let (input, _) := taskOf s.tasks id
    if input.passedHead == "" || id != t.id && !stepsPassed input then
      return ([], false)
    inputs := putInput inputs { key := id, head := input.passedHead }
  return (inputs, true)

/-- `m` of Go's `mergingTask`, its record holding the read's answer and digest. -/
def mDigest : Task := (merging withDigest).tasks.getD 0 default

/-- The control: the copy's inputs of `m`'s testing step are `m@m1` with or without the digest; the plant's hold
`read:m`, and change without it. -/
theorem control :
    completionInputs (merging withDigest) mDigest 2 = ([{ key := "m", head := "m1" }], true) ∧
    completionInputs (merging withDigest) (dropDigest mDigest) 2 = ([{ key := "m", head := "m1" }], true) ∧
    oldCompletionInputs (merging withDigest) mDigest 2 =
      ([{ key := "m", head := "m1" }, { key := "read:m", head := "digest-m" }], true) ∧
    oldCompletionInputs (merging withDigest) mDigest 2 ≠
      oldCompletionInputs (merging withDigest) (dropDigest mDigest) 2 := by
  decide +kernel

/-- `completion_reads_no_digest` refuses the plant. -/
theorem refutes : ¬ CompletionReadsNoDigest oldCompletionInputs := by
  intro h
  exact control.2.2.2 (h (merging withDigest) mDigest 2)

/-- info: 'Workflow.Faults.ReadDigestStale.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ReadDigestStale.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.ReadDigestStale
