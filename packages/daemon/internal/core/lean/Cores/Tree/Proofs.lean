import Cores.Tree.Model

/-!
# The tree model's theorems

Each theorem quantifies over every state. The axioms check at the end makes `lake build` fail when
one rests on an axiom beyond Lean's three standard ones, and `Cores.Tree.Cases` shows each one's
hypotheses met by a concrete state.
-/

namespace Tree

/-! ## Reading a write -/

theorem get_modify (s : State) (f : Id → Issue → Issue) (j : Id) :
    get (modify s f) j = (get s j).map (f j) := by
  induction s with
  | nil => rfl
  | cons e s ih =>
    obtain ⟨k, x⟩ := e
    simp only [modify, List.map_cons, get] at ih ⊢
    by_cases hk : k = j
    · subst hk; simp
    · simp [hk, ih]

theorem get_cons (s : State) (i j : Id) (x : Issue) :
    get ((i, x) :: s) j = if i = j then some x else get s j := rfl

theorem at_self (i : Id) (g : Issue → Issue) (y : Issue) : at_ i g i y = g y := by simp [at_]

theorem at_ne {i j : Id} (g : Issue → Issue) (y : Issue) (h : j ≠ i) : at_ i g j y = y := by
  simp [at_, h]

theorem isSome_of_not_isNone {α : Type} {o : Option α} (h : ¬ o.isNone = true) : o.isSome = true := by
  cases o <;> simp_all

theorem isSome_modify (s : State) (f : Id → Issue → Issue) (j : Id) :
    (get (modify s f) j).isSome = (get s j).isSome := by
  simp [get_modify]

theorem parentOf_modify (s : State) (f : Id → Issue → Issue) (hf : ∀ j y, (f j y).parent = y.parent)
    (j : Id) : parentOf (modify s f) j = parentOf s j := by
  simp only [parentOf, get_modify]
  cases get s j <;> simp [hf]

theorem closed_iff {s : State} {i : Id} : Closed s i ↔ ∃ x, get s i = some x ∧ x.status = .done := by
  unfold Closed stat
  cases get s i <;> simp

theorem open_iff {s : State} {i : Id} : Open s i ↔ ∃ x, get s i = some x ∧ x.status ≠ .done := by
  unfold Open Closed stat
  cases get s i <;> simp

theorem closed_modify {s : State} {f : Id → Issue → Issue} {j : Id} :
    Closed (modify s f) j ↔ ∃ x, get s j = some x ∧ (f j x).status = .done := by
  rw [closed_iff, get_modify]
  cases get s j <;> simp

theorem open_modify {s : State} {f : Id → Issue → Issue} {j : Id} :
    Open (modify s f) j ↔ ∃ x, get s j = some x ∧ (f j x).status ≠ .done := by
  rw [open_iff, get_modify]
  cases get s j <;> simp

theorem not_open_of_not_closed {s : State} {i : Id} (hs : (get s i).isSome = true) (hc : ¬ Closed s i) :
    Open s i := ⟨hs, hc⟩

theorem isSome_of_closed {s : State} {i : Id} (h : Closed s i) : (get s i).isSome = true := by
  obtain ⟨x, hx, -⟩ := closed_iff.mp h
  simp [hx]

/-! ## The ancestor relation -/

theorem anc_trans {s : State} {d b a : Id} (h1 : Anc s d b) (h2 : Anc s b a) : Anc s d a := by
  induction h1 with
  | parent hp => exact Anc.up hp h2
  | up hp _ ih => exact Anc.up hp (ih h2)

theorem ancOrSelf_trans {s : State} {d b a : Id} (h1 : AncOrSelf s d b) (h2 : AncOrSelf s b a) :
    AncOrSelf s d a := by
  rcases h1 with rfl | h1
  · exact h2
  · rcases h2 with rfl | h2
    · exact Or.inr h1
    · exact Or.inr (anc_trans h1 h2)

