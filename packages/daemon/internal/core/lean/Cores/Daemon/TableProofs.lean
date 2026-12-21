import Cores.Daemon.TableSpec
import Cores.Daemon.TableTechnicalRead

/-!
The proofs of the obligation table's theorems (`Cores.Daemon.TableSpec`) for its copy `stepTable`,
for every `Limits`, on Lean's standard axioms only.
-/

namespace Daemon

open Core

/-! ## Lists of entries -/

theorem find?_id {id x} : ∀ {es : List Entry}, find? id es = some x → x.id = id
  | [], h => by simp [find?] at h
  | e :: es, h => by
    unfold find? at h
    split at h
    · cases h; assumption
    · exact find?_id h

theorem find?_mem {id x} : ∀ {es : List Entry}, find? id es = some x → x ∈ es
  | [], h => by simp [find?] at h
  | e :: es, h => by
    unfold find? at h
    split at h
    · cases h; simp
    · exact List.mem_cons_of_mem _ (find?_mem h)

theorem find?_none_iff {id} : ∀ {es : List Entry}, find? id es = none ↔ id ∉ es.map Entry.id
  | [] => by simp [find?]
  | e :: es => by
    unfold find?
    split
    · simp_all
    · rename_i h
      rw [find?_none_iff]
      simp only [List.map_cons, List.mem_cons, not_or]
      exact ⟨fun h' => ⟨fun h'' => h h''.symm, h'⟩, fun h' => h'.2⟩

theorem find?_append_some {id x} (z : Entry) :
    ∀ {es : List Entry}, find? id es = some x → find? id (es ++ [z]) = some x
  | [], h => by simp [find?] at h
  | e :: es, h => by
    unfold find? at h ⊢
    simp only [List.cons_append]
    split
    · simp_all
    · rename_i hne
      simp only [hne, ↓reduceIte] at h
      exact find?_append_some z h

theorem find?_append_cases {id x} (z : Entry) :
    ∀ {es : List Entry}, find? id (es ++ [z]) = some x → find? id es = some x ∨ x = z
  | [], h => by
    simp only [List.nil_append, find?] at h
    split at h
    · exact Or.inr (Option.some.inj h).symm
    · simp at h
  | e :: es, h => by
    simp only [List.cons_append, find?] at h ⊢
    split at h
    · rename_i he
      simp only [he, ↓reduceIte]
      exact Or.inl h
    · rename_i hne
      simp only [hne, ↓reduceIte]
      exact find?_append_cases z h

theorem find?_append_none {id} (z : Entry) (hz : z.id = id) :
    ∀ {es : List Entry}, find? id es = none → find? id (es ++ [z]) = some z
  | [], _ => by simp [find?, hz]
  | e :: es, h => by
    unfold find? at h ⊢
    simp only [List.cons_append]
    split
    · simp_all
    · rename_i hne
      simp only [hne, ↓reduceIte] at h
      exact find?_append_none z hz h

theorem find?_put_same {id x x'} (hx' : x'.id = id) :
    ∀ {es : List Entry}, find? id es = some x → find? id (put id x' es) = some x'
  | [], h => by simp [find?] at h
  | e :: es, h => by
    unfold find? at h
    unfold put
    split
    · simp [find?, hx']
    · rename_i hne
      simp only [hne, ↓reduceIte] at h
      simp only [find?, hne, ↓reduceIte]
      exact find?_put_same hx' h

theorem find?_put_other {id id' x'} (hx' : x'.id = id) (hne : id ≠ id') :
    ∀ {es : List Entry}, find? id' (put id x' es) = find? id' es
  | [] => rfl
  | e :: es => by
    unfold put
    split
    · rename_i he
      have h1 : x'.id ≠ id' := by rw [hx']; exact hne
      have h2 : e.id ≠ id' := by rw [he]; exact hne
      simp [find?, h1, h2]
    · simp only [find?]
      split
      · rfl
      · exact find?_put_other hx' hne

theorem mem_put {id x' y} : ∀ {es : List Entry}, y ∈ put id x' es → y = x' ∨ y ∈ es
  | [], h => by simp [put] at h
  | e :: es, h => by
    unfold put at h
    split at h
    · simp only [List.mem_cons] at h
      rcases h with h | h
      · exact Or.inl h
      · exact Or.inr (List.mem_cons_of_mem _ h)
    · simp only [List.mem_cons] at h
      rcases h with h | h
      · exact Or.inr (by simp [h])
      · rcases mem_put h with h | h
        · exact Or.inl h
        · exact Or.inr (List.mem_cons_of_mem _ h)

theorem put_map_id {id x x'} (hx' : x'.id = x.id) :
    ∀ {es : List Entry}, find? id es = some x → (put id x' es).map Entry.id = es.map Entry.id
  | [], _ => rfl
  | e :: es, h => by
    unfold find? at h
    unfold put
    split
    · rename_i he
      simp only [he, ↓reduceIte, Option.some.injEq] at h
      subst h
      simp [hx']
    · rename_i hne
      simp only [hne, ↓reduceIte] at h
      simp [put_map_id hx' h]

theorem find?_removeAll_same (id : ID) : ∀ es : List Entry, find? id (removeAll id es) = none
  | [] => rfl
  | e :: es => by
    unfold removeAll
    split
    · exact find?_removeAll_same id es
    · rename_i h
      simp only [find?, h, ↓reduceIte]
      exact find?_removeAll_same id es

theorem find?_removeAll_other {id id' : ID} (hne : id ≠ id') :
    ∀ es : List Entry, find? id' (removeAll id es) = find? id' es
  | [] => rfl
  | e :: es => by
    unfold removeAll
    split
    · rename_i he
      have h2 : ¬ e.id = id' := by rw [he]; exact hne
      simp only [find?, h2, ↓reduceIte]
      exact find?_removeAll_other hne es
    · simp only [find?]
      split
      · rfl
      · exact find?_removeAll_other hne es

theorem removeAll_sublist (id : ID) : ∀ es : List Entry, (removeAll id es).Sublist es
  | [] => List.Sublist.slnil
  | e :: es => by
    unfold removeAll
    split
    · exact List.Sublist.cons _ (removeAll_sublist id es)
    · exact List.Sublist.cons_cons _ (removeAll_sublist id es)

theorem mem_removeAll {id : ID} {y : Entry} {es : List Entry} (h : y ∈ removeAll id es) : y ∈ es :=
  (removeAll_sublist id es).subset h

theorem anyIn_false {k} : ∀ {es : List Entry}, anyIn k es = false → ∀ y ∈ es, y.outage ≠ k
  | [], _ => by simp
  | e :: es, h => by
    simp only [anyIn, Bool.or_eq_false_iff, decide_eq_false_iff_not] at h
    intro y hy
    simp only [List.mem_cons] at hy
    rcases hy with rfl | hy
    · exact h.1
    · exact anyIn_false h.2 y hy

/-! ## Highest -/

theorem highestOf_set_same (k s : String) (ep : Int64) :
    ∀ hs : List Highest, highestOf k s (setHighest k s ep hs) = some ep
  | [] => by simp [setHighest, highestOf]
  | h :: hs => by
    unfold setHighest
    split
    · rename_i hk
      simp [highestOf, hk.1, hk.2]
    · rename_i hne
      simp only [highestOf, hne, ↓reduceIte]
      exact highestOf_set_same k s ep hs

theorem highestOf_set_other {k s k' s' : String} {ep : Int64} (hne : ¬ (k = k' ∧ s = s')) :
    ∀ hs : List Highest, highestOf k' s' (setHighest k s ep hs) = highestOf k' s' hs
  | [] => by simp only [setHighest, highestOf, hne, ↓reduceIte]
  | h :: hs => by
    unfold setHighest
    split
    · rename_i hk
      have h2 : ¬ (h.kind = k' ∧ h.subject = s') := by rw [hk.1, hk.2]; exact hne
      simp only [highestOf, h2, ↓reduceIte]
    · simp only [highestOf]
      split
      · rfl
      · exact highestOf_set_other hne hs

theorem highestKept_refl (t : Table) : HighestKept t t :=
  fun _ _ h hh => ⟨h, hh, Int64.le_rfl⟩

theorem highestKept_trans {a b c : Table} (h1 : HighestKept a b) (h2 : HighestKept b c) :
    HighestKept a c := by
  intro k s h hh
  obtain ⟨h', hh', hle⟩ := h1 k s h hh
  obtain ⟨h'', hh'', hle'⟩ := h2 k s h' hh'
  exact ⟨h'', hh'', Int64.le_trans hle hle'⟩

theorem highestKept_of_eq {t t' : Table} (h : t'.highest = t.highest) : HighestKept t t' := by
  intro k s v hv
  exact ⟨v, by rw [h]; exact hv, Int64.le_rfl⟩

theorem highestKept_set {t t' : Table} {id : ID} (habove : above t.highest id = true)
    (h : t'.highest = setHighest id.kind id.subject id.episode t.highest) : HighestKept t t' := by
  intro k s v hv
  rw [h]
  by_cases hks : id.kind = k ∧ id.subject = s
  · obtain ⟨rfl, rfl⟩ := hks
    simp only [above, hv, decide_eq_true_eq] at habove
    exact ⟨_, highestOf_set_same _ _ _ _, Int64.le_of_lt habove⟩
  · exact ⟨v, by rw [highestOf_set_other hks]; exact hv, Int64.le_rfl⟩

/-- An identity above its Highest has no entry in a table whose episodes are below theirs. -/
theorem fresh_not_mem {t : Table} {id : ID} (hb : EpisodesBelow t)
    (ha : above t.highest id = true) : id ∉ t.entries.map Entry.id := by
  intro hm
  obtain ⟨x, hx, rfl⟩ := List.mem_map.mp hm
  obtain ⟨h, hh, hle⟩ := hb x hx
  simp only [above, hh, decide_eq_true_eq] at ha
  exact Int64.not_lt.mpr hle ha

/-! ## What one step does -/

@[simp] theorem emit_entries (t : Table) (effs : List TableEffect) (a : TableEffect) :
    (emit t effs a).1.entries = t.entries := rfl

@[simp] theorem emit_outage (t : Table) (effs : List TableEffect) (a : TableEffect) :
    (emit t effs a).1.outage = t.outage := rfl

@[simp] theorem emit_highest (t : Table) (effs : List TableEffect) (a : TableEffect) :
    (emit t effs a).1.highest = t.highest := rfl

@[simp] theorem nextOutage_entries (t : Table) : (nextOutage t).entries = t.entries := by
  unfold nextOutage; split <;> rfl

@[simp] theorem nextOutage_highest (t : Table) : (nextOutage t).highest = t.highest := by
  unfold nextOutage; split <;> rfl

theorem nextOutage_ne_zero (t : Table) : (nextOutage t).outage ≠ 0 := by
  unfold nextOutage
  split
  · dsimp only
    split
    · decide
    · assumption
  · assumption

theorem nextOutage_of_ne {t : Table} (h : t.outage ≠ 0) : nextOutage t = t := by
  simp [nextOutage, h]

def workOf (l : Limits) (at_ : Time) (o : Core.Open) : Time :=
  if o.until = 0 then at_ + (l.work o.workLimit).1 else o.until

theorem newEntry_id (l : Limits) (at_ w : Time) (o : Core.Open) :
    (newEntry l at_ w o).id = openID o := rfl

theorem stepOpen_cases (l : Limits) (t : Table) (at_ : Time) (o : Core.Open) :
    (above t.highest (openID o) = false ∧ stepOpen l t at_ o = (t, [])) ∨
    (above t.highest (openID o) = true ∧ ¬ OpenValid l o ∧
      stepOpen l t at_ o = emit t [] { kind := "refuse_open", ref := openID o }) ∨
    (above t.highest (openID o) = true ∧ OpenValid l o ∧
      (stepOpen l t at_ o).1.entries = t.entries ++ [newEntry l at_ (workOf l at_ o) o] ∧
      (stepOpen l t at_ o).1.highest = setHighest o.kind o.subject o.episode t.highest ∧
      (stepOpen l t at_ o).1.outage = t.outage ∧
      (stepOpen l t at_ o).2 =
        [{ id := t.lastEffect + 1, kind := "ask_point", ref := openID o, point := pointWork,
           at_ := (newEntry l at_ (workOf l at_ o) o).workPoint }] ++
        (if WorkOnlyKind o.kind then [] else
          [{ id := t.lastEffect + 1 + 1, kind := "ask_point", ref := openID o,
             point := pointAlert, at_ := (newEntry l at_ (workOf l at_ o) o).alertPoint },
           { id := t.lastEffect + 1 + 1 + 1, kind := "ask_point", ref := openID o,
             point := pointOutage, at_ := (newEntry l at_ (workOf l at_ o) o).outagePoint }])) := by
  unfold stepOpen
  split
  · rename_i habove
    dsimp only
    split
    · rename_i hinv
      exact Or.inr (Or.inl ⟨habove, fun h => h hinv, rfl⟩)
    · rename_i hvalid
      by_cases ho : WorkOnlyKind o.kind
      · have ht : o.kind = TechnicalReadBound := ho
        exact Or.inr (Or.inr ⟨habove, hvalid, by simp [workOf, ht], by simp [emit, ht],
          by simp [emit, ht], by simp [emit, workOf, ht, newEntry_id, WorkOnlyKind, TechnicalReadBound]⟩)
      · have ht : o.kind ≠ TechnicalReadBound := ho
        exact Or.inr (Or.inr ⟨habove, hvalid, by simp [workOf, ht], by simp [emit, ht],
          by simp [emit, ht], by simp [emit, workOf, ht, ho, newEntry_id]⟩)
  · rename_i hna
    exact Or.inl ⟨by simpa using hna, rfl⟩

theorem prune_entries (t : Table) (id : ID) : (prune t id).1.entries = removeAll id t.entries := by
  unfold prune; dsimp only; split <;> rfl

theorem prune_highest (t : Table) (id : ID) : (prune t id).1.highest = t.highest := by
  unfold prune; dsimp only; split <;> rfl

theorem prune_outage (t : Table) (id : ID) :
    (prune t id).1.outage = t.outage ∨
    ((prune t id).1.outage = 0 ∧ anyIn t.outage (removeAll id t.entries) = false) := by
  unfold prune
  dsimp only
  split
  · exact Or.inl rfl
  · rename_i h
    simp only [not_or, Bool.not_eq_true] at h
    exact Or.inr ⟨rfl, h.2⟩

theorem prune_effects (t : Table) (id : ID) : ∀ a ∈ (prune t id).2, a.kind = "outage_end" := by
  unfold prune
  dsimp only
  split
  · simp
  · simp [emit]

theorem stepUnheld_cases (t : Table) (id : ID) :
    (above t.highest id = false ∧ stepUnheld t id = (t, [])) ∨
    (above t.highest id = true ∧ stepUnheld t id = emit t [] { kind := "refuse_end", ref := id }) := by
  unfold stepUnheld
  split
  · rename_i h
    exact Or.inr ⟨h, rfl⟩
  · rename_i h
    exact Or.inl ⟨by simpa using h, rfl⟩

theorem stepUnheld_fst (t : Table) (id : ID) :
    (stepUnheld t id).1.entries = t.entries ∧ (stepUnheld t id).1.highest = t.highest ∧
      (stepUnheld t id).1.outage = t.outage := by
  rcases stepUnheld_cases t id with ⟨_, h⟩ | ⟨_, h⟩ <;> rw [h] <;> exact ⟨rfl, rfl, rfl⟩

theorem stepPoint_shape (t : Table) (at_ : Time) (id : ID) (p : String) :
    (stepPoint t at_ id p).1.entries = t.entries ∨
    ∃ x, find? id t.entries = some x ∧
      ((p = pointWork ∧ x.deliveryPoint ≤ at_ ∧
         (stepPoint t at_ id p).1.entries = put id { x with workDue := true } t.entries) ∨
       (stepPoint t at_ id p).1.entries = put id { x with alerted := true } t.entries ∨
       (x.outage = 0 ∧ ∃ k, k ≠ 0 ∧
         (stepPoint t at_ id p).1.entries = put id { x with outage := k } t.entries)) := by
  unfold stepPoint
  split
  · rename_i x hx
    split
    · exact Or.inl rfl
    · split
      · rename_i h
        exact Or.inr ⟨x, hx, Or.inl ⟨h.1, h.2.1, rfl⟩⟩
      · split
        · exact Or.inr ⟨x, hx, Or.inr (Or.inl rfl)⟩
        · split
          · rename_i h
            exact Or.inr ⟨x, hx, Or.inr (Or.inr ⟨h.2.2, _, nextOutage_ne_zero t, by simp⟩)⟩
          · exact Or.inl rfl
  · exact Or.inl rfl

theorem stepPoint_highest (t : Table) (at_ : Time) (id : ID) (p : String) :
    (stepPoint t at_ id p).1.highest = t.highest := by
  unfold stepPoint
  split
  · split
    · rfl
    · split
      · rfl
      · split
        · rfl
        · split
          · exact nextOutage_highest t
          · rfl
  · rfl

theorem stepPoint_outage_of_ne (t : Table) (at_ : Time) (id : ID) (p : String)
    (h0 : t.outage ≠ 0) : (stepPoint t at_ id p).1.outage = t.outage := by
  unfold stepPoint
  split
  · split
    · rfl
    · split
      · rfl
      · split
        · rfl
        · split
          · simp [nextOutage_of_ne h0]
          · rfl
  · rfl

theorem stepPoint_effects (t : Table) (at_ : Time) (id : ID) (p : String) :
    ∀ a ∈ (stepPoint t at_ id p).2, a.kind ≠ "ask_point" ∧ a.kind ≠ "owner_notice" := by
  unfold stepPoint
  split
  · split
    · simp
    · split
      · simp [emit]
      · split
        · simp [emit]
        · split
          · simp [emit]
          · simp
  · simp

theorem stepPoint_join (t : Table) (at_ : Time) (id : ID) (x : Entry)
    (hx : find? id t.entries = some x) (hn : ¬ WorkOnlyKind id.kind) (hat : x.outagePoint ≤ at_) (h0 : x.outage = 0) :
    stepPoint t at_ id pointOutage =
      emit { nextOutage t with
        entries := put id { x with outage := (nextOutage t).outage } (nextOutage t).entries } []
        { kind := "outage_join", ref := id, item := (nextOutage t).outage } := by
  have hw : ¬ pointOutage = pointWork := by decide
  have hc : ¬ pointOutage = pointAlert := by decide
  have hnr : id.kind ≠ TechnicalReadBound := hn
  simp [stepPoint, hx, hw, hc, hat, h0, hnr]

theorem stepPoint_joined (t : Table) (at_ : Time) (id : ID) (x : Entry)
    (hx : find? id t.entries = some x) (h0 : x.outage ≠ 0) :
    stepPoint t at_ id pointOutage = (t, []) := by
  have hw : ¬ pointOutage = pointWork := by decide
  have hc : ¬ pointOutage = pointAlert := by decide
  by_cases h : id.kind = TechnicalReadBound <;> simp [stepPoint, hx, hw, hc, h0, h]

theorem stepOwnerCheck_shape (t : Table) (id : ID) :
    stepOwnerCheck t id = (t, []) ∨
    ∃ x, find? id t.entries = some x ∧ x.workDue = true ∧
      stepOwnerCheck t id =
        emit { t with entries := put id { x with ownerTold := true } t.entries } []
          { kind := "owner_notice", ref := id, to := x.owner } := by
  unfold stepOwnerCheck
  split
  · exact Or.inl rfl
  · split
    · rename_i x hx
      split
      · rename_i h
        exact Or.inr ⟨x, hx, h.1, rfl⟩
      · exact Or.inl rfl
    · exact Or.inl rfl

theorem stepOwnerCheck_fst (t : Table) (id : ID) :
    (stepOwnerCheck t id).1.highest = t.highest ∧ (stepOwnerCheck t id).1.outage = t.outage := by
  rcases stepOwnerCheck_shape t id with h | ⟨x, _, _, h⟩ <;> rw [h] <;> exact ⟨rfl, rfl⟩

/-- Which rule `stepTable` applies: none, the Open, a permitted end of an entry, a Close or Moot of
an identity with no entry, a point, an owner check, or a work-only retry. -/
theorem step_cases (l : Limits) (t : Table) (e : TableEvent) :
    stepTable l t e = (t, []) ∨
    (e.kind = "open" ∧ stepTable l t e = stepOpen l t e.at_ e.open_) ∨
    (∃ id x, find? id t.entries = some x ∧ PermittedEnd x e ∧ stepTable l t e = prune t id) ∨
    (∃ id, find? id t.entries = none ∧
      ((e.kind = "close" ∧ closeID e.close = id ∧ validOutcome id.kind e.close.outcome = true) ∨
        (e.kind = "moot" ∧ mootID e.moot = id ∧ withdrawing e.moot.by_ = true)) ∧
      stepTable l t e = stepUnheld t id) ∨
    (e.kind = "point" ∧ stepTable l t e = stepPoint t e.at_ e.ref e.point) ∨
    (e.kind = "owner_check" ∧ stepTable l t e = stepOwnerCheck t e.ref) ∨
    (e.kind = "moot" ∧ withdrawing e.moot.by_ = false ∧
      stepTable l t e = emit t [] { kind := "refuse_moot", ref := mootID e.moot }) ∨
    (e.kind = "close" ∧ validOutcome e.close.kind e.close.outcome = false ∧
      stepTable l t e = emit t [] { kind := "refuse_close", ref := closeID e.close }) ∨
    (e.kind = "retry_work" ∧ stepTable l t e = stepRetryWork t e.at_ e.ref) := by
  by_cases hopen : e.kind = "open"
  · exact Or.inr (Or.inl ⟨hopen, by simp [stepTable, hopen]⟩)
  by_cases hclose : e.kind = "close"
  · have hs : stepTable l t e = stepClose t e.close := by simp [stepTable, hclose]
    unfold stepClose at hs
    by_cases hn : validOutcome e.close.kind e.close.outcome = false
    · simp only [hn, ↓reduceIte] at hs
      exact .inr <| .inr <| .inr <| .inr <| .inr <| .inr <| .inr <| .inl ⟨hclose, hn, hs⟩
    · have hv : validOutcome e.close.kind e.close.outcome = true := by
        cases h : validOutcome e.close.kind e.close.outcome <;> simp_all
      simp only [hv, Bool.true_eq_false, ↓reduceIte] at hs
      split at hs
      · rename_i x hx
        exact Or.inr (Or.inr (Or.inl ⟨_, x, hx,
          Or.inl ⟨hclose, (find?_id hx).symm, by simpa [find?_id hx, closeID] using hv⟩, hs⟩))
      · rename_i hx
        exact Or.inr (Or.inr (Or.inr (Or.inl ⟨_, hx, Or.inl ⟨hclose, rfl, hv⟩, hs⟩)))
  by_cases hmoot : e.kind = "moot"
  · have hs : stepTable l t e = stepMoot t e.moot := by simp [stepTable, hmoot]
    unfold stepMoot at hs
    by_cases hw : withdrawing e.moot.by_ = true
    · simp only [hw, ↓reduceIte] at hs
      split at hs
      · rename_i x hx
        exact Or.inr (Or.inr (Or.inl ⟨_, x, hx,
          Or.inr ⟨hmoot, (find?_id hx).symm, hw⟩, hs⟩))
      · rename_i hx
        exact Or.inr (Or.inr (Or.inr (Or.inl ⟨_, hx, Or.inr ⟨hmoot, rfl, hw⟩, hs⟩)))
    · simp only [hw] at hs
      exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hmoot, by simpa using hw, hs⟩))))))
  by_cases hpoint : e.kind = "point"
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hpoint, by simp [stepTable, hpoint]⟩))))
  by_cases hcheck : e.kind = "owner_check"
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hcheck,
      by simp [stepTable, hcheck]⟩)))))
  by_cases hre : e.kind = "retry_work"
  · exact .inr <| .inr <| .inr <| .inr <| .inr <| .inr <| .inr <| .inr
      ⟨hre, by simp [stepTable, hopen, hclose, hmoot, hpoint, hcheck, hre]⟩
  exact Or.inl (by simp [stepTable, hopen, hclose, hmoot, hpoint, hcheck, hre])

