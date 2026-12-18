import Cores.Workflow.Proofs
import Cores.Workflow.ReviewHandler
import Cores.Workflow.WorkUnstoodRules

/-!
# WorkUnstoodWaits: the settle waits for a report no waiting task will make

LEGION's decision of 2026-12-18 08:34Z, item (9) (#10082), on the progress guarantee's exclusion `WorkNotStanding`:
model the engine's review handler as a write (`ReviewHandler.lean`) and change the rule, with no contract on the time of
a report left. The rule has two halves.

1. The settle rejoins an attester that waits for its attestation, its join ready and its own work not on main, where its
   work does not stand (`WorkUnstoodRules.lean`). `settlePass` here is the pass at `origin/infra-6532/stale-evidence`
   1c9a1df9, before the rule: it skips such a task. `UnstoodRejoins` is the rule over every stepping; the copy keeps it
   (`rule`), and the old pass does not (`refutes`), on the review handler's route (`ReviewHandler.afterReview` with `a`
   passed again): the reviewer's own request for changes, before it completed, failed `a` and left `m` waiting at a row
   no report completed; once `a` passed again the old pass still skips `m`, and nothing else moves it.
2. A report at any time stands its work: the row a taken report writes (`ratedRow`, the statement's reading of rule
   17) is completed as at least 1 (`report_stands`). `ratedRowOld` is that row at e35f4e35, completed at the report's
   time: at time 0 it reads as not completed (`refutes_time`), the route the copy reached `WorkNotStanding` by before.

`controls`: the copy's pass rejoins `m` and asks its join, the old pass leaves it waiting and asks none; with `m`'s row
completed (`stoodCase`) both rejoin it, on the request for changes, so the two differ by the work's standing alone.
-/

namespace Workflow.Faults.WorkUnstoodWaits

open Workflow SettleAttest

/-- The settle's pass at 1c9a1df9, before the rule: a wait whose work does not stand is skipped, whatever the task. -/
def settlePass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let mut st := finishAttested st
  let settled := st.s
  for t in settled.tasks do
    let (ti, _) := taskIndex st.s.tasks t.id
    let (_, ready) := joinInputs settled.tasks t
    if !implements t && !onMain t && ready &&
        (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked ||
          t.state == TaskDone && ownEvidenceStale settled t) &&
        (!joinedCurrent settled.tasks t || (t.state == TaskPassed || t.state == TaskDone) && ownEvidenceStale settled t) then
      st := rejoinAttester st ti
      continue
    let (step, ok) := stepAt t t.«at»
    if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
      continue
    let row := rowAt st.s.rows t.id t.«at» step.role
    if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
      continue
    let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
    if !implements t && !onMain t && (rejected || !joinedCurrent settled.tasks t || ownEvidenceStale settled t) then
      st := rejoinAttester st ti
      continue
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead) then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                         verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return st

