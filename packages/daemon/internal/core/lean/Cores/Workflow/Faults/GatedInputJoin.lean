import Cores.Workflow.Faults.SettleGateFaults

/-!
# GatedInputJoin: an attester waits for its join forever while the input it attests waits at its merge's gate

LEGION's driven run (2026-12-18, the second several-merges deadlock, statement agreed at 02:08Z): `a` merges and runs
its implementer; `b` runs its implementer; `c` needs `a` and `b` and runs its tester alone, which attests both. `a`
waits at its merge's gate (running, waiting for attestation, at its last step), `b` passed, and `c` waits for its join.
Before the rule, `joinInputs` took only inputs whose steps passed (`stepsPassed`), so `c`'s join was never ready, and
`a`'s gate needed `c`'s coverage (`attesterCovered`), which needs `c`'s join: neither ever moved.

The rule (`inputPassed`): a task waiting at its merge's gate having passed every step (`gatedPassed`) counts as passed
for `joinInputs`, `completionInputs`, `attesterCovered`, `revocable` and `standsOnMain`. `a`'s passed head is set when
it passes its implementing step, its last step here, at its entry into the gate (`passAttested`).

`gatedCase`: that state, each task's own head read standing, `a`'s implementer's row completed. The plant is the copy's
settle of the attestations with the join's inputs read as before the rule (`oldJoinInputs`).

- `joins_c`: the copy's settle of the attestations asks `c`'s join, at attempt 1, at its tester's place.
- `refutes`: the planted settle asks no join of `c`, and leaves `c` as it was: the statement `joins_c` refuses it.
- `control`: `a` waits at its gate, `gatedPassed a`, `stepsPassed a` false; on the plant `c` is still unjoined.
-/

namespace Workflow.Faults.GatedInputJoin

open Workflow SettleAttest SettleFrame Faults.SettleGateFaults

/-- `joinInputs` as before LEGION's decision of 2026-12-18 02:08Z: an input is ready only where its steps passed. -/
def oldJoinInputs (tasks : List Task) (t : Task) : List Input × Bool := Id.run do
  let mut inputs : List Input := []
  for id in t.needs ++ implementationInputs tasks t do
    let (need, ok) := taskOf tasks id
    if !ok || !stepsPassed need || need.passedHead == "" then
      return ([], false)
    inputs := putInput inputs { key := id, head := need.passedHead }
    if t.needs.contains id && need.joinedHead != "" && need.joinedHead != need.passedHead then
      inputs := putInput inputs { key := "work:" ++ id, head := need.joinedHead }
  return (inputs, true)

/-- The copy's settle body (`SettleGateFaults.body` with the copy's move) with the old join's inputs. -/
def oldBody (settled : State) (t : Task) (st : Stepping) : Id (ForInStep Stepping) := do
  let (ti, _) := taskIndex st.s.tasks t.id
  let (_, ready) := oldJoinInputs settled.tasks t
  if !implements t && ready && (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
      !joinedCurrent settled.tasks t && t.«at» != 0 then
    return .yield (rejoinAttester st ti)
  let (step, ok) := stepAt t t.«at»
  if t.state != TaskRunning || !waitsAttestation t || !ready || !ok then
    return .yield st
  let row := rowAt st.s.rows t.id t.«at» step.role
  if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
    return .yield st
  let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
  if !implements t && (rejected || !joinedCurrent settled.tasks t) then
    return .yield (rejoinAttester st ti)
  if step.phase == Reviewing && !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead) then
    return .yield st
  let (word, writer) := handoffOf step.phase
  let word := if writer != row.role then "" else word
  let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
  let (ended, worked) := endingOf st.s t step.phase row entry
  return .yield (moveOn st ti { word, version := row.version, role := row.role, session := row.session,
                                head := row.commit, verdict := row.verdict, summary := row.summary,
                                body := row.report } ended worked)

/-- The planted settle of the attestations. -/
def oldSettle (st : Stepping) : Stepping :=
  if (!st.s.attests || st.s.lingers) = true then st
  else Id.run (forIn (finishAttested st).s.tasks (finishAttested st) (oldBody (finishAttested st).s))

/-- The tester's step of `c`, which attests its inputs. -/
def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true }

/-- `a` waits at its merge's gate; `b` passed; `c` needs both and waits for its join. -/
def gatedCase : Stepping :=
  { s := { (default : State) with
      issue := "L-9", attests := true
      tasks := [
        { (default : Task) with
          id := "a", «at» := 1, state := TaskRunning, wait := WaitAttestation, passedHead := "ha", joinedHead := "ha"
          joinedInputs := [{ key := "head:a", head := "ha" }]
          line := [dupStep, { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }] },
        { (default : Task) with
          id := "b", «at» := 1, state := TaskPassed, passedHead := "hb", joinedHead := "hb"
          joinedInputs := [{ key := "head:b", head := "hb" }], line := [dupStep] },
        { (default : Task) with id := "c", «at» := 1, state := TaskRunning, needs := ["a", "b"], line := [testStep] }]
      rows := [{ (default : Row) with task := "a", place := 1, role := Implementer, completed := 1, commit := "ha" }] }
    effects := [], «at» := 0 }

/-- The statement: the settle of the attestations at `gatedCase` asks `c`'s join, at attempt 1. -/
def JoinsC (settleFn : Stepping → Stepping) : Prop :=
  (settleFn gatedCase).effects.any (fun f => f.kind == EffectJoin && f.join.task == "c" && f.join.attempt == 1) = true

theorem joins_c : JoinsC settleAttestations := by
  unfold JoinsC
  decide +kernel

theorem control :
    gatedPassed (gatedCase.s.tasks.getD 0 default) = true ∧ stepsPassed (gatedCase.s.tasks.getD 0 default) = false ∧
    ((settleAttestations gatedCase).s.tasks.getD 0 default).wait = WaitAttestation ∧
    (oldSettle gatedCase).effects.any (fun f => f.kind == EffectJoin) = false ∧
    ((oldSettle gatedCase).s.tasks.getD 2 default) = gatedCase.s.tasks.getD 2 default := by
  decide +kernel

theorem refutes : ¬ JoinsC oldSettle := by
  unfold JoinsC
  decide +kernel

/-- info: 'Workflow.Faults.GatedInputJoin.joins_c' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms joins_c
/-- info: 'Workflow.Faults.GatedInputJoin.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.GatedInputJoin.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.GatedInputJoin
