import Cores.Workflow.AttestRules
import Cores.Workflow.Witnesses.Main9982

/-!
# ReadEntryOfClaim: the ancestry read is held to the entry the claim serves

The planted fault of `attestationOf` before INFRA-9239's cf729ac2 (#11012), which S3's Go takes at 20f9ea3c
(`core/workflow/attest.go:631-635`): the stale-read check also refused a read whose entry is not the entry the
report's claim serves (`read.entry != r.entry`). The completion route's ancestry read names the entry of the run the
completion is of, so a claim still on the entry before (a run raised under it since) had its completion refused
`ATTESTATION_STALE_READ`. Since cf729ac2 the read is held to the run's entry alone (`read.entry != entry.entry`).

On Go's `mergingTask` (`Witnesses/Main9982.lean`: `m` at its testing step, its read proving `m@m1`) with the tester's
run raised to entry 2, the report's claim still serving entry 1 and its read naming entry 2:

- `CodeIsRule`: an `attestationOf` refuses with the code of doc.go rule 14c (`AttestRules.attestCode`).
- `fires`: the old function refuses the completion `ATTESTATION_STALE_READ`, where the rule refuses nothing.
- `refutes`: the old function breaks `CodeIsRule`; `control`: the copy meets it (`AttestRules.attestationOf_code`).
- `control_here`: the copy takes the completion, keeping the evidence of `m`; and a read that names the claim's entry
  1, not the run's, is still stale in the copy.
-/

namespace Workflow.Faults.ReadEntryOfClaim

open Workflow Workflow.AttestRules Workflow.Witnesses.Main9982

/-- The copy's `attestationOf` before cf729ac2: the read is also held to the entry the claim serves. -/
def attestationOfOld (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    List Attestation × String × String := Id.run do
  if current && ownOnMainFailure t row r then
    return ([], "FAILED_INPUTS_ON_MAIN", ownOnMainWords t.id)
  if current && implementsOnSettledPullRequest s t r then
    return ([], "HANDOFF_NO_PULL_REQUEST", settledPullRequestWords t.id r.commit s.pullRequest)
  if !current || !s.attests || !isStepPlace t t.«at» then
    if r.failedTasks.length > 0 then
      return ([], "FAILED_TASKS_UNEXPECTED", failedTasksUnexpectedWords)
    return ([], "", "")
  let inputs := attestedInputs s t t.«at»
  let fails := r.verdict == VerdictFail ||
    r.role == Reviewer && (r.failedTasks.length > 0 || row.decision.state == DecisionChangesRequested)
  let (failed, code, words) := attestationReport t.id inputs r.failedTasks fails
  if code != "" then
    return ([], code, words)
  else if r.role == Reviewer && failed.length > 0 && row.decision.state == DecisionApproved then
    return ([], "FAILED_TASKS_NEED_REJECTION", failedNeedRejectionWords)
  else if !late && onMainFailure s failed then
    return ([], "FAILED_INPUTS_ON_MAIN", onMainWords t.id failed)
  else if inputs.length == 0 && !(stepAt t t.«at»).1.implements || late then
    return ([], "", "")
  else if t.wait != "" then
    return ([], "ATTESTATION_WAITING", attestationWaitingWords)
  let (expected, ready) := completionInputs s t t.«at»
  if !ready then
    return ([], "ATTESTATION_INPUT_RUNNING", inputRunningWords)
  let read := r.read
  let proved := read.head != ""
  if proved && (read.task != t.id || read.position != t.«at» || read.entry != entry.entry || read.entry != r.entry ||
      read.attempt != t.joinAttempt || read.head != r.commit || read.inputs != expected) then
    return ([], "ATTESTATION_STALE_READ", staleReadWords)
  for «in» in expected do
    if r.commit == "" || !(r.commit == «in».head || t.joinedHead == r.commit && headOf t.joinedInputs «in».key == «in».head ||
        proved) then
      return ([], "ATTESTATION_OLD_HEAD", oldHeadWords r.commit «in».key «in».head)
  return (attestationsKept s t row entry r, "", "")

/-- An `attestationOf` refuses with the code of doc.go rule 14c (`attestCode`). -/
def CodeIsRule (f : State → Task → Row → Run → Report → Bool → Bool → List Attestation × String × String) : Prop :=
  ∀ s t row entry r current late, (f s t row entry r current late).2.1 = attestCode s t row entry r current late

/-- Go's `mergingTask` with the record's read answer alone. -/
def s0 : State := merging withoutDigest

/-- `m`, at its testing step (2). -/
def m : Task := s0.tasks.getD 0 default

/-- The tester's run at 2, raised to entry 2 since the claim took entry 1. -/
def run2 : Run :=
  { (default : Run) with task := "m", place := 2, role := Tester, claim := "LEG-7/tester", entry := 2, given := true }

/-- The tester's pass at `m1`: its claim still serves entry 1, and the route's read names the run's entry, 2. -/
def onRunEntry : Report := { mReport with entry := 1, read := { mReport.read with entry := 2 } }

/-- The same pass with a read that names the claim's entry, 1, not the run's. -/
def onClaimEntry : Report := { mReport with entry := 1, read := { mReport.read with entry := 1 } }

/-- The fault fires: the old function refuses the pass `ATTESTATION_STALE_READ`, where the rule refuses nothing. -/
theorem fires :
    (attestationOfOld s0 m default run2 onRunEntry true false).2.1 = "ATTESTATION_STALE_READ" ∧
      attestCode s0 m default run2 onRunEntry true false = "" := by
  decide +kernel

/-- CLOSED: `CodeIsRule` refuses the old function. -/
theorem refutes : ¬ CodeIsRule attestationOfOld := fun h => by
  have e := h s0 m default run2 onRunEntry true false
  rw [fires.1, fires.2] at e
  exact absurd e (by decide)

/-- The control: the copy refuses with the rule's code (`attestationOf_code`). -/
theorem control : CodeIsRule attestationOf := attestationOf_code

/-- The control on the same state: the copy takes the pass and keeps `m`'s evidence; a read that names the claim's
entry, not the run's, is still stale. -/
theorem control_here :
    (attestationOf s0 m default run2 onRunEntry true false).2.1 = "" ∧
      (attestationOf s0 m default run2 onRunEntry true false).1.map (·.task) = ["m"] ∧
      (attestationOf s0 m default run2 onClaimEntry true false).2.1 = "ATTESTATION_STALE_READ" := by
  decide +kernel

/-- info: 'Workflow.Faults.ReadEntryOfClaim.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ReadEntryOfClaim.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ReadEntryOfClaim.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ReadEntryOfClaim.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.ReadEntryOfClaim
