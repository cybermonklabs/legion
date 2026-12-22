import Cores.Daemon.TableProofs
import Cores.Daemon.TableWitnesses
import Cores.Daemon.Faults.OutageDoNothing

/-!
# Acceptance: the do-nothing table against each registered table statement, converted

`idStep` answers every event with the table unchanged and no effect. At the acceptance
(`origin/infra-6532/accept-join` 406e842f) it satisfied four of the table's registered statements
(`DeadlineMet`, `OutageHolds`, `OwnerToldAtCheck`, `NoticeDischarge`): each is a permission shape
whose hypothesis is the step's own output or a table the step itself built. `OutageHolds` now
states the join at an outage point event of any table (clause (b)), so `id_outage_rejected`, the old
`id_outage_holds` negated, holds; `idStep` is the registered fault `stepDoNothing` (`idStep_eq`).
`DeadlineMet`, `OwnerToldAtCheck` and `NoticeDischarge` still hold of it, alone each a permission
shape. `Created`, `Kept` and `EffectsEmitted` reject it. Since the table split per issue
(INFRA-3570 plan v155, p-tree-core) each run is an issue's, each event beside an outage row; the
do-nothing table keeps its issue's part whatever rows the run gives (`runOf_id`).
-/

namespace AcceptDaemon.DoNothing

open Daemon Core Daemon.Witness

def idStep : StepFn := fun _ t _ => (t, [])

theorem idStep_eq : idStep = Daemon.Faults.stepDoNothing := rfl

/-- Over an issue's run, the do-nothing table keeps its entries, its Highest rows and its counter;
only the outage row is the one the last event came with. -/
theorem runOf_id (l : Limits) :
    ∀ (evs : List (OutageRow × TableEvent)) (t : Table), (runOf idStep l t evs).issuePart = t.issuePart
  | [], _ => rfl
  | (o, _) :: es, t => runOf_id l es { t with outage := o }

theorem id_deadline_met : DeadlineMet idStep := by
  intro l evs i j a o ev ha
  unfold effectsAt at ha
  split at ha <;> simp [idStep] at ha

/-- The acceptance's `id_outage_holds`, negated. -/
theorem id_outage_rejected : ¬ OutageHolds idStep := by
  rw [idStep_eq]
  exact Daemon.Faults.do_nothing_breaks_outage_item_holds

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
  have hx : find? task (stateAt stepTable defaultLimits
      (alone stepTable defaultLimits [openEvent 1000 (deliver task)]) 1).entries =
      some (newEntry defaultLimits 1000 121000 (deliver task)) := by decide
  have hgone := (hkept defaultLimits _ (closeEvent 2000 ⟨"step", "LEG-7", 3, "delivered"⟩) task _
    hx).2 (Or.inl ⟨rfl, by decide, by decide⟩)
  change find? task (stateAt stepTable defaultLimits
    (alone stepTable defaultLimits [openEvent 1000 (deliver task)]) 1).entries = none at hgone
  rw [hx] at hgone
  cases hgone

theorem id_not_effects_emitted : ¬ EffectsEmitted idStep := by
  rintro ⟨hwork, -⟩
  have := hwork defaultLimits (stateAt stepTable defaultLimits
      (alone stepTable defaultLimits [openEvent 1000 (deliver task)]) 1)
    (pointEvent 121000 task pointWork) (newEntry defaultLimits 1000 121000 (deliver task))
    rfl rfl (by decide) (by decide) (by decide)
  simp [idStep] at this

/-- info: 'AcceptDaemon.DoNothing.id_deadline_met' depends on axioms: [propext] -/
#guard_msgs in #print axioms id_deadline_met
/-- info: 'AcceptDaemon.DoNothing.id_outage_rejected' depends on axioms: [propext] -/
#guard_msgs in #print axioms id_outage_rejected
/-- info: 'AcceptDaemon.DoNothing.id_owner_told' depends on axioms: [propext] -/
#guard_msgs in #print axioms id_owner_told
/-- info: 'AcceptDaemon.DoNothing.id_notice_discharge' does not depend on any axioms -/
#guard_msgs in #print axioms id_notice_discharge
/-- info: 'AcceptDaemon.DoNothing.id_not_created' depends on axioms: [propext] -/
#guard_msgs in #print axioms id_not_created
/-- info: 'AcceptDaemon.DoNothing.id_not_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms id_not_kept
/-- info: 'AcceptDaemon.DoNothing.id_not_effects_emitted' depends on axioms: [propext] -/
#guard_msgs in #print axioms id_not_effects_emitted

end AcceptDaemon.DoNothing
