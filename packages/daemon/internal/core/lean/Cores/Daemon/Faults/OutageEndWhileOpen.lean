import Cores.Daemon.Faults.EndItemEarly

/-! Planted fault (acceptance D1, `Cores/Acceptance/Daemon/TableOutageEndEarly.lean`): a valid Close
of an entry while an outage item is open also answers `outage_end` of that item, whether or not
another entry is still in it. Its tables are the copy's; only the answer to the item's executor is
wrong, so the executor ends the Dispatch item while an obligation of it is open (R14: "The outage
ends when no obligation of it is open"). The `outage_end` takes the outage row's next id. -/

namespace Daemon.Faults

open Core Daemon.Witness

/-- A valid Close of a held entry while an outage item is open. -/
def endFires (t : Table) (e : TableEvent) : Bool :=
  e.kind == "close" && validOutcome e.close.kind e.close.outcome &&
    (find? (closeID e.close) t.entries).isSome && t.outage.item != 0

def stepOutageEndWhileOpen (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if endFires t e then
    ((stepTable l t e).1, (stepTable l t e).2 ++
      [{ id := (stepTable l t e).1.outage.lastEffect + 1, kind := "outage_end",
         item := t.outage.item }])
  else stepTable l t e

/-- The `outage_end` the fault answers at `closeTask`: the two joins of `twoInItem` took the outage
row's ids 1 and 2. -/
def earlyEnd : TableEffect := { id := 3, kind := "outage_end", item := 1 }

/-- Over the project's run of `LEG-7`, the `outage_end` at `closeTask` leaves item 1 open. -/
theorem outage_end_while_open_breaks_project_outage_holds :
    ¬ ProjectOutageHolds stepOutageEndWhileOpen := by
  rintro ⟨-, -, hend, -⟩
  have := (hend defaultLimits issueOf closeInItem 4 earlyEnd (by decide) rfl).2.2.1
  revert this
  decide

/-- The same `outage_end` is no effect the rules give: item 1 is still open after it. -/
theorem outage_end_while_open_breaks_effects_emitted : ¬ EffectsEmitted stepOutageEndWhileOpen := by
  rintro ⟨-, -, -, -, hjust, -⟩
  have h := hjust defaultLimits
    (stateAt stepOutageEndWhileOpen defaultLimits
      (alone stepOutageEndWhileOpen defaultLimits twoInItem) 4) closeTask
    earlyEnd (by decide)
  unfold EffectJustified at h
  rcases h with ⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩ | ⟨-, -, -, hall, -⟩ | ⟨h, -⟩ |
      ⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩
  all_goals first
    | exact absurd h (by decide)
    | (revert hall; decide)

/-- The control: at `closeTask` the copy answers nothing and keeps item 1 open with `other` in it,
where the fault answers `outage_end` of item 1. -/
theorem outage_end_while_open_valid :
    (stepTable defaultLimits (stateAt stepTable defaultLimits (alone stepTable defaultLimits twoInItem)
      4) closeTask).2 = [] ∧
    (stepTable defaultLimits (stateAt stepTable defaultLimits (alone stepTable defaultLimits twoInItem)
      4) closeTask).1.outage.item = 1 ∧
    (find? other (stepTable defaultLimits (stateAt stepTable defaultLimits
      (alone stepTable defaultLimits twoInItem) 4) closeTask).1.entries).map (·.outage) = some 1 ∧
    (stepOutageEndWhileOpen defaultLimits (stateAt stepOutageEndWhileOpen defaultLimits
      (alone stepOutageEndWhileOpen defaultLimits twoInItem) 4) closeTask).2 = [earlyEnd] ∧
    projectEffectsAt stepOutageEndWhileOpen defaultLimits issueOf closeInItem 4 = [earlyEnd] := by
  decide

/--
info: 'Daemon.Faults.outage_end_while_open_breaks_project_outage_holds' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms outage_end_while_open_breaks_project_outage_holds
/--
info: 'Daemon.Faults.outage_end_while_open_breaks_effects_emitted' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms outage_end_while_open_breaks_effects_emitted
/--
info: 'Daemon.Faults.outage_end_while_open_valid' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms outage_end_while_open_valid

end Daemon.Faults
