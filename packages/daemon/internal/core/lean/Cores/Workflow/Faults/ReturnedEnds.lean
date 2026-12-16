import Cores.Workflow.RunningNeeds

/-!
# Planted fault: a settle that also ends the run of a task whose input was returned

`settleNotReady` holds every running task that implements nothing and whose join is not ready, whatever the reason: it
reads trigger A, which LEGION did not take (2026-12-16 14:46Z took B, a true gain). Where another attester returned an
input the task joined, it ends the task's open run, which today stays open until the input passes again. `refutes`
shows it fails `ReturnedUnchanged` on `returnedState`. `copy_meets` is the control: the copy's settle meets the same
statement on every input, and `differs` shows the two settles on that input.
-/

namespace Workflow.Faults.ReturnedEnds

open RunningNeeds

/-- The settle of the attestations with the hold on any join that is not ready. -/
def settleAttestationsNotReady (st : Stepping) : Stepping := Id.run do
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
    if !implements t && t.state == TaskRunning && t.wait == "" && ok && !ready then
      st := waitAttestation st ti
      continue
    if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
      continue
    let row := rowAt st.s.rows t.id t.«at» step.role
    if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
      if !implements t && !(gainedNeeds settled.tasks t).isEmpty then
        st := rejoinAttester st ti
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

/-- The copy's `settle` with that attestation pass. -/
def settleNotReady (s : State) (at_ : Core.Time) : State × List Effect :=
  let st := joinCarried (releaseHeldRetro (endOverRuns (settleAttestationsNotReady { s, effects := [], «at» := at_ })
    none))
  (st.s, st.effects)

/-- The planted settle ends `f`'s run when its returned input `a` runs again; the copy's keeps it open. -/
theorem differs :
    (settleNotReady returnedState 100).1.openRuns = [] ∧ (settle returnedState 100).1.openRuns = [fRun] := by
  decide +kernel

/-- The planted settle fails the returned input's statement: it holds `f`. -/
theorem refutes : ¬ ReturnedUnchanged settleNotReady := by
  intro h
  have h1 := (h returnedState 100 1 ⟨by decide, rfl, rfl⟩ (by decide) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)).1
  exact absurd h1 (by decide +kernel)

/-- The control: the copy's settle meets the returned input's statement on every input. -/
theorem copy_meets : ReturnedUnchanged settle := returned_unchanged

/-- info: 'Workflow.Faults.ReturnedEnds.differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms differs
/-- info: 'Workflow.Faults.ReturnedEnds.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ReturnedEnds.copy_meets' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_meets

end Workflow.Faults.ReturnedEnds
