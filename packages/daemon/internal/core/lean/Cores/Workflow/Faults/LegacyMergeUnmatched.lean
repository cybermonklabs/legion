import Cores.Workflow.LegacyMerge

/-!
# Planted: a boot conversion that owes the merger without its matching entry

The conversion a merge held for its children could be written as the bare owe of the merger's start: the `owe_task`
of the merge's role, at the entry a live move would raise, and that owe's `open`, which are exactly the two effects
`LegacyMerge.convert_owes_merger` reads. The live entry also writes the run of that entry beside the owe
(`enterReady`'s `putRun`, `Step.lean`), which every later read of the role's entries counts (`highestEntry`); the
bare owe does not. Its effects' kinds are the live entry's (`fires`), so a check of the effects' kinds alone cannot
tell them apart. It is refuted twice: it is not the live entry (`refutes_live`, against `ConvertIsLiveEntry`), and it
leaves an owed entry above every entry the state reads (`refutes_entries`, against `ConvertKeepsEntriesBelow`, the
contract's `EntriesBelow`), from the state `released`, where the copy's own conversion keeps `EntriesBelow`
(`LegacyMerge.convert_entries_below`, the control) and is the live entry (`LegacyMerge.convert_is_live_entry`).
-/

namespace Workflow.Faults.LegacyMergeUnmatched

open Workflow LegacyMerge

/-- The planted conversion: where the conversion applies, the owe of the merge's start at the entry a live move would
raise, and its `open`, with no run of that entry written. -/
def faultyConvert (s : State) (at_ : Core.Time) (p : StartPlace) : State × List Effect :=
  if convertsLegacyMerge s p then
    let t := s.tasks.getD (taskIndex s.tasks p.task).1 default
    let stp := (stepAt t p.place).1
    let st := owe { s, effects := [], «at» := at_ } EffectOweTask { (default : Owe) with
      claim := claimOf s t p.place, role := stp.role, task := t.id, place := p.place, phase := stp.phase,
      entry := max (highestEntry s.runs stp.role) (roleEntry s.entries stp.role) + 1 }
    (st.s, st.effects)
  else (s, [])

/-- The copy's step, with the planted conversion. -/
def faultyStep (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventConvertLegacyMerge then faultyConvert s e.«at» e.starting else step s e

/-- The plant emits the live entry's kinds of effect, owing entry 1, and leaves the merge with no run of it. -/
theorem fires :
    (faultyStep released conv).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
      (faultyStep released conv).1.owed =
        [{ effect := 5, claim := "LEG-7/merger", task := "m", place := 2, role := Merger, entry := 1 }] ∧
      (entryRun (faultyStep released conv).1.runs "m" 2 Merger).2 = false ∧
      ¬ Progress.EntriesBelow (faultyStep released conv).1 := by
  decide +kernel

/-- The plant is not the live entry. -/
theorem refutes_live : ¬ ConvertIsLiveEntry faultyStep := fun h =>
  absurd (h released 300 "m" 2 (by decide +kernel)) (by decide +kernel)

/-- The plant breaks the contract's `EntriesBelow`. -/
theorem refutes_entries : ¬ ConvertKeepsEntriesBelow faultyStep := fun h =>
  absurd (h released conv rfl (by decide +kernel)) (by decide +kernel)

/-- The control: from the same state the copy's conversion is the live entry and keeps `EntriesBelow`. -/
theorem control :
    step released conv = liveEntry released 300 (released.tasks.getD 0 default) ∧
      Progress.EntriesBelow (step released conv).1 :=
  ⟨convert_owes_merger.2.2.2.2.2, convert_entries_below.2⟩

end Workflow.Faults.LegacyMergeUnmatched
