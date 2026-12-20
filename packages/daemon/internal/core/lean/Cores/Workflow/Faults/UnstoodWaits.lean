import Cores.Workflow.Witnesses.UnstoodReentry

/-!
# UnstoodWaits: the settle waits for a report no waiting task will make (INFRA-6532, t-g1-rhb)

The rule of `UnstoodRules.lean` (LEGION, Envoy 2026-12-19 20:38:36Z), planted three ways and each refuted on
ClassifyUnstood's route (`Witnesses/UnstoodReentry.lean`):

- `skipPass`: the settle's unstood skip kept for a task that implements (cb2c4582's pass on this core: the rejoin for a
  task that implements nothing, then `if unstood then continue`). `UnstoodMoves` is the rule over every stepping: each
  task waiting ready for its attestation where its work does not stand, at a line with an attesting place, leaves its
  wait, where it implements whenever its review does not let it through. The copy keeps it (`rule`); `skipPass` does
  not (`refutes_skip`): it leaves `z` waiting at its gate, nothing owed.
- `basePass`: #10082's pass, the skip before any rejoin: it leaves `z` waiting too, and the attester `w` that implements
  nothing (`refutes_base`).
- `keepPass`: the pass whose re-entry keeps only t-g1-pm's case of a person's approval (`keepHeldApprovalPm`: an
  `unreported` row, its completion nonzero). `PersonDecides` is the rule's last part on the route: the re-entered
  review's report is decided by the person's approval and `z` passes to its merge. The copy keeps it (`decides`);
  `keepPass` drops the approval at the re-entry, so the report leaves the round open and `z` at its review
  (`refutes_keep`).
- `ratedRowOld`: the row a taken report writes, completed at the report's time; at time 0 it reads as not completed
  (`refutes_time`). The copy's `ratedRow` writes at least 1 (`report_stands`), so a report at any time stands its work.

`controls`: on the route the copy enters `z`'s review again and the planted passes leave it waiting; with `z`'s row
completed (`Witnesses.UnstoodReentry.reportedFirst`) every pass moves `z` on, so they differ by the work's standing
alone; on t-g1-pm's case (an `unreported` row) the copy and `keepPass` both keep the person's approval.
-/

namespace Workflow.Faults.UnstoodWaits

open Workflow Workflow.SettleAttest Workflow.Witnesses.UnstoodReentry

/-! ## The planted passes -/

/-- The settle's pass with the unstood skip kept for a task that implements. -/
def skipPass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let mut st := finishAttested st
  let settled := st.s
  for t in settled.tasks do
    let (ti, _) := taskIndex st.s.tasks t.id
    let (_, ready) := joinInputs settled.tasks t
    if !implements t && ready &&
        (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
        !joinedCurrent settled.tasks t && t.«at» != 0 then
      st := rejoinAttester st ti
      continue
    let (step, ok) := stepAt t t.«at»
    if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
      continue
    let row := rowAt st.s.rows t.id t.«at» step.role
    let unstood := row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person)
    let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
    if !implements t && (unstood || rejected || unreported row || !joinedCurrent settled.tasks t) then
      st := rejoinAttester st ti
      continue
    if unstood then
      continue
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
          (!row.decision.person || row.commit != "" || row.record != "")) then
      st := reenterReview st ti
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                         verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return st

/-- #10082's pass: the unstood skip before any rejoin. -/
def basePass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let mut st := finishAttested st
  let settled := st.s
  for t in settled.tasks do
    let (ti, _) := taskIndex st.s.tasks t.id
    let (_, ready) := joinInputs settled.tasks t
    if !implements t && ready &&
        (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
        !joinedCurrent settled.tasks t && t.«at» != 0 then
      st := rejoinAttester st ti
      continue
    let (step, ok) := stepAt t t.«at»
    if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
      continue
    let row := rowAt st.s.rows t.id t.«at» step.role
    if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
      continue
    let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
    if !implements t && (rejected || unreported row || !joinedCurrent settled.tasks t) then
      st := rejoinAttester st ti
      continue
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
          (!row.decision.person || row.commit != "" || row.record != "")) then
      st := reenterReview st ti
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                         verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return st

/-- t-g1-pm's `keepHeldApproval`: a person's approval kept on an `unreported` row only. -/
def keepHeldApprovalPm (held : Row) (rows : List Row) : List Row :=
  if unreported held && held.decision.state == DecisionApproved then
    rows.map fun row => if row.task == held.task && row.place == held.place && row.role == held.role
      then { row with decision := held.decision } else row
  else rows

/-- `reenterReview` with t-g1-pm's `keepHeldApprovalPm`. -/
def reenterReviewPm (st : Stepping) (ti : Nat) : Stepping :=
  let t := { st.s.tasks.getD ti default with wait := "" }
  if taskIndex st.s.tasks t.id = (ti, true) ∧ (stepAt t t.«at»).1.phase = Reviewing then
    let entered := enter { st with s.tasks := putTask st.s.tasks ti t } t false default "" default
    { entered with
      s.rows := keepHeldApprovalPm (rowAt st.s.rows t.id t.«at» (stepAt t t.«at»).1.role) entered.s.rows }
  else st