theorem anc_of_ancOrSelf_parent {s : State} {d p a : Id} (hp : parentOf s d = some p)
    (h : AncOrSelf s p a) : Anc s d a := by
  rcases h with rfl | h
  · exact Anc.parent hp
  · exact Anc.up hp h

theorem anc_of_parentOf {s s' : State} (h : ∀ j p, parentOf s' j = some p → parentOf s j = some p)
    {d a : Id} (ha : Anc s' d a) : Anc s d a := by
  induction ha with
  | parent hp => exact Anc.parent (h _ _ hp)
  | up hp _ ih => exact Anc.up (h _ _ hp) ih

theorem anc_congr {s s' : State} (h : ∀ j, parentOf s' j = parentOf s j) {d a : Id} :
    Anc s' d a ↔ Anc s d a :=
  ⟨anc_of_parentOf (fun j p hp => by rw [← h j]; exact hp),
   anc_of_parentOf (fun j p hp => by rw [h j]; exact hp)⟩

theorem ancOrSelf_congr {s s' : State} (h : ∀ j, parentOf s' j = parentOf s j) {d a : Id} :
    AncOrSelf s' d a ↔ AncOrSelf s d a := by
  unfold AncOrSelf
  rw [anc_congr h]

/-- In a linked state, the issue above another exists. -/
theorem isSome_of_anc {s : State} (hl : Linked s) {d a : Id} (h : Anc s d a) :
    (get s a).isSome = true := by
  induction h with
  | parent hp => exact hl _ _ hp
  | up _ _ ih => exact ih

/-! ## Rule 1 under each write -/

theorem rule1_of_frame {s s' : State} (ha : ∀ d a, Anc s' d a → Anc s d a)
    (hc : ∀ j, Closed s' j → Closed s j) (ho : ∀ j, Open s' j → Open s j) (h : Rule1 s) : Rule1 s' :=
  fun d a hda hca hod => h d a (ha d a hda) (hc a hca) (ho d hod)

theorem parent_at {i : Id} {g : Issue → Issue} (hg : ∀ y, (g y).parent = y.parent) :
    ∀ j y, (at_ i g j y).parent = y.parent := by
  intro j y
  unfold at_
  split <;> simp [hg]

theorem reopenWrite_parent (s : State) (i : Id) (st : Status) :
    ∀ j y, (reopenWrite s i st j y).parent = y.parent := by
  intro j y
  unfold reopenWrite reopen
  split
  · rfl
  · split <;> rfl

/-- The links of an accepted status, label or plan write are the links before it. -/
theorem parentOf_at (s : State) (i : Id) (g : Issue → Issue) (hg : ∀ y, (g y).parent = y.parent) :
    ∀ j, parentOf (modify s (at_ i g)) j = parentOf s j :=
  parentOf_modify s _ (parent_at hg)

theorem rule1_setStatus {s s' : State} {i : Id} {st : Status} (h1 : Rule1 s)
    (h : apply s (.setStatus i st) = some s') : Rule1 s' := by
  simp only [apply] at h
  split at h
  · simp at h
  next hn =>
  split at h
  · simp at h
  next hd =>
  split at h
  next hr =>
    obtain rfl := Option.some.inj h
    intro d a hda hca hod
    rw [anc_congr (parentOf_modify s _ (reopenWrite_parent s i st))] at hda
    obtain ⟨x, hx, hxs⟩ := closed_modify.mp hca
    obtain ⟨y, hy, hys⟩ := open_modify.mp hod
    unfold reopenWrite at hxs hys
    by_cases hai : a = i
    · simp [hai] at hxs; exact hr.2 hxs
    simp only [hai, ↓reduceIte] at hxs
    by_cases hra : Anc s i a ∧ Closed s a
    · simp [hra, reopen] at hxs
    simp only [hra, ↓reduceIte] at hxs
    have hsa : Closed s a := closed_iff.mpr ⟨x, hx, hxs⟩
    by_cases hdi : d = i
    · subst hdi; exact hra ⟨hda, hsa⟩
    simp only [hdi, ↓reduceIte] at hys
    by_cases hrd : Anc s i d ∧ Closed s d
    · exact hra ⟨anc_trans hrd.1 hda, hsa⟩
    simp only [hrd, ↓reduceIte] at hys
    exact h1 d a hda hsa (open_iff.mpr ⟨y, hy, hys⟩)
  next hr =>
    obtain rfl := Option.some.inj h
    have hl := parentOf_at s i ({ · with status := st }) (fun _ => rfl)
    intro d a hda hca hod
    rw [anc_congr hl] at hda
    obtain ⟨x, hx, hxs⟩ := closed_modify.mp hca
    obtain ⟨y, hy, hys⟩ := open_modify.mp hod
    unfold at_ at hxs hys
    by_cases hst : st = .done
    · subst hst
      have hno : ¬ HasOpenDesc s i := fun ho => hd ⟨rfl, ho⟩
      by_cases hdi : d = i
      · simp [hdi] at hys
      simp only [hdi, ↓reduceIte] at hys
      by_cases hai : a = i
      · subst hai; exact hno ⟨d, hda, open_iff.mpr ⟨y, hy, hys⟩⟩
      simp only [hai, ↓reduceIte] at hxs
      exact h1 d a hda (closed_iff.mpr ⟨x, hx, hxs⟩) (open_iff.mpr ⟨y, hy, hys⟩)
    · have hic : ¬ Closed s i := fun hc => hr ⟨hc, hst⟩
      by_cases hai : a = i
      · simp [hai] at hxs; exact hst hxs
      simp only [hai, ↓reduceIte] at hxs
      have hsa : Closed s a := closed_iff.mpr ⟨x, hx, hxs⟩
      by_cases hdi : d = i
      · subst hdi
        exact h1 d a hda hsa ⟨isSome_of_not_isNone hn, hic⟩
      simp only [hdi, ↓reduceIte] at hys
      exact h1 d a hda hsa (open_iff.mpr ⟨y, hy, hys⟩)

/-- A write that keeps every status and link keeps rule 1. -/
theorem rule1_at {s : State} {i : Id} {g : Issue → Issue} (hg : ∀ y, (g y).parent = y.parent)
    (hs : ∀ y, (g y).status = y.status) (h1 : Rule1 s) : Rule1 (modify s (at_ i g)) := by
  have hst : ∀ j y, (at_ i g j y).status = y.status := by
    intro j y; unfold at_; split <;> simp [hs]
  refine rule1_of_frame (fun d a h => (anc_congr (parentOf_at s i g hg)).mp h) ?_ ?_ h1
  · intro j hj
    obtain ⟨x, hx, hxs⟩ := closed_modify.mp hj
    exact closed_iff.mpr ⟨x, hx, by rw [hst] at hxs; exact hxs⟩
  · intro j hj
    obtain ⟨x, hx, hxs⟩ := open_modify.mp hj
    exact open_iff.mpr ⟨x, hx, by rw [hst] at hxs; exact hxs⟩

theorem parentOf_cons (s : State) (i j : Id) (x : Issue) :
    parentOf ((i, x) :: s) j = if i = j then x.parent else parentOf s j := by
  unfold parentOf
  rw [get_cons]
  split <;> simp

/-- What lies above an issue after its create: for the new issue, its parent and what is above it;
for any other, what was above it before. -/
theorem anc_create {s : State} {i : Id} {x : Issue} (hl : Linked s) (hi : get s i = none)
    (hp : ∀ p, x.parent = some p → (get s p).isSome = true) {d a : Id}
    (h : Anc ((i, x) :: s) d a) :
    (d ≠ i → Anc s d a) ∧ (d = i → ∃ p, x.parent = some p ∧ AncOrSelf s p a) := by
  induction h with
  | @parent d a hpa =>
    rw [parentOf_cons] at hpa
    by_cases hd : i = d
    · subst hd
      simp only [↓reduceIte] at hpa
      exact ⟨fun h => absurd rfl h, fun _ => ⟨a, hpa, Or.inl rfl⟩⟩
    · simp only [hd, ↓reduceIte] at hpa
      exact ⟨fun _ => Anc.parent hpa, fun h => absurd h.symm hd⟩
  | @up d p a hpp _ ih =>
    rw [parentOf_cons] at hpp
    have hpi : p ≠ i := by
      intro e
      subst e
      by_cases hd : p = d
      · subst hd; simp only [↓reduceIte] at hpp; have := hp _ hpp; simp [hi] at this
      · simp only [hd, ↓reduceIte] at hpp; have := hl _ _ hpp; simp [hi] at this
    have ihp := ih.1 hpi
    by_cases hd : i = d
    · subst hd
      simp only [↓reduceIte] at hpp
      exact ⟨fun h => absurd rfl h, fun _ => ⟨p, hpp, Or.inr ihp⟩⟩
    · simp only [hd, ↓reduceIte] at hpp
      exact ⟨fun _ => Anc.up hpp ihp, fun h => absurd h.symm hd⟩

theorem rule1_create {s s' : State} {i : Id} {x : Issue} (hl : Linked s) (h1 : Rule1 s)
    (h : apply s (.create i x) = some s') : Rule1 s' := by
  simp only [apply] at h
  split at h
  · simp at h
  next hi =>
  have hi : get s i = none := by simpa using hi
  split at h
  next hnone =>
    obtain rfl := Option.some.inj h
    intro d a hda hca hod
    have hc := anc_create hl hi (by simp [hnone]) hda
    by_cases hdi : d = i
    · obtain ⟨p, hp, -⟩ := hc.2 hdi
      simp [hnone] at hp
    have hsd := hc.1 hdi
    have hai : a ≠ i := by
      intro e; subst e; have := isSome_of_anc hl hsd; simp [hi] at this
    rw [closed_iff, get_cons] at hca
    rw [open_iff, get_cons] at hod
    simp only [Ne.symm hai, Ne.symm hdi, ↓reduceIte] at hca hod
    exact h1 d a hsd (closed_iff.mpr hca) (open_iff.mpr hod)
  next p hpx =>
    split at h
    · simp at h
    next hok =>
    obtain rfl := Option.some.inj h
    have hpe : (get s p).isSome = true := isSome_of_not_isNone (fun e => hok (Or.inl e))
    intro d a hda hca hod
    have hc := anc_create hl hi (by intro q hq; rw [hpx] at hq; cases hq; exact hpe) hda
    by_cases hdi : d = i
    · subst hdi
      obtain ⟨q, hq, hqa⟩ := hc.2 rfl
      rw [hpx] at hq
      cases hq
      have hai : a ≠ d := by
        intro e; subst e
        rcases hqa with e | hqa
        · subst e; simp [hi] at hpe
        · have := isSome_of_anc hl hqa; simp [hi] at this
      rw [open_iff, get_cons] at hod
      simp only [↓reduceIte, Option.some.injEq, exists_eq_left'] at hod
      rw [closed_iff, get_cons] at hca
      simp only [Ne.symm hai, ↓reduceIte] at hca
      have hca := closed_iff.mpr hca
      have hpc : ¬ Closed s p := fun hc => hok (Or.inr ⟨hod, hc⟩)
      rcases hqa with rfl | hqa
      · exact hpc hca
      · exact h1 p a hqa hca ⟨hpe, hpc⟩
    · have hsd := hc.1 hdi
      have hai : a ≠ i := by
        intro e; subst e; have := isSome_of_anc hl hsd; simp [hi] at this
      rw [closed_iff, get_cons] at hca
      rw [open_iff, get_cons] at hod
      simp only [Ne.symm hai, Ne.symm hdi, ↓reduceIte] at hca hod
      exact h1 d a hsd (closed_iff.mpr hca) (open_iff.mpr hod)

theorem parentOf_move {s : State} {i q : Id} (hi : (get s i).isSome = true) (j : Id) :
    parentOf (modify s (at_ i ({ · with parent := some q }))) j =
      if j = i then some q else parentOf s j := by
  by_cases hj : j = i
  · subst hj
    cases hg : get s j with
    | none => simp [hg] at hi
    | some y => simp [parentOf, get_modify, hg, at_self]
  · simp only [parentOf, get_modify, hj, ↓reduceIte]
    cases get s j <;> simp [at_ne _ _ hj]

/-- What lies above an issue after a move of `i` under `q`: what was above it before, or, for an
issue at or below `i`, `q` and what is above `q`. -/
theorem anc_move {s : State} {i q : Id} (hi : (get s i).isSome = true) {d a : Id}
    (h : Anc (modify s (at_ i ({ · with parent := some q }))) d a) :
    Anc s d a ∨ (AncOrSelf s d i ∧ AncOrSelf s q a) := by
  induction h with
  | @parent d a hpa =>
    rw [parentOf_move hi] at hpa
    by_cases hd : d = i
    · subst hd; simp at hpa; subst hpa; exact Or.inr ⟨Or.inl rfl, Or.inl rfl⟩
    · simp only [hd, ↓reduceIte] at hpa; exact Or.inl (Anc.parent hpa)
  | @up d p a hpp _ ih =>
    rw [parentOf_move hi] at hpp
    by_cases hd : d = i
    · subst hd
      simp at hpp
      subst hpp
      rcases ih with ih | ih
      · exact Or.inr ⟨Or.inl rfl, Or.inr ih⟩
      · exact Or.inr ⟨Or.inl rfl, ih.2⟩
    · simp only [hd, ↓reduceIte] at hpp
      rcases ih with ih | ih
      · exact Or.inl (Anc.up hpp ih)
      · exact Or.inr ⟨Or.inr (anc_of_ancOrSelf_parent hpp ih.1), ih.2⟩

theorem parentOf_unlink {s : State} {i j p : Id}
    (hp : parentOf (modify s (at_ i ({ · with parent := none }))) j = some p) : parentOf s j = some p := by
  simp only [parentOf, get_modify] at hp ⊢
  cases hg : get s j with
  | none => simp [hg] at hp
  | some y =>
    rw [hg] at hp
    by_cases hj : j = i
    · subst hj; simp [at_self] at hp
    · simpa [at_ne _ _ hj] using hp

theorem anc_unlink {s : State} {i d a : Id}
    (h : Anc (modify s (at_ i ({ · with parent := none }))) d a) : Anc s d a :=
  anc_of_parentOf (fun _ _ => parentOf_unlink) h

theorem status_at {i : Id} {g : Issue → Issue} (hs : ∀ y, (g y).status = y.status) :
    ∀ j y, (at_ i g j y).status = y.status := by
  intro j y; unfold at_; split <;> simp [hs]

theorem closed_at {s : State} {i : Id} {g : Issue → Issue} (hs : ∀ y, (g y).status = y.status)
    {j : Id} : Closed (modify s (at_ i g)) j ↔ Closed s j := by
  rw [closed_modify, closed_iff]
  simp only [status_at hs]

theorem open_at {s : State} {i : Id} {g : Issue → Issue} (hs : ∀ y, (g y).status = y.status)
    {j : Id} : Open (modify s (at_ i g)) j ↔ Open s j := by
  rw [open_modify, open_iff]
  simp only [status_at hs]

theorem rule1_move {s s' : State} {i : Id} {p : Option Id} (h1 : Rule1 s)
    (h : apply s (.move i p) = some s') : Rule1 s' := by
  simp only [apply] at h
  split at h
  · simp at h
  next hn =>
  have hi : (get s i).isSome = true := isSome_of_not_isNone hn
  split at h
  · obtain rfl := Option.some.inj h
    exact rule1_of_frame (fun d a => anc_unlink)
      (fun j => (closed_at (g := ({ · with parent := none })) (fun _ => rfl)).mp)
      (fun j => (open_at (g := ({ · with parent := none })) (fun _ => rfl)).mp) h1
  next q =>
  split at h
  · simp at h
  next hok =>
  obtain rfl := Option.some.inj h
  intro d a hda hca hod
  rw [closed_at (g := ({ · with parent := some q })) (fun _ => rfl)] at hca
  rw [open_at (g := ({ · with parent := some q })) (fun _ => rfl)] at hod
  rcases anc_move hi hda with hda | ⟨hdi, hqa⟩
  · exact h1 d a hda hca hod
  have hio : Open s i := by
    rcases hdi with rfl | hdi
    · exact hod
    · exact ⟨hi, fun hic => h1 d i hdi hic hod⟩
  have hqc : ¬ Closed s q := fun hqc => hok (Or.inr (Or.inr (Or.inr ⟨hio, hqc⟩)))
  have hqe : (get s q).isSome = true := isSome_of_not_isNone (fun e => hok (Or.inl e))
  rcases hqa with rfl | hqa
  · exact hqc hca
  · exact h1 q a hqa hca ⟨hqe, hqc⟩

/-! ## Theorem 1: every write keeps rule 1, and the tree's invariant -/

/-- A refused write leaves the state as it was. -/
theorem step_refused {s : State} {e : Event} (h : apply s e = none) : step s e = s := by
  simp [step, h]

theorem rule1_apply {s s' : State} {e : Event} (hl : Linked s) (h1 : Rule1 s)
    (h : apply s e = some s') : Rule1 s' := by
  cases e with
  | setStatus i st => exact rule1_setStatus h1 h
  | setLabel i b =>
    simp only [apply] at h
    split at h
    · simp at h
    · obtain rfl := Option.some.inj h; exact rule1_at (fun _ => rfl) (fun _ => rfl) h1
  | plan i k =>
    simp only [apply] at h
    split at h
    · simp at h
    · obtain rfl := Option.some.inj h; exact rule1_at (fun _ => rfl) (fun _ => rfl) h1
  | create i x => exact rule1_create hl h1 h
  | move i p => exact rule1_move h1 h

/-- Theorem 1: from any linked state that holds rule 1, every write, accepted or refused, leaves a
state that holds it. -/
theorem rule1_kept (s : State) (e : Event) (hl : Linked s) (h1 : Rule1 s) : Rule1 (step s e) := by
  unfold step
  cases h : apply s e with
  | none => exact h1
  | some s' => exact rule1_apply hl h1 h

theorem wf_of_links {s s' : State} (h : ∀ j, parentOf s' j = parentOf s j)
    (hs : ∀ j, (get s' j).isSome = (get s j).isSome) (hw : WF s) : WF s' :=
  ⟨fun c p hp => by rw [hs]; exact hw.1 c p (by rw [← h c]; exact hp),
   fun i hi => hw.2 i ((anc_congr h).mp hi)⟩

theorem wf_create {s s' : State} {i : Id} {x : Issue} (hw : WF s)
    (h : apply s (.create i x) = some s') : WF s' := by
  simp only [apply] at h
  split at h
  · simp at h
  next hi =>
  have hi : get s i = none := by simpa using hi
  have hgs : ∀ p, (get s p).isSome = true → (get ((i, x) :: s) p).isSome = true := by
    intro p hp
    rw [get_cons]
    split <;> simp_all
  have done : (∀ p, x.parent = some p → (get s p).isSome = true) → WF ((i, x) :: s) := by
    intro hpx
    refine ⟨fun c p hp => ?_, fun d hd => ?_⟩
    · rw [parentOf_cons] at hp
      split at hp
      · exact hgs p (hpx p hp)
      · exact hgs p (hw.1 c p hp)
    · have hc := anc_create hw.1 hi hpx hd
      by_cases hdi : d = i
      · obtain ⟨p, hp, hpa⟩ := hc.2 hdi
        subst hdi
        rcases hpa with rfl | hpa
        · have := hpx _ hp; simp [hi] at this
        · have := isSome_of_anc hw.1 hpa; simp [hi] at this
      · exact hw.2 d (hc.1 hdi)
  split at h
  next hnone =>
    obtain rfl := Option.some.inj h
    exact done (by simp [hnone])
  next p hpx =>
    split at h
    · simp at h
    next hok =>
    obtain rfl := Option.some.inj h
    exact done (by
      intro q hq
      rw [hpx] at hq
      cases hq
      exact isSome_of_not_isNone (fun e => hok (Or.inl e)))

theorem wf_move {s s' : State} {i : Id} {p : Option Id} (hw : WF s)
    (h : apply s (.move i p) = some s') : WF s' := by
  simp only [apply] at h
  split at h
  · simp at h
  next hn =>
  have hi : (get s i).isSome = true := isSome_of_not_isNone hn
  split at h
  · obtain rfl := Option.some.inj h
    refine ⟨fun c q hq => ?_, fun d hd => hw.2 d (anc_unlink hd)⟩
    rw [isSome_modify]
    exact hw.1 c q (parentOf_unlink hq)
  next q =>
  split at h
  · simp at h
  next hok =>
  obtain rfl := Option.some.inj h
  refine ⟨fun c r hr => ?_, fun d hd => ?_⟩
  · rw [isSome_modify]
    rw [parentOf_move hi] at hr
    split at hr
    · cases hr; exact isSome_of_not_isNone (fun e => hok (Or.inl e))
    · exact hw.1 c r hr
  · rcases anc_move hi hd with hd | ⟨hdi, hqd⟩
    · exact hw.2 d hd
    · rcases ancOrSelf_trans hqd hdi with e | hqi
      · exact hok (Or.inr (Or.inl e))
      · exact hok (Or.inr (Or.inr (Or.inl hqi)))

theorem wf_apply {s s' : State} {e : Event} (hw : WF s) (h : apply s e = some s') : WF s' := by
  cases e with
  | setStatus i st =>
    simp only [apply] at h
    split at h
    · simp at h
    split at h
    · simp at h
    split at h
    · obtain rfl := Option.some.inj h
      exact wf_of_links (parentOf_modify s _ (reopenWrite_parent s i st)) (isSome_modify s _) hw
    · obtain rfl := Option.some.inj h
      exact wf_of_links (parentOf_at s i _ (fun _ => rfl)) (isSome_modify s _) hw
  | setLabel i b =>
    simp only [apply] at h
    split at h
    · simp at h
    · obtain rfl := Option.some.inj h
      exact wf_of_links (parentOf_at s i _ (fun _ => rfl)) (isSome_modify s _) hw
  | plan i k =>
    simp only [apply] at h
    split at h
    · simp at h
    · obtain rfl := Option.some.inj h
      exact wf_of_links (parentOf_at s i _ (fun _ => rfl)) (isSome_modify s _) hw
  | create i x => exact wf_create hw h
  | move i p => exact wf_move hw h

/-- Every write keeps the tree's invariant: parent links name issues, and no issue is above
itself. A move that would put an issue at or below itself is refused. -/
theorem wf_kept (s : State) (e : Event) (hw : WF s) : WF (step s e) := by
  unfold step
  cases h : apply s e with
  | none => exact hw
  | some s' => exact wf_apply hw h

/-! ## The axioms check: `lake build` fails when a theorem rests on any other axiom -/

/-- info: 'Tree.rule1_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rule1_kept
/-- info: 'Tree.wf_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wf_kept

end Tree
