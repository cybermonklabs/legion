import Cores.Daemon.TableProofs
import Cores.Daemon.TableWitnesses

/-!
# Acceptance: the do-nothing table against each registered table statement

`idStep` answers every event with the table unchanged and no effect. It satisfies four of the
table's registered statements (`DeadlineMet`, `OutageHolds`, `OwnerToldAtCheck`, `NoticeDischarge`):
each is a permission shape whose hypothesis is the step's own output or a table the step itself
built. Three statements reject it (`Created`, `Kept`, `EffectsEmitted`), so the set as a whole
rejects the do-nothing table, but no one of the four alone does.
-/

namespace AcceptDaemon.DoNothing

open Daemon Core Daemon.Witness

def idStep : StepFn := fun _ t _ => (t, [])

theorem runOf_id (l : Limits) : ∀ (evs : List TableEvent) (t : Table), runOf idStep l t evs = t
  | [], _ => rfl
  | _ :: es, t => runOf_id l es t

theorem id_deadline_met : DeadlineMet idStep := by
  intro l evs i j a ev ha
  unfold effectsAt at ha
  split at ha <;> simp [idStep] at ha

theorem id_outage_holds : OutageHolds idStep := by
  refine ⟨?_, ?_, ?_⟩
  · intro l evs
    rw [runOf_id]
    simp [OutageInv, Table.empty]
  · intro l evs e x _ _ hx
    rw [runOf_id] at hx
    simp [Table.empty, find?] at hx
  · intro l t e _ hne
    exact absurd rfl hne

theorem id_owner_told : OwnerToldAtCheck idStep := by
  intro l evs k a ha
  unfold effectsAt at ha
  split at ha <;> simp [idStep] at ha

theorem id_notice_discharge : NoticeDischarge idStep := by
  intro l t e id x _ hx hgone
  change find? id t.entries = none at hgone
  rw [hx] at hgone
  cases hgone

theorem id_not_created : ¬ Created idStep := by
  rintro ⟨hmade, -⟩
  obtain ⟨x, hx, -⟩ := hmade defaultLimits Table.empty (openEvent 1000 (deliver task)) rfl
    (by decide) (by simp only [OpenValid]; decide)
  simp [idStep, Table.empty] at hx

theorem id_not_kept : ¬ Kept idStep := by
  rintro ⟨hkept, -⟩
  have hx : find? task (stateAt stepTable defaultLimits [openEvent 1000 (deliver task)] 1).entries =
      some (newEntry defaultLimits 1000 121000 (deliver task)) := by decide
  have hgone := (hkept defaultLimits _ (closeEvent 2000 ⟨"step", "LEG-7", 3, "delivered"⟩) task _
    hx).2 (Or.inl ⟨rfl, by decide, by decide⟩)
  change find? task (stateAt stepTable defaultLimits [openEvent 1000 (deliver task)] 1).entries =
    none at hgone
  rw [hx] at hgone
  cases hgone

theorem id_not_effects_emitted : ¬ EffectsEmitted idStep := by
  rintro ⟨hwork, -⟩
  have := hwork defaultLimits (stateAt stepTable defaultLimits [openEvent 1000 (deliver task)] 1)
    (pointEvent 121000 task pointWork) (newEntry defaultLimits 1000 121000 (deliver task))
    rfl rfl (by decide) (by decide) (by decide)
  simp [idStep] at this

#print axioms id_deadline_met
#print axioms id_outage_holds
#print axioms id_owner_told
#print axioms id_notice_discharge
#print axioms id_not_created
#print axioms id_not_kept
#print axioms id_not_effects_emitted

end AcceptDaemon.DoNothing
