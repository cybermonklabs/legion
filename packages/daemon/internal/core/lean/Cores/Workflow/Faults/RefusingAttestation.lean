import Cores.Workflow.Step

/-!
# RefusingAttestation: #10082's rule 14c with the two refusals of merged work

The copy at #10082's head dd2687611432 refused two current failures of work already on main, 409
FAILED_INPUTS_ON_MAIN, recording nothing: a failure that would send back the step's own task whose work is on main
(`refusingOwnOnMainFailure`), and a failure, not late, every task of which is on main (`onMainFailure` of the names
`attestationReport` settles on). INFRA-3570's spec v129 R7 takes such a failure: it stands and records a defect of each
such task. This module keeps dd2687611432's definitions, verbatim but for their names, for the planted faults that read
them (`Faults/MergedFailureRefusedPlant`, and the historical rule 14c copies of `Faults/MergedHeld`,
`Faults/NoPullRefused`, `Faults/OnMainRefusalSpends` and `Faults/ProgressLinkedRejection`).
-/

namespace Workflow.Faults.RefusingAttestation

open Workflow

/-- dd2687611432's `onMainWords`. -/
def refusingOnMainWords (task : String) (failed : List String) : String :=
  s!"task {task} fails only implementation inputs {fmtStrings failed}, and the own pull request of each is merged, so its work is already on main: " ++
    "the failure is main's, and no return can take that work back. Pass this step, and tell the architect what fails on main. Nothing was recorded."

/-- dd2687611432's `ownOnMainWords`. -/
def refusingOwnOnMainWords (task : String) : String :=
  s!"task {task}'s own pull request is merged to main, so its work is already on main: the failure is main's, and no return can take that work back. " ++
    "Pass this step (a reviewer approves the pull request first, since a review that requests changes fails the step), and tell the architect what fails on main. Nothing was recorded."

/-- dd2687611432's `returnsTask`. -/
def refusingReturnsTask (t : Task) (row : Row) (r : Report) : Bool :=
  (standing t == Testing || standing t == StepPhase) && r.verdict == VerdictFail ||
    standing t == Reviewing && row.decision.state == DecisionChangesRequested

/-- dd2687611432's `ownOnMainFailure`. -/
def refusingOwnOnMainFailure (t : Task) (row : Row) (r : Report) : Bool :=
  onMain t && refusingReturnsTask t row r

/-- dd2687611432's `attestationOf`, with both refusals of merged work. -/
def refusingAttestationOf (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    List Attestation × String × String := Id.run do
  if current && refusingOwnOnMainFailure t row r then
    return ([], "FAILED_INPUTS_ON_MAIN", refusingOwnOnMainWords t.id)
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
    return ([], "FAILED_INPUTS_ON_MAIN", refusingOnMainWords t.id failed)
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

end Workflow.Faults.RefusingAttestation
