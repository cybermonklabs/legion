import Cores.Workflow.FirstJoinRules

/-!
# FirstJoinStalls: a task waiting for attestation before its first join is never rejoined

LEGION's ruling of 2026-12-19 11:30:16Z (option (a), INFRA-6532): once its inputs pass again, the settle rejoins a task
that waits for attestation with an empty joined head. Before it, the settle skipped every task waiting for attestation
whose work does not stand (`passBefore`, the copy's `settleAttestations` before the ruling, at 124b950f; the skip in the
core's `settleAttestations`, `core/workflow/attest.go`; main's in `workflow/attestation.go`'s `settleAttestations`), so
a task the request for changes sent to its attestation wait before its first join waited for a report of its own that
never comes: its reviewer's start was the one held behind the join.

On `FirstJoinRules.fjCase` (ProgressProof's `fj_moves` state, after the request for changes and `a`'s pass again) the
plant leaves `x` waiting for its attestation, and a second pass changes nothing (`plant_fixed`), so no number of passes
rejoins `x` (`never_rejoined`).

`refutes` reads `UnjoinedIn passBefore` (`FirstJoinRules.unjoined_in`'s statement); `control`: `x` is in the ruled case,
the copy's pass rejoins it, and the plant leaves it as it was.
-/

namespace Workflow.Faults.FirstJoinStalls

open Workflow Workflow.SettleAttest Workflow.FirstJoinRules

/-- The settle of the attestations before the ruling (`Step.lean`'s `settleAttestations` at 124b950f, its comments
dropped): a task waiting for attestation whose work does not stand is skipped, whatever its joined head. -/
def passBefore (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let mut st := finishAttested st
  let settled := st.s
  for t in settled.tasks do
    let (ti, _) := taskIndex st.s.tasks t.id
    let (_, ready) := joinInputs settled.tasks t
    if !implements t && ready &&
        (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
        !joinedCurrent settled.tasks t && t.«at» != 0 then
      st := rejoinAttester st ti
      continue
    let (step, ok) := stepAt t t.«at»
    if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
      continue
    let row := rowAt st.s.rows t.id t.«at» step.role
    if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
      continue
    let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
    if !implements t && (rejected || unreported row || !joinedCurrent settled.tasks t) then
      st := rejoinAttester st ti
      continue
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
          (!row.decision.person || row.commit != "" || row.record != "")) then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                         verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return st

/-- The control: `x` is in the ruled case; the copy's pass rejoins it (waiting for its join at attempt 2), and the
plant leaves it as it was, waiting for its attestation. -/
theorem control :
    RejoinsUnjoined fjCase.s (fjCase.s.tasks.getD 1 default) ∧
    ((settleAttestations fjCase).s.tasks.getD 1 default).wait = WaitJoin ∧
    ((settleAttestations fjCase).s.tasks.getD 1 default).joinAttempt = 2 ∧
    (passBefore fjCase).s.tasks.getD 1 default = fjCase.s.tasks.getD 1 default ∧
    ((passBefore fjCase).s.tasks.getD 1 default).wait = WaitAttestation := by
  decide +kernel

/-- The plant's pass after its pass changes nothing. -/
theorem plant_fixed : passBefore (passBefore fjCase) = passBefore fjCase := by
  have h : (passBefore (passBefore fjCase)).s = (passBefore fjCase).s ∧
      (passBefore (passBefore fjCase)).effects = (passBefore fjCase).effects ∧
      (passBefore (passBefore fjCase)).«at» = (passBefore fjCase).«at» := by
    decide +kernel
  exact stepping_eq h.1 h.2.1 h.2.2

/-- `n` passes of the plant. -/
def plantPasses : Nat → Stepping → Stepping
  | 0, st => st
  | n + 1, st => plantPasses n (passBefore st)

/-- **`x` is never rejoined** under the plant: after any number of its passes, `x` is as the request for changes and
`a`'s pass again left it, waiting for its attestation. -/
theorem never_rejoined (n : Nat) :
    (plantPasses (n + 1) fjCase).s.tasks.getD 1 default = fjCase.s.tasks.getD 1 default ∧
      ((plantPasses (n + 1) fjCase).s.tasks.getD 1 default).wait = WaitAttestation := by
  have hfix : ∀ k, plantPasses k (passBefore fjCase) = passBefore fjCase := by
    intro k
    induction k with
    | zero => rfl
    | succ k ih =>
      show plantPasses k (passBefore (passBefore fjCase)) = passBefore fjCase
      rw [plant_fixed, ih]
  have h : plantPasses (n + 1) fjCase = passBefore fjCase := hfix n
  rw [h]
  exact ⟨control.2.2.2.1, control.2.2.2.2⟩

/-- `unjoined_in` refuses the plant: `x` is in the ruled case and the plant leaves it waiting for its attestation. -/
theorem refutes : ¬ UnjoinedIn passBefore := by
  intro h
  obtain ⟨hR, -, -, hP, -⟩ := control
  have e := (h fjCase fj_ids rfl rfl 1 (by decide) hR (by decide +kernel)).1
  rw [hP] at e
  have := congrArg Task.wait e
  exact absurd this (by decide +kernel)

/-- info: 'Workflow.Faults.FirstJoinStalls.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.FirstJoinStalls.plant_fixed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms plant_fixed
/-- info: 'Workflow.Faults.FirstJoinStalls.never_rejoined' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms never_rejoined
/-- info: 'Workflow.Faults.FirstJoinStalls.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.FirstJoinStalls