theorem stepRetryWork_cases (t : Table) (at_ : Time) (id : ID) :
    stepRetryWork t at_ id = (t, []) ∨
      ∃ x, find? id t.entries = some x ∧ x.workDue = true ∧ WorkOnlyKind id.kind ∧
        stepRetryWork t at_ id =
          emit { t with entries := put id { x with workDue := false, retryPoint := at_ + 60000 } t.entries } []
            { kind := "ask_point", ref := id, point := pointWork, at_ := at_ + 60000 } := by
  by_cases hk : id.kind = TechnicalReadBound
  · cases hx : find? id t.entries with
    | none => exact .inl (by simp [stepRetryWork, hk, hx])
    | some x =>
      by_cases hd : x.workDue = true
      · exact .inr ⟨x, rfl, hd, hk, by simp [stepRetryWork, hk, hx, hd]⟩
      · exact .inl (by simp [stepRetryWork, hk, hx, hd])
  · exact .inl (by simp [stepRetryWork, hk])

@[simp] theorem stepRetryWork_outage (t : Table) (at_ : Time) (id : ID) :
    (stepRetryWork t at_ id).1.outage = t.outage := by
  rcases stepRetryWork_cases t at_ id with h | ⟨_, _, _, _, h⟩ <;> rw [h] <;> rfl

@[simp] theorem stepRetryWork_highest (t : Table) (at_ : Time) (id : ID) :
    (stepRetryWork t at_ id).1.highest = t.highest := by
  rcases stepRetryWork_cases t at_ id with h | ⟨_, _, _, _, h⟩ <;> rw [h] <;> rfl

theorem stepTable_open (l : Limits) (t : Table) (e : TableEvent) (h : e.kind = "open") :
    stepTable l t e = stepOpen l t e.at_ e.open_ := by
  simp [stepTable, h]

theorem stepTable_point (l : Limits) (t : Table) (e : TableEvent) (hk : e.kind = "point") :
    stepTable l t e = stepPoint t e.at_ e.ref e.point := by
  simp [stepTable, hk]