/-- The copy's pass with the re-entry of `reenterReviewPm`. -/
def keepPass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let mut st := finishAttested st
  let settled := st.s
  for t in settled.tasks do
    let (ti, _) := taskIndex st.s.tasks t.id
    let (_, ready) := joinInputs settled.tasks t
    if !implements t && ready &&
        (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
        !joinedCurrent settled.tasks t && t.«at» != 0 then
      st := rejoinAttester st ti
      continue
    let (step, ok) := stepAt t t.«at»
    if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
      continue
    let row := rowAt st.s.rows t.id t.«at» step.role
    let unstood := row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person)
    let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
    if !implements t && (unstood || rejected || unreported row || !joinedCurrent settled.tasks t) then
      st := rejoinAttester st ti
      continue
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
          (!row.decision.person || row.commit != "" || row.record != "")) then
      st := reenterReviewPm st ti
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                         verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return st

/-! ## The rule over every stepping -/

/-- Every task of a pass's input that waits ready for its attestation where its work does not stand, at a line with an
attesting place, leaves its wait, where it implements whenever its review does not let it through. -/
def UnstoodMoves (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
    ∀ j, j < st.s.tasks.length →
      WaitsReady st.s (st.s.tasks.getD j default) → ¬ WorkStandsDoc st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      (implements (st.s.tasks.getD j default) = true → ¬ ReviewLets st.s (st.s.tasks.getD j default)) →
      ((pass st).s.tasks.getD j default).wait ≠ WaitAttestation

/-- The copy keeps the rule: it rejoins a task that implements nothing (`UnstoodRules.pass_rejoins_unstood`) and enters
again the review of one that implements (`UnstoodRules.pass_reenters_unstood`). -/
theorem rule : UnstoodMoves Workflow.settlePass := by
  intro st hN ha hl j hj hw hu hok hlets
  cases hi : implements (st.s.tasks.getD j default)
  · obtain ⟨-, -, hR⟩ := UnstoodRules.pass_rejoins_unstood st hN ha hl
    rw [(hR j hj hi hw hu hok).1]
    show WaitJoin ≠ WaitAttestation
    decide
  · exact (UnstoodRules.pass_reenters_unstood st hN ha hl j hj hi hw (hlets hi)).2.1

/-- The route as the settle's pass reads it. -/
def routeSt : Stepping := { s := route, effects := [], «at» := 300 }

/-- The attester that implements nothing, off main, as the settle's pass reads it. -/
def waitingSt : Stepping := { s := waitingState "", effects := [], «at» := 300 }

/-- `z` is the rule's case on `routeSt`. -/
theorem route_case :
    (routeSt.s.tasks.map (·.id)).Nodup ∧ routeSt.s.attests = true ∧ routeSt.s.lingers = false ∧
      0 < routeSt.s.tasks.length ∧ WaitsReady routeSt.s (routeSt.s.tasks.getD 0 default) ∧
      ¬ WorkStandsDoc routeSt.s (routeSt.s.tasks.getD 0 default) ∧
      (stepAt (routeSt.s.tasks.getD 0 default) (firstAttesting (routeSt.s.tasks.getD 0 default))).2 = true ∧
      (implements (routeSt.s.tasks.getD 0 default) = true → ¬ ReviewLets routeSt.s (routeSt.s.tasks.getD 0 default)) := by
  decide +kernel

/-- `w` is the rule's case on `waitingSt`. -/
theorem waiting_case :
    (waitingSt.s.tasks.map (·.id)).Nodup ∧ waitingSt.s.attests = true ∧ waitingSt.s.lingers = false ∧
      1 < waitingSt.s.tasks.length ∧ WaitsReady waitingSt.s (waitingSt.s.tasks.getD 1 default) ∧
      ¬ WorkStandsDoc waitingSt.s (waitingSt.s.tasks.getD 1 default) ∧
      (stepAt (waitingSt.s.tasks.getD 1 default) (firstAttesting (waitingSt.s.tasks.getD 1 default))).2 = true ∧
      (implements (waitingSt.s.tasks.getD 1 default) = true →
        ¬ ReviewLets waitingSt.s (waitingSt.s.tasks.getD 1 default)) := by
  decide +kernel

/-- The controls. On the route the copy's pass enters `z`'s review again, `z` waiting for nothing; the skip kept for a
task that implements and #10082's pass leave `z` waiting for its attestation and owe nothing. On `w`'s state the copy and
`skipPass` rejoin `w`, and #10082's pass leaves it waiting. With `z`'s row completed every pass moves `z` on to its
merge. -/
theorem controls :
    ((Workflow.settlePass routeSt).s.tasks.getD 0 default).wait = "" ∧
      ((skipPass routeSt).s.tasks.getD 0 default).wait = WaitAttestation ∧ (skipPass routeSt).s.owed = [] ∧
      ((basePass routeSt).s.tasks.getD 0 default).wait = WaitAttestation ∧ (basePass routeSt).s.owed = [] ∧
      ((Workflow.settlePass waitingSt).s.tasks.getD 1 default).wait = WaitJoin ∧
      ((skipPass waitingSt).s.tasks.getD 1 default).wait = WaitJoin ∧
      ((basePass waitingSt).s.tasks.getD 1 default).wait = WaitAttestation ∧
      ((Workflow.settlePass { routeSt with s := reportedFirst }).s.tasks.getD 0 default).«at» = 3 ∧
      ((skipPass { routeSt with s := reportedFirst }).s.tasks.getD 0 default).«at» = 3 ∧
      ((basePass { routeSt with s := reportedFirst }).s.tasks.getD 0 default).«at» = 3 := by
  decide +kernel

/-- The skip kept for a task that implements leaves `z` waiting. -/
theorem refutes_skip : ¬ UnstoodMoves skipPass := by
  intro h
  obtain ⟨hN, ha, hl, hj, hw, hu, hok, hlets⟩ := route_case
  exact h routeSt hN ha hl 0 hj hw hu hok hlets controls.2.1

/-- #10082's pass leaves `w`, which implements nothing, waiting. -/
theorem refutes_base : ¬ UnstoodMoves basePass := by
  intro h
  obtain ⟨hN, ha, hl, hj, hw, hu, hok, hlets⟩ := waiting_case
  exact h waitingSt hN ha hl 1 hj hw hu hok hlets controls.2.2.2.2.2.2.2.1

/-! ## The person's approval decides the re-entered report -/

/-- The rule's last part on the route: after the pass, the reviewer's report of the re-entered review at `h1` is
decided by the person's approval, and `z` passes to its merge. -/
def PersonDecides (pass : Stepping → Stepping) : Prop :=
  ((report (pass routeSt).s 301 (reviewerReport 2)).1.tasks.getD 0 default).«at» = 3

/-- The copy keeps it. -/
theorem decides : PersonDecides Workflow.settlePass := by
  unfold PersonDecides
  decide +kernel

/-- t-g1-pm's re-entry alone drops the person's approval from a row with no completion, so the report leaves the round
open and `z` at its review. -/
theorem refutes_keep : ¬ PersonDecides keepPass := by
  unfold PersonDecides
  decide +kernel

/-- t-g1-pm's case: the person's approval on an `unreported` row (a completion a rejoin kept, no report). -/
def unreportedRoute : Stepping :=
  { routeSt with s := routeWith [{ reviewRow personsApproval with completed := 5 }] }

/-- The control of `refutes_keep`: on t-g1-pm's case the copy and `keepPass` both enter `z`'s review again keeping the
person's approval. -/
theorem keep_control :
    (rowAt (Workflow.settlePass unreportedRoute).s.rows "z" 2 Reviewer).decision = personsApproval ∧
      (rowAt (keepPass unreportedRoute).s.rows "z" 2 Reviewer).decision = personsApproval ∧
      ((keepPass unreportedRoute).s.tasks.getD 0 default).wait = "" := by
  decide +kernel

/-! ## A report at any time stands its work -/

/-- The row a taken report writes reads as completed. -/
def RowStands (rr : State → Core.Time → Report → Row) : Prop := ∀ s t r, (rr s t r).completed ≠ 0

/-- **A report at any time stands its work**: the row rule 17 writes (`ratedRow`) is completed at the report's time
but at least 1, whatever the time. -/
theorem report_stands : RowStands ratedRow := by
  intro s t r
  rw [ratedRow_completed]
  exact max_one_ne_zero t

/-- The row rule 17 wrote before the rule: completed at the report's time. -/
def ratedRowOld (s : State) (t : Core.Time) (r : Report) : Row :=
  { ratedRow s t r with completed := t }

/-- At time 0 the old row reads as not completed. -/
theorem refutes_time : ¬ RowStands ratedRowOld := fun h => h default 0 default rfl

/-- info: 'Workflow.Faults.UnstoodWaits.rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rule
/-- info: 'Workflow.Faults.UnstoodWaits.route_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_case
/-- info: 'Workflow.Faults.UnstoodWaits.waiting_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waiting_case
/-- info: 'Workflow.Faults.UnstoodWaits.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.UnstoodWaits.refutes_skip' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_skip
/-- info: 'Workflow.Faults.UnstoodWaits.refutes_base' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_base
/-- info: 'Workflow.Faults.UnstoodWaits.decides' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms decides
/-- info: 'Workflow.Faults.UnstoodWaits.refutes_keep' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_keep
/-- info: 'Workflow.Faults.UnstoodWaits.keep_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms keep_control
/-- info: 'Workflow.Faults.UnstoodWaits.report_stands' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_stands
/-- info: 'Workflow.Faults.UnstoodWaits.refutes_time' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_time

end Workflow.Faults.UnstoodWaits
