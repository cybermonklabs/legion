import Cores.Workflow.SettleAttest

/-!
# SettleLeavesComplete: a settle of the attestations that leaves a complete task waiting

doc.go lines 651-652: "each task whose attestation is complete is made done". This copy of `settleAttestations` does
not make done the tasks whose attestation is complete, so such a task stays passed. `settle_moves`'s rule refutes it
on `completeCase`.
-/

namespace Workflow.Faults.SettleLeavesComplete

open Workflow SettleAttest

/-- `settleAttestations` without `finishAttested`. -/
def settleAttestations (st : Stepping) : Stepping := Id.run do
  if !st.s.attests then
    return st
  let mut st := st
  let settled := st.s
  for t in settled.tasks do
    let (ti, _) := taskIndex st.s.tasks t.id
    let (_, ready) := joinInputs settled.tasks t
    if !implements t && !onMain t && ready &&
        (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
        !joinedCurrent settled.tasks t then
      st := rejoinAttester st ti
      continue
    let (step, ok) := stepAt t t.«at»
    if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
      continue
    let row := rowAt st.s.rows t.id t.«at» step.role
    if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
      continue
    let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
    if !implements t && !onMain t && (rejected || !joinedCurrent settled.tasks t) then
      st := rejoinAttester st ti
      continue
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead) then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                         verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return st

/-- On `completeCase` the rule makes the passed task done; the fault leaves it passed. The statement refuted no longer
asks that the tree not linger: LEGION's decision of 2026-12-17 22:45Z removed the lingering tree. -/
theorem refutes :
    ¬ ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true →
      ∃ m, (settleAttestations st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
        AttestRule st j ((settleAttestations st).s.tasks.getD j default) m := by
  intro h
  obtain ⟨m, -, hj⟩ := h completeCase (by decide) rfl
  have hA := (hj 0 (by decide)).1 rfl (by decide +kernel)
  have h1 : ((settleAttestations completeCase).s.tasks.getD 0 default).state = TaskPassed := by decide +kernel
  rw [hA] at h1
  exact absurd h1 (by decide)

/-- info: 'Workflow.Faults.SettleLeavesComplete.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.SettleLeavesComplete
