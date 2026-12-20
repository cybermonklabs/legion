/-!
# The issue tree's state, its relations and the walk that decides them

A state is a finite map from issue id to issue record, kept as an association list (`issues`):
`get` reads an id's first entry, and every write of the model keeps the ids it holds (`modify`) or
adds a new one in front (`insert`). Each issue has a status, an optional parent, the `legion` label
or not, its project, and the count of its plan's open steps. `listed` holds the projects the parent
rule covers, and `runs` the projects the Legion deployment runs, which rule 2 reads.

`Anc s d a` says that `a` is above `d`: a parent, a parent's parent, and so on, through issues of
any project. Every rule of the design is stated over `Anc`. The walk `up` lists the first
ancestors of an issue; `anc_iff_mem_up` shows that `fuel s` steps of it find every ancestor, in any
state, cycles and dangling links included, and so decides each relation for `decide`.
-/

namespace Tree

abbrev Id := Nat

inductive Status where
  | triage | backlog | icebox
  | todo | inProgress | testing | needsReview | retro
  | done
  deriving DecidableEq, Repr

/-- The held statuses: Legion runs nothing at or below an issue that holds one. -/
def Status.held : Status → Bool
  | .triage | .backlog | .icebox => true
  | _ => false

/-- The workflow's statuses: Legion runs an issue only in one of them. -/
def Status.working : Status → Bool
  | .todo | .inProgress | .testing | .needsReview | .retro => true
  | _ => false

structure Issue where
  status : Status
  parent : Option Id
  label : Bool
  project : Nat
  /-- The open steps of the issue's plan. -/
  steps : Nat
  deriving DecidableEq, Repr

structure State where
  issues : List (Id × Issue)
  /-- The projects whose issues the parent rule covers: Dispatch's
  `DISPATCH_PARENT_STATUS_RULE_PROJECTS`. -/
  listed : List Nat
  /-- The projects the Legion deployment runs: the daemon's `projects` in `legion.yaml`, a setting
  of its own, apart from `listed`. -/
  runs : List Nat
  deriving DecidableEq, Repr

def find : List (Id × Issue) → Id → Option Issue
  | [], _ => none
  | (j, x) :: l, i => if j = i then some x else find l i

def get (s : State) (i : Id) : Option Issue := find s.issues i

def keys (s : State) : List Id := s.issues.map Prod.fst

def parentOf (s : State) (i : Id) : Option Id := (get s i).bind Issue.parent

/-- `Anc s d a`: `a` is above `d` (a descendant `d` of `a`), through one parent link or more. -/
inductive Anc (s : State) : Id → Id → Prop where
  | parent {d a : Id} : parentOf s d = some a → Anc s d a
  | up {d p a : Id} : parentOf s d = some p → Anc s p a → Anc s d a

def AncOrSelf (s : State) (d a : Id) : Prop := d = a ∨ Anc s d a

def stat (s : State) (i : Id) : Option Status := (get s i).map Issue.status

def stepsOf (s : State) (i : Id) : Nat := ((get s i).map Issue.steps).getD 0

def Closed (s : State) (i : Id) : Prop := stat s i = some .done

/-- An issue that exists and is not closed: held or in the workflow. -/
def Open (s : State) (i : Id) : Prop := (get s i).isSome = true ∧ ¬ Closed s i

def Working (s : State) (i : Id) : Prop := (stat s i).map Status.working = some true

/-- An issue that stops everything at and below it: held, in any project, or without the `legion`
label in a project the deployment runs. The label of an issue of a project the deployment does not
run is never read (LEGION, 00:01Z), so a Legion root under such an epic keeps running. -/
def Blocks (s : State) (a : Id) : Prop :=
  (get s a).map (fun x => x.status.held || (decide (x.project ∈ s.runs) && !x.label)) = some true

/-- An issue of a project the deployment runs. -/
def Served (s : State) (i : Id) : Prop :=
  (get s i).map (fun x => decide (x.project ∈ s.runs)) = some true

