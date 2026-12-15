import Cores.Daemon.TableProofs
import Cores.Daemon.TableWitnesses
import Cores.Daemon.Faults.OutageEndWhileOpen

/-!
# Acceptance defect D1, converted: an outage item may not end while an obligation of it is open

R14: "The outage ends when no obligation of it is open." The table tells the item's executor that an
outage ended with the effect `outage_end` (`Cores/Daemon/README.md`, "What this copy does not
cover": the executor writes the item from `outage_join` and `outage_end`).

`endEarly` is `stepTable`, except that a valid Close of a held entry while an item is open also
answers `outage_end` for that item, whether or not another entry is still in it. At the acceptance
(`origin/infra-6532/accept-join` 406e842f) it satisfied all seven registered table statements,
since `outage_item_holds` read only the table's `outage` field, never the `outage_end` effect.
`OutageHolds` now states the effect (clause (e): a step answers `outage_end` of item k only when no
entry is in k after it), and `endEarly_rejected` is the old `endEarly_outage_holds` negated.
`endEarly` is the registered fault `stepOutageEndWhileOpen` (`endEarly_eq`). The other statements
still hold of it; `endEarly_kept` is re-proved for the restated `Kept`, which says nothing of outage
items. `ends_item_while_other_open` is the control: the copy answers nothing at that Close.
-/

namespace AcceptDaemon.OutageEndEarly

open Daemon Core Daemon.Witness

/-- A valid Close of a held entry while an outage item is open. -/
def fires (t : Table) (e : TableEvent) : Bool :=
  e.kind == "close" && validOutcome e.close.kind e.close.outcome &&
    (find? (closeID e.close) t.entries).isSome && t.outage != 0

def endEarly (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if fires t e then
    ((stepTable l t e).1, (stepTable l t e).2 ++
      [{ id := (stepTable l t e).1.lastEffect + 1, kind := "outage_end", item := t.outage }])
  else stepTable l t e

theorem endEarly_eq : endEarly = Daemon.Faults.stepOutageEndWhileOpen := rfl

theorem fst_eq (l : Limits) (t : Table) (e : TableEvent) :
    (endEarly l t e).1 = (stepTable l t e).1 := by
  unfold endEarly; split <;> rfl

theorem runOf_eq (l : Limits) : ∀ (evs : List TableEvent) (t : Table),
    runOf endEarly l t evs = runOf stepTable l t evs
  | [], _ => rfl
  | e :: es, t => by simp only [runOf, fst_eq]; exact runOf_eq l es _

theorem stateAt_eq (l : Limits) (evs : List TableEvent) (k : Nat) :
    stateAt endEarly l evs k = stateAt stepTable l evs k := runOf_eq l _ _

theorem eq_of_not_fires (l : Limits) (t : Table) (e : TableEvent) (h : fires t e = false) :
    endEarly l t e = stepTable l t e := by
  simp [endEarly, h]

theorem not_fires_of_kind (t : Table) (e : TableEvent) (h : e.kind ≠ "close") : fires t e = false := by
  simp [fires, h]

theorem mem_effects (l : Limits) (t : Table) (e : TableEvent) (a : TableEffect)
    (ha : a ∈ (endEarly l t e).2) : a ∈ (stepTable l t e).2 ∨ a.kind = "outage_end" := by
  unfold endEarly at ha
  split at ha
  · simp only [List.mem_append, List.mem_singleton] at ha
    rcases ha with ha | ha
    · exact Or.inl ha
    · exact Or.inr (by rw [ha])
  · exact Or.inl ha

theorem effectsAt_mem (l : Limits) (evs : List TableEvent) (i : Nat) (a : TableEffect)
    (ha : a ∈ effectsAt endEarly l evs i) :
    a ∈ effectsAt stepTable l evs i ∨ a.kind = "outage_end" := by
  unfold effectsAt at ha ⊢
  split at ha
  · rename_i e he
    rw [stateAt_eq] at ha
    exact mem_effects l _ e a ha
  · simp at ha

theorem endEarly_created : Created endEarly := by
  obtain ⟨c1, c2, c3, c4, c5, c6⟩ := obligation_created
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro l t e hk
    rw [eq_of_not_fires l t e (not_fires_of_kind t e (by rw [hk]; decide))]
    exact c1 l t e hk
  · intro l t e hk
    rw [eq_of_not_fires l t e (not_fires_of_kind t e (by rw [hk]; decide))]
    exact c2 l t e hk
  · intro l t e hk
    rw [eq_of_not_fires l t e (not_fires_of_kind t e (by rw [hk]; decide))]
    exact c3 l t e hk
  · intro l t e hk id
    rw [fst_eq]
    exact c4 l t e hk id
  · intro l evs
    rw [runOf_eq]
    exact c5 l evs
  · intro l evs i j id hij
    unfold MadeAt
    simp only [stateAt_eq]
    exact c6 l evs i j id hij

theorem endEarly_kept : Kept endEarly := by
  obtain ⟨k1, k2, k3, k4, k5, k6, k7⟩ := obligation_kept
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro l t e id x hx
    rw [fst_eq]
    exact k1 l t e id x hx
  · intro l t e
    rw [fst_eq]
    exact k2 l t e
  · intro l t e hk hw
    rw [eq_of_not_fires l t e (not_fires_of_kind t e (by rw [hk]; decide))]
    exact k3 l t e hk hw
  · intro l t e hk ho hn
    have hv : validOutcome e.close.kind e.close.outcome = false := by
      cases h : validOutcome e.close.kind e.close.outcome
      · rfl
      · exact absurd ((validOutcome_iff_r7 _ _ ho).mp h) hn
    have hf : fires t e = false := by simp [fires, hv]
    rw [eq_of_not_fires l t e hf]
    exact k4 l t e hk ho hn
  · intro l t e id he hnone
    have hf : fires t e = false := by
      rcases he with ⟨hk, hid, _⟩ | ⟨hk, _, _⟩
      · simp [fires, hid, hnone]
      · exact not_fires_of_kind t e (by rw [hk]; decide)
    rw [eq_of_not_fires l t e hf]
    exact k5 l t e id he hnone
  · intro l evs
    rw [runOf_eq]
    exact k6 l evs
  · intro l t e hk
    rw [fst_eq]
    exact k7 l t e hk

/-- The acceptance's `endEarly_outage_holds`, negated. -/
theorem endEarly_rejected : ¬ OutageHolds endEarly := by
  rw [endEarly_eq]
  exact Daemon.Faults.outage_end_while_open_breaks_outage_item_holds

theorem endEarly_deadline_met : DeadlineMet endEarly := by
  intro l evs i j a ev ha hk hp hij hj hevk hevref hevp hlo hhi
  rcases effectsAt_mem l evs i a ha with ha' | ha'
  · simp only [stateAt_eq]
    exact deadline_met l evs i j a ev ha' hk hp hij hj hevk hevref hevp hlo hhi
  · rw [ha'] at hk
    exact absurd hk (by decide)

theorem endEarly_owner_told : OwnerToldAtCheck endEarly := by
  intro l evs k a ha hk
  rcases effectsAt_mem l evs k a ha with ha' | ha'
  · simp only [stateAt_eq]
    exact owner_told_at_check l evs k a ha' hk
  · rw [ha'] at hk
    exact absurd hk (by decide)

theorem endEarly_effects_emitted : EffectsEmitted endEarly := by
  obtain ⟨e1, e2, e3, e4⟩ := effects_emitted
  refine ⟨?_, ?_, ?_, ?_⟩
  · intro l t e x hk hp hx hdue hat
    rw [eq_of_not_fires l t e (not_fires_of_kind t e (by rw [hk]; decide))]
    exact e1 l t e x hk hp hx hdue hat
  · intro l t e x hk hx hdue htold
    rw [eq_of_not_fires l t e (not_fires_of_kind t e (by rw [hk]; decide))]
    exact e2 l t e x hk hx hdue htold
  · intro l t e x hk hp hx htold hat
    rw [eq_of_not_fires l t e (not_fires_of_kind t e (by rw [hk]; decide))]
    exact e3 l t e x hk hp hx htold hat
  · intro l t e x hk hp hx h0 hat
    rw [eq_of_not_fires l t e (not_fires_of_kind t e (by rw [hk]; decide))]
    exact e4 l t e x hk hp hx h0 hat

theorem endEarly_notice_discharge : NoticeDischarge endEarly := by
  intro l t e id x hn hx hgone
  rw [fst_eq] at hgone
  exact notice_discharge l t e id x hn hx hgone

theorem endEarly_notice_carried_ends (l : Limits) (t : Table) (id : ID) (x : Entry) (at_ : Time)
    (hn : id.kind = noticeKind) (hx : find? id t.entries = some x) :
    find? id (endEarly l t (noticeCarriedEvent at_ id)).1.entries = none := by
  rw [fst_eq]
  exact notice_carried_ends l t id x at_ hn hx

/-- Entries `task` and `other` join outage item 1 at their outage points. -/
def twoInItem : List TableEvent :=
  [openEvent 1000 (deliver task), openEvent 2000 (deliver other),
   pointEvent 3881000 task pointOutage, pointEvent 3882000 other pointOutage]

def closeTask : TableEvent := closeEvent 3882001 ⟨"step", "LEG-7", 3, "delivered"⟩

/-- The Close of `task` ends item 1 under `endEarly` while `other` is still open in it; the copy
answers nothing there and keeps the item. -/
theorem ends_item_while_other_open :
    (find? other (stateAt endEarly defaultLimits twoInItem 4).entries).map (·.outage) = some 1 ∧
    (endEarly defaultLimits (stateAt endEarly defaultLimits twoInItem 4) closeTask).2.map
        (fun f => (f.kind, f.item)) = [("outage_end", 1)] ∧
    (find? other (endEarly defaultLimits (stateAt endEarly defaultLimits twoInItem 4)
        closeTask).1.entries).map (·.outage) = some 1 ∧
    (endEarly defaultLimits (stateAt endEarly defaultLimits twoInItem 4) closeTask).1.outage = 1 ∧
    (stepTable defaultLimits (stateAt stepTable defaultLimits twoInItem 4) closeTask).2 = [] := by
  decide

/--
info: 'AcceptDaemon.OutageEndEarly.endEarly_created' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms endEarly_created
/--
info: 'AcceptDaemon.OutageEndEarly.endEarly_kept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms endEarly_kept
/--
info: 'AcceptDaemon.OutageEndEarly.endEarly_rejected' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms endEarly_rejected
/--
info: 'AcceptDaemon.OutageEndEarly.endEarly_deadline_met' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms endEarly_deadline_met
/--
info: 'AcceptDaemon.OutageEndEarly.endEarly_owner_told' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms endEarly_owner_told
/--
info: 'AcceptDaemon.OutageEndEarly.endEarly_effects_emitted' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms endEarly_effects_emitted
/--
info: 'AcceptDaemon.OutageEndEarly.endEarly_notice_discharge' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms endEarly_notice_discharge
/--
info: 'AcceptDaemon.OutageEndEarly.endEarly_notice_carried_ends' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms endEarly_notice_carried_ends
/--
info: 'AcceptDaemon.OutageEndEarly.ends_item_while_other_open' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ends_item_while_other_open

end AcceptDaemon.OutageEndEarly
