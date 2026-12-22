import Cores.Workflow.Step

/-!
# FirstStartRejoin: a task before its first step is not rejoined; it waits for the engine's start

LEGION's decision with CHECK of 2026-12-18 15:28Z (INFRA-3570): a first start is a start, not a return. The settle's
first rejoin clause (`settleAttestations`, Step.lean) applies only to a task past its first step (`t.«at» != 0`). A task
before its first step (running, at place 0, waiting for nothing) waits for its needs, and the engine starts it
(`workflow.startReady`) at Pass 0. Before the decision the clause read such a task as an idle attester whose join is not
current, so a tester whose input had passed was rejoined at its first attesting place with Pass 1 and the rejoin's
reason, and the engine's start found it already moved.

`firstStartCase head`: on a plan that attests, `a` implements and passed, its passed head `head`; `d` needs `a`,
attests it (its one step tests), and waits before its first step.

- `waits`: the copy's settle leaves `d` as it was: at place 0, running, waiting for nothing, Pass 0, and asks no join
  of it, so the engine's start finds it waiting.
- `refutes`: the plant (the copy's settle with the rejoin clause as before the decision, unguarded) fails the
  statement: it rejoins `d` with Pass 1 and the rejoin's reason.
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
        id := "a", «at» := 1, state := TaskPassed, passedHead := head
        line := [{ (default : LineStep) with
                   phase := Implementing, role := Implementer, claim := "ia", implements := true }] },
      { (default : Task) with
        id := "d", state := TaskRunning, needs := ["a"]
        line := [{ (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true }] }]
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "ia", entry := 1, given := true }]
    rows := [{ (default : Row) with
               task := "a", place := 1, role := Implementer, claim := "ia", commit := head, verdict := VerdictPass
               completed := 50 }]
    lastEffect := 10 }

/-- The copy's `settlePass` with its first rejoin clause as before the decision: no `t.«at» != 0`; its move on binds the
approval as at c2101c3a (`moveOnWithApproval`, the pull request of the selected run). -/
def oldSettlePass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let mut st := finishAttested st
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
    let (entry, ran) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    let pull := if ran then entry.pullRequest else t.pullNumber
    let approvedHead :=
      if step.phase == Reviewing && !rejected && row.decision.state == DecisionApproved && pull > 0 then row.decision.head
      else ""
    st := moveOnWithApproval st ti { word, version := row.version, role := row.role, session := row.session,
                                     head := row.commit, verdict := row.verdict, summary := row.summary,
                                     body := row.report } ended worked approvedHead pull
  return st

/-- The copy's `settleRounds` (`Step.lean:1100-1106`) over `oldSettlePass`. -/
def oldSettleRounds : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := oldSettlePass st
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks &&
        verifyingWaits next.s.tasks == verifyingWaits st.s.tasks then next
    else oldSettleRounds fuel next

/-- The copy's `settleAttestations` (`Step.lean:1112-1113`) over `oldSettlePass`. -/
def oldSettleAttestations (st : Stepping) : Stepping :=
  oldSettleRounds (st.s.tasks.length + 1) st

/-- The plant: the copy's settle, its attestation pass the one before the decision. -/
def plant (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := returnLacking (oweCarriedReruns (joinCarried (releaseHeldRetro (endOverRuns (oldSettleAttestations
    (releaseVerifying st)) none))))
  (st.s, st.effects)

def taskIn (s : State) (id : String) : Task := (taskOf s.tasks id).1

/-- The statement, with `a` passed and its passed head recorded: the settle leaves `d` before its first step, running,
waiting for nothing, at Pass 0, and asks no join of it: `d` waits for the engine's start. -/
def FirstStartWaits (f : State → Core.Time → State × List Effect) : Prop :=
  (taskIn (f (firstStartCase "ha") 100).1 "d").«at» = 0 ∧
  (taskIn (f (firstStartCase "ha") 100).1 "d").state = TaskRunning ∧
  (taskIn (f (firstStartCase "ha") 100).1 "d").wait = "" ∧
  (taskIn (f (firstStartCase "ha") 100).1 "d").pass = 0 ∧
  (f (firstStartCase "ha") 100).2.any (fun g => g.kind == EffectJoin && g.join.task == "d") = false

theorem waits : FirstStartWaits settle := by
  unfold FirstStartWaits
  decide +kernel

theorem refutes :
    ¬ FirstStartWaits plant ∧ (taskIn (plant (firstStartCase "ha") 100).1 "d").pass = 1 ∧
      (plant (firstStartCase "ha") 100).2.any
        (fun g => g.kind == EffectJoin && g.join.task == "d" && g.join.reason == rejoinReason) = true := by
  unfold FirstStartWaits
  decide +kernel

theorem control : plant (firstStartCase "") 100 = settle (firstStartCase "") 100 := by
  decide +kernel

/-- info: 'Workflow.Faults.FirstStartRejoin.waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waits
/-- info: 'Workflow.Faults.FirstStartRejoin.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.FirstStartRejoin.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.FirstStartRejoin