/-- An issue of a listed project. -/
def Listed (s : State) (i : Id) : Prop :=
  (get s i).map (fun x => decide (x.project ∈ s.listed)) = some true

/-- A closed issue the parent rule covers: one of a listed project. -/
def RuleClosed (s : State) (i : Id) : Prop := Listed s i ∧ Closed s i

/-- Rule 1: a closed issue of a listed project has no open issue below it, through issues of any
project. -/
def Rule1 (s : State) : Prop := ∀ d a, Anc s d a → RuleClosed s a → ¬ Open s d

/-- Rule 2: Legion runs an issue only when it is in the workflow, of a project the deployment runs,
and no issue at or above it stops it (`Blocks`). -/
def Runnable (s : State) (i : Id) : Prop :=
  Working s i ∧ Served s i ∧ ∀ a, AncOrSelf s i a → ¬ Blocks s a

def HasOpenDesc (s : State) (i : Id) : Prop := ∃ d, Anc s d i ∧ Open s d

/-- An issue at or below which an issue is open. -/
def OpenAtOrBelow (s : State) (i : Id) : Prop := Open s i ∨ HasOpenDesc s i

/-- An issue at or above which a closed issue of a listed project is. -/
def ClosedAtOrAbove (s : State) (i : Id) : Prop := ∃ a, AncOrSelf s i a ∧ RuleClosed s a

/-- An id some issue already names as its parent. -/
def Named (s : State) (i : Id) : Prop := ∃ c, c ∈ keys s ∧ parentOf s c = some i

/-- Every parent link names an issue of the state. -/
def Linked (s : State) : Prop := ∀ c p, parentOf s c = some p → (get s p).isSome = true

def Acyclic (s : State) : Prop := ∀ i, ¬ Anc s i i

/-- The tree's invariant: parent links name issues, and no issue is above itself. -/
def WF (s : State) : Prop := Linked s ∧ Acyclic s

/-! ## The walk -/

/-- The first `k` ancestors of `i`, nearest first. -/
def up (s : State) : Nat → Id → List Id
  | 0, _ => []
  | k + 1, i => match parentOf s i with
    | none => []
    | some p => p :: up s k p

def fuel (s : State) : Nat := s.issues.length + 1

/-- The `k`-th issue up from `i`. -/
def iter (s : State) : Nat → Id → Option Id
  | 0, i => some i
  | k + 1, i => (parentOf s i).bind (iter s k)

theorem mem_of_find {l : List (Id × Issue)} {i : Id} {x : Issue} (h : find l i = some x) :
    i ∈ l.map Prod.fst := by
  induction l with
  | nil => simp [find] at h
  | cons e l ih =>
    obtain ⟨j, y⟩ := e
    simp only [find] at h
    simp only [List.map_cons, List.mem_cons]
    by_cases hj : j = i
    · exact Or.inl hj.symm
    · simp only [hj, ↓reduceIte] at h
      exact Or.inr (ih h)

theorem mem_keys_of_get {s : State} {i : Id} {x : Issue} (h : get s i = some x) : i ∈ keys s :=
  mem_of_find h

theorem mem_keys_of_parentOf {s : State} {i p : Id} (h : parentOf s i = some p) : i ∈ keys s := by
  unfold parentOf at h
  cases hg : get s i with
  | none => simp [hg] at h
  | some x => exact mem_keys_of_get hg

theorem anc_mem_keys {s : State} {d a : Id} (h : Anc s d a) : d ∈ keys s := by
  cases h with
  | parent hp => exact mem_keys_of_parentOf hp
  | up hp _ => exact mem_keys_of_parentOf hp

theorem iter_add (s : State) (m n : Nat) (i : Id) :
    iter s (m + n) i = (iter s m i).bind (iter s n) := by
  induction m generalizing i with
  | zero => simp [iter]
  | succ m ih =>
    rw [Nat.succ_add]
    simp only [iter]
    cases parentOf s i with
    | none => rfl
    | some p => simp only [Option.bind_some]; exact ih p

