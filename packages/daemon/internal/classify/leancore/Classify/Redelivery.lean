import Classify.Proofs

/-!
**A redelivered settlement changes nothing.** The listener redelivers settlements, and the intake
replays messages it gave up on. A CI settlement delivered a second time right after the first -
to a pull request with no head run open - leaves the record exactly as the first left it and
reports no change (`settle_redelivered`), whatever the record held before the first delivery:
a reset fence, another head's fence, a newer or older fence. The one condition is that the
settlement names a head (`c.head ≠ ""`); a settlement of the empty head that names commit statuses
is re-applied as statuses alone, in the Go code as here.
-/
namespace Classify

/-! ### Association lists keyed by a lawful equality -/

section Assoc
variable {κ ν : Type} [BEq κ] [LawfulBEq κ]

theorem mem_amapSet_iff {m : List (κ × ν)} {k : κ} {v : ν} {e : κ × ν} :
    e ∈ amapSet m k v ↔ e = (k, v) ∨ (e ∈ m ∧ e.1 ≠ k) := by
  unfold amapSet
  split
  · rename_i hany
    simp only [List.mem_map]
    constructor
    · rintro ⟨e', he', rfl⟩
      by_cases h : e'.1 = k
      · left; simp [h]
      · right; simp [h, he']
    · rintro (rfl | ⟨he, hne⟩)
      · obtain ⟨e', he', hk⟩ := List.any_eq_true.mp hany
        exact ⟨e', he', by simp_all⟩
      · exact ⟨e, he, by simp [hne]⟩
  · rename_i hany
    simp only [List.mem_append, List.mem_singleton]
    have hno : ∀ e' ∈ m, e'.1 ≠ k := by
      intro e' he' hk
      exact hany (List.any_eq_true.mpr ⟨e', he', by simp [hk]⟩)
    constructor
    · rintro (he | rfl)
      · exact Or.inr ⟨he, hno e he⟩
      · exact Or.inl rfl
    · rintro (rfl | ⟨he, _⟩)
      · exact Or.inr rfl
      · exact Or.inl he

theorem amapSet_nodup {m : List (κ × ν)} {k : κ} {v : ν} (h : (m.map Prod.fst).Nodup) :
    ((amapSet m k v).map Prod.fst).Nodup := by
  unfold amapSet
  split
  · have : (m.map (fun e => if e.1 == k then (k, v) else e)).map Prod.fst = m.map Prod.fst := by
      rw [List.map_map]
      apply List.map_congr_left
      intro e _
      by_cases hk : e.1 = k <;> simp [hk]
    rw [this]; exact h
  · rename_i hany
    rw [List.map_append, List.nodup_append]
    refine ⟨h, by simp, ?_⟩
    intro a ha b hb
    simp only [List.map_cons, List.map_nil, List.mem_singleton] at hb
    subst hb
    simp only [List.mem_map] at ha
    obtain ⟨e, he, rfl⟩ := ha
    intro hk
    exact hany (List.any_eq_true.mpr ⟨e, he, by simp [hk]⟩)

theorem lookup_mem : ∀ {m : List (κ × ν)} {k : κ} {v : ν}, m.lookup k = some v → (k, v) ∈ m
  | [], _, _, h => by simp [List.lookup] at h
  | (k', v') :: m, k, v, h => by
    simp only [List.lookup] at h
    split at h
    · rename_i hk
      simp only [Option.some.injEq] at h
      subst h
      have : k = k' := by simpa using hk
      subst this
      simp
    · exact List.mem_cons_of_mem _ (lookup_mem h)

theorem lookup_eq_none : ∀ {m : List (κ × ν)} {k : κ}, m.lookup k = none → ∀ e ∈ m, e.1 ≠ k
  | [], _, _, e, he => by simp at he
  | (k', v') :: m, k, h, e, he => by
    simp only [List.lookup] at h
    split at h
    · contradiction
    · rename_i hk
      simp only [List.mem_cons] at he
      rcases he with rfl | he
      · intro heq
        simp only at heq
        subst heq
        simp at hk
      · exact lookup_eq_none h e he

theorem lookup_some_of_mem {m : List (κ × ν)} {k : κ} (h : ∃ e ∈ m, e.1 = k) : ∃ v, m.lookup k = some v := by
  cases hl : m.lookup k with
  | some v => exact ⟨v, rfl⟩
  | none =>
    obtain ⟨e, he, hk⟩ := h
    exact absurd hk (lookup_eq_none hl e he)

/-- With distinct keys, the entries of a key are the one `lookup` finds. -/
theorem eq_of_mem_nodup {m : List (κ × ν)} (hn : (m.map Prod.fst).Nodup) {e e' : κ × ν}
    (he : e ∈ m) (he' : e' ∈ m) (hk : e.1 = e'.1) : e = e' := by
  induction m with
  | nil => simp at he
  | cons a m ih =>
    simp only [List.map_cons, List.nodup_cons, List.mem_map] at hn
    simp only [List.mem_cons] at he he'
    rcases he with rfl | he <;> rcases he' with rfl | he'
    · rfl
    · exact absurd ⟨e', he', hk.symm⟩ hn.1
    · exact absurd ⟨e, he, hk⟩ hn.1
    · exact ih hn.2 he he'

/-- A fold that sets, for each element of a list passing `p`, its key to its value: its keys stay
distinct, each entry is the start's or an element's, every key of the start stays, and every
passing element's key is in it. -/
theorem foldl_setter {α : Type} (p : α → Bool) (key : α → κ) (val : α → ν)
    (f : List (κ × ν) → α → List (κ × ν)) (hf : ∀ m x, f m x = if p x then amapSet m (key x) (val x) else m) :
    ∀ (l : List α) (m : List (κ × ν)), (m.map Prod.fst).Nodup →
      ((l.foldl f m).map Prod.fst).Nodup ∧ (∀ e ∈ l.foldl f m, e ∈ m ∨ ∃ x ∈ l, p x ∧ key x = e.1 ∧ val x = e.2) ∧
        (∀ e ∈ m, ∃ e' ∈ l.foldl f m, e'.1 = e.1) ∧ ∀ x ∈ l, p x → ∃ e ∈ l.foldl f m, e.1 = key x
  | [], m, hn => ⟨hn, fun e he => Or.inl he, fun e he => ⟨e, he, rfl⟩, by simp⟩
  | x :: xs, m, hn => by
    simp only [List.foldl_cons]
    have hn' : ((f m x).map Prod.fst).Nodup := by
      rw [hf]; split
      · exact amapSet_nodup hn
      · exact hn
    obtain ⟨h1, h2, h3, h4⟩ := foldl_setter p key val f hf xs (f m x) hn'
    -- the entries of `f m x`: those of `m`, and `x`'s own when it passes
    have hmx : ∀ e ∈ f m x, e ∈ m ∨ (p x ∧ key x = e.1 ∧ val x = e.2) := by
      intro e he
      rw [hf] at he
      split at he
      · rcases mem_amapSet_iff.mp he with rfl | ⟨he, _⟩
        · rename_i hp; exact Or.inr ⟨hp, rfl, rfl⟩
        · exact Or.inl he
      · exact Or.inl he
    have hkeep : ∀ e ∈ m, ∃ e' ∈ f m x, e'.1 = e.1 := by
      intro e he
      rw [hf]; split
      · by_cases hk : e.1 = key x
        · exact ⟨(key x, val x), mem_amapSet_iff.mpr (Or.inl rfl), hk.symm⟩
        · exact ⟨e, mem_amapSet_iff.mpr (Or.inr ⟨he, hk⟩), rfl⟩
      · exact ⟨e, he, rfl⟩
    refine ⟨h1, ?_, ?_, ?_⟩
    · intro e he
      rcases h2 e he with he | ⟨y, hy, hp, hk, hv⟩
      · rcases hmx e he with he | ⟨hp, hk, hv⟩
        · exact Or.inl he
        · exact Or.inr ⟨x, by simp, hp, hk, hv⟩
      · exact Or.inr ⟨y, by simp [hy], hp, hk, hv⟩
    · intro e he
      obtain ⟨e', he', hk'⟩ := hkeep e he
      obtain ⟨e'', he'', hk''⟩ := h3 e' he'
      exact ⟨e'', he'', hk''.trans hk'⟩
    · intro y hy hp
      simp only [List.mem_cons] at hy
      rcases hy with rfl | hy
      · have : (key y, val y) ∈ f m y := by
          rw [hf, if_pos hp]; exact mem_amapSet_iff.mpr (Or.inl rfl)
        obtain ⟨e'', he'', hk''⟩ := h3 _ this
        exact ⟨e'', he'', hk''⟩
      · exact h4 y hy hp

end Assoc

/-! ### The fence a newer settlement leaves dominates the settlement -/

/-- `m` holds an entry for `k`, and every entry for `k` holds an id of at least `i`. -/
def DomId (k : String) (i : Int) (m : List (String × AttemptRun)) : Prop :=
  (∃ e ∈ m, e.1 = k) ∧ ∀ e ∈ m, e.1 = k → i ≤ e.2.id

/-- `mergeAttemptSets`'s step. -/
def mergeStep (m : List (String × AttemptRun)) (run : AttemptRun) : List (String × AttemptRun) :=
  match m.lookup run.name with
  | some known => if run.id ≥ known.id then amapSet m run.name run else m
  | none => amapSet m run.name run

theorem mergeStep_spec {m : List (String × AttemptRun)} {y : AttemptRun} (hn : (m.map Prod.fst).Nodup)
    (hnames : ∀ e ∈ m, e.2.name = e.1) :
    ((mergeStep m y).map Prod.fst).Nodup ∧ (∀ e ∈ mergeStep m y, e.2.name = e.1) ∧
      (∀ e ∈ mergeStep m y, e ∈ m ∨ e.2 = y) ∧ DomId y.name y.id (mergeStep m y) ∧
      ∀ k i, DomId k i m → DomId k i (mergeStep m y) := by
  unfold mergeStep
  split
  · rename_i known hl
    have hkm := lookup_mem hl
    split
    · rename_i hge
      refine ⟨amapSet_nodup hn, ?_, ?_, ?_, ?_⟩
      · intro e he
        rcases mem_amapSet_iff.mp he with rfl | ⟨he, _⟩
        · rfl
        · exact hnames e he
      · intro e he
        rcases mem_amapSet_iff.mp he with rfl | ⟨he, _⟩
        · exact Or.inr rfl
        · exact Or.inl he
      · refine ⟨⟨(y.name, y), mem_amapSet_iff.mpr (Or.inl rfl), rfl⟩, ?_⟩
        intro e he hk
        rcases mem_amapSet_iff.mp he with rfl | ⟨_, hne⟩
        · exact Int.le_refl _
        · exact absurd hk hne
      · intro k i ⟨⟨e0, he0, hk0⟩, hall⟩
        refine ⟨?_, ?_⟩
        · by_cases hk : k = y.name
          · exact ⟨(y.name, y), mem_amapSet_iff.mpr (Or.inl rfl), hk.symm⟩
          · exact ⟨e0, mem_amapSet_iff.mpr (Or.inr ⟨he0, hk0 ▸ hk⟩), hk0⟩
        · intro e he hk
          rcases mem_amapSet_iff.mp he with rfl | ⟨he, _⟩
          · -- the new entry for y.name: at least the old entry's id, which is at least i
            have hi := hall (y.name, known) hkm hk
            exact Int.le_trans hi hge
          · exact hall e he hk
    · rename_i hlt
      refine ⟨hn, hnames, fun e he => Or.inl he, ⟨⟨(y.name, known), hkm, rfl⟩, ?_⟩, fun _ _ h => h⟩
      intro e he hk
      have : e = (y.name, known) := eq_of_mem_nodup hn he hkm hk
      subst this
      exact Int.le_of_lt (Int.lt_of_not_ge hlt)
  · rename_i hl
    have hno := lookup_eq_none hl
    refine ⟨amapSet_nodup hn, ?_, ?_, ?_, ?_⟩
    · intro e he
      rcases mem_amapSet_iff.mp he with rfl | ⟨he, _⟩
      · rfl
      · exact hnames e he
    · intro e he
      rcases mem_amapSet_iff.mp he with rfl | ⟨he, _⟩
      · exact Or.inr rfl
      · exact Or.inl he
    · refine ⟨⟨(y.name, y), mem_amapSet_iff.mpr (Or.inl rfl), rfl⟩, ?_⟩
      intro e he hk
      rcases mem_amapSet_iff.mp he with rfl | ⟨_, hne⟩
      · exact Int.le_refl _
      · exact absurd hk hne
    · intro k i ⟨⟨e0, he0, hk0⟩, hall⟩
      have hk : k ≠ y.name := fun h => hno e0 he0 (hk0.trans h)
      refine ⟨⟨e0, mem_amapSet_iff.mpr (Or.inr ⟨he0, hk0 ▸ hk⟩), hk0⟩, ?_⟩
      intro e he hke
      rcases mem_amapSet_iff.mp he with rfl | ⟨he, _⟩
      · exact absurd hke.symm hk
      · exact hall e he hke

theorem mergeFold_spec : ∀ (xs : List AttemptRun) (m : List (String × AttemptRun)),
    (m.map Prod.fst).Nodup → (∀ e ∈ m, e.2.name = e.1) →
    (∀ e ∈ xs.foldl mergeStep m, e.2.name = e.1) ∧ (∀ e ∈ xs.foldl mergeStep m, e ∈ m ∨ e.2 ∈ xs) ∧
      (∀ x ∈ xs, DomId x.name x.id (xs.foldl mergeStep m)) ∧ ∀ k i, DomId k i m → DomId k i (xs.foldl mergeStep m)
  | [], m, _, hnames => ⟨hnames, fun e he => Or.inl he, by simp, fun _ _ h => h⟩
  | y :: ys, m, hn, hnames => by
    obtain ⟨hn1, hnames1, hfrom1, hdom1, hkeep1⟩ := mergeStep_spec (y := y) hn hnames
    obtain ⟨hnames2, hfrom2, hdom2, hkeep2⟩ := mergeFold_spec ys (mergeStep m y) hn1 hnames1
    simp only [List.foldl_cons]
    refine ⟨hnames2, ?_, ?_, fun k i h => hkeep2 k i (hkeep1 k i h)⟩
    · intro e he
      rcases hfrom2 e he with he | he
      · rcases hfrom1 e he with he | he
        · exact Or.inl he
        · exact Or.inr (by simp [he])
      · exact Or.inr (by simp [he])
    · intro x hx
      simp only [List.mem_cons] at hx
      rcases hx with rfl | hx
      · exact hkeep2 _ _ hdom1
      · exact hdom2 x hx

/-- Every run a merge took in has a run of its name in the fence, and every run of that name in
the fence has an id at least its. -/
theorem mergeAttemptSets_dominates (s t : Slice AttemptRun) :
    ∀ x ∈ items s ++ items t, (∃ y ∈ items (mergeAttemptSets s t), y.name = x.name) ∧
      ∀ y ∈ items (mergeAttemptSets s t), y.name = x.name → x.id ≤ y.id := by
  intro x hx
  have heq : mergeAttemptSets s t =
      some ((((items s ++ items t).foldl mergeStep []).map (·.2)).mergeSort (fun a b => !strLt b.name a.name)) := rfl
  rw [heq]
  obtain ⟨hnames, _, hdom, _⟩ := mergeFold_spec (items s ++ items t) [] (by simp) (by simp)
  obtain ⟨⟨e, he, hk⟩, hall⟩ := hdom x hx
  simp only [items_some, List.mem_mergeSort, List.mem_map]
  refine ⟨⟨e.2, ⟨e, he, rfl⟩, (hnames e he).trans hk⟩, ?_⟩
  rintro y ⟨e', he', rfl⟩ hy
  exact hall e' he' ((hnames e' he').symm.trans hy)

theorem stampedRuns_ids (c : Candidate) :
    ∀ x ∈ items c.checkRuns, ∃ y ∈ items (stampedRuns c), y.name = x.name ∧ y.id = x.id := by
  intro x hx
  unfold stampedRuns
  simp only [items_some, List.mem_map]
  refine ⟨_, ⟨x, hx, rfl⟩, ?_⟩
  split
  · exact ⟨rfl, rfl⟩
  · split
    · exact ⟨rfl, rfl⟩
    · split <;> exact ⟨rfl, rfl⟩

/-- Against a fence in which every reported run's name has a run of at least its id, a set of
runs is neither newer nor mixed. -/
theorem compare_not_newer {fence incoming : Slice AttemptRun}
    (h : ∀ x ∈ items incoming, (∃ y ∈ items fence, y.name = x.name) ∧ ∀ y ∈ items fence, y.name = x.name → x.id ≤ y.id) :
    compareAttemptSets fence incoming ≠ .newer ∧ compareAttemptSets fence incoming ≠ .mixed := by
  unfold compareAttemptSets
  simp only
  have hset : (fun (m : List (String × Int)) (r : AttemptRun) => amapSet m r.name r.id) =
      (fun m r => if (fun _ => true) r then amapSet m ((·.name) r) ((·.id) r) else m) := by
    funext m r; simp
  generalize hk : (items fence).foldl (fun (m : List (String × Int)) (r : AttemptRun) => amapSet m r.name r.id) [] = known
  rw [hset] at hk
  obtain ⟨_, hfrom, _, hpresent⟩ := foldl_setter (fun _ => true) (·.name) (·.id) _ (fun _ _ => rfl) (items fence) [] (by simp)
  rw [hk] at hfrom hpresent
  have hlook : ∀ x ∈ items incoming, ∃ sid, known.lookup x.name = some sid ∧ x.id ≤ sid := by
    intro x hx
    obtain ⟨⟨y, hy, hyn⟩, hall⟩ := h x hx
    obtain ⟨e, he, hke⟩ := hpresent y hy rfl
    obtain ⟨sid, hsid⟩ := lookup_some_of_mem (m := known) ⟨e, he, hke.trans hyn⟩
    refine ⟨sid, hsid, ?_⟩
    rcases hfrom _ (lookup_mem hsid) with hnil | ⟨y', hy', _, hn', hid'⟩
    · simp at hnil
    · have := hall y' hy' hn'
      simp only at hid'
      rw [hid'] at this
      exact this
  have hfst : ((items incoming).foldl (fun (acc : Bool × Bool) run =>
      match known.lookup run.name with
      | none => (true, acc.2)
      | some sid => if run.id > sid then (true, acc.2) else if run.id < sid then (acc.1, true) else acc)
      (false, false)).1 = false := by
    apply foldl_inv _ (fun (acc : Bool × Bool) => acc.1 = false)
    · rfl
    · intro acc x hx hacc
      obtain ⟨sid, hsid, hle⟩ := hlook x hx
      simp only [hsid]
      have : ¬ x.id > sid := Int.not_lt.mpr hle
      simp only [this, if_false]
      split
      · exact hacc
      · exact hacc
  generalize ((items incoming).foldl _ (false, false)) = hl at hfst
  obtain ⟨h1, h2⟩ := hl
  simp only at hfst
  subst hfst
  cases h2 <;> simp

/-! ### The statuses a settlement leaves cover the statuses it names -/

/-- `m` holds an entry for `k`, and every entry for `k` was created no earlier than `t`. -/
def DomAt (k : String) (t : Time) (m : List (String × CommitStatus)) : Prop :=
  (∃ e ∈ m, e.1 = k) ∧ ∀ e ∈ m, e.1 = k → t ≤ e.2.createdAt

/-- `mergedStatuses`'s step over the settlement's statuses. -/
def statusStep (c : Candidate) (cl : Classification) (m : List (String × CommitStatus)) (s : CommitStatus) :
    List (String × CommitStatus) :=
  match m.lookup s.context with
  | some kept =>
    if decide (kept.createdAt > s.createdAt) || (cl == .statusesOnly && kept.createdAt == s.createdAt) then m
    else amapSet m s.context { s with head := c.head }
  | none => amapSet m s.context { s with head := c.head }

def StatusesKeyed (c : Candidate) (m : List (String × CommitStatus)) : Prop :=
  (m.map Prod.fst).Nodup ∧ ∀ e ∈ m, e.2.context = e.1 ∧ e.2.head = c.head

theorem statusStep_spec {c : Candidate} {cl : Classification} {m : List (String × CommitStatus)} {s : CommitStatus}
    (hm : StatusesKeyed c m) :
    StatusesKeyed c (statusStep c cl m s) ∧ DomAt s.context s.createdAt (statusStep c cl m s) ∧
      ∀ k t, DomAt k t m → DomAt k t (statusStep c cl m s) := by
  obtain ⟨hn, hkey⟩ := hm
  have hnew : ∀ e ∈ amapSet m s.context { s with head := c.head }, e.2.context = e.1 ∧ e.2.head = c.head := by
    intro e he
    rcases mem_amapSet_iff.mp he with rfl | ⟨he, _⟩
    · exact ⟨rfl, rfl⟩
    · exact hkey e he
  have hdomNew : DomAt s.context s.createdAt (amapSet m s.context { s with head := c.head }) := by
    refine ⟨⟨_, mem_amapSet_iff.mpr (Or.inl rfl), rfl⟩, ?_⟩
    intro e he hk
    rcases mem_amapSet_iff.mp he with rfl | ⟨_, hne⟩
    · exact Int.le_refl _
    · exact absurd hk hne
  unfold statusStep
  split
  · rename_i kept hl
    have hkm := lookup_mem hl
    split
    · rename_i hkeep
      refine ⟨⟨hn, hkey⟩, ⟨⟨_, hkm, rfl⟩, ?_⟩, fun _ _ h => h⟩
      intro e he hk
      have : e = (s.context, kept) := eq_of_mem_nodup hn he hkm hk
      subst this
      simp only [Bool.or_eq_true, decide_eq_true_eq, Bool.and_eq_true, beq_iff_eq] at hkeep
      rcases hkeep with hgt | ⟨_, heq⟩
      · exact Int.le_of_lt hgt
      · exact Int.le_of_eq heq.symm
    · rename_i hnot
      refine ⟨⟨amapSet_nodup hn, hnew⟩, hdomNew, ?_⟩
      intro k t ⟨⟨e0, he0, hk0⟩, hall⟩
      refine ⟨?_, ?_⟩
      · by_cases hk : k = s.context
        · exact ⟨_, mem_amapSet_iff.mpr (Or.inl rfl), hk.symm⟩
        · exact ⟨e0, mem_amapSet_iff.mpr (Or.inr ⟨he0, hk0 ▸ hk⟩), hk0⟩
      · intro e he hk
        rcases mem_amapSet_iff.mp he with rfl | ⟨he, _⟩
        · have hi := hall (s.context, kept) hkm hk
          simp only [Bool.or_eq_true, decide_eq_true_eq, not_or] at hnot
          exact Int.le_trans hi (Int.not_lt.mp hnot.1)
        · exact hall e he hk
  · rename_i hl
    have hno := lookup_eq_none hl
    refine ⟨⟨amapSet_nodup hn, hnew⟩, hdomNew, ?_⟩
    intro k t ⟨⟨e0, he0, hk0⟩, hall⟩
    have hk : k ≠ s.context := fun h => hno e0 he0 (hk0.trans h)
    refine ⟨⟨e0, mem_amapSet_iff.mpr (Or.inr ⟨he0, hk0 ▸ hk⟩), hk0⟩, ?_⟩
    intro e he hke
    rcases mem_amapSet_iff.mp he with rfl | ⟨he, _⟩
    · exact absurd hke.symm hk
    · exact hall e he hke

theorem statusFold_spec {c : Candidate} {cl : Classification} :
    ∀ (xs : List CommitStatus) (m : List (String × CommitStatus)), StatusesKeyed c m →
      StatusesKeyed c (xs.foldl (statusStep c cl) m) ∧ (∀ s ∈ xs, DomAt s.context s.createdAt (xs.foldl (statusStep c cl) m)) ∧
        ∀ k t, DomAt k t m → DomAt k t (xs.foldl (statusStep c cl) m)
  | [], m, hm => ⟨hm, by simp, fun _ _ h => h⟩
  | y :: ys, m, hm => by
    obtain ⟨hm1, hdom1, hkeep1⟩ := statusStep_spec (cl := cl) (s := y) hm
    obtain ⟨hm2, hdom2, hkeep2⟩ := statusFold_spec ys (statusStep c cl m y) hm1
    simp only [List.foldl_cons]
    refine ⟨hm2, ?_, fun k t h => hkeep2 k t (hkeep1 k t h)⟩
    intro s hs
    simp only [List.mem_cons] at hs
    rcases hs with rfl | hs
    · exact hkeep2 _ _ hdom1
    · exact hdom2 s hs

theorem mergedStatuses_dominates (pr : PR) (c : Candidate) (cl : Classification) :
    ∀ s ∈ items c.statuses, (∃ y ∈ items (mergedStatuses pr c cl), y.context = s.context) ∧
      ∀ y ∈ items (mergedStatuses pr c cl), y.context = s.context → s.createdAt ≤ y.createdAt := by
  intro s hs
  let init := (items pr.statuses).foldl (fun m s => if stampedWith s c.head then amapSet m s.context s else m) []
  have heq : mergedStatuses pr c cl =
      some ((((items c.statuses).foldl (statusStep c cl) init).map (·.2)).mergeSort (fun a b => !strLt b.context a.context)) := rfl
  rw [heq]
  have hinit : StatusesKeyed c init := by
    obtain ⟨hn, hfrom, _, _⟩ := foldl_setter (fun s => stampedWith s c.head) (·.context) id _ (fun _ _ => rfl)
      (items pr.statuses) [] (by simp)
    refine ⟨hn, ?_⟩
    intro e he
    rcases hfrom e he with hnil | ⟨x, _, hp, hk, hv⟩
    · simp at hnil
    · simp only [id] at hv
      subst hv
      simp only [stampedWith, Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq] at hp
      exact ⟨hk, hp.2⟩
  obtain ⟨⟨_, hkeyed⟩, hdom, _⟩ := statusFold_spec (cl := cl) (items c.statuses) init hinit
  obtain ⟨⟨e, he, hk⟩, hall⟩ := hdom s hs
  simp only [items_some, List.mem_mergeSort, List.mem_map]
  refine ⟨⟨e.2, ⟨e, he, rfl⟩, (hkeyed e he).1.trans hk⟩, ?_⟩
  rintro y ⟨e', he', rfl⟩ hy
  exact hall e' he' ((hkeyed e' he').1.symm.trans hy)

/-- A record whose statuses a settlement just merged holds no status news for it. -/
theorem statusNews_after_merge {q pr : PR} {c : Candidate} {cl : Classification} (hc : c.head ≠ "")
    (hq : q.statuses = mergedStatuses pr c cl) : statusNews q c = false := by
  unfold statusNews
  rw [hq]
  obtain ⟨_, hfrom, _, hpresent⟩ := foldl_setter (fun s => stampedWith s c.head) (·.context) (·.createdAt) _
    (fun _ _ => rfl) (items (mergedStatuses pr c cl)) [] (by simp)
  generalize hk : (items (mergedStatuses pr c cl)).foldl _ [] = kept at hfrom hpresent
  rw [List.any_eq_false]
  intro s hs
  obtain ⟨⟨y, hy, hyc⟩, hall⟩ := mergedStatuses_dominates pr c cl s hs
  have hp : stampedWith y c.head = true := by
    have := mergedStatuses_head pr c cl y hy
    simp [stampedWith, this, hc]
  obtain ⟨e, he, hke⟩ := hpresent y hy hp
  obtain ⟨t, ht⟩ := lookup_some_of_mem (m := kept) ⟨e, he, hke.trans hyc⟩
  simp only [ht]
  rcases hfrom _ (lookup_mem ht) with hnil | ⟨y', hy', _, hc', ht'⟩
  · simp at hnil
  · have := hall y' hy' hc'
    simp only at ht'
    rw [ht'] at this
    simp [Int.not_lt.mpr this]

/-! ### The settlement half, applied twice -/

/-- A classification that is neither newer nor statuses alone, from a fence that exists. -/
theorem classify_not_new {q : PR} {c : Candidate} {f : List AttemptRun} (hf : q.checkRuns = some f)
    (hfirst : (compareAttemptSets (some f) c.checkRuns == .newer || compareAttemptSets (some f) c.checkRuns == .mixed ||
      (compareAttemptSets (some f) c.checkRuns == .equal && decide (c.generation > q.generation))) = false)
    (hs : statusNews q c = false) :
    classifySettlement q c ≠ .newer ∧ classifySettlement q c ≠ .statusesOnly := by
  unfold classifySettlement
  rw [hf]
  simp only
  rw [hfirst, hs]
  simp only [Bool.false_eq_true, if_false]
  split
  · exact ⟨by decide, by decide⟩
  · split <;> exact ⟨by decide, by decide⟩

theorem applySettlement_unapplied {q : PR} {c : Candidate}
    (h : classifySettlement q c ≠ .newer ∧ classifySettlement q c ≠ .statusesOnly) :
    applySettlement q c = (q, false) := by
  unfold applySettlement
  try simp only
  have h1 : (classifySettlement q c == .statusesOnly) = false := by simpa using h.2
  have h2 : (classifySettlement q c != .newer) = true := by simpa using h.1
  rw [h1, Bool.false_and, h2]
  rfl

/-- Once a settlement of the head the fence stands at was applied, it is neither newer than the
record nor newer for its statuses. -/
theorem not_new_after_apply {stood : PR} {c : Candidate} (hc : c.head ≠ "") (hch : stood.checkedHead = c.head)
    (hap : (applySettlement stood c).2 = true) :
    classifySettlement (applySettlement stood c).1 c ≠ .newer ∧
      classifySettlement (applySettlement stood c).1 c ≠ .statusesOnly := by
  have hhead : (c.head == stood.checkedHead) = true := by simp [hch]
  revert hap
  unfold applySettlement
  simp only [hhead, Bool.and_true]
  generalize hcl : classifySettlement stood c = cl
  intro hap
  cases cl with
  | statusesOnly =>
    simp only [beq_self_eq_true, Bool.true_and, ↓reduceIte] at hap ⊢
    unfold classifySettlement at hcl
    split at hcl
    · contradiction
    · rename_i f hf
      simp only at hcl
      split at hcl
      · contradiction
      · rename_i hfirst
        exact classify_not_new hf (by simpa using hfirst) (statusNews_after_merge hc rfl)
  | newer =>
    have hne1 : (Classification.newer == Classification.statusesOnly) = false := by decide
    simp only [hne1, Bool.false_and, Bool.false_eq_true, ↓reduceIte, bne_self_eq_false, hhead] at hap ⊢
    have hsets := compare_not_newer (fence := mergeAttemptSets stood.checkRuns (stampedRuns c)) (incoming := c.checkRuns) (by
      intro x hx
      obtain ⟨y0, hy0, hn0, hi0⟩ := stampedRuns_ids c x hx
      obtain ⟨hex, hle⟩ := mergeAttemptSets_dominates stood.checkRuns (stampedRuns c) y0 (List.mem_append_right _ hy0)
      refine ⟨hn0 ▸ hex, fun y hy hyn => hi0 ▸ hle y hy (hyn.trans hn0.symm)⟩)
    have hm : some (items (mergeAttemptSets stood.checkRuns (stampedRuns c))) = mergeAttemptSets stood.checkRuns (stampedRuns c) := rfl
    apply classify_not_new (f := items (mergeAttemptSets stood.checkRuns (stampedRuns c))) rfl
    · have h1 : (compareAttemptSets (some (items (mergeAttemptSets stood.checkRuns (stampedRuns c)))) c.checkRuns == .newer) = false := by
        rw [hm]; simpa using hsets.1
      have h2 : (compareAttemptSets (some (items (mergeAttemptSets stood.checkRuns (stampedRuns c)))) c.checkRuns == .mixed) = false := by
        rw [hm]; simpa using hsets.2
      rw [h1, h2]
      simp
    · exact statusNews_after_merge hc rfl
  | stale => simp at hap
  | duplicate => simp at hap
  | conflict => simp at hap

theorem settlementFor_facts (pr : PR) (c : Candidate) :
    (settlementFor pr c).1.headSHA = pr.headSHA ∧
      ((settlementFor pr c).2 = true → c.head = pr.headSHA ∧ (settlementFor pr c).1.checkedHead = c.head) := by
  unfold settlementFor
  split
  · exact ⟨rfl, by simp⟩
  · rename_i hne
    have hsha : c.head = pr.headSHA := by simpa using hne
    split
    · rename_i heq
      exact ⟨rfl, fun _ => ⟨hsha, (by simpa using heq : c.head = pr.checkedHead).symm⟩⟩
    · refine ⟨rfl, fun _ => ⟨hsha, ?_⟩⟩
      simp only [withFence]
      apply foldl_inv _ (fun (acc : Settlement) => acc.head = c.head)
      · rfl
      · intro acc s _ hacc
        split
        · simp_all
        · exact hacc

theorem settlementFor_self {pr : PR} {c : Candidate} (h1 : c.head = pr.headSHA) (h2 : c.head = pr.checkedHead) :
    settlementFor pr c = (pr, true) := by
  unfold settlementFor
  simp [h1.symm, h2.symm]

theorem settle_cases (pr : PR) (c : Candidate) :
    settle pr c = (pr, false) ∨
    ((settlementFor pr c).2 = true ∧ (applySettlement (settlementFor pr c).1 c).2 = true ∧
      settle pr c = ({ (applySettlement (settlementFor pr c).1 c).1 with
        settledHeads := rememberSettled (applySettlement (settlementFor pr c).1 c).1.settledHeads
          (applySettlement (settlementFor pr c).1 c).1 }, true)) ∨
    ((settlementFor pr c).2 = true ∧ (applySettlement (settlementFor pr c).1 c).2 = false ∧
      settle pr c = ((settlementFor pr c).1, true)) := by
  unfold settle
  simp only
  split
  · exact Or.inl rfl
  · rename_i hs
    have hs' : (settlementFor pr c).2 = true := by simpa using hs
    split
    · rename_i ha
      exact Or.inr (Or.inl ⟨hs', ha, rfl⟩)
    · rename_i ha
      have ha' : (applySettlement (settlementFor pr c).1 c).2 = false := by simpa using ha
      split
      · exact Or.inr (Or.inr ⟨hs', ha', rfl⟩)
      · exact Or.inl rfl

/-- A record the settlement stands for and is not new to is left as it is. -/
theorem settle_fixed {q : PR} {c : Candidate} (hsf : settlementFor q c = (q, true)) (hap : (applySettlement q c).2 = false) :
    settle q c = (q, false) := by
  unfold settle
  simp only [hsf, Bool.not_true, Bool.false_eq_true, if_false]
  rw [hap]
  simp

/-- **A redelivered settlement changes nothing**: the second delivery of a settlement of a named
head, right after the first, to a pull request with no head run open, returns the record the first
left, and reports no change. -/
theorem settle_redelivered (pr : PR) (c : Candidate) (hc : c.head ≠ "") :
    settle (settle pr c).1 c = ((settle pr c).1, false) := by
  obtain ⟨hshaSf, hsf⟩ := settlementFor_facts pr c
  rcases settle_cases pr c with h | ⟨h1, h2, h⟩ | ⟨h1, h2, h⟩ <;> rw [h]
  · exact h
  · obtain ⟨hsha, hch⟩ := hsf h1
    obtain ⟨_, _, hch2, hsha2⟩ := applySettlement_fields (settlementFor pr c).1 c
    have hnot := not_new_after_apply hc hch h2
    apply settle_fixed
    · apply settlementFor_self
      · show c.head = (applySettlement (settlementFor pr c).1 c).1.headSHA
        rw [hsha2, hshaSf, hsha]
      · show c.head = (applySettlement (settlementFor pr c).1 c).1.checkedHead
        rw [hch2, hch]
    · apply congrArg Prod.snd (applySettlement_unapplied ?_)
      exact hnot
  · obtain ⟨hsha, hch⟩ := hsf h1
    apply settle_fixed
    · exact settlementFor_self (hsha.trans hshaSf.symm) hch.symm
    · exact h2

theorem settlementFor_run (pr : PR) (c : Candidate) : (settlementFor pr c).1.run = pr.run := by
  unfold settlementFor
  split
  · rfl
  · split <;> rfl

theorem settle_run (pr : PR) (c : Candidate) : (settle pr c).1.run = pr.run := by
  rcases settle_cases pr c with h | ⟨_, _, h⟩ | ⟨_, _, h⟩ <;> rw [h]
  · show (applySettlement (settlementFor pr c).1 c).1.run = pr.run
    rw [(applySettlement_fields _ c).2.1, settlementFor_run]
  · exact settlementFor_run pr c

/-- **A redelivered settlement changes nothing**, for the function the workflow calls
(`ApplyCheckSettlement`): with no head run open, a settlement of a named head delivered twice in a
row leaves the record the first delivery left, and the second reports no change. -/
theorem applyCheckSettlement_redelivered (pr : PR) (c : Candidate) (hc : c.head ≠ "") (hrun : pr.run = none) :
    applyCheckSettlement (applyCheckSettlement pr c).1 c = ((applyCheckSettlement pr c).1, false) := by
  have h1 : applyCheckSettlement pr c = settle pr c := by
    unfold applyCheckSettlement applyCheckSettlementChange
    rw [hrun]
    rfl
  have h2 : applyCheckSettlement (settle pr c).1 c = settle (settle pr c).1 c := by
    unfold applyCheckSettlement applyCheckSettlementChange
    rw [settle_run, hrun]
    rfl
  rw [h1, h2]
  exact settle_redelivered pr c hc

end Classify
