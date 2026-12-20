import Cores.Daemon.TableWitnesses

/-! Planted fault: an Open of an episode at or below its Highest makes a second entry. -/

namespace Daemon.Faults

open Daemon.Witness

def stepRepeatOpen (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "open" ∧ above t.highest (openID e.open_) = false then
    ({ t with entries := t.entries ++
        [newEntry l e.at_ (e.at_ + (l.work e.open_.workLimit).1) e.open_] }, [])
  else stepTable l t e

def repeatOpenRun : List TableEvent := [openEvent 1000 (deliver task), openEvent 2000 (deliver task)]

theorem repeat_open_breaks_obligation_created : ¬ Created stepRepeatOpen := by
  rintro ⟨-, hrepeat, -⟩
  have := hrepeat defaultLimits (stateAt stepRepeatOpen defaultLimits repeatOpenRun 1)
    (openEvent 2000 (deliver task)) rfl (by decide)
  revert this
  decide

/-- info: 'Daemon.Faults.repeat_open_breaks_obligation_created' depends on axioms: [propext] -/
#guard_msgs in #print axioms repeat_open_breaks_obligation_created

end Daemon.Faults
