import Cores.Workflow.Proofs

/-!
# ReviewerVerdictRead: rule 14c that reads a reviewer's verdict where GitHub decides the round

Since LEGION's ruling of 2026-12-20 12:42:04Z a reviewer may send a verdict on any task, and the core reads it only where
GitHub does not decide the step (`verdictOf`, 18:36Z: the task's own work, or every input its step attests, is on main);
elsewhere the round stays GitHub's (INFRA-3570 plan task p-mc-review-pass widens the read). Before the ruling a reviewer
could send no verdict, and the copy refused a fail
verdict under an approval FAILED_TASKS_NEED_REJECTION, as if the report failed the one input it attests. `verdictRead`
is the copy's `attestationOf` with that refusal kept. On `Witness.reviewHeadGap`, `d` reviews `a`, its reviewer's row
approved, `d`'s own work not on main; its reviewer's fail verdict naming no task is refused by the plant and by no rule
(`attestCode`), so `attestationOf_code` stated over `verdictRead` is false (`refutes`). The controls: the same report
naming `a` is refused by both, the report with no verdict by neither, and the rule takes the fail verdict as it takes
the report with none.

It replaces `Faults/AttestNamesOnly`, which planted a rule 14c that refuses an approval only where the report names failed
tasks: under spec v135's `GitHubDecides` the copy refuses FAILED_TASKS_NEED_REJECTION only there (`needRejection_names`),
so that plant is the rule, and refutes nothing.
-/

namespace Workflow.Faults.ReviewerVerdictRead

open Workflow Workflow.Witness Workflow.AttestRules

/-- The copy's `attestationOf`, with the refusal of a reviewer's fail verdict under an approval kept: where the report
names no task, its verdict is fail and the rule refuses nothing, a current report of a plan that attests at a step place
is refused FAILED_TASKS_NEED_REJECTION. -/
def verdictRead (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    List Attestation × String × String :=
  if current = true ∧ s.attests = true ∧ isStepPlace t t.«at» = true ∧ r.role = Reviewer ∧ r.failedTasks = [] ∧
      r.verdict = VerdictFail ∧ row.decision.state = DecisionApproved ∧
      (attestationOf s t row entry r current late).2.1 = "" then
    ([], "FAILED_TASKS_NEED_REJECTION", failedNeedRejectionWords)
  else attestationOf s t row entry r current late

def failApproval : Report := { reviewHeadGapReport with verdict := VerdictFail }
def namedApproval : Report := { reviewHeadGapReport with failedTasks := ["a"] }

/-- The rule takes the fail verdict under an approval as the report with none, and refuses the report naming `a`; the
plant agrees with it on both controls. -/
theorem controls :
    attestCode reviewHeadGap (Case.task reviewHeadGap failApproval) (Case.row reviewHeadGap failApproval)
      (Case.entry reviewHeadGap failApproval) failApproval (Case.current reviewHeadGap failApproval)
      (Case.late reviewHeadGap failApproval) = "" ∧
    attestCode reviewHeadGap (Case.task reviewHeadGap reviewHeadGapReport) (Case.row reviewHeadGap reviewHeadGapReport)
      (Case.entry reviewHeadGap reviewHeadGapReport) reviewHeadGapReport
      (Case.current reviewHeadGap reviewHeadGapReport) (Case.late reviewHeadGap reviewHeadGapReport) = "" ∧
    (verdictRead reviewHeadGap (Case.task reviewHeadGap reviewHeadGapReport) (Case.row reviewHeadGap reviewHeadGapReport)
      (Case.entry reviewHeadGap reviewHeadGapReport) reviewHeadGapReport
      (Case.current reviewHeadGap reviewHeadGapReport) (Case.late reviewHeadGap reviewHeadGapReport)).2.1 = "" ∧
    attestCode reviewHeadGap (Case.task reviewHeadGap namedApproval) (Case.row reviewHeadGap namedApproval)
      (Case.entry reviewHeadGap namedApproval) namedApproval (Case.current reviewHeadGap namedApproval)
      (Case.late reviewHeadGap namedApproval) = "FAILED_TASKS_NEED_REJECTION" ∧
    (verdictRead reviewHeadGap (Case.task reviewHeadGap namedApproval) (Case.row reviewHeadGap namedApproval)
      (Case.entry reviewHeadGap namedApproval) namedApproval (Case.current reviewHeadGap namedApproval)
      (Case.late reviewHeadGap namedApproval)).2.1 = "FAILED_TASKS_NEED_REJECTION" ∧
    onMain (Case.task reviewHeadGap failApproval) = false ∧
    (Case.row reviewHeadGap failApproval).decision.state = DecisionApproved := by
  decide +kernel

theorem refutes : ¬ ∀ (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool),
    (verdictRead s t row entry r current late).2.1 = attestCode s t row entry r current late := by
  intro h
  have h1 := h reviewHeadGap (Case.task reviewHeadGap failApproval) (Case.row reviewHeadGap failApproval)
    (Case.entry reviewHeadGap failApproval) failApproval (Case.current reviewHeadGap failApproval)
    (Case.late reviewHeadGap failApproval)
  revert h1
  decide +kernel

/-- `namedCode` never refuses FAILED_TASKS_NEED_REJECTION: it has four codes of its own. -/
theorem namedCode_ne_rejection (s : State) (t : Task) (inputs : List String) (row : Row) (r : Report) :
    namedCode s t inputs row r ≠ "FAILED_TASKS_NEED_REJECTION" := by
  unfold namedCode
  repeat' split
  all_goals decide

/-- Under spec v135's `GitHubDecides`, rule 14c refuses FAILED_TASKS_NEED_REJECTION only a report that names failed
tasks: a fail verdict implies a failed input only where GitHub does not decide the step for it, where an approval refuses
nothing, and a request for changes is no approval. So the reading `Faults/AttestNamesOnly` planted is the rule. -/
theorem needRejection_names (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool)
    (h : attestCode s t row entry r current late = "FAILED_TASKS_NEED_REJECTION") : r.failedTasks ≠ [] := by
  intro hF
  unfold attestCode at h
  split at h
  · exact absurd h (by decide)
  split at h
  · split at h <;> exact absurd h (by decide)
  split at h
  · exact absurd h (by decide)
  split at h
  · exact namedCode_ne_rejection _ _ _ _ _ h
  split at h
  · rename_i hR
    obtain ⟨hrole, hfh, happ, hgh⟩ := hR
    rcases hfh with hf | ⟨hfl, hlen⟩
    · exact hf hF
    · have hN : AttestRules.Names s t (attestedInputs s t t.«at») row r = attestedInputs s t t.«at» := by
        unfold AttestRules.Names
        rw [if_neg (fun h => h hF), if_pos ⟨hfl, hlen⟩]
      rcases hfl with ⟨-, hng⟩ | ⟨-, ⟨hf, -⟩ | ⟨hcr, -⟩⟩
      · rw [hN] at hgh
        exact hng hrole hgh
      · exact hf hF
      · rw [happ] at hcr
        exact absurd hcr (by decide)
  repeat' (split at h <;> try exact absurd h (by decide))

/-- info: 'Workflow.Faults.ReviewerVerdictRead.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.ReviewerVerdictRead.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.ReviewerVerdictRead.needRejection_names' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms needRejection_names

end Workflow.Faults.ReviewerVerdictRead
