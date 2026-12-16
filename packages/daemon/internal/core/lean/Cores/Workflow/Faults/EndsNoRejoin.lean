import Cores.Workflow.RunningNeeds

/-!
# Planted fault: a settle that ends the stale run and never rejoins

`settleEndsOnly` holds a running task for a gained need, as the copy does, but keeps today's row gate on every task that
waits for attestation: a task held by a gained need has no completed row, so once the gained work is in it stays held
for ever. `refutes` shows it fails `GainedRejoins` on `inState`, where `x` is done. `copy_meets` is the control: the
copy's settle meets the same statement on every input, and `differs` shows the two settles on that input.
-/

namespace Workflow.Faults.EndsNoRejoin

open RunningNeeds

/-- The settle of the attestations with the stale end but no widened row gate. -/
def settleAttestationsEndsOnly (st : Stepping) : Stepping := Id.run do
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
    if !implements t && t.state == TaskRunning && t.wait == "" && ok && gainedNotIn settled.tasks t then
      st := waitAttestation st ti
      continue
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

/-- The copy's `settle` with that attestation pass. -/
def settleEndsOnly (s : State) (at_ : Core.Time) : State × List Effect :=
  let st := joinCarried (releaseHeldRetro (endOverRuns (settleAttestationsEndsOnly { s, effects := [], «at» := at_ })
    none))
  (st.s, st.effects)

/-- The planted settle leaves the held `f` waiting once `x` is done; the copy's sends it back to join at attempt 2. -/
theorem differs :
    (settleEndsOnly inState 100).1.tasks.getD 1 default = inState.tasks.getD 1 default ∧
    ((settle inState 100).1.tasks.getD 1 default).joinAttempt = 2 := by
  decide +kernel

/-- The planted settle fails clause 3: `f` never rejoins. -/
theorem refutes : ¬ GainedRejoins settleEndsOnly := by
  intro h
  have h1 := (h inState 100 1 ⟨by decide, rfl, rfl⟩ (by decide) (by decide +kernel) (by decide +kernel)).1
  exact absurd h1 (by decide +kernel)

/-- The control: the copy's settle meets clause 3 on every input. -/
theorem copy_meets : GainedRejoins settle := gained_rejoins

/-- info: 'Workflow.Faults.EndsNoRejoin.differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms differs
/-- info: 'Workflow.Faults.EndsNoRejoin.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.EndsNoRejoin.copy_meets' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_meets

end Workflow.Faults.EndsNoRejoin
