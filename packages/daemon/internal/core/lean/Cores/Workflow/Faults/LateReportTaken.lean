import Cores.Workflow.AttestRules
import Cores.Workflow.Step

/-!
# A review of merged inputs is not refused for naming them

The historical refusal rejected a review solely because its failed input was already
on main. The live rule still refuses a report while its attestation waits. Once ready,
the same review records a failed result without returning the input's work.
-/

namespace Workflow.Faults.LateReportTaken

open Workflow AttestRules

/-- The copy's rule 14c without row 7's narrowing: the merged `attestCode`, with its second on-main refusal reading no
`late`. -/
def attestCodeOld (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) : String :=
  if current = true ∧ OwnOnMain t row r then "FAILED_INPUTS_ON_MAIN"
  else if current = true ∧ standing t = Implementing ∧ Settled s.pullRequest r then
    "HANDOFF_NO_PULL_REQUEST"
  else if ¬ (current = true ∧ s.attests = true ∧ isStepPlace t t.«at» = true) then
    if r.failedTasks ≠ [] then "FAILED_TASKS_UNEXPECTED" else ""
  else if namedCode (attestedInputs s t t.«at») row r ≠ "" then namedCode (attestedInputs s t t.«at») row r
  else if r.role = Reviewer ∧ FailedHolds (attestedInputs s t t.«at») row r ∧
      row.decision.state = DecisionApproved then "FAILED_TASKS_NEED_REJECTION"
  else if AllOnMain s (Names (attestedInputs s t t.«at») row r) then "FAILED_INPUTS_ON_MAIN"
  else if attestedInputs s t t.«at» = [] ∧ (stepAt t t.«at»).1.implements = false ∨ late = true then ""
  else if t.wait ≠ "" then "ATTESTATION_WAITING"
  else if (completionInputs s t t.«at»).2 = false then "ATTESTATION_INPUT_RUNNING"
  else if StaleRead t entry r (completionInputs s t t.«at»).1 then "ATTESTATION_STALE_READ"
  else if ∃ i ∈ (completionInputs s t t.«at»).1, OldAt t r i then "ATTESTATION_OLD_HEAD"
  else ""

/-- A review may refuse for an attestation wait, but not because its failed inputs are already on main. -/
def TakesLateReport (code : State → Task → Row → Run → Report → Bool → Bool → String) : Prop :=
  ∀ s t row entry r current late,
    (r.role == Reviewer || (stepAt t t.«at»).1.type == TypeReview || entry.reviewType) = true →
    code s t row entry r current late ≠ "FAILED_INPUTS_ON_MAIN"

/-- `namedCode` never answers FAILED_INPUTS_ON_MAIN: it has four codes of its own. -/
theorem namedCode_ne_onMain (inputs : List String) (row : Row) (r : Report) :
    namedCode inputs row r ≠ "FAILED_INPUTS_ON_MAIN" := by
  unfold namedCode
  repeat' split
  all_goals decide

private theorem attestationReport_ne_onMain (task : String) (inputs failed : List String) (fails : Bool) :
    (attestationReport task inputs failed fails).2.1 ≠ "FAILED_INPUTS_ON_MAIN" := by
  let r : Report := { (default : Report) with
    role := "", verdict := if fails then VerdictFail else VerdictPass, failedTasks := failed }
  have hP : fails = true ↔ Fails default r := by
    cases fails <;> simp [Fails, r, Reviewer, VerdictPass, VerdictFail]
  rcases h : attestationReport task inputs failed fails with ⟨f, c, w⟩
  have h' : attestationReport task inputs r.failedTasks fails = (f, c, w) := h
  change c ≠ "FAILED_INPUTS_ON_MAIN"
  rw [(report_rule h' hP).1]
  exact namedCode_ne_onMain inputs default r

/-- The copy keeps it. -/
theorem attestCode_takes_late : TakesLateReport attestCode := by
  intro s t row entry r current late hreview
  unfold attestCode attestCodeAt
  simp only [hreview, Bool.true_eq_false, Bool.true_or, Bool.true_and, and_false, false_and, ↓reduceIte]
  have hc := attestationReport_ne_onMain t.id (attestedInputs s t t.«at») r.failedTasks
    (r.verdict == VerdictFail || !r.failedTasks.isEmpty)
  generalize attestationReport t.id (attestedInputs s t t.«at») r.failedTasks
    (r.verdict == VerdictFail || !r.failedTasks.isEmpty) = a at hc ⊢
  rcases a with ⟨failed, code, words⟩
  repeat' split <;> first | exact hc | decide

/-! ## ClassifyC's state: the reviewer's late report of a merged input -/

def implStep (claim : String) : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true,
                              type := TypeImplementation }
def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v", attests := true, type := TypeReview }
def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

/-- Input `a` implements, passed at `a1`, its own pull request merged to main after the review returned it. -/
def aTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep "i"], «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }], pullState := PullRequestMerged, pullHead := "a1" }

