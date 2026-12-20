import Cores.Tree.Model

/-!
# The tree model's theorems

Each theorem quantifies over every state. The axioms check at the end makes `lake build` fail when
one rests on an axiom beyond Lean's three standard ones, and `Cores.Tree.Cases` shows each one's
hypotheses met by a concrete state.

- Theorem 1 (`rule1_kept`, `acyclic_kept`, `wf_kept`): every write keeps rule 1 from any state that
  holds it, and keeps the links acyclic and naming issues.
- Theorem 2 (`repair_rule1`, `repair_keeps_links`, `repair_keeps_open`, `repair_idem`): the repair
  reaches rule 1 from any state, changes no link, moves no issue that is not closed, and changes
  nothing the second time. `start_rule1`: listing projects and starting reaches rule 1 for them.
- Theorem 3 (`engine_runs_rule2`, `engine_repair_runs_rule2`, `engine_from_scratch`): the engine's
  own walk-based step keeps its start and stop set equal to rule 2's set.
- Theorem 4 (`hold_stops_subtree`, `hold_then_return`, `return_restarts_what_hold_stopped`,
  `hold_frame`, and the label's): a hold stops exactly the work at and below it, writes elsewhere
  leave that work's records as they were, and the return restarts exactly that work.
  `label_unread`: the label of an issue of a project the deployment does not run is never read.
- The agents (`no_step_no_agent`, `repair_agents`, `repair_slots`, `reopen_agents`).
- The listed projects (`reopen_walk_exact`, `unlisted_never_reopened`, `repair_keeps_unlisted`).
- The transitions (`hold_accepted`, `close_refused`, `close_accepted`, `reopen_accepted`,
  `apply_none_iff`).
-/

namespace Tree

/-! ## Reading a write -/

theorem find_map (l : List (Id × Issue)) (f : Id → Issue → Issue) (j : Id) :
    find (l.map fun e => (e.1, f e.1 e.2)) j = (find l j).map (f j) := by
  induction l with
  | nil => rfl
  | cons e l ih =>
    obtain ⟨k, x⟩ := e
    simp only [List.map_cons, find] at ih ⊢
    by_cases hk : k = j
    · subst hk; simp
    · simp [hk, ih]

theorem get_modify (s : State) (f : Id → Issue → Issue) (j : Id) :
    get (modify s f) j = (get s j).map (f j) :=
  find_map s.issues f j

theorem get_insert (s : State) (i j : Id) (x : Issue) :
    get (insert s i x) j = if i = j then some x else get s j := rfl

@[simp] theorem runs_modify (s : State) (f : Id → Issue → Issue) : (modify s f).runs = s.runs := rfl

theorem at_self (i : Id) (g : Issue → Issue) (y : Issue) : at_ i g i y = g y := by simp [at_]

theorem at_ne {i j : Id} (g : Issue → Issue) (y : Issue) (h : j ≠ i) : at_ i g j y = y := by
  simp [at_, h]

theorem isSome_of_not_isNone {α : Type} {o : Option α} (h : ¬ o.isNone = true) : o.isSome = true := by
  cases o <;> simp_all

theorem not_isNone_of_isSome {α : Type} {o : Option α} (h : o.isSome = true) : ¬ o.isNone = true := by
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

theorem listed_iff {s : State} {i : Id} : Listed s i ↔ ∃ x, get s i = some x ∧ x.project ∈ s.listed := by
  unfold Listed
  cases get s i <;> simp

theorem closed_modify {s : State} {f : Id → Issue → Issue} {j : Id} :
    Closed (modify s f) j ↔ ∃ x, get s j = some x ∧ (f j x).status = .done := by
  rw [closed_iff, get_modify]
  cases get s j <;> simp

theorem open_modify {s : State} {f : Id → Issue → Issue} {j : Id} :
    Open (modify s f) j ↔ ∃ x, get s j = some x ∧ (f j x).status ≠ .done := by
  rw [open_iff, get_modify]
  cases get s j <;> simp

theorem listed_modify {s : State} {f : Id → Issue → Issue} (hf : ∀ j y, (f j y).project = y.project)
    {j : Id} : Listed (modify s f) j ↔ Listed s j := by
  unfold Listed
  rw [get_modify]
  cases get s j <;> simp [hf, modify]

theorem listed_insert {s : State} {i j : Id} {x : Issue} (h : i ≠ j) :
    Listed (insert s i x) j ↔ Listed s j := by
  unfold Listed
  rw [get_insert, ite_eq_right h]
  rfl

theorem isSome_of_closed {s : State} {i : Id} (h : Closed s i) : (get s i).isSome = true := by
  obtain ⟨x, hx, -⟩ := closed_iff.mp h
  simp [hx]

theorem isSome_of_listed {s : State} {i : Id} (h : Listed s i) : (get s i).isSome = true := by
  obtain ⟨x, hx, -⟩ := listed_iff.mp h
  simp [hx]

theorem project_at {i : Id} {g : Issue → Issue} (hg : ∀ y, (g y).project = y.project) :
    ∀ j y, (at_ i g j y).project = y.project := by
  intro j y; unfold at_; split <;> simp [hg]

theorem reopenWrite_project (s : State) (i : Id) (st : Status) :
    ∀ j y, (reopenWrite s i st j y).project = y.project := by
  intro j y
  unfold reopenWrite reopen
  split
  · rfl
  · split <;> rfl

theorem repairWrite_project (s : State) : ∀ j y, (repairWrite s j y).project = y.project := by
  intro j y; unfold repairWrite reopen; split <;> rfl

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

/-! ## Rule 1 under each write -/

/-- The issue at the top of an ancestor relation is named by a link. -/
theorem named_of_anc {s : State} {d a : Id} (h : Anc s d a) : ∃ c, parentOf s c = some a := by
  induction h with
  | @parent d a hp => exact ⟨d, hp⟩
  | up _ _ ih => exact ih

theorem not_named {s : State} {i : Id} (h : ¬ Named s i) : ∀ c, parentOf s c ≠ some i :=
  fun c hc => h ⟨c, mem_keys_of_parentOf hc, hc⟩

/-- A rule 1 statement over any write `ap`: from any state that holds rule 1, every event,
accepted or refused, leaves a state that holds it. -/
def KeepsRule1 (ap : State → Event → Option State) : Prop :=
  ∀ s e, Rule1 s → Rule1 ((ap s e).getD s)

theorem rule1_of_frame {s s' : State} (ha : ∀ d a, Anc s' d a → Anc s d a)
    (hc : ∀ j, RuleClosed s' j → RuleClosed s j) (ho : ∀ j, Open s' j → Open s j) (h : Rule1 s) :
    Rule1 s' :=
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

theorem ruleClosed_at {s : State} {i : Id} {g : Issue → Issue} (hs : ∀ y, (g y).status = y.status)
    (hp : ∀ y, (g y).project = y.project) {j : Id} :
    RuleClosed (modify s (at_ i g)) j ↔ RuleClosed s j := by
  unfold RuleClosed
  rw [listed_modify (f := at_ i g) (project_at hp), closed_at hs]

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
    have hla : Listed s a := (listed_modify (reopenWrite_project s i st)).mp hca.1
    obtain ⟨x, hx, hxs⟩ := closed_modify.mp hca.2
    obtain ⟨y, hy, hys⟩ := open_modify.mp hod
    unfold reopenWrite at hxs hys
    by_cases hai : a = i
    · simp [hai] at hxs; exact hr.2 hxs
    simp only [hai, ↓reduceIte] at hxs
    by_cases hra : Anc s i a ∧ RuleClosed s a
    · simp [hra, reopen] at hxs
    simp only [hra, ↓reduceIte] at hxs
    have hsa : RuleClosed s a := ⟨hla, closed_iff.mpr ⟨x, hx, hxs⟩⟩
    by_cases hdi : d = i
    · subst hdi; exact hra ⟨hda, hsa⟩
    simp only [hdi, ↓reduceIte] at hys
    by_cases hrd : Anc s i d ∧ RuleClosed s d
    · exact hra ⟨anc_trans hrd.1 hda, hsa⟩
    simp only [hrd, ↓reduceIte] at hys
    exact h1 d a hda hsa (open_iff.mpr ⟨y, hy, hys⟩)
  next hr =>
    obtain rfl := Option.some.inj h
    have hl := parentOf_at s i ({ · with status := st }) (fun _ => rfl)
    intro d a hda hca hod
    rw [anc_congr hl] at hda
    have hla : Listed s a :=
      (listed_modify (f := at_ i ({ · with status := st })) (project_at (fun _ => rfl))).mp hca.1
    obtain ⟨x, hx, hxs⟩ := closed_modify.mp hca.2
    obtain ⟨y, hy, hys⟩ := open_modify.mp hod
    unfold at_ at hxs hys
    by_cases hst : st = .done
    · subst hst
      have hno : ¬ (Listed s i ∧ HasOpenDesc s i) := fun ho => hd ⟨rfl, ho⟩
      by_cases hdi : d = i
      · simp [hdi] at hys
      simp only [hdi, ↓reduceIte] at hys
      by_cases hai : a = i
      · subst hai; exact hno ⟨hla, d, hda, open_iff.mpr ⟨y, hy, hys⟩⟩
      simp only [hai, ↓reduceIte] at hxs
      exact h1 d a hda ⟨hla, closed_iff.mpr ⟨x, hx, hxs⟩⟩ (open_iff.mpr ⟨y, hy, hys⟩)
    · have hic : ¬ Closed s i := fun hc => hr ⟨hc, hst⟩
      by_cases hai : a = i
      · simp [hai] at hxs; exact hst hxs
      simp only [hai, ↓reduceIte] at hxs
      have hsa : RuleClosed s a := ⟨hla, closed_iff.mpr ⟨x, hx, hxs⟩⟩
      by_cases hdi : d = i
      · subst hdi
        exact h1 d a hda hsa ⟨isSome_of_not_isNone hn, hic⟩
      simp only [hdi, ↓reduceIte] at hys
      exact h1 d a hda hsa (open_iff.mpr ⟨y, hy, hys⟩)

/-- A write that keeps every status, project and link keeps rule 1. -/
theorem rule1_at {s : State} {i : Id} {g : Issue → Issue} (hg : ∀ y, (g y).parent = y.parent)
    (hs : ∀ y, (g y).status = y.status) (hp : ∀ y, (g y).project = y.project) (h1 : Rule1 s) :
    Rule1 (modify s (at_ i g)) :=
  rule1_of_frame (fun _ _ h => (anc_congr (parentOf_at s i g hg)).mp h)
    (fun _ h => (ruleClosed_at hs hp).mp h) (fun _ h => (open_at hs).mp h) h1

theorem parentOf_insert (s : State) (i j : Id) (x : Issue) :
    parentOf (insert s i x) j = if i = j then x.parent else parentOf s j := by
  unfold parentOf
  rw [get_insert]
  split <;> simp

/-- What lies above an issue after its create, when no link names the new id and the new issue's
parent is not itself: for the new issue, its parent and what is above it; for any other, what was
above it before. -/
theorem anc_create {s : State} {i : Id} {x : Issue} (hno : ∀ c, parentOf s c ≠ some i)
    (hpi : ∀ p, x.parent = some p → p ≠ i) {d a : Id} (h : Anc (insert s i x) d a) :
    (d ≠ i → Anc s d a) ∧ (d = i → ∃ p, x.parent = some p ∧ AncOrSelf s p a) := by
  induction h with
  | @parent d a hpa =>
    rw [parentOf_insert] at hpa
    by_cases hd : i = d
    · subst hd
      simp only [↓reduceIte] at hpa
      exact ⟨fun h => absurd rfl h, fun _ => ⟨a, hpa, Or.inl rfl⟩⟩
    · simp only [hd, ↓reduceIte] at hpa
      exact ⟨fun _ => Anc.parent hpa, fun h => absurd h.symm hd⟩
  | @up d p a hpp _ ih =>
    rw [parentOf_insert] at hpp
    have hpi' : p ≠ i := by
      by_cases hd : i = d
      · subst hd; simp only [↓reduceIte] at hpp; exact hpi p hpp
      · simp only [hd, ↓reduceIte] at hpp; exact fun e => hno d (e ▸ hpp)
    have ihp := ih.1 hpi'
    by_cases hd : i = d
    · subst hd
      simp only [↓reduceIte] at hpp
      exact ⟨fun h => absurd rfl h, fun _ => ⟨p, hpp, Or.inr ihp⟩⟩
    · simp only [hd, ↓reduceIte] at hpp
      exact ⟨fun _ => Anc.up hpp ihp, fun h => absurd h.symm hd⟩

theorem ruleClosed_insert {s : State} {i j : Id} {x : Issue} (h : i ≠ j) :
    RuleClosed (insert s i x) j ↔ RuleClosed s j := by
  unfold RuleClosed Closed stat
  rw [listed_insert h, get_insert, ite_eq_right h]

theorem open_insert {s : State} {i j : Id} {x : Issue} (h : i ≠ j) :
    Open (insert s i x) j ↔ Open s j := by
  unfold Open Closed stat
  rw [get_insert, ite_eq_right h]

theorem rule1_create {s s' : State} {i : Id} {x : Issue} (h1 : Rule1 s)
    (h : apply s (.create i x) = some s') : Rule1 s' := by
  simp only [apply] at h
  split at h
  · simp at h
  next hin =>
  have hi : get s i = none := by
    cases hg : get s i with
    | none => rfl
    | some _ => exact absurd (Or.inl (by simp [hg])) hin
  have hno := not_named (fun hn => hin (Or.inr hn))
  have hai : ∀ {d a}, Anc s d a → a ≠ i := by
    intro d a hsd e; subst e; obtain ⟨c, hc⟩ := named_of_anc hsd; exact hno c hc
  split at h
  next hnone =>
    obtain rfl := Option.some.inj h
    intro d a hda hca hod
    have hc := anc_create hno (by simp [hnone]) hda
    by_cases hdi : d = i
    · obtain ⟨p, hp, -⟩ := hc.2 hdi
      simp [hnone] at hp
    have hsd := hc.1 hdi
    exact h1 d a hsd ((ruleClosed_insert (Ne.symm (hai hsd))).mp hca)
      ((open_insert (Ne.symm hdi)).mp hod)
  next p hpx =>
    split at h
    · simp at h
    next hok =>
    obtain rfl := Option.some.inj h
    have hpe : (get s p).isSome = true := isSome_of_not_isNone (fun e => hok (Or.inl e))
    have hpi : p ≠ i := by intro e; subst e; simp [hi] at hpe
    intro d a hda hca hod
    have hc := anc_create hno (by intro q hq; rw [hpx] at hq; cases hq; exact hpi) hda
    by_cases hdi : d = i
    · subst hdi
      obtain ⟨q, hq, hqa⟩ := hc.2 rfl
      rw [hpx] at hq
      cases hq
      have hai' : a ≠ d := by
        intro e; subst e
        rcases hqa with e | hqa
        · exact hpi e
        · exact hai hqa rfl
      have hxo : x.status ≠ .done := by
        obtain ⟨y, hy, hys⟩ := open_iff.mp hod
        rw [get_insert] at hy
        simp only [↓reduceIte, Option.some.injEq] at hy
        subst hy
        exact hys
      have hsa := (ruleClosed_insert (Ne.symm hai')).mp hca
      have hpc : Closed s p := by
        apply Classical.byContradiction
        intro hpc
        rcases hqa with rfl | hqa'
        · exact hpc hsa.2
        · exact h1 p a hqa' hsa ⟨hpe, hpc⟩
      exact hok (Or.inr ⟨hxo, hpc, a, hqa, hsa⟩)
    · have hsd := hc.1 hdi
      exact h1 d a hsd ((ruleClosed_insert (Ne.symm (hai hsd))).mp hca)
        ((open_insert (Ne.symm hdi)).mp hod)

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
    (hp : parentOf (modify s (at_ i ({ · with parent := none }))) j = some p) :
    parentOf s j = some p := by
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
      (fun j => (ruleClosed_at (g := ({ · with parent := none })) (fun _ => rfl) (fun _ => rfl)).mp)
      (fun j => (open_at (g := ({ · with parent := none })) (fun _ => rfl)).mp) h1
  next q =>
  split at h
  · simp at h
  next hok =>
  obtain rfl := Option.some.inj h
  intro d a hda hca hod
  rw [ruleClosed_at (g := ({ · with parent := some q })) (fun _ => rfl) (fun _ => rfl)] at hca
  rw [open_at (g := ({ · with parent := some q })) (fun _ => rfl)] at hod
  rcases anc_move hi hda with hda | ⟨hdi, hqa⟩
  · exact h1 d a hda hca hod
  have hio : OpenAtOrBelow s i := by
    rcases hdi with rfl | hdi
    · exact Or.inl hod
    · exact Or.inr ⟨d, hdi, hod⟩
  have hqc : Closed s q := by
    apply Classical.byContradiction
    intro hqc
    have hqe : (get s q).isSome = true := isSome_of_not_isNone (fun e => hok (Or.inl e))
    rcases hqa with rfl | hqa'
    · exact hqc hca.2
    · exact h1 q a hqa' hca ⟨hqe, hqc⟩
  exact hok (Or.inr (Or.inr (Or.inr ⟨hio, hqc, a, hqa, hca⟩)))

/-! ## Theorem 1: every write keeps rule 1, and the tree's invariant -/

/-- A refused write leaves the state as it was. -/
theorem step_refused {s : State} {e : Event} (h : apply s e = none) : step s e = s := by
  simp [step, h]

theorem rule1_apply {s s' : State} {e : Event} (h1 : Rule1 s)
    (h : apply s e = some s') : Rule1 s' := by
  cases e with
  | setStatus i st => exact rule1_setStatus h1 h
  | setLabel i b =>
    simp only [apply] at h
    split at h
    · simp at h
    · obtain rfl := Option.some.inj h; exact rule1_at (fun _ => rfl) (fun _ => rfl) (fun _ => rfl) h1
  | plan i k =>
    simp only [apply] at h
    split at h
    · simp at h
    · obtain rfl := Option.some.inj h; exact rule1_at (fun _ => rfl) (fun _ => rfl) (fun _ => rfl) h1
  | create i x => exact rule1_create h1 h
  | move i p => exact rule1_move h1 h

/-- Theorem 1: from any state that holds rule 1 over the listed projects' closed issues, every
write, accepted or refused, leaves a state that holds it. -/
theorem rule1_kept : KeepsRule1 apply := by
  intro s e h1
  cases h : apply s e with
  | none => exact h1
  | some s' => exact rule1_apply h1 h

/-- What a write keeps of the tree's invariant: acyclicity from acyclicity alone, and links that
name issues from links that name issues. -/
def KeepsInvariant (s s' : State) : Prop := (Acyclic s → Acyclic s') ∧ (Linked s → Linked s')

theorem keeps_of_links {s s' : State} (h : ∀ j, parentOf s' j = parentOf s j)
    (hs : ∀ j, (get s' j).isSome = (get s j).isSome) : KeepsInvariant s s' :=
  ⟨fun ha i hi => ha i ((anc_congr h).mp hi),
   fun hl c p hp => by rw [hs]; exact hl c p (by rw [← h c]; exact hp)⟩

theorem keeps_create {s s' : State} {i : Id} {x : Issue} (h : apply s (.create i x) = some s') :
    KeepsInvariant s s' := by
  simp only [apply] at h
  split at h
  · simp at h
  next hin =>
  have hi : get s i = none := by
    cases hg : get s i with
    | none => rfl
    | some _ => exact absurd (Or.inl (by simp [hg])) hin
  have hno := not_named (fun hn => hin (Or.inr hn))
  have hgs : ∀ p, (get s p).isSome = true → (get (insert s i x) p).isSome = true := by
    intro p hp
    rw [get_insert]
    split <;> simp_all
  have done : (∀ p, x.parent = some p → (get s p).isSome = true) → KeepsInvariant s (insert s i x) := by
    intro hpx
    have hpi : ∀ p, x.parent = some p → p ≠ i := by
      intro p hp e; subst e; have := hpx _ hp; simp [hi] at this
    refine ⟨fun ha d hd => ?_, fun hl c p hp => ?_⟩
    · have hc := anc_create hno hpi hd
      by_cases hdi : d = i
      · obtain ⟨p, hp, hpa⟩ := hc.2 hdi
        subst hdi
        rcases hpa with rfl | hpa
        · exact hpi _ hp rfl
        · obtain ⟨c, hc⟩ := named_of_anc hpa; exact hno c hc
      · exact ha d (hc.1 hdi)
    · rw [parentOf_insert] at hp
      split at hp
      · exact hgs p (hpx p hp)
      · exact hgs p (hl c p hp)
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

theorem keeps_move {s s' : State} {i : Id} {p : Option Id} (h : apply s (.move i p) = some s') :
    KeepsInvariant s s' := by
  simp only [apply] at h
  split at h
  · simp at h
  next hn =>
  have hi : (get s i).isSome = true := isSome_of_not_isNone hn
  split at h
  · obtain rfl := Option.some.inj h
    refine ⟨fun ha d hd => ha d (anc_unlink hd), fun hl c q hq => ?_⟩
    rw [isSome_modify]
    exact hl c q (parentOf_unlink hq)
  next q =>
  split at h
  · simp at h
  next hok =>
  obtain rfl := Option.some.inj h
  refine ⟨fun ha d hd => ?_, fun hl c r hr => ?_⟩
  · rcases anc_move hi hd with hd | ⟨hdi, hqd⟩
    · exact ha d hd
    · rcases ancOrSelf_trans hqd hdi with e | hqi
      · exact hok (Or.inr (Or.inl e))
      · exact hok (Or.inr (Or.inr (Or.inl hqi)))
  · rw [isSome_modify]
    rw [parentOf_move hi] at hr
    split at hr
    · cases hr; exact isSome_of_not_isNone (fun e => hok (Or.inl e))
    · exact hl c r hr

theorem keeps_apply {s s' : State} {e : Event} (h : apply s e = some s') : KeepsInvariant s s' := by
  cases e with
  | setStatus i st =>
    simp only [apply] at h
    split at h
    · simp at h
    split at h
    · simp at h
    split at h
    · obtain rfl := Option.some.inj h
      exact keeps_of_links (parentOf_modify s _ (reopenWrite_parent s i st)) (isSome_modify s _)
    · obtain rfl := Option.some.inj h
      exact keeps_of_links (parentOf_at s i _ (fun _ => rfl)) (isSome_modify s _)
  | setLabel i b =>
    simp only [apply] at h
    split at h
    · simp at h
    · obtain rfl := Option.some.inj h
      exact keeps_of_links (parentOf_at s i _ (fun _ => rfl)) (isSome_modify s _)
  | plan i k =>
    simp only [apply] at h
    split at h
    · simp at h
    · obtain rfl := Option.some.inj h
      exact keeps_of_links (parentOf_at s i _ (fun _ => rfl)) (isSome_modify s _)
  | create i x => exact keeps_create h
  | move i p => exact keeps_move h

theorem keeps_step (s : State) (e : Event) : KeepsInvariant s (step s e) := by
  unfold step
  cases h : apply s e with
  | none => exact ⟨id, id⟩
  | some s' => exact keeps_apply h

/-- Every write keeps the parent links acyclic, from any acyclic state: a move that would put an
issue at or below itself is refused, and so is a create of an id a link already names. -/
theorem acyclic_kept (s : State) (e : Event) (ha : Acyclic s) : Acyclic (step s e) :=
  (keeps_step s e).1 ha

/-- Every write keeps the tree's invariant: parent links name issues, and no issue is above
itself. -/
theorem wf_kept (s : State) (e : Event) (hw : WF s) : WF (step s e) :=
  ⟨(keeps_step s e).2 hw.1, (keeps_step s e).1 hw.2⟩

theorem wf_of_links {s s' : State} (h : ∀ j, parentOf s' j = parentOf s j)
    (hs : ∀ j, (get s' j).isSome = (get s j).isSome) (hw : WF s) : WF s' :=
  ⟨(keeps_of_links h hs).2 hw.1, (keeps_of_links h hs).1 hw.2⟩

/-! ## Theorem 2: the start-up repair -/

theorem get_repair (s : State) (j : Id) : get (repair s) j = (get s j).map (repairWrite s j) :=
  get_modify s _ j

theorem modify_id (s : State) : modify s (fun _ y => y) = s := by
  obtain ⟨l, L⟩ := s
  simp only [modify, State.mk.injEq, and_true]
  induction l with
  | nil => rfl
  | cons e l ih => simp [ih]

/-- A repair's link rule, as a statement over any repair `rep`. -/
def RepairKeepsLinks (rep : State → State) : Prop := ∀ s j, parentOf (rep s) j = parentOf s j

/-- The repair changes no link. -/
theorem repair_keeps_links : RepairKeepsLinks repair := fun s =>
  parentOf_modify s _ (by intro j y; unfold repairWrite reopen; split <;> rfl)

/-- The repair changes no label. -/
theorem repair_keeps_labels (s : State) (j : Id) :
    (get (repair s) j).map Issue.label = (get s j).map Issue.label := by
  rw [get_repair]
  cases get s j <;> simp [repairWrite, reopen]; split <;> rfl

/-- The repair moves no issue that is not closed: a held or working issue keeps its record. -/
theorem repair_keeps_open (s : State) (j : Id) (h : ¬ Closed s j) : get (repair s) j = get s j := by
  rw [get_repair]
  cases get s j <;> simp [repairWrite, RuleClosed, h]

/-- The repair reopens no issue of an unlisted project. -/
theorem repair_keeps_unlisted (s : State) (j : Id) (h : ¬ Listed s j) : get (repair s) j = get s j := by
  rw [get_repair]
  cases get s j <;> simp [repairWrite, RuleClosed, h]

/-- A closed issue with no open issue below it keeps its record. -/
theorem repair_keeps_closed (s : State) (j : Id) (h : ¬ HasOpenDesc s j) :
    get (repair s) j = get s j := by
  rw [get_repair]
  cases get s j <;> simp [repairWrite, h]

/-- Each closed issue of a listed project with an open issue below it takes `reopen`, the write a
child's reopen makes on each such issue above it. -/
theorem repair_reopens (s : State) (j : Id) (hc : RuleClosed s j) (ho : HasOpenDesc s j) :
    get (repair s) j = (get s j).map reopen := by
  rw [get_repair]
  cases get s j <;> simp [repairWrite, hc, ho]

/-- The repair is the reopen walk of every open issue: it reopens `j` exactly when the walk from
some open issue below `j` would. -/
theorem repair_is_walk (s : State) (j : Id) :
    (RuleClosed s j ∧ HasOpenDesc s j) ↔ ∃ d, Open s d ∧ (Anc s d j ∧ RuleClosed s j) := by
  constructor
  · rintro ⟨hc, d, hd, ho⟩; exact ⟨d, ho, hd, hc⟩
  · rintro ⟨d, ho, hd, hc⟩; exact ⟨hc, d, hd, ho⟩

theorem listed_repair {s : State} {a : Id} : Listed (repair s) a ↔ Listed s a :=
  listed_modify (repairWrite_project s)

theorem closed_repair {s : State} {a : Id} (h : RuleClosed (repair s) a) :
    RuleClosed s a ∧ ¬ HasOpenDesc s a := by
  have hl : Listed s a := listed_repair.mp h.1
  obtain ⟨x, hx, hxs⟩ := closed_modify.mp h.2
  unfold repairWrite at hxs
  by_cases hc : RuleClosed s a ∧ HasOpenDesc s a
  · simp [hc, reopen] at hxs
  · rw [ite_eq_right hc] at hxs
    have hca : RuleClosed s a := ⟨hl, closed_iff.mpr ⟨x, hx, hxs⟩⟩
    exact ⟨hca, fun ho => hc ⟨hca, ho⟩⟩

theorem open_repair {s : State} {d : Id} (h : Open (repair s) d) :
    Open s d ∨ HasOpenDesc s d := by
  obtain ⟨y, hy, hys⟩ := open_modify.mp h
  unfold repairWrite at hys
  by_cases hc : RuleClosed s d ∧ HasOpenDesc s d
  · exact Or.inr hc.2
  · rw [ite_eq_right hc] at hys
    exact Or.inl (open_iff.mpr ⟨y, hy, hys⟩)

/-- Theorem 2: the repair reaches rule 1 from any state, today's closed parents with open children
and held parents with working children among them; no invariant is assumed. -/
theorem repair_rule1 (s : State) : Rule1 (repair s) := by
  intro d a hda hca hod
  rw [anc_congr (repair_keeps_links s)] at hda
  obtain ⟨-, hno⟩ := closed_repair hca
  rcases open_repair hod with ho | ⟨d', hd', ho'⟩
  · exact hno ⟨d, hda, ho⟩
  · exact hno ⟨d', anc_trans hd' hda, ho'⟩

/-- Listing projects and starting reaches rule 1 over every listed project, from any state. -/
theorem start_rule1 (s : State) (L : List Nat) : Rule1 (start s L) :=
  repair_rule1 _

/-- The repair of a repaired state changes nothing. -/
theorem repair_idem (s : State) : repair (repair s) = repair s := by
  have hid : ∀ j y, repairWrite (repair s) j y = y := by
    intro j y
    unfold repairWrite
    apply ite_eq_right
    rintro ⟨hc, d, hd, ho⟩
    exact repair_rule1 s d j hd hc ho
  show modify (repair s) (repairWrite (repair s)) = repair s
  have : repairWrite (repair s) = fun _ y => y := funext fun j => funext fun y => hid j y
  rw [this, modify_id]

theorem repair_wf (s : State) (hw : WF s) : WF (repair s) :=
  wf_of_links (repair_keeps_links s) (isSome_modify s _) hw

/-! ## Theorem 3: the engine's start and stop set is rule 2's set after every event -/

theorem anc_frame_back {s s' : State} {d a : Id} (ha : Anc s' d a) :
    (∀ c, AncOrSelf s' d c → get s c = get s' c) → Anc s d a := by
  induction ha with
  | @parent d a hp =>
    intro h
    have e := h d (Or.inl rfl)
    exact Anc.parent (by unfold parentOf at hp ⊢; rw [e]; exact hp)
  | @up d p a hp _ ih =>
    intro h
    have e := h d (Or.inl rfl)
    exact Anc.up (by unfold parentOf at hp ⊢; rw [e]; exact hp)
      (ih (fun c hc => h c (Or.inr (anc_of_ancOrSelf_parent hp hc))))

theorem anc_frame_fwd {s s' : State} {d a : Id} (ha : Anc s d a) :
    (∀ c, AncOrSelf s' d c → get s c = get s' c) → Anc s' d a := by
  induction ha with
  | @parent d a hp =>
    intro h
    have e := h d (Or.inl rfl)
    exact Anc.parent (by unfold parentOf at hp ⊢; rw [← e]; exact hp)
  | @up d p a hp _ ih =>
    intro h
    have e := h d (Or.inl rfl)
    have hp' : parentOf s' d = some p := by unfold parentOf at hp ⊢; rw [← e]; exact hp
    exact Anc.up hp' (ih (fun c hc => h c (Or.inr (anc_of_ancOrSelf_parent hp' hc))))

theorem blocks_congr {s s' : State} {a : Id} (hg : get s a = get s' a) (hr : s.runs = s'.runs) :
    Blocks s a ↔ Blocks s' a := by
  unfold Blocks; rw [hg, hr]

/-- Rule 2 at `d` reads only the records at and above `d`, and the projects the deployment runs. -/
theorem runnable_frame {s s' : State} {d : Id} (hr : s.runs = s'.runs)
    (h : ∀ c, AncOrSelf s' d c → get s c = get s' c) : Runnable s d ↔ Runnable s' d := by
  have hself := h d (Or.inl rfl)
  have hanc : ∀ a, AncOrSelf s d a ↔ AncOrSelf s' d a := fun a =>
    ⟨fun ha => ha.imp id (fun ha => anc_frame_fwd ha h),
     fun ha => ha.imp id (fun ha => anc_frame_back ha h)⟩
  have hw : Working s d ↔ Working s' d := by unfold Working stat; rw [hself]
  have hs : Served s d ↔ Served s' d := by unfold Served; rw [hself, hr]
  unfold Runnable
  rw [hw, hs]
  constructor
  · rintro ⟨hw, hs, hb⟩
    refine ⟨hw, hs, fun a ha => ?_⟩
    rw [← blocks_congr (h a ha) hr]
    exact hb a ((hanc a).mpr ha)
  · rintro ⟨hw, hs, hb⟩
    refine ⟨hw, hs, fun a ha => ?_⟩
    have ha' := (hanc a).mp ha
    rw [blocks_congr (h a ha') hr]
    exact hb a ha'

theorem runnable_congr {s s' : State} (hr : s.runs = s'.runs) (h : ∀ j, get s j = get s' j) (d : Id) :
    Runnable s d ↔ Runnable s' d :=
  runnable_frame hr (fun c _ => h c)

theorem blocksB_iff (s : State) (a : Id) : blocksB s a = true ↔ Blocks s a := by
  unfold blocksB Blocks
  cases get s a <;> simp

theorem workingB_iff (s : State) (d : Id) : workingB s d = true ↔ Working s d ∧ Served s d := by
  unfold workingB Working Served stat
  cases get s d <;> simp

/-- The engine's walk-based check is rule 2. -/
theorem engineCheck_iff (s : State) (d : Id) : engineCheck s d = true ↔ Runnable s d := by
  rw [runnable_iff]
  unfold engineCheck
  simp only [Bool.and_eq_true, Bool.not_eq_true', List.all_eq_true, workingB_iff]
  constructor
  · rintro ⟨⟨⟨hw, hs⟩, hb⟩, ha⟩
    refine ⟨hw, hs, fun h => ?_, fun a hm h => ?_⟩
    · rw [← blocksB_iff] at h; rw [h] at hb; exact nomatch hb
    · have := ha a hm; rw [← blocksB_iff] at h; rw [h] at this; exact nomatch this
  · rintro ⟨hw, hs, hb, ha⟩
    refine ⟨⟨⟨hw, hs⟩, ?_⟩, fun a hm => ?_⟩
    · cases e : blocksB s d
      · rfl
      · exact absurd ((blocksB_iff s d).mp e) hb
    · cases e : blocksB s a
      · rfl
      · exact absurd ((blocksB_iff s a).mp e) (ha a hm)

/-- The engine's walk-based test of "at or below a changed row" is `AncOrSelf`. -/
theorem below_iff (s : State) (rows : List Id) (d : Id) :
    below s rows d = true ↔ ∃ c, c ∈ rows ∧ AncOrSelf s d c := by
  unfold below AncOrSelf
  simp only [List.any_eq_true, Bool.or_eq_true, beq_iff_eq, List.contains_iff_mem]
  constructor
  · rintro ⟨c, hc, rfl | hm⟩
    · exact ⟨c, hc, Or.inl rfl⟩
    · exact ⟨c, hc, Or.inr ((anc_iff_mem_up s d c).mpr hm)⟩
  · rintro ⟨c, hc, rfl | ha⟩
    · exact ⟨d, hc, Or.inl rfl⟩
    · exact ⟨c, hc, Or.inr ((anc_iff_mem_up s d c).mp ha)⟩

/-- The engine's step is right whenever every row the write changed is among `rows` and the
projects the deployment runs are the same. -/
theorem engineStep_correct {s s' : State} {rows : List Id} {E : Id → Bool} (hr : s.runs = s'.runs)
    (frame : ∀ c, get s c ≠ get s' c → c ∈ rows) (hE : ∀ d, E d = true ↔ Runnable s d) (d : Id) :
    engineStep s' rows E d = true ↔ Runnable s' d := by
  unfold engineStep
  split
  · exact engineCheck_iff s' d
  next hn =>
    rw [hE]
    apply runnable_frame hr
    intro c hc
    apply Classical.byContradiction
    intro hne
    exact hn ((below_iff s' rows d).mpr ⟨c, frame c hne, hc⟩)

theorem get_at_ne {s : State} {i c : Id} {g : Issue → Issue} (h : c ≠ i) :
    get (modify s (at_ i g)) c = get s c := by
  rw [get_modify]
  cases get s c <;> simp [at_ne _ _ h]

/-- No write changes the projects the deployment runs. -/
theorem runs_apply {s s' : State} {e : Event} (h : apply s e = some s') : s'.runs = s.runs := by
  cases e with
  | setStatus i st =>
    simp only [apply] at h
    split at h
    · simp at h
    split at h
    · simp at h
    split at h <;> (obtain rfl := Option.some.inj h; rfl)
  | setLabel i b =>
    simp only [apply] at h
    split at h
    · simp at h
    · obtain rfl := Option.some.inj h; rfl
  | plan i k =>
    simp only [apply] at h
    split at h
    · simp at h
    · obtain rfl := Option.some.inj h; rfl
  | create i x =>
    simp only [apply] at h
    split at h
    · simp at h
    split at h
    · obtain rfl := Option.some.inj h; rfl
    split at h
    · simp at h
    · obtain rfl := Option.some.inj h; rfl
  | move i p =>
    simp only [apply] at h
    split at h
    · simp at h
    split at h
    · obtain rfl := Option.some.inj h; rfl
    split at h
    · simp at h
    · obtain rfl := Option.some.inj h; rfl

theorem runs_step (s : State) (e : Event) : (step s e).runs = s.runs := by
  unfold step
  cases h : apply s e with
  | none => rfl
  | some s' => exact runs_apply h

/-- Every row an accepted write changes is among the rows the engine reads again. -/
theorem touched_frame (s : State) (e : Event) :
    ∀ c, get s c ≠ get (step s e) c → c ∈ touched s e := by
  intro c hc
  unfold step at hc
  cases h : apply s e with
  | none => simp [h] at hc
  | some s' =>
  rw [h] at hc
  simp only [Option.getD_some] at hc
  have at_frame : ∀ (i : Id) (g : Issue → Issue), s' = modify s (at_ i g) → c = i := by
    intro i g hs
    subst hs
    apply Classical.byContradiction
    intro hci
    exact hc (get_at_ne hci).symm
  cases e with
  | setStatus i st =>
    simp only [apply] at h
    split at h
    · simp at h
    split at h
    · simp at h
    split at h
    next hr =>
      obtain rfl := Option.some.inj h
      simp only [touched]
      rw [ite_eq_left hr]
      simp only [List.mem_cons, List.mem_filter, decide_eq_true_eq]
      rw [get_modify] at hc
      by_cases hci : c = i
      · exact Or.inl hci
      by_cases hra : Anc s i c ∧ RuleClosed s c
      · obtain ⟨x, hx, -⟩ := closed_iff.mp hra.2.2
        exact Or.inr ⟨mem_keys_of_get hx, hra⟩
      · exfalso
        apply hc
        cases get s c <;> simp [reopenWrite, hci, hra]
    next hr =>
      obtain rfl := Option.some.inj h
      simp only [touched]
      rw [ite_eq_right hr]
      simp only [List.mem_singleton]
      exact at_frame i _ rfl
  | setLabel i b =>
    simp only [apply] at h
    split at h
    · simp at h
    · obtain rfl := Option.some.inj h
      simp only [touched, List.mem_singleton]
      exact at_frame i _ rfl
  | plan i k =>
    simp only [apply] at h
    split at h
    · simp at h
    · obtain rfl := Option.some.inj h
      simp only [touched, List.mem_singleton]
      exact at_frame i _ rfl
  | move i p =>
    simp only [apply] at h
    split at h
    · simp at h
    split at h
    · obtain rfl := Option.some.inj h
      simp only [touched, List.mem_singleton]
      exact at_frame i _ rfl
    split at h
    · simp at h
    · obtain rfl := Option.some.inj h
      simp only [touched, List.mem_singleton]
      exact at_frame i _ rfl
  | create i x =>
    simp only [touched, List.mem_singleton]
    have hs' : s' = insert s i x := by
      simp only [apply] at h
      split at h
      · simp at h
      split at h
      · exact (Option.some.inj h).symm
      split at h
      · simp at h
      · exact (Option.some.inj h).symm
    subst hs'
    apply Classical.byContradiction
    intro hci
    apply hc
    rw [get_insert, ite_eq_right (Ne.symm hci)]

/-- The engine's step as a statement over any engine `eng`: from a set that is rule 2's, the set
after any event is rule 2's set of the state after it. -/
def EngineRunsRule2 (eng : State → Event → (Id → Bool) → Id → Bool) : Prop :=
  ∀ s e E, (∀ d, E d = true ↔ Runnable s d) → ∀ d, eng s e E d = true ↔ Runnable (step s e) d

/-- Theorem 3: the engine's own step keeps its start and stop set equal to rule 2's set. -/
theorem engine_runs_rule2 : EngineRunsRule2 engine := fun s e _ hE d =>
  engineStep_correct (runs_step s e).symm (touched_frame s e) hE d

theorem repair_frame (s : State) : ∀ c, get s c ≠ get (repair s) c → c ∈ repairRows s := by
  intro c hc
  simp only [repairRows, List.mem_filter, decide_eq_true_eq]
  by_cases hr : RuleClosed s c ∧ HasOpenDesc s c
  · obtain ⟨x, hx, -⟩ := closed_iff.mp hr.1.2
    exact ⟨mem_keys_of_get hx, hr⟩
  · exfalso
    apply hc
    rw [get_repair]
    cases get s c <;> simp [repairWrite, hr]

/-- Theorem 3 at Dispatch's start: the engine's step over the repair's rows. -/
theorem engine_repair_runs_rule2 (s : State) (E : Id → Bool) (hE : ∀ d, E d = true ↔ Runnable s d)
    (d : Id) : engineRepair s E d = true ↔ Runnable (repair s) d :=
  engineStep_correct (s := s) (s' := repair s) rfl (repair_frame s) hE d

/-- Theorem 3 over any sequence of events. -/
theorem engine_run_runs_rule2 (es : List Event) :
    ∀ s E, (∀ d, E d = true ↔ Runnable s d) → ∀ d, engineRun s es E d = true ↔ Runnable (run s es) d := by
  induction es with
  | nil => intro s E hE d; exact hE d
  | cons e es ih =>
    intro s E hE d
    exact ih (step s e) (engine s e E) (engine_runs_rule2 s e E hE) d

/-- From rule 2's set of any state, the engine's own steps over any events end at rule 2's set
computed from scratch. -/
theorem engine_from_scratch (s : State) (es : List Event) (d : Id) :
    engineRun s es (runnableSet s) d = true ↔ Runnable (run s es) d :=
  engine_run_runs_rule2 es s (runnableSet s) (fun d => by simp [runnableSet]) d

/-! ## Theorem 4: a hold or a label removal, and the return -/

theorem ne_done_of_held {h : Status} (hh : h.held = true) : h ≠ .done := by
  cases h <;> simp_all [Status.held]

/-- A status write that is no reopen and no refused close writes its issue alone. -/
theorem apply_status_plain {s : State} {p : Id} {st : Status} (hp : (get s p).isSome = true)
    (hd : ¬ (st = .done ∧ Listed s p ∧ HasOpenDesc s p)) (hr : ¬ (Closed s p ∧ st ≠ .done)) :
    apply s (.setStatus p st) = some (modify s (at_ p ({ · with status := st }))) := by
  simp only [apply]
  rw [ite_eq_right (not_isNone_of_isSome hp), ite_eq_right hd, ite_eq_right hr]

theorem apply_reopen {s : State} {i : Id} {st : Status} (hc : Closed s i) (hst : st ≠ .done) :
    apply s (.setStatus i st) = some (modify s (reopenWrite s i st)) := by
  simp only [apply]
  rw [ite_eq_right (not_isNone_of_isSome (isSome_of_closed hc)),
    ite_eq_right (fun h : st = .done ∧ Listed s i ∧ HasOpenDesc s i => hst h.1),
    ite_eq_left (show Closed s i ∧ st ≠ .done from ⟨hc, hst⟩)]

theorem step_status_open {s : State} {p : Id} {st : Status} (hp : Open s p) (hst : st ≠ .done) :
    step s (.setStatus p st) = modify s (at_ p ({ · with status := st })) := by
  unfold step
  rw [apply_status_plain hp.1 (fun h => hst h.1) (fun h => hp.2 h.1)]
  rfl

theorem step_reopen {s : State} {i : Id} {st : Status} (hc : Closed s i) (hst : st ≠ .done) :
    step s (.setStatus i st) = modify s (reopenWrite s i st) := by
  unfold step
  rw [apply_reopen hc hst]
  rfl

theorem step_label {s : State} {p : Id} {b : Bool} (hp : (get s p).isSome = true) :
    step s (.setLabel p b) = modify s (at_ p ({ · with label := b })) := by
  unfold step
  simp only [apply]
  rw [ite_eq_right (not_isNone_of_isSome hp)]
  rfl

/-- A write of `p` alone that makes `p` block: rule 2 stops exactly what was runnable at and below
`p`, and every other issue keeps its place. -/
theorem runnable_at_blocking {s : State} {p : Id} {g : Issue → Issue}
    (hg : ∀ y, (g y).parent = y.parent) (hb : Blocks (modify s (at_ p g)) p) (d : Id) :
    Runnable (modify s (at_ p g)) d ↔ Runnable s d ∧ ¬ AncOrSelf s d p := by
  have hl := parentOf_at s p g hg
  by_cases hdp : AncOrSelf s d p
  · simp only [hdp, not_true_eq_false, and_false, iff_false]
    rintro ⟨-, -, hbk⟩
    exact hbk p ((ancOrSelf_congr hl).mpr hdp) hb
  · simp only [hdp, not_false_eq_true, and_true]
    refine runnable_frame rfl (fun c hc => get_at_ne ?_)
    rintro rfl
    exact hdp hc

/-- Theorem 4, the hold: a hold of an open issue `p` changes no other issue's record, so no status
below `p` changes. -/
theorem hold_keeps_others {s : State} {p : Id} {h : Status} (hp : Open s p) (hh : h.held = true)
    (j : Id) (hj : j ≠ p) : get (step s (.setStatus p h)) j = get s j := by
  rw [step_status_open hp (ne_done_of_held hh)]
  exact get_at_ne hj

/-- Theorem 4, the hold: rule 2 stops exactly what was runnable at and below the held issue. -/
theorem hold_stops_subtree {s : State} {p : Id} {h : Status} (hp : Open s p) (hh : h.held = true)
    (d : Id) : Runnable (step s (.setStatus p h)) d ↔ Runnable s d ∧ ¬ AncOrSelf s d p := by
  rw [step_status_open hp (ne_done_of_held hh)]
  refine runnable_at_blocking (g := ({ · with status := h })) (fun _ => rfl) ?_ d
  obtain ⟨x, hx⟩ := Option.isSome_iff_exists.mp hp.1
  simp [Blocks, get_modify, hx, at_self, hh]

/-- Theorem 4, the return: the issue's own status back gives back every record. -/
theorem hold_then_return {s : State} {p : Id} {x : Issue} {h : Status} (hx : get s p = some x)
    (hxs : x.status ≠ .done) (hh : h.held = true) (j : Id) :
    get (step (step s (.setStatus p h)) (.setStatus p x.status)) j = get s j := by
  have hp : Open s p := open_iff.mpr ⟨x, hx, hxs⟩
  rw [step_status_open hp (ne_done_of_held hh)]
  have hp1 : Open (modify s (at_ p ({ · with status := h }))) p :=
    open_iff.mpr ⟨_, by rw [get_modify, hx]; rfl, by simp [at_self, ne_done_of_held hh]⟩
  rw [step_status_open hp1 hxs, get_modify, get_modify]
  by_cases hj : j = p
  · subst hj; rw [hx]; simp only [Option.map_some, at_self]
  · cases get s j <;> simp [at_ne _ _ hj]

/-- Theorem 4: the return starts exactly the work the hold stopped: the issues runnable at and
below `p` before the hold. -/
theorem return_restarts_what_hold_stopped {s : State} {p : Id} {x : Issue} {h : Status}
    (hx : get s p = some x) (hxs : x.status ≠ .done) (hh : h.held = true) (d : Id) :
    (Runnable (step (step s (.setStatus p h)) (.setStatus p x.status)) d ↔ Runnable s d) ∧
    (Runnable (step (step s (.setStatus p h)) (.setStatus p x.status)) d ∧
        ¬ Runnable (step s (.setStatus p h)) d ↔ Runnable s d ∧ AncOrSelf s d p) := by
  have hp : Open s p := open_iff.mpr ⟨x, hx, hxs⟩
  have h2 := runnable_congr (by rw [runs_step, runs_step]) (hold_then_return hx hxs hh) d
  have h1 := hold_stops_subtree hp hh d
  refine ⟨h2, ?_⟩
  rw [h2, h1]
  constructor
  · rintro ⟨hr, hn⟩
    exact ⟨hr, Classical.byContradiction fun hd => hn ⟨hr, hd⟩⟩
  · rintro ⟨hr, hd⟩
    exact ⟨hr, fun h => h.2 hd⟩

/-- Theorem 4, the label: a label removal of an issue of a project the deployment runs stops exactly
what was runnable at and below the issue. -/
theorem unlabel_stops_subtree {s : State} {p : Id} {x : Issue} (hx : get s p = some x)
    (hrun : x.project ∈ s.runs) (d : Id) :
    Runnable (step s (.setLabel p false)) d ↔ Runnable s d ∧ ¬ AncOrSelf s d p := by
  have hp : (get s p).isSome = true := by simp [hx]
  rw [step_label hp]
  refine runnable_at_blocking (g := ({ · with label := false })) (fun _ => rfl) ?_ d
  unfold Blocks
  rw [runs_modify, get_modify, hx]
  simp [at_self, hrun]

/-- Theorem 4, the label back gives back every record. -/
theorem unlabel_then_label {s : State} {p : Id} {x : Issue} (hx : get s p = some x) (j : Id) :
    get (step (step s (.setLabel p false)) (.setLabel p x.label)) j = get s j := by
  have hp : (get s p).isSome = true := by simp [hx]
  rw [step_label hp]
  have hp1 : (get (modify s (at_ p ({ · with label := false }))) p).isSome = true := by
    rw [isSome_modify]; exact hp
  rw [step_label hp1, get_modify, get_modify]
  by_cases hj : j = p
  · subst hj; rw [hx]; simp only [Option.map_some, at_self]
  · cases get s j <;> simp [at_ne _ _ hj]

/-- Theorem 4, the label: the label back restarts exactly the work the removal stopped. -/
theorem relabel_restarts_what_unlabel_stopped {s : State} {p : Id} {x : Issue}
    (hx : get s p = some x) (hrun : x.project ∈ s.runs) (d : Id) :
    (Runnable (step (step s (.setLabel p false)) (.setLabel p x.label)) d ↔ Runnable s d) ∧
    (Runnable (step (step s (.setLabel p false)) (.setLabel p x.label)) d ∧
        ¬ Runnable (step s (.setLabel p false)) d ↔ Runnable s d ∧ AncOrSelf s d p) := by
  have h2 := runnable_congr (by rw [runs_step, runs_step]) (unlabel_then_label hx) d
  have h1 := unlabel_stops_subtree hx hrun d
  refine ⟨h2, ?_⟩
  rw [h2, h1]
  constructor
  · rintro ⟨hr, hn⟩
    exact ⟨hr, Classical.byContradiction fun hd => hn ⟨hr, hd⟩⟩
  · rintro ⟨hr, hd⟩
    exact ⟨hr, fun h => h.2 hd⟩

/-- Rule 2's label rule, as a statement over any reading `R` of rule 2: a change of the label of an
issue of a project the deployment does not run changes no issue's place. -/
def LabelUnread (R : State → Id → Prop) : Prop :=
  ∀ s a b d x, get s a = some x → x.project ∉ s.runs →
    (R (modify s (at_ a ({ · with label := b }))) d ↔ R s d)

theorem stat_at {s : State} {i d : Id} {g : Issue → Issue} (hs : ∀ y, (g y).status = y.status) :
    stat (modify s (at_ i g)) d = stat s d := by
  unfold stat; rw [get_modify]; cases get s d <;> simp [status_at hs]

theorem served_at {s : State} {i d : Id} {g : Issue → Issue} (hp : ∀ y, (g y).project = y.project) :
    Served (modify s (at_ i g)) d ↔ Served s d := by
  unfold Served; rw [get_modify]; cases get s d <;> simp [project_at hp, modify]

theorem blocks_label_unrun {s : State} {a : Id} {b : Bool} {x : Issue} (hx : get s a = some x)
    (hr : x.project ∉ s.runs) (c : Id) :
    Blocks (modify s (at_ a ({ · with label := b }))) c ↔ Blocks s c := by
  unfold Blocks
  rw [get_modify]
  by_cases hc : c = a
  · subst hc; rw [runs_modify, hx]; simp [at_self, hr]
  · rw [runs_modify]; cases get s c <;> simp [at_ne _ _ hc]

/-- Rule 2's stop rule for issues of projects the deployment does not run, as a statement over any
stop test `B`: such an issue stops the work below it exactly when it is held. -/
def UnrunStopsOnlyWhenHeld (B : State → Id → Prop) : Prop :=
  ∀ s a x, get s a = some x → x.project ∉ s.runs → (B s a ↔ x.status.held = true)

/-- An issue of a project the deployment does not run stops the work below it exactly when it is
held, whatever its labels (LEGION, 00:01Z): an unlabelled SAMI-1 epic stops nothing. -/
theorem unrun_stops_only_when_held : UnrunStopsOnlyWhenHeld Blocks := by
  intro s a x hx hr
  unfold Blocks
  rw [hx]
  simp [hr]

/-- An issue of a project the deployment runs stops the work below it exactly when it is held or
lacks the label. -/
theorem run_stops_when_held_or_unlabelled {s : State} {a : Id} {x : Issue} (hx : get s a = some x)
    (hr : x.project ∈ s.runs) : Blocks s a ↔ x.status.held = true ∨ x.label = false := by
  unfold Blocks
  rw [hx]
  simp [hr]

/-- The label of an issue of a project the deployment does not run is never read (LEGION, 00:01Z):
changing it changes no issue's place under rule 2, so a Legion root under such an epic keeps
running whatever the epic's labels. -/
theorem label_unread : LabelUnread Runnable := by
  intro s a b d x hx hr
  have hl := parentOf_at s a ({ · with label := b }) (fun _ => rfl)
  unfold Runnable Working
  rw [stat_at (g := ({ · with label := b })) (fun _ => rfl),
    served_at (g := ({ · with label := b })) (fun _ => rfl)]
  simp only [ancOrSelf_congr hl, blocks_label_unrun hx hr]

/-- A label write on an issue of a project the deployment does not run stops and starts nothing. -/
theorem unrun_label_keeps {s : State} {p : Id} {x : Issue} {b : Bool} (hx : get s p = some x)
    (hr : x.project ∉ s.runs) (d : Id) : Runnable (step s (.setLabel p b)) d ↔ Runnable s d := by
  rw [step_label (by simp [hx] : (get s p).isSome = true)]
  exact label_unread s p b d x hx hr

/-! ## The engine's desired agents and slots -/

/-- An issue with no open step has no agent and holds no slot. -/
theorem no_step_no_agent (s : State) (i : Id) (h : stepsOf s i = 0) :
    (∀ k, ¬ Agent s i k) ∧ ¬ Slot s i := by
  unfold Agent Slot
  rw [h]
  exact ⟨fun k hk => Nat.not_lt_zero k hk.2, fun hk => Nat.lt_irrefl 0 hk.2⟩

theorem slot_iff_agent (s : State) (i : Id) : Slot s i ↔ ∃ k, Agent s i k := by
  unfold Slot Agent
  constructor
  · rintro ⟨hr, hk⟩; exact ⟨0, hr, hk⟩
  · rintro ⟨k, hr, hk⟩; exact ⟨hr, Nat.lt_of_le_of_lt (Nat.zero_le k) hk⟩

theorem blocks_repair (s : State) (a : Id) : Blocks (repair s) a ↔ Blocks s a := by
  unfold Blocks
  rw [get_repair]
  cases hg : get s a with
  | none => simp
  | some y =>
    simp only [Option.map_some, repairWrite]
    by_cases hc : RuleClosed s a ∧ HasOpenDesc s a
    · obtain ⟨x, hx, hxs⟩ := closed_iff.mp hc.1.2
      rw [hg] at hx
      cases hx
      simp [hc, reopen, hxs, Status.held, repair, modify]
    · simp [hc, repair, modify]

theorem runnable_repair {s : State} {i : Id} (h : ¬ (RuleClosed s i ∧ HasOpenDesc s i)) :
    Runnable (repair s) i ↔ Runnable s i := by
  have hself : get (repair s) i = get s i := by
    rw [get_repair]; cases get s i <;> simp [repairWrite, h]
  unfold Runnable Working Served stat
  rw [hself]
  simp only [ancOrSelf_congr (repair_keeps_links s), blocks_repair]
  rfl

/-- The repair adds nothing to the admission line: the agents after it are the agents before it. -/
theorem repair_agents (s : State) (i : Id) (k : Nat) : Agent (repair s) i k ↔ Agent s i k := by
  by_cases h : RuleClosed s i ∧ HasOpenDesc s i
  · have h0 : stepsOf (repair s) i = 0 := by
      unfold stepsOf; rw [repair_reopens s i h.1 h.2]; cases get s i <;> rfl
    have hnw : ¬ Working s i := by
      obtain ⟨x, hx, hxs⟩ := closed_iff.mp h.1.2
      simp [Working, stat, hx, hxs, Status.working]
    exact ⟨fun ha => absurd ha.2 (by rw [h0]; exact Nat.not_lt_zero k), fun ha => absurd ha.1.1 hnw⟩
  · have hs : stepsOf (repair s) i = stepsOf s i := by
      unfold stepsOf; rw [get_repair]; cases get s i <;> simp [repairWrite, h]
    unfold Agent
    rw [runnable_repair h, hs]

/-- The repair adds nothing to the admission line: the slots after it are the slots before it. -/
theorem repair_slots (s : State) (i : Id) : Slot (repair s) i ↔ Slot s i := by
  rw [slot_iff_agent, slot_iff_agent]
  simp only [repair_agents]

/-- A reopen's plan rule, as a statement over any write `ap`: each issue whose status a reopen
changes (the reopened issue and the closed issues of listed projects above it) has no open step. -/
def ReopenStartsEmpty (ap : State → Event → Option State) : Prop :=
  ∀ s i st, Closed s i → st ≠ .done → ∀ j,
    stat ((ap s (.setStatus i st)).getD s) j ≠ stat s j →
      stepsOf ((ap s (.setStatus i st)).getD s) j = 0

/-- Any reopen restarts each issue it reopens with a plan of no tasks (LEGION, 20:06Z). -/
theorem reopen_no_step : ReopenStartsEmpty apply := by
  intro s i st hc hst j hj
  rw [apply_reopen hc hst] at hj ⊢
  simp only [Option.getD_some] at hj ⊢
  have hgj : get (modify s (reopenWrite s i st)) j = (get s j).map (reopenWrite s i st j) :=
    get_modify _ _ _
  unfold stat at hj
  unfold stepsOf
  rw [hgj] at hj ⊢
  by_cases hji : j = i
  · subst hji; cases get s j <;> simp [reopenWrite]
  by_cases hra : Anc s i j ∧ RuleClosed s j
  · cases get s j <;> simp [reopenWrite, hji, hra, reopen]
  · exfalso; apply hj; cases get s j <;> simp [reopenWrite, hji, hra]

/-- A reopen makes no issue stop less: what blocked before still blocks. -/
theorem blocks_reopenWrite {s : State} {i : Id} {st : Status} (hc : Closed s i) (a : Id)
    (h : Blocks s a) : Blocks (modify s (reopenWrite s i st)) a := by
  unfold Blocks at h ⊢
  rw [get_modify]
  cases hg : get s a with
  | none => rw [hg] at h; simp at h
  | some y =>
    rw [hg] at h
    simp only [Option.map_some, Option.some.injEq] at h ⊢
    have hp : (reopenWrite s i st a y).project = y.project := reopenWrite_project s i st a y
    have hl : (reopenWrite s i st a y).label = y.label := by
      unfold reopenWrite reopen; split
      · rfl
      · split <;> rfl
    show ((reopenWrite s i st a y).status.held ||
      (decide ((reopenWrite s i st a y).project ∈ s.runs) && !(reopenWrite s i st a y).label)) = true
    rw [hp, hl]
    by_cases hheld : y.status.held = true
    · have hne : ¬ Closed s a := by
        intro hca
        obtain ⟨z, hz, hzs⟩ := closed_iff.mp hca
        rw [hg] at hz; cases hz
        rw [hzs] at hheld; exact absurd hheld (by decide)
      have hai : a ≠ i := fun e => hne (e ▸ hc)
      unfold reopenWrite
      rw [ite_eq_right hai, ite_eq_right (fun h => hne h.2.2)]
      simp [hheld]
    · simp only [Bool.not_eq_true] at hheld
      rw [hheld, Bool.false_or] at h
      rw [h, Bool.or_true]

/-- A reopen adds no agent and no slot: each issue it reopens restarts with no open step. -/
theorem reopen_agents {s : State} {i : Id} {st : Status} (hc : Closed s i) (hst : st ≠ .done)
    (j : Id) (k : Nat) (h : Agent (step s (.setStatus i st)) j k) : Agent s j k := by
  rw [step_reopen hc hst] at h
  obtain ⟨⟨hw, hsv, hb⟩, hk⟩ := h
  have hgj : get (modify s (reopenWrite s i st)) j = (get s j).map (reopenWrite s i st j) :=
    get_modify _ _ _
  by_cases hji : j = i
  · exfalso
    have : stepsOf (modify s (reopenWrite s i st)) j = 0 := by
      unfold stepsOf; rw [hgj]; cases get s j <;> simp [reopenWrite, hji]
    rw [this] at hk
    exact Nat.not_lt_zero k hk
  by_cases hra : Anc s i j ∧ RuleClosed s j
  · exfalso
    have : stepsOf (modify s (reopenWrite s i st)) j = 0 := by
      unfold stepsOf; rw [hgj]; cases get s j <;> simp [reopenWrite, hji, hra, reopen]
    rw [this] at hk
    exact Nat.not_lt_zero k hk
  have hsame : get (modify s (reopenWrite s i st)) j = get s j := by
    rw [hgj]; cases get s j <;> simp [reopenWrite, hji, hra]
  have hl := parentOf_modify s _ (reopenWrite_parent s i st)
  refine ⟨⟨?_, ?_, fun a ha hba => hb a ((ancOrSelf_congr hl).mpr ha) (blocks_reopenWrite hc a hba)⟩, ?_⟩
  · unfold Working stat at hw ⊢; rw [← hsame]; exact hw
  · unfold Served at hsv ⊢; rw [← hsame]; exact hsv
  · unfold stepsOf at hk ⊢; rw [hsame] at hk; exact hk

theorem reopen_slots {s : State} {i : Id} {st : Status} (hc : Closed s i) (hst : st ≠ .done)
    (j : Id) (h : Slot (step s (.setStatus i st)) j) : Slot s j := by
  obtain ⟨k, hk⟩ := (slot_iff_agent _ _).mp h
  exact (slot_iff_agent _ _).mpr ⟨k, reopen_agents hc hst j k hk⟩

/-! ## The listed projects: the reopen walk and rule 1 agree -/

/-- In a state that holds rule 1, the issues a reopen of `i` reopens besides `i` are exactly the
closed issues of listed projects that the status write of `i` alone would leave with an open
issue below them: the walk passes over issues of unlisted projects and reopens what rule 1, read
through issues of any project, asks for and nothing more. -/
theorem reopen_walk_exact {s : State} {i : Id} {st : Status} (h1 : Rule1 s) (hc : Closed s i)
    (hst : st ≠ .done) (j : Id) (hj : j ≠ i) :
    (Anc s i j ∧ RuleClosed s j) ↔
      (RuleClosed (modify s (at_ i ({ · with status := st }))) j ∧
        HasOpenDesc (modify s (at_ i ({ · with status := st }))) j) := by
  have hl := parentOf_at s i ({ · with status := st }) (fun _ => rfl)
  have hrc : RuleClosed (modify s (at_ i ({ · with status := st }))) j ↔ RuleClosed s j := by
    unfold RuleClosed Closed stat
    rw [listed_modify (f := at_ i ({ · with status := st })) (project_at (fun _ => rfl)), get_at_ne hj]
  rw [hrc]
  constructor
  · rintro ⟨ha, hr⟩
    refine ⟨hr, i, (anc_congr hl).mpr ha, ?_⟩
    obtain ⟨x, hx, -⟩ := closed_iff.mp hc
    exact open_iff.mpr ⟨_, by rw [get_modify, hx]; rfl, by simp [at_self, hst]⟩
  · rintro ⟨hr, d, hd, ho⟩
    rw [anc_congr hl] at hd
    by_cases hdi : d = i
    · subst hdi; exact ⟨hd, hr⟩
    · exact absurd ((open_at' hdi).mp ho) (h1 d j hd hr)
where
  open_at' {d : Id} (hdi : d ≠ i) :
      Open (modify s (at_ i ({ · with status := st }))) d ↔ Open s d := by
    unfold Open Closed stat
    rw [get_at_ne hdi]

theorem touched_anc (s : State) (e : Event) (c : Id) (h : c ∈ touched s e) :
    AncOrSelf s e.target c := by
  cases e with
  | setStatus i st =>
    simp only [touched] at h
    split at h
    · simp only [List.mem_cons, List.mem_filter, decide_eq_true_eq] at h
      rcases h with h | ⟨-, ha, -⟩
      · exact Or.inl h.symm
      · exact Or.inr ha
    · simp only [List.mem_singleton] at h; exact Or.inl h.symm
  | setLabel i b => simp only [touched, List.mem_singleton] at h; exact Or.inl h.symm
  | plan i k => simp only [touched, List.mem_singleton] at h; exact Or.inl h.symm
  | create i x => simp only [touched, List.mem_singleton] at h; exact Or.inl h.symm
  | move i p => simp only [touched, List.mem_singleton] at h; exact Or.inl h.symm

/-- A write changes only the issue it names and issues above it. -/
theorem write_frame (s : State) (e : Event) (d : Id) (h : get (step s e) d ≠ get s d) :
    AncOrSelf s e.target d :=
  touched_anc s e d (touched_frame s e d (Ne.symm h))

/-- Theorem 4 across a hold: a write that names an issue not at or below `p` changes nothing at or
below `p`, so the work a hold stopped keeps its records until a write names it. -/
theorem hold_frame (s : State) (e : Event) (p : Id) (he : ¬ AncOrSelf s e.target p) (d : Id)
    (hd : AncOrSelf s d p) : get (step s e) d = get s d :=
  Classical.byContradiction fun h => he (ancOrSelf_trans (write_frame s e d h) hd)

theorem touched_listed (s : State) (e : Event) (c : Id) (h : c ∈ touched s e) :
    c = e.target ∨ Listed s c := by
  cases e with
  | setStatus i st =>
    simp only [touched] at h
    split at h
    · simp only [List.mem_cons, List.mem_filter, decide_eq_true_eq] at h
      rcases h with h | ⟨-, -, hl, -⟩
      · exact Or.inl h
      · exact Or.inr hl
    · simp only [List.mem_singleton] at h; exact Or.inl h
  | setLabel i b => simp only [touched, List.mem_singleton] at h; exact Or.inl h
  | plan i k => simp only [touched, List.mem_singleton] at h; exact Or.inl h
  | create i x => simp only [touched, List.mem_singleton] at h; exact Or.inl h
  | move i p => simp only [touched, List.mem_singleton] at h; exact Or.inl h

/-- No write changes an issue of an unlisted project but the one it names: a reopen leaves each
closed issue of an unlisted project above the reopened one closed. -/
theorem unlisted_never_reopened (s : State) (e : Event) (j : Id) (hl : ¬ Listed s j)
    (hj : j ≠ e.target) : get (step s e) j = get s j := by
  apply Classical.byContradiction
  intro hne
  rcases touched_listed s e j (touched_frame s e j (Ne.symm hne)) with h | h
  · exact hj h
  · exact hl h

/-! ## The transitions, accepted and refused -/

/-- Transition 4 as a statement over any write `ap`: a hold of an open issue is never refused,
whatever lies below it, and writes that issue's status alone. -/
def HoldAccepted (ap : State → Event → Option State) : Prop :=
  ∀ s i h, Open s i → h.held = true →
    ∃ s', ap s (.setStatus i h) = some s' ∧
      ∀ j, get s' j = if j = i then (get s i).map ({ · with status := h }) else get s j

theorem hold_accepted : HoldAccepted apply := by
  intro s i h hp hh
  refine ⟨_, apply_status_plain hp.1 (fun e => ne_done_of_held hh e.1) (fun e => hp.2 e.1),
    fun j => ?_⟩
  by_cases hj : j = i
  · subst hj; rw [get_modify]; cases get s j <;> simp [at_self]
  · rw [ite_eq_right hj]; exact get_at_ne hj

/-- Transition 1: a close of an issue of a listed project with an open issue below it is refused. -/
theorem close_refused (s : State) (i : Id) (hl : Listed s i) (h : HasOpenDesc s i) :
    apply s (.setStatus i .done) = none := by
  simp only [apply]
  rw [ite_eq_right (not_isNone_of_isSome (isSome_of_listed hl))]
  simp [hl, h]

/-- Transition 1: a close of an open issue that is of an unlisted project, or has no open issue
below it, writes its status alone. -/
theorem close_accepted (s : State) (i : Id) (hp : Open s i) (h : ¬ (Listed s i ∧ HasOpenDesc s i)) :
    ∃ s', apply s (.setStatus i .done) = some s' ∧
      ∀ j, get s' j = if j = i then (get s i).map ({ · with status := .done }) else get s j := by
  refine ⟨_, apply_status_plain hp.1 (fun e => h e.2) (fun e => e.2 rfl), fun j => ?_⟩
  by_cases hj : j = i
  · subst hj; rw [get_modify]; cases get s j <;> simp [at_self]
  · rw [ite_eq_right hj]; exact get_at_ne hj

/-- Transition 2: a reopen sets the reopened issue's status with a plan of no tasks, and writes
`reopen` (`inProgress`, a plan of no tasks) on each closed issue of a listed project above it, in
the same write; nothing else changes. -/
theorem reopen_accepted (s : State) (i : Id) (st : Status) (hc : Closed s i) (hst : st ≠ .done) :
    ∃ s', apply s (.setStatus i st) = some s' ∧
      ∀ j, get s' j = if j = i then (get s i).map ({ · with status := st, steps := 0 })
        else if Anc s i j ∧ RuleClosed s j then (get s j).map reopen else get s j := by
  refine ⟨_, apply_reopen hc hst, fun j => ?_⟩
  rw [get_modify]
  by_cases hj : j = i
  · subst hj; cases get s j <;> simp [reopenWrite]
  · rw [ite_eq_right hj]
    by_cases hr : Anc s i j ∧ RuleClosed s j
    · rw [ite_eq_left hr]; cases get s j <;> simp [reopenWrite, hj, hr]
    · rw [ite_eq_right hr]; cases get s j <;> simp [reopenWrite, hj, hr]

theorem reopen_status (x : Issue) : (reopen x).status = .inProgress ∧ (reopen x).steps = 0 :=
  ⟨rfl, rfl⟩

/-- Every refusal of Dispatch's writes, and no other: whatever this does not list is accepted. -/
def Refused (s : State) : Event → Prop
  | .setStatus i st => (get s i).isNone = true ∨ (st = .done ∧ Listed s i ∧ HasOpenDesc s i)
  | .setLabel i _ => (get s i).isNone = true
  | .plan i _ => (get s i).isNone = true
  | .create i x => (get s i).isSome = true ∨ Named s i ∨
      ∃ p, x.parent = some p ∧
        ((get s p).isNone = true ∨ (x.status ≠ .done ∧ Closed s p ∧ ClosedAtOrAbove s p))
  | .move i p => (get s i).isNone = true ∨
      ∃ q, p = some q ∧ ((get s q).isNone = true ∨ q = i ∨ Anc s q i ∨
        (OpenAtOrBelow s i ∧ Closed s q ∧ ClosedAtOrAbove s q))

/-- Transitions 1, 3 and 5: a write is refused exactly when `Refused` lists it. -/
theorem apply_none_iff (s : State) (e : Event) : apply s e = none ↔ Refused s e := by
  cases e with
  | setStatus i st =>
    simp only [apply, Refused]
    by_cases h1 : (get s i).isNone = true
    · rw [ite_eq_left h1]; exact ⟨fun _ => Or.inl h1, fun _ => rfl⟩
    rw [ite_eq_right h1]
    by_cases h2 : st = .done ∧ Listed s i ∧ HasOpenDesc s i
    · rw [ite_eq_left h2]; exact ⟨fun _ => Or.inr h2, fun _ => rfl⟩
    rw [ite_eq_right h2]
    have hno : ¬ ((get s i).isNone = true ∨ (st = .done ∧ Listed s i ∧ HasOpenDesc s i)) := by
      rintro (h | h)
      · exact h1 h
      · exact h2 h
    split <;> exact ⟨fun h => (nomatch h), fun h => absurd h hno⟩
  | setLabel i b =>
    simp only [apply, Refused]
    by_cases h1 : (get s i).isNone = true
    · rw [ite_eq_left h1]; exact ⟨fun _ => h1, fun _ => rfl⟩
    · rw [ite_eq_right h1]; exact ⟨fun h => (nomatch h), fun h => absurd h h1⟩
  | plan i k =>
    simp only [apply, Refused]
    by_cases h1 : (get s i).isNone = true
    · rw [ite_eq_left h1]; exact ⟨fun _ => h1, fun _ => rfl⟩
    · rw [ite_eq_right h1]; exact ⟨fun h => (nomatch h), fun h => absurd h h1⟩
  | create i x =>
    simp only [apply, Refused]
    by_cases h1 : (get s i).isSome = true ∨ Named s i
    · rw [ite_eq_left h1]
      refine ⟨fun _ => ?_, fun _ => rfl⟩
      rcases h1 with h1 | h1
      · exact Or.inl h1
      · exact Or.inr (Or.inl h1)
    rw [ite_eq_right h1]
    split
    next hp =>
      refine ⟨fun h => (nomatch h), ?_⟩
      rintro (h | h | ⟨p, hp', -⟩)
      · exact absurd (Or.inl h) h1
      · exact absurd (Or.inr h) h1
      · rw [hp] at hp'; exact nomatch hp'
    next p hp =>
      by_cases h2 : (get s p).isNone = true ∨ (x.status ≠ .done ∧ Closed s p ∧ ClosedAtOrAbove s p)
      · rw [ite_eq_left h2]; exact ⟨fun _ => Or.inr (Or.inr ⟨p, hp, h2⟩), fun _ => rfl⟩
      · rw [ite_eq_right h2]
        refine ⟨fun h => (nomatch h), ?_⟩
        rintro (h | h | ⟨q, hq, hc⟩)
        · exact absurd (Or.inl h) h1
        · exact absurd (Or.inr h) h1
        · rw [hp] at hq; cases hq; exact absurd hc h2
  | move i p =>
    simp only [apply, Refused]
    by_cases h1 : (get s i).isNone = true
    · rw [ite_eq_left h1]; exact ⟨fun _ => Or.inl h1, fun _ => rfl⟩
    rw [ite_eq_right h1]
    cases p with
    | none =>
      dsimp only
      refine ⟨fun h => (nomatch h), ?_⟩
      rintro (h | ⟨q, hq, -⟩)
      · exact absurd h h1
      · exact nomatch hq
    | some q =>
      dsimp only
      by_cases h2 : (get s q).isNone = true ∨ q = i ∨ Anc s q i ∨
          (OpenAtOrBelow s i ∧ Closed s q ∧ ClosedAtOrAbove s q)
      · rw [ite_eq_left h2]; exact ⟨fun _ => Or.inr ⟨q, rfl, h2⟩, fun _ => rfl⟩
      · rw [ite_eq_right h2]
        refine ⟨fun h => (nomatch h), ?_⟩
        rintro (h | ⟨r, hr, hc⟩)
        · exact absurd h h1
        · cases hr; exact absurd hc h2

/-! ## The axioms check: `lake build` fails when a theorem rests on any other axiom -/

/-- info: 'Tree.anc_iff_mem_up' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms anc_iff_mem_up
/-- info: 'Tree.rule1_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rule1_kept
/-- info: 'Tree.wf_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wf_kept
/-- info: 'Tree.acyclic_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acyclic_kept
/-- info: 'Tree.step_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_refused
/-- info: 'Tree.repair_rule1' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms repair_rule1
/-- info: 'Tree.start_rule1' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_rule1
/-- info: 'Tree.repair_keeps_links' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms repair_keeps_links
/-- info: 'Tree.repair_keeps_labels' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms repair_keeps_labels
/-- info: 'Tree.repair_keeps_open' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms repair_keeps_open
/-- info: 'Tree.repair_keeps_unlisted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms repair_keeps_unlisted
/-- info: 'Tree.repair_keeps_closed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms repair_keeps_closed
/-- info: 'Tree.repair_reopens' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms repair_reopens
/-- info: 'Tree.repair_is_walk' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms repair_is_walk
/-- info: 'Tree.repair_idem' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms repair_idem
/-- info: 'Tree.repair_wf' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms repair_wf
/-- info: 'Tree.engine_runs_rule2' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms engine_runs_rule2
/-- info: 'Tree.engineCheck_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms engineCheck_iff
/-- info: 'Tree.below_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms below_iff
/-- info: 'Tree.engine_repair_runs_rule2' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms engine_repair_runs_rule2
/-- info: 'Tree.engine_run_runs_rule2' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms engine_run_runs_rule2
/-- info: 'Tree.engine_from_scratch' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms engine_from_scratch
/-- info: 'Tree.hold_keeps_others' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms hold_keeps_others
/-- info: 'Tree.hold_stops_subtree' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms hold_stops_subtree
/-- info: 'Tree.hold_then_return' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms hold_then_return
/-- info: 'Tree.write_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms write_frame
/-- info: 'Tree.hold_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms hold_frame
/--
info: 'Tree.return_restarts_what_hold_stopped' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms return_restarts_what_hold_stopped
/-- info: 'Tree.unlabel_stops_subtree' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unlabel_stops_subtree
/-- info: 'Tree.unlabel_then_label' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unlabel_then_label
/--
info: 'Tree.relabel_restarts_what_unlabel_stopped' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms relabel_restarts_what_unlabel_stopped
/-- info: 'Tree.label_unread' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms label_unread
/-- info: 'Tree.unrun_stops_only_when_held' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms unrun_stops_only_when_held
/-- info: 'Tree.run_stops_when_held_or_unlabelled' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms run_stops_when_held_or_unlabelled
/-- info: 'Tree.unrun_label_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unrun_label_keeps
/-- info: 'Tree.runs_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms runs_step
/-- info: 'Tree.no_step_no_agent' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms no_step_no_agent
/-- info: 'Tree.slot_iff_agent' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms slot_iff_agent
/-- info: 'Tree.repair_agents' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms repair_agents
/-- info: 'Tree.repair_slots' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms repair_slots
/-- info: 'Tree.reopen_agents' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reopen_agents
/-- info: 'Tree.reopen_slots' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reopen_slots
/-- info: 'Tree.reopen_no_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reopen_no_step
/-- info: 'Tree.reopen_walk_exact' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms reopen_walk_exact
/-- info: 'Tree.unlisted_never_reopened' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unlisted_never_reopened
/-- info: 'Tree.hold_accepted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms hold_accepted
/-- info: 'Tree.close_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_refused
/-- info: 'Tree.close_accepted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_accepted
/-- info: 'Tree.reopen_accepted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reopen_accepted
/-- info: 'Tree.reopen_status' does not depend on any axioms -/
#guard_msgs in #print axioms reopen_status
/-- info: 'Tree.apply_none_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms apply_none_iff

end Tree
