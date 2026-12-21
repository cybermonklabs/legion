import Cores.Workflow.SignOffRules

/-!
# Planted faults: four sign-off passes that each get one decision of the rule wrong

Each is the copy's `settleSignOffs` with one change; the rule (`SignOffRules.SignOffsFor`) refutes each, at a stepping
where it differs from the copy (`refutes_of_differs`); `Faults.SignOffIgnored.copy_meets` is the control.

- `pastHold`: a hold on the acceptance does not refuse the sign-off. At `beneathAt`, with an issue beneath `L-7`
  (`L-9`) still in the workflow, it moves task `a` into its retro, the default terminal start, which the runtime saves
  behind that included work as the issue's native child wait (`holdsStart`, `core/workflow/tree.go:46-55`;
  `awaitChildren`, 106-136): task `a` awaits its children (`TaskAwaitingChildren`), the wait is owned by `a`, starts
  at the retro and names `L-9`, and an `await_children` effect carries the saved start. The copy leaves the stepping
  as it is: its pass reads the hold first and refuses every sign-off (`signOffHeld`, `core/workflow/settle.go:122-124`).
- `acceptanceReport`: the move carries the acceptance's own row, an empty report of the architect's, as the attestation
  settle carries it (`core/workflow/attest.go:1164-1165`); the copy carries the reviewer's report, the accepted step's
  (`acceptedReport`, `core/workflow/settle.go:135, 162-174`).
- `tellsEnd`: the move tells the owner phase-finished; the copy's pass tells none (`core/workflow/settle.go:135`), as
  the engine's `noticeFor` tells none of a sign-off (`workflow/engine_transition.go:507-508`).
- `attestingLeft`: the pass leaves a signed-off task of a plan that attests where it stands, as the engine's attesting
  branch left it for the attestation settle. At `attestingAt` the merge's gate holds task `a`: the copy's move leaves it
  at its acceptance waiting for its attestation (`attestingLeft_differs`, the control of the held move), and
  `attestingLeft` leaves it with no wait, so no settle moves it.
-/

namespace Workflow.Faults.SignOffMutants

open SignOffRules

/-- The copy's pass with a body `move` for each task signed off, then the mark of the accepted place on the starts the
move emits, as the copy marks them. -/
def passWith (guard : State → Bool) (move : Stepping → Nat → Task → Row → Run → Stepping) (st : Stepping) : Stepping :=
  Id.run do
  if guard st.s then
    return st
  let mut st := st
  for ti in [0:st.s.tasks.length] do
    let t := st.s.tasks.getD ti default
    if !signedOff st.s t then
      continue
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let owed := st.effects.length
    st := move st ti t row entry
    st := { st with effects := markAccepted st.effects owed t.id (t.«at» - 1) }
  return st

/-- A hold does not refuse the sign-off. -/
def pastHold : Stepping → Stepping :=
  passWith (fun s => s.lingers) fun st ti t row entry =>
    moveOn st ti (acceptedReport st.s t) default (endingOf st.s t Accepting row entry).2

/-- The move carries the acceptance's own row. -/
def acceptanceReport : Stepping → Stepping :=
  passWith (fun s => s.lingers || signOffHeld s) fun st ti t row entry =>
    moveOn st ti { word := "", version := row.version, role := row.role, session := row.session, head := row.commit,
                   verdict := row.verdict, summary := row.summary, body := row.report } default
      (endingOf st.s t Accepting row entry).2

/-- The move tells the owner phase-finished. -/
def tellsEnd : Stepping → Stepping :=
  passWith (fun s => s.lingers || signOffHeld s) fun st ti t row entry =>
    moveOn st ti (acceptedReport st.s t) (endingOf st.s t Accepting row entry).1 (endingOf st.s t Accepting row entry).2

/-- A plan that attests is left. -/
def attestingLeft : Stepping → Stepping :=
  passWith (fun s => s.attests || s.lingers || signOffHeld s) fun st ti t row entry =>
    moveOn st ti (acceptedReport st.s t) default (endingOf st.s t Accepting row entry).2

/-- `beneathState` as the sign-off pass reaches it in a `Settle` at 300. -/
def beneathAt : Stepping := { s := beneathState, effects := [], «at» := 300 }