/-- Integration task `c` attests `a` and waits for its attestation: the review rejected `a` and returned it, and the
reviewer's report arrives after that, with its row still uncompleted (`lateReviewReport`). -/
def cTask : Task :=
  { (default : Task) with
    id := "c", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning, needs := ["a"],
    wait := WaitAttestation, joinedHead := "c1", joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1,
    pullState := PullRequestOpen, pullHead := "c1" }

def reviewerRow : Row :=
  { (default : Row) with
    task := "c", place := 1, role := Reviewer, record := "rec-rev",
    decision := { (default : ReviewDecision) with state := DecisionChangesRequested, head := "c1", body := "fix a" } }

def reviewerRun : Run :=
  { (default : Run) with task := "c", place := 1, role := Reviewer, claim := "v", entry := 1, given := true }

def lateState : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    pullRequest := { (default : PullRequest) with
      state := PullRequestOpen, head := "c1", repo := "o/r", number := 12, task := "c", mergeState := "clean" },
    tasks := [aTask, cTask],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
             reviewerRun],
    rows := [reviewerRow],
    evidence := [{ (default : Attestation) with
                   task := "a", attester := "c", position := 1, entry := 1, attempt := 1, sourceHead := "a1",
                   readHead := "c1", verdict := VerdictFail }] }

/-- The reviewer's report of that review, at `c1`. -/
def lateReport : Report :=
  { (default : Report) with
    key := "rev-late", claim := "v", role := Reviewer, task := "c", generation := 3, serving := 3, entry := 1,
    commit := "c1", verdict := VerdictFail, summary := "review", body := "{\"review\":1}", record := "rec-rev",
    version := 1, session := "s-rev" }

/-- The same review after the task is ready to complete. -/
def currentState : State :=
  { lateState with
    tasks := [aTask, { cTask with
      wait := ""
      joinedInputs := cTask.joinedInputs ++ [{ key := "head:c", head := "c1" }]
      readCompared := [{ key := "a", head := "a1" }]
      readComparedKnown := true }],
    rows := [{ reviewerRow with completed := 50 }] }

/-! ## The facts, the controls and the refutation -/

theorem facts :
    lateReviewReport lateState cTask reviewerRow reviewerRun lateReport = true ∧
    lateReviewReport currentState { cTask with wait := "" } { reviewerRow with completed := 50 } reviewerRun
      lateReport = false ∧
    (¬ OwnOnMain cTask reviewerRow lateReport) ∧
    attestCodeOld lateState cTask reviewerRow reviewerRun lateReport true true = "FAILED_INPUTS_ON_MAIN" ∧
    attestCode lateState cTask reviewerRow reviewerRun lateReport true true = "ATTESTATION_WAITING" := by
  decide +kernel

/-- Waiting refuses the report without a write. A ready review of merged inputs records
the failure and advances without returning the implementation. -/
theorem controls :
    let waiting := step lateState (NewReport 200 lateReport)
    let ready := step currentState (NewReport 200 lateReport)
    waiting.1 = { lateState with lastEffect := lateState.lastEffect + 1 } ∧
    waiting.2.map (fun f => (f.kind, f.refuse.code)) = [(EffectRefuse, "ATTESTATION_WAITING")] ∧
    (ready.1.tasks.getD 1 default).«at» = 2 ∧ (ready.1.tasks.getD 0 default).pass = aTask.pass ∧
    ready.2.any (fun f => f.kind == EffectEndStep && f.step.role == Reviewer && f.step.result == ResultFailed &&
      f.step.returnedTo == 0) = true ∧
    attestCode currentState (currentState.tasks.getD 1 default) { reviewerRow with completed := 50 } reviewerRun lateReport
      true false = "" ∧
    attestCodeOld currentState { cTask with wait := "" } { reviewerRow with completed := 50 } reviewerRun lateReport
      true false = "FAILED_INPUTS_ON_MAIN" ∧
    attestCode { lateState with tasks := [{ aTask with pullState := PullRequestOpen }, cTask] } cTask reviewerRow
      reviewerRun lateReport true true = "ATTESTATION_WAITING" ∧
    attestCodeOld { lateState with tasks := [{ aTask with pullState := PullRequestOpen }, cTask] } cTask reviewerRow
      reviewerRun lateReport true true = "" := by
  repeat' apply And.intro
  all_goals decide +kernel

/-- The historical refusal returns the prohibited code for an actual review. -/
theorem refutes : ¬ TakesLateReport attestCodeOld := by
  intro h
  exact h lateState cTask reviewerRow reviewerRun lateReport true true (by decide) facts.2.2.2.1

/-- info: 'Workflow.Faults.LateReportTaken.attestCode_takes_late' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attestCode_takes_late
/-- info: 'Workflow.Faults.LateReportTaken.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.LateReportTaken.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.LateReportTaken.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.LateReportTaken
