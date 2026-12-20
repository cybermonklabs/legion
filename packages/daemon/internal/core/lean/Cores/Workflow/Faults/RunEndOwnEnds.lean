import Cores.Workflow.SettleRules

/-!
# RunEndOwnEnds: a run end that takes its own stopped `end_step`s for a move's

doc.go: "A run a move of the same step already ended (an end_step of its Task and Place) is not ended again." This
copy of the run end reads every `end_step` the step wrote so far, the pass's own among them, and tells a move's from
the pass's only by Generation 0, as the copy did before `endedInStep` read only the effects written before the pass.
On `gen0State` it ends one of the two Generation-0 runs of the place starting again; `settle_start_runs_end` refutes
it.
-/

namespace Workflow.Faults.RunEndOwnEnds

open Workflow SettleRules

/-- `endedInStep` over every effect so far, a move's `end_step` told by its Generation 0. -/
def endedInStep (st : Stepping) (r : OpenRun) : Bool :=
  r.generation == st.s.generation && st.effects.any fun e =>
    e.kind == EffectEndStep && e.step.generation == 0 && e.step.task == r.task && e.step.place == r.place

/-- `endOverRuns` with that `endedInStep`. -/
def endOverRuns (st : Stepping) (starting : Option StartPlace) : Stepping := Id.run do
  let mut st := st
  let mut kept : List OpenRun := []
  for r in st.s.openRuns do
    if !runOver st.s r starting then
      kept := kept ++ [r]
      continue
    if endedInStep st r then
      continue
    if r.entry > 0 then
      st := mootOwed st (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry) Core.RunEnd
    st := (emit st { (default : Effect) with
      kind := EffectEndStep
      step := { (default : StepRecord) with
        task := r.task, place := r.place, role := r.role, claim := r.claim, entry := r.entry,
        result := ResultStopped, generation := r.generation } }).2
  if kept.length != st.s.openRuns.length then
    st := { st with s.openRuns := kept }
  return st

def settleStart (s : State) (at_ : Core.Time) (starting : StartPlace) : State × List Effect :=
  let st := endOverRuns { s, effects := [], «at» := at_ } (some starting)
  (st.s, st.effects)

/-- On `gen0State` the rule ends both runs of the place starting again; the fault reads the first's stopped
`end_step` as a move's end of the second and ends one. -/
theorem refutes :
    ¬ ∀ (s : State) (t : Core.Time) (starting : StartPlace),
      ∃ B, RunsEnded (some starting) { s, effects := [], «at» := t } B ∧ settleStart s t starting = (B.s, B.effects) := by
  intro h
  obtain ⟨B, hB, hS⟩ := h gen0State 300 { task := "a", place := 1 }
  have h1 : (settleStart gen0State 300 { task := "a", place := 1 }).2.length = 1 := by decide +kernel
  have h2 : (runEnds gen0State [] (some { task := "a", place := 1 })).1.length = 2 := by decide +kernel
  rw [hS, hB] at h1
  simp only [List.nil_append] at h1
  omega

/-- info: 'Workflow.Faults.RunEndOwnEnds.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.RunEndOwnEnds