/-- The rule's first half as a property of a pass: every attester of the input that implements nothing, its own work
not on main, waiting ready for its attestation where its work does not stand, with an attesting place, is rejoined. -/
def UnstoodRejoins (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
    ∀ j, j < st.s.tasks.length →
      implements (st.s.tasks.getD j default) = false → onMain (st.s.tasks.getD j default) = false →
      WaitsReady st.s (st.s.tasks.getD j default) → ¬ WorkStandsDoc st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      (pass st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default)

/-- The copy keeps the first half. -/
theorem rule : UnstoodRejoins Workflow.settlePass := by
  intro st hN ha hlin j hj hi hmn hw hu hok
  obtain ⟨m, -, hR⟩ := WorkUnstood.pass_rejoins_unstood st hN ha hlin
  exact (hR j hj hi hmn hw hu hok).1

/-- `max t 1` is never 0. -/
theorem max_one_ne_zero (t : Core.Time) : max t 1 ≠ 0 := by
  show (if t ≤ 1 then (1 : Int64) else t) ≠ 0
  split
  · decide
  · rename_i h
    intro h0
    subst h0
    exact h (by decide)

/-- The rule's second half as a property of the row a taken report writes: it reads as completed. -/
def RowStands (rr : State → Core.Time → Report → Row) : Prop := ∀ s t r, (rr s t r).completed ≠ 0

/-- **A report at any time stands its work**: the row rule 17 writes (`ratedRow`) is completed, whatever the time. -/
theorem report_stands : RowStands ratedRow := by
  intro s t r
  unfold ratedRow
  split <;> exact max_one_ne_zero t

/-- The row rule 17 wrote at e35f4e35: completed at the report's time. -/
def ratedRowOld (s : State) (t : Core.Time) (r : Report) : Row :=
  { ratedRow s t r with completed := t }

/-- At time 0 the old row reads as not completed. -/
theorem refutes_time : ¬ RowStands ratedRowOld := fun h => h default 0 default rfl

/-! ## The route, and its control -/

/-- The review handler's route once `a` passed again (`ReviewHandler.inputPassesAgain`), as the input of the close's
settle. -/
def stuck : Stepping := { s := ReviewHandler.inputPassesAgain ReviewHandler.afterReview, effects := [], «at» := 300 }

/-- The control: the same, `m`'s row completed at 250. -/
def stoodCase : Stepping :=
  { stuck with s.rows := stuck.s.rows.map fun row =>
      if row.task == "m" && row.place == 1 && row.role == Reviewer then { row with completed := 250 } else row }

/-- `m` is the rule's case on `stuck`. -/
theorem facts :
    (stuck.s.tasks.map (·.id)).Nodup ∧ stuck.s.attests = true ∧ stuck.s.lingers = false ∧
    1 < stuck.s.tasks.length ∧ implements (stuck.s.tasks.getD 1 default) = false ∧
    onMain (stuck.s.tasks.getD 1 default) = false ∧ WaitsReady stuck.s (stuck.s.tasks.getD 1 default) ∧
    ¬ WorkStandsDoc stuck.s (stuck.s.tasks.getD 1 default) ∧
    (stepAt (stuck.s.tasks.getD 1 default) (firstAttesting (stuck.s.tasks.getD 1 default))).2 = true := by
  decide +kernel

/-- The controls: the copy's pass rejoins `m` and asks its join; the old pass leaves it waiting for its attestation and
asks no join; with `m`'s row completed, both rejoin it. -/
theorem controls :
    (Workflow.settlePass stuck).s.tasks.getD 1 default = Rejoined (stuck.s.tasks.getD 1 default) ∧
    (Workflow.settlePass stuck).effects.any (fun f => f.kind == EffectJoin && f.join.task == "m") = true ∧
    ((settlePass stuck).s.tasks.getD 1 default).wait = WaitAttestation ∧
    (settlePass stuck).effects.any (fun f => f.kind == EffectJoin && f.join.task == "m") = false ∧
    WorkStandsDoc stoodCase.s (stoodCase.s.tasks.getD 1 default) ∧
    (Workflow.settlePass stoodCase).s.tasks.getD 1 default = Rejoined (stoodCase.s.tasks.getD 1 default) ∧
    (settlePass stoodCase).s.tasks.getD 1 default = Rejoined (stoodCase.s.tasks.getD 1 default) := by
  decide +kernel

/-- The old pass skips the route's `m`. -/
theorem refutes : ¬ UnstoodRejoins settlePass := by
  intro h
  obtain ⟨hN, ha, hl, hj, hi, hm, hw, hu, hok⟩ := facts
  have h1 := h stuck hN ha hl 1 hj hi hm hw hu hok
  have h2 := congrArg Task.wait h1
  rw [controls.2.2.1] at h2
  exact absurd h2 (by decide)

/-- info: 'Workflow.Faults.WorkUnstoodWaits.rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rule
/-- info: 'Workflow.Faults.WorkUnstoodWaits.report_stands' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_stands
/-- info: 'Workflow.Faults.WorkUnstoodWaits.refutes_time' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_time
/-- info: 'Workflow.Faults.WorkUnstoodWaits.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.WorkUnstoodWaits.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.WorkUnstoodWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.WorkUnstoodWaits
