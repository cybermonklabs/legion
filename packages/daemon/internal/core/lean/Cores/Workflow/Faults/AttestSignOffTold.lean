import Cores.Workflow.SettleDetermined
import Cores.Workflow.SignOffRules

/-!
# Planted fault: today's attestation settle, which tells a phase-finished notice of a sign-off

`settleAttestationsTold` is the copy's pass of the attestation settle (`settlePass`, which each round of
`settleAttestations` runs after the owner's sign-off pass) with its move's notice as before LEGION's decision of
2026-12-16 (10:26Z): its move of a task waiting for attestation at the owner's acceptance tells the owner a
phase-finished notice, as `endingOf` reads it. Main tells none of a sign-off (`noticeFor`,
`workflow/engine.go:4802-4803`); the copy's move reads `moveEnding`, which tells none from the acceptance. Its report is
the copy's (`moveHandoff`): out of the acceptance, the report of the step the owner accepted. `differs`: on
`attestingSigned`, task `a` of an attesting plan signed off while it waits for attestation at its acceptance, the
fault's pass emits a notice and the copy's none, and the copy's move owes the retro with the reviewer's report, the
step the owner accepted (Go's `attestingSigned` sequence in `core/workflow/step_signoff_test.go`, whose control is a
settle that carries the acceptance's row or tells the owner phase-finished). `refutes`: the fault fails the statement
of the settle's pass (`AttestationsSettled`, the rule of `settle_moves`), which fixes its output
(`SettleDetermined.settled_is_the_copy`). `copy_meets` is the control.
-/

namespace Workflow.Faults.AttestSignOffTold

open SignOffRules SettlePasses Acceptance.Settle

/-- `settlePass` with the move's notice read by `endingOf`; its report is the copy's (`moveHandoff`). -/
def settleAttestationsTold (st : Stepping) : Stepping := Id.run do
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
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := acceptedMove step.phase t st.effects.length
      (moveOn st ti (moveHandoff st.s t step.phase row) ended worked)
  return st

/-- Task `a` of an attesting plan waits for attestation at its owner's acceptance (place 3), signed off, on a line
with no merge (implementer, reviewer, the acceptance, retro), so no merge gate holds its move. -/
def attestingSigned : Stepping :=
  { s := { signedState with
             attests := true,
             tasks := [{ (default : Task) with
                         id := "a", «at» := 3, state := TaskRunning, wait := WaitAttestation,
                         line := defaultLine.take 4 }] },
    effects := [], «at» := 300 }

/-- The reviewer's report at place 2 of `signedState` (`reviewRow`), under the review word: the report of the step the
owner accepted, which a move out of the acceptance hands on (Go's `reviewHandoff`,
`core/workflow/step_signoff_test.go`). -/
def reviewHandoff : Handoff :=
  { word := "review", version := 1, role := Reviewer, session := "s-r", head := "h1", verdict := "",
    summary := "approved", body := "{\"head\":\"h1\"}" }

theorem differs :
    (settleAttestationsTold attestingSigned).effects.any (·.kind == EffectNotice) = true ∧
    (settlePass attestingSigned).effects.any (·.kind == EffectNotice) = false ∧
    ((settlePass attestingSigned).s.tasks.getD 0 default).«at» = 4 ∧
    ((settlePass attestingSigned).effects.getD 0 default).kind = EffectOweTask ∧
    ((settlePass attestingSigned).effects.getD 0 default).owe.report = reviewHandoff := by
  decide +kernel

theorem refutes :
    ¬ ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → AttestationsSettled st (settleAttestationsTold st) := by
  intro h
  have he := SettleDetermined.settled_is_the_copy (by decide) (h attestingSigned (by decide))
  have hd := differs.1
  rw [he, differs.2.1] at hd
  exact Bool.false_ne_true hd

theorem copy_meets :
    ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → AttestationsSettled st (settlePass st) :=
  fun st hN => copy_settled st hN

/-- info: 'Workflow.Faults.AttestSignOffTold.differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms differs
/-- info: 'Workflow.Faults.AttestSignOffTold.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.AttestSignOffTold.copy_meets' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_meets

end Workflow.Faults.AttestSignOffTold
