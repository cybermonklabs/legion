import Cores.Workflow.Witnesses.MergedFailureEvidence
import Cores.Workflow.Proofs

/-!
# HeldFailureEndsPassed: the settle that ended a standing failure's run passed, refuted by R7

Before the fix the settle moved on a task whose row's failure stood as defects of work on main (`mergedFailure`) with
the run ended as `endingOf` reads it, which names no result, so the move ended it passed. Where the report found the task
held at its merge gate and the same step's settle opened the gate, the failed run ended passed
(`Witnesses/MergedFailureEvidence`'s `gateOpensState`: `u` moves on and is made done, which opens `a`'s gate).

`plant` is the copy's `step`, but a taken report's settle runs `oldSettleBody`, the copy's loop body without that
override. `refutes` refutes it by `MergedFailureStands`' end clause on `gateOpensState`; `controls` shows the copy ends
that run failed, returning nowhere.
-/

namespace Workflow.Faults.HeldFailureEndsPassed

open Workflow Workflow.Witnesses.MergedFailureEvidence Workflow.MergedNeverBack

/-- The body of the copy's settle loop (`settlePass`) before the fix: the settle's move ends the run as `endingOf`
reads it. -/
def oldSettleBody (settled : State) (t : Task) (st : Stepping) : Id (ForInStep Stepping) := do
  let (ti, _) := taskIndex st.s.tasks t.id
  let (_, ready) := joinInputs settled.tasks t
  if !implements t && ready &&
      (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
      !joinedCurrent settled.tasks t && t.«at» != 0 then
    return .yield (rejoinAttester st ti)
  let (step, ok) := stepAt t t.«at»
  if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
    return .yield st
  let row := rowAt st.s.rows t.id t.«at» step.role
  if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
    return .yield st
  let merged := mergedFailure st.s t row
  let rejected := (row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested) && !merged
  if !implements t && (!joinedCurrent settled.tasks t || mayRejoinAttester st.s t && (rejected || unreported row)) then
    return .yield (rejoinAttester st ti)
  if step.phase == Reviewing && !onMain t && !merged &&
      !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
        (!row.decision.person || row.commit != "" || row.record != "")) then
    return .yield st
  let (word, writer) := handoffOf step.phase
  let word := if writer != row.role then "" else word
  let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
  let (ended, worked) := endingOf st.s t step.phase row entry
  return .yield (moveOn st ti { word, version := row.version, role := row.role, session := row.session,
                                head := row.commit, verdict := row.verdict, summary := row.summary,
                                body := row.report } ended worked)

/-- A pass of the settle of the attestations with `oldSettleBody`. -/
def oldPass (st : Stepping) : Stepping :=
  if (!st.s.attests || st.s.lingers) = true then st
  else Id.run (forIn (finishAttested st).s.tasks (finishAttested st) (oldSettleBody (finishAttested st).s))

/-- The copy's loop (`settleRounds`) over `oldPass`. -/
def oldRounds : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := oldPass st
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks then next
    else oldRounds fuel next

/-- The settle of the attestations with `oldSettleBody`: the copy's settle (`settleAttestations`), its pass repeated,
with that pass's body replaced. -/
def oldSettle (st : Stepping) : Stepping :=
  oldRounds (st.s.tasks.length + 1) st

/-- The copy's `step`, but a taken report settles with `oldSettle` (`report_afterTaken`: the copy settles
`afterTaken`). -/
def plant (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport && decide (Taken s e.report) then
    let x := oldSettle (afterTaken s e.«at» e.report)
    (x.s, x.effects)
  else step s e

def ev : Event := NewReport 200 noRunReport

/-- The plant ends `a`'s held failed run passed once the settle opens its gate. -/
theorem plant_ends_passed :
    ((plant gateOpensState ev).2.filter (fun e => e.kind == EffectEndStep && e.step.task == "a")).map
      (fun e => (e.step.place, e.step.result, e.step.returnedTo)) = [(1, ResultPassed, 0)] := by
  decide +kernel

/-- The copy ends that run failed, returning nowhere. -/
theorem controls :
    Rows.Contract gateOpensState ∧ SortedUniqueRows gateOpensState ∧ SortedUniqueEvidence gateOpensState ∧
    Taken gateOpensState noRunReport ∧ Current gateOpensState noRunReport ∧
    Case.late gateOpensState noRunReport = false ∧ reportedFailureNames gateOpensState noRunReport = ["a"] ∧
    onMain (taskOf gateOpensState.tasks "a").1 = true ∧
    (Case.task gateOpensState noRunReport).id = "a" ∧ (Case.task gateOpensState noRunReport).«at» = 1 ∧
    ((step gateOpensState ev).2.filter (fun e => e.kind == EffectEndStep && e.step.task == "a")).map
      (fun e => (e.step.place, e.step.result, e.step.returnedTo)) = [(1, ResultFailed, 0)] := by
  unfold Rows.Contract Rows.ImplementsAtSteps
  decide +kernel

/-- R7's end clause refutes the plant: the end of `a`'s failed run at place 1 must be failed. -/
theorem refutes : ¬ StepMergedNeverBack plant := by
  intro h
  obtain ⟨hc, hsr, hse, hT, hC, hl, hn, hm, hid, hat, -⟩ := controls
  have hn' : reportedFailureNames gateOpensState ev.report = ["a"] := hn
  have hS := (h gateOpensState ev hc).2 rfl hT hC hl hsr hse (by rw [hn']; decide)
    (by rw [hn']; intro id hid'; simp only [List.mem_singleton] at hid'; subst hid'; exact hm)
  have hend := hS.2.2.2
  have hp := plant_ends_passed
  generalize hL : (plant gateOpensState ev).2 = L at hp hend
  have hmem : ∃ f ∈ L, f.kind = EffectEndStep ∧ f.step.task = "a" ∧ f.step.place = 1 ∧
      f.step.result = ResultPassed := by
    have h1 : (1, ResultPassed, (0 : Int64)) ∈
        (L.filter (fun e => e.kind == EffectEndStep && e.step.task == "a")).map
          (fun e => (e.step.place, e.step.result, e.step.returnedTo)) := by rw [hp]; exact List.mem_singleton_self _
    obtain ⟨f, hf, he⟩ := List.mem_map.1 h1
    obtain ⟨hfL, hk⟩ := List.mem_filter.1 hf
    simp only [Bool.and_eq_true, beq_iff_eq] at hk
    simp only [Prod.mk.injEq] at he
    exact ⟨f, hfL, hk.1, hk.2, he.1, he.2.1⟩
  obtain ⟨f, hf, hk, htk, hpl, hres⟩ := hmem
  have := (hend f hf hk (htk.trans hid.symm) (hpl.trans hat.symm)).1
  rw [hres] at this
  exact absurd this (by decide)

/--
info: 'Workflow.Faults.HeldFailureEndsPassed.plant_ends_passed' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms plant_ends_passed
/-- info: 'Workflow.Faults.HeldFailureEndsPassed.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.HeldFailureEndsPassed.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.HeldFailureEndsPassed
