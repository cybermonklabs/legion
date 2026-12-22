import Cores.Workflow.Faults.SettleGateFaults

/-!
# A merge's ancestry read ignores unrelated tasks

The plant checks every other task before it considers the read. The core instead reads
on a non-main unread head when the scoped gate inputs are ready or the direct inputs are done.
On `gateReadCase`, the running task `o` is unrelated; only the copy asks the read.
The same run with `o` as a direct need does not ask a read.
-/

namespace Workflow.Faults.GateReadAfterOthers

open Workflow SettleAttest Faults.SettleGateFaults

/-- The merge's gate as the copy read it before the ruling: the rounds, then shut at the first other task not done,
before the ancestry read. -/
def oldMergeAttested (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let mut st := finishAttested st
  let t := st.s.tasks.getD ti default
  for u in st.s.tasks do
    if u.id != t.id && !isDone u then
      return (false, st)
  st := queueAttestationRead st st.s t
  return (passedHeadCurrent st.s t && inputsDone st.s.tasks t && joinedCurrent st.s.tasks t && taskAttested st.s t.id &&
    attesterCovered st.s t && containsAttestationHeads st.s t, st)

/-- The copy's `passAttested` with the planted gate. -/
def oldPassAttested (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := t.«at» == lastImplementation t
  let mut changed := t.wait != ""
  if st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let head := passHead st.s.rows t step row
    if implemented || !implements t then
      t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
    t := { t with joinedHead := head }
    changed := true
  if st.s.attests && merges t && lastStep && t.«at» < Int64.ofNat t.line.length then
    st := { st with s.tasks := putTask st.s.tasks ti t }
    let (attested, st') := oldMergeAttested st ti
    st := st'
    if !attested then
      return (true, waitAttestation st ti)
    t := st.s.tasks.getD ti default
    changed := t.wait != ""
  if changed then
    t := { t with wait := "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
  return (false, st)

/-- The copy's `moveOn` with that pass, in the shape `settleWith` takes. -/
def oldMoveOn (st : Stepping) (ti : Nat) (_ : Task) (carried : Handoff) (ended : Notice) (worked : StepRecord) :
    Stepping := Id.run do
  let worked := if worked.result == "" then { worked with result := ResultPassed } else worked
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (held, st) := oldPassAttested st ti
  if held then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  if t.«at» + 1 > Int64.ofNat t.line.length then
    t := { t with state := doneState st.s t }
    st := forgetRunningAgent st t.id
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := tellEnded st ended
  else
    t := { t with «at» := t.«at» + 1 }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := enter st t false carried "" ended
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

/-- The copy's `settleAttestations` with the planted gate. -/
def brokenSettle (st : Stepping) : Stepping := settleWith oldMoveOn st

/-- A run of `m`'s implementer at its place, so that `m`'s ancestry read can be asked. -/
def gateRun : Run := { (default : Run) with task := "m", place := 1, role := Implementer, entry := 1, given := true }

/-- `SettleAttest.gateCase` (`m` waits at its last step before its merge, `o` not done) with that run. -/
def gateReadCase : Stepping := { gateCase with s.runs := [gateRun] }

/-- On `gateReadCase` `m` moves on, the merge's gate is read at its move and stays shut (`o` is not done), and `m`,
once passed, has a read due. -/
theorem case_facts :
    SettleAttest.MovesOn gateReadCase.s (gateReadCase.s.tasks.getD 0 default) ∧
    GateRead (gateReadCase.s.tasks.getD 0 default) ∧ ¬ GateOpensAt (settleAt gateReadCase 0) 0 ∧
    ReadDue gateReadCase.s { gateReadCase.s.tasks.getD 0 default with state := TaskPassed } := by
  decide +kernel

/-- The plant suppresses an ancestry read that the scoped judgement asks for. -/
theorem refutes :
    ¬ ∀ (st : Stepping) (ti : Nat), (oldMergeAttested st ti).2 =
      (let F := finishAttested st; let t := F.s.tasks.getD ti default;
        if (mergeGateJudgement F.s t.id).2 then queueGateAttestationRead F F.s t else F) := by
  intro h
  have := congrArg (fun x : Stepping => x.effects.any (fun f => f.kind == EffectReadInputs && f.inputs.task == "m"))
    (h gateReadCase 0)
  revert this
  decide +kernel

/-- The settle on `gateReadCase`: the copy's asks `m`'s ancestry read once and leaves `m` waiting for attestation;
the planted one leaves `m` waiting too and asks no read. -/
theorem control :
    ((settleAttestations gateReadCase).effects.filter
        (fun f => f.kind == EffectReadInputs && f.inputs.task == "m")).length = 1 ∧
      ((settleAttestations gateReadCase).s.tasks.getD 0 default).wait = WaitAttestation ∧
      (brokenSettle gateReadCase).effects.any (fun f => f.kind == EffectReadInputs) = false ∧
      ((brokenSettle gateReadCase).s.tasks.getD 0 default).wait = WaitAttestation := by
  decide +kernel

/-- A running direct need really does hold the read, unlike the unrelated task above. -/
example :
    let m := { gateReadCase.s.tasks.getD 0 default with needs := ["o"] }
    let st := { gateReadCase with s.tasks := gateReadCase.s.tasks.set 0 m }
    (mergeAttested st 0).2.effects.any (·.kind == EffectReadInputs) = false := by
  decide +kernel

/--
info: 'Workflow.Faults.GateReadAfterOthers.case_facts' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms case_facts
/-- info: 'Workflow.Faults.GateReadAfterOthers.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.GateReadAfterOthers.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.GateReadAfterOthers
