import Cores.Daemon.TableWitnesses

/-! Planted fault (fresh reader, `FreshTableStop.extraJoin`): every restart also answers an
`outage_join` of item 0 for `task`, even of the empty table, an act at no point of no open entry
(R7, "Escalation points": each act is at its point; `table.go:20-22`; `table.go:32`: "A restart
changes nothing"). -/

namespace Daemon.Faults

open Daemon.Witness

def stepExtraJoin : StepFn := fun l t e =>
  if e.kind = "restart" then
    ((stepTable l t e).1, (stepTable l t e).2 ++
      [{ id := t.lastEffect + 1, kind := "outage_join", ref := task, item := 0 }])
  else stepTable l t e

/-- The join the fault answers at a restart of the empty table. -/
def extraJoinEffect : TableEffect := { id := 1, kind := "outage_join", ref := task, item := 0 }

theorem extra_join_breaks_effects_emitted : ¬ EffectsEmitted stepExtraJoin := by
  rintro ⟨-, -, -, -, hjust, -⟩
  have h := hjust defaultLimits Table.empty (restartEvent 1000) extraJoinEffect (by decide)
  unfold EffectJustified at h
  rcases h with ⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩ | ⟨-, h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩ |
      ⟨h, -⟩ | ⟨h, -⟩ <;>
    exact absurd h (by decide)

/-- The control: at the same restart the copy answers nothing, where the fault answers the join. -/
theorem extra_join_valid :
    (stepTable defaultLimits Table.empty (restartEvent 1000)).2 = [] ∧
    (stepExtraJoin defaultLimits Table.empty (restartEvent 1000)).2 = [extraJoinEffect] := by
  decide

/-- info: 'Daemon.Faults.extra_join_breaks_effects_emitted' depends on axioms: [propext] -/
#guard_msgs in #print axioms extra_join_breaks_effects_emitted
/-- info: 'Daemon.Faults.extra_join_valid' depends on axioms: [propext] -/
#guard_msgs in #print axioms extra_join_valid

end Daemon.Faults
