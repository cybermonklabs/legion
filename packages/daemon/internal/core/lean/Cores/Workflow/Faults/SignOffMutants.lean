import Cores.Workflow.SignOffRules

/-!
# Planted faults: four sign-off passes that each get one decision of the rule wrong

Each is the copy's `settleSignOffs` with one change; the rule (`SignOffRules.SignOffsFor`) refutes each, at a stepping
where it differs from the copy (`refutes_of_differs`); `Faults.SignOffIgnored.copy_meets` is the control.

- `pastHold`: a hold on the acceptance does not refuse the sign-off. At `beneathAt`, with an issue beneath `L-7` still
  in the workflow, it moves task `a` into its retro, where the hold holds it; the copy leaves it (the engine's
  `signOffRefusal` refuses the sign-off, engine.go:3951-3958).
- `acceptanceReport`: the move carries the acceptance's own row, an empty report of the architect's, as the attestation
  settle carries it (attest.go:864-871); the copy carries the reviewer's report, the accepted step's (engine.go:3820-3827).
- `tellsEnd`: the move tells the owner phase-finished; the engine's `noticeFor` tells none of a sign-off
  (engine.go:4802-4803).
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
                   verdict := row.verdict, summary := row.summary, body := row.report,
                   record := row.record } default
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
    ((pastHold beneathAt).s.tasks.getD 0 default).state = TaskHeldForChildren ∧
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

theorem refutes_pastHold : ¬ SignOffsFor pastHold :=
  refutes_of_differs beneathAt (by decide) fun h => pastHold_differs.2.2.2 (congrArg Stepping.s h)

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