theorem pastHold_differs :
    ((pastHold beneathAt).s.tasks.getD 0 default).state = TaskAwaitingChildren ∧
    ((pastHold beneathAt).s.tasks.getD 0 default).«at» = 4 ∧
    (pastHold beneathAt).s.childrenWait.owner = "a" ∧ (pastHold beneathAt).s.childrenWait.start = Retro ∧
    (pastHold beneathAt).s.childrenWait.since = 300 ∧ (pastHold beneathAt).s.childrenWait.children = ["L-9"] ∧
    (pastHold beneathAt).effects.map (·.kind) = [EffectAwaitChildren, EffectNotice, EffectEndStep] ∧
    ((pastHold beneathAt).effects.getD 0 default).owe.task = "a" ∧
    ((pastHold beneathAt).effects.getD 0 default).owe.place = 4 ∧
    ((pastHold beneathAt).effects.getD 0 default).owe.phase = Retro ∧
    ((pastHold beneathAt).effects.getD 0 default).owe.movedBack = false ∧
    ((pastHold beneathAt).effects.getD 0 default).owe.reason = "" ∧
    ((pastHold beneathAt).effects.getD 0 default).owe.report =
      acceptedReport beneathState (beneathState.tasks.getD 0 default) ∧
    (settleSignOffs beneathAt).s = beneathState ∧ (settleSignOffs beneathAt).effects = [] ∧
    (pastHold beneathAt).s ≠ (settleSignOffs beneathAt).s := by
  decide +kernel

theorem acceptanceReport_differs :
    ((acceptanceReport signedAt).effects.getD 0 default).owe.report.role = Architect ∧
    ((settleSignOffs signedAt).effects.getD 0 default).owe.report.role = Reviewer ∧
    (acceptanceReport signedAt).effects ≠ (settleSignOffs signedAt).effects := by
  decide +kernel

theorem tellsEnd_differs :
    (tellsEnd signedAt).effects.map (·.kind) = [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    (settleSignOffs signedAt).effects.map (·.kind) = [EffectOweTask, EffectOpen, EffectEndStep] ∧
    (tellsEnd signedAt).effects ≠ (settleSignOffs signedAt).effects := by
  decide +kernel

theorem attestingLeft_differs :
    ((settleSignOffs attestingAt).s.tasks.getD 0 default).«at» = 3 ∧
    ((settleSignOffs attestingAt).s.tasks.getD 0 default).wait = WaitAttestation ∧
    (attestingLeft attestingAt).s = attestingState ∧
    (attestingLeft attestingAt).s ≠ (settleSignOffs attestingAt).s := by
  decide +kernel

theorem refutes_pastHold : ¬ SignOffsFor pastHold := by
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, hne⟩ := pastHold_differs
  exact refutes_of_differs beneathAt (by decide) fun h => hne (congrArg Stepping.s h)

theorem refutes_acceptanceReport : ¬ SignOffsFor acceptanceReport :=
  refutes_of_differs signedAt (by decide) fun h => acceptanceReport_differs.2.2 (congrArg Stepping.effects h)

theorem refutes_tellsEnd : ¬ SignOffsFor tellsEnd :=
  refutes_of_differs signedAt (by decide) fun h => tellsEnd_differs.2.2 (congrArg Stepping.effects h)

theorem refutes_attestingLeft : ¬ SignOffsFor attestingLeft :=
  refutes_of_differs attestingAt (by decide) fun h => attestingLeft_differs.2.2.2 (congrArg Stepping.s h)

/-- info: 'Workflow.Faults.SignOffMutants.pastHold_differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pastHold_differs
/--
info: 'Workflow.Faults.SignOffMutants.acceptanceReport_differs' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms acceptanceReport_differs
/-- info: 'Workflow.Faults.SignOffMutants.tellsEnd_differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tellsEnd_differs
/-- info: 'Workflow.Faults.SignOffMutants.refutes_pastHold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_pastHold
/--
info: 'Workflow.Faults.SignOffMutants.refutes_acceptanceReport' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_acceptanceReport
/-- info: 'Workflow.Faults.SignOffMutants.refutes_tellsEnd' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_tellsEnd
/--
info: 'Workflow.Faults.SignOffMutants.attestingLeft_differs' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms attestingLeft_differs
/--
info: 'Workflow.Faults.SignOffMutants.refutes_attestingLeft' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_attestingLeft

end Workflow.Faults.SignOffMutants
