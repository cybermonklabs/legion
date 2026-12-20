import Cores.Workflow.Witnesses.DoneInputs

/-!
# StaleReadRunEntry: rule 14c that holds a read's entry to the entry of the step's run

`withRunEntry` is the copy's `attestationOf` with the comparison the copy no longer makes whole: a proved read is stale
wherever its entry is not the entry of the run `entry` the report is read against. The entry fence takes a report
behind that run on purpose (`behindClause`: a verdict on the head the pull request stands at, of an entry no move back
raised), so that comparison refused every such report at an attesting step, whatever its read proved. The copy takes a
read behind the run (`readEntryStale`) where its entry is above 0 and no run of another step raised it
(`otherStepOfEntry`).

On `behind`, the integration task `t`'s tester step was entered again: its run of entry 2 stands, and its claim still
serves entry 1. `behindPass` passes at entry 1 at `t1`, the head the pull request stands at, its read of entry 1 holding
`t`'s place, its join attempt and the inputs it attests now. The entry fence takes it and rule 14c refuses nothing, so
the copy takes it; `withRunEntry` refuses it ATTESTATION_STALE_READ, so `attestationOf_code` stated over it is false
(`refutes`). `controls`: the copy's step takes `behindPass`; the same report with its read at another head, `t0`, is
refused ATTESTATION_STALE_READ by the copy, by rule 14c and by `withRunEntry` alike; and on `otherTask`, where entry 1
is the claim's run of task `e`, rule 14c refuses `behindPass` too.
-/

namespace Workflow.Faults.StaleReadRunEntry

open Workflow Workflow.Witnesses.DoneInputs Workflow.AttestRules

/-- The copy's `attestationOf`, its stale read also comparing the read's entry with the run's. -/
def withRunEntry (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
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

/-- `t`'s tester passes at entry 1 at `t1`, its read of entry 1 holding `a` at `a1` and `c` at `c1`. -/
def behindPass : Report :=
  { (default : Report) with
    key := "t-pass", claim := cTester, role := Tester, task := "t", generation := 3, serving := 3, entry := 1,
    commit := "t1", verdict := VerdictPass, summary := "tests pass", body := "{\"head\":\"t1\",\"verdict\":\"pass\"}",
    record := "rec-t", version := 1, session := "s-tester",
    read := { task := "t", position := 1, entry := 1, attempt := 1, head := "t1",
              inputs := [{ key := "a", head := "a1" }, { key := "c", head := "c1" }] } }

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

def behindOut : State × List Effect := step behind (NewReport 200 behindPass)

def otherHeadOut : State × List Effect := step behind (NewReport 200 otherHead)

/-- The controls: the report is one entry behind its step's run, at the head the pull request stands at, of an entry no
move back raised, so the entry fence takes it; rule 14c refuses nothing, and the copy's step takes it. The read of
another head is refused ATTESTATION_STALE_READ by the copy's step, by rule 14c and by `withRunEntry`. -/
theorem controls :
    (Case.entry behind behindPass).entry = 2 ∧ behindPass.entry = 1 ∧ (Case.entry behind behindPass).movedBack = false ∧
    behindClause true behindPass.commit behind.pullRequest.head false = "" ∧
    attestCode behind (Case.task behind behindPass) (Case.row behind behindPass) (Case.entry behind behindPass)
      behindPass (Case.current behind behindPass) (Case.late behind behindPass) = "" ∧
    behindOut.2.all (fun f => f.kind != EffectRefuse) = true ∧
    attestCode behind (Case.task behind otherHead) (Case.row behind otherHead) (Case.entry behind otherHead)
      otherHead (Case.current behind otherHead) (Case.late behind otherHead) = "ATTESTATION_STALE_READ" ∧
    (withRunEntry behind (Case.task behind otherHead) (Case.row behind otherHead) (Case.entry behind otherHead)
      otherHead (Case.current behind otherHead) (Case.late behind otherHead)).2.1 = "ATTESTATION_STALE_READ" ∧
    otherHeadOut.2.map (fun f => (f.kind, f.refuse.code)) = [(EffectRefuse, "ATTESTATION_STALE_READ")] ∧
    attestCode otherTask (Case.task otherTask behindPass) (Case.row otherTask behindPass) (Case.entry otherTask behindPass)
      behindPass (Case.current otherTask behindPass) (Case.late otherTask behindPass) = "ATTESTATION_STALE_READ" := by
  decide +kernel

theorem refutes : ¬ ∀ (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool),
    (withRunEntry s t row entry r current late).2.1 = attestCode s t row entry r current late := by
  intro h
  have h1 := h behind (Case.task behind behindPass) (Case.row behind behindPass) (Case.entry behind behindPass)
    behindPass (Case.current behind behindPass) (Case.late behind behindPass)
  revert h1
  decide +kernel

/-- info: 'Workflow.Faults.StaleReadRunEntry.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.StaleReadRunEntry.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.StaleReadRunEntry
