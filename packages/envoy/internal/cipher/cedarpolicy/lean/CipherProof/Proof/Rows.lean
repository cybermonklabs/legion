module

public import CipherProof.Proof.Compile

@[expose] public section

namespace Perennial.CipherBridge

open Cedar.Spec

section rows
variable [GooseExts] [GoGlobalContext]

/-- The base case of the row loop: no rows, no policies. -/
theorem policiesAreRows_empty (parses : GoString → Loc → Prop) :
    PoliciesAreRows parses [] ∅ := by
  constructor
  · intro id l h
    simp at h
  · intro id text h
    simp at h

/-- The base case of a view: it holds nothing, and no policy has been stored. -/
theorem retains_empty (k : GoResourceKey) (scopesOf : Loc → GoInterface × GoInterface) :
    RetainsExactlyGo k scopesOf ∅ ∅ := by
  constructor
  · intro id l h
    simp at h
  · intro id l h
    simp at h

/--
One row's step at one key: the row's policy goes into `policies`, and the view is stepped by the
Go's two scope tests.

`hnew` is needed, and only by the branch where the tests do not keep the policy: see
`retains_step_needs_hnew`.
-/
theorem retains_step {k : GoResourceKey} {scopesOf : Loc → GoInterface × GoInterface}
    {policies view view' : GMap GoPolicyID Loc} {id : GoPolicyID} {l : Loc}
    (hnew : policies !! id = none)
    (h : RetainsExactlyGo k scopesOf policies view)
    (hs : viewStepped k (scopesOf l) id l view' view) :
    RetainsExactlyGo k scopesOf (<[id := l]> policies) view' := by
  have hview_id : view !! id = none := by
    rcases hv : view !! id with _ | m
    · rfl
    · have := h.1 id m hv
      rw [hnew] at this
      exact absurd this (by simp)
  rcases hs with ⟨hkeep, rfl⟩ | ⟨hkeep, rfl⟩
  · refine ⟨?_, ?_⟩
    · intro j m hj
      by_cases hji : id = j
      · subst hji
        simp only [GMap.lookup_insert_eq_iff, if_pos rfl] at hj ⊢
        exact hj
      · simp only [GMap.lookup_insert_eq_iff, if_neg hji] at hj ⊢
        exact h.1 j m hj
    · intro j m hj
      by_cases hji : id = j
      · subst hji
        simp only [GMap.lookup_insert_eq_iff, if_pos rfl] at hj ⊢
        cases hj
        exact iff_of_true rfl hkeep
      · simp only [GMap.lookup_insert_eq_iff, if_neg hji] at hj ⊢
        exact h.2 j m hj
  · refine ⟨?_, ?_⟩
    · intro j m hj
      by_cases hji : id = j
      · subst hji
        rw [hview_id] at hj
        exact absurd hj (by simp)
      · simp only [GMap.lookup_insert_eq_iff, if_neg hji]
        exact h.1 j m hj
    · intro j m hj
      by_cases hji : id = j
      · subst hji
        simp only [GMap.lookup_insert_eq_iff, if_pos rfl] at hj
        cases hj
        rw [hview_id]
        refine iff_of_false ?_ ?_
        · simp
        · exact hkeep
      · simp only [GMap.lookup_insert_eq_iff, if_neg hji] at hj
        exact h.2 j m hj

/-- The row's id and text join the rows, and its policy joins `policies`. -/
theorem policiesAreRows_step {parses : GoString → Loc → Prop}
    {rows : List (GoPolicyID × GoString)} {policies : GMap GoPolicyID Loc}
    {id : GoPolicyID} {text : GoString} {l : Loc}
    (hnew : policies !! id = none) (hp : parses text l)
    (h : PoliciesAreRows parses rows policies) :
    PoliciesAreRows parses (rows ++ [(id, text)]) (<[id := l]> policies) := by
  refine ⟨?_, ?_⟩
  · intro j m hj
    by_cases hji : id = j
    · subst hji
      simp only [GMap.lookup_insert_eq_iff, if_pos rfl] at hj
      cases hj
      exact ⟨text, by simp, hp⟩
    · simp only [GMap.lookup_insert_eq_iff, if_neg hji] at hj
      obtain ⟨t, ht, hpt⟩ := h.1 j m hj
      exact ⟨t, by simp [ht], hpt⟩
  · intro j t hj
    rcases List.mem_append.mp hj with hj' | hj'
    · obtain ⟨m, hm, hpm⟩ := h.2 j t hj'
      have hji : id ≠ j := by
        rintro rfl
        rw [hnew] at hm
        exact absurd hm (by simp)
      refine ⟨m, ?_, hpm⟩
      simp only [GMap.lookup_insert_eq_iff, if_neg hji]
      exact hm
    · simp only [List.mem_singleton, Prod.mk.injEq] at hj'
      obtain ⟨rfl, rfl⟩ := hj'
      exact ⟨l, by simp [GMap.lookup_insert_eq_iff], hp⟩


/--
`hnew` is needed, and only by the branch where the Go's tests do not keep the row's policy.
Here is what goes wrong without it: the view still holds the entry an earlier policy put at
`id`, `policies` now maps `id` to the new policy, and the first clause of `RetainsExactlyGo`
asks them to agree.

The two scope hypotheses say the tests keep `m` and not `l`; they are what makes the
counterexample a real one rather than a vacuous one, and this file does not instantiate them.
-/
theorem retains_step_needs_hnew {k : GoResourceKey}
    {scopesOf : Loc → GoInterface × GoInterface} {id : GoPolicyID} {l m : Loc} (hlm : l ≠ m)
    (hm : GoKeeps k (scopesOf m)) (hl : ¬ GoKeeps k (scopesOf l)) :
    RetainsExactlyGo k scopesOf (<[id := m]> ∅) (<[id := m]> ∅) ∧
      viewStepped k (scopesOf l) id l (<[id := m]> ∅) (<[id := m]> ∅) ∧
      ¬ RetainsExactlyGo k scopesOf (<[id := l]> (<[id := m]> ∅)) (<[id := m]> ∅) := by
  refine ⟨⟨fun j x hj => hj, ?_⟩, Or.inr ⟨hl, rfl⟩, ?_⟩
  · intro j x hj
    by_cases hji : id = j
    · subst hji
      simp only [GMap.lookup_insert_eq_iff, if_pos rfl] at hj
      cases hj
      refine iff_of_true ?_ hm
      simp [GMap.lookup_insert_eq_iff]
    · simp only [GMap.lookup_insert_eq_iff, if_neg hji, GMap.lookup_empty] at hj
      exact absurd hj (by simp)
  · intro hbad
    have hid : (<[id := l]> (<[id := m]> ∅) : GMap GoPolicyID Loc) !! id = some m := by
      refine hbad.1 id m ?_
      simp [GMap.lookup_insert_eq_iff]
    simp only [GMap.lookup_insert_eq_iff, if_pos rfl] at hid
    cases hid
    exact hlm rfl

end rows

end Perennial.CipherBridge
