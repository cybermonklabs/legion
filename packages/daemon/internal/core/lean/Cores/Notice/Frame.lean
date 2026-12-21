import Cores.Notice.Lemmas

/-!
# The notice core's frame: the holders an effect needs, where a notice may wait, one notice per id
-/

namespace Notice

theorem holderOf_congr {σ σ' : State} (h1 : σ.holders = σ'.holders)
    (h2 : σ.controller = σ'.controller) (t : Target) : holderOf σ t = holderOf σ' t := by
  cases t <;> simp [holderOf, h1, h2]

theorem holderOf_step (l : Limits) (s : State) (e : Event) (t : Target) :
    holderOf (step l s e).1 t = holderOf (mid l s e).1 t := holderOf_congr rfl rfl t

theorem mayWait_congr {σ σ' : State} (h1 : σ.holders = σ'.holders)
    (h2 : σ.controller = σ'.controller) (t : Target) (k : Kind) : MayWait σ t k ↔ MayWait σ' t k := by
  cases t <;> simp [MayWait, holderOf_congr h1 h2]

theorem canSend_congr {σ σ' : State} (h1 : σ.holders = σ'.holders)
    (h2 : σ.controller = σ'.controller) (x : Notice) : canSend σ x = canSend σ' x := by
  simp [canSend, holderOf_congr h1 h2]

theorem mem_holderStarts {ns : List Notice} {t : Target} {h : Holder} {g : Effect}
    (hg : g ∈ holderStarts ns t h) :
    (h.forTarget t).startable = true ∧ ∃ x ∈ ns, x.target = t ∧ x.kind.liveOnly = false ∧
      g = .start x.id t := by
  unfold holderStarts at hg
  split at hg
  · rename_i hs
    obtain ⟨x, hx, hxg⟩ := List.mem_filterMap.mp hg
    split at hxg
    · rename_i ht
      simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true'] at ht
      simp at hxg
      exact ⟨hs, x, hx, ht.1, ht.2, hxg.symm⟩
    · simp at hxg
  · simp at hg

/-- Every effect of a step is one its holders allow, read after the step. -/
theorem step_effOk (l : Limits) (s : State) (e : Event) :
    ∀ g ∈ (step l s e).2, EffOk (step l s e).1 g := by
  intro g hg
  refine (effOk_congr (σ' := (mid l s e).1) rfl rfl g).mpr ?_
  rw [step_snd, List.mem_append] at hg
  rcases hg with hg | hg
  · rcases mid_cases l s e with ⟨n, t, k, tm, rfl, -, hm⟩ | ⟨n, a, o, tm, x, rfl, -, -, hm⟩ |
        ⟨n, t', tm, x, rfl, -, hm⟩ | ⟨n, x, -, -, hm⟩ | ⟨t, h, tm, rfl, hm⟩ | ⟨-, hm⟩ <;>
        rw [hm] at hg ⊢
    · exact (effOk_congr rfl rfl g).mpr (effOk_publish l _ _ g hg)
    · exact (effOk_congr rfl rfl g).mpr (effOk_onResult l _ x o g hg)
    · exact (effOk_congr rfl rfl g).mpr (effOk_expire l _ x t' g hg)
    · simp at hg
    · obtain ⟨hs, x, -, -, -, rfl⟩ := mem_holderStarts hg
      show (holderOf (setHolder (clocked s _) t h) t).startable = true
      rw [holderOf_setHolder_self]; exact hs
    · simp at hg
  · obtain ⟨z, -, hz⟩ := mem_sweepEffects.mp hg
    exact effOk_settle l _ z g hz

/-- After every step, each held notice may wait at its target, or awaits the answer to its current
publish. -/
theorem step_mayWait (l : Limits) (s : State) (e : Event) :
    ∀ y ∈ (step l s e).1.notices, MayWait (step l s e).1 y.target y.kind ∨ y.awaiting = true := by
  intro y hy
  have hy' : y ∈ sweepNotices (settle l (mid l s e).1) (mid l s e).1.notices := hy
  obtain ⟨z, -, hz⟩ := mem_sweepNotices.mp hy'
  rcases settle_some_canSend hz with hc | ha
  · exact Or.inl ((mayWait_congr (σ' := (mid l s e).1) rfl rfl _ _).mpr ((canSend_iff _ _).mp hc))
  · exact Or.inr ha

/-! ## One notice of each id -/

theorem find_some {n : Id} {xs : List Notice} {x : Notice} (h : find n xs = some x) :
    x ∈ xs ∧ x.id = n := by
  induction xs with
  | nil => simp [find] at h
  | cons y ys ih =>
    simp only [find] at h
    split at h
    · simp at h; subst h; exact ⟨List.mem_cons_self .., by assumption⟩
    · exact ⟨List.mem_cons_of_mem _ (ih h).1, (ih h).2⟩

theorem find_none {n : Id} {xs : List Notice} : find n xs = none ↔ ∀ x ∈ xs, x.id ≠ n := by
  induction xs with
  | nil => simp [find]
  | cons y ys ih =>
    simp only [find]
    split
    · rename_i hy; simp [hy]
    · rename_i hy; simp [ih, hy]

theorem find_of_mem {n : Id} {xs : List Notice} {x : Notice} (hu : (xs.map Notice.id).Nodup)
    (hx : x ∈ xs) (hn : x.id = n) : find n xs = some x := by
  induction xs with
  | nil => simp at hx
  | cons y ys ih =>
    simp only [List.map_cons, List.nodup_cons, List.mem_map] at hu
    simp only [find]
    rcases List.mem_cons.mp hx with rfl | hx
    · simp [hn]
    · have hne : y.id ≠ n := fun h => hu.1 ⟨x, hx, hn.trans h.symm⟩
      simp [hne, ih hu.2 hx]

theorem find_eq_some_iff {n : Id} {xs : List Notice} {x : Notice} (hu : (xs.map Notice.id).Nodup) :
    find n xs = some x ↔ x ∈ xs ∧ x.id = n :=
  ⟨find_some, fun h => find_of_mem hu h.1 h.2⟩

theorem mem_update {n : Id} {o : Option Notice} {xs : List Notice} {y : Notice}
    (h : y ∈ update n o xs) : y ∈ xs ∨ o = some y := by
  induction xs with
  | nil => simp [update] at h
  | cons x xs ih =>
    simp only [update] at h
    split at h
    · rcases List.mem_append.mp h with h | h
      · exact Or.inr (Option.mem_toList.mp h)
      · exact Or.inl (List.mem_cons_of_mem _ h)
    · rcases List.mem_cons.mp h with rfl | h
      · exact Or.inl (List.mem_cons_self ..)
      · exact (ih h).imp (List.mem_cons_of_mem _) id

theorem mem_update_of_ne {n : Id} {o : Option Notice} {xs : List Notice} {y : Notice}
    (h : y ∈ xs) (hn : y.id ≠ n) : y ∈ update n o xs := by
  induction xs with
  | nil => simp at h
  | cons x xs ih =>
    simp only [update]
    rcases List.mem_cons.mp h with rfl | h
    · simp [hn]
    · split
      · exact List.mem_append_right _ h
      · exact List.mem_cons_of_mem _ (ih h)

theorem mem_update_new {n : Id} {o : Option Notice} {xs : List Notice} {x y : Notice}
    (hx : find n xs = some x) (ho : o = some y) : y ∈ update n o xs := by
  induction xs with
  | nil => simp [find] at hx
  | cons z zs ih =>
    simp only [find] at hx
    simp only [update]
    split
    · simp [ho]
    · rename_i hz; simp [hz] at hx; exact List.mem_cons_of_mem _ (ih hx)

theorem update_nodup {n : Id} {o : Option Notice} {xs : List Notice}
    (hu : (xs.map Notice.id).Nodup) (ho : ∀ y, o = some y → y.id = n) :
    ((update n o xs).map Notice.id).Nodup ∧
      ∀ y ∈ update n o xs, y.id ∈ xs.map Notice.id ∨ y.id = n := by
  induction xs with
  | nil => simp [update]
  | cons x xs ih =>
    simp only [List.map_cons, List.nodup_cons] at hu
    simp only [update]
    split
    · rename_i hx
      constructor
      · cases o with
        | none => simpa using hu.2
        | some y =>
          simp only [Option.toList_some, List.singleton_append, List.map_cons, List.nodup_cons]
          exact ⟨by rw [ho y rfl, ← hx]; exact hu.1, hu.2⟩
      · intro y hy
        rcases List.mem_append.mp hy with hy | hy
        · exact Or.inr (ho y (Option.mem_toList.mp hy))
        · exact Or.inl (List.mem_cons_of_mem _ (List.mem_map_of_mem hy))
    · rename_i hx
      obtain ⟨ih1, ih2⟩ := ih hu.2
      constructor
      · simp only [List.map_cons, List.nodup_cons]
        refine ⟨fun hm => ?_, ih1⟩
        obtain ⟨y, hy, hyx⟩ := List.mem_map.mp hm
        rcases ih2 y hy with h | h
        · exact hu.1 (hyx ▸ h)
        · exact hx (hyx ▸ h)
      · intro y hy
        rcases List.mem_cons.mp hy with rfl | hy
        · exact Or.inl (List.mem_cons_self ..)
        · exact (ih2 y hy).imp (List.mem_cons_of_mem _) id

theorem sweep_nodup {f : Notice → Option Notice × List Effect} {xs : List Notice}
    (hu : (xs.map Notice.id).Nodup) (hf : ∀ x y, (f x).1 = some y → y.id = x.id) :
    ((sweepNotices f xs).map Notice.id).Nodup ∧
      ∀ y ∈ sweepNotices f xs, ∃ x ∈ xs, (f x).1 = some y ∧ y.id = x.id := by
  induction xs with
  | nil => simp [sweepNotices]
  | cons x xs ih =>
    simp only [List.map_cons, List.nodup_cons] at hu
    obtain ⟨ih1, ih2⟩ := ih hu.2
    have hcons : sweepNotices f (x :: xs) = (f x).1.toList ++ sweepNotices f xs := by
      simp [sweepNotices]
    rw [hcons]
    constructor
    · cases hfx : (f x).1 with
      | none => simpa using ih1
      | some y =>
        simp only [Option.toList_some, List.singleton_append, List.map_cons, List.nodup_cons]
        refine ⟨fun hm => ?_, ih1⟩
        obtain ⟨z, hz, hzy⟩ := List.mem_map.mp hm
        obtain ⟨w, hw, -, hzw⟩ := ih2 z hz
        exact hu.1 (List.mem_map.mpr ⟨w, hw, by rw [← hzw, hzy, hf x y hfx]⟩)
    · intro y hy
      rcases List.mem_append.mp hy with hy | hy
      · have hfy := Option.mem_toList.mp hy
        exact ⟨x, List.mem_cons_self .., hfy, hf x y hfy⟩
      · obtain ⟨w, hw, h1, h2⟩ := ih2 y hy
        exact ⟨w, List.mem_cons_of_mem _ hw, h1, h2⟩

end Notice
