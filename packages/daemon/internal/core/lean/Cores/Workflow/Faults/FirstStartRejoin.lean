import Cores.Workflow.Step

/-!
# FirstStartRejoin: a task before its first step is started, not rejoined

LEGION's decision with CHECK of 2026-12-18 15:28Z (INFRA-3570, p-several-merges): a first start is a start, not a
return. The settle's first rejoin clause (`settleAttestations`, Step.lean) applies only to a task past its first step
(`t.«at» != 0`), so the settle's last pass (`startReady`) starts a task before its first step with its `start_task`
and Pass 0, and books no rejoin reason and no Pass + 1. Before the decision the clause read a task that waits for its
needs (running, at place 0, waiting for nothing) as an idle attester whose join is not current, so an attester whose
input waited at its merge's gate, its passed head recorded as every gate's is, was rejoined at its first attesting place
with Pass 1 and the rejoin's reason, and no `start_task` was asked.

`firstStartCase head`: on a plan that attests, `a` merges by itself and waits at its merge's gate after its
implementation passed, its passed head `head`; `d` needs `a`, attests it (its one step reviews), and waits for its needs.

- `starts`: the copy starts `d` by its `start_task` and its join (no reason), at place 1 waiting for that join, with
  Pass 0, and asks no join with the rejoin's reason.
- `refutes`: the plant (the copy's settle with the rejoin clause as before the decision, unguarded) fails the
  statement: it rejoins `d` with Pass 1 and the rejoin's reason, and asks no `start_task`.
- `control`: where `a` carries no passed head, so `d`'s join is not ready and no clause rejoins it, the plant and the
  copy agree: the plant differs from the copy only in the guard.
-/

namespace Workflow.Faults.FirstStartRejoin

open Workflow

def firstStartCase (head : String) : State :=
  { (default : State) with
    issue := "L-13", generation := 3, attests := true
    tasks := [
      { (default : Task) with
        id := "a", «at» := 1, state := TaskRunning, wait := WaitAttestation, passedHead := head
        line := [{ (default : LineStep) with
                   phase := Implementing, role := Implementer, claim := "ia", implements := true },
                 { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }] },
      { (default : Task) with
        id := "d", state := TaskRunning, needs := ["a"]
        line := [{ (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v", attests := true }] }]
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "ia", entry := 1, given := true }]
    rows := [{ (default : Row) with
               task := "a", place := 1, role := Implementer, claim := "ia", commit := head, verdict := VerdictPass
               completed := 50 }]
    lastEffect := 10 }

/-- The copy's `settleAttestations` with its first rejoin clause as before the decision: no `t.«at» != 0`. -/
def oldSettleAttestations (st : Stepping) : Stepping := Id.run do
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
    if t.state != TaskRunning || !waitsAttestation t || !ready || !ok then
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

/-- The plant: the copy's settle, its attestation pass the one before the decision. -/
def plant (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := startReady (returnLacking (joinCarried (releaseHeldRetro (endOverRuns (oldSettleAttestations st) none))))
  (st.s, st.effects)

def taskIn (s : State) (id : String) : Task := (taskOf s.tasks id).1

/-- The statement, at `a`'s gate with its passed head recorded: the settle starts `d` by its `start_task` and asks
its join with no reason (a start asks the task's join: LEGION's rule of 2026-12-18, agreed with the coordinator),
books no return (Pass 0) and asks no join with the rejoin's reason. -/
def FirstStartIsAStart (f : State → Core.Time → State × List Effect) : Prop :=
  (f (firstStartCase "ha") 100).2.any (fun g => g.kind == EffectStartTask && g.step.task == "d") = true ∧
  (f (firstStartCase "ha") 100).2.any
    (fun g => g.kind == EffectJoin && g.join.task == "d" && g.join.place == 1 && g.join.reason == "") = true ∧
  (taskIn (f (firstStartCase "ha") 100).1 "d").pass = 0 ∧
  (f (firstStartCase "ha") 100).2.any
    (fun g => g.kind == EffectJoin && g.join.task == "d" && g.join.reason == rejoinReason) = false

theorem starts :
    FirstStartIsAStart settle ∧ (taskIn (settle (firstStartCase "ha") 100).1 "d").«at» = 1 ∧
      (taskIn (settle (firstStartCase "ha") 100).1 "d").wait = WaitJoin := by
  unfold FirstStartIsAStart
  decide +kernel

theorem refutes :
    ¬ FirstStartIsAStart plant ∧ (taskIn (plant (firstStartCase "ha") 100).1 "d").pass = 1 ∧
      (plant (firstStartCase "ha") 100).2.any
        (fun g => g.kind == EffectJoin && g.join.task == "d" && g.join.reason == rejoinReason) = true := by
  unfold FirstStartIsAStart
  decide +kernel

theorem control : plant (firstStartCase "") 100 = settle (firstStartCase "") 100 := by
  decide +kernel

/-- info: 'Workflow.Faults.FirstStartRejoin.starts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms starts
/-- info: 'Workflow.Faults.FirstStartRejoin.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.FirstStartRejoin.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.FirstStartRejoin
