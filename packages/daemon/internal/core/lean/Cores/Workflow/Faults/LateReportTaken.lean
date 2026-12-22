import Cores.Workflow.AttestRules
import Cores.Workflow.Step

/-!
# LateReportTaken: a late report of merged work is taken, as main takes it

LEGION's decision of 2026-12-18 17:14Z (INFRA-3570): the cutover changes nothing main does, so row 7's refusal of a
LATE report of merged work is not in it. Main takes such a report: a late attestation report keeps no evidence
(`workflow/attestation.go:43-45` at main 689380f4, `completionAttestations` returning `nil, nil` where
`intake.LateAttestationReport` holds), and `onMainFailure` reads that evidence (`:510-529`), whose `failureOnMain`
answers false for an empty list (`:182-188`). ClassifyC's row 5a.1 measured the difference the refusal added:
`TestRows78LateReportOfMergedInputIsTaken` passes on main 689380f4 and on 104a8d82^, and fails on 104a8d82 and
5c204dbd with "409 FAILED_INPUTS_ON_MAIN task c fails only implementation inputs [a]"
(`local/classify-ClassifyC.md`, row 5a.1).

`attestCodeOld` is the copy's rule 14c without this change: the merged `attestCode` (with held completion's `Settled`
handoff clause, LEGION 2026-12-18 09:36Z and 15:40Z) with only row 7's clause reverted, so its second
FAILED_INPUTS_ON_MAIN branch reads no `late`, as at `infra-6532/cutover-copy-1-on-main` 498990ec and on the shared
follow-up `infra-6532/row7-late-refusal`. `TakesLateReport` states the narrowed rule over any such code function. The
copy keeps it; the old one does not, at the state ClassifyC measured.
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
  else if StaleRead s.runs t entry r (completionInputs s t t.«at»).1 then "ATTESTATION_STALE_READ"
  else if ∃ i ∈ (completionInputs s t t.«at»).1, OldAt t r i then "ATTESTATION_OLD_HEAD"
  else ""

/-- A late report is never refused for the work its failure NAMES: where it would not send the task itself back
(`OwnOnMain`, the refusal LEGION's rule of 2026-12-17 22:52Z keeps, on which `MergedNeverBack` rests), the code of a
late report is not FAILED_INPUTS_ON_MAIN (LEGION 2026-12-18 17:14Z). -/
def TakesLateReport (code : State → Task → Row → Run → Report → Bool → Bool → String) : Prop :=
  ∀ s t row entry r current, ¬ OwnOnMain t row r → code s t row entry r current true ≠ "FAILED_INPUTS_ON_MAIN"

/-- `namedCode` never answers FAILED_INPUTS_ON_MAIN: it has four codes of its own. -/
theorem namedCode_ne_onMain (inputs : List String) (row : Row) (r : Report) :
    namedCode inputs row r ≠ "FAILED_INPUTS_ON_MAIN" := by
  unfold namedCode
  repeat' split
  all_goals decide

/-- The copy keeps it. -/
theorem attestCode_takes_late : TakesLateReport attestCode := by
  intro s t row entry r current hown
  unfold attestCode
  repeat' split
  all_goals first
    | rfl
    | exact namedCode_ne_onMain _ _ _
    | (rename_i h; exact absurd h.2 hown)
    | (rename_i h; exact absurd h.1 (by decide))
    | (intro h; exact absurd h (by decide))
    | decide
    | simp_all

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
    attestationTargets := some ["a"],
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
    commit := "c1", summary := "review", body := "{\"review\":1}", record := "rec-rev",
    version := 1, session := "s-rev" }

/-- The control: the same state with the row completed, so the report is not late and the refusal still holds. -/
def currentState : State :=
  { lateState with
    tasks := [aTask, { cTask with wait := "" }],
    rows := [{ reviewerRow with completed := 50 }] }

/-! ## The facts, the controls and the refutation -/

theorem facts :
    lateReviewReport lateState cTask reviewerRow reviewerRun lateReport = true ∧
    lateReviewReport currentState { cTask with wait := "" } { reviewerRow with completed := 50 } reviewerRun
      lateReport = false ∧
    (¬ OwnOnMain cTask reviewerRow lateReport) ∧
    attestCodeOld lateState cTask reviewerRow reviewerRun lateReport true true = "FAILED_INPUTS_ON_MAIN" ∧
    attestCode lateState cTask reviewerRow reviewerRun lateReport true true = "" := by
  decide +kernel

/-- The controls: the copy takes the late report, whose step records it, asks the read of `c`'s own head (no read of it
stands for the inputs it needs now, main's #9982 rule 2: `c` holds no `head:c`) and rejoins the task with no refusal;
the same state with the row completed is still refused, by the copy as by the old rule, and the step refuses it; and
with `a`'s pull request open the late report is taken by both. -/
theorem controls :
    ((step lateState (NewReport 200 lateReport)).2.map (·.kind)) = [EffectReportStep, EffectReadInputs, EffectJoin] ∧
    ((step currentState (NewReport 200 lateReport)).2.map (fun f => (f.kind, f.refuse.code))) =
      [(EffectRefuse, "FAILED_INPUTS_ON_MAIN")] ∧
    attestCode currentState { cTask with wait := "" } { reviewerRow with completed := 50 } reviewerRun lateReport
      true false = "FAILED_INPUTS_ON_MAIN" ∧
    attestCodeOld currentState { cTask with wait := "" } { reviewerRow with completed := 50 } reviewerRun lateReport
      true false = "FAILED_INPUTS_ON_MAIN" ∧
    attestCode { lateState with tasks := [{ aTask with pullState := PullRequestOpen }, cTask] } cTask reviewerRow
      reviewerRun lateReport true true = "" ∧
    attestCodeOld { lateState with tasks := [{ aTask with pullState := PullRequestOpen }, cTask] } cTask reviewerRow
      reviewerRun lateReport true true = "" := by
  decide +kernel

/-- A dependency omitted from the plan's attestation targets does not receive a return. -/
example :
    let unnamed := { lateState with tasks := [aTask, { cTask with attestationTargets := none }] }
    (step unnamed (NewReport 200 lateReport)).1.tasks.getD 0 default = aTask := by
  decide +kernel

/-- The rule 14c of 498990ec refuses the late report that main takes. -/
theorem refutes : ¬ TakesLateReport attestCodeOld := by
  intro h
  exact h lateState cTask reviewerRow reviewerRun lateReport true facts.2.2.1 facts.2.2.2.1

/-- info: 'Workflow.Faults.LateReportTaken.attestCode_takes_late' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attestCode_takes_late
/-- info: 'Workflow.Faults.LateReportTaken.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.LateReportTaken.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.LateReportTaken.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.LateReportTaken
