import Cores.Daemon.TableSpec

/-!
The proofs of the obligation table's theorems (`Cores.Daemon.TableSpec`) for its copy `stepTable`,
for every `Limits`, on Lean's standard axioms only.

The table is one issue's, beside the project's outage row. The statements of one step and of an
issue's run (each event beside any outage row) are proved from what one step does; those of a
project's run (`ProjectOutageHolds`, the fourth clause of `AlertOnce`, `ProjectPointKeys` and the
fourth clause of `EffectIds`) from an invariant of the states a project's run reaches, `PInv`: each
issue's table keeps `Inv`, each entry lives in the table of its own issue (`route`), and the outage
row agrees with every issue's entries (`ProjectOutageInv`).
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

/-- No entry of `id` is left after `removeAll id`. -/
theorem mem_removeAll_ne {id : ID} {y : Entry} : ∀ {es : List Entry}, y ∈ removeAll id es → y.id ≠ id
  | [], h => by simp [removeAll] at h
  | e :: es, h => by
    unfold removeAll at h
    split at h
    · exact mem_removeAll_ne h
    · rename_i hne
      rcases List.mem_cons.mp h with rfl | h
      · exact hne
      · exact mem_removeAll_ne h

/-- An entry of another identity stays after `removeAll id`. -/
theorem mem_removeAll_of {id : ID} {y : Entry} : ∀ {es : List Entry}, y ∈ es → y.id ≠ id →
    y ∈ removeAll id es
  | [], h, _ => by simp at h
  | e :: es, h, hne => by
    unfold removeAll
    rcases List.mem_cons.mp h with rfl | h
    · rw [ite_eq_right hne]
      exact List.mem_cons_self
    · split
      · exact mem_removeAll_of h hne
      · exact List.mem_cons_of_mem _ (mem_removeAll_of h hne)

/-- `x` holds `id`, so `find?` finds an entry of it. -/
theorem find?_some_of_mem {id : ID} {y : Entry} {es : List Entry} (hy : y ∈ es) (hid : y.id = id) :
    ∃ x, find? id es = some x := by
  cases h : find? id es with
  | some x => exact ⟨x, rfl⟩
  | none => exact absurd (List.mem_map.mpr ⟨y, hy, hid⟩) (find?_none_iff.mp h)

/-- With each identity once, two entries of one identity are one entry. -/
theorem eq_of_mem_nodup {x z : Entry} : ∀ {es : List Entry}, (es.map Entry.id).Nodup → x ∈ es →
    z ∈ es → x.id = z.id → x = z
  | [], _, h, _, _ => by simp at h
  | e :: es, hn, hx, hz, hid => by
    rw [List.map_cons, List.nodup_cons] at hn
    rcases List.mem_cons.mp hx with rfl | hx' <;> rcases List.mem_cons.mp hz with rfl | hz'
    · rfl
    · exact absurd (List.mem_map.mpr ⟨z, hz', hid.symm⟩) hn.1
    · exact absurd (List.mem_map.mpr ⟨x, hx', hid⟩) hn.1
    · exact eq_of_mem_nodup hn.2 hx' hz' hid

/-- With each identity once, the entry of `id` after `put id x'` is `x'`. -/
theorem mem_put_id {id : ID} {x' y : Entry} : ∀ {es : List Entry}, (es.map Entry.id).Nodup →
    y ∈ put id x' es → y.id = id → y = x'
  | [], _, h, _ => by simp [put] at h
  | e :: es, hn, h, hid => by
    rw [List.map_cons, List.nodup_cons] at hn
    unfold put at h
    split at h
    · rename_i he
      rcases List.mem_cons.mp h with h | h
      · exact h
      · exact absurd (List.mem_map.mpr ⟨y, h, hid.trans he.symm⟩) hn.1
    · rename_i he
      rcases List.mem_cons.mp h with rfl | h
      · exact absurd hid he
      · exact mem_put_id hn.2 h hid

/-- No entry in an item: each has `outage` 0. -/
theorem anyIn_false : ∀ {es : List Entry}, es.any (fun x => x.outage != 0) = false →
    ∀ y ∈ es, y.outage = 0 := by
  intro es h y hy
  have := List.any_eq_false.mp h y hy
  simpa using this

theorem anyIn_false_of : ∀ {es : List Entry}, (∀ y ∈ es, y.outage = 0) →
    es.any (fun x => x.outage != 0) = false := by
  intro es h
  apply List.any_eq_false.mpr
  intro y hy
  simp [h y hy]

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

@[simp] theorem emitOutage_entries (t : Table) (effs : List TableEffect) (a : TableEffect) :
    (emitOutage t effs a).1.entries = t.entries := rfl

@[simp] theorem emitOutage_highest (t : Table) (effs : List TableEffect) (a : TableEffect) :
    (emitOutage t effs a).1.highest = t.highest := rfl

@[simp] theorem emitOutage_lastEffect (t : Table) (effs : List TableEffect) (a : TableEffect) :
    (emitOutage t effs a).1.lastEffect = t.lastEffect := rfl

/-- The item a join takes keeps the members. -/
@[simp] theorem nextOutage_entries (o : OutageRow) : (nextItem o).members = o.members := by
  unfold nextItem; split <;> rfl

/-- The item a join takes is the open one, keeping the last item opened, or the new last one. -/
theorem nextOutage_highest (o : OutageRow) :
    (nextItem o).lastItem = o.lastItem ∨ (nextItem o).lastItem = (nextItem o).item := by
  unfold nextItem
  split
  · exact Or.inr rfl
  · exact Or.inl rfl

/-- The item a join takes keeps the outage row's counter. -/
@[simp] theorem nextOutage_lastEffect (o : OutageRow) : (nextItem o).lastEffect = o.lastEffect := by
  unfold nextItem; split <;> rfl

theorem nextOutage_ne_zero (o : OutageRow) : (nextItem o).item ≠ 0 := by
  unfold nextItem
  split
  · dsimp only
    split
    · decide
    · assumption
  · assumption

theorem nextOutage_of_ne {o : OutageRow} (h : o.item ≠ 0) : nextItem o = o := by
  simp [nextItem, h]

/-- With no item open, the item `nextItem` opens is not the last one opened, and becomes it. -/
theorem nextOutage_new (o : OutageRow) (h : o.item = 0) :
    (nextItem o).item ≠ o.lastItem ∧ (nextItem o).lastItem = (nextItem o).item := by
  unfold nextItem
  simp only [h, ↓reduceIte]
  split
  · rename_i h1
    refine ⟨fun h2 => ?_, trivial⟩
    rw [← h2] at h1
    exact absurd h1 (by decide)
  · exact ⟨fun h2 => absurd (Int64.add_eq_left.mp h2) (by decide), trivial⟩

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
           at_ := (newEntry l at_ (workOf l at_ o) o).workPoint },
         { id := t.lastEffect + 1 + 1, kind := "ask_point", ref := openID o,
           point := pointAlert,
           at_ := (newEntry l at_ (workOf l at_ o) o).alertPoint },
         { id := t.lastEffect + 1 + 1 + 1, kind := "ask_point", ref := openID o,
           point := pointOutage, at_ := (newEntry l at_ (workOf l at_ o) o).outagePoint }]) := by
  unfold stepOpen
  split
  · rename_i habove
    dsimp only
    split
    · rename_i hinv
      exact Or.inr (Or.inl ⟨habove, fun h => h hinv, rfl⟩)
    · rename_i hvalid
      refine Or.inr (Or.inr ⟨habove, hvalid, by simp [workOf], rfl, rfl, ?_⟩)
      simp [emit, workOf, newEntry]
  · rename_i hna
    exact Or.inl ⟨by simpa using hna, rfl⟩

theorem prune_entries (t : Table) (id : ID) (x : Entry) :
    (prune t id x).1.entries = removeAll id t.entries := by
  unfold prune; dsimp only; split
  · rfl
  · split <;> rfl

theorem prune_highest (t : Table) (id : ID) (x : Entry) : (prune t id x).1.highest = t.highest := by
  unfold prune; dsimp only; split
  · rfl
  · split <;> rfl

theorem prune_lastEffect (t : Table) (id : ID) (x : Entry) :
    (prune t id x).1.lastEffect = t.lastEffect := by
  unfold prune; dsimp only; split
  · rfl
  · split <;> rfl

/-- What a prune does to the outage row: nothing, where `x` joined no item; else `id` leaves the
members, and the item stays, or ends where it was open and has no member left. -/
theorem prune_outage (t : Table) (id : ID) (x : Entry) :
    (x.outage = 0 ∧ (prune t id x).1.outage = t.outage) ∨
    (x.outage ≠ 0 ∧ (prune t id x).1.outage.members = t.outage.members.filter (· != id) ∧
      (prune t id x).1.outage.lastItem = t.outage.lastItem ∧
      (((t.outage.item = 0 ∨ t.outage.members.filter (· != id) ≠ []) ∧
          (prune t id x).1.outage.item = t.outage.item ∧
          (prune t id x).1.outage.lastEffect = t.outage.lastEffect) ∨
        (t.outage.item ≠ 0 ∧ t.outage.members.filter (· != id) = [] ∧
          (prune t id x).1.outage.item = 0 ∧
          (prune t id x).1.outage.lastEffect = t.outage.lastEffect + 1))) := by
  unfold prune
  dsimp only
  split
  · rename_i h0; exact Or.inl ⟨h0, rfl⟩
  · rename_i h0
    split
    · rename_i hc
      exact Or.inr ⟨h0, rfl, rfl, Or.inl ⟨hc, rfl, rfl⟩⟩
    · rename_i hc
      simp only [not_or, Decidable.not_not] at hc
      exact Or.inr ⟨h0, rfl, rfl, Or.inr ⟨hc.1, hc.2, rfl, rfl⟩⟩

/-- A prune of an entry in no item neither reads nor writes the outage row. -/
theorem prune_outage0 (t : Table) (id : ID) (x : Entry) (h0 : x.outage = 0) :
    prune t id x = ({ t with entries := removeAll id t.entries }, []) := by
  unfold prune; dsimp only; rw [ite_eq_left h0]

theorem prune_effects (t : Table) (id : ID) (x : Entry) :
    ∀ a ∈ (prune t id x).2, a.kind = "outage_end" := by
  unfold prune
  dsimp only
  split
  · simp
  · split
    · simp
    · simp [emitOutage]

/-- A prune's `outage_end` names the item open before it, which it closes with no member left. -/
theorem prune_end (t : Table) (id : ID) (x : Entry) :
    ∀ a ∈ (prune t id x).2, a.item = t.outage.item ∧ t.outage.item ≠ 0 ∧
      (prune t id x).1.outage.item = 0 ∧ (prune t id x).1.outage.members = [] ∧ x.outage ≠ 0 ∧
      t.outage.members.filter (· != id) = [] ∧ a.id = t.outage.lastEffect + 1 := by
  unfold prune
  dsimp only
  split
  · simp
  · rename_i h0
    split
    · simp
    · rename_i hc
      simp only [not_or, Decidable.not_not] at hc
      intro a ha
      simp only [emitOutage, List.nil_append, List.mem_singleton] at ha
      subst ha
      exact ⟨rfl, hc.1, rfl, hc.2, h0, hc.2, rfl⟩

/-- A prune of an entry in an item that leaves the open item no member ends it and answers
`outage_end` of it. -/
theorem prune_ends_item (t : Table) (id : ID) (x : Entry) (hx0 : x.outage ≠ 0)
    (h0 : t.outage.item ≠ 0) (hm : t.outage.members.filter (· != id) = []) :
    (prune t id x).1.outage.item = 0 ∧
      ∃ a ∈ (prune t id x).2, a.kind = "outage_end" ∧ a.item = t.outage.item := by
  unfold prune
  dsimp only
  rw [ite_eq_right hx0, ite_eq_right (by rw [not_or]; exact ⟨h0, fun h => h hm⟩)]
  refine ⟨rfl, ?_⟩
  simp [emitOutage]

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
      ((p = pointWork ∧ x.workPoint ≤ at_ ∧
         (stepPoint t at_ id p).1.entries = put id { x with workDue := true } t.entries) ∨
       (stepPoint t at_ id p).1.entries = put id { x with alerted := true } t.entries ∨
       (x.outage = 0 ∧ ∃ k, k ≠ 0 ∧
         (stepPoint t at_ id p).1.entries = put id { x with outage := k } t.entries)) := by
  unfold stepPoint
  split
  · rename_i x hx
    split
    · rename_i h
      exact Or.inr ⟨x, hx, Or.inl ⟨h.1, h.2.1, rfl⟩⟩
    · split
      · exact Or.inr ⟨x, hx, Or.inr (Or.inl rfl)⟩
      · split
        · rename_i h
          exact Or.inr ⟨x, hx, Or.inr (Or.inr ⟨h.2.2, _, nextOutage_ne_zero t.outage, rfl⟩)⟩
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
      · split <;> rfl
  · rfl

/-- A point event keeps the open item where one is open. -/
theorem stepPoint_outage_of_ne (t : Table) (at_ : Time) (id : ID) (p : String)
    (h0 : t.outage.item ≠ 0) : (stepPoint t at_ id p).1.outage.item = t.outage.item := by
  unfold stepPoint
  split
  · split
    · rfl
    · split
      · rfl
      · split
        · simp [emitOutage, nextOutage_of_ne h0]
        · rfl
  · rfl

theorem stepPoint_effects (t : Table) (at_ : Time) (id : ID) (p : String) :
    ∀ a ∈ (stepPoint t at_ id p).2, a.kind ≠ "ask_point" ∧ a.kind ≠ "owner_notice" := by
  unfold stepPoint
  split
  · split
    · simp [emit]
    · split
      · simp [emit]
      · split
        · simp [emitOutage]
        · simp
  · simp

theorem stepPoint_join (t : Table) (at_ : Time) (id : ID) (x : Entry)
    (hx : find? id t.entries = some x) (hat : x.outagePoint ≤ at_) (h0 : x.outage = 0) :
    stepPoint t at_ id pointOutage =
      emitOutage { t with
        entries := put id { x with outage := (nextItem t.outage).item } t.entries,
        outage := { nextItem t.outage with members := (nextItem t.outage).members ++ [id] } } []
        { kind := "outage_join", ref := id, item := (nextItem t.outage).item } := by
  have hw : ¬ pointOutage = pointWork := by decide
  have hc : ¬ pointOutage = pointAlert := by decide
  simp [stepPoint, hx, hw, hc, hat, h0]

theorem stepPoint_joined (t : Table) (at_ : Time) (id : ID) (x : Entry)
    (hx : find? id t.entries = some x) (h0 : x.outage ≠ 0) :
    stepPoint t at_ id pointOutage = (t, []) := by
  have hw : ¬ pointOutage = pointWork := by decide
  have hc : ¬ pointOutage = pointAlert := by decide
  simp [stepPoint, hx, hw, hc, h0]

/-- Which entries and outage row a point event changes, and how: none, one marked at its work or
alert point, or one that joins the open item, opening the next where none is open, whose identity
then joins the members. -/
theorem stepPoint_cases (t : Table) (at_ : Time) (r : ID) (p : String) :
    stepPoint t at_ r p = (t, []) ∨
    (∃ z, find? r t.entries = some z ∧
      (stepPoint t at_ r p).1.entries = put r { z with workDue := true } t.entries ∧
      (stepPoint t at_ r p).1.outage = t.outage) ∨
    (∃ z, find? r t.entries = some z ∧
      (stepPoint t at_ r p).1.entries = put r { z with alerted := true } t.entries ∧
      (stepPoint t at_ r p).1.outage = t.outage) ∨
    (∃ z, find? r t.entries = some z ∧ z.outage = 0 ∧
      (stepPoint t at_ r p).1.entries = put r { z with outage := (nextItem t.outage).item } t.entries ∧
      (stepPoint t at_ r p).1.outage =
        { nextItem t.outage with members := t.outage.members ++ [r],
                                 lastEffect := t.outage.lastEffect + 1 }) := by
  unfold stepPoint
  split
  · rename_i z hz
    split
    · exact Or.inr (Or.inl ⟨z, hz, rfl, rfl⟩)
    · split
      · exact Or.inr (Or.inr (Or.inl ⟨z, hz, rfl, rfl⟩))
      · split
        · rename_i h
          refine Or.inr (Or.inr (Or.inr ⟨z, hz, h.2.2, rfl, ?_⟩))
          simp [emitOutage]
        · exact Or.inl rfl
  · exact Or.inl rfl

