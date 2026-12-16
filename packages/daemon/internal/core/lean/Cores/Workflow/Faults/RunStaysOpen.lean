import Cores.Workflow.RunningNeeds

/-!
# Planted fault: today's settle leaves the run open beside the changed needs

`settleToday` is the copy's settle as it stood at `3f31c33b`, before LEGION's decisions of 2026-12-16 14:38Z and
14:46Z: the attestation pass holds no running task for a gained need, so a task whose needs gained a task whose work is
not in keeps running its step, and its run stays open at the join it has. `refutes` shows it fails `StaleRunEnds` on
`staleState`, where `f`'s needs gained the fix task `x`, which runs. `copy_meets` is the control: the copy's settle meets
the same statement on every input, and `differs` shows the two settles on that input.
-/

namespace Workflow.Faults.RunStaysOpen

open RunningNeeds

/-- The settle of the attestations at `3f31c33b`: no hold for a gained need, and the row gate on every task that waits
for attestation. -/
def settleAttestationsToday (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let mut st := finishAttested st
  let settled := st.s
  for t in settled.tasks do
    let (ti, _) := taskIndex st.s.tasks t.id
    let (_, ready) := joinInputs settled.tasks t
    if !implements t && ready && (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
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
    if !implements t && (rejected || !joinedCurrent settled.tasks t) then
      st := rejoinAttester st ti
      continue
    if step.phase == Reviewing && !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead) then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                         verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return st

/-- The copy's `settle` with today's attestation pass. -/
def settleToday (s : State) (at_ : Core.Time) : State × List Effect :=
  let st := joinCarried (releaseHeldRetro (endOverRuns (settleAttestationsToday { s, effects := [], «at» := at_ }) none))
  (st.s, st.effects)

/-- Today's settle keeps `f`'s run open beside its changed needs; the copy's ends it. -/
theorem differs :
    (settleToday staleState 100).1.openRuns = [fRun] ∧ (settle staleState 100).1.openRuns = [] := by
  decide +kernel

/-- Today's settle fails clause 2: `f`'s run stays open. -/
theorem refutes : ¬ StaleRunEnds settleToday := by
  intro h
  have h2 := (h staleState 100 1 ⟨by decide, rfl, rfl⟩ (by decide) (by decide +kernel)).2.1 fRun (by decide) rfl rfl
  exact h2 (by decide +kernel)

/-- The control: the copy's settle meets clause 2 on every input. -/
theorem copy_meets : StaleRunEnds settle := stale_run_ends

/-- info: 'Workflow.Faults.RunStaysOpen.differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms differs
/-- info: 'Workflow.Faults.RunStaysOpen.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RunStaysOpen.copy_meets' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_meets

end Workflow.Faults.RunStaysOpen
