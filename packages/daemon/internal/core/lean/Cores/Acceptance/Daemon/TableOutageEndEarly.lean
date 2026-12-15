import Cores.Daemon.TableProofs
import Cores.Daemon.TableWitnesses

/-!
# Acceptance defect: the table may end an outage item while an obligation of it is open

R14: "The outage ends when no obligation of it is open." The table tells the item's executor that an
outage ended with the effect `outage_end` (`Cores/Daemon/README.md`, "What this copy does not
cover": the executor writes the item from `outage_join` and `outage_end`).

`endEarly` is `stepTable`, except that a valid Close of a held entry while an item is open also
answers `outage_end` for that item, whether or not another entry is still in it. Its tables are
`stepTable`'s, so every statement over tables holds; and no registered table statement constrains
the effects of a valid Close of a held entry, so every statement over effects holds too.
`endEarly` satisfies all seven registered table statements (`Created`, `Kept`, `OutageHolds`,
`DeadlineMet`, `OwnerToldAtCheck`, `EffectsEmitted`, `NoticeDischarge`) and the property
`notice_carried_ends` states, while `ends_item_while_other_open` shows it ending item 1 with entry
`other` still in it. `outage_item_holds`' clause "an item ends only when no entry of it is left" reads
only the table's `outage` field, never the `outage_end` effect.

The extra effect takes the identity after the step's last one without raising `lastEffect`; no
registered statement constrains effect identities of a valid Close either.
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
  obtain ⟨k1, k2, k3, k4, k5, k6⟩ := obligation_kept
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro l t e id x hx
    rw [fst_eq]
    exact k1 l t e id x hx
  · intro l t e
    rw [fst_eq]
    exact k2 l t e
  · intro l t e hk hw
    rw [eq_of_not_fires l t e (not_fires_of_kind t e (by rw [hk]; decide))]
    exact k3 l t e hk hw
  · intro l t e hk hv
    have hf : fires t e = false := by simp [fires, hv]
    rw [eq_of_not_fires l t e hf]
    exact k4 l t e hk hv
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

theorem endEarly_outage_holds : OutageHolds endEarly := by
  obtain ⟨o1, o2, o3⟩ := outage_item_holds
  refine ⟨?_, ?_, ?_⟩
  · intro l evs
    rw [runOf_eq]
    exact o1 l evs
  · intro l evs e x hk hp hx hat
    rw [runOf_eq] at hx ⊢
    rw [fst_eq]
    exact o2 l evs e x hk hp hx hat
  · intro l t e h0 hne
    rw [fst_eq] at hne ⊢
    exact o3 l t e h0 hne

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

#print axioms endEarly_created
#print axioms endEarly_kept
#print axioms endEarly_outage_holds
#print axioms endEarly_deadline_met
#print axioms endEarly_owner_told
#print axioms endEarly_effects_emitted
#print axioms endEarly_notice_discharge
#print axioms endEarly_notice_carried_ends
#print axioms ends_item_while_other_open

end AcceptDaemon.OutageEndEarly