/-- A point event changes the outage row only where it answers `outage_join`. -/
theorem stepPoint_outage_change (t : Table) (at_ : Time) (r : ID) (p : String)
    (hne : (stepPoint t at_ r p).1.outage ≠ t.outage) :
    ∃ a ∈ (stepPoint t at_ r p).2, a.kind = "outage_join" := by
  revert hne
  unfold stepPoint
  split
  · split
    · intro hne; exact absurd rfl hne
    · split
      · intro hne; exact absurd rfl hne
      · split
        · intro _; simp [emitOutage]
        · intro hne; exact absurd rfl hne
  · intro hne; exact absurd rfl hne

theorem stepOwnerCheck_shape (t : Table) (id : ID) :
    stepOwnerCheck t id = (t, []) ∨
    ∃ x, find? id t.entries = some x ∧ x.workDue = true ∧
      stepOwnerCheck t id =
        emit { t with entries := put id { x with ownerTold := true } t.entries } []
          { kind := "owner_notice", ref := id, to := x.owner } := by
  unfold stepOwnerCheck
  split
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
an identity with no entry, a point, or an owner check. -/
theorem step_cases (l : Limits) (t : Table) (e : TableEvent) :
    stepTable l t e = (t, []) ∨
    (e.kind = "open" ∧ stepTable l t e = stepOpen l t e.at_ e.open_) ∨
    (∃ id x, find? id t.entries = some x ∧ PermittedEnd x e ∧ stepTable l t e = prune t id x) ∨
    (∃ id, find? id t.entries = none ∧
      ((e.kind = "close" ∧ closeID e.close = id ∧ validOutcome id.kind e.close.outcome = true) ∨
        (e.kind = "moot" ∧ mootID e.moot = id ∧ withdrawing e.moot.by_ = true)) ∧
      stepTable l t e = stepUnheld t id) ∨
    (e.kind = "point" ∧ stepTable l t e = stepPoint t e.at_ e.ref e.point) ∨
    (e.kind = "owner_check" ∧ stepTable l t e = stepOwnerCheck t e.ref) ∨
    (e.kind = "moot" ∧ withdrawing e.moot.by_ = false ∧
      stepTable l t e = emit t [] { kind := "refuse_moot", ref := mootID e.moot }) ∨
    (e.kind = "close" ∧ validOutcome e.close.kind e.close.outcome = false ∧
      stepTable l t e = emit t [] { kind := "refuse_close", ref := closeID e.close }) := by
  by_cases hopen : e.kind = "open"
  · exact Or.inr (Or.inl ⟨hopen, by simp [stepTable, hopen]⟩)
  by_cases hclose : e.kind = "close"
  · have hs : stepTable l t e = stepClose t e.close := by simp [stepTable, hclose]
    unfold stepClose at hs
    by_cases hn : validOutcome e.close.kind e.close.outcome = false
    · simp only [hn, ↓reduceIte] at hs
      exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨hclose, hn, hs⟩))))))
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
  exact Or.inl (by simp [stepTable, hopen, hclose, hmoot, hpoint, hcheck])

theorem stepTable_open (l : Limits) (t : Table) (e : TableEvent) (h : e.kind = "open") :
    stepTable l t e = stepOpen l t e.at_ e.open_ := by
  simp [stepTable, h]

theorem stepTable_point (l : Limits) (t : Table) (e : TableEvent) (hk : e.kind = "point") :
    stepTable l t e = stepPoint t e.at_ e.ref e.point := by
  simp [stepTable, hk]

/-- A permitted end of an entry is the prune of its identity. -/
theorem permitted_step (l : Limits) (t : Table) (e : TableEvent) (id : ID) (x : Entry)
    (hx : find? id t.entries = some x) (hp : PermittedEnd x e) : stepTable l t e = prune t id x := by
  have hid := find?_id hx
  rcases hp with ⟨hk, hc, hn⟩ | ⟨hk, hm, hw⟩
  · rw [hid] at hc hn; subst hc
    have hn' : validOutcome e.close.kind e.close.outcome = true := by simpa [closeID] using hn
    simp [stepTable, hk, stepClose, hx, hn']
  · rw [hid] at hm; subst hm
    simp [stepTable, hk, stepMoot, hx, hw]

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
        (e.kind = "point" ∧ e.ref = id ∧ e.point = pointWork ∧ x.workPoint ≤ e.at_))) ∨
    (∃ id x, find? id t.entries = some x ∧ PermittedEnd x e ∧
      (stepTable l t e).1.entries = removeAll id t.entries) := by
  rcases step_cases l t e with h | ⟨hk, h⟩ | ⟨id, x, hx, hperm, h⟩ | ⟨id, _, _, h⟩ | ⟨hk, h⟩ |
      ⟨_, h⟩ | ⟨_, _, h⟩ | ⟨_, _, h⟩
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

