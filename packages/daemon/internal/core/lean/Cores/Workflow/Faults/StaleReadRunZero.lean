import Cores.Workflow.Faults.StaleReadOtherStep

/-!
# StaleReadRunZero: rule 14c that compares a report's entry with a run whose start raised none

`withRunZeroCompared` is the copy's `attestationOf` with `entryStale` reading the run's entry even where it is 0. A
rollback's roll forward marks a run uncounted and the boot opens a run of entry 0 in its place, while the claim still
serves the entry the ended run raised. On `runZero` the tester's claim serves entry 1 and `t`'s tester run stands on
entry 0; the copy takes the pass read against that run (rule 8 compares entry 0 with nothing, and so does rule 14c),
and `withRunZeroCompared` refuses it ATTESTATION_STALE_READ at every try, so `attestationOf_code` stated over it is
false (`refutes`). `controls`: the copy takes the pass on `runZero` and its step takes it, while the plant refuses it;
on `behind`, a run of entry 2, the copy and the plant both take the pass of entry 1.
-/

namespace Workflow.Faults.StaleReadRunZero

open Workflow Workflow.Witnesses.DoneInputs Workflow.AttestRules Workflow.Faults.StaleReadOtherStep

/-- `entryStale` without its guard on the run's entry. -/
def entryStaleRunZero (runs : List Run) (run : Run) (r : Report) : Bool :=
  r.entry != 0 && r.entry != run.entry && !(r.entry < run.entry && !(otherStepOfEntry runs r r.entry run).2.2)

/-- The copy's `attestationOf`, its stale read comparing the report's entry with a run of entry 0. -/
def withRunZeroCompared (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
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
  if proved && (read.task != t.id || read.position != t.«at» || read.entry != entry.entry ||
      entryStaleRunZero s.runs entry r || read.attempt != t.joinAttempt || read.head != r.commit ||
      read.inputs != expected) then
    return ([], "ATTESTATION_STALE_READ", staleReadWords s.runs t entry r expected)
  for «in» in expected do
    if r.commit == "" || !(r.commit == «in».head || t.joinedHead == r.commit && headOf t.joinedInputs «in».key == «in».head ||
        proved) then
      return ([], "ATTESTATION_OLD_HEAD", oldHeadWords r.commit «in».key «in».head)
  return (attestationsKept s t row entry r, "", "")

def plantedRunZero (s : State) (r : Report) : String :=
  (withRunZeroCompared s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r) (Case.late s r)).2.1

theorem controls :
    code runZero againstRunZero = "" ∧
    (step runZero (NewReport 200 againstRunZero)).2.all (fun f => f.kind != EffectRefuse) = true ∧
    plantedRunZero runZero againstRunZero = "ATTESTATION_STALE_READ" ∧
    code behind behindPass = "" ∧ plantedRunZero behind behindPass = "" := by
  decide +kernel

theorem refutes : ¬ ∀ (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool),
    (withRunZeroCompared s t row entry r current late).2.1 = attestCode s t row entry r current late := by
  intro h
  have h1 := h runZero (Case.task runZero againstRunZero) (Case.row runZero againstRunZero)
    (Case.entry runZero againstRunZero) againstRunZero (Case.current runZero againstRunZero)
    (Case.late runZero againstRunZero)
  revert h1
  decide +kernel

/-- info: 'Workflow.Faults.StaleReadRunZero.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.StaleReadRunZero.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.StaleReadRunZero
