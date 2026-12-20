import Cores.Workflow.SettleRules

/-!
# SettleStartRetro: a `SettleStart` that keeps the open retro of the place starting again

doc.go: a run of Starting's Task at Starting's Place is over "whatever its Generation and whether or not RetroOpen",
before every other clause. This copy of the run end reads RetroOpen first, so the open retro of the place starting
again stays open. `settle_start_runs_end` refutes it on `startState`.
-/

namespace Workflow.Faults.SettleStartRetro

open Workflow SettleRules

/-- `runOver` with RetroOpen read before the place starting again. -/
def runOverRetroFirst (s : State) (r : OpenRun) (starting : Option StartPlace) : Bool :=
  if r.retroOpen then false else runOver s r starting

/-- `endOverRuns` with `runOverRetroFirst`. -/
def endOverRuns (st : Stepping) (starting : Option StartPlace) : Stepping := Id.run do
  let settled := st.effects.length
  let mut st := st
  let mut kept : List OpenRun := []
  for r in st.s.openRuns do
    if !runOverRetroFirst st.s r starting then
      kept := kept ++ [r]
      continue
    if endedInStep st r settled then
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

/-- On `startState` the place starting again holds the tester's open retro: the rule ends it, with its owed task, and
the fault ends only the implementer's run of Generation 2. -/
theorem refutes :
    ¬ ∀ (s : State) (t : Core.Time) (starting : StartPlace),
      ∃ B, RunsEnded (some starting) { s, effects := [], «at» := t } B ∧ settleStart s t starting = (B.s, B.effects) := by
  intro h
  obtain ⟨B, hB, hS⟩ := h startState 300 { task := "a", place := 2 }
  have h1 : (settleStart startState 300 { task := "a", place := 2 }).2.length = 1 := by decide +kernel
  have h2 : (runEnds startState [] (some { task := "a", place := 2 })).1.length = 3 := by decide +kernel
  rw [hS, hB] at h1
  simp only [List.nil_append] at h1
  omega

/-- info: 'Workflow.Faults.SettleStartRetro.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.SettleStartRetro