theorem anc_iff_iter (s : State) (d a : Id) : Anc s d a ↔ ∃ k, iter s (k + 1) d = some a := by
  constructor
  · intro h
    induction h with
    | parent hp => exact ⟨0, by simp [iter, hp]⟩
    | up hp _ ih =>
      obtain ⟨k, hk⟩ := ih
      exact ⟨k + 1, by simp only [iter] at hk ⊢; rw [hp]; simpa using hk⟩
  · rintro ⟨k, hk⟩
    induction k generalizing d with
    | zero =>
      simp only [iter] at hk
      cases hp : parentOf s d with
      | none => simp [hp] at hk
      | some p => simp [hp] at hk; exact Anc.parent (hk ▸ hp)
    | succ k ih =>
      simp only [iter] at hk
      cases hp : parentOf s d with
      | none => simp [hp] at hk
      | some p =>
        simp only [hp, Option.bind_some] at hk
        exact Anc.up hp (ih p (by simpa [iter] using hk))

theorem mem_up_iff (s : State) (n : Nat) (d a : Id) :
    a ∈ up s n d ↔ ∃ k, k < n ∧ iter s (k + 1) d = some a := by
  induction n generalizing d with
  | zero => simp [up]
  | succ n ih =>
    simp only [up]
    cases hp : parentOf s d with
    | none =>
      simp only [List.not_mem_nil, false_iff, not_exists, not_and]
      intro k _
      simp [iter, hp]
    | some p =>
      simp only [List.mem_cons, ih]
      constructor
      · rintro (rfl | ⟨k, hk, he⟩)
        · exact ⟨0, Nat.zero_lt_succ _, by simp [iter, hp]⟩
        · exact ⟨k + 1, Nat.succ_lt_succ hk, by simp only [iter] at he ⊢; simpa [hp] using he⟩
      · rintro ⟨k, hk, he⟩
        cases k with
        | zero => left; simpa [iter, hp] using he.symm
        | succ k =>
          right
          exact ⟨k, Nat.lt_of_succ_lt_succ hk, by simp only [iter] at he ⊢; simpa [hp] using he⟩

/-- Each issue strictly below the `k + 1`-th step of a walk is an issue of the state. -/
theorem iter_key {s : State} {k : Nat} {d a : Id} (h : iter s (k + 1) d = some a) :
    ∀ j, j ≤ k → ∃ x, iter s j d = some x ∧ x ∈ keys s := by
  intro j hj
  have e : k + 1 = j + (k - j + 1) := by omega
  rw [e, iter_add] at h
  cases hx : iter s j d with
  | none => simp [hx] at h
  | some x =>
    refine ⟨x, rfl, ?_⟩
    simp only [hx, Option.bind_some, iter] at h
    cases hp : parentOf s x with
    | none => simp [hp] at h
    | some p => exact mem_keys_of_parentOf hp

