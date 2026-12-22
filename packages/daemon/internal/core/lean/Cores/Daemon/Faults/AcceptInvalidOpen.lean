import Cores.Daemon.TableWitnesses

/-! Planted fault: an Open with no `until` and a Bound no core names makes an entry, its owner told at
once, instead of being refused. -/

namespace Daemon.Faults

open Daemon.Witness

def stepAcceptInvalidOpen (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "open" ∧ e.open_.until = 0 ∧ (l.work e.open_.workLimit).2 = false ∧
      above t.highest (openID e.open_) = true then
    ({ t with entries := t.entries ++ [newEntry l e.at_ e.at_ e.open_] }, [])
  else stepTable l t e

def invalidOpen : TableEvent := openEvent 1000 ⟨"wait", "w2", 1, architect, "", 0⟩

theorem accept_invalid_open_breaks_obligation_created : ¬ Created stepAcceptInvalidOpen := by
  rintro ⟨-, -, hrefused, -⟩
  have := hrefused defaultLimits Table.empty invalidOpen rfl (by decide)
    (by simp only [OpenValid]; decide)
  revert this
  decide

/-- The control: at the same Open the copy makes no entry and answers `refuse_open`, where the fault
makes an entry and answers nothing. -/
theorem accept_invalid_open_control :
    (stepTable defaultLimits Table.empty invalidOpen).1.entries = [] ∧
    (stepTable defaultLimits Table.empty invalidOpen).2.map (·.kind) = ["refuse_open"] ∧
    (stepAcceptInvalidOpen defaultLimits Table.empty invalidOpen).1.entries.length = 1 ∧
    (stepAcceptInvalidOpen defaultLimits Table.empty invalidOpen).2 = [] := by
  decide

/--
info: 'Daemon.Faults.accept_invalid_open_breaks_obligation_created' depends on axioms: [propext]
-/
#guard_msgs in #print axioms accept_invalid_open_breaks_obligation_created
/-- info: 'Daemon.Faults.accept_invalid_open_control' depends on axioms: [propext] -/
#guard_msgs in #print axioms accept_invalid_open_control

end Daemon.Faults
