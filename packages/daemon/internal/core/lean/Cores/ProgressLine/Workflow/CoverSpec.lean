import Cores.Workflow.Step

namespace ProgressLine
open _root_.Workflow

/-!
# What `attesterCovered` answers, read at each place it reads

`attesterCovered_spec`: where `attesterCovered` answers true, at each attesting place of the task's line no input the
step there reads is one the gate refuses (`coverBad`). `stale_not_covered`: an attester whose own evidence is stale
(`ownEvidenceStale`, LEGION's decision of 2026-12-18 07:39Z) is not covered. The settle's proof (`SettleAttest.lean`)
reads the second, so a passed attester with stale evidence is never made done before the settle rejoins it; the
done-only proof (`DoneOnly.lean`) reads the first. `forIn_pos_early`, the early-leaving loop both read, stands here for
both.
-/

namespace Workflow

/-- A loop that may leave early, read at its place in the list: it leaves early with a value `Q` holds of, or runs
to its end with one `P` holds of at the list's length. -/
theorem forIn_pos_early {α β : Type} [Inhabited α] (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : Nat → β → Prop) (Q : β → Prop) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      (∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b') ∨
      (∃ b', f (l.getD n default) b = pure (ForInStep.done b') ∧ Q b')) :
    Q (forIn l init f).run ∨ P l.length (forIn l init f).run := by
  suffices key : ∀ (rest pre : List α) (b : β), pre ++ rest = l → P pre.length b →
      Q (forIn rest b f).run ∨ P l.length (forIn rest b f).run from key l [] init rfl h0
  intro rest
  induction rest with
  | nil =>
    intro pre b hl hb
    simp only [List.append_nil] at hl
    subst hl
    exact Or.inr hb
  | cons y rest ih =>
    intro pre b hl hb
    have hn : pre.length < l.length := by rw [← hl]; simp
    have hy : l.getD pre.length default = y := by rw [← hl]; simp
    rcases hs pre.length hn b hb with ⟨b', hf, hb'⟩ | ⟨b', hf, hq⟩
    · rw [hy] at hf
      rw [List.forIn_cons, hf]
      exact ih (pre ++ [y]) b' (by rw [← hl]; simp) (by simpa using hb')
    · rw [hy] at hf
      rw [List.forIn_cons, hf]
      exact Or.inl hq

namespace DoneOnly

theorem evidenceOf_found {ev : List Attestation} {a b : String} {p : Int64} (h : (evidenceOf ev a b p).2 = true) :
    (evidenceOf ev a b p).1 ∈ ev ∧ (evidenceOf ev a b p).1.task = a ∧ (evidenceOf ev a b p).1.attester = b ∧
      (evidenceOf ev a b p).1.position = p := by
  unfold evidenceOf at h ⊢
  simp only [Id.run] at h ⊢
  induction ev with
  | nil => simp at h
  | cons x xs ih =>
    simp only [List.forIn_cons] at h ⊢
    by_cases hx : (x.task == a && x.attester == b && x.position == p) = true
    · simp only [hx, ↓reduceIte] at h ⊢
      simp only [Bool.and_eq_true, beq_iff_eq] at hx
      exact ⟨List.mem_cons_self, hx.1.1, hx.1.2, hx.2⟩
    · simp only [hx, Bool.false_eq_true, ↓reduceIte] at h ⊢
      obtain ⟨h1, h2, h3, h4⟩ := ih h
      exact ⟨List.mem_cons_of_mem _ h1, h2, h3, h4⟩

/-- A loop of an `Option Bool` early answer that never answers `some false` ran every pass, each keeping `P`. -/
theorem forIn_early_ne {α β : Type} [Inhabited α] {l : List α} {init : Option Bool × β}
    {f : α → Option Bool × β → Id (ForInStep (Option Bool × β))} (P : Nat → Option Bool × β → Prop)
    (hne : (Id.run (forIn l init f)).1 ≠ some false) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      (∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b') ∨
      (∃ b', f (l.getD n default) b = pure (ForInStep.done b') ∧ b'.1 = some false)) :
    P l.length (Id.run (forIn l init f)) := by
  rcases forIn_pos_early l init f P (fun b => b.1 = some false) h0 hs with hq | hp
  · exact absurd hq hne
  · exact hp

/-- A loop that stops with `some false` at the first element `bad` names: it stops so, or no element is bad. -/
theorem forIn_bad {α : Type} [Inhabited α] (l : List α) (bad : α → Bool) :
    (Id.run (forIn l ((none : Option Bool), ()) fun a _ =>
      if bad a = true then pure (ForInStep.done (some false, ())) else pure (ForInStep.yield (none, ())))) =
      (some false, ()) ∨
    ((Id.run (forIn l ((none : Option Bool), ()) fun a _ =>
      if bad a = true then pure (ForInStep.done (some false, ())) else pure (ForInStep.yield (none, ())))) =
      (none, ()) ∧ ∀ a ∈ l, bad a = false) := by
  have hs : ∀ n, n < l.length → ∀ b : Option Bool × Unit,
      (b = (none, ()) ∧ ∀ j < n, bad (l.getD j default) = false) →
      (∃ b', (fun (a : α) (_ : Option Bool × Unit) =>
        if bad a = true then (pure (ForInStep.done (some false, ())) : Id _) else pure (ForInStep.yield (none, ())))
          (l.getD n default) b = pure (ForInStep.yield b') ∧
        (b' = (none, ()) ∧ ∀ j < n + 1, bad (l.getD j default) = false)) ∨
      (∃ b', (fun (a : α) (_ : Option Bool × Unit) =>
        if bad a = true then (pure (ForInStep.done (some false, ())) : Id _) else pure (ForInStep.yield (none, ())))
          (l.getD n default) b = pure (ForInStep.done b') ∧ b' = (some false, ())) := by
    intro n hn b hb
    by_cases hbad : bad (l.getD n default) = true
    · exact Or.inr ⟨(some false, ()), by simp only [hbad, ↓reduceIte], rfl⟩
    · refine Or.inl ⟨(none, ()), by simp only [hbad, Bool.false_eq_true, ↓reduceIte], rfl, fun j hj => ?_⟩
      rcases Nat.lt_succ_iff_lt_or_eq.mp hj with hj | rfl
      · exact hb.2 j hj
      · simpa using hbad
  rcases forIn_pos_early l ((none : Option Bool), ()) (fun (a : α) (_ : Option Bool × Unit) =>
        if bad a = true then (pure (ForInStep.done (some false, ())) : Id _) else pure (ForInStep.yield (none, ())))
    (fun n b => b = (none, ()) ∧ ∀ j < n, bad (l.getD j default) = false) (fun b => b = (some false, ()))
    ⟨rfl, fun j hj => absurd hj (Nat.not_lt_zero _)⟩ hs with hq | hp
  · exact Or.inl hq
  · refine Or.inr ⟨hp.1, fun a ha => ?_⟩
    obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem ha
    have := hp.2 j hj
    simpa [List.getD_eq_getElem?_getD, hj] using this

/-- What `attesterCovered`'s inner loop refuses an input for. -/
def coverBad (s : State) (X : Task) (p : Int64) (id : String) : Bool :=
  !(evidenceOf s.evidence id X.id p).snd || (taskOf s.tasks id).fst.passedHead == "" ||
    id != X.id && !stepsPassed (taskOf s.tasks id).fst ||
    (evidenceOf s.evidence id X.id p).fst.sourceHead != (taskOf s.tasks id).fst.passedHead ||
    (evidenceOf s.evidence id X.id p).fst.verdict != VerdictPass ||
    (evidenceOf s.evidence id X.id p).fst.readHead == ""

theorem ofNat_succ' (k : Nat) : Int64.ofNat (k + 1) + 1 = Int64.ofNat (k + 1 + 1) := by
  rw [Int64.ofNat_add (k + 1) 1]
  rfl

theorem ne_of_eq_some_true {o : Option Bool} (h : o = some true) : o ≠ some false := by
  rw [h]; decide

theorem ne_of_eq_none {o : Option Bool} (h : o = none) : o ≠ some false := by
  rw [h]; decide

/-- What `attesterCovered` answers, at each place its loop reads: at the place `k + 1` of a step, the gate refuses
no input the step attests. -/
theorem attesterCovered_spec {s : State} {X : Task} (h : attesterCovered s X = true) :
    ∀ k < X.line.length, isStepPlace X (Int64.ofNat (k + 1)) = true →
      ∀ id ∈ attestedInputs s X (Int64.ofNat (k + 1)), coverBad s X (Int64.ofNat (k + 1)) id = false := by
  unfold attesterCovered at h
  simp only [Id.run_bind] at h
  split at h <;>
    first
    | (rename_i r heq
       have hr : r = true := by simpa using h
       subst hr
       have hne := ne_of_eq_some_true heq
       clear heq h
       revert hne)
    | (rename_i heq
       have hne := ne_of_eq_none heq
       clear heq h
       revert hne)
  all_goals
    intro hne
    refine (forIn_early_ne (fun n b => b = (none, Int64.ofNat (n + 1)) ∧ ∀ k < n,
        isStepPlace X (Int64.ofNat (k + 1)) = true →
        ∀ id ∈ attestedInputs s X (Int64.ofNat (k + 1)), coverBad s X (Int64.ofNat (k + 1)) id = false)
      hne ⟨rfl, fun k hk => absurd hk (Nat.not_lt_zero _)⟩ ?_).2
    intro n hn b hb
    obtain ⟨rfl, hgood⟩ := hb
    dsimp only
    by_cases hp : isStepPlace X (Int64.ofNat (n + 1)) = true
    · simp only [hp, ↓reduceIte]
      have hb := forIn_bad (attestedInputs s X (Int64.ofNat (n + 1))) (coverBad s X (Int64.ofNat (n + 1)))
      simp only [Id.run, coverBad] at hb
      rcases hb with hq | ⟨hn', hall⟩
      · refine Or.inr ⟨(some false, Int64.ofNat (n + 1)), ?_, rfl⟩
        first | (erw [hq]; rfl) | erw [hq]
      · refine Or.inl ⟨(none, Int64.ofNat (n + 1 + 1)), ?_, ⟨rfl, fun k hk => ?_⟩⟩
        · erw [hn']
          show pure (ForInStep.yield (none, Int64.ofNat (n + 1) + 1)) = _
          rw [ofNat_succ']
        · rcases Nat.lt_succ_iff_lt_or_eq.mp hk with hk | rfl
          · exact hgood k hk
          · intro _ id hid
            have := hall id hid
            simpa [coverBad] using this
    · simp only [hp, Bool.false_eq_true, ↓reduceIte]
      refine Or.inl ⟨(none, Int64.ofNat (n + 1 + 1)), ?_, ⟨rfl, fun k hk => ?_⟩⟩
      · show pure (ForInStep.yield (none, Int64.ofNat (n + 1) + 1)) = _
        rw [ofNat_succ']
      · rcases Nat.lt_succ_iff_lt_or_eq.mp hk with hk | rfl
        · exact hgood k hk
        · intro hp'; exact absurd hp' hp

/-- A stale own evidence row (`ownEvidenceStaleAt`) is one the gate refuses (`coverBad`). -/
theorem coverBad_of_stale {s : State} {X : Task} {p : Int64} {id : String}
    (h : ownEvidenceStaleAt s X p id = true) : coverBad s X p id = true := by
  unfold ownEvidenceStaleAt at h
  unfold coverBad
  revert h
  generalize (evidenceOf s.evidence id X.id p).snd = b
  generalize ((evidenceOf s.evidence id X.id p).fst.sourceHead != (taskOf s.tasks id).fst.passedHead) = c
  generalize ((evidenceOf s.evidence id X.id p).fst.verdict != VerdictPass) = d
  cases b <;> cases c <;> cases d <;> simp

/-- An attester whose own evidence is stale is not covered. -/
theorem stale_not_covered {s : State} {X : Task} (h : ownEvidenceStale s X = true) : attesterCovered s X = false := by
  cases hc : attesterCovered s X
  · rfl
  · exfalso
    unfold ownEvidenceStale at h
    simp only [List.any_eq_true, List.mem_range, Bool.and_eq_true] at h
    obtain ⟨k, hk, hp, id, hid, hs⟩ := h
    have := attesterCovered_spec hc k hk hp id hid
    rw [coverBad_of_stale hs] at this
    exact Bool.noConfusion this

/-- info: 'ProgressLine.Workflow.DoneOnly.stale_not_covered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_not_covered

end DoneOnly

end Workflow

end ProgressLine