theorem step_highestKept (l : Limits) (t : Table) (e : TableEvent) :
    HighestKept t (stepTable l t e).1 := by
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id, x, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ <;>
    rw [h]
  · exact highestKept_refl t
  · rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨habove, _, _, hhigh, _, _⟩
    · rw [h']; exact highestKept_refl t
    · rw [h']; exact highestKept_of_eq rfl
    · exact highestKept_set habove hhigh
  · exact highestKept_of_eq (prune_highest t id x)
  · exact highestKept_of_eq (stepUnheld_fst t id).2.1
  · exact highestKept_of_eq (stepPoint_highest t e.at_ e.ref e.point)
  · exact highestKept_of_eq (stepOwnerCheck_fst t e.ref).1
  · exact highestKept_of_eq rfl
  · exact highestKept_of_eq rfl

/-! ## The outage row's frame -/

theorem stepOpen_outage (l : Limits) (t : Table) (o : OutageRow) (at_ : Time) (op : Core.Open) :
    stepOpen l { t with outage := o } at_ op =
      ({ (stepOpen l t at_ op).1 with outage := o }, (stepOpen l t at_ op).2) := by
  unfold stepOpen
  dsimp only
  split
  · split <;> rfl
  · rfl

theorem stepUnheld_outage (t : Table) (o : OutageRow) (id : ID) :
    stepUnheld { t with outage := o } id =
      ({ (stepUnheld t id).1 with outage := o }, (stepUnheld t id).2) := by
  unfold stepUnheld
  dsimp only
  split <;> rfl

theorem stepClose_outage (t : Table) (o : OutageRow) (c : Core.Close)
    (hz : ∀ y ∈ t.entries, y.outage = 0) :
    stepClose { t with outage := o } c =
      ({ (stepClose t c).1 with outage := o }, (stepClose t c).2) := by
  unfold stepClose
  dsimp only
  split
  · rfl
  · cases hx : find? (closeID c) t.entries with
    | some x =>
      dsimp only
      rw [prune_outage0 _ _ _ (hz x (find?_mem hx)), prune_outage0 _ _ _ (hz x (find?_mem hx))]
    | none =>
      dsimp only
      exact stepUnheld_outage t o (closeID c)

theorem stepMoot_outage (t : Table) (o : OutageRow) (m : Core.Moot)
    (hz : ∀ y ∈ t.entries, y.outage = 0) :
    stepMoot { t with outage := o } m =
      ({ (stepMoot t m).1 with outage := o }, (stepMoot t m).2) := by
  unfold stepMoot
  dsimp only
  split
  · cases hx : find? (mootID m) t.entries with
    | some x =>
      dsimp only
      rw [prune_outage0 _ _ _ (hz x (find?_mem hx)), prune_outage0 _ _ _ (hz x (find?_mem hx))]
    | none =>
      dsimp only
      exact stepUnheld_outage t o (mootID m)
  · rfl

theorem stepPoint_outage (t : Table) (o : OutageRow) (at_ : Time) (id : ID) (p : String)
    (hp : p ≠ pointOutage) :
    stepPoint { t with outage := o } at_ id p =
      ({ (stepPoint t at_ id p).1 with outage := o }, (stepPoint t at_ id p).2) := by
  unfold stepPoint
  dsimp only
  split
  · split
    · rfl
    · split
      · rfl
      · split
        · rename_i h; exact absurd h.1 hp
        · rfl
  · rfl

theorem stepOwnerCheck_outage (t : Table) (o : OutageRow) (id : ID) :
    stepOwnerCheck { t with outage := o } id =
      ({ (stepOwnerCheck t id).1 with outage := o }, (stepOwnerCheck t id).2) := by
  unfold stepOwnerCheck
  dsimp only
  split
  · split <;> rfl
  · rfl

/-- A step where `needsOutage` does not hold neither reads nor writes the outage row. -/
theorem outage_frame_step (l : Limits) (t : Table) (o : OutageRow) (e : TableEvent)
    (hn : needsOutage t e = false) :
    stepTable l { t with outage := o } e =
      ({ (stepTable l t e).1 with outage := o }, (stepTable l t e).2) := by
  unfold needsOutage at hn
  rw [Bool.or_eq_false_iff] at hn
  have hz := anyIn_false hn.2
  unfold stepTable
  split
  · exact stepOpen_outage l t o e.at_ e.open_
  · split
    · exact stepClose_outage t o e.close hz
    · split
      · exact stepMoot_outage t o e.moot hz
      · split
        · rename_i hk
          apply stepPoint_outage
          intro hp
          have h1 := hn.1
          rw [hk, hp] at h1
          exact absurd h1 (by decide)
        · split
          · exact stepOwnerCheck_outage t o e.ref
          · rfl

/-- A step changes the outage row only where it answers `outage_join`, or at the prune of an entry
in an item. -/
theorem outage_change (l : Limits) (t : Table) (e : TableEvent)
    (hne : (stepTable l t e).1.outage ≠ t.outage) :
    (∃ a ∈ (stepTable l t e).2, a.kind = "outage_join") ∨
    (∃ id x, find? id t.entries = some x ∧ stepTable l t e = prune t id x ∧ x.outage ≠ 0) := by
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id, x, hx, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ <;> rw [h] at hne ⊢
  · exact absurd rfl hne
  · rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, _, _, h', _⟩
    · rw [h'] at hne; exact absurd rfl hne
    · rw [h'] at hne; exact absurd rfl hne
    · exact absurd h' hne
  · rcases prune_outage t id x with ⟨_, h'⟩ | ⟨hx0, -⟩
    · exact absurd h' hne
    · exact Or.inr ⟨id, x, hx, rfl, hx0⟩
  · exact absurd (stepUnheld_fst t id).2.2 hne
  · exact Or.inl (stepPoint_outage_change t e.at_ e.ref e.point hne)
  · exact absurd (stepOwnerCheck_fst t e.ref).2 hne
  · exact absurd rfl hne
  · exact absurd rfl hne

theorem outage_frame : OutageFrame stepTable := by
  refine ⟨fun l t o e hn => ?_, fun l t e hne => ?_⟩
  · rw [outage_frame_step l t o e hn]
    exact ⟨rfl, rfl⟩
  · rcases outage_change l t e hne with h | ⟨id, x, hx, hs, hx0⟩
    · exact Or.inl h
    · refine Or.inr ⟨x, find?_mem hx, hx0, ?_⟩
      rw [hs, prune_entries, find?_id hx]
      exact find?_removeAll_same _ _

/-! ## What every run from the empty table keeps -/

/-- Each identity has at most one entry, and each entry's episode is at or below its Highest. -/
def Inv (t : Table) : Prop := (t.entries.map Entry.id).Nodup ∧ EpisodesBelow t

theorem inv_empty : Inv Table.empty := by simp [Inv, EpisodesBelow, Table.empty]

/-- `Inv` reads no outage row. -/
theorem inv_outage (t : Table) (o : OutageRow) : Inv { t with outage := o } ↔ Inv t := Iff.rfl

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

theorem inv_run (l : Limits) : ∀ (evs : List (OutageRow × TableEvent)) (t : Table), Inv t →
    Inv (runOf stepTable l t evs)
  | [], _, h => h
  | (o, e) :: es, t, h => inv_run l es _ (inv_step l { t with outage := o } e h)

theorem inv_state (l : Limits) (evs : List (OutageRow × TableEvent)) (k : Nat) :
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
        (e.kind = "point" ∧ e.ref = id ∧ e.point = pointWork ∧ x.workPoint ≤ e.at_))) ∨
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
  rw [permitted_step l t e id x hx hp, prune_entries]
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
  obtain ⟨h1, h2, h3, h4, h5⟩ := h
  simp [stepTable, h1, h2, h3, h4, h5]

/-- A work outcome of R7's table names a kind a core opens. -/
theorem r7Outcome_opened {k : String} {o : Outcome} (h : R7Outcome k o) : OpenedKind k := by
  unfold R7Outcome at h
  unfold OpenedKind
  rcases h with ⟨rfl, -⟩ | ⟨rfl, -⟩ <;> simp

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

theorem runOf_append_single (step : StepFn) (l : Limits) (o : OutageRow) (e : TableEvent) :
    ∀ (xs : List (OutageRow × TableEvent)) (t : Table),
      runOf step l t (xs ++ [(o, e)]) = (step l { runOf step l t xs with outage := o } e).1
  | [], _ => rfl
  | _ :: xs, _ => runOf_append_single step l o e xs _

theorem stateAt_succ (step : StepFn) (l : Limits) (evs : List (OutageRow × TableEvent)) (k : Nat)
    (o : OutageRow) (e : TableEvent) (h : evs[k]? = some (o, e)) :
    stateAt step l evs (k + 1) = (step l { stateAt step l evs k with outage := o } e).1 := by
  simp only [stateAt, List.take_add_one, h, Option.toList_some]
  exact runOf_append_single step l o e _ _

theorem stateAt_none (step : StepFn) (l : Limits) (evs : List (OutageRow × TableEvent)) (k : Nat)
    (h : evs[k]? = none) : stateAt step l evs (k + 1) = stateAt step l evs k := by
  simp [stateAt, List.take_add_one, h]

theorem effectsAt_some (step : StepFn) (l : Limits) (evs : List (OutageRow × TableEvent)) (k : Nat)
    (o : OutageRow) (e : TableEvent) (h : evs[k]? = some (o, e)) :
    effectsAt step l evs k = (step l { stateAt step l evs k with outage := o } e).2 := by
  simp only [effectsAt, h]

theorem effectsAt_none (step : StepFn) (l : Limits) (evs : List (OutageRow × TableEvent)) (k : Nat)
    (h : evs[k]? = none) : effectsAt step l evs k = [] := by
  simp only [effectsAt, h]

theorem highest_from (l : Limits) (evs : List (OutageRow × TableEvent)) (m : Nat) :
    ∀ n, HighestKept (stateAt stepTable l evs m) (stateAt stepTable l evs (m + n))
  | 0 => highestKept_refl _
  | n + 1 => by
    rw [← Nat.add_assoc]
    cases hk : evs[m + n]? with
    | none => rw [stateAt_none _ _ _ _ hk]; exact highest_from l evs m n
    | some p =>
      obtain ⟨o, e⟩ := p
      rw [stateAt_succ _ _ _ _ o e hk]
      exact highestKept_trans (highest_from l evs m n)
        (fun k s h hh => step_highestKept l { stateAt stepTable l evs (m + n) with outage := o } e
          k s h hh)

theorem obligation_created : Created stepTable := by
  refine ⟨?_, ?_, ?_, ?_, fun l evs => (inv_run l evs Table.empty inv_empty).1, ?_⟩
  · intro l t e hk habove hvalid
    rw [stepTable_open l t e hk]
    rcases stepOpen_cases l t e.at_ e.open_ with ⟨hna, _⟩ | ⟨_, hinv, _⟩ |
        ⟨_, _, hent, hhigh, _, heff⟩
    · rw [habove] at hna; cases hna
    · exact absurd hvalid hinv
    · exact ⟨_, hent, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
        by rw [hhigh]; exact highestOf_set_same _ _ _ _, heff⟩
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
    | some pi =>
      obtain ⟨oi, ei⟩ := pi
      rw [stateAt_succ _ _ _ _ _ _ hei] at hs_i
      obtain ⟨-, -, -, hhi⟩ :=
        created_step l { stateAt stepTable l evs i with outage := oi } ei id hn_i hs_i
      rw [← stateAt_succ _ _ _ _ _ _ hei] at hhi
      cases hej : evs[j]? with
      | none => rw [stateAt_none _ _ _ _ hej] at hs_j; exact hs_j hn_j
      | some pj =>
        obtain ⟨oj, ej⟩ := pj
        rw [stateAt_succ _ _ _ _ _ _ hej] at hs_j
        obtain ⟨-, -, habove, -⟩ :=
          created_step l { stateAt stepTable l evs j with outage := oj } ej id hn_j hs_j
        obtain ⟨h', hh', hle⟩ := highest_from l evs (i + 1) (j - (i + 1)) _ _ _ hhi
        rw [show i + 1 + (j - (i + 1)) = j by omega] at hh'
        have habove' : above (stateAt stepTable l evs j).highest id = true := habove
        simp only [above, hh', decide_eq_true_eq] at habove'
        exact Int64.not_lt.mpr hle habove'

/-! ## One step and the outage row -/

/-- `OutageInv` holds of a table whose entries and outage row are another's that holds it. -/
theorem outageInv_of {t t' : Table} (h : OutageInv t) (hE : t'.entries = t.entries)
    (hO : t'.outage = t.outage) : OutageInv t' := by
  unfold OutageInv; rw [hE, hO]; exact h

/-- `OutageInv` holds after the entry of `r` is changed in no identity and no item. -/
theorem outageInv_put {t t' : Table} {r : ID} {z z' : Entry} (h : OutageInv t)
    (hz : find? r t.entries = some z) (hid : z'.id = z.id) (hout : z'.outage = z.outage)
    (hE : t'.entries = put r z' t.entries) (hO : t'.outage = t.outage) : OutageInv t' := by
  obtain ⟨h1, h2, h3, h4⟩ := h
  have hzm := find?_mem hz
  refine ⟨fun y hy hy0 => ?_, fun y hy hym => ?_, by rw [hO]; exact h3, by rw [hO]; exact h4⟩
  · rw [hE] at hy; rw [hO]
    rcases mem_put hy with rfl | hy
    · rw [hout] at hy0 ⊢; rw [hid]; exact h1 z hzm hy0
    · exact h1 y hy hy0
  · rw [hE] at hy; rw [hO] at hym
    rcases mem_put hy with rfl | hy
    · rw [hout]; rw [hid] at hym; exact h2 z hzm hym
    · exact h2 y hy hym

/-- `OutageInv` holds after the entries of `id` are removed and the outage row is kept. -/
theorem outageInv_remove {t t' : Table} {id : ID} (h : OutageInv t)
    (hE : t'.entries = removeAll id t.entries) (hO : t'.outage = t.outage) : OutageInv t' := by
  obtain ⟨h1, h2, h3, h4⟩ := h
  refine ⟨fun y hy hy0 => ?_, fun y hy hym => ?_, by rw [hO]; exact h3, by rw [hO]; exact h4⟩
  · rw [hE] at hy; rw [hO]; exact h1 y (mem_removeAll hy) hy0
  · rw [hE] at hy; rw [hO] at hym; exact h2 y (mem_removeAll hy) hym

theorem stepPoint_inv (t : Table) (at_ : Time) (id : ID) (p : String) (hinv : Inv t)
    (hoinv : OutageInv t) : OutageInv (stepPoint t at_ id p).1 := by
  rcases stepPoint_cases t at_ id p with h' | ⟨z, hz, hE, hO⟩ | ⟨z, hz, hE, hO⟩ |
      ⟨z, hz, hz0, hE, hO⟩
  · rw [h']; exact hoinv
  · exact outageInv_put (z' := { z with workDue := true }) hoinv hz rfl rfl hE hO
  · exact outageInv_put (z' := { z with alerted := true }) hoinv hz rfl rfl hE hO
  · obtain ⟨h1, h2, h3, h4⟩ := hoinv
    have hzm := find?_mem hz
    have hzid := find?_id hz
    have hnm : id ∉ t.outage.members := fun hm => h2 z hzm (by rw [hzid]; exact hm) hz0
    refine ⟨fun y hy hy0 => ?_, fun y hy hym => ?_, ?_, ?_⟩
    · rw [hE] at hy; rw [hO]
      by_cases hyid : y.id = id
      · obtain rfl := mem_put_id hinv.1 hy hyid
        exact ⟨rfl, by simp [hzid]⟩
      · rcases mem_put hy with rfl | hy'
        · exact absurd (by simp [hzid]) hyid
        · obtain ⟨hyi, hym⟩ := h1 y hy' hy0
          have hne : t.outage.item ≠ 0 := by rw [← hyi]; exact hy0
          refine ⟨?_, by simp [hym]⟩
          rw [hyi]
          simp [nextOutage_of_ne hne]
    · rw [hE] at hy; rw [hO] at hym
      by_cases hyid : y.id = id
      · obtain rfl := mem_put_id hinv.1 hy hyid
        exact nextOutage_ne_zero _
      · have hym' : y.id ∈ t.outage.members := by simpa [hyid] using hym
        rcases mem_put hy with rfl | hy'
        · exact absurd (by simp [hzid]) hyid
        · exact h2 y hy' hym'
    · rw [hO]
      show (t.outage.members ++ [id]).Nodup
      refine List.nodup_append.mpr ⟨h3, by simp, fun a ha b hb hab => ?_⟩
      simp only [List.mem_singleton] at hb
      subst hb hab
      exact hnm ha
    · rw [hO]
      exact ⟨fun h => absurd h (nextOutage_ne_zero _), fun h => by simp at h⟩

theorem stepOwnerCheck_inv (t : Table) (id : ID) (hoinv : OutageInv t) :
    OutageInv (stepOwnerCheck t id).1 := by
  rcases stepOwnerCheck_shape t id with h | ⟨x, hx, _, h⟩ <;> rw [h]
  · exact hoinv
  · exact outageInv_put (z' := { x with ownerTold := true }) hoinv hx rfl rfl rfl rfl

/-- One issue's step keeps the outage row agreeing with its table, where the identity an Open makes
is no member: in a project the members are the identities of entries in an item, each of which
lives in its own issue's table (`pinv_fresh`). -/
theorem outage_inv_step (l : Limits) (t : Table) (e : TableEvent) (hinv : Inv t)
    (hoinv : OutageInv t)
    (hfresh : e.kind = "open" → above t.highest (openID e.open_) = true →
      openID e.open_ ∉ t.outage.members) :
    OutageInv (stepTable l t e).1 := by
  rcases step_cases l t e with h | ⟨hk, h⟩ | ⟨id, x, hx, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ <;> rw [h]
  · exact hoinv
  · rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ |
        ⟨habove, _, hent, _, hout, _⟩
    · rw [h']; exact hoinv
    · rw [h']; exact hoinv
    · obtain ⟨h1, h2, h3, h4⟩ := hoinv
      refine ⟨fun y hy hy0 => ?_, fun y hy hym => ?_, by rw [hout]; exact h3,
        by rw [hout]; exact h4⟩
      · rw [hent] at hy; rw [hout]
        rcases List.mem_append.mp hy with hy | hy
        · exact h1 y hy hy0
        · simp only [List.mem_singleton] at hy; subst hy; exact absurd rfl hy0
      · rw [hent] at hy; rw [hout] at hym
        rcases List.mem_append.mp hy with hy | hy
        · exact h2 y hy hym
        · simp only [List.mem_singleton] at hy; subst hy
          exact absurd hym (hfresh hk habove)
  · rcases prune_outage t id x with ⟨_, hO⟩ | ⟨_, hM, -, hcase⟩
    · exact outageInv_remove hoinv (prune_entries t id x) hO
    · obtain ⟨h1, h2, h3, h4⟩ := hoinv
      have hE := prune_entries t id x
      refine ⟨fun y hy hy0 => ?_, fun y hy hym => ?_, ?_, ?_⟩
      · rw [hE] at hy
        obtain ⟨hyi, hym⟩ := h1 y (mem_removeAll hy) hy0
        have hyf : y.id ∈ t.outage.members.filter (· != id) :=
          List.mem_filter.mpr ⟨hym, by simp [mem_removeAll_ne hy]⟩
        refine ⟨?_, by rw [hM]; exact hyf⟩
        rcases hcase with ⟨_, hI, _⟩ | ⟨_, hf, _, _⟩
        · rw [hI]; exact hyi
        · rw [hf] at hyf; simp at hyf
      · rw [hE] at hy; rw [hM] at hym
        exact h2 y (mem_removeAll hy) (List.mem_filter.mp hym).1
      · rw [hM]; exact List.Pairwise.filter _ h3
      · rw [hM]
        rcases hcase with ⟨hc, hI, _⟩ | ⟨_, hf, hI, _⟩
        · rw [hI]
          constructor
          · intro h0
            rw [h4.mp h0]
            rfl
          · intro hf
            rcases hc with hc | hc
            · exact hc
            · exact absurd hf hc
        · exact ⟨fun _ => hf, fun _ => hI⟩
  · exact outageInv_of hoinv (stepUnheld_fst t id).1 (stepUnheld_fst t id).2.2
  · exact stepPoint_inv t e.at_ e.ref e.point hinv hoinv
  · exact stepOwnerCheck_inv t e.ref hoinv
  · exact hoinv
  · exact hoinv

/-- (m): a step adds no member and removes none whose identity is no entry of the table. -/
theorem members_frame (l : Limits) (t : Table) (e : TableEvent) (id : ID)
    (hid : ∀ x ∈ t.entries, x.id ≠ id) :
    id ∈ (stepTable l t e).1.outage.members ↔ id ∈ t.outage.members := by
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id0, x, hx, _, h⟩ | ⟨id0, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩
  · rw [h]
  · rw [h]
    rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, _, _, h', _⟩
    · rw [h']
    · rw [h']; exact Iff.rfl
    · rw [h']
  · rw [h]
    rcases prune_outage t id0 x with ⟨_, h'⟩ | ⟨_, hm, -⟩
    · rw [h']
    · rw [hm, List.mem_filter]
      have hne : id ≠ id0 := fun he => hid x (find?_mem hx) (by rw [find?_id hx, he])
      simp [hne]
  · rw [h, (stepUnheld_fst t id0).2.2]
  · rw [h]
    rcases stepPoint_cases t e.at_ e.ref e.point with h' | ⟨z, -, -, hO⟩ | ⟨z, -, -, hO⟩ |
        ⟨z, hz, -, -, hO⟩
    · rw [h']
    · rw [hO]
    · rw [hO]
    · rw [hO]
      have hne : id ≠ e.ref := fun he => hid z (find?_mem hz) (by rw [find?_id hz, he])
      simp [hne]
  · rw [h, (stepOwnerCheck_fst t e.ref).2]
  · rw [h]; exact Iff.rfl
  · rw [h]; exact Iff.rfl

/-- Every member after a step is the identity of an entry after it, or a member before that is no
entry of the table. -/
theorem members_new (l : Limits) (t : Table) (e : TableEvent) (hoinv : OutageInv t) :
    ∀ id ∈ (stepTable l t e).1.outage.members,
      (∃ x ∈ (stepTable l t e).1.entries, x.id = id) ∨
        ((∀ x ∈ t.entries, x.id ≠ id) ∧ id ∈ t.outage.members) := by
  intro id hm
  by_cases hex : ∃ x ∈ t.entries, x.id = id
  · left
    obtain ⟨y, hy, hyid⟩ := hex
    obtain ⟨x0, hx0⟩ := find?_some_of_mem hy hyid
    rcases kept_step l t e id x0 hx0 with ⟨x', hx', -⟩ | ⟨-, hperm⟩
    · exact ⟨x', find?_mem hx', find?_id hx'⟩
    · exfalso
      rw [permitted_step l t e id x0 hx0 hperm] at hm
      have hx0m : x0 ∈ t.entries := find?_mem hx0
      rcases prune_outage t id x0 with ⟨h0, hO⟩ | ⟨_, hM, -⟩
      · rw [hO] at hm
        exact (hoinv.2.1 x0 hx0m (by rw [find?_id hx0]; exact hm)) h0
      · rw [hM, List.mem_filter] at hm
        simp at hm
  · exact Or.inr ⟨fun x hx hxid => hex ⟨x, hx, hxid⟩,
      (members_frame l t e id (fun x hx hxid => hex ⟨x, hx, hxid⟩)).mp hm⟩

/-- The open item changes from an open one only at a prune that ends it: of an entry in an item,
whose identity was the last member, which answers `outage_end` of the item and leaves none open and
no member. -/
theorem item_change_prune (l : Limits) (t : Table) (e : TableEvent) (h0 : t.outage.item ≠ 0)
    (hne : (stepTable l t e).1.outage.item ≠ t.outage.item) :
    ∃ id x, find? id t.entries = some x ∧ stepTable l t e = prune t id x ∧ x.outage ≠ 0 ∧
      t.outage.members.filter (· != id) = [] ∧ (stepTable l t e).1.outage.item = 0 ∧
      (stepTable l t e).1.outage.members = [] ∧
      ∃ a ∈ (stepTable l t e).2, a.kind = "outage_end" ∧ a.item = t.outage.item := by
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id, x, hx, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ <;> rw [h] at hne ⊢
  · exact absurd rfl hne
  · exfalso
    rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, _, _, h', _⟩
    · rw [h'] at hne; exact hne rfl
    · rw [h'] at hne; exact hne rfl
    · rw [h'] at hne; exact hne rfl
  · rcases prune_outage t id x with ⟨_, h'⟩ | ⟨hx0, hM, -, ⟨-, h', -⟩ | ⟨-, hf, hI, -⟩⟩
    · rw [h'] at hne; exact absurd rfl hne
    · exact absurd h' hne
    · obtain ⟨-, a, ha, hak, hai⟩ := prune_ends_item t id x hx0 h0 hf
      exact ⟨id, x, hx, rfl, hx0, hf, hI, by rw [hM, hf], a, ha, hak, hai⟩
  · rw [(stepUnheld_fst t id).2.2] at hne; exact absurd rfl hne
  · exact absurd (stepPoint_outage_of_ne t e.at_ e.ref e.point h0) hne
  · rw [(stepOwnerCheck_fst t e.ref).2] at hne; exact absurd rfl hne
  · exact absurd rfl hne
  · exact absurd rfl hne

/-- The open item stops being open only at a step that answers `outage_end` of it. -/
theorem item_end_answered (l : Limits) (t : Table) (e : TableEvent) (h0 : t.outage.item ≠ 0)
    (hne : (stepTable l t e).1.outage.item ≠ t.outage.item) :
    ∃ a ∈ (stepTable l t e).2, a.kind = "outage_end" ∧ a.item = t.outage.item := by
  obtain ⟨-, -, -, -, -, -, -, -, h⟩ := item_change_prune l t e h0 hne
  exact h

/-- The open item stays, or none was open, or the step leaves no member. -/
theorem item_rel (l : Limits) (t : Table) (e : TableEvent) :
    (stepTable l t e).1.outage.item = t.outage.item ∨ t.outage.item = 0 ∨
      (stepTable l t e).1.outage.members = [] := by
  by_cases h1 : (stepTable l t e).1.outage.item = t.outage.item
  · exact Or.inl h1
  by_cases h0 : t.outage.item = 0
  · exact Or.inr (Or.inl h0)
  obtain ⟨-, -, -, -, -, -, -, hm, -⟩ := item_change_prune l t e h0 h1
  exact Or.inr (Or.inr hm)

/-- Where the outage row agrees with the table, the open item stops being open only when no entry
of the table is in it after the step. -/
theorem item_ends_when_none_left (l : Limits) (t : Table) (e : TableEvent) (hinv : OutageInv t)
    (h0 : t.outage.item ≠ 0) (hne : (stepTable l t e).1.outage.item ≠ t.outage.item) :
    ∀ y ∈ (stepTable l t e).1.entries, y.outage ≠ t.outage.item := by
  obtain ⟨id, x, -, hs, -, hf, -⟩ := item_change_prune l t e h0 hne
  intro y hy hyo
  rw [hs, prune_entries] at hy
  have hm := (hinv.1 y (mem_removeAll hy) (by rw [hyo]; exact h0)).2
  have hmf : y.id ∈ t.outage.members.filter (· != id) :=
    List.mem_filter.mpr ⟨hm, by simp [mem_removeAll_ne hy]⟩
  rw [hf] at hmf
  simp at hmf

theorem joins_at_outage_point (l : Limits) (t : Table) (e : TableEvent) (x : Entry)
    (hinv : OutageInv t) (hk : e.kind = "point") (hp : e.point = pointOutage)
    (hx : find? e.ref t.entries = some x) (hat : x.outagePoint ≤ e.at_) :
    ∃ x', find? e.ref (stepTable l t e).1.entries = some x' ∧ x'.outage ≠ 0 ∧
      x'.outage = (stepTable l t e).1.outage.item ∧
      e.ref ∈ (stepTable l t e).1.outage.members := by
  rw [stepTable_point l t e hk, hp]
  by_cases h0 : x.outage = 0
  · rw [stepPoint_join t e.at_ e.ref x hx hat h0]
    refine ⟨_, find?_put_same (by simp [find?_id hx]) hx, nextOutage_ne_zero _, rfl, ?_⟩
    simp [emitOutage]
  · rw [stepPoint_joined t e.at_ e.ref x hx h0]
    obtain ⟨h1, h2⟩ := hinv.1 x (find?_mem hx) h0
    exact ⟨x, hx, h0, h1, by rw [← find?_id hx]; exact h2⟩

/-- (b): at its outage point event, at or after it, an entry in no item joins the open item, or
opens one where none is open, and its identity joins the members. -/
theorem outage_joins_step (l : Limits) (t : Table) (e : TableEvent) (x : Entry)
    (hk : e.kind = "point") (hp : e.point = pointOutage) (hx : find? e.ref t.entries = some x)
    (hat : x.outagePoint ≤ e.at_) (h0 : x.outage = 0) :
    ∃ x', find? e.ref (stepTable l t e).1.entries = some x' ∧ x'.outage ≠ 0 ∧
      x'.outage = (stepTable l t e).1.outage.item ∧
      (t.outage.item ≠ 0 → x'.outage = t.outage.item) ∧
      e.ref ∈ (stepTable l t e).1.outage.members := by
  rw [stepTable_point l t e hk, hp, stepPoint_join t e.at_ e.ref x hx hat h0]
  refine ⟨_, find?_put_same (by simp [find?_id hx]) hx, nextOutage_ne_zero _, rfl,
    fun h => by simp [nextOutage_of_ne h], ?_⟩
  simp [emitOutage]

/-- (d): an entry in an item that stays keeps that item. -/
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
    · simp [emit]
    · split
      · simp [emit]
      · split
        · simp [emitOutage]
        · simp
  · simp

/-- Only a prune answers `outage_end`. -/
theorem outage_end_from_prune (l : Limits) (t : Table) (e : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t e).2) (hk : a.kind = "outage_end") :
    ∃ id x, stepTable l t e = prune t id x := by
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id, x, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩
  · rw [h] at ha; simp at ha
  · rw [h] at ha
    rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, _, _, _, heff⟩
    · rw [h'] at ha; simp at ha
    · rw [h'] at ha
      simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
    · rw [heff] at ha
      simp only [List.mem_cons, List.not_mem_nil, or_false] at ha
      rcases ha with ha | ha | ha <;> (rw [ha] at hk; simp at hk)
  · exact ⟨id, x, h⟩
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

/-- An `outage_end` names the item open before the step, which is not 0 and is closed after it with
no member; where the outage row agrees with the table, no entry of the table is in it after. -/
theorem outage_end_answered (l : Limits) (t : Table) (e : TableEvent) (a : TableEffect)
    (hinv : OutageInv t) (ha : a ∈ (stepTable l t e).2) (hk : a.kind = "outage_end") :
    a.item = t.outage.item ∧ a.item ≠ 0 ∧ (stepTable l t e).1.outage.item ≠ a.item ∧
      (stepTable l t e).1.outage.members = [] ∧
      ∀ y ∈ (stepTable l t e).1.entries, y.outage ≠ a.item := by
  obtain ⟨id, x, h⟩ := outage_end_from_prune l t e a ha hk
  rw [h] at ha ⊢
  obtain ⟨hi, h0, ho, hm, -, hf, -⟩ := prune_end t id x a ha
  refine ⟨hi, by rw [hi]; exact h0, by rw [ho, hi]; exact fun h' => h0 h'.symm, hm, ?_⟩
  intro y hy hyo
  rw [prune_entries] at hy
  have hm' := (hinv.1 y (mem_removeAll hy) (by rw [hyo, hi]; exact h0)).2
  have hmf : y.id ∈ t.outage.members.filter (· != id) :=
    List.mem_filter.mpr ⟨hm', by simp [mem_removeAll_ne hy]⟩
  rw [hf] at hmf
  simp at hmf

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

/-- Where the outage row agrees with the table and every member is an entry of it, a step after which
no entry is in the open item, where one was before, ends it and answers `outage_end` of it. -/
theorem item_left_ends (l : Limits) (t : Table) (e : TableEvent) (hinv : OutageInv t)
    (hsub : t.outage.members ⊆ t.entries.map Entry.id) (h0 : t.outage.item ≠ 0)
    (hy : ∃ y ∈ t.entries, y.outage = t.outage.item)
    (hnone : ∀ y ∈ (stepTable l t e).1.entries, y.outage ≠ t.outage.item) :
    (stepTable l t e).1.outage.item = 0 ∧
      ∃ a ∈ (stepTable l t e).2, a.kind = "outage_end" ∧ a.item = t.outage.item := by
  obtain ⟨y, hy, hyo⟩ := hy
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id, x, hx, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ <;>
    rw [h] at hnone ⊢
  · exact absurd hyo (hnone y hy)
  · exfalso
    rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, hent, _⟩
    · rw [h'] at hnone; exact hnone y hy hyo
    · rw [h'] at hnone; exact hnone y hy hyo
    · rw [hent] at hnone; exact hnone y (List.mem_append_left _ hy) hyo
  · rw [prune_entries] at hnone
    rcases prune_outage t id x with ⟨hx0, -⟩ | ⟨hx0, -⟩
    · exfalso
      by_cases hyid : y.id = id
      · have hm := (hinv.1 y hy (by rw [hyo]; exact h0)).2
        rw [hyid, ← find?_id hx] at hm
        exact hinv.2.1 x (find?_mem hx) hm hx0
      · exact hnone y (mem_removeAll_of hy hyid) hyo
    · have hf : t.outage.members.filter (· != id) = [] := by
        apply List.eq_nil_iff_forall_not_mem.mpr
        intro m hm
        rw [List.mem_filter] at hm
        obtain ⟨hm1, hm2⟩ := hm
        have hmid : m ≠ id := by simpa using hm2
        obtain ⟨z, hz, hzid⟩ := List.mem_map.mp (hsub hm1)
        have hz0 : z.outage ≠ 0 := hinv.2.1 z hz (by rw [hzid]; exact hm1)
        exact hnone z (mem_removeAll_of hz (by rw [hzid]; exact hmid)) (hinv.1 z hz hz0).1
      exact prune_ends_item t id x hx0 h0 hf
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

/-- An entry's item changes only at its outage point event, from none to the item `nextItem`
gives, which that step makes the last item opened. -/
theorem outage_changes_only_at_join (l : Limits) (t : Table) (e : TableEvent) (id : ID)
    (x x' : Entry) (hx : find? id t.entries = some x)
    (hx' : find? id (stepTable l t e).1.entries = some x') (hne : x'.outage ≠ x.outage) :
    x.outage = 0 ∧ x'.outage = (nextItem t.outage).item ∧
      (stepTable l t e).1.outage.lastItem = (nextItem t.outage).lastItem := by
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
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id0, x0, _, _, h⟩ | ⟨id0, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ <;>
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
  · rcases stepPoint_cases t e.at_ e.ref e.point with h' | ⟨z, hz, h', -⟩ | ⟨z, hz, h', -⟩ |
        ⟨z, hz, hz0, h', hO⟩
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
        rw [find?_put_same (x' := { z with outage := (nextItem t.outage).item }) hzid hz] at hx'
        cases hx'
        rw [hz] at hx
        cases hx
        exact ⟨hz0, rfl, by rw [hO]⟩
      · rw [find?_put_other (x' := { z with outage := (nextItem t.outage).item }) hzid hr] at hx'
        exact (same _ rfl hx').elim
  · rcases stepOwnerCheck_shape t e.ref with h' | ⟨z, hz, _, h'⟩ <;> rw [h'] at hx'
    · exact (same _ rfl hx').elim
    · have hzid : z.id = e.ref := find?_id hz
      simp only [emit_entries] at hx'
      exact (put_same _ z { z with ownerTold := true } hz hzid rfl hx').elim
  · exact (same _ rfl hx').elim
  · exact (same _ rfl hx').elim

/-- (g): an entry that joins an item when none is open opens one that is not the last item opened,
and makes it the last. -/
theorem outage_opens_new (l : Limits) (t : Table) (e : TableEvent) (id : ID) (x x' : Entry)
    (ht0 : t.outage.item = 0) (hx : find? id t.entries = some x) (hx0 : x.outage = 0)
    (hx' : find? id (stepTable l t e).1.entries = some x') (hx'0 : x'.outage ≠ 0) :
    x'.outage ≠ t.outage.lastItem ∧ (stepTable l t e).1.outage.lastItem = x'.outage := by
  obtain ⟨-, h1, h2⟩ :=
    outage_changes_only_at_join l t e id x x' hx hx' (by rw [hx0]; exact hx'0)
  obtain ⟨hn, hl⟩ := nextOutage_new t.outage ht0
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

theorem gone_from (l : Limits) (evs : List (OutageRow × TableEvent)) (id : ID) (m : Nat)
    (hg : Gone (stateAt stepTable l evs m) id) : ∀ n, Gone (stateAt stepTable l evs (m + n)) id
  | 0 => hg
  | n + 1 => by
    rw [← Nat.add_assoc]
    cases hk : evs[m + n]? with
    | none => rw [stateAt_none _ _ _ _ hk]; exact gone_from l evs id m hg n
    | some p =>
      obtain ⟨o, e⟩ := p
      rw [stateAt_succ _ _ _ _ o e hk]
      exact gone_step l { stateAt stepTable l evs (m + n) with outage := o } e id
        (gone_from l evs id m hg n)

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
or is gone, whatever outage rows the run gives. -/
theorem track (l : Limits) (evs : List (OutageRow × TableEvent)) (id : ID) (x : Entry) (m : Nat)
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
    | some p =>
      obtain ⟨o, e⟩ := p
      rw [stateAt_succ _ _ _ _ o e hk]
      rcases track l evs id x m P hP h0 n with hg | ⟨y, hy, hfix, hPy⟩
      · exact Or.inl (gone_step l { stateAt stepTable l evs (m + n) with outage := o } e id hg)
      · rcases persist_step l { stateAt stepTable l evs (m + n) with outage := o } e id y
            (inv_state l evs (m + n)) hy with ⟨y', hy', hfix', hout⟩ | hg
        · exact Or.inr ⟨y', hy', hfix'.trans hfix, hP y y' hfix' hout hPy⟩
        · exact Or.inl hg

/-! ## deadline_met -/

/-- Only a valid Open above its Highest asks for a point; its outage point is r before its
deadline. -/
theorem ask_outage (l : Limits) (t : Table) (e : TableEvent) (a : TableEffect) (hinv : Inv t)
    (ha : a ∈ (stepTable l t e).2) (hk : a.kind = "ask_point") (hp : a.point = pointOutage) :
    ∃ x, find? a.ref (stepTable l t e).1.entries = some x ∧ x.outagePoint = a.at_ ∧
      x.outagePoint = x.deadline - l.runner := by
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id, x, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ <;>
    rw [h] at ha ⊢
  · simp at ha
  · rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ |
        ⟨habove, _, hent, _, _, heff⟩
    · rw [h'] at ha; simp at ha
    · rw [h'] at ha
      simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
    · rw [heff] at ha
      simp only [List.mem_cons, List.not_mem_nil, or_false] at ha
      rcases ha with ha | ha | ha
      · rw [ha] at hp; simp [pointWork, pointOutage] at hp
      · rw [ha] at hp; simp [pointAlert, pointOutage] at hp
      · rw [ha, hent]
        exact ⟨_, find?_append_none _ (newEntry_id _ _ _ _)
          (find?_none_iff.mpr (fresh_not_mem hinv.2 habove)), rfl, rfl⟩
  · rw [prune_effects t id x a ha] at hk; simp at hk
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

/-- A point event of the outage point, at or after it, leaves its entry in an outage item. -/
theorem outage_point_lands (l : Limits) (t : Table) (e : TableEvent) (x : Entry)
    (hk : e.kind = "point") (hp : e.point = pointOutage) (hx : find? e.ref t.entries = some x)
    (hat : x.outagePoint ≤ e.at_) :
    ∃ x', find? e.ref (stepTable l t e).1.entries = some x' ∧ x'.fixed = x.fixed ∧
      x'.outage ≠ 0 := by
  rw [stepTable_point l t e hk, hp]
  by_cases h0 : x.outage = 0
  · rw [stepPoint_join t e.at_ e.ref x hx hat h0]
    exact ⟨_, find?_put_same (by simp [find?_id hx]) hx, rfl, nextOutage_ne_zero _⟩
  · rw [stepPoint_joined t e.at_ e.ref x hx h0]
    exact ⟨x, hx, rfl, h0⟩

theorem deadline_met : DeadlineMet stepTable := by
  intro l evs i j a o ev ha hk hp hij hj hevk hevref hevp hlo hhi
  cases hei : evs[i]? with
  | none => rw [effectsAt_none _ _ _ _ hei] at ha; simp at ha
  | some pi =>
    obtain ⟨oi, ei⟩ := pi
    rw [effectsAt_some _ _ _ _ _ _ hei] at ha
    obtain ⟨x0, hx0, hpt, hdl⟩ := ask_outage l { stateAt stepTable l evs i with outage := oi } ei a
      (inv_state l evs i) ha hk hp
    rw [← stateAt_succ _ _ _ _ _ _ hei] at hx0
    refine ⟨x0, hx0, ?_, ?_⟩
    · rw [← Int64.sub_add_cancel x0.deadline l.runner, ← hdl, hpt]
      exact hhi
    · have htoj := track l evs a.ref x0 (i + 1) (fun _ => True) (fun _ _ _ _ _ => trivial)
        (Or.inr ⟨x0, hx0, rfl, trivial⟩) (j - (i + 1))
      rw [show i + 1 + (j - (i + 1)) = j by omega] at htoj
      have hj1 : Gone (stateAt stepTable l evs (j + 1)) a.ref ∨
          ∃ y, find? a.ref (stateAt stepTable l evs (j + 1)).entries = some y ∧
            y.fixed = x0.fixed ∧ y.outage ≠ 0 := by
        rw [stateAt_succ _ _ _ _ _ _ hj]
        rcases htoj with hg | ⟨y, hy, hfix, -⟩
        · exact Or.inl (gone_step l { stateAt stepTable l evs j with outage := o } ev a.ref hg)
        · have hat : y.outagePoint ≤ ev.at_ := by
            have hop : y.outagePoint = x0.outagePoint := congrArg (fun f => f.2.2.2.2.2.1) hfix
            rw [hop, hpt]; exact hlo
          rw [← hevref] at hy ⊢
          obtain ⟨y', hy', hfix', hout⟩ :=
            outage_point_lands l { stateAt stepTable l evs j with outage := o } ev y hevk hevp hy hat
          exact Or.inr ⟨y', hy', hfix'.trans hfix, hout⟩
      intro k hk'
      have htok := track l evs a.ref x0 (j + 1) (fun y => y.outage ≠ 0)
        (fun y y' _ hout hy => by show y'.outage ≠ 0; rw [hout hy]; exact hy) hj1 (k - (j + 1))
      rw [show j + 1 + (k - (j + 1)) = k by omega] at htok
      rcases htok with ⟨hn, -⟩ | ⟨y, hy, hfix, hout⟩
      · exact Or.inl hn
      · exact Or.inr ⟨y, hy, hfix, hout⟩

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
  intro l evs i j a o ev ha hk hp hij hj hevk hevref hevp hb hlo hhi
  obtain ⟨h1, h2⟩ := allowance_int64 a.at_ l.runner ev.at_ hb hlo hhi
  exact deadline_met l evs i j a o ev ha hk hp hij hj hevk hevref hevp h1 h2

/-! ## outage_item_holds -/

/-- (c): once an entry's outage point event was applied at or after its point, the entry is in an
item at every later state of the issue's run that holds it, whatever outage rows the run gives. -/
theorem outage_stays_run (l : Limits) (evs : List (OutageRow × TableEvent)) (i : Nat) (o : OutageRow)
    (ev : TableEvent) (x : Entry) (hev : evs[i]? = some (o, ev)) (hk : ev.kind = "point")
    (hp : ev.point = pointOutage) (hx : find? ev.ref (stateAt stepTable l evs i).entries = some x)
    (hat : x.outagePoint ≤ ev.at_) :
    ∀ k y, i < k → find? ev.ref (stateAt stepTable l evs k).entries = some y → y.outage ≠ 0 := by
  intro k y hik hy
  have h1 : Gone (stateAt stepTable l evs (i + 1)) ev.ref ∨
      ∃ y, find? ev.ref (stateAt stepTable l evs (i + 1)).entries = some y ∧ y.fixed = x.fixed ∧
        y.outage ≠ 0 := by
    rw [stateAt_succ _ _ _ _ _ _ hev]
    obtain ⟨x', hx', hfix, hout⟩ :=
      outage_point_lands l { stateAt stepTable l evs i with outage := o } ev x hk hp hx hat
    exact Or.inr ⟨x', hx', hfix, hout⟩
  have htk := track l evs ev.ref x (i + 1) (fun y => y.outage ≠ 0)
    (fun y y' _ hout hy => by show y'.outage ≠ 0; rw [hout hy]; exact hy) h1 (k - (i + 1))
  rw [show i + 1 + (k - (i + 1)) = k by omega] at htk
  rcases htk with ⟨hn, -⟩ | ⟨y', hy', -, hout⟩
  · rw [hn] at hy
    cases hy
  · rw [hy] at hy'
    cases hy'
    exact hout

theorem outage_item_holds : OutageHolds stepTable := by
  refine ⟨outage_joins_step, fun l evs i o ev x hev hk hp hx hat =>
    outage_stays_run l evs i o ev x hev hk hp hx hat, outage_kept_step, ?_, members_frame⟩
  intro l t e id x x' ht0 hx hx0 hx' hx'0
  exact outage_opens_new l t e id x x' ht0 hx hx0 hx' hx'0

/-! ## owner_told_at_check -/

/-- Only an owner check of an entry whose work point came tells its owner. -/
theorem owner_notice_from_check (l : Limits) (t : Table) (e : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t e).2) (hk : a.kind = "owner_notice") :
    e.kind = "owner_check" ∧ e.ref = a.ref ∧
      ∃ x, find? a.ref t.entries = some x ∧ x.workDue = true := by
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id, x, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨hc, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ <;>
    rw [h] at ha
  · simp at ha
  · rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, _, _, _, heff⟩
    · rw [h'] at ha; simp at ha
    · rw [h'] at ha
      simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
    · rw [heff] at ha
      simp only [List.mem_cons, List.not_mem_nil, or_false] at ha
      rcases ha with ha | ha | ha <;> (rw [ha] at hk; simp at hk)
  · rw [prune_effects t id x a ha] at hk; simp at hk
  · rcases stepUnheld_cases t id with ⟨_, h'⟩ | ⟨_, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
  · exact absurd hk (stepPoint_effects t e.at_ e.ref e.point a ha).2
  · rcases stepOwnerCheck_shape t e.ref with h' | ⟨x, hx, hdue, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      have href : a.ref = e.ref := by rw [ha]
      exact ⟨hc, href.symm, x, by rw [href]; exact hx, hdue⟩
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk

/-- An entry whose work point came either had it before the step, or the step is a point event of
its work point at or after that point. -/
theorem workDue_step (l : Limits) (t : Table) (e : TableEvent) (id : ID) (x' : Entry)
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
        exact Or.inr ⟨hk, href, hp, by rw [hwp]; exact hat⟩
    · rw [find?_put_other hid hid0] at hx'
      exact Or.inl ⟨x', hx', hdue, rfl⟩
  · by_cases hid0 : id0 = id
    · subst hid0; rw [find?_removeAll_same] at hx'; cases hx'
    · rw [find?_removeAll_other hid0] at hx'
      exact Or.inl ⟨x', hx', hdue, rfl⟩

/-- An entry whose work point came had a point event of its work point at or after that point. -/
theorem workDue_from_point (l : Limits) (evs : List (OutageRow × TableEvent)) (id : ID) :
    ∀ k x, find? id (stateAt stepTable l evs k).entries = some x → x.workDue = true →
      ∃ i o ep, i < k ∧ evs[i]? = some (o, ep) ∧ ep.kind = "point" ∧ ep.ref = id ∧
        ep.point = pointWork ∧ x.workPoint ≤ ep.at_
  | 0, x, hx, _ => by simp [stateAt, runOf, Table.empty, find?] at hx
  | k + 1, x, hx, hdue => by
    cases hk : evs[k]? with
    | none =>
      rw [stateAt_none _ _ _ _ hk] at hx
      obtain ⟨i, o, ep, hi, h⟩ := workDue_from_point l evs id k x hx hdue
      exact ⟨i, o, ep, by omega, h⟩
    | some p =>
      obtain ⟨o, e⟩ := p
      rw [stateAt_succ _ _ _ _ _ _ hk] at hx
      rcases workDue_step l { stateAt stepTable l evs k with outage := o } e id x hx hdue with
          ⟨x0, hx0, hdue0, hfix⟩ | ⟨hkind, href, hp, hat⟩
      · obtain ⟨i, o', ep, hi, hep, hk1, hr, hp1, hat1⟩ :=
          workDue_from_point l evs id k x0 hx0 hdue0
        have hwp : x0.workPoint = x.workPoint := congrArg (fun f => f.2.2.2.1) hfix
        exact ⟨i, o', ep, by omega, hep, hk1, hr, hp1, hwp ▸ hat1⟩
      · exact ⟨k, o, e, by omega, hk, hkind, href, hp, hat⟩

/-- A Close of an entry, or a withdrawing Moot of it, leaves it gone. -/
theorem close_or_moot_gone (l : Limits) (t : Table) (e : TableEvent) (id : ID) (y : Entry)
    (hinv : Inv t)
    (he : (e.kind = "close" ∧ closeID e.close = id ∧ validOutcome id.kind e.close.outcome = true) ∨
      (e.kind = "moot" ∧ mootID e.moot = id ∧ withdrawing e.moot.by_ = true))
    (hy : find? id t.entries = some y) : Gone (stepTable l t e).1 id := by
  have hs : stepTable l t e = prune t id y := by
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
  cases hek : evs[k]? with
  | none => rw [effectsAt_none _ _ _ _ hek] at ha; simp at ha
  | some p =>
    obtain ⟨ok, ek⟩ := p
    rw [effectsAt_some _ _ _ _ _ _ hek] at ha
    obtain ⟨hc, href, x, hx, hdue⟩ := owner_notice_from_check l _ ek a ha hk
    refine ⟨ok, ek, rfl, hc, href, ⟨x, hx, workDue_from_point l evs a.ref k x hx hdue⟩, ?_⟩
    intro i oi ei hik hei hend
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
      have hg := close_or_moot_gone l { stateAt stepTable l evs i with outage := oi } ei a.ref y
        (inv_state l evs i) hclose hy
      rw [← stateAt_succ _ _ _ _ _ _ hei] at hg
      have hgk := gone_from l evs a.ref (i + 1) hg (k - (i + 1))
      rw [show i + 1 + (k - (i + 1)) = k by omega] at hgk
      have hx' : find? a.ref (stateAt stepTable l evs k).entries = some x := hx
      rw [hgk.1] at hx'
      cases hx'

/-! ## effects_emitted -/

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
      ((a.kind = "work_point" ∧ p = pointWork ∧ x.workDue = false ∧ x.workPoint ≤ at_) ∨
        (a.kind = "issue_alert" ∧ p = pointAlert ∧ x.alerted = false ∧
          x.alertPoint ≤ at_ ∧ a.to = "") ∨
        (a.kind = "outage_join" ∧ p = pointOutage ∧ x.outage = 0 ∧ x.outagePoint ≤ at_ ∧
          a.item ≠ 0 ∧ a.item = (stepPoint t at_ r p).1.outage.item)) := by
  unfold stepPoint
  split
  · rename_i x hx
    have hxid := find?_id hx
    split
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
          simp only [emitOutage, List.nil_append, List.mem_singleton] at ha
          subst ha
          exact ⟨rfl, x, { x with outage := (nextItem t.outage).item }, hx,
            find?_put_same (x' := { x with outage := (nextItem t.outage).item }) hxid hx,
            Or.inr (Or.inr (Or.inr ⟨rfl, nextOutage_ne_zero _⟩)),
            Or.inr (Or.inr ⟨rfl, h.1, h.2.2, h.2.1, nextOutage_ne_zero _, rfl⟩)⟩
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
  rcases step_cases l t e with h | ⟨hk, h⟩ | ⟨id, x, hx, _, h⟩ | ⟨id, hn, he, h⟩ | ⟨hk, h⟩ |
      ⟨hk, h⟩ | ⟨hk, hw, h⟩ | ⟨hk, hv, h⟩ <;>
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
      simp only [List.mem_cons, List.not_mem_nil, or_false] at ha
      rcases ha with rfl | rfl | rfl <;> exact Or.inl ⟨rfl, hk, habove, hvalid, rfl⟩
  · obtain ⟨hi, h0, ho, hm, hx0, -⟩ := prune_end t id x a ha
    refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨prune_effects t id x a ha, hi,
      by rw [hi]; exact h0, ho, hm, x, find?_mem hx, hx0, ?_⟩)))))
    rw [prune_entries, find?_id hx]
    exact find?_removeAll_same _ _
  · rcases stepUnheld_cases t id with ⟨_, h'⟩ | ⟨habove, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      subst ha
      refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
        ⟨rfl, ?_, hn, habove⟩))))))))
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

/-- A step answers at most one effect, or only the requests for an Open's points. -/
theorem effects_one_or_asks (l : Limits) (t : Table) (e : TableEvent) :
    (stepTable l t e).2.length ≤ 1 ∨ ∀ a ∈ (stepTable l t e).2, a.kind = "ask_point" := by
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id, x, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ <;>
    rw [h]
  · simp
  · rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, -, -, -, heff⟩
    · rw [h']; simp
    · rw [h']; simp [emit]
    · rw [heff]
      right
      intro a ha
      simp only [List.mem_cons, List.not_mem_nil, or_false] at ha
      rcases ha with rfl | rfl | rfl <;> rfl
  · left
    unfold prune
    dsimp only
    split
    · simp
    · split
      · simp
      · simp [emitOutage]
  · rcases stepUnheld_cases t id with ⟨_, h'⟩ | ⟨_, h'⟩ <;> rw [h'] <;> simp [emit]
  · left
    unfold stepPoint
    split
    · split
      · simp [emit]
      · split
        · simp [emit]
        · split
          · simp [emitOutage]
          · simp
    · simp
  · rcases stepOwnerCheck_shape t e.ref with h' | ⟨x, _, _, h'⟩ <;> rw [h'] <;> simp [emit]
  · simp [emit]
  · simp [emit]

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
      ⟨hak, -⟩ | ⟨hak, -⟩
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
      (x.outage = 0 ∧ x' = { x with outage := (nextItem t.outage).item }) ∨
      x' = { x with ownerTold := true } := by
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
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id0, x0, _, _, h⟩ | ⟨id0, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ <;>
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
  · rcases stepPoint_cases t e.at_ e.ref e.point with h' | ⟨z, hz, h', -⟩ | ⟨z, hz, h', -⟩ |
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
      rcases put_case _ z { z with outage := (nextItem t.outage).item } hz hzid hx' with
          h1 | ⟨rfl, h1⟩
      · exact Or.inl h1
      · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hz0, h1⟩)))
  · rcases stepOwnerCheck_shape t e.ref with h' | ⟨z, hz, _, h'⟩ <;> rw [h'] at hx'
    · exact Or.inl (same _ rfl hx')
    · have hzid : z.id = e.ref := find?_id hz
      simp only [emit_entries] at hx'
      rcases put_case _ z { z with ownerTold := true } hz hzid hx' with h1 | ⟨rfl, h1⟩
      · exact Or.inl h1
      · exact Or.inr (Or.inr (Or.inr (Or.inr h1)))
  · exact Or.inl (same _ rfl hx')
  · exact Or.inl (same _ rfl hx')

/-- No step takes an act's mark off an entry that stays. -/
theorem actDone_step (l : Limits) (t : Table) (e : TableEvent) (id : ID) (k : String) (x x' : Entry)
    (hx : find? id t.entries = some x) (hx' : find? id (stepTable l t e).1.entries = some x')
    (hd : ActDone k x) : ActDone k x' := by
  have hmono : (x.workDue = true → x'.workDue = true) ∧ (x.ownerTold = true → x'.ownerTold = true) ∧
      (x.alerted = true → x'.alerted = true) ∧ (x.outage ≠ 0 → x'.outage ≠ 0) := by
    rcases entry_step_cases l t e id x x' hx hx' with rfl | rfl | rfl | ⟨h0, rfl⟩ | rfl
    · exact ⟨fun h => h, fun h => h, fun h => h, fun h => h⟩
    · exact ⟨fun _ => rfl, fun h => h, fun h => h, fun h => h⟩
    · exact ⟨fun h => h, fun h => h, fun _ => rfl, fun h => h⟩
    · exact ⟨fun h => h, fun h => h, fun h => h, fun h => absurd h0 h⟩
    · exact ⟨fun h => h, fun _ => rfl, fun h => h, fun h => h⟩
  rcases hd with ⟨hk, h⟩ | ⟨hk, h⟩ | ⟨hk, h⟩ | ⟨hk, h⟩
  · exact Or.inl ⟨hk, hmono.1 h⟩
  · exact Or.inr (Or.inl ⟨hk, hmono.2.1 h⟩)
  · exact Or.inr (Or.inr (Or.inl ⟨hk, hmono.2.2.1 h⟩))
  · exact Or.inr (Or.inr (Or.inr ⟨hk, hmono.2.2.2 h⟩))

/-- An entry marked by act `k` keeps the mark, or is gone, after any step. -/
theorem actDone_or_gone_step (l : Limits) (t : Table) (e : TableEvent) (k : String) (r : ID)
    (hinv : Inv t) (h : Gone t r ∨ ∃ x, find? r t.entries = some x ∧ ActDone k x) :
    Gone (stepTable l t e).1 r ∨ ∃ x, find? r (stepTable l t e).1.entries = some x ∧ ActDone k x := by
  rcases h with hg | ⟨x, hx, hd⟩
  · exact Or.inl (gone_step l t e r hg)
  · cases hy : find? r (stepTable l t e).1.entries with
    | some y => exact Or.inr ⟨y, rfl, actDone_step l t e r k x y hx hy hd⟩
    | none =>
      left
      refine ⟨hy, ?_⟩
      obtain ⟨h, hh, hle⟩ := hinv.2 x (find?_mem hx)
      rw [find?_id hx] at hh hle
      obtain ⟨h', hh', hle'⟩ := step_highestKept l t e _ _ h hh
      exact ⟨h', hh', Int64.le_trans hle hle'⟩

/-- From the empty table, an entry marked by an act keeps the mark at every later state of the
issue's run that holds it. -/
theorem actDone_persist (l : Limits) (evs : List (OutageRow × TableEvent)) (id : ID) (k : String)
    (x : Entry) (m : Nat) (hx : find? id (stateAt stepTable l evs m).entries = some x)
    (hd : ActDone k x) :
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
      exact actDone_persist l evs id k x m hx hd n y hy
    | some p =>
      obtain ⟨o, e⟩ := p
      rw [stateAt_succ _ _ _ _ _ _ hk] at hy
      cases hz : find? id (stateAt stepTable l evs (m + n)).entries with
      | some z =>
        exact actDone_step l { stateAt stepTable l evs (m + n) with outage := o } e id k z y hz hy
          (actDone_persist l evs id k x m hx hd n z hz)
      | none =>
        exfalso
        obtain ⟨-, -, habove, -⟩ :=
          created_step l { stateAt stepTable l evs (m + n) with outage := o } e id hz
            (by rw [hy]; simp)
        obtain ⟨h, hh, hle⟩ := (inv_state l evs m).2 x (find?_mem hx)
        rw [find?_id hx] at hh hle
        obtain ⟨h', hh', hle'⟩ := highest_from l evs m n _ _ _ hh
        have habove' : above (stateAt stepTable l evs (m + n)).highest id = true := habove
        simp only [above, hh', decide_eq_true_eq] at habove'
        exact Int64.not_lt.mpr (Int64.le_trans hle hle') habove'

/-- From the empty table, no two steps of an issue's run answer the same act of the same entry. -/
theorem act_once (l : Limits) (evs : List (OutageRow × TableEvent)) (i j : Nat) (a b : TableEffect)
    (hij : i < j) (ha : a ∈ effectsAt stepTable l evs i) (hb : b ∈ effectsAt stepTable l evs j)
    (hka : ActKind a.kind) (hkb : b.kind = a.kind) : b.ref ≠ a.ref := by
  intro href
  cases hei : evs[i]? with
  | none => rw [effectsAt_none _ _ _ _ hei] at ha; simp at ha
  | some pi =>
    obtain ⟨oi, ei⟩ := pi
    cases hej : evs[j]? with
    | none => rw [effectsAt_none _ _ _ _ hej] at hb; simp at hb
    | some pj =>
      obtain ⟨oj, ej⟩ := pj
      rw [effectsAt_some _ _ _ _ _ _ hei] at ha
      rw [effectsAt_some _ _ _ _ _ _ hej] at hb
      obtain ⟨-, x', -, hx', -, hdone⟩ := act_step l _ ei a ha hka
      rw [← stateAt_succ _ _ _ _ _ _ hei] at hx'
      have hkb' : ActKind b.kind := by rw [hkb]; exact hka
      obtain ⟨z, -, hz, -, hnot, -⟩ := act_step l _ ej b hb hkb'
      rw [href] at hz
      rw [hkb] at hnot
      have hzj : find? a.ref (stateAt stepTable l evs (i + 1 + (j - (i + 1)))).entries = some z := by
        rw [show i + 1 + (j - (i + 1)) = j by omega]
        exact hz
      exact hnot (actDone_persist l evs a.ref a.kind x' (i + 1) hx' hdone (j - (i + 1)) z hzj)

theorem effects_emitted : EffectsEmitted stepTable := by
  refine ⟨?_, ?_, ?_, ?_, effect_justified, act_count, act_once⟩
  · intro l t e x hk hp hx hdue hat
    rw [stepTable_point l t e hk, hp]
    simp [stepPoint, hx, hdue, hat, emit]
  · intro l t e x hk hx hdue htold
    have hs : stepTable l t e = stepOwnerCheck t e.ref := by simp [stepTable, hk]
    rw [hs]
    simp [stepOwnerCheck, hx, hdue, htold, emit]
  · intro l t e x hk hp hx hct hat
    have hw : ¬ pointAlert = pointWork := by decide
    rw [stepTable_point l t e hk, hp]
    simp [stepPoint, hx, hw, hct, hat, emit]
  · intro l t e x hk hp hx h0 hat
    rw [stepTable_point l t e hk, hp, stepPoint_join t e.at_ e.ref x hx hat h0]
    exact ⟨_, nextOutage_ne_zero _, rfl, by simp [emitOutage]⟩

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
    · exact Or.inr (Or.inl ⟨z, { z with workDue := true }, hz, hzid, rfl, rfl⟩)
    · split
      · exact Or.inr (Or.inr ⟨z, hz, rfl, rfl⟩)
      · split
        · exact Or.inr (Or.inl ⟨z, { z with outage := (nextItem t.outage).item }, hz, hzid, rfl,
            rfl⟩)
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
  rcases step_cases l t e with h | ⟨_, h⟩ | ⟨id0, x0, _, _, h⟩ | ⟨id0, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ <;> rw [h] at hx' ⊢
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

/-- From the empty table, an entry alerted at a state of an issue's run had its alert answered by
an earlier step. -/
theorem alerted_from (l : Limits) (evs : List (OutageRow × TableEvent)) (id : ID) :
    ∀ k x, find? id (stateAt stepTable l evs k).entries = some x → x.alerted = true →
      ∃ i, i < k ∧ ∃ a ∈ effectsAt stepTable l evs i, a.kind = "issue_alert" ∧ a.ref = id
  | 0, x, hx, _ => by simp [stateAt, runOf, Table.empty, find?] at hx
  | k + 1, x, hx, ha => by
    cases hk : evs[k]? with
    | none =>
      rw [stateAt_none _ _ _ _ hk] at hx
      obtain ⟨i, hi, h⟩ := alerted_from l evs id k x hx ha
      exact ⟨i, by omega, h⟩
    | some p =>
      obtain ⟨o, e⟩ := p
      rw [stateAt_succ _ _ _ _ _ _ hk] at hx
      rcases alerted_step l _ e id x hx ha with ⟨x0, hx0, ha0⟩ | ⟨a, hmem, hak, har⟩
      · obtain ⟨i, hi, h⟩ := alerted_from l evs id k x0 hx0 ha0
        exact ⟨i, by omega, h⟩
      · exact ⟨k, by omega, a, by rw [effectsAt_some _ _ _ _ _ _ hk]; exact hmem, hak, har⟩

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
theorem alertsOf_effectsAt_le (l : Limits) (evs : List (OutageRow × TableEvent)) (k : Nat) (id : ID) :
    alertsOf id (effectsAt stepTable l evs k) ≤ 1 := by
  cases hk : evs[k]? with
  | none => rw [effectsAt_none _ _ _ _ hk]; simp [alertsOf]
  | some p =>
    obtain ⟨o, e⟩ := p
    rw [effectsAt_some _ _ _ _ _ _ hk]
    exact Nat.le_trans (alertsOf_le _ _) (act_count l _ e "issue_alert" (by decide))

/-- Clause 2 of `alert_once` for one step. -/
theorem alert_effect_step (l : Limits) (t : Table) (e : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t e).2) (hk : a.kind = "issue_alert") :
    a.to = "" ∧ e.kind = "point" ∧ e.point = pointAlert ∧ a.ref = e.ref ∧
      ∃ x, find? e.ref t.entries = some x ∧ x.alertPoint ≤ e.at_ ∧ x.alerted = false := by
  have hj := effect_justified l t e a ha
  unfold EffectJustified at hj
  rcases hj with ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨-, hek, hp, href, hto, x, hx, hal, hat⟩ |
      ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨h1, -⟩
  · rw [hk] at h1; exact absurd h1 (by decide)
  · rw [hk] at h1; exact absurd h1 (by decide)
  · rw [hk] at h1; exact absurd h1 (by decide)
  · exact ⟨hto, hek, hp, href, x, hx, hat, hal⟩
  all_goals (rw [hk] at h1; exact absurd h1 (by decide))

/-! ## A project's runs -/

theorem obligation_open {e : TableEvent} (h : e.kind = "open") : e.obligation = openID e.open_ := by
  unfold TableEvent.obligation
  rw [ite_eq_left h]

theorem obligation_point {e : TableEvent} (h : e.kind = "point") : e.obligation = e.ref := by
  have h1 : ¬ ("point" = "open") := by decide
  have h2 : ¬ ("point" = "close") := by decide
  have h3 : ¬ ("point" = "moot") := by decide
  simp only [TableEvent.obligation, h, h1, h2, h3, ↓reduceIte]

theorem projectStep_issues (step : StepFn) (l : Limits) (route : ID → String) (p : Project)
    (e : TableEvent) (k : String) :
    (projectStep step l route p e).1.issues k =
      if k = route e.obligation then (step l (p.table (route e.obligation)) e).1.issuePart
      else p.issues k := rfl

theorem projectStep_outage (step : StepFn) (l : Limits) (route : ID → String) (p : Project)
    (e : TableEvent) :
    (projectStep step l route p e).1.outage = (step l (p.table (route e.obligation)) e).1.outage :=
  rfl

theorem projectStep_effects (step : StepFn) (l : Limits) (route : ID → String) (p : Project)
    (e : TableEvent) :
    (projectStep step l route p e).2 = (step l (p.table (route e.obligation)) e).2 := rfl

/-- The issue of the event's obligation holds the stepped table after the step. -/
theorem projectStep_table_same (step : StepFn) (l : Limits) (route : ID → String) (p : Project)
    (e : TableEvent) :
    (projectStep step l route p e).1.table (route e.obligation) =
      (step l (p.table (route e.obligation)) e).1 := by
  unfold Project.table
  rw [projectStep_issues, ite_eq_left rfl]
  rfl

/-- Every other issue keeps its table, beside the outage row the step wrote. -/
theorem projectStep_table_other (step : StepFn) (l : Limits) (route : ID → String) (p : Project)
    (e : TableEvent) (k : String) (hk : k ≠ route e.obligation) :
    (projectStep step l route p e).1.table k =
      { p.table k with outage := (step l (p.table (route e.obligation)) e).1.outage } := by
  unfold Project.table
  rw [projectStep_issues, ite_eq_right hk]
  rfl

theorem projectRunOf_append_single (step : StepFn) (l : Limits) (route : ID → String)
    (e : TableEvent) : ∀ (xs : List TableEvent) (p : Project),
      projectRunOf step l route p (xs ++ [e]) =
        (projectStep step l route (projectRunOf step l route p xs) e).1
  | [], _ => rfl
  | _ :: xs, _ => projectRunOf_append_single step l route e xs _

theorem projectStateAt_succ (step : StepFn) (l : Limits) (route : ID → String)
    (evs : List TableEvent) (k : Nat) (e : TableEvent) (h : evs[k]? = some e) :
    projectStateAt step l route evs (k + 1) =
      (projectStep step l route (projectStateAt step l route evs k) e).1 := by
  simp only [projectStateAt, List.take_add_one, h, Option.toList_some]
  exact projectRunOf_append_single step l route e _ _

theorem projectStateAt_none (step : StepFn) (l : Limits) (route : ID → String)
    (evs : List TableEvent) (k : Nat) (h : evs[k]? = none) :
    projectStateAt step l route evs (k + 1) = projectStateAt step l route evs k := by
  simp [projectStateAt, List.take_add_one, h]

theorem projectEffectsAt_some (step : StepFn) (l : Limits) (route : ID → String)
    (evs : List TableEvent) (i : Nat) (e : TableEvent) (h : evs[i]? = some e) :
    projectEffectsAt step l route evs i =
      (step l ((projectStateAt step l route evs i).table (route e.obligation)) e).2 := by
  simp only [projectEffectsAt, h]
  rfl

theorem projectEffectsAt_none (step : StepFn) (l : Limits) (route : ID → String)
    (evs : List TableEvent) (i : Nat) (h : evs[i]? = none) :
    projectEffectsAt step l route evs i = [] := by
  simp only [projectEffectsAt, h]

/-- What every state a project's run reaches keeps: each issue's table keeps `Inv`, each entry lives
in the table of its own issue, and the outage row agrees with every issue's entries. -/
def PInv (route : ID → String) (p : Project) : Prop :=
  (∀ k, Inv (p.table k)) ∧ (∀ k, ∀ x ∈ (p.issues k).entries, route x.id = k) ∧
    ProjectOutageInv p

theorem pinv_empty (route : ID → String) : PInv route Project.empty := by
  refine ⟨fun _ => inv_empty, fun k x hx => by simp [Project.empty, IssueTable.empty] at hx,
    fun k x hx => by simp [Project.empty, IssueTable.empty] at hx, List.nodup_nil,
    fun id => ?_, ?_⟩
  · simp [Project.empty, OutageRow.empty, IssueTable.empty]
  · simp [Project.empty, OutageRow.empty]

/-- In a state `PInv` holds of, the outage row agrees with each issue's table. -/
theorem pinv_outageInv {route : ID → String} {p : Project} (hp : PInv route p) (k : String) :
    OutageInv (p.table k) := by
  obtain ⟨hinv, hroute, ho1, ho2, ho3, ho4⟩ := hp
  refine ⟨fun x hx hx0 => ⟨ho1 k x hx hx0, (ho3 x.id).mpr ⟨k, x, hx, rfl, hx0⟩⟩,
    fun x hx hm => ?_, ho2, ho4⟩
  obtain ⟨k', z, hz, hzid, hz0⟩ := (ho3 x.id).mp hm
  have hk : k' = k := by
    rw [← hroute k' z hz, ← hroute k x hx, hzid]
  subst hk
  rw [eq_of_mem_nodup (hinv k').1 hx hz hzid.symm]
  exact hz0

/-- In a state `PInv` holds of, the identity a valid Open makes is no member. -/
theorem pinv_fresh {route : ID → String} {p : Project} (hp : PInv route p) (e : TableEvent) :
    e.kind = "open" → above (p.table (route e.obligation)).highest (openID e.open_) = true →
      openID e.open_ ∉ (p.table (route e.obligation)).outage.members := by
  intro hk ha hm
  obtain ⟨hinv, hroute, -, -, ho3, -⟩ := hp
  obtain ⟨k', z, hz, hzid, -⟩ := (ho3 _).mp hm
  have hk' : k' = route e.obligation := by
    rw [obligation_open hk, ← hzid, hroute k' z hz]
  subst hk'
  exact fresh_not_mem (hinv _).2 ha (List.mem_map.mpr ⟨z, hz, hzid⟩)

/-- A step leaves each entry of its issue in the table of its own issue. -/
theorem step_entries_route (l : Limits) (t : Table) (e : TableEvent) (route : ID → String)
    (k : String) (hk : route e.obligation = k) (hroute : ∀ x ∈ t.entries, route x.id = k) :
    ∀ x ∈ (stepTable l t e).1.entries, route x.id = k := by
  intro x hx
  cases hf : find? x.id t.entries with
  | some z => rw [← find?_id hf]; exact hroute z (find?_mem hf)
  | none =>
    have hs : find? x.id (stepTable l t e).1.entries ≠ none := by
      obtain ⟨y, hy⟩ := find?_some_of_mem hx rfl
      rw [hy]; simp
    obtain ⟨hko, hid, -, -⟩ := created_step l t e x.id hf hs
    rw [← hid, ← obligation_open hko, hk]

theorem inv_of_eq {t t' : Table} (hE : t'.entries = t.entries) (hH : t'.highest = t.highest)
    (h : Inv t) : Inv t' := by
  unfold Inv EpisodesBelow; rw [hE, hH]; exact h

/-- `PInv` after a step of issue `k`, from what the step keeps of the issue's table `t`. -/
theorem pinv_of_step (route : ID → String) (p p' : Project) (k : String) (t' : Table)
    (hp : PInv route p)
    (hI : ∀ k', p'.issues k' = if k' = k then t'.issuePart else p.issues k')
    (hO : p'.outage = t'.outage) (hInv' : Inv t') (hOI' : OutageInv t')
    (hframe : ∀ id, (∀ x ∈ (p.table k).entries, x.id ≠ id) →
      (id ∈ t'.outage.members ↔ id ∈ (p.table k).outage.members))
    (hnew : ∀ id ∈ t'.outage.members, (∃ x ∈ t'.entries, x.id = id) ∨
      ((∀ x ∈ (p.table k).entries, x.id ≠ id) ∧ id ∈ (p.table k).outage.members))
    (hrel : t'.outage.item = (p.table k).outage.item ∨ (p.table k).outage.item = 0 ∨
      t'.outage.members = [])
    (hroute' : ∀ x ∈ t'.entries, route x.id = k) : PInv route p' := by
  obtain ⟨hinv, hroute, ho1, ho2, ho3, ho4⟩ := hp
  have hE : ∀ k', (p'.issues k').entries = if k' = k then t'.entries else (p.issues k').entries := by
    intro k'; rw [hI k']; split <;> rfl
  have hH : ∀ k', (p'.issues k').highest = if k' = k then t'.highest else (p.issues k').highest := by
    intro k'; rw [hI k']; split <;> rfl
  have hnotin : ∀ k', k' ≠ k → ∀ x ∈ (p.issues k').entries, ∀ y ∈ (p.table k).entries,
      y.id ≠ x.id := by
    intro k' hk' x hx y hy hxy
    have h1 := hroute k y hy
    rw [hxy] at h1
    exact hk' ((hroute k' x hx).symm.trans h1)
  refine ⟨fun k' => ?_, fun k' x hx => ?_, fun k' x hx hx0 => ?_, by rw [hO]; exact hOI'.2.2.1,
    fun id => ?_, by rw [hO]; exact hOI'.2.2.2⟩
  · by_cases hk' : k' = k
    · exact inv_of_eq (t := t') (by show (p'.issues k').entries = _; rw [hE, ite_eq_left hk'])
        (by show (p'.issues k').highest = _; rw [hH, ite_eq_left hk']) hInv'
    · exact inv_of_eq (t := p.table k')
        (by show (p'.issues k').entries = _; rw [hE, ite_eq_right hk']; rfl)
        (by show (p'.issues k').highest = _; rw [hH, ite_eq_right hk']; rfl) (hinv k')
  · rw [hE k'] at hx
    split at hx
    · rename_i hk'
      rw [hk']; exact hroute' x hx
    · exact hroute k' x hx
  · rw [hO]
    rw [hE k'] at hx
    split at hx
    · exact (hOI'.1 x hx hx0).1
    · rename_i hk'
      have h1 : x.outage = p.outage.item := ho1 k' x hx hx0
      have hm : x.id ∈ p.outage.members := (ho3 x.id).mpr ⟨k', x, hx, rfl, hx0⟩
      have hm' : x.id ∈ t'.outage.members :=
        (hframe x.id (fun y hy => hnotin k' hk' x hx y hy)).mpr hm
      rcases hrel with h | h | h
      · rw [h]; exact h1
      · exact absurd (h1.trans h) hx0
      · rw [h] at hm'; simp at hm'
  · rw [hO]
    constructor
    · intro hm
      rcases hnew id hm with ⟨x, hx, hxid⟩ | ⟨hnot, hmold⟩
      · refine ⟨k, x, by rw [hE k, ite_eq_left rfl]; exact hx, hxid,
          hOI'.2.1 x hx (by rw [hxid]; exact hm)⟩
      · obtain ⟨k', x, hx, hxid, hx0⟩ := (ho3 id).mp hmold
        have hk' : k' ≠ k := by
          intro h
          subst h
          exact hnot x hx hxid
        exact ⟨k', x, by rw [hE k', ite_eq_right hk']; exact hx, hxid, hx0⟩
    · rintro ⟨k', x, hx, hxid, hx0⟩
      rw [hE k'] at hx
      split at hx
      · rw [← hxid]; exact (hOI'.1 x hx hx0).2
      · rename_i hk'
        have hm : id ∈ p.outage.members := (ho3 id).mpr ⟨k', x, hx, hxid, hx0⟩
        exact (hframe id (fun y hy hyid => hnotin k' hk' x hx y hy (hyid.trans hxid.symm))).mpr hm

theorem pinv_step (l : Limits) (route : ID → String) (p : Project) (e : TableEvent)
    (hp : PInv route p) : PInv route (projectStep stepTable l route p e).1 := by
  have hinv := hp.1 (route e.obligation)
  have hoi := pinv_outageInv hp (route e.obligation)
  exact pinv_of_step route p _ (route e.obligation)
    (stepTable l (p.table (route e.obligation)) e).1 hp
    (fun k' => projectStep_issues _ _ _ _ _ k') rfl (inv_step _ _ _ hinv)
    (outage_inv_step _ _ _ hinv hoi (pinv_fresh hp e))
    (fun id hid => members_frame l _ e id hid) (members_new l _ e hoi) (item_rel l _ e)
    (step_entries_route l _ e route _ rfl (hp.2.1 (route e.obligation)))

theorem pinv_run (l : Limits) (route : ID → String) : ∀ (evs : List TableEvent) (p : Project),
    PInv route p → PInv route (projectRunOf stepTable l route p evs)
  | [], _, h => h
  | e :: es, p, h => pinv_run l route es _ (pinv_step l route p e h)

theorem pinv_state (l : Limits) (route : ID → String) (evs : List TableEvent) (k : Nat) :
    PInv route (projectStateAt stepTable l route evs k) :=
  pinv_run l route _ _ (pinv_empty route)

/-- Every issue's table of a state a project's run reaches agrees with the outage row. -/
theorem outage_inv_run (l : Limits) (route : ID → String) (evs : List TableEvent) (k : String) :
    OutageInv ((projectRunOf stepTable l route Project.empty evs).table k) :=
  pinv_outageInv (pinv_run l route evs _ (pinv_empty route)) k

/-- A property of one issue's table that no outage row bears on and every step keeps holds of that
issue's table at every later state of a project's run. -/
theorem ptrack (l : Limits) (route : ID → String) (evs : List TableEvent) (k : String)
    (Q : Table → Prop) (hQo : ∀ t o, Q t → Q { t with outage := o })
    (hQs : ∀ t e, Inv t → Q t → Q (stepTable l t e).1) (m : Nat)
    (h0 : Q ((projectStateAt stepTable l route evs m).table k)) :
    ∀ n, Q ((projectStateAt stepTable l route evs (m + n)).table k)
  | 0 => h0
  | n + 1 => by
    rw [← Nat.add_assoc]
    have ih := ptrack l route evs k Q hQo hQs m h0 n
    cases hk : evs[m + n]? with
    | none => rw [projectStateAt_none _ _ _ _ _ hk]; exact ih
    | some e =>
      rw [projectStateAt_succ _ _ _ _ _ e hk]
      by_cases hke : k = route e.obligation
      · rw [hke] at ih ⊢
        rw [projectStep_table_same]
        exact hQs _ e ((pinv_state l route evs (m + n)).1 _) ih
      · rw [projectStep_table_other _ _ _ _ _ _ hke]
        exact hQo _ _ ih

/-- `ProjectOutageHolds` (c): an entry in an item stays in the open item at every later state of the
project's run that holds it. -/
theorem project_outage_stays (l : Limits) (route : ID → String) (evs : List TableEvent) (i : Nat)
    (ev : TableEvent) (x : Entry) (hev : evs[i]? = some ev) (hk : ev.kind = "point")
    (hp : ev.point = pointOutage)
    (hx : find? ev.ref ((projectStateAt stepTable l route evs i).table (route ev.ref)).entries =
      some x)
    (hat : x.outagePoint ≤ ev.at_) :
    ∀ k y, i < k →
      find? ev.ref ((projectStateAt stepTable l route evs k).table (route ev.ref)).entries = some y →
      y.outage ≠ 0 ∧ y.outage = (projectStateAt stepTable l route evs k).outage.item := by
  intro k y hik hy
  have hr : route ev.obligation = route ev.ref := by rw [obligation_point hk]
  let Q : Table → Prop := fun t =>
    Gone t ev.ref ∨ ∃ y, find? ev.ref t.entries = some y ∧ y.outage ≠ 0
  have h1 : Q ((projectStateAt stepTable l route evs (i + 1)).table (route ev.ref)) := by
    rw [projectStateAt_succ _ _ _ _ _ _ hev, ← hr, projectStep_table_same]
    rw [← hr] at hx
    obtain ⟨x', hx', -, hout⟩ := outage_point_lands l _ ev x hk hp hx hat
    exact Or.inr ⟨x', hx', hout⟩
  have htk := ptrack l route evs (route ev.ref) Q (fun _ _ h => h)
    (fun t e hinv h => by
      rcases h with hg | ⟨y, hy, hy0⟩
      · exact Or.inl (gone_step l t e ev.ref hg)
      · rcases persist_step l t e ev.ref y hinv hy with ⟨y', hy', -, hout⟩ | hg
        · exact Or.inr ⟨y', hy', by rw [hout hy0]; exact hy0⟩
        · exact Or.inl hg)
    (i + 1) h1 (k - (i + 1))
  rw [show i + 1 + (k - (i + 1)) = k by omega] at htk
  have hy0 : y.outage ≠ 0 := by
    rcases htk with ⟨hn, -⟩ | ⟨y', hy', hout⟩
    · rw [hn] at hy; cases hy
    · rw [hy] at hy'; cases hy'; exact hout
  exact ⟨hy0, (pinv_state l route evs k).2.2.1 _ y (find?_mem hy) hy0⟩

theorem project_outage_holds : ProjectOutageHolds stepTable := by
  refine ⟨fun l route evs => pinv_run l route evs _ (pinv_empty route) |>.2.2,
    project_outage_stays, ?_, ?_, ?_⟩
  · intro l route evs i a ha hk
    cases hi : evs[i]? with
    | none => rw [projectEffectsAt_none _ _ _ _ _ hi] at ha; simp at ha
    | some e =>
      rw [projectEffectsAt_some _ _ _ _ _ _ hi] at ha
      obtain ⟨id, x, h⟩ := outage_end_from_prune l _ e a ha hk
      rw [h] at ha
      obtain ⟨hi', h0, ho, -, -⟩ := prune_end _ id x a ha
      have hai : a.item ≠ 0 := by rw [hi']; exact h0
      have ho' : (projectStateAt stepTable l route evs (i + 1)).outage.item = 0 := by
        rw [projectStateAt_succ _ _ _ _ _ _ hi, projectStep_outage, h]; exact ho
      refine ⟨hi', hai, by rw [ho']; exact fun h' => hai h'.symm, ?_⟩
      intro k y hy hyo
      have hy0 : y.outage ≠ 0 := by rw [hyo]; exact hai
      have := (pinv_state l route evs (i + 1)).2.2.1 k y hy hy0
      rw [ho'] at this
      exact hy0 this
  · intro l route evs i hi h0 hne
    obtain ⟨e, he⟩ : ∃ e, evs[i]? = some e := ⟨evs[i], List.getElem?_eq_getElem hi⟩
    rw [projectStateAt_succ _ _ _ _ _ _ he, projectStep_outage] at hne
    obtain ⟨-, -, -, -, -, -, hI, -, a, ha, hak, hai⟩ :=
      item_change_prune l _ e h0 hne
    refine ⟨fun k y hy hyo => ?_, a, by rw [projectEffectsAt_some _ _ _ _ _ _ he]; exact ha, hak, hai⟩
    have hy0 : y.outage ≠ 0 := by rw [hyo]; exact h0
    have := (pinv_state l route evs (i + 1)).2.2.1 k y hy hy0
    rw [projectStateAt_succ _ _ _ _ _ _ he, projectStep_outage, hI] at this
    exact hy0 this
  · intro l route evs i hi h0 _ hnone
    obtain ⟨e, he⟩ : ∃ e, evs[i]? = some e := ⟨evs[i], List.getElem?_eq_getElem hi⟩
    have hne : (projectStateAt stepTable l route evs (i + 1)).outage.item ≠
        (projectStateAt stepTable l route evs i).outage.item := by
      intro heq
      have hP := (pinv_state l route evs (i + 1)).2.2
      have hm : (projectStateAt stepTable l route evs (i + 1)).outage.members ≠ [] := by
        intro hm
        exact h0 (heq ▸ hP.2.2.2.mpr hm)
      obtain ⟨id, hid⟩ := List.exists_mem_of_ne_nil _ hm
      obtain ⟨k, y, hy, -, hy0⟩ := (hP.2.2.1 id).mp hid
      exact hnone k y hy ((hP.1 k y hy hy0).trans heq)
    rw [projectStateAt_succ _ _ _ _ _ _ he, projectStep_outage] at hne ⊢
    obtain ⟨-, -, -, -, -, -, hI, -, a, ha, hak, hai⟩ :=
      item_change_prune l _ e h0 hne
    exact ⟨hI, a, by rw [projectEffectsAt_some _ _ _ _ _ _ he]; exact ha, hak, hai⟩

/-- An alert of `r` at a project's step is of `r`'s own table, which holds `r` not yet alerted
before the step and alerted after it. -/
theorem palert_step (l : Limits) (route : ID → String) (evs : List TableEvent) (j : Nat)
    (a : TableEffect) (ha : a ∈ projectEffectsAt stepTable l route evs j)
    (hk : a.kind = "issue_alert") :
    ∃ x x', find? a.ref ((projectStateAt stepTable l route evs j).table (route a.ref)).entries =
        some x ∧
      find? a.ref ((projectStateAt stepTable l route evs (j + 1)).table (route a.ref)).entries =
        some x' ∧
      ¬ ActDone "issue_alert" x ∧ ActDone "issue_alert" x' := by
  cases hj : evs[j]? with
  | none => rw [projectEffectsAt_none _ _ _ _ _ hj] at ha; simp at ha
  | some e =>
    rw [projectEffectsAt_some _ _ _ _ _ _ hj] at ha
    obtain ⟨-, hek, -, href, -⟩ := alert_effect_step l _ e a ha hk
    have hr : route e.obligation = route a.ref := by rw [obligation_point hek, href]
    obtain ⟨x, x', hx, hx', hnd, hd⟩ := act_step l _ e a ha (by rw [hk]; decide)
    rw [hk] at hnd hd
    refine ⟨x, x', ?_, ?_, hnd, hd⟩
    · rw [← hr]; exact hx
    · rw [projectStateAt_succ _ _ _ _ _ _ hj, ← hr, projectStep_table_same]; exact hx'

/-- From the empty project, an entry alerted at a state had its alert answered by an earlier step of
the project's run. -/
theorem palerted_from (l : Limits) (route : ID → String) (evs : List TableEvent) (r : ID) :
    ∀ k x, find? r ((projectStateAt stepTable l route evs k).table (route r)).entries = some x →
      x.alerted = true →
      ∃ i, i < k ∧ ∃ a ∈ projectEffectsAt stepTable l route evs i,
        a.kind = "issue_alert" ∧ a.ref = r
  | 0, x, hx, _ => by
    simp [projectStateAt, projectRunOf, Project.empty, Project.table, IssueTable.empty, find?] at hx
  | k + 1, x, hx, ha => by
    cases hk : evs[k]? with
    | none =>
      rw [projectStateAt_none _ _ _ _ _ hk] at hx
      obtain ⟨i, hi, h⟩ := palerted_from l route evs r k x hx ha
      exact ⟨i, by omega, h⟩
    | some e =>
      rw [projectStateAt_succ _ _ _ _ _ _ hk] at hx
      by_cases hre : route r = route e.obligation
      · rw [hre, projectStep_table_same] at hx
        rcases alerted_step l _ e r x hx ha with ⟨x0, hx0, ha0⟩ | ⟨a, hmem, hak, har⟩
        · rw [← hre] at hx0
          obtain ⟨i, hi, h⟩ := palerted_from l route evs r k x0 hx0 ha0
          exact ⟨i, by omega, h⟩
        · exact ⟨k, by omega, a, by rw [projectEffectsAt_some _ _ _ _ _ _ hk]; exact hmem, hak,
            har⟩
      · rw [projectStep_table_other _ _ _ _ _ _ hre] at hx
        obtain ⟨i, hi, h⟩ := palerted_from l route evs r k x hx ha
        exact ⟨i, by omega, h⟩

/-- From the empty project, an entry marked by an act keeps the mark at every later state that holds
it. -/
theorem pactDone_persist (l : Limits) (route : ID → String) (evs : List TableEvent) (r : ID)
    (kd : String) (m : Nat) (x : Entry)
    (hx : find? r ((projectStateAt stepTable l route evs m).table (route r)).entries = some x)
    (hd : ActDone kd x) :
    ∀ n y, find? r ((projectStateAt stepTable l route evs (m + n)).table (route r)).entries =
      some y → ActDone kd y := by
  intro n y hy
  have hp := ptrack l route evs (route r)
    (fun t => Gone t r ∨ ∃ y, find? r t.entries = some y ∧ ActDone kd y) (fun _ _ h => h)
    (fun t e hinv h => actDone_or_gone_step l t e kd r hinv h) m (Or.inr ⟨x, hx, hd⟩) n
  rcases hp with ⟨hn, -⟩ | ⟨y', hy', hd'⟩
  · rw [hn] at hy; cases hy
  · rw [hy] at hy'; cases hy'; exact hd'

/-- From the empty project, no two steps answer an alert of the same entry. -/
theorem palert_once (l : Limits) (route : ID → String) (evs : List TableEvent) (i j : Nat)
    (a b : TableEffect) (hij : i < j) (ha : a ∈ projectEffectsAt stepTable l route evs i)
    (hb : b ∈ projectEffectsAt stepTable l route evs j) (hak : a.kind = "issue_alert")
    (hbk : b.kind = "issue_alert") : b.ref ≠ a.ref := by
  intro href
  obtain ⟨-, x', -, hx', -, hd⟩ := palert_step l route evs i a ha hak
  obtain ⟨z, -, hz, -, hnd, -⟩ := palert_step l route evs j b hb hbk
  rw [href] at hz
  exact hnd (pactDone_persist l route evs a.ref "issue_alert" (i + 1) x' hx' hd (j - (i + 1)) z
    (by rw [show i + 1 + (j - (i + 1)) = j by omega]; exact hz))

theorem palertsOf_le (l : Limits) (route : ID → String) (evs : List TableEvent) (k : Nat) (id : ID) :
    alertsOf id (projectEffectsAt stepTable l route evs k) ≤ 1 := by
  cases hk : evs[k]? with
  | none => rw [projectEffectsAt_none _ _ _ _ _ hk]; simp [alertsOf]
  | some e =>
    rw [projectEffectsAt_some _ _ _ _ _ _ hk]
    exact Nat.le_trans (alertsOf_le _ _) (act_count l _ e "issue_alert" (by decide))

theorem alert_once : AlertOnce stepTable := by
  refine ⟨?_, alert_effect_step, ?_, ?_⟩
  · intro l t e a ha
    have hj := effect_justified l t e a ha
    unfold EffectJustified at hj
    rcases hj with ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ |
        ⟨hk, -⟩ | ⟨hk, -⟩ <;>
      rw [hk] <;> decide
  · intro l evs i o ev x hev hk hp hx hat
    have hex : ∃ k, k ≤ i ∧ ∃ a ∈ effectsAt stepTable l evs k,
        a.kind = "issue_alert" ∧ a.ref = ev.ref := by
      cases hal : x.alerted with
      | false =>
        have hs := effects_emitted.2.2.1 l { stateAt stepTable l evs i with outage := o } ev x hk hp
          hx hal hat
        let a : TableEffect :=
          { id := (stateAt stepTable l evs i).lastEffect + 1, kind := "issue_alert", ref := ev.ref }
        have hmem : a ∈ effectsAt stepTable l evs i := by
          rw [effectsAt_some _ _ _ _ _ _ hev, hs]
          exact List.mem_singleton_self _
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
    · exact act_once l evs k' k b a hlt hb ha (by rw [hbk]; decide) (by rw [hak, hbk])
        (by rw [har, hbr])
    · exact act_once l evs k k' a b hgt ha hb (by rw [hak]; decide) (by rw [hbk, hak])
        (by rw [hbr, har])
  · intro l route evs i ev x hev hk hp hx hat
    have hr : route ev.obligation = route ev.ref := by rw [obligation_point hk]
    have hex : ∃ k, k ≤ i ∧ ∃ a ∈ projectEffectsAt stepTable l route evs k,
        a.kind = "issue_alert" ∧ a.ref = ev.ref := by
      cases hal : x.alerted with
      | false =>
        rw [← hr] at hx
        have hs := effects_emitted.2.2.1 l _ ev x hk hp hx hal hat
        let a : TableEffect :=
          { id := ((projectStateAt stepTable l route evs i).table (route ev.obligation)).lastEffect + 1,
            kind := "issue_alert", ref := ev.ref }
        have hmem : a ∈ projectEffectsAt stepTable l route evs i := by
          rw [projectEffectsAt_some _ _ _ _ _ _ hev, hs]
          exact List.mem_singleton_self _
        exact ⟨i, Nat.le_refl _, a, hmem, rfl, rfl⟩
      | true =>
        obtain ⟨k, hki, h⟩ := palerted_from l route evs ev.ref i x hx hal
        exact ⟨k, Nat.le_of_lt hki, h⟩
    obtain ⟨k, hki, a, ha, hak, har⟩ := hex
    refine ⟨k, hki, Nat.le_antisymm (palertsOf_le l route evs k ev.ref)
      (alertsOf_pos ha hak har), ?_⟩
    intro k' hk'
    apply alertsOf_zero
    intro b hb hbk hbr
    rcases Nat.lt_or_gt_of_ne hk' with hlt | hgt
    · exact palert_once l route evs k' k b a hlt hb ha hbk hak (by rw [har, hbr])
    · exact palert_once l route evs k k' a b hgt ha hb hak hbk (by rw [hbr, har])

theorem notice_discharge : NoticeDischarge stepTable := by
  intro l t e id x hn hx hgone
  rcases kept_step l t e id x hx with ⟨x', hx', _, _, _⟩ | ⟨_, hp⟩
  · rw [hgone] at hx'
    cases hx'
  · have hid := find?_id hx
    rcases hp with ⟨_, _, hvalid⟩ | ⟨hk, hm, hw⟩
    · rw [hid, hn] at hvalid
      simp [validOutcome] at hvalid
    · exact ⟨hk, by simpa [hid] using hm, (withdrawing_iff_leaf _).mp hw⟩

/-! ## Point keys -/

/-- Only a valid Open above its Highest asks for its points, which raises its Highest to it. -/
theorem ask_step (l : Limits) (t : Table) (e : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t e).2) (hk : a.kind = "ask_point") :
    e.kind = "open" ∧ a.ref = openID e.open_ ∧ above t.highest (openID e.open_) = true ∧
      highestOf e.open_.kind e.open_.subject (stepTable l t e).1.highest = some e.open_.episode := by
  have hj := effect_justified l t e a ha
  unfold EffectJustified at hj
  rcases hj with ⟨-, hek, habove, hvalid, href⟩ | ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨h1, -⟩ |
      ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨h1, -⟩
  · obtain ⟨x, -, -, -, -, -, -, -, -, -, -, -, -, hh, -⟩ :=
      obligation_created.1 l t e hek habove hvalid
    exact ⟨hek, href, habove, hh⟩
  all_goals (rw [hk] at h1; exact absurd h1 (by decide))

/-- The `ask_point` effects of a list asking point `p` of `id` are at most those of point `p`. -/
theorem asksOf_le_points (id : ID) (p : String) (effs : List TableEffect) :
    asksOf id p effs ≤ (effs.map (·.point)).count p := by
  unfold asksOf
  rw [List.count_eq_countP, List.countP_map]
  apply List.countP_mono_left
  intro a _ h
  simp only [Bool.and_eq_true, beq_iff_eq] at h
  simp [h.2]

/-- A step asks each point of each obligation at most once. -/
theorem asks_le (l : Limits) (t : Table) (e : TableEvent) (id : ID) (p : String) :
    asksOf id p (stepTable l t e).2 ≤ 1 := by
  by_cases hk : e.kind = "open"
  · rw [stepTable_open l t e hk]
    rcases stepOpen_cases l t e.at_ e.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, _, _, _, heff⟩
    · rw [h']; simp [asksOf]
    · rw [h']; exact Nat.le_trans List.countP_le_length (by simp [emit])
    · rw [heff]
      refine Nat.le_trans (asksOf_le_points id p _) ?_
      have hnd : [pointWork, pointAlert, pointOutage].Nodup := by decide
      exact List.nodup_iff_count.mp hnd p
  · have h0 : asksOf id p (stepTable l t e).2 = 0 := by
      unfold asksOf
      apply List.countP_eq_zero.mpr
      intro a ha hp
      simp only [Bool.and_eq_true, beq_iff_eq] at hp
      exact hk (ask_step l t e a ha hp.1.1).1
    omega

/-- An `ask_point` of a project's step answers an Open of its own table, above its Highest before
the step, which raises it to the identity's episode. -/
theorem pask_step (l : Limits) (route : ID → String) (evs : List TableEvent) (j : Nat)
    (a : TableEffect) (ha : a ∈ projectEffectsAt stepTable l route evs j)
    (hk : a.kind = "ask_point") :
    above ((projectStateAt stepTable l route evs j).table (route a.ref)).highest a.ref = true ∧
      highestOf a.ref.kind a.ref.subject
        ((projectStateAt stepTable l route evs (j + 1)).table (route a.ref)).highest =
          some a.ref.episode := by
  cases hj : evs[j]? with
  | none => rw [projectEffectsAt_none _ _ _ _ _ hj] at ha; simp at ha
  | some e =>
    rw [projectEffectsAt_some _ _ _ _ _ _ hj] at ha
    obtain ⟨hek, href, habove, hh⟩ := ask_step l _ e a ha hk
    have hr : route e.obligation = route a.ref := by rw [obligation_open hek, href]
    refine ⟨?_, ?_⟩
    · rw [← hr, href]; exact habove
    · rw [projectStateAt_succ _ _ _ _ _ _ hj, ← hr, projectStep_table_same, href]; exact hh

/-- From the empty project, no two steps ask a point of the same obligation. -/
theorem pask_once (l : Limits) (route : ID → String) (evs : List TableEvent) (i j : Nat)
    (a b : TableEffect) (hij : i < j) (ha : a ∈ projectEffectsAt stepTable l route evs i)
    (hb : b ∈ projectEffectsAt stepTable l route evs j) (hak : a.kind = "ask_point")
    (hbk : b.kind = "ask_point") (href : b.ref = a.ref) : False := by
  obtain ⟨-, hh⟩ := pask_step l route evs i a ha hak
  obtain ⟨habove, -⟩ := pask_step l route evs j b hb hbk
  rw [href] at habove
  have hp := ptrack l route evs (route a.ref)
    (fun t => ∃ h, highestOf a.ref.kind a.ref.subject t.highest = some h ∧ a.ref.episode ≤ h)
    (fun _ _ h => h)
    (fun t e _ h => by
      obtain ⟨h0, hh0, hle⟩ := h
      obtain ⟨h', hh', hle'⟩ := step_highestKept l t e _ _ _ hh0
      exact ⟨h', hh', Int64.le_trans hle hle'⟩)
    (i + 1) ⟨_, hh, Int64.le_rfl⟩ (j - (i + 1))
  rw [show i + 1 + (j - (i + 1)) = j by omega] at hp
  obtain ⟨h', hh', hle⟩ := hp
  simp only [above, hh', decide_eq_true_eq] at habove
  exact Int64.not_lt.mpr hle habove

theorem project_point_keys : ProjectPointKeys stepTable := by
  intro l route evs i j id p hi hj
  have one : ∀ k, 0 < asksOf id p (projectEffectsAt stepTable l route evs k) →
      ∃ a ∈ projectEffectsAt stepTable l route evs k, a.kind = "ask_point" ∧ a.ref = id := by
    intro k hk
    obtain ⟨a, ha, hp⟩ := List.countP_pos_iff.mp hk
    simp only [Bool.and_eq_true, beq_iff_eq] at hp
    exact ⟨a, ha, hp.1.1, hp.1.2⟩
  obtain ⟨a, ha, hak, har⟩ := one i hi
  obtain ⟨b, hb, hbk, hbr⟩ := one j hj
  have hij : i = j := by
    rcases Nat.lt_trichotomy i j with h | h | h
    · exact (pask_once l route evs i j a b h ha hb hak hbk (by rw [har, hbr])).elim
    · exact h
    · exact (pask_once l route evs j i b a h hb ha hbk hak (by rw [har, hbr])).elim
  subst hij
  refine ⟨rfl, Nat.le_antisymm ?_ hi⟩
  cases hk : evs[i]? with
  | none => rw [projectEffectsAt_none _ _ _ _ _ hk]; simp [asksOf]
  | some e => rw [projectEffectsAt_some _ _ _ _ _ _ hk]; exact asks_le l _ e id p

/-! ## Effect ids -/

theorem nextIds_append (L : EffectID) : ∀ (xs ys : List EffectID),
    nextIds L (xs ++ ys) = (nextIds L xs).bind fun m => nextIds m ys
  | [], _ => rfl
  | x :: xs, ys => by
    simp only [List.cons_append, nextIds]
    split
    · rename_i h; subst h; exact nextIds_append _ xs ys
    · rfl

theorem toInt_add_small (a b : Int64) (hb0 : 0 ≤ b.toInt)
    (h : a.toInt + b.toInt ≤ Int64.maxValue.toInt) : (a + b).toInt = a.toInt + b.toInt := by
  rw [Int64.toInt_add]
  have ha := Int64.le_toInt a
  rw [Int64.toInt_maxValue] at h
  apply Int.bmod_eq_of_le <;> omega

/-- Below the largest `Int64`, a chain from `L` counts up over the integers. -/
theorem nextIds_toInt : ∀ (ids : List EffectID) (L L' : EffectID), nextIds L ids = some L' →
    L.toInt + ids.length ≤ Int64.maxValue.toInt →
    L'.toInt = L.toInt + ids.length ∧ ids.Pairwise (· < ·) ∧
      ∀ id ∈ ids, L.toInt < id.toInt ∧ id.toInt ≤ L'.toInt
  | [], L, L', h, _ => by
    simp only [nextIds, Option.some.injEq] at h
    subst h
    simp
  | id :: ids, L, L', h, hb => by
    simp only [nextIds] at h
    split at h
    · rename_i hid
      subst hid
      have hm : L.toInt + 1 ≤ Int64.maxValue.toInt := by simp only [List.length_cons] at hb; omega
      have h1 : (L + 1).toInt = L.toInt + 1 := toInt_add_small L 1 (by decide) (by simpa using hm)
      obtain ⟨hL', hp, hall⟩ := nextIds_toInt ids (L + 1) L' h
        (by rw [h1]; simp only [List.length_cons] at hb; omega)
      refine ⟨by rw [hL', h1]; simp only [List.length_cons]; omega,
        List.pairwise_cons.mpr ⟨fun b hb' => Int64.lt_iff_toInt_lt.mpr (hall b hb').1, hp⟩, ?_⟩
      intro b hb'
      rcases List.mem_cons.mp hb' with rfl | hb'
      · rw [h1, hL', h1]; omega
      · obtain ⟨h2, h3⟩ := hall b hb'
        rw [h1] at h2
        exact ⟨by omega, h3⟩
    · cases h

/-- A step's effects but the outage item's take the next ids of the issue's counter, and its
`outage_join` and `outage_end` the next of the outage row's. -/
theorem effect_ids_step (l : Limits) (t : Table) (e : TableEvent) :
    nextIds t.lastEffect (((stepTable l t e).2.filter (fun a => !isOutageEffect a)).map (·.id)) =
        some (stepTable l t e).1.lastEffect ∧
      nextIds t.outage.lastEffect (((stepTable l t e).2.filter isOutageEffect).map (·.id)) =
        some (stepTable l t e).1.outage.lastEffect := by
  rcases step_cases l t e with h | ⟨-, h⟩ | ⟨id, x, -, -, h⟩ | ⟨id, -, -, h⟩ | ⟨-, h⟩ | ⟨-, h⟩ |
      ⟨-, -, h⟩ | ⟨-, -, h⟩ <;> rw [h]
  · exact ⟨rfl, rfl⟩
  · unfold stepOpen
    by_cases ha : above t.highest (openID e.open_) = true
    · by_cases hc : e.open_.until = 0 ∧ (l.work e.open_.workLimit).snd = false
      · simp only [ha, hc, ↓reduceIte, and_self]
        simp [emit, nextIds, isOutageEffect]
      · simp only [ha, hc, ↓reduceIte]
        simp [emit, nextIds, isOutageEffect]
    · simp only [ha, Bool.false_eq_true, ↓reduceIte]
      exact ⟨rfl, rfl⟩
  · unfold prune
    dsimp only
    split
    · exact ⟨rfl, rfl⟩
    · split
      · exact ⟨rfl, rfl⟩
      · simp [emitOutage, nextIds, isOutageEffect]
  · unfold stepUnheld
    split
    · simp [emit, nextIds, isOutageEffect]
    · exact ⟨rfl, rfl⟩
  · unfold stepPoint
    split
    · repeat' split
      all_goals simp [emit, emitOutage, nextIds, isOutageEffect]
    · exact ⟨rfl, rfl⟩
  · unfold stepOwnerCheck
    split
    · split
      · simp [emit, nextIds, isOutageEffect]
      · exact ⟨rfl, rfl⟩
    · exact ⟨rfl, rfl⟩
  · simp [emit, nextIds, isOutageEffect]
  · simp [emit, nextIds, isOutageEffect]

/-- Over an issue's first `k` steps from the empty table, the issue's ids chain from 0 to its
counter. -/
theorem issue_chain (l : Limits) (evs : List (OutageRow × TableEvent)) : ∀ k, k ≤ evs.length →
    nextIds 0 ((List.range k).flatMap fun i =>
        ((effectsAt stepTable l evs i).filter (fun a => !isOutageEffect a)).map (·.id)) =
      some (stateAt stepTable l evs k).lastEffect
  | 0, _ => rfl
  | k + 1, hk => by
    obtain ⟨⟨o, e⟩, he⟩ : ∃ p, evs[k]? = some p := ⟨evs[k], List.getElem?_eq_getElem (by omega)⟩
    rw [List.range_succ, List.flatMap_append, nextIds_append, issue_chain l evs k (by omega)]
    simp only [List.flatMap_cons, List.flatMap_nil, List.append_nil, Option.bind_some]
    rw [effectsAt_some _ _ _ _ _ _ he, stateAt_succ _ _ _ _ _ _ he]
    exact (effect_ids_step l { stateAt stepTable l evs k with outage := o } e).1

/-- Over a project's first `k` steps from the empty project, the outage ids chain from 0 to the
outage row's counter. -/
theorem project_chain (l : Limits) (route : ID → String) (evs : List TableEvent) :
    ∀ k, k ≤ evs.length →
      nextIds 0 ((List.range k).flatMap fun i =>
          ((projectEffectsAt stepTable l route evs i).filter isOutageEffect).map (·.id)) =
        some (projectStateAt stepTable l route evs k).outage.lastEffect
  | 0, _ => rfl
  | k + 1, hk => by
    obtain ⟨e, he⟩ : ∃ e, evs[k]? = some e := ⟨evs[k], List.getElem?_eq_getElem (by omega)⟩
    rw [List.range_succ, List.flatMap_append, nextIds_append, project_chain l route evs k (by omega)]
    simp only [List.flatMap_cons, List.flatMap_nil, List.append_nil, Option.bind_some]
    rw [projectEffectsAt_some _ _ _ _ _ _ he, projectStateAt_succ _ _ _ _ _ _ he, projectStep_outage]
    exact (effect_ids_step l
      ((projectStateAt stepTable l route evs k).table (route e.obligation)) e).2

theorem ids_up (ids : List EffectID) (L : EffectID) (h : nextIds 0 ids = some L)
    (hb : (ids.length : Int) ≤ Int64.maxValue.toInt) :
    ids.Pairwise (· < ·) ∧ ∀ id ∈ ids, 0 < id := by
  have h0 : (0 : Int64).toInt = 0 := by decide
  obtain ⟨-, hP, hB⟩ := nextIds_toInt ids 0 L h (by rw [h0]; omega)
  refine ⟨hP, fun id hid => Int64.lt_iff_toInt_lt.mpr ?_⟩
  rw [h0]
  have := (hB id hid).1
  rw [h0] at this
  exact this

theorem effect_ids : EffectIds stepTable := by
  refine ⟨fun l t e => (effect_ids_step l t e).1, fun l t e => (effect_ids_step l t e).2,
    fun l evs hb => ?_, fun l route evs hb => ?_⟩
  · exact ids_up _ _ (issue_chain l evs evs.length (Nat.le_refl _)) hb
  · exact ids_up _ _ (project_chain l route evs evs.length (Nat.le_refl _)) hb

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
/-- info: 'Daemon.notice_discharge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms notice_discharge
/--
info: 'Daemon.project_outage_holds' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms project_outage_holds
/-- info: 'Daemon.outage_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms outage_frame
/--
info: 'Daemon.project_point_keys' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms project_point_keys
/-- info: 'Daemon.effect_ids' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms effect_ids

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