/-- A walk longer than the state has issues repeats one, so a shorter walk reaches the same issue. -/
theorem iter_shortcut {s : State} {k : Nat} {d a : Id} (h : iter s (k + 1) d = some a)
    (hk : s.issues.length < k) : ∃ k', k' < k ∧ iter s (k' + 1) d = some a := by
  let f : Nat → Id := fun m => (iter s (m + 1) d).getD 0
  have key : ∀ m, m ≤ s.issues.length → ∃ x, iter s (m + 1) d = some x ∧ x ∈ keys s :=
    fun m hm => iter_key h (m + 1) (by omega)
  have sub : (List.range (s.issues.length + 1)).map f ⊆ keys s := by
    intro x hx
    simp only [List.mem_map, List.mem_range] at hx
    obtain ⟨m, hm, rfl⟩ := hx
    obtain ⟨y, hy, hk⟩ := key m (by omega)
    simp only [f, hy, Option.getD_some]
    exact hk
  have notNodup : ¬ ((List.range (s.issues.length + 1)).map f).Nodup := by
    intro nd
    have := List.Nodup.length_le_of_subset nd sub
    simp [keys] at this
    omega
  have rep : ∃ a b, a ∈ List.range (s.issues.length + 1) ∧ b ∈ List.range (s.issues.length + 1) ∧
      a < b ∧ f a = f b := by
    apply Classical.byContradiction
    intro hno
    apply notNodup
    unfold List.Nodup
    rw [List.pairwise_map]
    refine List.Pairwise.imp_of_mem ?_ (List.pairwise_lt_range (n := s.issues.length + 1))
    intro x y hx hy hxy hf
    exact hno ⟨x, y, hx, hy, hxy, hf⟩
  obtain ⟨x, y, hx, hy, hxy, hf⟩ := rep
  simp only [List.mem_range] at hx hy
  obtain ⟨u, hu, -⟩ := key x (by omega)
  obtain ⟨v, hv, -⟩ := key y (by omega)
  have huv : u = v := by simpa [f, hu, hv] using hf
  refine ⟨x + (k - y), by omega, ?_⟩
  have e1 : k + 1 = (y + 1) + (k - y) := by omega
  have e2 : x + (k - y) + 1 = (x + 1) + (k - y) := by omega
  rw [e1, iter_add, hv] at h
  rw [e2, iter_add, hu, huv]
  exact h

theorem iter_bound {s : State} {d a : Id} :
    ∀ k, iter s (k + 1) d = some a → ∃ k', k' ≤ s.issues.length ∧ iter s (k' + 1) d = some a := by
  intro k
  induction k using Nat.strongRecOn with
  | _ k ih =>
    intro h
    by_cases hk : s.issues.length < k
    · obtain ⟨k', hlt, h'⟩ := iter_shortcut h hk
      exact ih k' hlt h'
    · exact ⟨k, by omega, h⟩

/-- `fuel s` steps of the walk find every ancestor, in any state. -/
theorem anc_iff_mem_up (s : State) (d a : Id) : Anc s d a ↔ a ∈ up s (fuel s) d := by
  rw [anc_iff_iter, mem_up_iff]
  constructor
  · rintro ⟨k, hk⟩
    obtain ⟨k', hle, h'⟩ := iter_bound k hk
    exact ⟨k', by unfold fuel; omega, h'⟩
  · rintro ⟨k, -, hk⟩
    exact ⟨k, hk⟩

/-! ## Each relation decided by the walk -/

instance (s : State) (d a : Id) : Decidable (Anc s d a) :=
  decidable_of_iff _ (anc_iff_mem_up s d a).symm

instance (s : State) (d a : Id) : Decidable (AncOrSelf s d a) :=
  inferInstanceAs (Decidable (d = a ∨ Anc s d a))

instance (s : State) (i : Id) : Decidable (Closed s i) :=
  inferInstanceAs (Decidable (stat s i = some .done))

instance (s : State) (i : Id) : Decidable (Open s i) :=
  inferInstanceAs (Decidable ((get s i).isSome = true ∧ ¬ Closed s i))

instance (s : State) (i : Id) : Decidable (Working s i) :=
  inferInstanceAs (Decidable ((stat s i).map Status.working = some true))

instance (s : State) (i : Id) : Decidable (Blocks s i) :=
  inferInstanceAs (Decidable
    ((get s i).map (fun x => x.status.held || (decide (x.project ∈ s.runs) && !x.label)) = some true))

instance (s : State) (i : Id) : Decidable (Served s i) :=
  inferInstanceAs (Decidable ((get s i).map (fun x => decide (x.project ∈ s.runs)) = some true))

instance (s : State) (i : Id) : Decidable (Listed s i) :=
  inferInstanceAs (Decidable ((get s i).map (fun x => decide (x.project ∈ s.listed)) = some true))

instance (s : State) (i : Id) : Decidable (RuleClosed s i) :=
  inferInstanceAs (Decidable (Listed s i ∧ Closed s i))

theorem hasOpenDesc_iff (s : State) (i : Id) :
    HasOpenDesc s i ↔ ∃ d, d ∈ keys s ∧ (Anc s d i ∧ Open s d) := by
  constructor
  · rintro ⟨d, ha, ho⟩
    exact ⟨d, anc_mem_keys ha, ha, ho⟩
  · rintro ⟨d, -, ha, ho⟩
    exact ⟨d, ha, ho⟩

instance (s : State) (i : Id) : Decidable (HasOpenDesc s i) :=
  decidable_of_iff _ (hasOpenDesc_iff s i).symm

instance (s : State) (i : Id) : Decidable (OpenAtOrBelow s i) :=
  inferInstanceAs (Decidable (Open s i ∨ HasOpenDesc s i))

theorem closedAtOrAbove_iff (s : State) (i : Id) :
    ClosedAtOrAbove s i ↔ RuleClosed s i ∨ ∃ a, a ∈ up s (fuel s) i ∧ RuleClosed s a := by
  constructor
  · rintro ⟨a, rfl | ha, hc⟩
    · exact Or.inl hc
    · exact Or.inr ⟨a, (anc_iff_mem_up s i a).mp ha, hc⟩
  · rintro (hc | ⟨a, ha, hc⟩)
    · exact ⟨i, Or.inl rfl, hc⟩
    · exact ⟨a, Or.inr ((anc_iff_mem_up s i a).mpr ha), hc⟩

instance (s : State) (i : Id) : Decidable (ClosedAtOrAbove s i) :=
  decidable_of_iff _ (closedAtOrAbove_iff s i).symm

instance (s : State) (i : Id) : Decidable (Named s i) :=
  inferInstanceAs (Decidable (∃ c, c ∈ keys s ∧ parentOf s c = some i))

theorem runnable_iff (s : State) (i : Id) :
    Runnable s i ↔
      Working s i ∧ Served s i ∧ ¬ Blocks s i ∧ ∀ a, a ∈ up s (fuel s) i → ¬ Blocks s a := by
  unfold Runnable AncOrSelf
  constructor
  · rintro ⟨hw, hs, hb⟩
    exact ⟨hw, hs, hb i (Or.inl rfl), fun a ha => hb a (Or.inr ((anc_iff_mem_up s i a).mpr ha))⟩
  · rintro ⟨hw, hs, hi, hb⟩
    refine ⟨hw, hs, ?_⟩
    rintro a (rfl | ha)
    · exact hi
    · exact hb a ((anc_iff_mem_up s i a).mp ha)

instance (s : State) (i : Id) : Decidable (Runnable s i) :=
  decidable_of_iff _ (runnable_iff s i).symm

theorem rule1_iff (s : State) :
    Rule1 s ↔ ∀ d, d ∈ keys s → ∀ a, a ∈ up s (fuel s) d → RuleClosed s a → ¬ Open s d := by
  constructor
  · intro h d _ a ha hc
    exact h d a ((anc_iff_mem_up s d a).mpr ha) hc
  · intro h d a ha hc
    exact h d (anc_mem_keys ha) a ((anc_iff_mem_up s d a).mp ha) hc

instance (s : State) : Decidable (Rule1 s) :=
  decidable_of_iff _ (rule1_iff s).symm

theorem acyclic_iff (s : State) : Acyclic s ↔ ∀ i, i ∈ keys s → ¬ i ∈ up s (fuel s) i := by
  constructor
  · intro h i _ hi
    exact h i ((anc_iff_mem_up s i i).mpr hi)
  · intro h i hi
    exact h i (anc_mem_keys hi) ((anc_iff_mem_up s i i).mp hi)

instance (s : State) : Decidable (Acyclic s) :=
  decidable_of_iff _ (acyclic_iff s).symm

theorem linked_iff (s : State) :
    Linked s ↔ ∀ c, c ∈ keys s → ∀ p, p ∈ (parentOf s c).toList → (get s p).isSome = true := by
  constructor
  · intro h c _ p hp
    exact h c p (by simpa using hp)
  · intro h c p hp
    exact h c (mem_keys_of_parentOf hp) p (by simp [hp])

instance (s : State) : Decidable (Linked s) :=
  decidable_of_iff _ (linked_iff s).symm

instance (s : State) : Decidable (WF s) :=
  inferInstanceAs (Decidable (Linked s ∧ Acyclic s))

end Tree
