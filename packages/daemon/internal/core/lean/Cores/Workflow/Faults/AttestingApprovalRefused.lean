import Cores.Workflow.Faults.AttestingMoves

/-!
# Moving an input when a review's attestation does not hold

The review approves h2 but reports h1, the head at which its implementation input passed. Rule 14c accepts the report,
while `approveAttestation` does not accept h2 for that input. `broken` silently moves both tasks instead of leaving
them in place before settlement. Clause 26 and the settle facts distinguish the fault.
-/

namespace Workflow.Faults.AttestingApprovalRefused
open Workflow Workflow.Witness

def broken (s : State) (e : Event) : State × List Effect :=
  if s = reviewHeadGap ∧ e = NewReport 200 reviewHeadGapReport then AttestingMoves.moved s e.report else step s e

/-- The adjacent review is valid and its input attestation does not hold; the fault moves the input silently. -/
theorem adjacent : Valid reviewHeadGap reviewHeadGapReport ∧ ¬ LateReviewed reviewHeadGap reviewHeadGapReport ∧
    ReviewAttestRefused reviewHeadGap 200 reviewHeadGapReport ∧ (reviewHeadGap.tasks.map (·.id)).Nodup ∧
    ((AttestingMoves.moved reviewHeadGap reviewHeadGapReport).1.tasks.getD 0 default).«at» =
      (reviewHeadGap.tasks.getD 0 default).«at» + 1 ∧
    (reviewHeadGap.tasks.getD 0 default).«at» + 1 ≠ (reviewHeadGap.tasks.getD 0 default).«at» ∧
    ((AttestingMoves.moved reviewHeadGap reviewHeadGapReport).1.tasks.getD 0 default).state ≠ TaskDone ∧
    ((AttestingMoves.moved reviewHeadGap reviewHeadGapReport).1.tasks.getD 0 default).wait ≠ WaitAttestation := by
  decide +kernel

theorem refutes : ¬ ValidReportAdvances broken := by
  intro h
  obtain ⟨hv, hnl, hr, hN, hat, hne, hst, hw⟩ := adjacent
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, h26, _⟩ :=
    h.at reviewHeadGap 200 reviewHeadGapReport
  obtain ⟨pre, _, _, _, _, _, hNT, _, hSF⟩ := h26 hv rfl hnl hr
  have hout : broken reviewHeadGap (NewReport 200 reviewHeadGapReport) = AttestingMoves.moved reviewHeadGap reviewHeadGapReport := by
    simp only [broken, and_self, ↓reduceIte]
    rfl
  rw [hout] at hSF
  exact AttestingMoves.moved_breaks hNT (hSF hN) hat hne hst hw (by decide +kernel)

/-- A fault that moves the input when the review's rejected attestation does not hold. -/
def brokenReject (s : State) (e : Event) : State × List Effect :=
  if s = rejectHeadGap ∧ e = NewReport 200 reviewHeadGapReport then AttestingMoves.moved s e.report else step s e

theorem adjacent_reject : Valid rejectHeadGap reviewHeadGapReport ∧ ¬ LateReviewed rejectHeadGap reviewHeadGapReport ∧
    ReviewRejectRefused rejectHeadGap 200 reviewHeadGapReport ∧ (rejectHeadGap.tasks.map (·.id)).Nodup ∧
    ((AttestingMoves.moved rejectHeadGap reviewHeadGapReport).1.tasks.getD 0 default).«at» =
      (rejectHeadGap.tasks.getD 0 default).«at» + 1 ∧
    (rejectHeadGap.tasks.getD 0 default).«at» + 1 ≠ (rejectHeadGap.tasks.getD 0 default).«at» ∧
    ((AttestingMoves.moved rejectHeadGap reviewHeadGapReport).1.tasks.getD 0 default).state ≠ TaskDone ∧
    ((AttestingMoves.moved rejectHeadGap reviewHeadGapReport).1.tasks.getD 0 default).wait ≠ WaitAttestation := by
  decide +kernel

/-- Clause 27 fails: rejection did not hold, yet the fault silently moves the input. -/
theorem refutes_reject : ¬ ValidReportAdvances brokenReject := by
  intro h
  obtain ⟨hv, hnl, hr, hN, hat, hne, hst, hw⟩ := adjacent_reject
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, h27, _⟩ :=
    h.at rejectHeadGap 200 reviewHeadGapReport
  obtain ⟨pre, _, _, _, _, _, hNT, _, hSF⟩ := h27 hv rfl hnl hr
  have hout : brokenReject rejectHeadGap (NewReport 200 reviewHeadGapReport) =
      AttestingMoves.moved rejectHeadGap reviewHeadGapReport := by
    simp only [brokenReject, and_self, ↓reduceIte]
    rfl
  rw [hout] at hSF
  exact AttestingMoves.moved_breaks hNT (hSF hN) hat hne hst hw (by decide +kernel)

/-- info: 'Workflow.Faults.AttestingApprovalRefused.refutes_reject' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_reject
/-- info: 'Workflow.Faults.AttestingApprovalRefused.adjacent_reject' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms adjacent_reject

/-- info: 'Workflow.Faults.AttestingApprovalRefused.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.AttestingApprovalRefused.adjacent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms adjacent

private def approvalEvidence (savedHead approvedHead : String) : Bool × List (String × String) :=
  let input := { (default : Task) with
    id := "a", state := TaskPassed, passedHead := "input",
    line := [{ (default : LineStep) with implements := true }] }
  let reviewer := { (default : Task) with
    id := "c", needs := ["a"], «at» := 1, joinAttempt := 1, state := TaskRunning,
    line := [{ (default : LineStep) with phase := Reviewing, role := Reviewer, attests := true }] }
  let run := { (default : Run) with
    task := "c", place := 1, role := Reviewer, entry := 1, stepID := "replacement-run", given := true }
  let saved := { (default : Attestation) with
    task := "a", attester := "c", position := 1, entry := 1, attempt := 1,
    stepID := "first-run", sourceHead := "input", readHead := savedHead, verdict := VerdictRead }
  let s := { (default : State) with attests := true, tasks := [input, reviewer], runs := [run], evidence := [saved] }
  let row := { (default : Row) with decision := { (default : ReviewDecision) with head := approvedHead } }
  let (approved, out) := approveAttestation ⟨s, [], default⟩ reviewer row
  (approved, out.s.evidence.map fun a => (a.verdict, a.stepID))

-- This decision is not at the input or a joined head, so only the saved read can justify its pass.
example : approvalEvidence "reviewed" "reviewed" = (true, [(VerdictPass, "first-run")]) := by
  decide +kernel

-- A stale read does not supply evidence for an approval constructed at the input head.
example : approvalEvidence "other" "input" = (true, [(VerdictPass, "replacement-run")]) := by
  decide +kernel

end Workflow.Faults.AttestingApprovalRefused
