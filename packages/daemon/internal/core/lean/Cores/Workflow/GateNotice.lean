import Cores.Workflow.SettleAttest

/-!
# The tell of a stall at the merge's gate, read once

`tellGateNotice` (`Attest.lean`) owns the told record of a stall at the merge's gate (`SettleAttest.stallTold`: one per
issue, generation, task and join attempt), its write and the architect's notice. `tellGateStalled` and
`tellGateWorkStalled` hand it their own notice (`gateStalledNotice`, `gateWorkStalledNotice`) and differ in nothing
else. `tellGateNotice_cases` reads it once: where the record stands it changes nothing; else it puts the record and adds
the notice it is given as its one effect. What either tell keeps is read from that case split alone:

- `tellGateNotice_spec`: it writes no task, removes no told record, leaves the stall's record standing, keeps the issue
  and the generation and only adds effects; where the record stood it changes nothing, else its one effect is the
  notice it was given.
- `keeps3_tellGateNotice` and `tellGateNotice_frame`: of the state it writes the told records and the effect counter
  alone (`SettleAttest.Keeps3`), so no task and no row.
-/

namespace Workflow
namespace GateNotice

open SettleAttest

/-- **The tell of a stall at the merge's gate** (`tellGateNotice`), whichever notice `n` it is handed: where the stall's
told record stands it changes nothing; else it puts that record and emits `n`. -/
theorem tellGateNotice_cases (x : Stepping) (t : Task) (n : Notice) :
    (stallTold x.s t ∈ x.s.told ∧ tellGateNotice x t n = x) ∨
      (stallTold x.s t ∉ x.s.told ∧ tellGateNotice x t n =
        (emit { x with s.told := putTold x.s.told (stallTold x.s t) }
          { (default : Effect) with kind := EffectNotice, notice := n }).2) := by
  unfold Workflow.tellGateNotice
  dsimp only [Id.run, pure, bind]
  split
  · rename_i hc
    exact Or.inl ⟨List.contains_iff_mem.mp hc, rfl⟩
  · rename_i hc
    exact Or.inr ⟨fun hm => hc (List.contains_iff_mem.mpr hm), rfl⟩

/-- The tell writes no task and tells the stall of `t` once: where its told record stands, it changes nothing; else it
puts the record and emits the notice `n` as its one effect. It removes no told record and keeps the issue and the
generation. -/
theorem tellGateNotice_spec (x : Stepping) (t : Task) (n : Notice) :
    (tellGateNotice x t n).s.tasks = x.s.tasks ∧
    (∀ m ∈ x.s.told, m ∈ (tellGateNotice x t n).s.told) ∧
    stallTold x.s t ∈ (tellGateNotice x t n).s.told ∧
    (tellGateNotice x t n).s.issue = x.s.issue ∧ (tellGateNotice x t n).s.generation = x.s.generation ∧
    (∃ l, (tellGateNotice x t n).effects = x.effects ++ l) ∧
    (stallTold x.s t ∈ x.s.told → tellGateNotice x t n = x) ∧
    (stallTold x.s t ∉ x.s.told → ∃ f, (tellGateNotice x t n).effects = x.effects ++ [f] ∧
      f.kind = EffectNotice ∧ f.notice = n) := by
  rcases tellGateNotice_cases x t n with ⟨hm, h⟩ | ⟨hn, h⟩ <;> rw [h]
  · exact ⟨rfl, fun _ h => h, hm, rfl, rfl, ⟨[], (List.append_nil _).symm⟩, fun _ => rfl, fun hn => absurd hm hn⟩
  · have hput : stallTold x.s t ∈ putTold x.s.told (stallTold x.s t) := mem_put_self _ _ _
    rw [emit_eq]
    exact ⟨rfl, fun m h => (mem_putTold_of_mem h : m ∈ putTold x.s.told (stallTold x.s t)), hput, rfl, rfl, ⟨_, rfl⟩,
      fun hm => absurd hm hn, fun _ => ⟨_, rfl, rfl, rfl⟩⟩

/-- The tell writes, of the state, its told record and the effect counter alone, or nothing where that record
stands. -/
theorem keeps3_tellGateNotice (x : Stepping) (t : Task) (n : Notice) : Keeps3 x.s (tellGateNotice x t n).s := by
  rcases tellGateNotice_cases x t n with ⟨-, h⟩ | ⟨-, h⟩ <;> rw [h]
  · exact Keeps3.refl _
  · exact rfl

/-- The tell writes no task and no row. -/
theorem tellGateNotice_frame (x : Stepping) (t : Task) (n : Notice) :
    (tellGateNotice x t n).s.tasks = x.s.tasks ∧ (tellGateNotice x t n).s.rows = x.s.rows := by
  have h := congrArg State.rows (keeps3_tellGateNotice x t n)
  exact ⟨(tellGateNotice_spec x t n).1, h⟩

end GateNotice
end Workflow