/-- What one step does to the entries: nothing, one new entry for a valid Open above its Highest,
one change of an entry that keeps its fixed fields, or the removal of an entry by a permitted end. -/
theorem step_shape (l : Limits) (t : Table) (e : TableEvent) :
    (stepTable l t e).1.entries = t.entries ∨
    (e.kind = "open" ∧ above t.highest (openID e.open_) = true ∧ OpenValid l e.open_ ∧
      (stepTable l t e).1.entries =
        t.entries ++ [newEntry l e.at_ (workOf l e.at_ e.open_) e.open_] ∧
      (stepTable l t e).1.highest =
        setHighest e.open_.kind e.open_.subject e.open_.episode t.highest) ∨
    (∃ id x x', find? id t.entries = some x ∧ x'.id = id ∧
      (stepTable l t e).1.entries = put id x' t.entries ∧ x'.fixed = x.fixed ∧
      (x.outage ≠ 0 → x'.outage = x.outage) ∧
      (x'.workDue = true → x.workDue = true ∨
        (e.kind = "point" ∧ e.ref = id ∧ e.point = pointWork ∧ x.deliveryPoint ≤ e.at_))) ∨
    (∃ id x, find? id t.entries = some x ∧ PermittedEnd x e ∧
      (stepTable l t e).1.entries = removeAll id t.entries) := by
  rcases step_cases l t e with h | ⟨hk, h⟩ | ⟨id, x, hx, hperm, h⟩ | ⟨id, _, _, h⟩ | ⟨hk, h⟩ |
      ⟨_, h⟩ | ⟨_, _, h⟩ | ⟨_, _, h⟩ | ⟨_, h⟩
  · exact Or.inl (by rw [h])
  · rw [h]
    rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ |
        ⟨habove, hvalid, hent, hhigh, _, _⟩
    · exact Or.inl (by rw [h'])
    · exact Or.inl (by rw [h']; rfl)
    · exact Or.inr (Or.inl ⟨hk, habove, hvalid, hent, hhigh⟩)
  · exact Or.inr (Or.inr (Or.inr ⟨id, x, hx, hperm, by rw [h, prune_entries]⟩))
  · exact Or.inl (by rw [h]; exact (stepUnheld_fst t id).1)
  · rw [h]
    rcases stepPoint_shape t e.at_ e.ref e.point with h' |
        ⟨x, hx, ⟨hp, hat, h'⟩ | h' | ⟨h0, k, _, h'⟩⟩
    · exact Or.inl h'
    · exact Or.inr (Or.inr (Or.inl ⟨_, x, { x with workDue := true }, hx, find?_id (x := x) hx,
        h', rfl, fun _ => rfl, fun _ => Or.inr ⟨hk, rfl, hp, hat⟩⟩))
    · exact Or.inr (Or.inr (Or.inl ⟨_, x, { x with alerted := true }, hx,
        find?_id (x := x) hx, h', rfl, fun _ => rfl, fun hwd => Or.inl hwd⟩))
    · exact Or.inr (Or.inr (Or.inl ⟨_, x, { x with outage := k }, hx, find?_id (x := x) hx, h',
        rfl, fun h1 => absurd h0 h1, fun hwd => Or.inl hwd⟩))
  · rw [h]
    rcases stepOwnerCheck_shape t e.ref with h' | ⟨x, hx, _, h'⟩
    · exact Or.inl (by rw [h'])
    · rw [h']
      exact Or.inr (Or.inr (Or.inl ⟨_, x, { x with ownerTold := true }, hx, find?_id (x := x) hx,
        rfl, rfl, fun _ => rfl, fun hwd => Or.inl hwd⟩))
  · exact Or.inl (by rw [h]; rfl)
  · exact Or.inl (by rw [h]; rfl)
  · rw [h]
    rcases stepRetryWork_cases t e.at_ e.ref with h' | ⟨x, hx, _, _, h'⟩ <;> rw [h']
    · exact .inl rfl
    · exact .inr <| .inr <| .inl ⟨_, x, { x with workDue := false, retryPoint := e.at_ + 60000 },
        hx, find?_id (x := x) hx, rfl, rfl, fun _ => rfl, fun impossible => by cases impossible⟩

theorem step_highestKept (l : Limits) (t : Table) (e : TableEvent) :
    HighestKept t (stepTable l t e).1 := by
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id, _, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ | ⟨_, h⟩ <;>
    rw [h]
  · exact highestKept_refl t
  · rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨habove, _, _, hhigh, _, _⟩
    · rw [h']; exact highestKept_refl t
    · rw [h']; exact highestKept_of_eq rfl
    · exact highestKept_set habove hhigh
  · exact highestKept_of_eq (prune_highest t id)
  · exact highestKept_of_eq (stepUnheld_fst t id).2.1
  · exact highestKept_of_eq (stepPoint_highest t e.at_ e.ref e.point)
  · exact highestKept_of_eq (stepOwnerCheck_fst t e.ref).1
  · exact highestKept_of_eq rfl
  · exact highestKept_of_eq rfl
  · exact highestKept_of_eq (stepRetryWork_highest t e.at_ e.ref)

/-! ## What every run from the empty table keeps -/

/-- Each identity has at most one entry, and each entry's episode is at or below its Highest. -/
def Inv (t : Table) : Prop := (t.entries.map Entry.id).Nodup ∧ EpisodesBelow t

theorem inv_empty : Inv Table.empty := by simp [Inv, EpisodesBelow, Table.empty]

theorem inv_step (l : Limits) (t : Table) (e : TableEvent) (hinv : Inv t) :
    Inv (stepTable l t e).1 := by
  have below : ∀ x ∈ t.entries, ∃ h, highestOf x.id.kind x.id.subject
      (stepTable l t e).1.highest = some h ∧ x.id.episode ≤ h := by
    intro x hx
    obtain ⟨h, hh, hle⟩ := hinv.2 x hx
    obtain ⟨h', hh', hle'⟩ := step_highestKept l t e _ _ _ hh
    exact ⟨h', hh', Int64.le_trans hle hle'⟩
  rcases step_shape l t e with h | ⟨_, habove, _, h, hhigh⟩ | ⟨id0, x0, x0', hx0, _, h, hfix, -, -⟩ |
      ⟨id0, x0, _, _, h⟩
  · exact ⟨by rw [h]; exact hinv.1, fun x hx => below x (by rw [h] at hx; exact hx)⟩
  · refine ⟨?_, ?_⟩
    · rw [h, List.map_append, List.nodup_append]
      refine ⟨hinv.1, by simp, ?_⟩
      intro a ha b hb hab
      simp only [List.map_cons, List.map_nil, List.mem_singleton] at hb
      subst hb
      rw [hab, newEntry_id] at ha
      exact fresh_not_mem hinv.2 habove ha
    · intro x hx
      rw [h] at hx
      rcases List.mem_append.mp hx with hx | hx
      · exact below x hx
      · simp only [List.mem_singleton] at hx
        subst hx
        exact ⟨e.open_.episode, by rw [hhigh]; exact highestOf_set_same _ _ _ _, Int64.le_rfl⟩
  · have hid : x0'.id = x0.id := congrArg Prod.fst hfix
    refine ⟨by rw [h, put_map_id hid hx0]; exact hinv.1, ?_⟩
    intro x hx
    rw [h] at hx
    rcases mem_put hx with rfl | hx
    · rw [hid]; exact below x0 (find?_mem hx0)
    · exact below x hx
  · refine ⟨?_, fun x hx => below x (mem_removeAll (by rw [h] at hx; exact hx))⟩
    rw [h]
    exact List.Sublist.nodup (List.Sublist.map Entry.id (removeAll_sublist id0 t.entries)) hinv.1

theorem inv_run (l : Limits) : ∀ (evs : List TableEvent) (t : Table), Inv t →
    Inv (runOf stepTable l t evs)
  | [], _, h => h
  | e :: es, t, h => inv_run l es _ (inv_step l t e h)

theorem inv_state (l : Limits) (evs : List TableEvent) (k : Nat) :
    Inv (stateAt stepTable l evs k) :=
  inv_run l _ _ inv_empty

/-! ## obligation_kept -/

/-- An entry stays with its fixed fields, its outage item, and a work point that came only from a
point event of it, or leaves by a permitted end. -/
theorem kept_step (l : Limits) (t : Table) (e : TableEvent) (id : ID) (x : Entry)
    (hx : find? id t.entries = some x) :
    (∃ x', find? id (stepTable l t e).1.entries = some x' ∧ x'.fixed = x.fixed ∧
      (x.outage ≠ 0 → x'.outage = x.outage) ∧
      (x'.workDue = true → x.workDue = true ∨
        (e.kind = "point" ∧ e.ref = id ∧ e.point = pointWork ∧ x.deliveryPoint ≤ e.at_))) ∨
    (find? id (stepTable l t e).1.entries = none ∧ PermittedEnd x e) := by
  rcases step_shape l t e with h | ⟨_, _, _, h, _⟩ | ⟨id0, x0, x0', hx0, hid, h, hfix, hout, hwd⟩ |
      ⟨id0, x0, hx0, hperm, h⟩
  · exact Or.inl ⟨x, by rw [h]; exact hx, rfl, fun _ => rfl, fun h1 => Or.inl h1⟩
  · exact Or.inl ⟨x, by rw [h]; exact find?_append_some _ hx, rfl, fun _ => rfl, fun h1 => Or.inl h1⟩
  · rw [h]
    by_cases hid0 : id0 = id
    · subst hid0
      have hxx : x0 = x := Option.some.inj (hx0.symm.trans hx)
      subst hxx
      exact Or.inl ⟨x0', find?_put_same hid hx0, hfix, hout, hwd⟩
    · exact Or.inl ⟨x, by rw [find?_put_other hid hid0]; exact hx, rfl, fun _ => rfl,
        fun h1 => Or.inl h1⟩
  · rw [h]
    by_cases hid0 : id0 = id
    · subst hid0
      have hxx : x0 = x := Option.some.inj (hx0.symm.trans hx)
      subst hxx
      exact Or.inr ⟨find?_removeAll_same _ _, hperm⟩
    · exact Or.inl ⟨x, by rw [find?_removeAll_other hid0]; exact hx, rfl, fun _ => rfl,
        fun h1 => Or.inl h1⟩

theorem unheld_end (l : Limits) (t : Table) (e : TableEvent) (id : ID)
    (he : (e.kind = "close" ∧ closeID e.close = id ∧ validOutcome id.kind e.close.outcome = true) ∨
      (e.kind = "moot" ∧ mootID e.moot = id ∧ withdrawing e.moot.by_ = true))
    (hnone : find? id t.entries = none) : stepTable l t e = stepUnheld t id := by
  rcases he with ⟨hk, rfl, hn⟩ | ⟨hk, rfl, hw⟩
  · have hn' : validOutcome e.close.kind e.close.outcome = true := by simpa [closeID] using hn
    simp [stepTable, hk, stepClose, hnone, hn']
  · simp [stepTable, hk, stepMoot, hnone, hw]

theorem refuse_moot_step : ∀ (l : Limits) (t : Table) (e : TableEvent), e.kind = "moot" →
    withdrawing e.moot.by_ = false →
    (stepTable l t e).1.entries = t.entries ∧ (stepTable l t e).1.highest = t.highest ∧
    (stepTable l t e).2 = [{ id := t.lastEffect + 1, kind := "refuse_moot", ref := mootID e.moot }] := by
  intro l t e hk hw
  have hs : stepTable l t e = emit t [] { kind := "refuse_moot", ref := mootID e.moot } := by
    simp [stepTable, hk, stepMoot, hw]
  rw [hs]
  exact ⟨rfl, rfl, rfl⟩

/-- A permitted end of an entry removes it. -/
theorem permitted_prunes (l : Limits) (t : Table) (e : TableEvent) (id : ID) (x : Entry)
    (hx : find? id t.entries = some x) (hp : PermittedEnd x e) :
    find? id (stepTable l t e).1.entries = none := by
  have hid := find?_id hx
  have hs : stepTable l t e = prune t id := by
    rcases hp with ⟨hk, hc, hn⟩ | ⟨hk, hm, hw⟩
    · rw [hid] at hc hn; subst hc
      have hn' : validOutcome e.close.kind e.close.outcome = true := by simpa [closeID] using hn
      simp [stepTable, hk, stepClose, hx, hn']
    · rw [hid] at hm; subst hm
      simp [stepTable, hk, stepMoot, hx, hw]
  rw [hs, prune_entries]
  exact find?_removeAll_same _ _

/-- The copy refuses a Close whose outcome its `validOutcome` rejects, changing nothing. -/
theorem invalid_close_refused : ∀ (l : Limits) (t : Table) (e : TableEvent), e.kind = "close" →
    validOutcome e.close.kind e.close.outcome = false →
    (stepTable l t e).1.entries = t.entries ∧ (stepTable l t e).1.highest = t.highest ∧
    (stepTable l t e).2 =
      [{ id := t.lastEffect + 1, kind := "refuse_close", ref := closeID e.close }] := by
  intro l t e hk hv
  have hs : stepTable l t e = emit t [] { kind := "refuse_close", ref := closeID e.close } := by
    simp [stepTable, hk, stepClose, hv]
  rw [hs]
  exact ⟨rfl, rfl, rfl⟩

/-- An event of a kind the table does not take changes nothing at all. -/
theorem untaken_keeps (l : Limits) (t : Table) (e : TableEvent) (h : ¬ TableTakes e.kind) :
    stepTable l t e = (t, []) := by
  unfold TableTakes at h
  simp only [not_or] at h
  obtain ⟨h1, h2, h3, h4, h5, h6⟩ := h
  simp [stepTable, h1, h2, h3, h4, h5, h6]

/-- A work outcome of R7's table names a kind a core opens. -/
theorem r7Outcome_opened {k : String} {o : Outcome} (h : R7Outcome k o) : OpenedKind k := by
  unfold R7Outcome at h
  unfold OpenedKind
  rcases h with ⟨rfl, -⟩ | ⟨rfl, -⟩ | ⟨rfl, -⟩ | ⟨rfl, -⟩ <;> simp

theorem r7Outcome_valid {k : String} {o : Outcome} (h : R7Outcome k o) : validOutcome k o = true :=
  (validOutcome_iff_r7 k o).mpr h

theorem ruleEnd_permitted {x : Entry} {e : TableEvent} (h : RuleEnd x e) : PermittedEnd x e := by
  rcases h with ⟨hk, hc, ho⟩ | ⟨hk, hm, hw⟩
  · exact Or.inl ⟨hk, hc, r7Outcome_valid ho⟩
  · exact Or.inr ⟨hk, hm, (withdrawing_iff_leaf _).mpr hw⟩

/-- The copy's permitted end is R7's. -/
theorem permitted_ruleEnd {x : Entry} {e : TableEvent} (h : PermittedEnd x e) : RuleEnd x e := by
  rcases h with ⟨hk, hc, hv⟩ | ⟨hk, hm, hw⟩
  · exact Or.inl ⟨hk, hc, (validOutcome_iff_r7 _ _).mp hv⟩
  · exact Or.inr ⟨hk, hm, (withdrawing_iff_leaf _).mp hw⟩

theorem obligation_kept : Kept stepTable := by
  refine ⟨?_, step_highestKept, ?_, ?_, ?_, fun l evs => (inv_run l evs Table.empty inv_empty).2,
    fun l t e h => by rw [untaken_keeps l t e h]⟩
  · intro l t e id x hx
    refine ⟨?_, fun h => permitted_prunes l t e id x hx (ruleEnd_permitted h)⟩
    rcases kept_step l t e id x hx with ⟨x', hx', hfix, -, -⟩ | ⟨hn, hp⟩
    · exact Or.inl ⟨x', hx', hfix⟩
    · exact Or.inr ⟨hn, permitted_ruleEnd hp⟩
  · intro l t e hk hw
    have hw' : withdrawing e.moot.by_ = false := by
      cases h : withdrawing e.moot.by_
      · rfl
      · exact absurd ((withdrawing_iff_leaf _).mp h) hw
    exact refuse_moot_step l t e hk hw'
  · intro l t e hk hn
    have hn' : validOutcome e.close.kind e.close.outcome = false := by
      cases h : validOutcome e.close.kind e.close.outcome
      · rfl
      · exact absurd ((validOutcome_iff_r7 _ _).mp h) hn
    exact invalid_close_refused l t e hk hn'
  · intro l t e id he hnone
    have he' : (e.kind = "close" ∧ closeID e.close = id ∧
        validOutcome id.kind e.close.outcome = true) ∨
        (e.kind = "moot" ∧ mootID e.moot = id ∧ withdrawing e.moot.by_ = true) := by
      rcases he with ⟨hk, hc, ho⟩ | ⟨hk, hm, hw⟩
      · exact Or.inl ⟨hk, hc, r7Outcome_valid ho⟩
      · exact Or.inr ⟨hk, hm, (withdrawing_iff_leaf _).mpr hw⟩
    rw [unheld_end l t e id he' hnone]
    constructor
    · intro hna
      simp [stepUnheld, hna]
    · intro ha
      simp [stepUnheld, ha, emit]

/-! ## obligation_created -/

/-- An entry that appears is made by a valid Open above its Highest, which it raises. -/
theorem created_step (l : Limits) (t : Table) (e : TableEvent) (id : ID)
    (hn : find? id t.entries = none) (hs : find? id (stepTable l t e).1.entries ≠ none) :
    e.kind = "open" ∧ openID e.open_ = id ∧ above t.highest id = true ∧
      highestOf id.kind id.subject (stepTable l t e).1.highest = some id.episode := by
  obtain ⟨y, hy⟩ := Option.ne_none_iff_exists'.mp hs
  rcases step_shape l t e with h | ⟨hk, habove, _, h, hhigh⟩ | ⟨id0, x0, x0', hx0, hid, h, -, -, -⟩ |
      ⟨id0, x0, _, _, h⟩
  · rw [h, hn] at hy; cases hy
  · rw [h] at hy
    rcases find?_append_cases _ hy with h1 | rfl
    · rw [hn] at h1; cases h1
    · have hid : openID e.open_ = id := (newEntry_id _ _ _ _).symm.trans (find?_id hy)
      subst hid
      exact ⟨hk, rfl, habove, by rw [hhigh]; exact highestOf_set_same _ _ _ _⟩
  · rw [h] at hy
    by_cases hid0 : id0 = id
    · subst hid0; rw [hn] at hx0; cases hx0
    · rw [find?_put_other hid hid0, hn] at hy; cases hy
  · rw [h] at hy
    by_cases hid0 : id0 = id
    · subst hid0; rw [find?_removeAll_same] at hy; cases hy
    · rw [find?_removeAll_other hid0, hn] at hy; cases hy

theorem runOf_append_single (step : StepFn) (l : Limits) (e : TableEvent) :
    ∀ (xs : List TableEvent) (t : Table),
      runOf step l t (xs ++ [e]) = (step l (runOf step l t xs) e).1
  | [], _ => rfl
  | _ :: xs, _ => runOf_append_single step l e xs _

theorem stateAt_succ (step : StepFn) (l : Limits) (evs : List TableEvent) (k : Nat)
    (e : TableEvent) (h : evs[k]? = some e) :
    stateAt step l evs (k + 1) = (step l (stateAt step l evs k) e).1 := by
  simp only [stateAt, List.take_add_one, h, Option.toList_some]
  exact runOf_append_single step l e _ _

theorem stateAt_none (step : StepFn) (l : Limits) (evs : List TableEvent) (k : Nat)
    (h : evs[k]? = none) : stateAt step l evs (k + 1) = stateAt step l evs k := by
  simp [stateAt, List.take_add_one, h]

theorem highest_from (l : Limits) (evs : List TableEvent) (m : Nat) :
    ∀ n, HighestKept (stateAt stepTable l evs m) (stateAt stepTable l evs (m + n))
  | 0 => highestKept_refl _
  | n + 1 => by
    rw [← Nat.add_assoc]
    cases hk : evs[m + n]? with
    | none => rw [stateAt_none _ _ _ _ hk]; exact highest_from l evs m n
    | some e =>
      rw [stateAt_succ _ _ _ _ e hk]
      exact highestKept_trans (highest_from l evs m n) (step_highestKept l _ e)

theorem obligation_created : Created stepTable := by
  refine ⟨?_, ?_, ?_, ?_, fun l evs => (inv_run l evs Table.empty inv_empty).1, ?_⟩
  · intro l t e hk habove hvalid hn
    rw [stepTable_open l t e hk]
    rcases stepOpen_cases l t e.at_ e.open_ with ⟨hna, _⟩ | ⟨_, hinv, _⟩ |
        ⟨_, _, hent, hhigh, _, heff⟩
    · rw [habove] at hna; cases hna
    · exact absurd hvalid hinv
    · have hn' : e.open_.kind ≠ TechnicalReadBound := hn
      refine ⟨_, hent, rfl, rfl, rfl, rfl, ?_, ?_, ?_, rfl, rfl, rfl, rfl,
        by rw [hhigh]; exact highestOf_set_same _ _ _ _, ?_⟩
      · simp [newEntry, Limits.budget, hn', workOf]
      · simp [newEntry, hn']
      · simp [newEntry, hn']
      · simpa [hn, workOf, newEntry_id] using heff
  · intro l t e hk hna
    rw [stepTable_open l t e hk]
    simp [stepOpen, hna]
  · intro l t e hk habove hinv
    rw [stepTable_open l t e hk]
    rcases stepOpen_cases l t e.at_ e.open_ with ⟨hna, _⟩ | ⟨_, _, h'⟩ | ⟨_, hvalid, _⟩
    · rw [habove] at hna; cases hna
    · rw [h']; exact ⟨rfl, rfl, rfl⟩
    · exact absurd hvalid hinv
  · intro l t e hk id hs hn
    exact hk (created_step l t e id hn hs).1
  · intro l evs i j id hij hi hj
    obtain ⟨hn_i, hs_i⟩ := hi
    obtain ⟨hn_j, hs_j⟩ := hj
    cases hei : evs[i]? with
    | none => rw [stateAt_none _ _ _ _ hei] at hs_i; exact hs_i hn_i
    | some ei =>
      rw [stateAt_succ _ _ _ _ ei hei] at hs_i
      obtain ⟨-, -, -, hhi⟩ := created_step l _ ei id hn_i hs_i
      rw [← stateAt_succ _ _ _ _ ei hei] at hhi
      cases hej : evs[j]? with
      | none => rw [stateAt_none _ _ _ _ hej] at hs_j; exact hs_j hn_j
      | some ej =>
        rw [stateAt_succ _ _ _ _ ej hej] at hs_j
        obtain ⟨-, -, habove, -⟩ := created_step l _ ej id hn_j hs_j
        obtain ⟨h', hh', hle⟩ := highest_from l evs (i + 1) (j - (i + 1)) _ _ _ hhi
        rw [show i + 1 + (j - (i + 1)) = j by omega] at hh'
        simp only [above, hh', decide_eq_true_eq] at habove
        exact Int64.not_lt.mpr hle habove

/-! ## outage_item_holds -/

theorem item_ends_when_none_left (l : Limits) (t : Table) (e : TableEvent) (h0 : t.outage ≠ 0)
    (hne : (stepTable l t e).1.outage ≠ t.outage) :
    ∀ y ∈ (stepTable l t e).1.entries, y.outage ≠ t.outage := by
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id, _, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ | ⟨_, h⟩ <;>
    rw [h] at hne ⊢
  · exact absurd rfl hne
  · rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, _, _, h', _⟩
    · rw [h'] at hne; exact absurd rfl hne
    · rw [h'] at hne; exact absurd rfl hne
    · exact absurd h' hne
  · rcases prune_outage t id with h' | ⟨_, h'⟩
    · exact absurd h' hne
    · rw [prune_entries]; exact anyIn_false h'
  · exact absurd (stepUnheld_fst t id).2.2 hne
  · exact absurd (stepPoint_outage_of_ne t e.at_ e.ref e.point h0) hne
  · exact absurd (stepOwnerCheck_fst t e.ref).2 hne
  · exact absurd rfl hne
  · exact absurd rfl hne
  · exact absurd (stepRetryWork_outage t e.at_ e.ref) hne

theorem stepPoint_inv (t : Table) (at_ : Time) (id : ID) (p : String) (hinv : OutageInv t) :
    OutageInv (stepPoint t at_ id p).1 := by
  unfold stepPoint
  split
  · rename_i x hx
    have hxmem := find?_mem hx
    split
    · exact hinv
    · split
      · intro y hy hy0
        simp only [emit_entries, emit_outage] at hy ⊢
        rcases mem_put hy with rfl | hy
        · exact hinv x hxmem hy0
        · exact hinv y hy hy0
      · split
        · intro y hy hy0
          simp only [emit_entries, emit_outage] at hy ⊢
          rcases mem_put hy with rfl | hy
          · exact hinv x hxmem hy0
          · exact hinv y hy hy0
        · split
          · intro y hy hy0
            simp only [emit_entries, emit_outage, nextOutage_entries] at hy ⊢
            rcases mem_put hy with rfl | hy
            · rfl
            · have hyt := hinv y hy hy0
              by_cases ht0 : t.outage = 0
              · exact absurd (hyt.trans ht0) hy0
              · rw [nextOutage_of_ne ht0]; exact hyt
          · exact hinv
  · exact hinv

theorem stepOwnerCheck_inv (t : Table) (id : ID) (hinv : OutageInv t) :
    OutageInv (stepOwnerCheck t id).1 := by
  rcases stepOwnerCheck_shape t id with h | ⟨x, hx, _, h⟩ <;> rw [h]
  · exact hinv
  · intro y hy hy0
    simp only [emit_entries, emit_outage] at hy ⊢
    rcases mem_put hy with rfl | hy
    · exact hinv x (find?_mem hx) hy0
    · exact hinv y hy hy0

theorem outage_inv_step (l : Limits) (t : Table) (e : TableEvent) (hinv : OutageInv t) :
    OutageInv (stepTable l t e).1 := by
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id, _, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ | ⟨_, h⟩ <;>
    rw [h]
  · exact hinv
  · rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, hent, _, hout, _⟩
    · rw [h']; exact hinv
    · rw [h']; exact hinv
    · intro y hy hy0
      rw [hout]
      rw [hent] at hy
      rcases List.mem_append.mp hy with hy | hy
      · exact hinv y hy hy0
      · simp only [List.mem_singleton] at hy
        subst hy; exact absurd rfl hy0
  · intro y hy hy0
    rw [prune_entries] at hy
    have hyt := hinv y (mem_removeAll hy) hy0
    rcases prune_outage t id with ho | ⟨_, hany⟩
    · rw [ho]; exact hyt
    · exact absurd hyt (anyIn_false hany y hy)
  · intro y hy hy0
    rw [(stepUnheld_fst t id).1] at hy
    rw [(stepUnheld_fst t id).2.2]
    exact hinv y hy hy0
  · exact stepPoint_inv t e.at_ e.ref e.point hinv
  · exact stepOwnerCheck_inv t e.ref hinv
  · exact hinv
  · exact hinv
  · rcases stepRetryWork_cases t e.at_ e.ref with h' | ⟨x, hx, _, _, h'⟩ <;> rw [h']
    · exact hinv
    · intro y hy hy0
      rcases mem_put hy with rfl | hy
      · exact hinv x (find?_mem hx) hy0
      · exact hinv y hy hy0

theorem outage_inv_run (l : Limits) : ∀ (evs : List TableEvent) (t : Table), OutageInv t →
    OutageInv (runOf stepTable l t evs)
  | [], _, h => h
  | e :: es, t, h => outage_inv_run l es _ (outage_inv_step l t e h)

theorem joins_at_outage_point (l : Limits) (t : Table) (e : TableEvent) (x : Entry)
    (hinv : OutageInv t) (hk : e.kind = "point") (hp : e.point = pointOutage)
    (hx : find? e.ref t.entries = some x) (hn : ¬ WorkOnlyKind e.ref.kind) (hat : x.outagePoint ≤ e.at_) :
    ∃ x', find? e.ref (stepTable l t e).1.entries = some x' ∧ x'.outage ≠ 0 ∧
      x'.outage = (stepTable l t e).1.outage := by
  rw [stepTable_point l t e hk, hp]
  by_cases h0 : x.outage = 0
  · rw [stepPoint_join t e.at_ e.ref x hx hn hat h0]
    simp only [emit_entries, emit_outage, nextOutage_entries]
    exact ⟨_, find?_put_same (by simp [find?_id hx]) hx, nextOutage_ne_zero t, rfl⟩
  · rw [stepPoint_joined t e.at_ e.ref x hx h0]
    exact ⟨x, hx, h0, hinv x (find?_mem hx) h0⟩

/-- At its outage point event, at or after it, an entry in no item joins the open item, or opens
one where none is open. -/
theorem outage_joins_step (l : Limits) (t : Table) (e : TableEvent) (x : Entry)
    (hk : e.kind = "point") (hp : e.point = pointOutage) (hx : find? e.ref t.entries = some x)
    (hn : ¬ WorkOnlyKind e.ref.kind) (hat : x.outagePoint ≤ e.at_) (h0 : x.outage = 0) :
    ∃ x', find? e.ref (stepTable l t e).1.entries = some x' ∧ x'.outage ≠ 0 ∧
      x'.outage = (stepTable l t e).1.outage ∧ (t.outage ≠ 0 → x'.outage = t.outage) := by
  rw [stepTable_point l t e hk, hp, stepPoint_join t e.at_ e.ref x hx hn hat h0]
  simp only [emit_entries, emit_outage, nextOutage_entries]
  exact ⟨_, find?_put_same (by simp [find?_id hx]) hx, nextOutage_ne_zero t, rfl,
    fun h => by simp [nextOutage_of_ne h]⟩

/-- An entry in an item that stays keeps that item. -/
theorem outage_kept_step (l : Limits) (t : Table) (e : TableEvent) (id : ID) (x x' : Entry)
    (hx : find? id t.entries = some x) (h0 : x.outage ≠ 0)
    (hx' : find? id (stepTable l t e).1.entries = some x') : x'.outage = x.outage := by
  rcases kept_step l t e id x hx with ⟨y, hy, -, hout, -⟩ | ⟨hn, -⟩
  · rw [hx'] at hy
    cases hy
    exact hout h0
  · rw [hn] at hx'
    cases hx'

theorem stepPoint_no_end (t : Table) (at_ : Time) (id : ID) (p : String) :
    ∀ a ∈ (stepPoint t at_ id p).2, a.kind ≠ "outage_end" := by
  unfold stepPoint
  split
  · split
    · simp
    · split
      · simp [emit]
      · split
        · simp [emit]
        · split
          · simp [emit]
          · simp
  · simp

/-- Only a prune answers `outage_end`. -/
theorem outage_end_from_prune (l : Limits) (t : Table) (e : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t e).2) (hk : a.kind = "outage_end") :
    ∃ id, stepTable l t e = prune t id := by
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id, _, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ | ⟨_, h⟩
  · rw [h] at ha; simp at ha
  · rw [h] at ha
    rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, _, _, _, heff⟩
    · rw [h'] at ha; simp at ha
    · rw [h'] at ha
      simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
    · rw [heff] at ha
      by_cases hn : WorkOnlyKind e.open_.kind
      · simp [hn] at ha
        simp [ha] at hk
      · simp [hn] at ha
        rcases ha with ha | ha | ha <;> simp [ha] at hk
  · exact ⟨id, h⟩
  · rw [h] at ha
    rcases stepUnheld_cases t id with ⟨_, h'⟩ | ⟨_, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
  · rw [h] at ha
    exact absurd hk (stepPoint_no_end t e.at_ e.ref e.point a ha)
  · rw [h] at ha
    rcases stepOwnerCheck_shape t e.ref with h' | ⟨x, _, _, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
  · rw [h] at ha
    simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk
  · rw [h] at ha
    simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk
  · rw [h] at ha
    rcases stepRetryWork_cases t e.at_ e.ref with h' | ⟨_, _, _, _, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp [emit] at ha
      simp [ha] at hk

/-- A prune's `outage_end` names the item open before it, which it closes with none of it left. -/
theorem prune_end (t : Table) (id : ID) :
    ∀ a ∈ (prune t id).2, a.item = t.outage ∧ t.outage ≠ 0 ∧ (prune t id).1.outage = 0 ∧
      anyIn t.outage (removeAll id t.entries) = false := by
  unfold prune
  dsimp only
  split
  · simp
  · rename_i h
    simp only [not_or, Bool.not_eq_true] at h
    intro a ha
    simp only [emit, List.nil_append, List.mem_singleton] at ha
    subst ha
    exact ⟨rfl, h.1, rfl, h.2⟩

/-- A prune that leaves no entry in the open item ends it and answers `outage_end` of it. -/
theorem prune_ends_item (t : Table) (id : ID) (h0 : t.outage ≠ 0)
    (hany : anyIn t.outage (removeAll id t.entries) = false) :
    (prune t id).1.outage = 0 ∧ ∃ a ∈ (prune t id).2, a.kind = "outage_end" ∧ a.item = t.outage := by
  simp [prune, h0, hany, emit]

theorem outage_end_answered (l : Limits) (t : Table) (e : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t e).2) (hk : a.kind = "outage_end") :
    a.item = t.outage ∧ a.item ≠ 0 ∧ (stepTable l t e).1.outage ≠ a.item ∧
      ∀ y ∈ (stepTable l t e).1.entries, y.outage ≠ a.item := by
  obtain ⟨id, h⟩ := outage_end_from_prune l t e a ha hk
  rw [h] at ha ⊢
  obtain ⟨hi, h0, ho, hany⟩ := prune_end t id a ha
  refine ⟨hi, by rw [hi]; exact h0, by rw [ho, hi]; exact fun h' => h0 h'.symm, ?_⟩
  rw [prune_entries, hi]
  exact anyIn_false hany

/-- The open item stops being open only at a step that answers `outage_end` of it. -/
theorem item_end_answered (l : Limits) (t : Table) (e : TableEvent) (h0 : t.outage ≠ 0)
    (hne : (stepTable l t e).1.outage ≠ t.outage) :
    ∃ a ∈ (stepTable l t e).2, a.kind = "outage_end" ∧ a.item = t.outage := by
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id, _, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ | ⟨_, h⟩ <;>
    rw [h] at hne ⊢
  · exact absurd rfl hne
  · rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, _, _, h', _⟩
    · rw [h'] at hne; exact absurd rfl hne
    · rw [h'] at hne; exact absurd rfl hne
    · exact absurd h' hne
  · rcases prune_outage t id with h' | ⟨_, h'⟩
    · exact absurd h' hne
    · exact (prune_ends_item t id h0 h').2
  · exact absurd (stepUnheld_fst t id).2.2 hne
  · exact absurd (stepPoint_outage_of_ne t e.at_ e.ref e.point h0) hne
  · exact absurd (stepOwnerCheck_fst t e.ref).2 hne
  · exact absurd rfl hne
  · exact absurd rfl hne
  · exact absurd (stepRetryWork_outage t e.at_ e.ref) hne

theorem mem_put_cases {id : ID} {x' y : Entry} :
    ∀ {es : List Entry}, y ∈ es → y ∈ put id x' es ∨ find? id es = some y
  | [], h => by simp at h
  | e :: es, h => by
    unfold put find?
    by_cases he : e.id = id
    · rw [ite_eq_left he, ite_eq_left he]
      rcases List.mem_cons.mp h with rfl | h
      · exact Or.inr rfl
      · exact Or.inl (List.mem_cons_of_mem _ h)
    · rw [ite_eq_right he, ite_eq_right he]
      rcases List.mem_cons.mp h with rfl | h
      · exact Or.inl List.mem_cons_self
      · rcases mem_put_cases h with h' | h'
        · exact Or.inl (List.mem_cons_of_mem _ h')
        · exact Or.inr h'

theorem mem_put_self {id : ID} {x x' : Entry} :
    ∀ {es : List Entry}, find? id es = some x → x' ∈ put id x' es
  | [], h => by simp [find?] at h
  | e :: es, h => by
    unfold find? at h
    unfold put
    by_cases he : e.id = id
    · rw [ite_eq_left he]
      exact List.mem_cons_self
    · rw [ite_eq_right he] at h ⊢
      exact List.mem_cons_of_mem _ (mem_put_self h)

theorem anyIn_false_of {k : Int64} :
    ∀ {es : List Entry}, (∀ y ∈ es, y.outage ≠ k) → anyIn k es = false
  | [], _ => rfl
  | e :: es, h => by
    simp only [anyIn, Bool.or_eq_false_iff, decide_eq_false_iff_not]
    exact ⟨h e List.mem_cons_self, anyIn_false_of fun y hy => h y (List.mem_cons_of_mem _ hy)⟩

/-- An entry of item `k` is still there after the first entry of `id` is replaced by one that keeps
a nonzero item. -/
theorem put_keeps_item {k : Int64} {id : ID} {x x' y : Entry} {es : List Entry} (hk : k ≠ 0)
    (hx : find? id es = some x) (hx' : x.outage ≠ 0 → x'.outage = x.outage)
    (hy : y ∈ es) (hyo : y.outage = k) : ∃ z ∈ put id x' es, z.outage = k := by
  rcases mem_put_cases (x' := x') hy with h | h
  · exact ⟨y, h, hyo⟩
  · rw [hx] at h
    cases h
    exact ⟨x', mem_put_self hx, by rw [hx' (by rw [hyo]; exact hk), hyo]⟩

/-- A step after which no entry is in the open item, where one was before, ends it and answers
`outage_end` of it. -/
theorem item_left_ends (l : Limits) (t : Table) (e : TableEvent) (h0 : t.outage ≠ 0)
    (hy : ∃ y ∈ t.entries, y.outage = t.outage)
    (hnone : ∀ y ∈ (stepTable l t e).1.entries, y.outage ≠ t.outage) :
    (stepTable l t e).1.outage = 0 ∧
      ∃ a ∈ (stepTable l t e).2, a.kind = "outage_end" ∧ a.item = t.outage := by
  obtain ⟨y, hy, hyo⟩ := hy
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id, _, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ | ⟨_, h⟩ <;>
    rw [h] at hnone ⊢
  · exact absurd hyo (hnone y hy)
  · exfalso
    rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, hent, _⟩
    · rw [h'] at hnone; exact hnone y hy hyo
    · rw [h'] at hnone; exact hnone y hy hyo
    · rw [hent] at hnone; exact hnone y (List.mem_append_left _ hy) hyo
  · rw [prune_entries] at hnone
    exact prune_ends_item t id h0 (anyIn_false_of hnone)
  · exfalso
    rw [(stepUnheld_fst t id).1] at hnone
    exact hnone y hy hyo
  · exfalso
    rcases stepPoint_shape t e.at_ e.ref e.point with h' | ⟨x, hx, ⟨_, _, h'⟩ | h' | ⟨hx0, k, _, h'⟩⟩ <;>
      rw [h'] at hnone
    · exact hnone y hy hyo
    · obtain ⟨z, hz, hzo⟩ :=
        put_keeps_item (x' := { x with workDue := true }) h0 hx (fun _ => rfl) hy hyo
      exact hnone z hz hzo
    · obtain ⟨z, hz, hzo⟩ :=
        put_keeps_item (x' := { x with alerted := true }) h0 hx (fun _ => rfl) hy hyo
      exact hnone z hz hzo
    · obtain ⟨z, hz, hzo⟩ :=
        put_keeps_item (x' := { x with outage := k }) h0 hx (fun h1 => absurd hx0 h1) hy hyo
      exact hnone z hz hzo
  · exfalso
    rcases stepOwnerCheck_shape t e.ref with h' | ⟨x, hx, _, h'⟩ <;> rw [h'] at hnone
    · exact hnone y hy hyo
    · obtain ⟨z, hz, hzo⟩ :=
        put_keeps_item (x' := { x with ownerTold := true }) h0 hx (fun _ => rfl) hy hyo
      exact hnone z hz hzo
  · exact absurd hyo (hnone y hy)
  · exact absurd hyo (hnone y hy)
  · exfalso
    rcases stepRetryWork_cases t e.at_ e.ref with h' | ⟨x, hx, _, _, h'⟩ <;> rw [h'] at hnone
    · exact hnone y hy hyo
    · obtain ⟨z, hz, hzo⟩ := put_keeps_item
        (x' := { x with workDue := false, retryPoint := e.at_ + 60000 }) h0 hx (fun _ => rfl) hy hyo
      exact hnone z hz hzo

/-- Which entries a point event changes, and how: none, one marked at its work or alert point,
or one that joins the open item, opening the next where none is open. -/
theorem stepPoint_cases (t : Table) (at_ : Time) (r : ID) (p : String) :
    stepPoint t at_ r p = (t, []) ∨
    (∃ z, find? r t.entries = some z ∧
      (stepPoint t at_ r p).1.entries = put r { z with workDue := true } t.entries) ∨
    (∃ z, find? r t.entries = some z ∧
      (stepPoint t at_ r p).1.entries = put r { z with alerted := true } t.entries) ∨
    (∃ z, find? r t.entries = some z ∧ z.outage = 0 ∧
      (stepPoint t at_ r p).1.entries = put r { z with outage := (nextOutage t).outage } t.entries ∧
      (stepPoint t at_ r p).1.lastOutage = (nextOutage t).lastOutage) := by
  unfold stepPoint
  split
  · rename_i z hz
    split
    · exact Or.inl rfl
    · split
      · exact Or.inr (Or.inl ⟨z, hz, rfl⟩)
      · split
        · exact Or.inr (Or.inr (Or.inl ⟨z, hz, rfl⟩))
        · split
          · rename_i h
            exact Or.inr (Or.inr (Or.inr ⟨z, hz, h.2.2, by simp, rfl⟩))
          · exact Or.inl rfl
  · exact Or.inl rfl

/-- An entry's item changes only at its outage point event, from none to the item `nextOutage`
gives, which that step makes the last item opened. -/
theorem outage_changes_only_at_join (l : Limits) (t : Table) (e : TableEvent) (id : ID)
    (x x' : Entry) (hx : find? id t.entries = some x)
    (hx' : find? id (stepTable l t e).1.entries = some x') (hne : x'.outage ≠ x.outage) :
    x.outage = 0 ∧ x'.outage = (nextOutage t).outage ∧
      (stepTable l t e).1.lastOutage = (nextOutage t).lastOutage := by
  have same : ∀ es : List Entry, find? id es = find? id t.entries → find? id es = some x' →
      False := by
    intro es hes h
    rw [hes, hx] at h
    cases h
    exact hne rfl
  have put_same : ∀ (r : ID) (z z' : Entry), find? r t.entries = some z → z'.id = r →
      z'.outage = z.outage → find? id (put r z' t.entries) = some x' → False := by
    intro r z z' hz hid hout h
    by_cases hr : r = id
    · subst hr
      rw [find?_put_same hid hz] at h
      cases h
      rw [hz] at hx
      cases hx
      exact hne hout
    · rw [find?_put_other hid hr] at h
      exact same _ rfl h
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id0, _, _, _, h⟩ | ⟨id0, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ | ⟨_, h⟩ <;>
    rw [h] at hx' ⊢
  · exact (same _ rfl hx').elim
  · rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, hent, _⟩
    · rw [h'] at hx'; exact (same _ rfl hx').elim
    · rw [h'] at hx'; exact (same _ rfl hx').elim
    · rw [hent] at hx'
      exact (same _ ((find?_append_some _ hx).trans hx.symm) hx').elim
  · rw [prune_entries] at hx'
    by_cases hid : id0 = id
    · subst hid
      rw [find?_removeAll_same] at hx'
      cases hx'
    · exact (same _ (find?_removeAll_other hid _) hx').elim
  · rw [(stepUnheld_fst t id0).1] at hx'
    exact (same _ rfl hx').elim
  · rcases stepPoint_cases t e.at_ e.ref e.point with h' | ⟨z, hz, h'⟩ | ⟨z, hz, h'⟩ |
        ⟨z, hz, hz0, h', hlast⟩
    · rw [h'] at hx'; exact (same _ rfl hx').elim
    · have hzid : z.id = e.ref := find?_id hz
      rw [h'] at hx'
      exact (put_same _ z { z with workDue := true } hz hzid rfl hx').elim
    · have hzid : z.id = e.ref := find?_id hz
      rw [h'] at hx'
      exact (put_same _ z { z with alerted := true } hz hzid rfl hx').elim
    · have hzid : z.id = e.ref := find?_id hz
      rw [h'] at hx'
      by_cases hr : e.ref = id
      · rw [hr] at hz hx' hzid
        rw [find?_put_same (x' := { z with outage := (nextOutage t).outage }) hzid hz] at hx'
        cases hx'
        rw [hz] at hx
        cases hx
        exact ⟨hz0, rfl, hlast⟩
      · rw [find?_put_other (x' := { z with outage := (nextOutage t).outage }) hzid hr] at hx'
        exact (same _ rfl hx').elim
  · rcases stepOwnerCheck_shape t e.ref with h' | ⟨z, hz, _, h'⟩ <;> rw [h'] at hx'
    · exact (same _ rfl hx').elim
    · have hzid : z.id = e.ref := find?_id hz
      simp only [emit_entries] at hx'
      exact (put_same _ z { z with ownerTold := true } hz hzid rfl hx').elim
  · exact (same _ rfl hx').elim
  · exact (same _ rfl hx').elim
  · rcases stepRetryWork_cases t e.at_ e.ref with h' | ⟨z, hz, _, _, h'⟩ <;> rw [h'] at hx'
    · exact (same _ rfl hx').elim
    · exact (put_same _ z { z with workDue := false, retryPoint := e.at_ + 60000 }
        hz (find?_id (x := z) hz) rfl hx').elim

/-- With no item open, the item `nextOutage` opens is not the last one opened, and becomes it. -/
theorem nextOutage_new (t : Table) (h : t.outage = 0) :
    (nextOutage t).outage ≠ t.lastOutage ∧ (nextOutage t).lastOutage = (nextOutage t).outage := by
  unfold nextOutage
  simp only [h, ↓reduceIte]
  split
  · rename_i h1
    refine ⟨fun h2 => ?_, trivial⟩
    rw [← h2] at h1
    exact absurd h1 (by decide)
  · exact ⟨fun h2 => absurd (Int64.add_eq_left.mp h2) (by decide), trivial⟩

/-- An entry that joins an item when none is open opens one that is not the last item opened, and
makes it the last. -/
theorem outage_opens_new (l : Limits) (t : Table) (e : TableEvent) (id : ID) (x x' : Entry)
    (ht0 : t.outage = 0) (hx : find? id t.entries = some x) (hx0 : x.outage = 0)
    (hx' : find? id (stepTable l t e).1.entries = some x') (hx'0 : x'.outage ≠ 0) :
    x'.outage ≠ t.lastOutage ∧ (stepTable l t e).1.lastOutage = x'.outage := by
  obtain ⟨-, h1, h2⟩ :=
    outage_changes_only_at_join l t e id x x' hx hx' (by rw [hx0]; exact hx'0)
  obtain ⟨hn, hl⟩ := nextOutage_new t ht0
  exact ⟨by rw [h1]; exact hn, by rw [h2, hl, h1]⟩

/-! ## An entry that left stays gone -/

/-- No entry of `id` is left, and its episode is at or below its Highest, so none is made again. -/
def Gone (t : Table) (id : ID) : Prop :=
  find? id t.entries = none ∧ ∃ h, highestOf id.kind id.subject t.highest = some h ∧ id.episode ≤ h

theorem gone_step (l : Limits) (t : Table) (e : TableEvent) (id : ID) (hg : Gone t id) :
    Gone (stepTable l t e).1 id := by
  obtain ⟨hn, h, hh, hle⟩ := hg
  refine ⟨?_, ?_⟩
  · cases hfs : find? id (stepTable l t e).1.entries with
    | none => rfl
    | some y =>
      obtain ⟨-, -, habove, -⟩ := created_step l t e id hn (by rw [hfs]; simp)
      simp only [above, hh, decide_eq_true_eq] at habove
      exact absurd habove (Int64.not_lt.mpr hle)
  · obtain ⟨h', hh', hle'⟩ := step_highestKept l t e _ _ _ hh
    exact ⟨h', hh', Int64.le_trans hle hle'⟩

theorem gone_from (l : Limits) (evs : List TableEvent) (id : ID) (m : Nat)
    (hg : Gone (stateAt stepTable l evs m) id) : ∀ n, Gone (stateAt stepTable l evs (m + n)) id
  | 0 => hg
  | n + 1 => by
    rw [← Nat.add_assoc]
    cases hk : evs[m + n]? with
    | none => rw [stateAt_none _ _ _ _ hk]; exact gone_from l evs id m hg n
    | some e =>
      rw [stateAt_succ _ _ _ _ e hk]
      exact gone_step l _ e id (gone_from l evs id m hg n)

theorem persist_step (l : Limits) (t : Table) (e : TableEvent) (id : ID) (x : Entry) (hinv : Inv t)
    (hx : find? id t.entries = some x) :
    (∃ x', find? id (stepTable l t e).1.entries = some x' ∧ x'.fixed = x.fixed ∧
      (x.outage ≠ 0 → x'.outage = x.outage)) ∨ Gone (stepTable l t e).1 id := by
  rcases kept_step l t e id x hx with ⟨x', hx', hfix, hout, -⟩ | ⟨hn, -⟩
  · exact Or.inl ⟨x', hx', hfix, hout⟩
  · right
    obtain ⟨h, hh, hle⟩ := hinv.2 x (find?_mem hx)
    rw [find?_id hx] at hh hle
    obtain ⟨h', hh', hle'⟩ := step_highestKept l t e _ _ _ hh
    exact ⟨hn, h', hh', Int64.le_trans hle hle'⟩

/-- From event `m` on, an entry with `x`'s fixed fields and a property `P` that steps keep stays,
or is gone. -/
theorem track (l : Limits) (evs : List TableEvent) (id : ID) (x : Entry) (m : Nat)
    (P : Entry → Prop)
    (hP : ∀ y y', y'.fixed = y.fixed → (y.outage ≠ 0 → y'.outage = y.outage) → P y → P y')
    (h0 : Gone (stateAt stepTable l evs m) id ∨
      ∃ y, find? id (stateAt stepTable l evs m).entries = some y ∧ y.fixed = x.fixed ∧ P y) :
    ∀ n, Gone (stateAt stepTable l evs (m + n)) id ∨
      ∃ y, find? id (stateAt stepTable l evs (m + n)).entries = some y ∧ y.fixed = x.fixed ∧ P y
  | 0 => h0
  | n + 1 => by
    rw [← Nat.add_assoc]
    cases hk : evs[m + n]? with
    | none => rw [stateAt_none _ _ _ _ hk]; exact track l evs id x m P hP h0 n
    | some e =>
      rw [stateAt_succ _ _ _ _ e hk]
      rcases track l evs id x m P hP h0 n with hg | ⟨y, hy, hfix, hPy⟩
      · exact Or.inl (gone_step l _ e id hg)
      · rcases persist_step l _ e id y (inv_state l evs (m + n)) hy with ⟨y', hy', hfix', hout⟩ | hg
        · exact Or.inr ⟨y', hy', hfix'.trans hfix, hP y y' hfix' hout hPy⟩
        · exact Or.inl hg

/-! ## deadline_met -/

/-- Only a valid normal Open above its Highest asks for an outage point, r before its deadline. -/
theorem ask_outage (l : Limits) (t : Table) (e : TableEvent) (a : TableEffect) (hinv : Inv t)
    (ha : a ∈ (stepTable l t e).2) (hk : a.kind = "ask_point") (hp : a.point = pointOutage) :
    ∃ x, find? a.ref (stepTable l t e).1.entries = some x ∧ x.outagePoint = a.at_ ∧
      x.outagePoint = x.deadline - l.runner ∧ ¬ WorkOnlyKind a.ref.kind := by
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id, _, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ | ⟨_, h⟩ <;>
    rw [h] at ha ⊢
  · simp at ha
  · rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ |
        ⟨habove, _, hent, _, _, heff⟩
    · rw [h'] at ha; simp at ha
    · rw [h'] at ha
      simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
    · rw [heff] at ha
      by_cases hn : WorkOnlyKind e.open_.kind
      · simp [hn] at ha
        simp [ha, pointWork, pointOutage] at hp
      · simp [hn] at ha
        rcases ha with ha | ha | ha
        · simp [ha, pointWork, pointOutage] at hp
        · simp [ha, pointAlert, pointOutage] at hp
        · rw [ha, hent]
          have hn' : e.open_.kind ≠ TechnicalReadBound := hn
          refine ⟨_, find?_append_none _ (newEntry_id _ _ _ _)
            (find?_none_iff.mpr (fresh_not_mem hinv.2 habove)), rfl, ?_, hn⟩
          simp [newEntry, hn']
  · rw [prune_effects t id a ha] at hk; simp at hk
  · rcases stepUnheld_cases t id with ⟨_, h'⟩ | ⟨_, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
  · exact absurd hk (stepPoint_effects t e.at_ e.ref e.point a ha).1
  · rcases stepOwnerCheck_shape t e.ref with h' | ⟨x, _, _, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk
  · rcases stepRetryWork_cases t e.at_ e.ref with h' | ⟨_, _, _, _, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp [emit] at ha
      simp [ha, pointWork, pointOutage] at hp

/-- A point event of the outage point, at or after it, leaves its entry in an outage item. -/
theorem outage_point_lands (l : Limits) (t : Table) (e : TableEvent) (x : Entry)
    (hk : e.kind = "point") (hp : e.point = pointOutage) (hx : find? e.ref t.entries = some x)
    (hn : ¬ WorkOnlyKind e.ref.kind) (hat : x.outagePoint ≤ e.at_) :
    ∃ x', find? e.ref (stepTable l t e).1.entries = some x' ∧ x'.fixed = x.fixed ∧
      x'.outage ≠ 0 := by
  rw [stepTable_point l t e hk, hp]
  by_cases h0 : x.outage = 0
  · rw [stepPoint_join t e.at_ e.ref x hx hn hat h0]
    simp only [emit_entries, nextOutage_entries]
    exact ⟨_, find?_put_same (by simp [find?_id hx]) hx, rfl, nextOutage_ne_zero t⟩
  · rw [stepPoint_joined t e.at_ e.ref x hx h0]
    exact ⟨x, hx, rfl, h0⟩

theorem deadline_met : DeadlineMet stepTable := by
  intro l evs i j a ev ha hk hp hij hj hevk hevref hevp hlo hhi
  unfold effectsAt at ha
  split at ha
  · rename_i ei hei
    obtain ⟨x0, hx0, hpt, hdl, hn⟩ := ask_outage l _ ei a (inv_state l evs i) ha hk hp
    rw [← stateAt_succ _ _ _ _ ei hei] at hx0
    refine ⟨x0, hx0, ?_, ?_⟩
    · rw [← Int64.sub_add_cancel x0.deadline l.runner, ← hdl, hpt]
      exact hhi
    · have htoj := track l evs a.ref x0 (i + 1) (fun _ => True) (fun _ _ _ _ _ => trivial)
        (Or.inr ⟨x0, hx0, rfl, trivial⟩) (j - (i + 1))
      rw [show i + 1 + (j - (i + 1)) = j by omega] at htoj
      have hj1 : Gone (stateAt stepTable l evs (j + 1)) a.ref ∨
          ∃ y, find? a.ref (stateAt stepTable l evs (j + 1)).entries = some y ∧
            y.fixed = x0.fixed ∧ y.outage ≠ 0 := by
        rw [stateAt_succ _ _ _ _ ev hj]
        rcases htoj with hg | ⟨y, hy, hfix, -⟩
        · exact Or.inl (gone_step l _ ev a.ref hg)
        · have hat : y.outagePoint ≤ ev.at_ := by
            have hop : y.outagePoint = x0.outagePoint := congrArg (fun f => f.2.2.2.2.2.1) hfix
            rw [hop, hpt]; exact hlo
          rw [← hevref] at hy ⊢
          have hnormal : ¬ WorkOnlyKind ev.ref.kind := by simpa only [hevref] using hn
          obtain ⟨y', hy', hfix', hout⟩ := outage_point_lands l _ ev y hevk hevp hy hnormal hat
          exact Or.inr ⟨y', hy', hfix'.trans hfix, hout⟩
      intro k hk'
      have htok := track l evs a.ref x0 (j + 1) (fun y => y.outage ≠ 0)
        (fun y y' _ hout hy => by show y'.outage ≠ 0; rw [hout hy]; exact hy) hj1 (k - (j + 1))
      rw [show j + 1 + (k - (j + 1)) = k by omega] at htok
      rcases htok with ⟨hn, -⟩ | ⟨y, hy, hfix, hout⟩
      · exact Or.inl hn
      · exact Or.inr ⟨y, hy, hfix, hout⟩
  · simp at ha

/-- Over the integers, the allowance window of an ask whose outage point plus r does not pass the
largest `Int64` is the `Int64` window `DeadlineMet` reads. -/
theorem allowance_int64 (p r t : Time) (hb : p.toInt + r.toInt ≤ Int64.maxValue.toInt)
    (hlo : p.toInt ≤ t.toInt) (hhi : t.toInt ≤ p.toInt + r.toInt) : p ≤ t ∧ t ≤ p + r := by
  have hsum : (p + r).toInt = p.toInt + r.toInt := by
    rw [Int64.toInt_add]
    have hp := Int64.le_toInt p
    rw [Int64.toInt_maxValue] at hb
    apply Int.bmod_eq_of_le <;> omega
  exact ⟨Int64.le_iff_toInt_le.mpr hlo, Int64.le_iff_toInt_le.mpr (by rw [hsum]; exact hhi)⟩

theorem deadline_met_int64 : DeadlineMetInt64 stepTable := by
  intro l evs i j a ev ha hk hp hij hj hevk hevref hevp hb hlo hhi
  obtain ⟨h1, h2⟩ := allowance_int64 a.at_ l.runner ev.at_ hb hlo hhi
  exact deadline_met l evs i j a ev ha hk hp hij hj hevk hevref hevp h1 h2

/-! ## outage_item_holds -/

/-- Once an entry's outage point event was applied at or after its point, the entry is in the item
open at every later state that holds it. -/
theorem outage_stays_run (l : Limits) (evs : List TableEvent) (i : Nat) (ev : TableEvent)
    (x : Entry) (hev : evs[i]? = some ev) (hk : ev.kind = "point") (hp : ev.point = pointOutage)
    (hx : find? ev.ref (stateAt stepTable l evs i).entries = some x)
    (hn : ¬ WorkOnlyKind ev.ref.kind) (hat : x.outagePoint ≤ ev.at_) :
    ∀ k y, i < k → find? ev.ref (stateAt stepTable l evs k).entries = some y →
      y.outage ≠ 0 ∧ y.outage = (stateAt stepTable l evs k).outage := by
  intro k y hik hy
  have h1 : Gone (stateAt stepTable l evs (i + 1)) ev.ref ∨
      ∃ y, find? ev.ref (stateAt stepTable l evs (i + 1)).entries = some y ∧ y.fixed = x.fixed ∧
        y.outage ≠ 0 := by
    rw [stateAt_succ _ _ _ _ ev hev]
    obtain ⟨x', hx', hfix, hout⟩ := outage_point_lands l _ ev x hk hp hx hn hat
    exact Or.inr ⟨x', hx', hfix, hout⟩
  have htk := track l evs ev.ref x (i + 1) (fun y => y.outage ≠ 0)
    (fun y y' _ hout hy => by show y'.outage ≠ 0; rw [hout hy]; exact hy) h1 (k - (i + 1))
  rw [show i + 1 + (k - (i + 1)) = k by omega] at htk
  rcases htk with ⟨hn, -⟩ | ⟨y', hy', -, hout⟩
  · rw [hn] at hy
    cases hy
  · rw [hy] at hy'
    cases hy'
    have h0 : OutageInv Table.empty := by simp [OutageInv, Table.empty]
    exact ⟨hout, outage_inv_run l (evs.take k) Table.empty h0 y (find?_mem hy) hout⟩

theorem outage_item_holds : OutageHolds stepTable := by
  have h0 : OutageInv Table.empty := by simp [OutageInv, Table.empty]
  refine ⟨fun l evs => outage_inv_run l evs Table.empty h0, outage_joins_step,
    outage_stays_run, outage_kept_step, outage_end_answered,
    fun l t e h0 hne => ⟨item_ends_when_none_left l t e h0 hne, item_end_answered l t e h0 hne⟩,
    item_left_ends, ?_⟩
  intro l t e id x x' ht0 hx hx0 hx' hx'0
  exact outage_opens_new l t e id x x' ht0 hx hx0 hx' hx'0

/-! ## owner_told_at_check -/

/-- Only an owner check of an entry whose work point came tells its owner. -/
theorem owner_notice_from_check (l : Limits) (t : Table) (e : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t e).2) (hk : a.kind = "owner_notice") :
    e.kind = "owner_check" ∧ e.ref = a.ref ∧
      ¬ WorkOnlyKind a.ref.kind ∧ ∃ x, find? a.ref t.entries = some x ∧ x.workDue = true := by
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id, _, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨hc, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ | ⟨_, h⟩ <;>
    rw [h] at ha
  · simp at ha
  · rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, _, _, _, heff⟩
    · rw [h'] at ha; simp at ha
    · rw [h'] at ha
      simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
    · rw [heff] at ha
      by_cases hn : WorkOnlyKind e.open_.kind
      · simp [hn] at ha
        simp [ha] at hk
      · simp [hn] at ha
        rcases ha with ha | ha | ha <;> simp [ha] at hk
  · rw [prune_effects t id a ha] at hk; simp at hk
  · rcases stepUnheld_cases t id with ⟨_, h'⟩ | ⟨_, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
  · exact absurd hk (stepPoint_effects t e.at_ e.ref e.point a ha).2
  · by_cases hn : WorkOnlyKind e.ref.kind
    · have eq : e.ref.kind = TechnicalReadBound := hn
      simp [stepOwnerCheck, eq] at ha
    · rcases stepOwnerCheck_shape t e.ref with h' | ⟨x, hx, hdue, h'⟩ <;> rw [h'] at ha
      · simp at ha
      · simp only [emit, List.nil_append, List.mem_singleton] at ha
        have href : a.ref = e.ref := by rw [ha]
        exact ⟨hc, href.symm, by simpa only [href] using hn, x, by rw [href]; exact hx, hdue⟩
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk
  · rcases stepRetryWork_cases t e.at_ e.ref with h' | ⟨_, _, _, _, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp [emit] at ha
      simp [ha] at hk

/-- An entry whose work point came either had it before the step, or the step is a point event of
its work point at or after that point. -/
theorem workDue_step (l : Limits) (t : Table) (e : TableEvent) (id : ID) (x' : Entry)
    (hn : ¬ WorkOnlyKind id.kind) (hretry : NormalRetryPoints t)
    (hx' : find? id (stepTable l t e).1.entries = some x') (hdue : x'.workDue = true) :
    (∃ x, find? id t.entries = some x ∧ x.workDue = true ∧ x.fixed = x'.fixed) ∨
    (e.kind = "point" ∧ e.ref = id ∧ e.point = pointWork ∧ x'.workPoint ≤ e.at_) := by
  rcases step_shape l t e with h | ⟨_, _, _, h, _⟩ | ⟨id0, x0, x0', hx0, hid, h, hfix, -, hwd⟩ |
      ⟨id0, x0, _, _, h⟩ <;> rw [h] at hx'
  · exact Or.inl ⟨x', hx', hdue, rfl⟩
  · rcases find?_append_cases _ hx' with h1 | rfl
    · exact Or.inl ⟨x', h1, hdue, rfl⟩
    · simp [newEntry] at hdue
  · by_cases hid0 : id0 = id
    · subst hid0
      rw [find?_put_same hid hx0] at hx'
      obtain rfl := Option.some.inj hx'
      rcases hwd hdue with h1 | ⟨hk, href, hp, hat⟩
      · exact Or.inl ⟨x0, hx0, h1, hfix.symm⟩
      · have hwp : x0'.workPoint = x0.workPoint := congrArg (fun f => f.2.2.2.1) hfix
        have h0 := hretry x0 (find?_mem hx0) (by rwa [find?_id hx0])
        exact Or.inr ⟨hk, href, hp, by simpa [hwp, Entry.deliveryPoint, h0] using hat⟩
    · rw [find?_put_other hid hid0] at hx'
      exact Or.inl ⟨x', hx', hdue, rfl⟩
  · by_cases hid0 : id0 = id
    · subst hid0; rw [find?_removeAll_same] at hx'; cases hx'
    · rw [find?_removeAll_other hid0] at hx'
      exact Or.inl ⟨x', hx', hdue, rfl⟩

theorem normal_retry_points_run (l : Limits) :
    ∀ evs t, NormalRetryPoints t → NormalRetryPoints (runOf stepTable l t evs)
  | [], _, h => h
  | e :: es, t, h => normal_retry_points_run l es _ (normal_retry_points_step l t e h)

/-- A held normal entry in any prefix of a run from the empty table has no retry point. -/
theorem normal_retry_point_at (l : Limits) (evs : List TableEvent) (k : Nat) (id : ID)
    (x : Entry) (hx : find? id (stateAt stepTable l evs k).entries = some x)
    (hn : ¬ WorkOnlyKind id.kind) : x.retryPoint = 0 := by
  have h := normal_retry_points_run l (evs.take k) Table.empty (by simp [NormalRetryPoints, Table.empty])
  have hn' : id.kind ≠ TechnicalReadBound := hn
  exact h x (find?_mem hx) (by simpa only [find?_id hx] using hn')

/-- An entry whose work point came had a point event of its work point at or after that point. -/
theorem workDue_from_point (l : Limits) (evs : List TableEvent) (id : ID) (hn : ¬ WorkOnlyKind id.kind) :
    ∀ k x, find? id (stateAt stepTable l evs k).entries = some x → x.workDue = true →
      ∃ i ep, i < k ∧ evs[i]? = some ep ∧ ep.kind = "point" ∧ ep.ref = id ∧ ep.point = pointWork ∧
        x.workPoint ≤ ep.at_
  | 0, x, hx, _ => by simp [stateAt, runOf, Table.empty, find?] at hx
  | k + 1, x, hx, hdue => by
    cases hk : evs[k]? with
    | none =>
      rw [stateAt_none _ _ _ _ hk] at hx
      obtain ⟨i, ep, hi, h⟩ := workDue_from_point l evs id hn k x hx hdue
      exact ⟨i, ep, by omega, h⟩
    | some e =>
      rw [stateAt_succ _ _ _ _ e hk] at hx
      have hr := normal_retry_points_run l (evs.take k) Table.empty (by simp [NormalRetryPoints, Table.empty])
      rcases workDue_step l _ e id x hn hr hx hdue with ⟨x0, hx0, hdue0, hfix⟩ | ⟨hkind, href, hp, hat⟩
      · obtain ⟨i, ep, hi, hep, hk1, hr, hp1, hat1⟩ := workDue_from_point l evs id hn k x0 hx0 hdue0
        have hwp : x0.workPoint = x.workPoint := congrArg (fun f => f.2.2.2.1) hfix
        exact ⟨i, ep, by omega, hep, hk1, hr, hp1, hwp ▸ hat1⟩
      · exact ⟨k, e, by omega, hk, hkind, href, hp, hat⟩

/-- A Close of an entry, or a withdrawing Moot of it, leaves it gone. -/
theorem close_or_moot_gone (l : Limits) (t : Table) (e : TableEvent) (id : ID) (y : Entry)
    (hinv : Inv t)
    (he : (e.kind = "close" ∧ closeID e.close = id ∧ validOutcome id.kind e.close.outcome = true) ∨
      (e.kind = "moot" ∧ mootID e.moot = id ∧ withdrawing e.moot.by_ = true))
    (hy : find? id t.entries = some y) : Gone (stepTable l t e).1 id := by
  have hs : stepTable l t e = prune t id := by
    rcases he with ⟨hk, rfl, hn⟩ | ⟨hk, rfl, hw⟩
    · have hn' : validOutcome e.close.kind e.close.outcome = true := by simpa [closeID] using hn
      simp [stepTable, hk, stepClose, hy, hn']
    · simp [stepTable, hk, stepMoot, hy, hw]
  obtain ⟨h, hh, hle⟩ := hinv.2 y (find?_mem hy)
  rw [find?_id hy] at hh hle
  rw [hs]
  exact ⟨by rw [prune_entries]; exact find?_removeAll_same _ _, h,
    by rw [prune_highest]; exact hh, hle⟩

theorem owner_told_at_check : OwnerToldAtCheck stepTable := by
  intro l evs k a ha hk
  unfold effectsAt at ha
  split at ha
  · rename_i ek hek
    obtain ⟨hc, href, hn, x, hx, hdue⟩ := owner_notice_from_check l _ ek a ha hk
    refine ⟨ek, hek, hc, href, ⟨x, hx, workDue_from_point l evs a.ref hn k x hx hdue⟩, ?_⟩
    intro i ei hik hei hend
    have hclose : (ei.kind = "close" ∧ closeID ei.close = a.ref ∧
        validOutcome a.ref.kind ei.close.outcome = true) ∨
        (ei.kind = "moot" ∧ mootID ei.moot = a.ref ∧ withdrawing ei.moot.by_ = true) := by
      rcases hend with ⟨hk', hc, ho⟩ | ⟨hk', hm, hw⟩
      · exact Or.inl ⟨hk', hc, r7Outcome_valid ho⟩
      · exact Or.inr ⟨hk', hm, (withdrawing_iff_leaf _).mpr hw⟩
    cases hy : find? a.ref (stateAt stepTable l evs i).entries with
    | none => rfl
    | some y =>
      exfalso
      have hg := close_or_moot_gone l _ ei a.ref y (inv_state l evs i) hclose hy
      rw [← stateAt_succ _ _ _ _ ei hei] at hg
      have hgk := gone_from l evs a.ref (i + 1) hg (k - (i + 1))
      rw [show i + 1 + (k - (i + 1)) = k by omega] at hgk
      rw [hgk.1] at hx
      cases hx
  · simp at ha

/-! ## effects_emitted -/

@[simp] theorem nextOutage_lastEffect (t : Table) : (nextOutage t).lastEffect = t.lastEffect := by
  unfold nextOutage; split <;> rfl

/-- Entry `x` carries the mark of act `k`: its work point came, its owner was told, its issue was
alerted, or it is in an outage item. -/
def ActDone (k : String) (x : Entry) : Prop :=
  (k = "work_point" ∧ x.workDue = true) ∨ (k = "owner_notice" ∧ x.ownerTold = true) ∨
    (k = "issue_alert" ∧ x.alerted = true) ∨ (k = "outage_join" ∧ x.outage ≠ 0)

/-- The effect a point event answers: an act on the entry it names, at or after the point, of an
entry not yet marked, which the step marks. -/
theorem stepPoint_effect (t : Table) (at_ : Time) (r : ID) (p : String) :
    ∀ a ∈ (stepPoint t at_ r p).2, a.ref = r ∧ ∃ x x', find? r t.entries = some x ∧
      find? r (stepPoint t at_ r p).1.entries = some x' ∧ ActDone a.kind x' ∧
      ((a.kind = "work_point" ∧ p = pointWork ∧ x.workDue = false ∧ x.deliveryPoint ≤ at_) ∨
        (a.kind = "issue_alert" ∧ p = pointAlert ∧ x.alerted = false ∧
          x.alertPoint ≤ at_ ∧ a.to = "") ∨
        (a.kind = "outage_join" ∧ p = pointOutage ∧ x.outage = 0 ∧ x.outagePoint ≤ at_ ∧
          a.item ≠ 0 ∧ a.item = (stepPoint t at_ r p).1.outage)) := by
  unfold stepPoint
  split
  · rename_i x hx
    have hxid := find?_id hx
    split
    · simp
    · split
      · rename_i h
        intro a ha
        simp only [emit, List.nil_append, List.mem_singleton] at ha
        subst ha
        exact ⟨rfl, x, { x with workDue := true }, hx,
          find?_put_same (x' := { x with workDue := true }) hxid hx, Or.inl ⟨rfl, rfl⟩,
          Or.inl ⟨rfl, h.1, h.2.2, h.2.1⟩⟩
      · split
        · rename_i h
          intro a ha
          simp only [emit, List.nil_append, List.mem_singleton] at ha
          subst ha
          exact ⟨rfl, x, { x with alerted := true }, hx,
            find?_put_same (x' := { x with alerted := true }) hxid hx,
            Or.inr (Or.inr (Or.inl ⟨rfl, rfl⟩)), Or.inr (Or.inl ⟨rfl, h.1, h.2.2, h.2.1, rfl⟩)⟩
        · split
          · rename_i h
            intro a ha
            simp only [emit, List.nil_append, List.mem_singleton] at ha
            subst ha
            have hx2 : find? r (nextOutage t).entries = some x := by rw [nextOutage_entries]; exact hx
            exact ⟨rfl, x, { x with outage := (nextOutage t).outage }, hx,
              find?_put_same (x' := { x with outage := (nextOutage t).outage }) hxid hx2,
              Or.inr (Or.inr (Or.inr ⟨rfl, nextOutage_ne_zero t⟩)),
              Or.inr (Or.inr ⟨rfl, h.1, h.2.2, h.2.1, nextOutage_ne_zero t, rfl⟩)⟩
          · simp
  · simp

/-- The effect an owner check answers: the owner notice of an entry whose work point came and whose
owner was not told, to its owner, which the step marks told. -/
theorem stepOwnerCheck_effect (t : Table) (r : ID) :
    ∀ a ∈ (stepOwnerCheck t r).2, a.kind = "owner_notice" ∧ a.ref = r ∧ ∃ x x',
      find? r t.entries = some x ∧ find? r (stepOwnerCheck t r).1.entries = some x' ∧
      ActDone a.kind x' ∧ x.workDue = true ∧ x.ownerTold = false ∧ a.to = x.owner := by
  unfold stepOwnerCheck
  split
  · simp
  · split
    · rename_i x hx
      split
      · rename_i h
        intro a ha
        simp only [emit, List.nil_append, List.mem_singleton] at ha
        subst ha
        exact ⟨rfl, rfl, x, { x with ownerTold := true }, hx,
          find?_put_same (x' := { x with ownerTold := true }) (find?_id hx : x.id = r) hx,
          Or.inr (Or.inl ⟨rfl, rfl⟩), h.1, h.2, rfl⟩
      · simp
    · simp

/-- The only-if direction: each effect of a step is one its rules give. -/
theorem effect_justified (l : Limits) (t : Table) (e : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t e).2) : EffectJustified l t (stepTable l t e).1 e a := by
  unfold EffectJustified
  rcases step_cases l t e with h | ⟨hk, h⟩ | ⟨id, _, _, _, h⟩ | ⟨id, hn, he, h⟩ | ⟨hk, h⟩ |
      ⟨hk, h⟩ | ⟨hk, hw, h⟩ | ⟨hk, hv, h⟩ | ⟨hk, h⟩ <;>
    rw [h] at ha ⊢
  · simp at ha
  · rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨habove, hinv, h'⟩ |
        ⟨habove, hvalid, -, -, -, heff⟩
    · rw [h'] at ha; simp at ha
    · rw [h'] at ha
      simp only [emit, List.nil_append, List.mem_singleton] at ha
      subst ha
      exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨rfl, hk, habove, hinv, rfl⟩))))))
    · rw [heff] at ha
      by_cases hn : WorkOnlyKind e.open_.kind
      · simp [hn] at ha
        subst a
        exact .inl ⟨rfl, hk, habove, hvalid, rfl⟩
      · simp [hn] at ha
        rcases ha with rfl | rfl | rfl <;> exact .inl ⟨rfl, hk, habove, hvalid, rfl⟩
  · obtain ⟨hi, h0, ho, hany⟩ := prune_end t id a ha
    refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨prune_effects t id a ha, hi,
      by rw [hi]; exact h0, by rw [ho, hi]; exact fun h' => h0 h'.symm, ?_⟩)))))
    rw [prune_entries, hi]
    exact anyIn_false hany
  · rcases stepUnheld_cases t id with ⟨_, h'⟩ | ⟨habove, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      subst ha
      refine .inr <| .inr <| .inr <| .inr <| .inr <| .inr <| .inr <| .inr <| .inr <| .inl
        ⟨rfl, ?_, hn, habove⟩
      rcases he with ⟨hk, hc, hv⟩ | ⟨hk, hm, hw⟩
      · have hkind : e.close.kind = id.kind := congrArg ID.kind hc
        exact Or.inl ⟨hk, hc.symm, (validOutcome_iff_r7 _ _).mp (by rw [hkind]; exact hv)⟩
      · exact Or.inr ⟨hk, hm.symm, (withdrawing_iff_leaf _).mp hw⟩
  · obtain ⟨href, x, -, hx, -, -, hc⟩ := stepPoint_effect t e.at_ e.ref e.point a ha
    rcases hc with ⟨hak, hp, h1, h2⟩ | ⟨hak, hp, h1, h2, hto⟩ | ⟨hak, hp, h1, h2, h3, h4⟩
    · exact Or.inr (Or.inl ⟨hak, hk, hp, href, x, hx, h1, h2⟩)
    · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hak, hk, hp, href, hto, x, hx, h1, h2⟩)))
    · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hak, hk, hp, href, h3, h4, x, hx, h1, h2⟩))))
  · obtain ⟨hak, href, x, -, hx, -, -, h1, h2, h3⟩ := stepOwnerCheck_effect t e.ref a ha
    exact Or.inr (Or.inr (Or.inl ⟨hak, hk, href, x, hx, h1, h2, h3⟩))
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    subst ha
    refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
      ⟨rfl, hk, fun hl => ?_, rfl⟩))))))))
    rw [(withdrawing_iff_leaf _).mpr hl] at hw
    cases hw
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    subst ha
    refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
      ⟨rfl, hk, fun ho => ?_, rfl⟩)))))))
    rw [r7Outcome_valid ho] at hv
    cases hv
  · rcases stepRetryWork_cases t e.at_ e.ref with h' | ⟨x, hx, hdue, hn, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp [emit] at ha
      subst a
      exact .inr <| .inr <| .inr <| .inr <| .inr <| .inr <| .inr <| .inr <| .inr <| .inr
        ⟨rfl, hk, rfl, hn, rfl, rfl, x, hx, hdue⟩

/-- A step answers at most one effect, or only the requests for an Open's points. -/
theorem effects_one_or_asks (l : Limits) (t : Table) (e : TableEvent) :
    (stepTable l t e).2.length ≤ 1 ∨ ∀ a ∈ (stepTable l t e).2, a.kind = "ask_point" := by
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id, _, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ | ⟨_, h⟩ <;>
    rw [h]
  · simp
  · rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, -, -, -, heff⟩
    · rw [h']; simp
    · rw [h']; simp [emit]
    · rw [heff]
      right
      intro a ha
      by_cases hn : WorkOnlyKind e.open_.kind
      · simp [hn] at ha
        simp [ha]
      · simp [hn] at ha
        rcases ha with rfl | rfl | rfl <;> rfl
  · left
    unfold prune
    dsimp only
    split <;> simp [emit]
  · rcases stepUnheld_cases t id with ⟨_, h'⟩ | ⟨_, h'⟩ <;> rw [h'] <;> simp [emit]
  · left
    unfold stepPoint
    split
    · split
      · simp
      · split
        · simp [emit]
        · split
          · simp [emit]
          · split <;> simp [emit]
    · simp
  · rcases stepOwnerCheck_shape t e.ref with h' | ⟨x, _, _, h'⟩ <;> rw [h'] <;> simp [emit]
  · simp [emit]
  · simp [emit]
  · rcases stepRetryWork_cases t e.at_ e.ref with h' | ⟨_, _, _, _, h'⟩ <;> rw [h'] <;> simp [emit]

theorem act_count (l : Limits) (t : Table) (e : TableEvent) (k : String) (hk : ActKind k) :
    (stepTable l t e).2.countP (fun a => a.kind == k) ≤ 1 := by
  rcases effects_one_or_asks l t e with h | h
  · exact Nat.le_trans (List.countP_le_length) h
  · rw [List.countP_eq_zero.mpr]
    · exact Nat.zero_le 1
    · intro a ha
      rw [h a ha]
      rcases hk with rfl | rfl | rfl | rfl <;> decide

/-- An act answers an entry not yet marked by it, and marks it. -/
theorem act_step (l : Limits) (t : Table) (e : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t e).2) (hk : ActKind a.kind) :
    ∃ x x', find? a.ref t.entries = some x ∧ find? a.ref (stepTable l t e).1.entries = some x' ∧
      ¬ ActDone a.kind x ∧ ActDone a.kind x' := by
  have notDone : ∀ x : Entry, ((a.kind = "work_point" ∧ x.workDue = false) ∨
      (a.kind = "owner_notice" ∧ x.ownerTold = false) ∨
      (a.kind = "issue_alert" ∧ x.alerted = false) ∨
      (a.kind = "outage_join" ∧ x.outage = 0)) → ¬ ActDone a.kind x := by
    intro x hx hd
    unfold ActDone at hd
    rcases hx with ⟨hak, hf⟩ | ⟨hak, hf⟩ | ⟨hak, hf⟩ | ⟨hak, hf⟩ <;> rw [hak] at hd <;>
      simp_all
  rcases effect_justified l t e a ha with ⟨hak, -⟩ | ⟨hak, hek, -, href, -⟩ | ⟨hak, hek, href, -⟩ |
      ⟨hak, hek, -, href, -⟩ | ⟨hak, hek, -, href, -⟩ | ⟨hak, -⟩ | ⟨hak, -⟩ | ⟨hak, -⟩ |
      ⟨hak, -⟩ | ⟨hak, -⟩ | ⟨hak, -⟩
  · rw [hak] at hk; simp [ActKind] at hk
  all_goals first
    | (rw [hak] at hk; simp [ActKind] at hk; done)
    | skip
  · rw [stepTable_point l t e hek] at ha ⊢
    obtain ⟨-, x, x', hx, hx', hd, hc⟩ := stepPoint_effect t e.at_ e.ref e.point a ha
    rw [href]
    refine ⟨x, x', hx, hx', notDone x ?_, hd⟩
    rcases hc with ⟨h1, -, h2, -⟩ | ⟨h1, -, h2, -⟩ | ⟨h1, -, h2, -⟩
    · exact Or.inl ⟨h1, h2⟩
    · exact Or.inr (Or.inr (Or.inl ⟨h1, h2⟩))
    · exact Or.inr (Or.inr (Or.inr ⟨h1, h2⟩))
  · have hs : stepTable l t e = stepOwnerCheck t e.ref := by simp [stepTable, hek]
    rw [hs] at ha ⊢
    obtain ⟨-, -, x, x', hx, hx', hd, -, h2, -⟩ := stepOwnerCheck_effect t e.ref a ha
    rw [href]
    exact ⟨x, x', hx, hx', notDone x (Or.inr (Or.inl ⟨hak, h2⟩)), hd⟩
  · rw [stepTable_point l t e hek] at ha ⊢
    obtain ⟨-, x, x', hx, hx', hd, hc⟩ := stepPoint_effect t e.at_ e.ref e.point a ha
    rw [href]
    refine ⟨x, x', hx, hx', notDone x ?_, hd⟩
    rcases hc with ⟨h1, -, h2, -⟩ | ⟨h1, -, h2, -⟩ | ⟨h1, -, h2, -⟩
    · exact Or.inl ⟨h1, h2⟩
    · exact Or.inr (Or.inr (Or.inl ⟨h1, h2⟩))
    · exact Or.inr (Or.inr (Or.inr ⟨h1, h2⟩))
  · rw [stepTable_point l t e hek] at ha ⊢
    obtain ⟨-, x, x', hx, hx', hd, hc⟩ := stepPoint_effect t e.at_ e.ref e.point a ha
    rw [href]
    refine ⟨x, x', hx, hx', notDone x ?_, hd⟩
    rcases hc with ⟨h1, -, h2, -⟩ | ⟨h1, -, h2, -⟩ | ⟨h1, -, h2, -⟩
    · exact Or.inl ⟨h1, h2⟩
    · exact Or.inr (Or.inr (Or.inl ⟨h1, h2⟩))
    · exact Or.inr (Or.inr (Or.inr ⟨h1, h2⟩))

/-- What one step makes of an entry that stays: itself, or itself marked by one act. -/
theorem entry_step_cases (l : Limits) (t : Table) (e : TableEvent) (id : ID) (x x' : Entry)
    (hx : find? id t.entries = some x) (hx' : find? id (stepTable l t e).1.entries = some x') :
    x' = x ∨ x' = { x with workDue := true } ∨ x' = { x with alerted := true } ∨
      (x.outage = 0 ∧ x' = { x with outage := (nextOutage t).outage }) ∨
      x' = { x with ownerTold := true } ∨
      (WorkOnlyKind id.kind ∧ x' = { x with workDue := false, retryPoint := e.at_ + 60000 }) := by
  have same : ∀ es : List Entry, find? id es = find? id t.entries → find? id es = some x' →
      x' = x := by
    intro es hes h
    rw [hes, hx] at h
    cases h
    rfl
  have put_case : ∀ (r : ID) (z z' : Entry), find? r t.entries = some z → z'.id = r →
      find? id (put r z' t.entries) = some x' → x' = x ∨ (z = x ∧ x' = z') := by
    intro r z z' hz hid h
    by_cases hr : r = id
    · subst hr
      rw [find?_put_same hid hz] at h
      cases h
      rw [hz] at hx
      cases hx
      exact Or.inr ⟨rfl, rfl⟩
    · rw [find?_put_other hid hr] at h
      exact Or.inl (same _ rfl h)
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id0, _, _, _, h⟩ | ⟨id0, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ | ⟨_, h⟩ <;>
    rw [h] at hx'
  · exact Or.inl (same _ rfl hx')
  · rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, hent, _⟩
    · rw [h'] at hx'; exact Or.inl (same _ rfl hx')
    · rw [h'] at hx'; exact Or.inl (same _ rfl hx')
    · rw [hent] at hx'
      exact Or.inl (same _ ((find?_append_some _ hx).trans hx.symm) hx')
  · rw [prune_entries] at hx'
    by_cases hid : id0 = id
    · subst hid
      rw [find?_removeAll_same] at hx'
      cases hx'
    · exact Or.inl (same _ (find?_removeAll_other hid _) hx')
  · rw [(stepUnheld_fst t id0).1] at hx'
    exact Or.inl (same _ rfl hx')
  · rcases stepPoint_cases t e.at_ e.ref e.point with h' | ⟨z, hz, h'⟩ | ⟨z, hz, h'⟩ |
        ⟨z, hz, hz0, h', -⟩
    · rw [h'] at hx'; exact Or.inl (same _ rfl hx')
    · have hzid : z.id = e.ref := find?_id hz
      rw [h'] at hx'
      rcases put_case _ z { z with workDue := true } hz hzid hx' with h1 | ⟨rfl, h1⟩
      · exact Or.inl h1
      · exact Or.inr (Or.inl h1)
    · have hzid : z.id = e.ref := find?_id hz
      rw [h'] at hx'
      rcases put_case _ z { z with alerted := true } hz hzid hx' with h1 | ⟨rfl, h1⟩
      · exact Or.inl h1
      · exact Or.inr (Or.inr (Or.inl h1))
    · have hzid : z.id = e.ref := find?_id hz
      rw [h'] at hx'
      rcases put_case _ z { z with outage := (nextOutage t).outage } hz hzid hx' with h1 | ⟨rfl, h1⟩
      · exact Or.inl h1
      · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hz0, h1⟩)))
  · rcases stepOwnerCheck_shape t e.ref with h' | ⟨z, hz, _, h'⟩ <;> rw [h'] at hx'
    · exact Or.inl (same _ rfl hx')
    · have hzid : z.id = e.ref := find?_id hz
      simp only [emit_entries] at hx'
      rcases put_case _ z { z with ownerTold := true } hz hzid hx' with h1 | ⟨rfl, h1⟩
      · exact Or.inl h1
      · exact .inr <| .inr <| .inr <| .inr <| .inl h1
  · exact Or.inl (same _ rfl hx')
  · exact Or.inl (same _ rfl hx')
  · rcases stepRetryWork_cases t e.at_ e.ref with h' | ⟨z, hz, _, ht, h'⟩ <;> rw [h'] at hx'
    · exact .inl (same _ rfl hx')
    · by_cases hr : e.ref = id
      · rw [hr] at hz ht hx'
        rcases put_case id z { z with workDue := false, retryPoint := e.at_ + 60000 }
          hz (find?_id (x := z) hz) hx' with h1 | ⟨rfl, h1⟩
        · exact .inl h1
        · exact .inr <| .inr <| .inr <| .inr <| .inr ⟨ht, h1⟩
      · have key : ({ z with workDue := false, retryPoint := e.at_ + 60000 } : Entry).id = e.ref :=
          find?_id (x := z) hz
        exact .inl (same _ (find?_put_other key hr) hx')

/-- No step takes an act's mark off an entry that stays. -/
theorem actDone_step (l : Limits) (t : Table) (e : TableEvent) (id : ID) (k : String) (x x' : Entry)
    (hx : find? id t.entries = some x) (hx' : find? id (stepTable l t e).1.entries = some x')
    (hn : k = "work_point" → ¬ WorkOnlyKind id.kind) (hd : ActDone k x) : ActDone k x' := by
  have hmono : (k = "work_point" → x.workDue = true → x'.workDue = true) ∧
      (x.ownerTold = true → x'.ownerTold = true) ∧
      (x.alerted = true → x'.alerted = true) ∧ (x.outage ≠ 0 → x'.outage ≠ 0) := by
    rcases entry_step_cases l t e id x x' hx hx' with rfl | rfl | rfl | ⟨h0, rfl⟩ | rfl | ⟨htech, rfl⟩
    · exact ⟨fun _ h => h, fun h => h, fun h => h, fun h => h⟩
    · exact ⟨fun _ _ => rfl, fun h => h, fun h => h, fun h => h⟩
    · exact ⟨fun _ h => h, fun h => h, fun _ => rfl, fun h => h⟩
    · exact ⟨fun _ h => h, fun h => h, fun h => h, fun h => absurd h0 h⟩
    · exact ⟨fun _ h => h, fun _ => rfl, fun h => h, fun h => h⟩
    · exact ⟨fun hk _ => (hn hk htech).elim, fun h => h, fun h => h, fun h => h⟩
  rcases hd with ⟨hk, h⟩ | ⟨hk, h⟩ | ⟨hk, h⟩ | ⟨hk, h⟩
  · exact Or.inl ⟨hk, hmono.1 hk h⟩
  · exact Or.inr (Or.inl ⟨hk, hmono.2.1 h⟩)
  · exact Or.inr (Or.inr (Or.inl ⟨hk, hmono.2.2.1 h⟩))
  · exact Or.inr (Or.inr (Or.inr ⟨hk, hmono.2.2.2 h⟩))

/-- From the empty table, an entry marked by an act keeps the mark at every later state that
holds it. -/
theorem actDone_persist (l : Limits) (evs : List TableEvent) (id : ID) (k : String) (x : Entry)
    (m : Nat) (hx : find? id (stateAt stepTable l evs m).entries = some x)
    (hn : k = "work_point" → ¬ WorkOnlyKind id.kind) (hd : ActDone k x) :
    ∀ n y, find? id (stateAt stepTable l evs (m + n)).entries = some y → ActDone k y
  | 0, y, hy => by
    rw [Nat.add_zero, hx] at hy
    cases hy
    exact hd
  | n + 1, y, hy => by
    rw [← Nat.add_assoc] at hy
    cases hk : evs[m + n]? with
    | none =>
      rw [stateAt_none _ _ _ _ hk] at hy
      exact actDone_persist l evs id k x m hx hn hd n y hy
    | some e =>
      rw [stateAt_succ _ _ _ _ e hk] at hy
      cases hz : find? id (stateAt stepTable l evs (m + n)).entries with
      | some z => exact actDone_step l _ e id k z y hz hy hn (actDone_persist l evs id k x m hx hn hd n z hz)
      | none =>
        exfalso
        obtain ⟨-, -, habove, -⟩ := created_step l _ e id hz (by rw [hy]; simp)
        obtain ⟨h, hh, hle⟩ := (inv_state l evs m).2 x (find?_mem hx)
        rw [find?_id hx] at hh hle
        obtain ⟨h', hh', hle'⟩ := highest_from l evs m n _ _ _ hh
        simp only [above, hh', decide_eq_true_eq] at habove
        exact Int64.not_lt.mpr (Int64.le_trans hle hle') habove

/-- From the empty table, no two steps answer the same act of the same entry. -/
theorem act_once (l : Limits) (evs : List TableEvent) (i j : Nat) (a b : TableEffect)
    (hij : i < j) (ha : a ∈ effectsAt stepTable l evs i) (hb : b ∈ effectsAt stepTable l evs j)
    (hka : ActKind a.kind) (hn : a.kind = "work_point" → ¬ WorkOnlyKind a.ref.kind)
    (hkb : b.kind = a.kind) : b.ref ≠ a.ref := by
  intro href
  unfold effectsAt at ha hb
  split at ha
  · rename_i ei hei
    split at hb
    · rename_i ej hej
      obtain ⟨-, x', -, hx', -, hdone⟩ := act_step l _ ei a ha hka
      rw [← stateAt_succ _ _ _ _ ei hei] at hx'
      have hkb' : ActKind b.kind := by rw [hkb]; exact hka
      obtain ⟨z, -, hz, -, hnot, -⟩ := act_step l _ ej b hb hkb'
      rw [href] at hz
      rw [hkb] at hnot
      have hzj : find? a.ref (stateAt stepTable l evs (i + 1 + (j - (i + 1)))).entries = some z := by
        rw [show i + 1 + (j - (i + 1)) = j by omega]
        exact hz
      exact hnot (actDone_persist l evs a.ref a.kind x' (i + 1) hx' hn hdone (j - (i + 1)) z hzj)
    · simp at hb
  · simp at ha

theorem effects_emitted : EffectsEmitted stepTable := by
  refine ⟨?_, ?_, ?_, ?_, effect_justified, act_count, act_once⟩
  · intro l t e x hk hp hx _ hretry hdue hat
    rw [stepTable_point l t e hk, hp]
    simp [stepPoint, hx, hdue, hat, emit, Entry.deliveryPoint, hretry]
  · intro l t e x hk hx hn hdue htold
    have hnr : e.ref.kind ≠ TechnicalReadBound := hn
    have hs : stepTable l t e = stepOwnerCheck t e.ref := by simp [stepTable, hk]
    rw [hs]
    simp [stepOwnerCheck, hx, hnr, hdue, htold, emit]
  · intro l t e x hk hp hx hn hct hat
    have hnr : e.ref.kind ≠ TechnicalReadBound := hn
    have hw : ¬ pointAlert = pointWork := by decide
    rw [stepTable_point l t e hk, hp]
    simp [stepPoint, hx, hw, hnr, hct, hat, emit]
  · intro l t e x hk hp hx hn h0 hat
    rw [stepTable_point l t e hk, hp, stepPoint_join t e.at_ e.ref x hx hn hat h0]
    exact ⟨_, nextOutage_ne_zero t, rfl, by simp [emit]⟩

/-- In a run from the empty table, a normal entry acts at its original work point. -/
theorem normal_work_point_effect_at (l : Limits) (evs : List TableEvent) (k : Nat)
    (e : TableEvent) (x : Entry) (hk : e.kind = "point") (hp : e.point = pointWork)
    (hx : find? e.ref (stateAt stepTable l evs k).entries = some x)
    (hn : ¬ WorkOnlyKind e.ref.kind) (hdue : x.workDue = false) (hat : x.workPoint ≤ e.at_) :
    (stepTable l (stateAt stepTable l evs k) e).2 =
      [{ id := (stateAt stepTable l evs k).lastEffect + 1, kind := "work_point", ref := e.ref }] :=
  effects_emitted.1 l _ e x hk hp hx hn (normal_retry_point_at l evs k e.ref x hx hn) hdue hat

/-- In a run from the empty table, a normal work effect cannot precede its original point. -/
theorem normal_work_point_effect_from_point_at (l : Limits) (evs : List TableEvent) (k : Nat)
    (e : TableEvent) (a : TableEffect) (ha : a ∈ (stepTable l (stateAt stepTable l evs k) e).2)
    (hak : a.kind = "work_point") (hn : ¬ WorkOnlyKind a.ref.kind) :
    e.kind = "point" ∧ e.point = pointWork ∧ a.ref = e.ref ∧
    ∃ x, find? e.ref (stateAt stepTable l evs k).entries = some x ∧
      x.workDue = false ∧ x.workPoint ≤ e.at_ := by
  have hj := effect_justified l _ e a ha
  unfold EffectJustified at hj
  rcases hj with ⟨h, -⟩ | ⟨-, hek, hep, href, x, hx, hdue, hat⟩ | ⟨h, -⟩ | ⟨h, -⟩ |
      ⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩
  all_goals try (rw [hak] at h; exact absurd h (by decide))
  have hretry := normal_retry_point_at l evs k e.ref x hx (by simpa only [href] using hn)
  exact ⟨hek, hep, href, x, hx, hdue, by simpa [Entry.deliveryPoint, hretry] using hat⟩

/-! ## alert_once -/

/-- What a point event does to the alert marks: nothing, a change of one entry that keeps its
mark, or the alert of one entry, which marks it and is the step's one effect. -/
theorem stepPoint_marks (t : Table) (at_ : Time) (r : ID) (p : String) :
    stepPoint t at_ r p = (t, []) ∨
    (∃ z z', find? r t.entries = some z ∧ z'.id = r ∧ z'.alerted = z.alerted ∧
      (stepPoint t at_ r p).1.entries = put r z' t.entries) ∨
    (∃ z, find? r t.entries = some z ∧
      (stepPoint t at_ r p).1.entries = put r { z with alerted := true } t.entries ∧
      (stepPoint t at_ r p).2 = [{ id := t.lastEffect + 1, kind := "issue_alert", ref := r }]) := by
  unfold stepPoint
  split
  · rename_i z hz
    have hzid := find?_id hz
    split
    · exact Or.inl rfl
    · split
      · exact Or.inr (Or.inl ⟨z, { z with workDue := true }, hz, hzid, rfl, rfl⟩)
      · split
        · exact Or.inr (Or.inr ⟨z, hz, rfl, rfl⟩)
        · split
          · exact Or.inr (Or.inl ⟨z, { z with outage := (nextOutage t).outage }, hz, hzid, rfl,
              by simp⟩)
          · exact Or.inl rfl
  · exact Or.inl rfl

/-- An entry alerted after a step was alerted before it, or the step answers its alert. -/
theorem alerted_step (l : Limits) (t : Table) (e : TableEvent) (id : ID) (x' : Entry)
    (hx' : find? id (stepTable l t e).1.entries = some x') (ha : x'.alerted = true) :
    (∃ x, find? id t.entries = some x ∧ x.alerted = true) ∨
      ∃ a ∈ (stepTable l t e).2, a.kind = "issue_alert" ∧ a.ref = id := by
  have same : find? id t.entries = some x' → ∃ x, find? id t.entries = some x ∧ x.alerted = true :=
    fun h => ⟨x', h, ha⟩
  have viaPut : ∀ (r : ID) (z z' : Entry), find? r t.entries = some z → z'.id = r →
      z'.alerted = z.alerted → find? id (put r z' t.entries) = some x' →
      ∃ x, find? id t.entries = some x ∧ x.alerted = true := by
    intro r z z' hz hid hal h
    by_cases hr : r = id
    · subst hr
      rw [find?_put_same hid hz] at h
      cases h
      exact ⟨z, hz, hal ▸ ha⟩
    · rw [find?_put_other hid hr] at h
      exact same h
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id0, _, _, _, h⟩ | ⟨id0, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ | ⟨_, h⟩ <;> rw [h] at hx' ⊢
  · exact Or.inl (same hx')
  · rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, hent, _⟩
    · rw [h'] at hx'; exact Or.inl (same hx')
    · rw [h'] at hx'; exact Or.inl (same hx')
    · rw [hent] at hx'
      rcases find?_append_cases _ hx' with h1 | rfl
      · exact Or.inl (same h1)
      · simp [newEntry] at ha
  · rw [prune_entries] at hx'
    by_cases hid : id0 = id
    · subst hid; rw [find?_removeAll_same] at hx'; cases hx'
    · rw [find?_removeAll_other hid] at hx'; exact Or.inl (same hx')
  · rw [(stepUnheld_fst t id0).1] at hx'; exact Or.inl (same hx')
  · rcases stepPoint_marks t e.at_ e.ref e.point with h' | ⟨z, z', hz, hid, hal, h'⟩ |
        ⟨z, hz, h', heff⟩
    · rw [h'] at hx'; exact Or.inl (same hx')
    · rw [h'] at hx'; exact Or.inl (viaPut _ z z' hz hid hal hx')
    · have hzid : z.id = e.ref := find?_id hz
      by_cases hr : e.ref = id
      · rw [heff]; exact Or.inr ⟨_, List.mem_singleton_self _, rfl, hr⟩
      · rw [h', find?_put_other (x' := { z with alerted := true }) hzid hr] at hx'
        exact Or.inl (same hx')
  · rcases stepOwnerCheck_shape t e.ref with h' | ⟨z, hz, _, h'⟩ <;> rw [h'] at hx'
    · exact Or.inl (same hx')
    · have hzid : z.id = e.ref := find?_id hz
      simp only [emit_entries] at hx'
      exact Or.inl (viaPut _ z { z with ownerTold := true } hz hzid rfl hx')
  · simp only [emit_entries] at hx'; exact Or.inl (same hx')
  · simp only [emit_entries] at hx'; exact Or.inl (same hx')
  · rcases stepRetryWork_cases t e.at_ e.ref with h' | ⟨z, hz, _, _, h'⟩ <;> rw [h'] at hx'
    · exact .inl (same hx')
    · exact .inl (viaPut _ z { z with workDue := false, retryPoint := e.at_ + 60000 }
        hz (find?_id (x := z) hz) rfl hx')

/-- From the empty table, an entry alerted at a state had its alert answered by an earlier step. -/
theorem alerted_from (l : Limits) (evs : List TableEvent) (id : ID) :
    ∀ k x, find? id (stateAt stepTable l evs k).entries = some x → x.alerted = true →
      ∃ i, i < k ∧ ∃ a ∈ effectsAt stepTable l evs i, a.kind = "issue_alert" ∧ a.ref = id
  | 0, x, hx, _ => by simp [stateAt, runOf, Table.empty, find?] at hx
  | k + 1, x, hx, ha => by
    cases hk : evs[k]? with
    | none =>
      rw [stateAt_none _ _ _ _ hk] at hx
      obtain ⟨i, hi, h⟩ := alerted_from l evs id k x hx ha
      exact ⟨i, by omega, h⟩
    | some e =>
      rw [stateAt_succ _ _ _ _ e hk] at hx
      rcases alerted_step l _ e id x hx ha with ⟨x0, hx0, ha0⟩ | ⟨a, hmem, hak, har⟩
      · obtain ⟨i, hi, h⟩ := alerted_from l evs id k x0 hx0 ha0
        exact ⟨i, by omega, h⟩
      · exact ⟨k, by omega, a, by simp only [effectsAt, hk]; exact hmem, hak, har⟩

theorem alertsOf_le (id : ID) (effs : List TableEffect) :
    alertsOf id effs ≤ effs.countP (fun a => a.kind == "issue_alert") := by
  unfold alertsOf
  apply List.countP_mono_left
  intro a _ h
  simp only [Bool.and_eq_true] at h
  exact h.1

theorem alertsOf_pos {id : ID} {effs : List TableEffect} {a : TableEffect} (ha : a ∈ effs)
    (hk : a.kind = "issue_alert") (hr : a.ref = id) : 0 < alertsOf id effs := by
  unfold alertsOf
  exact List.countP_pos_iff.mpr ⟨a, ha, by simp [hk, hr]⟩

theorem alertsOf_zero {id : ID} {effs : List TableEffect}
    (h : ∀ a ∈ effs, a.kind = "issue_alert" → a.ref ≠ id) : alertsOf id effs = 0 := by
  unfold alertsOf
  apply List.countP_eq_zero.mpr
  intro a ha hp
  simp only [Bool.and_eq_true, beq_iff_eq] at hp
  exact h a ha hp.1 hp.2

/-- A step answers at most one alert of an entry. -/
theorem alertsOf_effectsAt_le (l : Limits) (evs : List TableEvent) (k : Nat) (id : ID) :
    alertsOf id (effectsAt stepTable l evs k) ≤ 1 := by
  unfold effectsAt
  split
  · exact Nat.le_trans (alertsOf_le _ _) (act_count l _ _ "issue_alert" (by decide))
  · simp [alertsOf]

theorem alert_once : AlertOnce stepTable := by
  refine ⟨?_, ?_, ?_⟩
  · intro l t e a ha
    have hj := effect_justified l t e a ha
    unfold EffectJustified at hj
    rcases hj with ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ |
        ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ <;>
      rw [hk] <;> decide
  · intro l t e a ha hk
    have hj := effect_justified l t e a ha
    unfold EffectJustified at hj
    rcases hj with ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨-, hek, hp, href, hto, x, hx, hal, hat⟩ |
        ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨h1, -⟩
    · rw [hk] at h1; exact absurd h1 (by decide)
    · rw [hk] at h1; exact absurd h1 (by decide)
    · rw [hk] at h1; exact absurd h1 (by decide)
    · exact ⟨hto, hek, hp, href, x, hx, hat, hal⟩
    all_goals (rw [hk] at h1; exact absurd h1 (by decide))
  · intro l evs i ev x hev hk hp hx hn hat
    have hex : ∃ k, k ≤ i ∧ ∃ a ∈ effectsAt stepTable l evs k,
        a.kind = "issue_alert" ∧ a.ref = ev.ref := by
      cases hal : x.alerted with
      | false =>
        have hs := effects_emitted.2.2.1 l _ ev x hk hp hx hn hal hat
        let a : TableEffect :=
          { id := (stateAt stepTable l evs i).lastEffect + 1, kind := "issue_alert", ref := ev.ref }
        have hmem : a ∈ effectsAt stepTable l evs i := by
          simp only [effectsAt, hev, hs, List.mem_singleton, a]
        exact ⟨i, Nat.le_refl _, a, hmem, rfl, rfl⟩
      | true =>
        obtain ⟨k, hki, h⟩ := alerted_from l evs ev.ref i x hx hal
        exact ⟨k, Nat.le_of_lt hki, h⟩
    obtain ⟨k, hki, a, ha, hak, har⟩ := hex
    refine ⟨k, hki, Nat.le_antisymm (alertsOf_effectsAt_le l evs k ev.ref)
      (alertsOf_pos ha hak har), ?_⟩
    intro k' hk'
    apply alertsOf_zero
    intro b hb hbk hbr
    rcases Nat.lt_or_gt_of_ne hk' with hlt | hgt
    · exact act_once l evs k' k b a hlt hb ha (by rw [hbk]; decide) (fun h => by rw [hbk] at h; contradiction)
        (by rw [hak, hbk])
        (by rw [har, hbr])
    · exact act_once l evs k k' a b hgt ha hb (by rw [hak]; decide) (fun h => by rw [hak] at h; contradiction)
        (by rw [hbk, hak])
        (by rw [hbr, har])

theorem notice_discharge : NoticeDischarge stepTable := by
  intro l t e id x hn hx hgone
  rcases kept_step l t e id x hx with ⟨x', hx', _, _, _⟩ | ⟨_, hp⟩
  · rw [hgone] at hx'
    cases hx'
  · have hid := find?_id hx
    rcases hp with ⟨_, _, hvalid⟩ | ⟨hk, hm, hw⟩
    · rw [hid, hn] at hvalid
      simp [validOutcome, TechnicalReadBound] at hvalid
    · exact ⟨hk, by simpa [hid] using hm, (withdrawing_iff_leaf _).mp hw⟩

/-- info: 'Daemon.notice_discharge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms notice_discharge

/-! ## The axioms check: `lake build` fails when a theorem rests on any other axiom -/

/-- info: 'Daemon.obligation_created' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms obligation_created
/-- info: 'Daemon.obligation_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms obligation_kept
/-- info: 'Daemon.outage_item_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms outage_item_holds
/-- info: 'Daemon.deadline_met' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms deadline_met
/--
info: 'Daemon.deadline_met_int64' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms deadline_met_int64
/-- info: 'Daemon.owner_told_at_check' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owner_told_at_check

/-- info: 'Daemon.effects_emitted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms effects_emitted
/-- info: 'Daemon.alert_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms alert_once

/-- info: 'Daemon.step_cases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_cases
/-- info: 'Daemon.permitted_prunes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms permitted_prunes
/-- info: 'Daemon.untaken_keeps' depends on axioms: [propext] -/
#guard_msgs in #print axioms untaken_keeps
/-- info: 'Daemon.ruleEnd_permitted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ruleEnd_permitted
/-- info: 'Daemon.permitted_ruleEnd' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms permitted_ruleEnd

end Daemon
