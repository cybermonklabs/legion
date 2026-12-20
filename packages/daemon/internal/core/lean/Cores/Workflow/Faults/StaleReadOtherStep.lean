import Cores.Workflow.Witnesses.DoneInputs

/-!
# StaleReadOtherStep: rule 14c that takes a report whose entry is another step's run

`withoutEntryStale` is the copy's `attestationOf` as main stood at cf729ac2 (#11012): the read is held to the entry of
the run `entry` the report is read against, which the route reads, and the entry the report's claim serves is not looked
at. Entries count per issue and role, so a claim's earlier entry can be its run of another task: on `otherTask` the
tester's claim serves entry 1, its run of task `e`, while task `t`'s tester run stands on entry 2. A pass read against
`t`'s run is one entry behind it at the head the pull request stands at, so rule 8 takes it, and `withoutEntryStale` takes
it as `t`'s; the copy refuses it ATTESTATION_STALE_READ (`entryStale`, `otherStepOfEntry`), so `attestationOf_code`
stated over `withoutEntryStale` is false (`refutes`).

`controls`: on `behind`, where `t`'s tester step was entered again and its claim still serves entry 1 of the same step,
the copy and `withoutEntryStale` both take the pass, and its step takes it; a claim that serves no entry (entry 0) is
taken as well, as rule 8 compares it with nothing (INFRA-9239); and the same pass with its read at another head is
refused ATTESTATION_STALE_READ by the copy, by rule 14c and by `withoutEntryStale` alike.
-/

namespace Workflow.Faults.StaleReadOtherStep

open Workflow Workflow.Witnesses.DoneInputs Workflow.AttestRules

/-- The copy's `attestationOf` without `entryStale`, as main stood at cf729ac2. -/
def withoutEntryStale (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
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
      read.attempt != t.joinAttempt || read.head != r.commit || read.inputs != expected) then
    return ([], "ATTESTATION_STALE_READ", "the ancestry read belongs to another entry, attempt or source head; nothing was recorded")
  for «in» in expected do
    if r.commit == "" || !(r.commit == «in».head || t.joinedHead == r.commit && headOf t.joinedInputs «in».key == «in».head ||
        proved) then
      return ([], "ATTESTATION_OLD_HEAD", oldHeadWords r.commit «in».key «in».head)
  return (attestationsKept s t row entry r, "", "")

/-- `integrationOverDone TaskDone` with `t`'s tester step entered again: its run of entry 2 stands beside the run of
entry 1 its claim still serves (Go's `behind`, `core/workflow/step_attest_test.go`). -/
def behind : State :=
  let s := integrationOverDone TaskDone
  { s with runs := s.runs ++
    [{ (default : Run) with task := "t", place := 1, role := Tester, claim := cTester, entry := 2, given := true }] }

/-- `t`'s tester passes at entry 1 at `t1`, the route's read of the run's entry 2 holding `a` at `a1` and `c` at `c1`. -/
def behindPass : Report :=
  { (default : Report) with
    key := "t-pass", claim := cTester, role := Tester, task := "t", generation := 3, serving := 3, entry := 1,
    commit := "t1", verdict := VerdictPass, summary := "tests pass", body := "{\"head\":\"t1\",\"verdict\":\"pass\"}",
    record := "rec-t", version := 1, session := "s-tester",
    read := { task := "t", position := 1, entry := 2, attempt := 1, head := "t1",
              inputs := [{ key := "a", head := "a1" }, { key := "c", head := "c1" }] } }

/-- The same pass from a claim that serves no entry. -/
def servesNone : Report := { behindPass with entry := 0 }

/-- The same pass, its read of another head. -/
def otherHead : Report := { behindPass with read := { behindPass.read with head := "t0" } }

/-- `integrationOverDone TaskDone` with task `e`, whose testing step the tester's claim ran at entry 1, and `t`'s tester
run at entry 2 on the same claim (Go's `otherTask`): the entry the claim serves is `e`'s. -/
def otherTask : State :=
  let s := integrationOverDone TaskDone
  { s with
    tasks := s.tasks ++ [{ (default : Task) with
      id := "e", line := [{ (default : LineStep) with phase := Testing, role := Tester, claim := cTester }], «at» := 1,
      state := TaskDone, passedHead := "e1" }],
    runs := s.runs.map (fun run => if run.task == "t" then { run with entry := 2 } else run) ++
      [{ (default : Run) with task := "e", place := 1, role := Tester, claim := cTester, entry := 1, given := true }] }

/-- `integrationOverDone TaskDone` with `t`'s tester run of entry 0: the boot's open of the run a restore left uncounted
(`record.Store.OpenUncountedStep`), while the claim serves entry 1, which a run of an earlier generation raised. -/
def runZero : State :=
  let s := integrationOverDone TaskDone
  { s with runs := s.runs.map fun run => if run.task == "t" && run.role == Tester then { run with entry := 0 } else run }

/-- The same pass, its read of that run's entry 0. -/
def againstRunZero : Report := { behindPass with read := { behindPass.read with entry := 0 } }

def code (s : State) (r : Report) : String :=
  attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r) (Case.late s r)

def planted (s : State) (r : Report) : String :=
  (withoutEntryStale s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r) (Case.late s r)).2.1

theorem controls :
    (Case.entry behind behindPass).entry = 2 ∧ (Case.entry behind behindPass).movedBack = false ∧
    behindClause true behindPass.commit behind.pullRequest.head false = "" ∧
    code behind behindPass = "" ∧ planted behind behindPass = "" ∧
    (step behind (NewReport 200 behindPass)).2.all (fun f => f.kind != EffectRefuse) = true ∧
    code behind servesNone = "" ∧ planted behind servesNone = "" ∧
    code behind otherHead = "ATTESTATION_STALE_READ" ∧ planted behind otherHead = "ATTESTATION_STALE_READ" ∧
    (step behind (NewReport 200 otherHead)).2.map (fun f => (f.kind, f.refuse.code)) =
      [(EffectRefuse, "ATTESTATION_STALE_READ")] ∧
    code otherTask behindPass = "ATTESTATION_STALE_READ" ∧
    code runZero againstRunZero = "" ∧
    (step runZero (NewReport 200 againstRunZero)).2.all (fun f => f.kind != EffectRefuse) = true := by
  decide +kernel

theorem refutes : ¬ ∀ (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool),
    (withoutEntryStale s t row entry r current late).2.1 = attestCode s t row entry r current late := by
  intro h
  have h1 := h otherTask (Case.task otherTask behindPass) (Case.row otherTask behindPass)
    (Case.entry otherTask behindPass) behindPass (Case.current otherTask behindPass) (Case.late otherTask behindPass)
  revert h1
  decide +kernel

/-- info: 'Workflow.Faults.StaleReadOtherStep.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.StaleReadOtherStep.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.StaleReadOtherStep
