import Cores.Workflow.Faults.SettleGateFaults

/-!
# GateReadAfterOthers: the merge's gate asks the ancestry read only where no task it reads keeps it shut

The copy's `mergeAttested` before LEGION's ruling of 2026-12-15 (22:33Z): after the rounds it returned the gate shut at
the first task it waits for that is not done, before `queueAttestationRead`, so a gate that such a task keeps shut asked
no read. doc.go:569-574 reads "before it is read, each task whose attestation is complete is made done, and the
ancestry read T's attestation waits for is asked (read_attestations), once in a step", wherever the gate is read, and
LEGION ruled that the code follows doc.go. `SettleAttest.mergeAttested_reads` states it of the copy.

Since LEGION's decision of 2026-12-17 23:45Z for several merges the gate waits only for the tasks the merging task
reads (`reads`), so a task it does not read no longer keeps it shut, and the order matters only where a task it reads
through another keeps the gate shut while each of its own needs is done or stands as on main (`inputsDone` reads the
direct needs only, so `queueAttestationRead` asks the read). The plant is the copy's gate with the read after the loop.

`gateReadCase`: on a plan that attests, `m` waits for attestation at its implementing place, its last step, before its
merge, its implementer's row completed and a run of its implementer there; `m` needs `a`, and `a` needs `b`; `a` passed
and its own pull request merged to main, so it stands as on main (`standsOnMain`, `inputDone`); `b` passed and is not
done (no join of its head, so not attested and not made done by the rounds) and not on main. `m` reads `b` through `a`.
The loader can give this state: R7's "a person merged it outside Legion's merge" merges `a`'s pull request while `b`
waits for attestation.

`case_facts`: `m` moves on, its gate is read at the move and stays shut, and `m`, once passed, has a read due.
`refutes`: the planted gate asks no read there, and the gate's stepping that `mergeAttested_reads` states asks `m`'s.
`control`: the copy's settle asks `m`'s read once and leaves `m` waiting for attestation; the planted settle,
`settleAttestations` with the planted gate (`brokenSettle`), leaves `m` waiting and asks no read.
-/

namespace Workflow.Faults.GateReadAfterOthers

open Workflow SettleAttest SettleFrame Faults.SettleGateFaults

/-- The copy's merge's gate with the old order: the rounds, then shut at the first task it reads that is neither done
nor standing as on main, before the ancestry read. -/
def oldMergeAttested (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let mut st := finishAttested st
  let t := st.s.tasks.getD ti default
  for u in st.s.tasks do
    if u.id != t.id && reads st.s.tasks t.id u.id && !inputDone u then
      return (false, st)
  st := queueAttestationRead st st.s t
  return ((onMain t || (passedHeadCurrent t && inputsDone st.s.tasks t && joinedCurrent st.s.tasks t &&
    taskAttested st.s t.id && attesterCovered st.s t && containsAttestationHeads st.s t)), st)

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
    let mut head := row.commit
    if step.phase == Reviewing && row.decision.state == DecisionApproved then
      head := row.decision.head
    if head == "" && t.pullState != "" then
      head := t.pullHead
    if implemented || !implements t then
      t := { t with passedHead := head }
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

/-- `m` waits at its last step before its merge and needs `a`; `a` passed, its own pull request merged to main, and
needs `b`; `b` passed, not done, not on main; a run of `m`'s implementer at its place. -/
def gateReadCase : Stepping :=
  { s := { (default : State) with
      attests := true
      tasks := [
        { (default : Task) with
          id := "m", «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["a"]
          line := [dupStep, { (default : LineStep) with phase := Merging, role := Merger }] },
        { (default : Task) with
          id := "a", line := [dupStep], «at» := 1, state := TaskPassed, needs := ["b"], passedHead := "ha"
          pullState := PullRequestMerged, pullHead := "ha" },
        { (default : Task) with id := "b", line := [dupStep], «at» := 1, state := TaskPassed, passedHead := "hb" }]
      rows := [{ (default : Row) with task := "m", place := 1, role := Implementer, completed := 1 }]
      runs := [gateRun] }
    effects := [], «at» := 0 }

/-- On `gateReadCase` `m` moves on, `a` stands as on main and `b` is neither done nor on main, `m` reads `b`, the
merge's gate is read at its move and stays shut, and `m`, once passed, has a read due. -/
theorem case_facts :
    SettleAttest.MovesOn gateReadCase.s (gateReadCase.s.tasks.getD 0 default) ∧
    inputDone (gateReadCase.s.tasks.getD 1 default) = true ∧
    inputDone (gateReadCase.s.tasks.getD 2 default) = false ∧ reads gateReadCase.s.tasks "m" "b" = true ∧
    GateRead (gateReadCase.s.tasks.getD 0 default) ∧ ¬ GateOpensAt (settleAt gateReadCase 0) 0 ∧
    ReadDue gateReadCase.s { gateReadCase.s.tasks.getD 0 default with state := TaskPassed } := by
  decide +kernel

/-- The planted gate is not the gate's stepping doc.go:569-574 states (`mergeAttested_reads`): on `gateReadCase` the
rounds then `m`'s ancestry read ask `m`'s read, and the planted gate, which `b` (read through `a`) shuts before the read,
asks none. -/
theorem refutes :
    ¬ ∀ (st : Stepping) (ti : Nat), (oldMergeAttested st ti).2 =
      (let F := finishAttested st; queueAttestationRead F F.s (F.s.tasks.getD ti default)) := by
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

/--
info: 'Workflow.Faults.GateReadAfterOthers.case_facts' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms case_facts
/-- info: 'Workflow.Faults.GateReadAfterOthers.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.GateReadAfterOthers.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.GateReadAfterOthers
