import Cores.Workflow.ProofsBase
import Cores.Workflow.ProofsAttest
import Cores.Workflow.SettleRepeat

/-!
# What the settle of the attestations may move: `settle_moves_frame`

`Proofs.lean` reads `settleAttestations`, the last act of every taken report, through `settle_moves_frame`
(INFRA-6532 R4): the settle keeps the keys, `movedAt` and every task's id, only adds effects, and
leaves each task unchanged or made done, or, where it waited for its attestation or implements nothing, leaves it
waiting for attestation or emits its `end_step` or `join`. The separate verifying hold identifies the actual pass
that wrote only the wait and can follow an ordinary attestation wait. `settled_pass` proves the single-pass frame;
`settled_settle` follows the run's passes to the output. `SettleAttest.lean` proves what the rule makes each pass do.

The settle finds a task by its id (`taskIndex` answers the first task of that id), so where two
tasks share an id, one task's pass of the loop moves the other. `settle_moves_frame` takes distinct ids;
`settle_moves_false_dup` is a plan with a shared id where the statement fails.
-/

namespace Workflow

set_option linter.unusedSimpArgs false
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


namespace SettleFrame

/-! ## Lists and loops -/

theorem set_getD_self {α : Type} [Inhabited α] : ∀ (l : List α) (i : Nat), l.set i (l.getD i default) = l
  | [], _ => rfl
  | a :: l, 0 => by simp
  | a :: l, i + 1 => by
    show (a :: l).set (i + 1) ((a :: l).getD (i + 1) default) = a :: l
    rw [List.getD_cons_succ, List.set_cons_succ, set_getD_self l i]

theorem getD_set_self {α : Type} [Inhabited α] {l : List α} {i : Nat} {a : α} (h : i < l.length) :
    (l.set i a).getD i default = a := by
  simp [List.getD_eq_getElem?_getD, h]

theorem getD_set_ne {α : Type} [Inhabited α] {l : List α} {i j : Nat} {x : α} (h : i ≠ j) :
    (l.set j x).getD i default = l.getD i default := by
  simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm h)]

theorem map_id_set {l : List Task} {i : Nat} {x : Task} (h : (l.getD i default).id = x.id) :
    (l.set i x).map (·.id) = l.map (·.id) := by
  rw [List.map_set]
  conv => rhs; rw [← set_getD_self l i, List.map_set]
  rw [h]

theorem getD_id {a b : List Task} (h : b.map (·.id) = a.map (·.id)) (i : Nat) :
    (b.getD i default).id = (a.getD i default).id := by
  have h' := congrArg (fun m => m[i]?) h
  simp only [List.getElem?_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  cases hb : b[i]? <;> cases ha : a[i]? <;> simp_all <;> rfl

theorem length_of_ids {a b : List Task} (h : b.map (·.id) = a.map (·.id)) : b.length = a.length := by
  simpa using congrArg List.length h

/-- A loop that never leaves early keeps an invariant that each pass, at its place in the list, keeps. -/
theorem forIn_pos {α β : Type} [Inhabited α] (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : Nat → β → Prop) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      ∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b') :
    P l.length (forIn l init f).run := by
  suffices key : ∀ (rest pre : List α) (b : β), pre ++ rest = l → P pre.length b →
      P l.length (forIn rest b f).run from key l [] init rfl h0
  intro rest
  induction rest with
  | nil =>
    intro pre b hl hb
    simp only [List.append_nil] at hl
    subst hl
    exact hb
  | cons a rest ih =>
    intro pre b hl hb
    have hn : pre.length < l.length := by rw [← hl]; simp
    have ha : l.getD pre.length default = a := by rw [← hl]; simp
    obtain ⟨b', hf, hb'⟩ := hs pre.length hn b hb
    rw [ha] at hf
    rw [List.forIn_cons, hf]
    exact ih (pre ++ [a]) b' (by rw [← hl]; simp) (by simpa using hb')

/-- A loop that may leave early keeps an invariant every pass keeps. -/
theorem forIn_inv' {α β : Type} (I : β → Prop) (f : α → β → Id (ForInStep β))
    (hf : ∀ a x, I x → ∃ y, (f a x = pure (ForInStep.yield y) ∨ f a x = pure (ForInStep.done y)) ∧ I y) :
    ∀ (xs : List α) (b : β), I b → I (forIn xs b f).run
  | [], _, hb => hb
  | a :: xs, b, hb => by
    obtain ⟨y, hy | hy, hI⟩ := hf a b hb
    · rw [List.forIn_cons, hy]
      exact forIn_inv' I f hf xs y hI
    · rw [List.forIn_cons, hy]
      exact hI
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

theorem ofNat_succ' (k : Nat) : Int64.ofNat (k + 1) + 1 = Int64.ofNat (k + 1 + 1) := by
  rw [Int64.ofNat_add (k + 1) 1]
  rfl

theorem ne_of_eq_some_true {o : Option Bool} (h : o = some true) : o ≠ some false := by
  rw [h]; decide

theorem ne_of_eq_none {o : Option Bool} (h : o = none) : o ≠ some false := by
  rw [h]; decide

/-- What `attesterCovered` answers, at each place its loop reads: at the place `k + 1` of a step, the gate refuses
no input the step attests. -/
theorem attesterCovered_current_at {s : State} {X : Task} (h : attesterCovered s X = true) :
    ∀ k < X.line.length, isStepPlace X (Int64.ofNat (k + 1)) = true →
      ∀ id ∈ attestedInputs s X (Int64.ofNat (k + 1)),
        attestationCurrent s (taskOf s.tasks id).1 X.id (Int64.ofNat (k + 1)) = true := by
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
        ∀ id ∈ attestedInputs s X (Int64.ofNat (k + 1)),
          attestationCurrent s (taskOf s.tasks id).1 X.id (Int64.ofNat (k + 1)) = true)
      hne ⟨rfl, fun k hk => absurd hk (Nat.not_lt_zero _)⟩ ?_).2
    intro n hn b hb
    obtain ⟨rfl, hgood⟩ := hb
    dsimp only
    by_cases hp : isStepPlace X (Int64.ofNat (n + 1)) = true
    · simp only [hp, ↓reduceIte]
      have hb := forIn_bad (attestedInputs s X (Int64.ofNat (n + 1)))
        (fun id => !attestationCurrent s (taskOf s.tasks id).fst X.id (Int64.ofNat (n + 1)))
      simp only [Id.run] at hb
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
            have hg := hall id hid
            cases hcur : attestationCurrent s (taskOf s.tasks id).1 X.id (Int64.ofNat (k + 1))
            · simp only [hcur, Bool.not_false] at hg <;> cases hg
            · rfl
    · simp only [hp, Bool.false_eq_true, ↓reduceIte]
      refine Or.inl ⟨(none, Int64.ofNat (n + 1 + 1)), ?_, ⟨rfl, fun k hk => ?_⟩⟩
      · show pure (ForInStep.yield (none, Int64.ofNat (n + 1) + 1)) = _
        rw [ofNat_succ']
      · rcases Nat.lt_succ_iff_lt_or_eq.mp hk with hk | rfl
        · exact hgood k hk
        · intro hp'; exact absurd hp' hp

theorem taskIndex_loop (id : String) : ∀ (l : List Task) (k : Nat),
    (Id.run (forIn l ((none : Option (Nat × Bool)), k) fun t (p : Option (Nat × Bool) × Nat) =>
      if (t.id == id) = true then pure (ForInStep.done (some (p.2, true), p.2))
      else pure (ForInStep.yield (none, p.2 + 1)))).1 =
      (l.findIdx? (fun t => t.id == id)).map (fun j => (k + j, true))
  | [], k => rfl
  | a :: l, k => by
    rw [List.forIn_cons]
    by_cases ha : (a.id == id) = true
    · simp [ha, List.findIdx?_cons]
    · have := taskIndex_loop id l (k + 1)
      simp only [ha, Bool.false_eq_true, ↓reduceIte] at this ⊢
      simp only [List.findIdx?_cons, ha, Bool.false_eq_true, ↓reduceIte, Option.map_map]
      refine this.trans ?_
      congr 1
      funext j
      simp only [Function.comp, Prod.mk.injEq, and_true]
      omega

theorem taskIndex_eq (l : List Task) (id : String) :
    taskIndex l id = match l.findIdx? (fun t => t.id == id) with
      | some j => (j, true)
      | none => (0, false) := by
  have h := taskIndex_loop id l 0
  unfold taskIndex
  simp only [Id.run_bind] at h ⊢
  rw [h]
  cases l.findIdx? (fun t => t.id == id) <;> simp

theorem taskIndex_found {l : List Task} {id : String} (h : (taskIndex l id).2 = true) :
    (l.getD (taskIndex l id).1 default).id = id := by
  rw [taskIndex_eq] at h ⊢
  rcases hf : l.findIdx? (fun t => t.id == id) with _ | j
  · simp [hf] at h
  · obtain ⟨hj, hp, -⟩ := List.findIdx?_eq_some_iff_getElem.mp hf
    simp only [hf]
    simpa [List.getD_eq_getElem?_getD, hj] using hp

theorem taskIndex_bound {l : List Task} {id : String} (h : (taskIndex l id).2 = true) :
    (taskIndex l id).1 < l.length := by
  rw [taskIndex_eq] at h ⊢
  rcases hf : l.findIdx? (fun t => t.id == id) with _ | j
  · simp [hf] at h
  · obtain ⟨hj, _, _⟩ := List.findIdx?_eq_some_iff_getElem.mp hf
    simpa [hf] using hj

/-- With distinct ids, the task of an id is the one at its own place. -/
theorem taskIndex_nodup {l : List Task} (hN : (l.map (·.id)).Nodup) {n : Nat} (hn : n < l.length) :
    taskIndex l (l.getD n default).id = (n, true) := by
  rw [taskIndex_eq]
  have hf : l.findIdx? (fun t => t.id == (l.getD n default).id) = some n := by
    rw [List.findIdx?_eq_some_iff_getElem]
    refine ⟨hn, by simp [List.getD_eq_getElem?_getD, hn], fun j hj hc => ?_⟩
    have hj' : j < l.length := by omega
    have he : (l.map (·.id))[j]'(by simpa using hj') = (l.map (·.id))[n]'(by simpa using hn) := by
      simp only [List.getElem_map]
      simpa [List.getD_eq_getElem?_getD, hn] using hc
    have := (List.Nodup.getElem_inj hN).mp he
    omega
  rw [hf]

/-- In the distinct-ID settle snapshot, each own attestation the merge gate accepted is
current at the checked step the retry scan reads. -/
theorem firstMissingOwnAttestation_zero {s : State} {j : Nat}
    (hN : (s.tasks.map (·.id)).Nodup) (hj : j < s.tasks.length) (ha : s.attests = true)
    (hp : (s.tasks.getD j default).pullRequestWork = true)
    (hc : attesterCovered s (s.tasks.getD j default) = true) :
    firstMissingOwnAttestation s (s.tasks.getD j default) = 0 := by
  let T := s.tasks.getD j default
  have hlookup : (taskOf s.tasks T.id).1 = T := by
    simp only [T, taskOf, taskIndex_nodup hN hj, ↓reduceIte]
  have current (k : Nat) (hk : k < T.line.length) (hs : isStepPlace T (Int64.ofNat (k + 1)) = true)
      (hat : (stepAt T (Int64.ofNat (k + 1))).1.attests = true) :
      attestationCurrent s T T.id (Int64.ofNat (k + 1)) = true := by
    have hin : T.id ∈ attestedInputs s T (Int64.ofNat (k + 1)) := by
      rcases hstep : stepAt T (Int64.ofNat (k + 1)) with ⟨step, ok⟩
      have hok : ok = true := by
        simp only [isStepPlace, hstep, Bool.and_eq_true] at hs
        exact hs.1.1
      have hta : step.attests = true := by simpa only [hstep] using hat
      simp only [attestedInputs, ha, hstep, hok, hta, ownsWork, show T.pullRequestWork = true from hp,
        Bool.not_true, Bool.false_eq_true, Bool.false_or, Bool.true_or, Bool.false_and, ↓reduceIte, List.mem_singleton]
    have hcT : attesterCovered s T = true := hc
    simpa only [hlookup] using (attesterCovered_current_at hcT k hk hs T.id hin)
  change firstMissingOwnAttestation s T = 0
  unfold firstMissingOwnAttestation
  simp only [Id.run_bind, Id.run_pure]
  split
  · rename_i p he
    have noHit (f : LineStep → Option Int64 × Nat → Id (ForInStep (Option Int64 × Nat)))
        (hf : ∀ k < T.line.length,
          f (T.line.getD k default) (none, k + 1) = pure (ForInStep.yield (none, k + 1 + 1))) :
        (forIn T.line (none, 1) f).run.1 ≠ some p := by
      have h := forIn_pos T.line (none, 1) f (fun k x => x = (none, k + 1)) rfl (by
        intro k hk x hx
        subst x
        exact ⟨_, hf k hk, rfl⟩)
      intro hit
      rw [congrArg Prod.fst h] at hit
      cases hit
    exfalso
    refine noHit _ ?_ he
    intro k hk
    have hn : ((stepAt T (Int64.ofNat (k + 1))).1.attests &&
        isStepPlace T (Int64.ofNat (k + 1)) && !attestationCurrent s T T.id (Int64.ofNat (k + 1))) = false := by
      by_cases hstep : isStepPlace T (Int64.ofNat (k + 1)) = true
      · by_cases hatt : (stepAt T (Int64.ofNat (k + 1))).1.attests = true
        · simp only [hatt, hstep, current k hk hstep hatt, Bool.not_true, Bool.and_true, Bool.and_false]
        · simp only [Bool.of_not_eq_true hatt, Bool.false_and]
      · simp only [Bool.of_not_eq_true hstep, Bool.and_false, Bool.false_and]
    simpa only [hn, Bool.false_eq_true, ↓reduceIte]
  · rfl

/-- The finish's existing-pull-request branch, on an attesting plan, leaves no own step to
retry. Both checks read the same task at its distinct index and the same current pass. -/
theorem retryPlace_zero_of_finishCovered {s : State} {j : Nat}
    (hN : (s.tasks.map (·.id)).Nodup) (hj : j < s.tasks.length) (ha : s.attests = true)
    (hp : (s.tasks.getD j default).pullRequestWork = true)
    (hc : finishCovered s (s.tasks.getD j default) = true) :
    ownAttesterRetryPlace s (s.tasks.getD j default) = 0 := by
  let T := s.tasks.getD j default
  by_cases hm : onMain T = true
  · change ownAttesterRetryPlace s T = 0
    simp only [ownAttesterRetryPlace, hm, Bool.or_true, ↓reduceIte]
  · have hm' := Bool.of_not_eq_true hm
    have hatt : attesterCovered s T = true := by
      change finishCovered s T = true at hc
      simp only [finishCovered, show T.pullRequestWork = true from hp, ↓reduceIte, hm', Bool.false_or,
        Bool.and_eq_true] at hc
      exact hc.2
    have hn := firstMissingOwnAttestation_zero hN hj ha hp hatt
    simp only [ownAttesterRetryPlace, hn]
    split <;> rfl

/-! ## What a part of the settle keeps -/

/-- `y` is the task `x`, or `x` made done from passed (Go's `finishAttested`). -/
def DoneOrSame (x y : Task) : Prop :=
  y = x ∨ x.state = TaskPassed ∧ y = { x with state := TaskDone, wait := "" }

theorem DoneOrSame.refl (x : Task) : DoneOrSame x x := Or.inl rfl

theorem done_ne_passed : TaskDone ≠ TaskPassed := by decide

theorem running_ne_passed : TaskRunning ≠ TaskPassed := by decide

theorem DoneOrSame.trans {x y z : Task} (h1 : DoneOrSame x y) (h2 : DoneOrSame y z) : DoneOrSame x z := by
  rcases h1 with rfl | ⟨hx, rfl⟩
  · exact h2
  · rcases h2 with rfl | ⟨hy, -⟩
    · exact Or.inr ⟨hx, rfl⟩
    · exact absurd hy done_ne_passed

theorem DoneOrSame.of_ne {x y : Task} (h : DoneOrSame x y) (hx : x.state ≠ TaskPassed) : y = x := by
  rcases h with h | ⟨hp, -⟩
  · exact h
  · exact absurd hp hx

/-- A task that is the same or made done is held for a verifying alike (`verifyingHeld`): a holdable task made done
is no longer holdable. -/
theorem DoneOrSame.held {x y : Task} (h : DoneOrSame x y) : DoneOrSame (verifyingHeld x) (verifyingHeld y) := by
  rcases h with rfl | ⟨hp, rfl⟩
  · exact DoneOrSame.refl _
  · have hx : holdable x = true := by simp [holdable, hp]
    have hd : ¬ holdable { x with state := TaskDone, wait := "" } = true := by
      simp [holdable, TaskDone, TaskPassed, TaskRunning]
    unfold verifyingHeld
    rw [if_pos hx, if_neg hd]
    exact Or.inr ⟨hp, rfl⟩

/-- What every part of the settle keeps: the keys, `movedAt`, the tasks' ids, and the effects it found. -/
def Keep (a b : Stepping) : Prop :=
  b.s.applied = a.s.applied ∧ b.s.movedAt = a.s.movedAt ∧ b.s.tasks.map (·.id) = a.s.tasks.map (·.id) ∧
    ∃ l, b.effects = a.effects ++ l

theorem Keep.refl (a : Stepping) : Keep a a := ⟨rfl, rfl, rfl, [], by simp⟩

theorem Keep.trans {a b c : Stepping} (h1 : Keep a b) (h2 : Keep b c) : Keep a c := by
  obtain ⟨a1, m1, i1, l1, e1⟩ := h1
  obtain ⟨a2, m2, i2, l2, e2⟩ := h2
  exact ⟨a2.trans a1, m2.trans m1, i2.trans i1, l1 ++ l2, by rw [e2, e1, List.append_assoc]⟩

theorem Keep.length {a b : Stepping} (h : Keep a b) : b.s.tasks.length = a.s.tasks.length :=
  length_of_ids h.2.2.1

/-- `b` keeps `a`'s tasks as they are. -/
def Same (a b : Stepping) : Prop :=
  b.s.tasks = a.s.tasks ∧ b.s.applied = a.s.applied ∧ b.s.movedAt = a.s.movedAt ∧ ∃ l, b.effects = a.effects ++ l

theorem Same.refl (a : Stepping) : Same a a := ⟨rfl, rfl, rfl, [], by simp⟩

theorem Same.trans {a b c : Stepping} (h1 : Same a b) (h2 : Same b c) : Same a c := by
  obtain ⟨t1, a1, m1, l1, e1⟩ := h1
  obtain ⟨t2, a2, m2, l2, e2⟩ := h2
  exact ⟨t2.trans t1, a2.trans a1, m2.trans m1, l1 ++ l2, by rw [e2, e1, List.append_assoc]⟩

theorem Same.keep {a b : Stepping} (h : Same a b) : Keep a b := by
  obtain ⟨t, a1, m1, l, e⟩ := h
  exact ⟨a1, m1, by rw [t], l, e⟩

/-- `b` keeps `a`, and each of its tasks is `a`'s or made done. -/
def Whole (a b : Stepping) : Prop :=
  Keep a b ∧ ∀ i, DoneOrSame (a.s.tasks.getD i default) (b.s.tasks.getD i default)

theorem Whole.refl (a : Stepping) : Whole a a := ⟨Keep.refl a, fun _ => DoneOrSame.refl _⟩

theorem Whole.trans {a b c : Stepping} (h1 : Whole a b) (h2 : Whole b c) : Whole a c :=
  ⟨h1.1.trans h2.1, fun i => (h1.2 i).trans (h2.2 i)⟩

theorem Same.whole {a b : Stepping} (h : Same a b) : Whole a b :=
  ⟨h.keep, fun i => by rw [h.1]; exact DoneOrSame.refl _⟩

/-- `b` keeps `a`, and each of its tasks is `a`'s or made done, but for task `j`. -/
def Frame (j : Nat) (a b : Stepping) : Prop :=
  Keep a b ∧ ∀ i, i ≠ j → DoneOrSame (a.s.tasks.getD i default) (b.s.tasks.getD i default)

theorem Frame.refl (j : Nat) (a : Stepping) : Frame j a a := ⟨Keep.refl a, fun _ _ => DoneOrSame.refl _⟩

theorem Frame.trans {j : Nat} {a b c : Stepping} (h1 : Frame j a b) (h2 : Frame j b c) : Frame j a c :=
  ⟨h1.1.trans h2.1, fun i hi => (h1.2 i hi).trans (h2.2 i hi)⟩

theorem Whole.frame {a b : Stepping} (h : Whole a b) (j : Nat) : Frame j a b := ⟨h.1, fun i _ => h.2 i⟩

theorem Frame.same {j : Nat} {a b c : Stepping} (h1 : Frame j a b) (h2 : Same b c) : Frame j a c :=
  h1.trans (h2.whole.frame j)

theorem frame_set (a : Stepping) (j : Nat) (x : Task) (hx : (a.s.tasks.getD j default).id = x.id) :
    Frame j a { a with s.tasks := putTask a.s.tasks j x } :=
  ⟨⟨rfl, rfl, map_id_set hx, [], by simp⟩, fun _ hi => Or.inl (getD_set_ne hi)⟩

theorem frame_of_set {j : Nat} {a c : Stepping} (x : Task) (ht : c.s.tasks = a.s.tasks.set j x)
    (hx : (a.s.tasks.getD j default).id = x.id) (ha : c.s.applied = a.s.applied) (hm : c.s.movedAt = a.s.movedAt)
    (he : ∃ l, c.effects = a.effects ++ l) : Frame j a c :=
  ⟨⟨ha, hm, by rw [ht]; exact map_id_set hx, he⟩, fun _ hi => Or.inl (by rw [ht]; exact getD_set_ne hi)⟩

/-! ### The parts that move no task -/

theorem same_emit (a : Stepping) (e : Effect) : Same a (emit a e).2 := ⟨rfl, rfl, rfl, [_], rfl⟩

theorem same_readForward (st : Stepping) (t : Task) (head : String) : Same st (readForward st t head) := by
  unfold readForward
  dsimp only
  split
  · exact Same.refl _
  · exact same_emit _ _

theorem readForward_rows (st : Stepping) (t : Task) (head : String) :
    (readForward st t head).s.rows = st.s.rows := by
  unfold readForward
  dsimp only
  split <;> rfl

theorem readForward_context (st : Stepping) (t : Task) (head : String) :
    (readForward st t head).s.evidence = st.s.evidence ∧ (readForward st t head).s.attests = st.s.attests := by
  unfold readForward
  dsimp only
  split <;> exact ⟨rfl, rfl⟩

theorem same_tellEnded (a : Stepping) (n : Notice) : Same a (tellEnded a n) := by
  unfold tellEnded
  split
  · exact same_emit _ _
  · exact Same.refl _

theorem same_mootOwed (a : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) : Same a (mootOwed a m by_) := by
  rw [mootOwed_eq]
  exact ⟨rfl, rfl, rfl, _, rfl⟩

theorem mootOwed_tasks (a : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed a m by_).s.tasks = a.s.tasks := (same_mootOwed a m by_).1

theorem same_leftFrom (a : Stepping) (t : Task) (d : Int64) : Same a (leftFrom a t d) := by
  unfold leftFrom
  split
  · exact same_mootOwed _ _ _
  · exact Same.refl _

theorem leftFrom_tasks (a : Stepping) (t : Task) (d : Int64) : (leftFrom a t d).s.tasks = a.s.tasks :=
  (same_leftFrom a t d).1

theorem same_owe (a : Stepping) (k : EffectKind) (o : Owe) : Same a (owe a k o) := by
  rw [owe_eq]
  exact ⟨rfl, rfl, rfl, _, rfl⟩

theorem same_forgetRunningAgent (a : Stepping) (task : String) : Same a (forgetRunningAgent a task) := by
  obtain ⟨ra, h⟩ := forgetRunningAgent_eq a task
  rw [h]
  exact ⟨rfl, rfl, rfl, [], by simp⟩

theorem forgetRunningAgent_tasks (a : Stepping) (task : String) : (forgetRunningAgent a task).s.tasks = a.s.tasks :=
  (same_forgetRunningAgent a task).1

theorem same_rememberRunningAgent (a : Stepping) (t : Task) (step : LineStep) (claim : String) :
    Same a (rememberRunningAgent a t step claim) := by
  obtain ⟨ra, h⟩ := rememberRunningAgent_eq a t step claim
  rw [h]
  exact ⟨rfl, rfl, rfl, [], by simp⟩

theorem same_rememberHeldRetroAgent (a : Stepping) (task : String) : Same a (rememberHeldRetroAgent a task) := by
  obtain ⟨ra, h⟩ := rememberHeldRetroAgent_eq a task
  rw [h]
  exact ⟨rfl, rfl, rfl, [], by simp⟩

theorem same_mootAgentTask (a : Stepping) (task : String) (by_ : Core.Withdrawal) :
    Same a (mootAgentTask a task by_) := by
  obtain ⟨ws, L, m, h⟩ := mootAgentTask_eq a task by_
  rw [h]
  exact ⟨rfl, rfl, rfl, m, rfl⟩

theorem mootAgentTask_tasks (a : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask a task by_).s.tasks = a.s.tasks := (same_mootAgentTask a task by_).1

theorem same_clearRejoinedRound (a : Stepping) (t : Task) (place : Int64) (step : LineStep) :
    Same a (clearRejoinedRound a t place step) := by
  obtain ⟨rows, linked, h⟩ := clearRejoinedRound_frame a t place step
  rw [h]
  exact ⟨rfl, rfl, rfl, [], by simp⟩

theorem frame_takeMerge (st : Stepping) (t : Task) (line : LineStep) (claim : String) (n : Notice)
    (j : Nat) (hti : taskIndex st.s.tasks t.id = (j, true)) :
    Frame j st (takeMerge st t line claim n) := by
  have hid : (st.s.tasks.getD j default).id = t.id := by
    have h := taskIndex_found (show (taskIndex st.s.tasks t.id).2 = true by rw [hti])
    rw [hti] at h
    exact h
  unfold takeMerge
  dsimp only [Id.run, pure, bind]
  rw [hti]
  generalize entryRun st.s.runs t.id t.«at» line.role = er
  obtain ⟨entry, ran⟩ := er
  dsimp only
  refine Frame.same (Frame.same ?_ (same_tellEnded _ _)) (same_emit _ _)
  exact frame_of_set { t with state := TaskVerifying } rfl hid rfl rfl ⟨[], by simp⟩

theorem frame_waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time)
    (j : Nat) (hti : taskIndex st.s.tasks t.id = (j, true)) :
    Frame j st (waitAgent st t step start since) := by
  have hid : (st.s.tasks.getD j default).id = t.id := by
    have h := taskIndex_found (show (taskIndex st.s.tasks t.id).2 = true by rw [hti])
    rw [hti] at h
    exact h
  have hM := same_mootAgentTask st t.id Core.EntrySuperseded
  unfold waitAgent
  dsimp only [Id.run, pure, bind]
  refine Frame.same ?_ (same_emit _ _)
  refine frame_of_set { t with wait := WaitAgent } ?_ hid ?_ ?_ ?_
  · dsimp only [emit]
    rw [hM.1, hti]
    rfl
  · exact hM.2.1
  · exact hM.2.2.1
  · exact (hM.trans (same_emit _ _)).2.2.2

theorem same_queue (st : Stepping) (s : State) (T : Task) : Same st (queueAttestationRead st s T) := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals first
    | exact Same.refl _
    | exact same_emit _ _

theorem same_tellInputHead (st : Stepping) (input source verdict head : String) :
    Same st (tellInputHead st input source verdict head) := by
  unfold tellInputHead
  simp only [Id.run_pure, Id.run_bind]
  refine forIn_invariant _ st _ (Same st) (Same.refl _) ?_
  rintro id p h
  repeat' split
  all_goals first
    | exact h
    | exact h.trans (Same.trans ⟨rfl, rfl, rfl, [], by simp⟩ (same_emit _ _))

open Lean in
/-- The stepping a record `Stepping.mk` was updated from: an update copies its source's effects unchanged. -/
def recordBase? (x : Expr) : Option Expr :=
  match x.getArg! 1 with
  | .proj ``Workflow.Stepping 1 b => some b
  | e => if e.isAppOfArity ``Workflow.Stepping.effects 1 then some e.appArg! else none

open Lean Elab Tactic Meta in
/-- One step of `Same a b` by the head of `b`: `a` itself, a part that moves no task, or a record update of a base
that keeps its tasks, keys, `movedAt` and effects. Choosing by the head keeps the unifier from unfolding the parts. -/
elab "same_step" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  unless tgt.isAppOfArity ``Same 2 do
    throwError "same_step: the goal is not `Same a b`"
  let a := tgt.getArg! 0
  let x ← withTransparency .none <| whnf (tgt.getArg! 1)
  if x == a then
    evalTactic (← `(tactic| exact Same.refl _))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  if n == some ``Workflow.Stepping.mk then
    let some base := recordBase? x | throwError "same_step: record effects have no base"
    withMainContext do
      let h1 ← mkFreshExprSyntheticOpaqueMVar (← mkAppM ``Same #[a, base])
      let h2 ← mkFreshExprSyntheticOpaqueMVar (← mkAppM ``Same #[base, x])
      let proof ← mkAppM ``Same.trans #[h1, h2]
      (← getMainGoal).assign proof
      replaceMainGoal [h2.mvarId!, h1.mvarId!]
      evalTactic (← `(tactic| exact ⟨rfl, rfl, rfl, [], by simp⟩))
    return
  let tac ← (match n with
    | some ``Workflow.tellEnded => `(tactic| refine Same.trans ?_ (same_tellEnded _ _))
    | some ``Workflow.owe => `(tactic| refine Same.trans ?_ (same_owe _ _ _))
    | some ``Workflow.mootOwed => `(tactic| refine Same.trans ?_ (same_mootOwed _ _ _))
    | some ``Workflow.mootAgentTask => `(tactic| refine Same.trans ?_ (same_mootAgentTask _ _ _))
    | some ``Workflow.forgetRunningAgent => `(tactic| refine Same.trans ?_ (same_forgetRunningAgent _ _))
    | some ``Workflow.rememberRunningAgent => `(tactic| refine Same.trans ?_ (same_rememberRunningAgent _ _ _ _))
    | some ``Workflow.rememberHeldRetroAgent => `(tactic| refine Same.trans ?_ (same_rememberHeldRetroAgent _ _))
    | some ``Prod.snd => `(tactic| refine Same.trans ?_ (same_emit _ _))
    | some ``Workflow.Stepping.mk => throwError "same_step: unreachable record branch"
    | _ => throwError "same_step: no rule for {x.getAppFn}" : TacticM (TSyntax `tactic))
  evalTactic tac

theorem frame_ite {j : Nat} {a A B : Stepping} {c : Prop} {d : Decidable c}
    (hA : c → Frame j a A) (hB : ¬c → Frame j a B) : Frame j a (@ite _ c d A B) := by
  cases d with
  | isTrue h => exact hA h
  | isFalse h => exact hB h

open Lean Elab Tactic Meta in
/-- Splits `Frame j a (if c then A else B)` on `c`. `split` also runs simp over the whole target, which on `enter`
runs out of steps. -/
elab "frame_split" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  unless tgt.isAppOfArity ``Frame 3 do
    throwError "frame_split: expected Frame"
  let body ← withTransparency .none <| whnf (tgt.getArg! 2)
  unless body.isAppOfArity ``ite 5 do
    throwError "frame_split: expected if, head {body.getAppFn}, arity {body.getAppNumArgs}"
  evalTactic (← `(tactic| refine frame_ite (fun _ => ?_) (fun _ => ?_)))

open Lean Elab Tactic Meta in
elab "frame_take" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  unless tgt.isAppOfArity ``Frame 3 do
    throwError "frame_take: expected Frame"
  let body ← withTransparency .none <| whnf (tgt.getArg! 2)
  unless body.isAppOfArity ``Workflow.takeMerge 5 do
    throwError "frame_take: expected takeMerge"
  evalTactic (← `(tactic| refine Frame.trans ?_ (frame_takeMerge _ _ _ _ _ _ ?_)))

/-- These operations preserve the evidence and the plan's attesting setting used by an own retry. -/
def RetryContext (a b : State) : Prop :=
  b.evidence = a.evidence ∧ b.attests = a.attests

theorem RetryContext.refl (s : State) : RetryContext s s := ⟨rfl, rfl⟩

theorem RetryContext.trans {a b c : State} (h1 : RetryContext a b) (h2 : RetryContext b c) :
    RetryContext a c := ⟨h2.1.trans h1.1, h2.2.trans h1.2⟩

theorem retryContext_queue (st : Stepping) (s : State) (T : Task) :
    RetryContext st.s (queueAttestationRead st s T).s := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals exact RetryContext.refl _

theorem retryContext_tellInputHead (st : Stepping) (input source verdict head : String) :
    RetryContext st.s (tellInputHead st input source verdict head).s := by
  unfold tellInputHead
  simp only [Id.run_pure, Id.run_bind]
  refine forIn_invariant _ st _ (fun x => RetryContext st.s x.s) (RetryContext.refl _) ?_
  intro _ x h
  repeat' split
  all_goals exact h

theorem retryContext_finishRead (st : Stepping) (s : State) (T : Task) :
    RetryContext st.s (finishRead st s T).s := by
  unfold finishRead
  split
  · exact RetryContext.refl _
  · exact retryContext_queue _ _ _

theorem DoneOrSame.retryPlace {a b : State} {T U : Task} (h : DoneOrSame T U) (he : b.evidence = a.evidence) :
    ownAttesterRetryPlace b U = ownAttesterRetryPlace a T := by
  have carried (head : String) :
      carriedTo (forwardFor { T with state := TaskDone, wait := "" } head) head =
        carriedTo (forwardFor T head) head := by
    by_cases hkey : (head != "" && (T.forward.«from» != head || T.forward.to != T.pullHead)) = true
    · cases hs : T.forwardHistory.find? (fun f => f.«from» == head && f.to == T.pullHead) <;>
        simp [forwardFor, hkey, hs, carriedTo]
    · simp [forwardFor, hkey, carriedTo]
  rcases h with rfl | ⟨-, rfl⟩ <;>
    simp only [ownAttesterRetryPlace, firstMissingOwnAttestation, isStepPlace, stepAt, onMain,
      onMainByOwnPullRequest, attestationCurrent, attestationSourceCurrent, he, bne_self_eq_false,
      beq_self_eq_true, Bool.false_and, Bool.or_false, Bool.and_true, carried]

def OwnFinishChecked (a b : Stepping) : Prop :=
  RetryContext a.s b.s ∧
    ∀ j, (a.s.tasks.getD j default).state ≠ TaskDone → (b.s.tasks.getD j default).state = TaskDone →
      (b.s.tasks.getD j default).pullRequestWork = true →
      ownAttesterRetryPlace b.s (b.s.tasks.getD j default) = 0

theorem OwnFinishChecked.refl (a : Stepping) : OwnFinishChecked a a :=
  ⟨RetryContext.refl _, fun _ hne hd _ => (hne hd).elim⟩

theorem OwnFinishChecked.trans {a b c : Stepping} (h1 : OwnFinishChecked a b) (h2 : OwnFinishChecked b c)
    (hw : Whole b c) : OwnFinishChecked a c := by
  refine ⟨h1.1.trans h2.1, fun j hne hd hpr => ?_⟩
  by_cases h : (b.s.tasks.getD j default).state = TaskDone
  · have he : c.s.tasks.getD j default = b.s.tasks.getD j default :=
      (hw.2 j).of_ne (by rw [h]; decide)
    rw [(hw.2 j).retryPlace h2.1.1]
    exact h1.2 j hne h (by rw [← he]; exact hpr)
  · exact h2.2 j h hd hpr

/-! ### `finishAttested` makes passed tasks done -/

theorem pass_done_step (st x q : Stepping) (n : Nat) (hn : n < st.s.tasks.length) (hW : Whole st x)
    (hpos : ∀ k, n ≤ k → x.s.tasks.getD k default = st.s.tasks.getD k default) (hq : Same x q)
    (hp : (st.s.tasks.getD n default).state = TaskPassed) :
    Whole st { q with s.tasks := putTask q.s.tasks n { q.s.tasks.getD n default with state := TaskDone, wait := "" } } ∧
    ∀ k, n + 1 ≤ k →
      (putTask q.s.tasks n { q.s.tasks.getD n default with state := TaskDone, wait := "" }).getD k default =
        st.s.tasks.getD k default := by
  have hqx : q.s.tasks = x.s.tasks := hq.1
  have hln : n < q.s.tasks.length := by rw [hqx, hW.1.length]; exact hn
  have hqn : q.s.tasks.getD n default = st.s.tasks.getD n default := by rw [hqx]; exact hpos n (Nat.le_refl n)
  refine ⟨⟨(hW.1.trans hq.keep).trans ⟨rfl, rfl, map_id_set rfl, [], by simp⟩, fun i => ?_⟩, fun k hk => ?_⟩
  · by_cases hi : i = n
    · subst hi
      show DoneOrSame _ ((q.s.tasks.set i _).getD i default)
      rw [getD_set_self hln, hqn]
      exact Or.inr ⟨hp, rfl⟩
    · show DoneOrSame _ ((q.s.tasks.set n _).getD i default)
      rw [getD_set_ne hi, hqx]
      exact hW.2 i
  · show (q.s.tasks.set n _).getD k default = _
    rw [getD_set_ne (by omega), hqx]
    exact hpos k (by omega)

theorem start_of_same {st X : Stepping} (h : Same st X) :
    (X, 0).2 = 0 ∧ Whole st (X, 0).1 ∧ ∀ k, 0 ≤ k → (X, 0).1.s.tasks.getD k default = st.s.tasks.getD k default :=
  ⟨rfl, h.whole, fun _ _ => by rw [h.1]⟩

private theorem finishPass_fields (st : Stepping) :
    Whole st (finishPass st) ∧ RetryContext st.s (finishPass st).s ∧
      ∀ j, (st.s.tasks.getD j default).state ≠ TaskDone → ((finishPass st).s.tasks.getD j default).state = TaskDone →
        j < st.s.tasks.length ∧ finishCovered st.s (st.s.tasks.getD j default) = true := by
  let Checked := fun (x : Stepping) => ∀ j, (st.s.tasks.getD j default).state ≠ TaskDone →
    (x.s.tasks.getD j default).state = TaskDone →
    j < st.s.tasks.length ∧ finishCovered st.s (st.s.tasks.getD j default) = true
  unfold finishPass
  refine (forIn_pos (P := fun n (p : Stepping × Nat) => p.2 = n ∧
    (Whole st p.1 ∧ RetryContext st.s p.1.s ∧ Checked p.1) ∧
    (∀ k, n ≤ k → p.1.s.tasks.getD k default = st.s.tasks.getD k default)) _ _ _ ?_ ?_).2.1
  · have start (x : Stepping) (hx : Same st x ∧ RetryContext st.s x.s) :
        (x, 0).2 = 0 ∧ (Whole st x ∧ RetryContext st.s x.s ∧ Checked x) ∧
          ∀ k, 0 ≤ k → x.s.tasks.getD k default = st.s.tasks.getD k default :=
      ⟨rfl, ⟨hx.1.whole, hx.2, fun j hne hd => (hne (by rw [← hx.1.1]; exact hd)).elim⟩,
        fun _ _ => by rw [hx.1.1]⟩
    apply start
    refine forIn_invariant st.s.tasks st _ (fun x => Same st x ∧ RetryContext st.s x.s)
      ⟨Same.refl _, RetryContext.refl _⟩ ?_
    intro t x hx
    try dsimp only
    split
    · exact hx
    · refine forIn_invariant st.s.evidence x _ (fun y => Same st y ∧ RetryContext st.s y.s) hx ?_
      intro a y hy
      split
      · exact ⟨hy.1.trans (same_tellInputHead _ _ _ _ _), hy.2.trans (retryContext_tellInputHead _ _ _ _ _)⟩
      · exact hy
  · rintro n hn ⟨x, i⟩ ⟨hi, ⟨hW, hctx, hchecked⟩, hpos⟩
    dsimp only at hi hW hpos hctx hchecked ⊢
    subst hi
    split
    · exact ⟨_, rfl, rfl, ⟨hW, hctx, hchecked⟩, fun k hk => hpos k (by omega)⟩
    · rename_i hp
      have hp' : (st.s.tasks.getD i default).state = TaskPassed := by simpa using hp
      let q := finishRead x st.s (st.s.tasks.getD i default)
      have hq : Same x q := by
        unfold q finishRead
        split
        · exact Same.refl _
        · exact same_queue _ _ _
      have hqctx := hctx.trans (retryContext_finishRead x st.s (st.s.tasks.getD i default))
      split
      · exact ⟨_, rfl, rfl, ⟨hW.trans hq.whole, hqctx, fun j hne hd =>
          hchecked j hne (by rw [← hq.1]; exact hd)⟩, fun k hk => by rw [hq.1]; exact hpos k (by omega)⟩
      · rename_i hc
        obtain ⟨h1, h2⟩ := pass_done_step st x q i hn hW hpos hq hp'
        refine ⟨_, rfl, rfl, ⟨h1, hqctx, fun j hne hd => ?_⟩, h2⟩
        by_cases he : j = i
        · subst j
          exact ⟨hn, by simpa using hc⟩
        · apply hchecked j hne
          have hd' : (q.s.tasks.getD j default).state = TaskDone := by
            simpa only [putTask, getD_set_ne he] using hd
          rwa [hq.1] at hd'

theorem whole_finishPass (st : Stepping) : Whole st (finishPass st) := (finishPass_fields st).1

theorem ownFinishChecked_pass (st : Stepping) (ha : st.s.attests = true) (hN : (st.s.tasks.map (·.id)).Nodup) :
    OwnFinishChecked st (finishPass st) := by
  obtain ⟨hw, hctx, hfinish⟩ := finishPass_fields st
  refine ⟨hctx, fun j hne hd hpr => ?_⟩
  obtain ⟨hj, hf⟩ := hfinish j hne hd
  have hflag : (st.s.tasks.getD j default).pullRequestWork = true := by
    rcases hw.2 j with he | ⟨-, he⟩ <;> rw [he] at hpr <;> exact hpr
  rw [(hw.2 j).retryPlace hctx.1]
  exact retryPlace_zero_of_finishCovered hN hj ha hflag hf

theorem whole_finishRounds : ∀ (fuel : Nat) (st : Stepping), Whole st (finishRounds fuel st)
  | 0, st => Whole.refl st
  | fuel + 1, st => by
    unfold finishRounds
    dsimp only
    split
    · exact whole_finishPass st
    · exact (whole_finishPass st).trans (whole_finishRounds fuel _)

theorem whole_finishAttested (st : Stepping) : Whole st (finishAttested st) := whole_finishRounds _ st

theorem ownFinishChecked_rounds :
    ∀ (fuel : Nat) (st : Stepping), st.s.attests = true → (st.s.tasks.map (·.id)).Nodup →
      OwnFinishChecked st (finishRounds fuel st)
  | 0, st, _, _ => OwnFinishChecked.refl st
  | fuel + 1, st, ha, hN => by
    unfold finishRounds
    dsimp only
    have h := ownFinishChecked_pass st ha hN
    split
    · exact h
    · have hN' : ((finishPass st).s.tasks.map (·.id)).Nodup := by
        rw [(whole_finishPass st).1.2.2.1]
        exact hN
      exact h.trans (ownFinishChecked_rounds fuel _ (h.1.2.trans ha) hN') (whole_finishRounds fuel _)

theorem ownFinishChecked_finish (st : Stepping) (ha : st.s.attests = true) (hN : (st.s.tasks.map (·.id)).Nodup) :
    OwnFinishChecked st (finishAttested st) :=
  ownFinishChecked_rounds _ st ha hN

/-- The gate's read leaves tasks unchanged, including when it skips the ancestry read. -/
theorem same_gateQueue (F : Stepping) (t : Task) :
    Same F (if (t.pullRequestWork || onMain t) = true then F else queueAttestationRead F F.s t) := by
  split
  · exact Same.refl _
  · exact same_queue _ _ _

theorem whole_mergeAttested (st : Stepping) (ti : Nat) : Whole st (mergeAttested st ti).2 := by
  unfold mergeAttested
  simp only [Id.run_bind]
  split
  · rename_i r heq
    revert heq
    refine forIn_inv' (fun x : Option (Bool × Stepping) × Unit => x.1 = some r → Whole st r.2) _ ?_ _ _ ?_
    · intro _ x _
      split
      · refine ⟨_, Or.inr rfl, fun h => ?_⟩
        cases h
        exact (whole_finishAttested st).trans (same_gateQueue _ _).whole
      · exact ⟨_, Or.inl rfl, fun h => by cases h⟩
    · intro h
      cases h
  · exact (whole_finishAttested st).trans (same_gateQueue _ _).whole

theorem ownFinishChecked_merge (st : Stepping) (ti : Nat) (ha : st.s.attests = true)
    (hN : (st.s.tasks.map (·.id)).Nodup) : OwnFinishChecked st (mergeAttested st ti).2 := by
  have hF := ownFinishChecked_finish st ha hN
  have hQ (t : Task) :
      OwnFinishChecked st (if (t.pullRequestWork || onMain t) = true then finishAttested st
        else queueAttestationRead (finishAttested st) (finishAttested st).s t) := by
    split
    · exact hF
    · refine hF.trans ⟨retryContext_queue _ _ _, fun j hn hd _ => ?_⟩ (same_queue _ _ _).whole
      rw [(same_queue _ _ _).1] at hd
      exact (hn hd).elim
  unfold mergeAttested
  simp only [Id.run_bind]
  split
  · rename_i r heq
    revert heq
    refine forIn_inv' (fun x : Option (Bool × Stepping) × Unit => x.1 = some r → OwnFinishChecked st r.2) _ ?_ _ _ ?_
    · intro _ x _
      split
      · refine ⟨_, Or.inr rfl, fun h => ?_⟩
        cases h
        exact hQ _
      · exact ⟨_, Or.inl rfl, fun h => by cases h⟩
    · intro h
      cases h
  · exact hQ _

/-! ### `passAttested`: the pass recorded, then the merge's gate -/

/-- `passAttested`'s first part: the task with the pass recorded, and whether its wait changed. -/
def passRecorded (st : Stepping) (ti : Nat) : Task × Bool := Id.run do
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := !t.pullRequestWork && t.«at» == lastImplementation t
  let mut changed := t.wait != ""
  if st.s.attests && !t.pullRequestWork && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let head := passHead st.s.rows t step row
    if implemented || !implements t then
      t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
    t := { t with joinedHead := head }
    changed := true
  return (t, changed)

/-- `passAttested`'s second part: the merge's gate, then the wait left behind. -/
def passGate (st : Stepping) (ti : Nat) (lastStep : Bool) (t : Task) (changed : Bool) : Bool × Stepping := Id.run do
  let mut st := st
  let mut t := t
  let mut changed := changed
  if st.s.attests && merges t && lastStep && t.«at» < Int64.ofNat t.line.length then
    st := { st with s.tasks := putTask st.s.tasks ti t }
    let (attested, st') := mergeAttested st ti
    st := st'
    if !attested then
      return (true, waitAttestation st ti)
    t := st.s.tasks.getD ti default
    changed := t.wait != ""
  if changed then
    t := { t with wait := "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
  return (false, st)

def lastStepOf (t : Task) : Bool := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)

/-- Before reading the gate, an existing pull request may retry one of its own attestations. -/
def passRetry (st : Stepping) (j : Nat) (ls : Bool) (t : Task) : Bool × Stepping :=
  if (st.s.attests && merges t && ls && decide (t.«at» < Int64.ofNat t.line.length)) = true then
    if t.pullRequestWork then retryPullRequestAttester { st with s.tasks := putTask st.s.tasks j t } j
    else (false, st)
  else (false, st)

private def passGateWithRetry (st : Stepping) (ti : Nat) (lastStep : Bool) (t : Task)
    (changed : Bool) : Bool × Stepping := Id.run do
  let mut st := st
  let mut t := t
  let mut changed := changed
  if st.s.attests && merges t && lastStep && t.«at» < Int64.ofNat t.line.length then
    st := { st with s.tasks := putTask st.s.tasks ti t }
    if t.pullRequestWork then
      let (retried, next) := retryPullRequestAttester st ti
      if retried then
        return (true, next)
    let (attested, st') := mergeAttested st ti
    st := st'
    if !attested then
      return (true, waitAttestation st ti)
    t := st.s.tasks.getD ti default
    changed := t.wait != ""
  if changed then
    t := { t with wait := "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
  return (false, st)

private theorem passGateWithRetry_eq (st : Stepping) (j : Nat) (ls : Bool) (t : Task) (ch : Bool) :
    passGateWithRetry st j ls t ch =
      if (passRetry st j ls t).1 then passRetry st j ls t else passGate st j ls t ch := by
  unfold passGateWithRetry passRetry passGate
  simp only [Id.run_bind, Id.run_pure]
  by_cases hg : (st.s.attests && merges t && ls && decide (t.«at» < Int64.ofNat t.line.length)) = true
  · simp only [hg, ↓reduceIte]
    by_cases hp : t.pullRequestWork = true
    · simp only [hp, ↓reduceIte]
      generalize retryPullRequestAttester { st with s.tasks := putTask st.s.tasks j t } j = R
      rcases R with ⟨b, next⟩
      cases b <;> simp only [Id.run_pure, Bool.false_eq_true, ↓reduceIte]
    · simp only [hp, Bool.false_eq_true, ↓reduceIte]
  · simp only [hg, Bool.false_eq_true, ↓reduceIte]

/-- `passAttested`'s first part, then `k` of the task and whether its wait changed. -/
def recordThen {α : Type} (st : Stepping) (ti : Nat) (k : Task → Bool → α) : α := Id.run do
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := !t.pullRequestWork && t.«at» == lastImplementation t
  let mut changed := t.wait != ""
  if st.s.attests && !t.pullRequestWork && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let head := passHead st.s.rows t step row
    if implemented || !implements t then
      t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
    t := { t with joinedHead := head }
    changed := true
  return k t changed

theorem recordThen_eq {α : Type} (st : Stepping) (ti : Nat) (k : Task → Bool → α) :
    recordThen st ti k = k (passRecorded st ti).1 (passRecorded st ti).2 := by
  unfold recordThen passRecorded
  dsimp only
  split
  · split <;> rfl
  · rfl

/-- The retry preempts the ordinary gate, whose result is unchanged when no retry was taken. -/
theorem passAttested_eq (st : Stepping) (ti : Nat) :
    passAttested st ti = recordThen st ti (fun t ch =>
      if (passRetry st ti (lastStepOf (st.s.tasks.getD ti default)) t).1 then
        passRetry st ti (lastStepOf (st.s.tasks.getD ti default)) t
      else passGate st ti (lastStepOf (st.s.tasks.getD ti default)) t ch) := by
  have h : passAttested st ti =
      recordThen st ti (passGateWithRetry st ti (lastStepOf (st.s.tasks.getD ti default))) := by
    unfold passAttested recordThen passGateWithRetry lastStepOf
    rfl
  rw [h, recordThen_eq, recordThen_eq, passGateWithRetry_eq]

def passRetryAt (st : Stepping) (ti : Nat) : Bool × Stepping :=
  passRetry st ti (lastStepOf (st.s.tasks.getD ti default)) (passRecorded st ti).1

theorem passAttested_retry {st : Stepping} {ti : Nat} (h : (passRetryAt st ti).1 = true) :
    passAttested st ti = passRetryAt st ti := by
  rw [passAttested_eq, recordThen_eq]
  change (if (passRetryAt st ti).1 then passRetryAt st ti else _) = _
  rw [if_pos h]

theorem passAttested_noRetry {st : Stepping} {ti : Nat} (h : (passRetryAt st ti).1 = false) :
    passAttested st ti =
      passGate st ti (lastStepOf (st.s.tasks.getD ti default)) (passRecorded st ti).1 (passRecorded st ti).2 := by
  rw [passAttested_eq, recordThen_eq]
  change (if (passRetryAt st ti).1 then passRetryAt st ti else _) = _
  simp only [h, Bool.false_eq_true, ↓reduceIte]

theorem passRetryAt_false_of_pass {st : Stepping} {ti : Nat} (h : (passAttested st ti).1 = false) :
    (passRetryAt st ti).1 = false := by
  apply Bool.eq_false_iff.mpr
  intro hc
  rw [passAttested_retry hc, hc] at h
  cases h

/-- The retry uses the previous row as its handoff, if that row has a report. -/
def ownRetryHandoff (st : Stepping) (t : Task) (place : Int64) : Handoff :=
  let step := (stepAt t place).1
  let row := rowAt st.s.rows t.id place step.role
  if row.completed != 0 || row.commit != "" || row.record != "" then handoffOfRow step.phase row
  else default

def ownRetryBase (st : Stepping) (j : Nat) : Stepping :=
  if (st.s.tasks.getD j default).state == TaskPassed then st else waitAttestation st j

/-- Whether the pending own pass needs an exact-pair observation instead of a return. -/
def ownRetryForward (st : Stepping) (j : Nat) : Option String :=
  let t := st.s.tasks.getD j default
  ownAttesterForward (ownRetryBase st j).s t (ownAttesterRetryPlace st.s t)

theorem retryPullRequestAttester_eq (st : Stepping) (j : Nat) :
    retryPullRequestAttester st j =
      let t := st.s.tasks.getD j default
      let place := ownAttesterRetryPlace st.s t
      if place == 0 then (false, st)
      else
        let base := ownRetryBase st j
        match ownRetryForward st j with
        | some head => (true, readForward base t head)
        | none =>
          if aTaskVerifies base.s.tasks then (true, waitVerifying base j)
          else (true, returnInput base t.id place default (ownRetryHandoff base t place) j) := by
  by_cases hz : (ownAttesterRetryPlace st.s (st.s.tasks.getD j default) == 0) = true
  · simp only [retryPullRequestAttester, hz, ↓reduceIte, Id.run_pure]
  · have hf := Bool.of_not_eq_true hz
    cases hr : ownAttesterForward (ownRetryBase st j).s (st.s.tasks.getD j default)
        (ownAttesterRetryPlace st.s (st.s.tasks.getD j default)) <;>
      simp only [ownRetryBase] at hr <;>
      simp only [retryPullRequestAttester, ownRetryBase, ownRetryForward, ownRetryHandoff,
        hf, Bool.false_eq_true, ↓reduceIte, hr, Id.run_pure] <;>
      split <;> rfl

/-- An already requested forward observation changes nothing at a task that passed or at one
already waiting at its merge gate. -/
theorem retry_forward_quiet {st : Stepping} {j : Nat} {head : String}
    (hRead : ownRetryForward st j = some head)
    (hWait : (st.s.tasks.getD j default).state = TaskPassed ∨
      (st.s.tasks.getD j default).wait = WaitAttestation)
    (hQuiet : (retryPullRequestAttester st j).2.effects = st.effects) :
    (retryPullRequestAttester st j).2 = st := by
  have hBase : ownRetryBase st j = st := by
    unfold ownRetryBase
    rcases hWait with hp | hw
    · simp only [hp, beq_self_eq_true, ↓reduceIte]
    · split
      · rfl
      · simp only [waitAttestation, hw, bne_self_eq_false, Bool.false_eq_true, ↓reduceIte]
  by_cases hz : (ownAttesterRetryPlace st.s (st.s.tasks.getD j default) == 0) = true
  · simp only [retryPullRequestAttester_eq, hz, ↓reduceIte]
  · simp only [retryPullRequestAttester_eq, Bool.of_not_eq_true hz, Bool.false_eq_true,
      ↓reduceIte, hRead, hBase] at hQuiet ⊢
    unfold readForward
    dsimp only
    split
    · rfl
    · rename_i hn
      unfold readForward at hQuiet
      dsimp only at hQuiet
      simp only [if_neg hn] at hQuiet
      have he := congrArg List.length hQuiet
      simp only [emit, List.length_append, List.length_cons, List.length_nil] at he
      omega

/-- The retry chooses the same checked step for placement and for its attesting flag. -/
theorem firstMissingOwnAttestation_checked {s : State} {t : Task}
    (h : firstMissingOwnAttestation s t ≠ 0) :
    isStepPlace t (firstMissingOwnAttestation s t) = true ∧
      (stepAt t (firstMissingOwnAttestation s t)).1.attests = true := by
  unfold firstMissingOwnAttestation at h ⊢
  simp only [Id.run_bind, Id.run_pure] at h ⊢
  split at h
  · rename_i p he
    change isStepPlace t p = true ∧ (stepAt t p).1.attests = true
    revert he
    refine forIn_inv' (fun x : Option Int64 × Nat =>
      x.1 = some p → isStepPlace t p = true ∧ (stepAt t p).1.attests = true) _ ?_ _ _ ?_
    · intro step x _
      split
      · rename_i hs
        refine ⟨_, Or.inr rfl, fun hsome => ?_⟩
        have heq : Int64.ofNat x.2 = p := Option.some.inj hsome
        rw [← heq]
        simp only [Bool.and_eq_true] at hs
        exact ⟨hs.1.2, hs.1.1⟩
      · exact ⟨_, Or.inl rfl, fun hf => by cases hf⟩
    · intro hf
      cases hf
  · exact (h rfl).elim

theorem firstMissingOwnAttestation_step {s : State} {t : Task}
    (h : firstMissingOwnAttestation s t ≠ 0) : isStepPlace t (firstMissingOwnAttestation s t) = true :=
  (firstMissingOwnAttestation_checked h).1

/-- The return uses the supplied index; the ordinary caller supplies the first index of `id`. -/
theorem returnInputAt_eq (st : Stepping) (j : Nat) (id : String) (place : Int64) (why : FailedInput)
    (carried : Handoff) :
    returnInput st id place why carried j =
      let t := st.s.tasks.getD j default
      let q := leftFrom st t place
      let moved := { t with «at» := place, state := TaskRunning, wait := "", pass := t.pass + 1 }
      let entered := enter { q with s.tasks := putTask q.s.tasks j moved } moved true carried "" default
      markAgentWait { entered with effects := oweFailedFrom entered.effects q.effects.length id why }
        q.effects.length id why := by
  unfold returnInput
  simp only [Id.run_bind, Id.run_pure, markAgentWait, markStep]

theorem passRecorded_id (st : Stepping) (ti : Nat) :
    (passRecorded st ti).1.id = (st.s.tasks.getD ti default).id := by
  unfold passRecorded
  dsimp only
  split
  · split <;> rfl
  · rfl

theorem passRecorded_state (st : Stepping) (ti : Nat) :
    (passRecorded st ti).1.state = (st.s.tasks.getD ti default).state := by
  unfold passRecorded
  dsimp only
  split
  · split <;> rfl
  · rfl

theorem passRecorded_pullRequestWork (st : Stepping) (ti : Nat) :
    (passRecorded st ti).1.pullRequestWork = (st.s.tasks.getD ti default).pullRequestWork := by
  unfold passRecorded
  dsimp only
  split
  · split <;> rfl
  · rfl

theorem passRetryAt_taken {st : Stepping} {ti : Nat} (hr : (passRetryAt st ti).1 = true) :
    passRetryAt st ti = retryPullRequestAttester st ti := by
  unfold passRetryAt passRetry at hr ⊢
  split at hr
  · rename_i hg
    rw [if_pos hg]
    split at hr
    · rename_i hp
      rw [if_pos hp]
      have hpr := hp
      rw [passRecorded_pullRequestWork] at hpr
      have hrecord : (passRecorded st ti).1 = st.s.tasks.getD ti default := by
        simp only [passRecorded, hpr, Bool.not_true, Bool.and_false, Bool.false_and, Bool.false_eq_true,
          ↓reduceIte, Id.run_bind, Id.run_pure]
      rw [hrecord, putTask, set_getD_self]
    · cases hr
  · cases hr

theorem passGate_eq (st : Stepping) (j : Nat) (ls : Bool) (t : Task) (ch : Bool) :
    passGate st j ls t ch =
      if (st.s.attests && merges t && ls && decide (t.«at» < Int64.ofNat t.line.length)) = true then
        if (!(mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).1) = true then
          (true, waitAttestation (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2 j)
        else if (((mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.getD j default).wait != "")
            = true then
          (false, { (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2 with
            s.tasks := putTask (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks j
              { (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.getD j default with
                wait := "" } })
        else (false, (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2)
      else if ch = true then (false, { st with s.tasks := putTask st.s.tasks j { t with wait := "" } })
      else (false, st) := by
  unfold passGate
  dsimp only
  -- Named, so that `rfl` does not try to reduce the gate's ancestry read on free tasks.
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j t } j = M
  rfl

theorem frame_waitAttestation (st : Stepping) (j : Nat) : Frame j st (waitAttestation st j) := by
  unfold waitAttestation
  dsimp only
  split
  · have hS := (same_mootOwed st (fun o => o.task == (st.s.tasks.getD j default).id &&
      o.place == (st.s.tasks.getD j default).«at» &&
      o.role == (stepAt (st.s.tasks.getD j default) (st.s.tasks.getD j default).«at»).1.role)
      Core.EntrySuperseded).trans (same_forgetRunningAgent _ (st.s.tasks.getD j default).id)
    exact (hS.whole.frame j).trans (frame_set _ _ _ (by rw [hS.1]))
  · exact Frame.refl _ _

theorem passGate_frame (st : Stepping) (j : Nat) (ls : Bool) (t : Task) (ch : Bool)
    (ht : (st.s.tasks.getD j default).id = t.id) : Frame j st (passGate st j ls t ch).2 := by
  have hM : Frame j st (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2 :=
    (frame_set _ _ _ ht).trans ((whole_mergeAttested _ j).frame j)
  rw [passGate_eq]
  -- Named, the merge's result cannot be unfolded by the unifier in the `exact`s below.
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j t } j = R at hM ⊢
  split
  · split
    · exact hM.trans (frame_waitAttestation _ j)
    · split
      · exact hM.trans (frame_set _ _ _ rfl)
      · exact hM
  · split
    · exact frame_set _ _ _ ht
    · exact Frame.refl _ _

theorem passGate_held {st : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (hj : j < st.s.tasks.length)
    (h : (passGate st j ls t ch).1 = true) :
    ((passGate st j ls t ch).2.s.tasks.getD j default).wait = WaitAttestation ∧
    (t.state ≠ TaskPassed → ((passGate st j ls t ch).2.s.tasks.getD j default).state ≠ TaskPassed) := by
  rw [passGate_eq] at h ⊢
  split at h
  · split at h
    · simp only [↓reduceIte, *]
      have hA : ({ st with s.tasks := putTask st.s.tasks j t } : Stepping).s.tasks.getD j default = t :=
        getD_set_self hj
      have hW := whole_mergeAttested { st with s.tasks := putTask st.s.tasks j t } j
      have hl : j < (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.length := by
        rw [hW.1.length]; simpa [putTask] using hj
      generalize (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2 = M at hW hl
      have hMj : DoneOrSame t (M.s.tasks.getD j default) := by rw [← hA]; exact hW.2 j
      unfold waitAttestation
      dsimp only
      split
      · simp only [putTask, forgetRunningAgent_tasks, mootOwed_tasks, getD_set_self hl]
        refine ⟨?_, fun hs => ?_⟩
        · first | trivial | rfl
        · rw [hMj.of_ne hs]; exact hs
      · rename_i hw
        exact ⟨by simpa using hw, fun hs => by rw [hMj.of_ne hs]; exact hs⟩
    · split at h <;> exact absurd h Bool.false_ne_true
  · split at h <;> exact absurd h Bool.false_ne_true

theorem passAttested_frame (st : Stepping) (j : Nat) (hn : (passRetryAt st j).1 = false) :
    Frame j st (passAttested st j).2 ∧
    ((passAttested st j).1 = true → j < st.s.tasks.length →
      ((passAttested st j).2.s.tasks.getD j default).wait = WaitAttestation ∧
      ((st.s.tasks.getD j default).state ≠ TaskPassed →
        ((passAttested st j).2.s.tasks.getD j default).state ≠ TaskPassed)) := by
  rw [passAttested_noRetry hn]
  refine ⟨passGate_frame _ _ _ _ _ (passRecorded_id st j).symm, fun h hj => ?_⟩
  obtain ⟨hw, hs⟩ := passGate_held hj h
  exact ⟨hw, fun h' => hs (by rw [passRecorded_state]; exact h')⟩

/-! ### `enter` moves the task of its id only -/

theorem frame_holdRetro (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (n : Notice)
    (hid : (st.s.tasks.getD ti default).id = t.id) : Frame ti st (holdRetro st ti t hold n) := by
  unfold holdRetro
  dsimp only [Id.run, pure, bind]
  -- One branch per shape: trying the emit's step on the branch without it unfolds `tellEnded` and `emit`.
  split
  · refine Frame.same (Frame.same ?_ (same_tellEnded _ _)) (same_emit _ _)
    exact frame_set _ _ _ hid
  · refine Frame.same ?_ (same_tellEnded _ _)
    exact frame_set _ _ _ hid

theorem frame_awaitChildren (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (n : Notice)
    {reason : String} (hid : (st.s.tasks.getD ti default).id = t.id) :
    Frame ti st (awaitChildren st ti t mb c n reason) := by
  unfold awaitChildren
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals
    refine Frame.same ?_ (same_emit _ _)
    refine Frame.same ?_ (same_emit _ _)
    exact frame_of_set { t with state := TaskAwaitingChildren } rfl hid rfl rfl ⟨[], by simp⟩

theorem frame_holdsStart (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) {reason : String}
    (hf : (taskIndex st.s.tasks t.id).2 = true) :
    Frame (taskIndex st.s.tasks t.id).1 st (holdsStart st t mb c n reason).2 := by
  have hid := taskIndex_found hf
  unfold holdsStart
  dsimp only [Id.run, pure, bind]
  generalize taskIndex st.s.tasks t.id = p at hid ⊢
  obtain ⟨ti, ok⟩ := p
  dsimp only at hid ⊢
  generalize retroHoldOf st.s t = q
  obtain ⟨hold, okr⟩ := q
  dsimp only
  repeat' split
  all_goals first
    | exact frame_holdRetro _ _ _ _ _ hid
    | exact frame_awaitChildren _ _ _ _ _ _ hid
    | exact frame_set _ _ _ hid
    | exact Frame.refl _ _

theorem frame_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (fromAgent : Bool) (failed : FailedInput) (j : Nat)
    (hti : taskIndex st.s.tasks t.id = (j, true)) :
    Frame j st (enterReady st t step claim mb c reason n fromAgent failed fresh) := by
  unfold enterReady
  dsimp only [Id.run, pure, bind]
  repeat' frame_split
  -- `Same.refl` only at reducible transparency: where it fails, default transparency unfolds the step functions first.
  all_goals first
    | (frame_take
       · refine Frame.same (Frame.refl j st) ?_; repeat' same_step; try with_reducible exact Same.refl _
       · simpa only [mootOwed_tasks, mootAgentTask_tasks] using hti)
    | (refine Frame.same (Frame.refl j st) ?_; repeat' same_step; try with_reducible exact Same.refl _; done)

set_option maxHeartbeats 1000000 in
theorem frame_enter (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (hf : (taskIndex st.s.tasks t.id).2 = true) (hN : (st.s.tasks.map (·.id)).Nodup) (fresh : Bool := false) :
    Frame (taskIndex st.s.tasks t.id).1 st (enter st t mb c reason n fresh) := by
  have hid := taskIndex_found hf
  have hH : Frame (taskIndex st.s.tasks t.id).1 st (holdsStart (forgetRunningAgent st t.id) t mb c n reason).2 := by
    have h := frame_holdsStart (forgetRunningAgent st t.id) t mb c n (reason := reason)
      (by rw [forgetRunningAgent_tasks]; exact hf)
    rw [forgetRunningAgent_tasks] at h
    exact ((same_forgetRunningAgent st t.id).whole.frame _).trans h
  unfold enter
  dsimp only [Id.run, pure, bind]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c n reason = p at hH ⊢
  obtain ⟨b, st'⟩ := p
  cases b
  · dsimp only at hH ⊢
    simp only [Bool.false_eq_true, ↓reduceIte]
    have hj : (st'.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).id = t.id := by
      rw [getD_id hH.1.2.2.1]
      exact hid
    have hl : (taskIndex st.s.tasks t.id).1 < st'.s.tasks.length := by
      rw [hH.1.length]
      exact taskIndex_bound hf
    have hn : (st'.s.tasks.map (·.id)).Nodup := by rw [hH.1.2.2.1]; exact hN
    have hti : taskIndex st'.s.tasks t.id = ((taskIndex st.s.tasks t.id).1, true) := by
      simpa only [hj] using taskIndex_nodup hn hl
    have hti' : taskIndex st'.s.tasks (st'.s.tasks.getD (taskIndex st'.s.tasks t.id).1 default).id =
        ((taskIndex st.s.tasks t.id).1, true) := by
      rw [hti]
      dsimp only
      rw [hj]
      exact hti
    frame_split
    · refine Frame.same hH ?_
      repeat' same_step
      try exact Same.refl _
    frame_split
    · frame_split
      all_goals
        refine Frame.same ?_ (same_tellEnded _ _)
        refine Frame.trans ?_ (frame_waitAgent _ _ _ _ _ _ ?_)
        · refine Frame.same hH ?_; repeat' same_step; try exact Same.refl _
        · simpa only [mootOwed_tasks] using hti'
    · exact hH.trans (frame_enterReady _ _ _ _ _ _ _ _ _ _ _ hti')
  · exact hH.same (same_rememberHeldRetroAgent _ _)

theorem frame_returnInputAt (st : Stepping) (j : Nat) (id : String) (place : Int64)
    (why : FailedInput) (c : Handoff) (hj : j < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) :
    Frame j st (returnInput st id place why c j) := by
  rw [returnInputAt_eq]
  dsimp only
  let t := st.s.tasks.getD j default
  let q := leftFrom st t place
  let moved := { t with «at» := place, state := TaskRunning, wait := "", pass := t.pass + 1 }
  let written : Stepping := { q with s.tasks := putTask q.s.tasks j moved }
  let p := enter written moved true c "" default
  have hq := same_leftFrom st t place
  have hW : Frame j st written :=
    (hq.whole.frame j).trans (frame_set q j moved (by rw [hq.1]))
  have hjw : j < written.s.tasks.length := by rw [hW.1.length]; exact hj
  have hNw : (written.s.tasks.map (·.id)).Nodup := by rw [hW.1.2.2.1]; exact hN
  have hQ : j < q.s.tasks.length := by rw [hq.1]; exact hj
  have hT : written.s.tasks.getD j default = moved := getD_set_self hQ
  have hidx : taskIndex written.s.tasks moved.id = (j, true) := by
    rw [← hT]
    exact taskIndex_nodup hNw hjw
  have hE := frame_enter written moved true c "" default (by rw [hidx]) hNw
  rw [hidx] at hE
  have hF : Frame j st p := hW.trans hE
  obtain ⟨l, hl⟩ := hE.1.2.2.2
  change p.effects = q.effects ++ l at hl
  obtain ⟨l0, hl0⟩ := hq.2.2.2
  obtain ⟨m, hm⟩ := oweFailedFrom_prefix p.effects q.effects.length id why
  obtain ⟨ws, hw⟩ := markAgentWait_eq { p with effects := oweFailedFrom p.effects q.effects.length id why }
    q.effects.length id why
  change Frame j st (markAgentWait _ _ _ _)
  rw [hw]
  exact ⟨⟨hF.1.1, hF.1.2.1, hF.1.2.2.1, l0 ++ m, by
    change oweFailedFrom p.effects q.effects.length id why = _
    rw [hm, hl, List.take_left' rfl, hl0, List.append_assoc]⟩, hF.2⟩

/-- The wait for a verifying writes the task at `ti` alone (`Frame`). -/
theorem waitVerifying_frame (st : Stepping) (ti : Nat) : Frame ti st (waitVerifying st ti) := by
  rcases waitVerifying_cases st ti with h | ⟨-, h⟩ <;> rw [h]
  · exact Frame.refl _ _
  · exact frame_set _ _ _ rfl

theorem frame_retryPullRequestAttester (st : Stepping) (j : Nat) (hj : j < st.s.tasks.length)
    (hN : (st.s.tasks.map (·.id)).Nodup) : Frame j st (retryPullRequestAttester st j).2 := by
  have hb : Frame j st (ownRetryBase st j) := by
    unfold ownRetryBase
    split
    · exact Frame.refl _ _
    · exact frame_waitAttestation _ _
  rw [retryPullRequestAttester_eq]
  dsimp only
  split
  · exact Frame.refl _ _
  · split
    · exact hb.trans ((same_readForward _ _ _).whole.frame _)
    · split
      · exact hb.trans (waitVerifying_frame _ _)
      · exact hb.trans (frame_returnInputAt _ _ _ _ _ _
          (by rw [hb.1.length]; exact hj) (by rw [hb.1.2.2.1]; exact hN))

/-! ### `moveOn` and `rejoinAttester` move the task at their index only -/

theorem emit_effect {a b : Stepping} (h : ∃ l, b.effects = a.effects ++ l) (e : Effect) :
    ∃ l, (emit b e).2.effects = a.effects ++ l ∧ { e with id := b.s.lastEffect + 1 } ∈ l := by
  obtain ⟨l, hl⟩ := h
  exact ⟨l ++ [{ e with id := b.s.lastEffect + 1 }], by simp [emit, hl], by simp⟩

/-- The `end_step` a move on emits last. -/
theorem end_frame {j : Nat} {st X : Stepping} (h : Frame j st X) (w : StepRecord) :
    Frame j st (emit X { (default : Effect) with kind := EffectEndStep, step := w }).2 ∧
    ∃ l, (emit X { (default : Effect) with kind := EffectEndStep, step := w }).2.effects =
      st.effects ++ l ∧ ∃ f ∈ l, f.kind = EffectEndStep ∧ f.step.task = w.task := by
  obtain ⟨l, hl, hm⟩ := emit_effect h.1.2.2.2 { (default : Effect) with kind := EffectEndStep, step := w }
  exact ⟨h.same (same_emit _ _), l, hl, _, hm, rfl, rfl⟩

/-- The run `moveOn` ends is `w`'s, passed unless `w` names a result. -/
theorem worked_task (w : StepRecord) :
    (if (w.result == "") = true then { w with result := ResultPassed } else w).task = w.task := by
  split <;> rfl

theorem end_frame_worked {j : Nat} {st X : Stepping} (h : Frame j st X) (w : StepRecord) :
    let W := if (w.result == "") = true then { w with result := ResultPassed } else w
    Frame j st (emit X { (default : Effect) with kind := EffectEndStep, step := W }).2 ∧
    ∃ l, (emit X { (default : Effect) with kind := EffectEndStep, step := W }).2.effects =
      st.effects ++ l ∧ ∃ f ∈ l, f.kind = EffectEndStep ∧ f.step.task = w.task := by
  intro W
  obtain ⟨hF, l, hl, f, hf, hk, ht⟩ := end_frame h W
  exact ⟨hF, l, hl, f, hf, hk, ht.trans (worked_task w)⟩

/-- The early retry writes the next stepping; the old run ends only if it had not already waited. -/
theorem moveOn_retry_eq {st : Stepping} {j : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : (passRetryAt st j).1 = true) :
    moveOn st j c n w =
      if (st.s.tasks.getD j default).wait == WaitAttestation then (retryPullRequestAttester st j).2
      else
        (emit (retryPullRequestAttester st j).2
          { (default : Effect) with
            kind := EffectEndStep, step := if w.result == "" then { w with result := ResultPassed } else w }).2 := by
  have hp : passAttested st j = retryPullRequestAttester st j :=
    (passAttested_retry h).trans (passRetryAt_taken h)
  have hr : (retryPullRequestAttester st j).1 = true := by rwa [← passRetryAt_taken h]
  unfold moveOn
  rw [hp]
  rcases he : retryPullRequestAttester st j with ⟨held, next⟩
  have hheld : held = true := by simpa only [he] using hr
  subst held
  simp only [Id.run_bind, Id.run_pure, he, ↓reduceIte]
  cases (st.s.tasks.getD j default).wait == WaitAttestation <;> rfl

theorem moveOn_retry_frame {st : Stepping} {j : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (hj : j < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) (h : (passRetryAt st j).1 = true) :
    Frame j st (moveOn st j c n w) := by
  rw [moveOn_retry_eq h]
  have hf := frame_retryPullRequestAttester st j hj hN
  split
  · exact hf
  · exact hf.same (same_emit _ _)

private def retryBeforeMergeCase : Stepping :=
  let test : LineStep := { (default : LineStep) with phase := Testing, role := Tester, attests := true }
  let merge : LineStep := { (default : LineStep) with phase := Merging, role := Merger }
  let task : Task :=
    { (default : Task) with
      id := "own", pullRequestWork := true, pullState := PullRequestOpen, pullHead := "h", passedHead := "h",
      state := TaskRunning, «at» := 2, line := [test, test, merge] }
  { s := { (default : State) with attests := true, tasks := [task] }, effects := [], «at» := 0 }

/-- The same head opens the merge gate if read on its own. The pass retries at the missing earlier
attesting place instead of reading that gate, with `true` as its stop bit. -/
theorem retry_before_merge_gate_control :
    (mergeAttested retryBeforeMergeCase 0).1 = true ∧
      (passAttested retryBeforeMergeCase 0).1 = true ∧
      ((passAttested retryBeforeMergeCase 0).2.s.tasks.getD 0 default).«at» = 1 ∧
      (let X := retryBeforeMergeCase
       let T := { X.s.tasks.getD 0 default with pullHead := "" }
       let Y := { X with s.tasks := [T] }
       (passRetryAt Y 0).1 = false ∧ (passAttested Y 0).1 = true ∧
         ((passAttested Y 0).2.s.tasks.getD 0 default).«at» = 2 ∧
         ((passAttested Y 0).2.s.tasks.getD 0 default).wait = WaitAttestation) := by
  decide +kernel

private def silentOwnRetryCase : Stepping :=
  let accept : LineStep := { (default : LineStep) with phase := Accepting, role := Architect, attests := true }
  let task : Task :=
    { (default : Task) with
      id := "own", pullRequestWork := true, pullState := PullRequestOpen, pullHead := "h", passedHead := "h",
      state := TaskPassed, wait := WaitAttestation, «at» := 1, line := [accept] }
  { s := { (default : State) with attests := true, tasks := [task] }, effects := [], «at» := 0 }

/-- In the unrestricted state domain, entering an attesting acceptance step can retry silently. -/
theorem silent_existing_pr_retry_control :
    let next := settlePass silentOwnRetryCase
    (silentOwnRetryCase.s.tasks.map (·.id)).Nodup ∧
      next.effects = silentOwnRetryCase.effects ∧ doneTasks next.s.tasks = doneTasks silentOwnRetryCase.s.tasks ∧
      verifyingWaits next.s.tasks = verifyingWaits silentOwnRetryCase.s.tasks ∧
      (next.s.tasks.getD 0 default).state = TaskRunning ∧ (next.s.tasks.getD 0 default).wait = "" := by
  decide +kernel

theorem moveOn_frame (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) (hr : (passRetryAt st j).1 = false) :
    Frame j st (moveOn st j c n w) ∧
    ((((moveOn st j c n w).s.tasks.getD j default).wait = WaitAttestation ∧
      ((st.s.tasks.getD j default).state ≠ TaskPassed →
        ((moveOn st j c n w).s.tasks.getD j default).state ≠ TaskPassed)) ∨
     ∃ l, (moveOn st j c n w).effects = st.effects ++ l ∧ ∃ f ∈ l, f.kind = EffectEndStep ∧ f.step.task = w.task) := by
  obtain ⟨hF, hH⟩ := passAttested_frame st j hr
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize passAttested st j = p at hF hH ⊢
  obtain ⟨held, st1⟩ := p
  cases held
  · simp only [Bool.false_eq_true, ↓reduceIte]
    generalize hT : st1.s.tasks.getD j default = T
    have hM := same_mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
    generalize mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted = st2 at hM ⊢
    have hF2 := hF.trans (hM.whole.frame j)
    have hT2 : st2.s.tasks.getD j default = T := by rw [hM.1, hT]
    have hl1 : j < st2.s.tasks.length := by rw [hM.1, hF.1.length]; exact hj
    have hN1 : (st2.s.tasks.map (·.id)).Nodup := by rw [hM.1, hF.1.2.2.1]; exact hN
    split
    · have hX := (hF2.trans ((same_forgetRunningAgent st2 T.id).whole.frame j)).trans
        ((frame_set _ j { T with state := doneState st2.s T } (by rw [forgetRunningAgent_tasks, hT2])).same
          (same_tellEnded _ n))
      exact ⟨(end_frame_worked hX w).1, Or.inr (end_frame_worked hX w).2⟩
    · have hY := hF2.trans (frame_set st2 j { T with «at» := T.«at» + 1 } (by rw [hT2]))
      have hN2 : ((putTask st2.s.tasks j { T with «at» := T.«at» + 1 }).map (·.id)).Nodup := by
        rw [putTask, map_id_set (by rw [hT2])]; exact hN1
      have hti : taskIndex ({ st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } } :
          Stepping).s.tasks ({ T with «at» := T.«at» + 1 } : Task).id = (j, true) := by
        have hl2 : j < (putTask st2.s.tasks j { T with «at» := T.«at» + 1 }).length := by
          simpa [putTask] using hl1
        have := taskIndex_nodup hN2 hl2
        simp only [putTask, getD_set_self hl1] at this ⊢
        exact this
      have hE := frame_enter { st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } }
        { T with «at» := T.«at» + 1 } false c "" n (by rw [hti]) hN2
      rw [hti] at hE
      have hX := hY.trans hE
      exact ⟨(end_frame_worked hX w).1, Or.inr (end_frame_worked hX w).2⟩
  · simp only [↓reduceIte]
    split
    · exact ⟨hF.same (same_emit _ _), Or.inr (end_frame_worked hF w).2⟩
    · exact ⟨hF, Or.inl (hH rfl hj)⟩

/-- A rejoin's leaf: owed tasks mooted, task `j` put back, its entered step's round cleared, and the `join` of its id
emitted. -/
theorem rejoin_leaf (st : Stepping) (j : Nat) (m : Owed → Bool) (by_ : Core.Withdrawal) (x : Task) (place : Int64)
    (step : LineStep) (e : Effect) (hx : (st.s.tasks.getD j default).id = x.id) (hk : e.kind = EffectJoin)
    (ht : e.join.task = (st.s.tasks.getD j default).id) {P : Prop} (hp : P) :
    Frame j st (emit (clearRejoinedRound { mootOwed st m by_ with s.tasks := putTask (mootOwed st m by_).s.tasks j x }
      x place step) e).2 ∧
    ((emit (clearRejoinedRound { mootOwed st m by_ with s.tasks := putTask (mootOwed st m by_).s.tasks j x }
        x place step) e).2 = st ∨
      P ∧ ∃ l, (emit (clearRejoinedRound { mootOwed st m by_ with s.tasks := putTask (mootOwed st m by_).s.tasks j x }
        x place step) e).2.effects = st.effects ++ l ∧
        ∃ f ∈ l, f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id) := by
  have hM := same_mootOwed st m by_
  have hX : Frame j st (clearRejoinedRound { mootOwed st m by_ with s.tasks := putTask (mootOwed st m by_).s.tasks j x }
      x place step) :=
    ((hM.whole.frame j).trans (frame_set _ _ _ (by rw [hM.1]; exact hx))).same (same_clearRejoinedRound _ _ _ _)
  obtain ⟨l, hl, hm⟩ := emit_effect hX.1.2.2.2 e
  exact ⟨hX.same (same_emit _ _), Or.inr ⟨hp, l, hl, _, hm, hk, ht⟩⟩

/-! ## The wait for a verifying (`waitVerifying`) -/


theorem rejoin_frame (st : Stepping) (j : Nat) (c : Bool := false) :
    Frame j st (rejoinAttester st j c) ∧
    (rejoinAttester st j c = st ∨
      (aTaskVerifies st.s.tasks = true ∧ holdable (st.s.tasks.getD j default) = true ∧
        (st.s.tasks.getD j default).wait ≠ WaitVerifying ∧
        rejoinAttester st j c = waitVerifying st j ∧
        (rejoinAttester st j c).s.tasks.getD j default = { st.s.tasks.getD j default with wait := WaitVerifying }) ∨
      (implements (st.s.tasks.getD j default) = false ∧ aTaskVerifies st.s.tasks = false ∧
        (j < st.s.tasks.length → ((rejoinAttester st j c).s.tasks.getD j default).wait = WaitJoin) ∧
        ∃ l, (rejoinAttester st j c).effects = st.effects ++ l ∧
          ∃ f ∈ l, f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id)) := by
  have fromJoin (out : Stepping) (hv : aTaskVerifies st.s.tasks = false)
      (leaf : Frame j st out ∧ (out = st ∨ implements (st.s.tasks.getD j default) = false ∧
        ∃ l, out.effects = st.effects ++ l ∧
          ∃ f ∈ l, f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id))
      (hw : j < st.s.tasks.length → (out.s.tasks.getD j default).wait = WaitJoin) :
      Frame j st out ∧
      (out = st ∨
        (aTaskVerifies st.s.tasks = true ∧ holdable (st.s.tasks.getD j default) = true ∧
          (st.s.tasks.getD j default).wait ≠ WaitVerifying ∧ out = waitVerifying st j ∧
          out.s.tasks.getD j default = { st.s.tasks.getD j default with wait := WaitVerifying }) ∨
        (implements (st.s.tasks.getD j default) = false ∧ aTaskVerifies st.s.tasks = false ∧
          (j < st.s.tasks.length → (out.s.tasks.getD j default).wait = WaitJoin) ∧
          ∃ l, out.effects = st.effects ++ l ∧
            ∃ f ∈ l, f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id)) := by
    obtain ⟨frame, he | ⟨hi, hjoin⟩⟩ := leaf
    · exact ⟨frame, Or.inl he⟩
    · exact ⟨frame, Or.inr (Or.inr ⟨hi, hv, hw, hjoin⟩)⟩
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact ⟨Frame.refl _ _, Or.inl rfl⟩
  split
  · rename_i hv
    refine ⟨waitVerifying_frame st j, ?_⟩
    by_cases hw : (st.s.tasks.getD j default).wait = WaitVerifying
    · exact Or.inl (waitVerifying_of_not_holdable st j (Or.inr hw))
    rcases waitVerifying_cases st j with he | ⟨hp, he⟩
    · exact Or.inl he
    · by_cases hj : j < st.s.tasks.length
      · refine Or.inr (Or.inl ⟨hv, hp, hw, rfl, ?_⟩)
        rw [he]
        exact getD_set_self hj
      · left
        rw [he]
        have hs : putTask st.s.tasks j { st.s.tasks.getD j default with wait := WaitVerifying } =
            st.s.tasks := List.set_eq_of_length_le (Nat.le_of_not_lt hj)
        rw [hs]
  · rename_i hc hv
    have hOwn : ownsWork (st.s.tasks.getD j default) = false := by
      revert hc
      cases ownsWork (st.s.tasks.getD j default) <;> simp
    have hi : implements (st.s.tasks.getD j default) = false := (Bool.or_eq_false_iff.mp
      (show ((st.s.tasks.getD j default).pullRequestWork || implements (st.s.tasks.getD j default)) = false
        from hOwn)).2
    have hf : aTaskVerifies st.s.tasks = false := Bool.eq_false_iff.mpr hv
    refine fromJoin _ hf ?_ ?_
    · refine rejoin_leaf st j _ _ _ _ _ _ ?_ ?_ ?_ hi <;> rfl
    · intro hj
      rw [(same_emit _ _).1, (same_clearRejoinedRound _ _ _ _).1]
      dsimp only
      simp only [putTask, mootOwed_tasks, getD_set_self hj]

/-- A frame preserves the verifier unless it replaces that task. The finish can only replace passed tasks. -/
theorem verifies_frame {x y : Stepping} {n : Nat} (hF : Frame n x y) (hv : aTaskVerifies x.s.tasks = true)
    (hn : (x.s.tasks.getD n default).state = TaskVerifying → (y.s.tasks.getD n default).state = TaskVerifying) :
    aTaskVerifies y.s.tasks = true := by
  unfold aTaskVerifies at hv ⊢
  obtain ⟨t, ht, htv⟩ := List.any_eq_true.mp hv
  change (t.state == TaskVerifying) = true at htv
  obtain ⟨m, hm, rfl⟩ := List.getElem_of_mem ht
  have hm' : m < y.s.tasks.length := by rw [hF.1.length]; exact hm
  have hmv : (x.s.tasks.getD m default).state = TaskVerifying := by
    simpa only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hm, Option.getD_some] using (beq_iff_eq.mp htv)
  have hyv : (y.s.tasks.getD m default).state = TaskVerifying := by
    by_cases h : m = n
    · subst m
      exact hn hmv
    · rcases hF.2 m h with e | ⟨hp, -⟩
      · rw [e]; exact hmv
      · rw [hmv] at hp; exact absurd hp (by decide)
  apply List.any_eq_true.mpr
  refine ⟨y.s.tasks[m], List.getElem_mem hm', ?_⟩
  apply beq_iff_eq.mpr
  simpa only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hm', Option.getD_some] using hyv

/-! ## The settle's loop -/

/-- The settle retries a passed pull request's own attester, or retries before the merge gate
would otherwise advance a running task out of its attestation wait. -/
def OwnRetryOrigin (t : Task) : Prop :=
  t.pullRequestWork = true ∧ (t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation)

/-- The exact own-PR retry of one pass, before later tasks of that pass run. Those tasks may add
effects and finish the retry's task, but cannot otherwise change that task at its distinct index. -/
def Retried (st : Stepping) (m : List Effect) (j : Nat) (out : Task) : Prop :=
  OwnRetryOrigin (st.s.tasks.getD j default) ∧
    ∃ before : Stepping,
      Keep st before ∧ DoneOrSame (st.s.tasks.getD j default) (before.s.tasks.getD j default) ∧
      (retryPullRequestAttester before j).1 = true ∧
      (∃ suffix, st.effects ++ m = (retryPullRequestAttester before j).2.effects ++ suffix) ∧
      DoneOrSame ((retryPullRequestAttester before j).2.s.tasks.getD j default) out

theorem Retried.done {st : Stepping} {m : List Effect} {j : Nat} {u v : Task}
    (h : Retried st m j u) (hd : DoneOrSame u v) (l : List Effect) : Retried st (m ++ l) j v := by
  obtain ⟨hp, before, hk, hsame, hr, ⟨suffix, he⟩, htask⟩ := h
  exact ⟨hp, before, hk, hsame, hr, ⟨suffix ++ l, by rw [← List.append_assoc, he, List.append_assoc]⟩,
    htask.trans hd⟩

/-- What one pass of the settle may have done by `x` to task `j` of `st0`, with `m` the effects it emitted: nothing,
made it done from passed, or, where the task waited for its attestation or implements nothing, held it waiting for
attestation (not passed, so no later pass makes it done), or ended its step or asked it to rejoin; or, passed or waiting
for its attestation (`holdable`), set it waiting for a verifying (`waitVerifying`: nothing re-attests while a task
verifies). -/
def Moved (st0 x : Stepping) (m : List Effect) (j : Nat) : Prop :=
  x.s.tasks.getD j default = st0.s.tasks.getD j default ∨
  (st0.s.tasks.getD j default).state = TaskPassed ∧
    x.s.tasks.getD j default = { st0.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
  (((st0.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st0.s.tasks.getD j default) = false) ∧
   (((x.s.tasks.getD j default).wait = WaitAttestation ∧ (x.s.tasks.getD j default).state ≠ TaskPassed) ∨
    ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st0.s.tasks.getD j default).id) ∨
             (f.kind = EffectJoin ∧ f.join.task = (st0.s.tasks.getD j default).id))) ∨
  (holdable (st0.s.tasks.getD j default) = true ∧ aTaskVerifies x.s.tasks = true ∧
    (st0.s.tasks.getD j default).wait ≠ WaitVerifying ∧
    x.s.tasks.getD j default = { st0.s.tasks.getD j default with wait := WaitVerifying }) ∨
  Retried st0 m j (x.s.tasks.getD j default)

theorem verifyWait_done (t : Task) :
    ({ { t with wait := WaitVerifying } with state := TaskDone, wait := "" } : Task) =
      { t with state := TaskDone, wait := "" } := by
  cases t; rfl

theorem holdable_done (t : Task) : holdable { t with state := TaskDone, wait := "" } = false := by
  simp [holdable, TaskDone, TaskPassed, TaskRunning]

theorem Moved.done {st0 x y : Stepping} {m : List Effect} {j : Nat} (h : Moved st0 x m j)
    (hd : DoneOrSame (x.s.tasks.getD j default) (y.s.tasks.getD j default))
    (hv : aTaskVerifies x.s.tasks = true → aTaskVerifies y.s.tasks = true) (l : List Effect) :
    Moved st0 y (m ++ l) j := by
  rcases hd with hd | ⟨hp, hd⟩
  · unfold Moved
    rw [hd]
    rcases h with h | h | ⟨hpre, h⟩ | h | h
    · exact Or.inl h
    · exact Or.inr (Or.inl h)
    · refine Or.inr (Or.inr (Or.inl ⟨hpre, ?_⟩))
      rcases h with h | ⟨f, hf, h⟩
      · exact Or.inl h
      · exact Or.inr ⟨f, List.mem_append_left _ hf, h⟩
    · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨h.1, hv h.2.1, h.2.2⟩)))
    · exact Or.inr (Or.inr (Or.inr (Or.inr (h.done (DoneOrSame.refl _) l))))
  · rcases h with h | h | ⟨hpre, h⟩ | ⟨-, -, -, h⟩ | h
    · rw [h] at hp hd
      exact Or.inr (Or.inl ⟨hp, hd⟩)
    · rw [h.2] at hp
      exact absurd hp done_ne_passed
    · refine Or.inr (Or.inr (Or.inl ⟨hpre, ?_⟩))
      rcases h with h | ⟨f, hf, h⟩
      · exact absurd hp h.2
      · exact Or.inr ⟨f, List.mem_append_left _ hf, h⟩
    · rw [h] at hp hd
      rw [verifyWait_done] at hd
      exact Or.inr (Or.inl ⟨hp, hd⟩)
    · exact Or.inr (Or.inr (Or.inr (Or.inr (h.done (Or.inr ⟨hp, hd⟩) l))))

/-- `x` keeps `st0`'s keys, `movedAt` and ids, only adds effects, and moved each task as `Moved` says. -/
def Settled (st0 x : Stepping) : Prop :=
  x.s.applied = st0.s.applied ∧ x.s.movedAt = st0.s.movedAt ∧ x.s.tasks.map (·.id) = st0.s.tasks.map (·.id) ∧
    ∃ m, x.effects = st0.effects ++ m ∧ ∀ j, Moved st0 x m j

/-- The loop's invariant after `n` passes over the tasks `S` `finishAttested` left: settled so far, and each task
from place `n` on still `S`'s or made done. -/
def Inv (st0 : Stepping) (S : List Task) (n : Nat) (x : Stepping) : Prop :=
  Settled st0 x ∧ ∀ k, n ≤ k → DoneOrSame (S.getD k default) (x.s.tasks.getD k default)

theorem Inv.skip {st0 x : Stepping} {S : List Task} {n : Nat} (h : Inv st0 S n x) : Inv st0 S (n + 1) x :=
  ⟨h.1, fun k hk => h.2 k (by omega)⟩

theorem Inv.step {st0 x y : Stepping} {S : List Task} {n : Nat} (h : Inv st0 S n x) (hF : Frame n x y)
    (hv : aTaskVerifies x.s.tasks = true → aTaskVerifies y.s.tasks = true)
    (hn : ∀ m l, x.effects = st0.effects ++ m → y.effects = x.effects ++ l →
      Moved st0 x m n → Moved st0 y (m ++ l) n) :
    Inv st0 S (n + 1) y := by
  obtain ⟨⟨ha, hmv, hid, m, hm, hM⟩, hpos⟩ := h
  obtain ⟨⟨ya, ym, yid, l, hl⟩, hrest⟩ := hF
  refine ⟨⟨ya.trans ha, ym.trans hmv, yid.trans hid, m ++ l, by rw [hl, hm, List.append_assoc], fun j => ?_⟩,
    fun k hk => (hpos k (by omega)).trans (hrest k (by omega))⟩
  by_cases hj : j = n
  · subst hj
    exact hn m l hm hl (hM j)
  · exact (hM j).done (hrest j hj) hv l

theorem rejoin_step {st0 x : Stepping} {S : List Task} {n : Nat} {c : Bool} (h : Inv st0 S n x)
    (hS : ∀ k, DoneOrSame (st0.s.tasks.getD k default) (S.getD k default)) :
    Inv st0 S (n + 1) (rejoinAttester x n c) := by
  obtain ⟨hF, hr⟩ := rejoin_frame x n c
  have hv : aTaskVerifies x.s.tasks = true → aTaskVerifies (rejoinAttester x n c).s.tasks = true := by
    intro hv
    rcases hr with he | ⟨-, -, -, -, he⟩ | ⟨-, hf, -⟩
    · rw [he]; exact hv
    · exact verifies_frame hF hv (fun h => by rw [he]; exact h)
    · exact absurd (hf.symm.trans hv) Bool.false_ne_true
  refine h.step hF hv fun m l _ hl hM => ?_
  rcases hr with hr | ⟨hvx, hp, hw, -, e⟩ | ⟨hi, -, -, l', hl', f, hf, hk, ht⟩
  · rw [hr] at hl ⊢
    exact hM.done (DoneOrSame.refl _) id l
  · have hx0 : DoneOrSame (st0.s.tasks.getD n default) (x.s.tasks.getD n default) :=
      (hS n).trans (h.2 n (Nat.le_refl n))
    rcases hx0 with h0 | ⟨-, h0⟩
    · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨by rwa [h0] at hp, hv hvx, by rwa [h0] at hw, by rw [e, h0]⟩)))
    · rw [h0] at hp
      revert hp
      simp [holdable, TaskDone, TaskPassed, TaskRunning]
  · rw [hl'] at hl
    have hll := List.append_cancel_left hl
    subst hll
    have hid : (x.s.tasks.getD n default).id = (st0.s.tasks.getD n default).id := getD_id h.1.2.2.1 n
    refine Or.inr (Or.inr (Or.inl ⟨?_, Or.inr ⟨f, List.mem_append_right _ hf, Or.inr ⟨hk, ht.trans hid⟩⟩⟩))
    rcases (hS n).trans (h.2 n (Nat.le_refl n)) with h0 | ⟨-, h0⟩
    · rw [h0] at hi
      exact Or.inr hi
    · rw [h0] at hi
      exact Or.inr hi

theorem move_step {st0 x : Stepping} {S : List Task} {n : Nat} (h : Inv st0 S n x)
    (hS : ∀ k, DoneOrSame (st0.s.tasks.getD k default) (S.getD k default))
    (hn : n < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hRetry : (passRetryAt x n).1 = false)
    (hr : (S.getD n default).state = TaskRunning) (hw : (S.getD n default).wait = WaitAttestation)
    (c : Handoff) (e : Notice) (w : StepRecord) (hwt : w.task = (S.getD n default).id) :
    Inv st0 S (n + 1) (moveOn x n c e w) := by
  obtain ⟨hF, hm⟩ := moveOn_frame x n c e w hn hN hRetry
  have hT : S.getD n default = st0.s.tasks.getD n default := by
    rcases hS n with h0 | ⟨-, h0⟩
    · exact h0
    · rw [h0] at hw
      have hne : ("" : String) ≠ WaitAttestation := by decide
      exact absurd hw hne
  have hpre : (st0.s.tasks.getD n default).wait = WaitAttestation := by rw [← hT]; exact hw
  have hx : x.s.tasks.getD n default = S.getD n default :=
    (h.2 n (Nat.le_refl n)).of_ne (by rw [hr]; exact running_ne_passed)
  have hv : aTaskVerifies x.s.tasks = true → aTaskVerifies (moveOn x n c e w).s.tasks = true :=
    fun h => verifies_frame hF h fun hnv => by rw [hx, hr] at hnv; exact absurd hnv (by decide)
  refine h.step hF hv fun m l _ hl _ => Or.inr (Or.inr (Or.inl ⟨Or.inl hpre, ?_⟩))
  rcases hm with ⟨hw', hs⟩ | ⟨l', hl', f, hf, hk, ht⟩
  · exact Or.inl ⟨hw', hs (by rw [hx, hr]; exact running_ne_passed)⟩
  · rw [hl'] at hl
    have hll := List.append_cancel_left hl
    subst hll
    exact Or.inr ⟨f, List.mem_append_right _ hf, Or.inl ⟨hk, by rw [ht, hwt, hT]⟩⟩

theorem waitAttestation_states (st : Stepping) (j : Nat) :
    (waitAttestation st j).s.tasks.map (·.state) = st.s.tasks.map (·.state) := by
  unfold waitAttestation
  dsimp only
  split
  · rw [forgetRunningAgent_tasks, mootOwed_tasks, putTask, List.map_set]
    conv => rhs; rw [← set_getD_self st.s.tasks j, List.map_set]
  · rfl

theorem retryPullRequestAttester_verifies (st : Stepping) (j : Nat) (hv : aTaskVerifies st.s.tasks = true) :
    aTaskVerifies (retryPullRequestAttester st j).2.s.tasks = true := by
  have hb : aTaskVerifies (ownRetryBase st j).s.tasks = true := by
    unfold ownRetryBase
    split
    · exact hv
    · rwa [aTaskVerifies_states, waitAttestation_states, ← aTaskVerifies_states]
  rw [retryPullRequestAttester_eq]
  dsimp only
  split
  · exact hv
  · split
    · rw [(same_readForward _ _ _).1]
      exact hb
    · simp only [hb, ↓reduceIte, waitVerifying_aTaskVerifies]

theorem retryPullRequestAttester_declined {st : Stepping} {j : Nat}
    (h : (retryPullRequestAttester st j).1 = false) : (retryPullRequestAttester st j).2 = st := by
  rw [retryPullRequestAttester_eq] at h ⊢
  dsimp only at h ⊢
  by_cases hz : (ownAttesterRetryPlace st.s (st.s.tasks.getD j default) == 0) = true
  · simp only [hz, ↓reduceIte]
  · rw [if_neg hz] at h
    have bad : true = false := by
      split at h
      · exact h
      · by_cases hv : aTaskVerifies (ownRetryBase st j).s.tasks = true
        · rwa [if_pos hv] at h
        · rwa [if_neg hv] at h
    exact Bool.noConfusion bad

private theorem retry_step_of_origin {st0 x : Stepping} {S : List Task} {n : Nat} (h : Inv st0 S n x)
    (hS : ∀ k, DoneOrSame (st0.s.tasks.getD k default) (S.getD k default))
    (hn : n < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hp : OwnRetryOrigin (st0.s.tasks.getD n default)) :
    Inv st0 S (n + 1) (retryPullRequestAttester x n).2 := by
  cases hr : (retryPullRequestAttester x n).1
  · rw [retryPullRequestAttester_declined hr]
    exact h.skip
  · refine h.step (frame_retryPullRequestAttester x n hn hN) (retryPullRequestAttester_verifies x n)
      fun m l hm hl _ => ?_
    have hk : Keep st0 x := ⟨h.1.1, h.1.2.1, h.1.2.2.1, m, hm⟩
    have ht := (hS n).trans (h.2 n (Nat.le_refl n))
    refine Or.inr (Or.inr (Or.inr (Or.inr ⟨hp, x, hk, ht, hr, ⟨[], ?_⟩, DoneOrSame.refl _⟩)))
    rw [← List.append_assoc, ← hm, ← hl, List.append_nil]

theorem retry_step {st0 x : Stepping} {S : List Task} {n : Nat} (h : Inv st0 S n x)
    (hS : ∀ k, DoneOrSame (st0.s.tasks.getD k default) (S.getD k default))
    (hn : n < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hpr : (S.getD n default).pullRequestWork = true) (hp : (S.getD n default).state = TaskPassed) :
    Inv st0 S (n + 1) (retryPullRequestAttester x n).2 := by
  have hT : S.getD n default = st0.s.tasks.getD n default := by
    rcases hS n with hT | ⟨-, hT⟩
    · exact hT
    · rw [hT] at hp
      exact absurd hp done_ne_passed
  exact retry_step_of_origin h hS hn hN ⟨by simpa only [hT] using hpr, Or.inl (by simpa only [hT] using hp)⟩

theorem move_step_retry {st0 x : Stepping} {S : List Task} {n : Nat} (h : Inv st0 S n x)
    (hS : ∀ k, DoneOrSame (st0.s.tasks.getD k default) (S.getD k default))
    (hn : n < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hRetry : (passRetryAt x n).1 = true)
    (hr : (S.getD n default).state = TaskRunning) (hw : (S.getD n default).wait = WaitAttestation)
    (c : Handoff) (e : Notice) (w : StepRecord) :
    Inv st0 S (n + 1) (moveOn x n c e w) := by
  have hT : S.getD n default = st0.s.tasks.getD n default := by
    rcases hS n with hT | ⟨-, hT⟩
    · exact hT
    · rw [hT] at hw
      exact absurd hw (by decide : ("" : String) ≠ WaitAttestation)
  have hx : x.s.tasks.getD n default = S.getD n default :=
    (h.2 n (Nat.le_refl n)).of_ne (by rw [hr]; exact running_ne_passed)
  have hpr : (x.s.tasks.getD n default).pullRequestWork = true := by
    have hR := hRetry
    unfold passRetryAt passRetry at hR
    split at hR
    · split at hR
      · rename_i hp
        rw [passRecorded_pullRequestWork] at hp
        exact hp
      · cases hR
    · cases hR
  rw [moveOn_retry_eq hRetry, hx, hw]
  simp only [beq_self_eq_true, ↓reduceIte]
  exact retry_step_of_origin h hS hn hN
    ⟨by rwa [hx, hT] at hpr, Or.inr ⟨by rwa [hT] at hr, by rwa [hT] at hw⟩⟩

theorem guard_bools {s w : String} {c d : Bool}
    (h : ¬ (s != TaskRunning || w != WaitAttestation || c || d) = true) : s = TaskRunning ∧ w = WaitAttestation := by
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at h
  exact ⟨h.1.1.1, h.1.1.2⟩

theorem endingOf_task (s : State) (t : Task) (p : Phase) (row : Row) (entry : Run) :
    (endingOf s t p row entry).2.task = t.id := by
  unfold endingOf
  dsimp only [Id.run, pure, bind]
  split <;> rfl

/-- One pass of the settle meets `Settled`. -/
theorem settled_pass (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    Settled st (settlePass st) := by
  unfold settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact ⟨rfl, rfl, rfl, [], by simp, fun _ => Or.inl rfl⟩
  · have hW := whole_finishAttested st
    have h0 : Inv st (finishAttested st).s.tasks 0 (finishAttested st) := by
      obtain ⟨⟨ha, hm, hid, l, hl⟩, hd⟩ := hW
      refine ⟨⟨ha, hm, hid, l, hl, fun j => ?_⟩, fun k _ => DoneOrSame.refl _⟩
      rcases hd j with h | ⟨hp, h⟩
      · exact Or.inl h
      · exact Or.inr (Or.inl ⟨hp, h⟩)
    refine (forIn_pos (P := fun n x => Inv st (finishAttested st).s.tasks n x) _ _ _ h0 ?_).1
    intro n hn x hx
    have hids : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := hW.1.2.2.1
    have hxl : n < x.s.tasks.length := by
      rw [length_of_ids hx.1.2.2.1, ← length_of_ids hids]; exact hn
    have hxN : (x.s.tasks.map (·.id)).Nodup := by rw [hx.1.2.2.1]; exact hN
    have hti : taskIndex x.s.tasks ((finishAttested st).s.tasks.getD n default).id = (n, true) := by
      rw [← getD_id (hx.1.2.2.1.trans hids.symm) n]
      exact taskIndex_nodup hxN hxl
    try dsimp only
    rw [hti]
    try dsimp only
    have hS := hW.2
    have hMove (c : Handoff) (e : Notice) (w : StepRecord)
        (hwt : w.task = ((finishAttested st).s.tasks.getD n default).id)
        (hr : ((finishAttested st).s.tasks.getD n default).state = TaskRunning)
        (hw : ((finishAttested st).s.tasks.getD n default).wait = WaitAttestation) :
        Inv st (finishAttested st).s.tasks (n + 1) (moveOn x n c e w) := by
      cases hRetry : (passRetryAt x n).1
      · exact move_step hx hS hxl hxN hRetry hr hw c e w hwt
      · exact move_step_retry hx hS hxl hxN hRetry hr hw c e w
    repeat' split
    all_goals refine ⟨_, rfl, ?_⟩
    all_goals first
      | with_reducible exact hx.skip
      | with_reducible exact rejoin_step hx hS
      | (with_reducible apply retry_step hx hS hxl hxN
         · assumption
         · exact beq_iff_eq.mp (by assumption))
      | (have hRun : ((finishAttested st).s.tasks.getD n default).state = TaskRunning ∧
              ((finishAttested st).s.tasks.getD n default).wait = WaitAttestation := guard_bools (by assumption)
         with_reducible exact hMove _ _ _ (endingOf_task _ _ _ _ _) hRun.1 hRun.2)

theorem pass_idle (st : Stepping) (h : st.s.attests = false ∨ st.s.lingers = true) : settlePass st = st := by
  unfold settlePass
  rcases h with h | h <;> simp [h]

/-- The task at the start of pass `k` is either the original task, or the result of an ordinary attestation wait.
That pass has a verifier and writes only the wait on this task. Later passes leave that task value in the output. -/
def HoldBy (a : Stepping) (j n : Nat) (out : Task) : Prop :=
  ∃ k, k < n ∧
    let before := SettleRepeat.passes k a
    let t := before.s.tasks.getD j default
    (t = a.s.tasks.getD j default ∨
      (((a.s.tasks.getD j default).wait = WaitAttestation ∨ implements (a.s.tasks.getD j default) = false) ∧
        t.wait = WaitAttestation ∧ t.state ≠ TaskPassed)) ∧
    holdable t = true ∧ t.wait ≠ WaitVerifying ∧ aTaskVerifies (settlePass before).s.tasks = true ∧
    (settlePass before).s.tasks.getD j default = { t with wait := WaitVerifying } ∧
    out = { t with wait := WaitVerifying }

/-- The verifying hold belongs to an actual pass of the repeated settle, not just to a task with the right wait. -/
def RepeatedHold (a : Stepping) (out : List Task) (j : Nat) : Prop :=
  ∃ n, (SettleRepeat.passes n a).s.tasks = out ∧ HoldBy a j n (out.getD j default)

theorem RepeatedHold.wait_eq {a : Stepping} {out : List Task} {j : Nat} (h : RepeatedHold a out j) :
    (out.getD j default).wait = WaitVerifying := by
  obtain ⟨n, -, k, -, -, -, -, -, -, e⟩ := h
  rw [e]

theorem RepeatedHold.eq_of_not_ordinary {a : Stepping} {out : List Task} {j : Nat}
    (h : RepeatedHold a out j)
    (hn : ¬ ((a.s.tasks.getD j default).wait = WaitAttestation ∨ implements (a.s.tasks.getD j default) = false)) :
    out.getD j default = { a.s.tasks.getD j default with wait := WaitVerifying } := by
  obtain ⟨n, -, k, -, hp | ⟨hp, -⟩, -, -, -, -, e⟩ := h
  · rw [e, hp]
  · exact absurd hp hn

/-- One of the actual passes already took an own-PR retry at this index. -/
def RetryBy (st : Stepping) (j n : Nat) : Prop :=
  ∃ k, k < n ∧
    let before := SettleRepeat.passes k st
    let after := settlePass before
    ∃ m, after.effects = before.effects ++ m ∧ Retried before m j (after.s.tasks.getD j default)

/-- The output is from a prefix of the repeated settle that includes the witnessed retry. -/
def RepeatedRetry (st : Stepping) (out : List Task) (j : Nat) : Prop :=
  ∃ n, (SettleRepeat.passes n st).s.tasks = out ∧ RetryBy st j n

/-- The ordinary movement alternatives, a verifying hold, or an own-PR retry from among the first `n` passes. -/
def MovedR (st0 x : Stepping) (m : List Effect) (j n : Nat) : Prop :=
  x.s.tasks.getD j default = st0.s.tasks.getD j default ∨
  (st0.s.tasks.getD j default).state = TaskPassed ∧
    x.s.tasks.getD j default = { st0.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
  (((st0.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st0.s.tasks.getD j default) = false) ∧
   (((x.s.tasks.getD j default).wait = WaitAttestation ∧ (x.s.tasks.getD j default).state ≠ TaskPassed) ∨
    ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st0.s.tasks.getD j default).id) ∨
             (f.kind = EffectJoin ∧ f.join.task = (st0.s.tasks.getD j default).id))) ∨
  HoldBy st0 j n (x.s.tasks.getD j default) ∨ RetryBy st0 j n

private theorem HoldBy.next {a : Stepping} {j n : Nat} {u v : Task}
    (h : HoldBy a j n u) (he : v = u) : HoldBy a j (n + 1) v := by
  obtain ⟨k, hk, h⟩ := h
  rw [he]
  exact ⟨k, by omega, h⟩

/-- Extend the frame by one real pass. A new hold uses the current pass input; an unchanged hold keeps the earlier
witness. -/
private theorem MovedR.step {a b : Stepping} {m l : List Effect} {j n : Nat}
    (h1 : MovedR a b m j n) (h2 : Moved b (settlePass b) l j)
    (hb : SettleRepeat.passes n a = b) (hl : (settlePass b).effects = b.effects ++ l)
    (hid : (b.s.tasks.getD j default).id = (a.s.tasks.getD j default).id) :
    MovedR a (settlePass b) (m ++ l) j (n + 1) := by
  by_cases hretry : RetryBy a j n
  · obtain ⟨k, hk, htrace⟩ := hretry
    exact Or.inr (Or.inr (Or.inr (Or.inr ⟨k, by omega, htrace⟩)))
  have hold (hp : ((b.s.tasks.getD j default).wait = WaitAttestation ∨
      implements (b.s.tasks.getD j default) = false)) :
      (a.s.tasks.getD j default).wait = WaitAttestation ∨ implements (a.s.tasks.getD j default) = false := by
    rcases h1 with he | ⟨-, he⟩ | ⟨hpre, -⟩ | ⟨k, -, hpre, -, -, -, -, he⟩ | h
    · rwa [he] at hp
    · rw [he] at hp
      rcases hp with hw | hi
      · exact absurd hw (by decide : ("" : String) ≠ WaitAttestation)
      · exact Or.inr hi
    · exact hpre
    · rcases hpre with hsame | ⟨hpre, -⟩
      · rw [he, hsame] at hp
        rcases hp with hw | hi
        · exact absurd hw (by decide : WaitVerifying ≠ WaitAttestation)
        · exact Or.inr hi
      · exact hpre
    · exact absurd h hretry
  rcases h2 with he | ⟨hp, he⟩ | ⟨hpre, hw | ⟨f, hf, hkind⟩⟩ | ⟨hh, hv, hnw, he⟩ | h
  · rcases h1 with h | ⟨hp, h⟩ | ⟨hpre, hw | ⟨f, hf, hkind⟩⟩ | h | h
    · exact Or.inl (he.trans h)
    · exact Or.inr (Or.inl ⟨hp, he.trans h⟩)
    · exact Or.inr (Or.inr (Or.inl ⟨hpre, Or.inl (by rwa [he])⟩))
    · exact Or.inr (Or.inr (Or.inl ⟨hpre, Or.inr ⟨f, List.mem_append_left _ hf, hkind⟩⟩))
    · exact Or.inr (Or.inr (Or.inr (Or.inl (h.next he))))
    · exact absurd h hretry
  · rcases h1 with h | ⟨-, h⟩ | ⟨hpre, hw | ⟨f, hf, hkind⟩⟩ | ⟨k, -, hpre, -, -, -, -, h⟩ | h
    · rw [h] at hp he
      exact Or.inr (Or.inl ⟨hp, he⟩)
    · rw [h] at hp
      exact absurd hp done_ne_passed
    · exact absurd hp hw.2
    · exact Or.inr (Or.inr (Or.inl ⟨hpre, Or.inr ⟨f, List.mem_append_left _ hf, hkind⟩⟩))
    · rw [h] at hp he
      rcases hpre with hsame | ⟨-, -, hnp⟩
      · rw [hsame] at hp he
        rw [verifyWait_done] at he
        exact Or.inr (Or.inl ⟨hp, he⟩)
      · exact absurd hp hnp
    · exact absurd h hretry
  · exact Or.inr (Or.inr (Or.inl ⟨hold hpre, Or.inl hw⟩))
  · refine Or.inr (Or.inr (Or.inl ⟨hold hpre, Or.inr ⟨f, List.mem_append_right _ hf, ?_⟩⟩))
    rwa [← hid]
  · have newHold (hpre : b.s.tasks.getD j default = a.s.tasks.getD j default ∨
        (((a.s.tasks.getD j default).wait = WaitAttestation ∨ implements (a.s.tasks.getD j default) = false) ∧
          (b.s.tasks.getD j default).wait = WaitAttestation ∧ (b.s.tasks.getD j default).state ≠ TaskPassed)) :
        HoldBy a j (n + 1) ((settlePass b).s.tasks.getD j default) := by
      refine ⟨n, Nat.lt_succ_self n, ?_⟩
      dsimp only
      rw [hb]
      exact ⟨hpre, hh, hnw, hv, he, he⟩
    rcases h1 with h | ⟨-, h⟩ | ⟨hpre, hw | ⟨f, hf, hkind⟩⟩ | h | h
    · exact Or.inr (Or.inr (Or.inr (Or.inl (newHold (Or.inl h)))))
    · rw [h, holdable_done] at hh
      exact absurd hh Bool.false_ne_true
    · exact Or.inr (Or.inr (Or.inr (Or.inl (newHold (Or.inr ⟨hpre, hw⟩)))))
    · exact Or.inr (Or.inr (Or.inl ⟨hpre, Or.inr ⟨f, List.mem_append_left _ hf, hkind⟩⟩))
    · obtain ⟨k, -, -, -, -, -, -, h⟩ := h
      exact absurd (congrArg Task.wait h) hnw
    · exact absurd h hretry
  · refine Or.inr (Or.inr (Or.inr (Or.inr ⟨n, Nat.lt_succ_self n, ?_⟩)))
    dsimp only
    rw [hb]
    exact ⟨l, hl, h⟩

/-- `x` keeps `st0`'s keys, `movedAt` and ids, only adds effects, and moved each task as `MovedR` says. -/
def SettledR (st0 x : Stepping) : Prop :=
  x.s.applied = st0.s.applied ∧ x.s.movedAt = st0.s.movedAt ∧ x.s.tasks.map (·.id) = st0.s.tasks.map (·.id) ∧
    ∃ m, x.effects = st0.effects ++ m ∧
      ∃ n, SettleRepeat.passes n st0 = x ∧ ∀ j, MovedR st0 x m j n

private theorem settled_passes (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    ∀ n, let x := SettleRepeat.passes n st
      x.s.applied = st.s.applied ∧ x.s.movedAt = st.s.movedAt ∧ x.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
        ∃ m, x.effects = st.effects ++ m ∧ ∀ j, MovedR st x m j n
  | 0 => ⟨rfl, rfl, rfl, [], by simp [SettleRepeat.passes], fun _ => Or.inl rfl⟩
  | n + 1 => by
    dsimp only
    rw [SettleRepeat.passes_succ']
    let x := SettleRepeat.passes n st
    obtain ⟨ha, hmv, hid, m, hm, hM⟩ := settled_passes st hN n
    have hxN : (x.s.tasks.map (·.id)).Nodup := by rw [hid]; exact hN
    obtain ⟨ha', hmv', hid', l, hl, hM'⟩ := settled_pass x hxN
    exact ⟨ha'.trans ha, hmv'.trans hmv, hid'.trans hid, m ++ l, by rw [hl, hm, List.append_assoc],
      fun j => (hM j).step (hM' j) rfl hl (getD_id hid j)⟩

private theorem passes_add (a : Stepping) (n k : Nat) :
    SettleRepeat.passes (n + k) a = SettleRepeat.passes k (SettleRepeat.passes n a) := by
  induction n generalizing a with
  | zero => simp [SettleRepeat.passes]
  | succ n ih => simpa only [Nat.succ_add, SettleRepeat.passes] using ih (settlePass a)

/-- The settle runs a finite prefix of actual passes. The per-pass frame induction records which pass wrote a hold. -/
theorem settled_settle (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    SettledR st (settleAttestations st) := by
  obtain ⟨n, hn⟩ := SettleRepeat.settle_rel (fun _ => True) (fun _ _ => True.intro)
    (fun a b => ∃ n, SettleRepeat.passes n a = b)
    (fun _ => ⟨0, rfl⟩)
    (fun a b c ⟨n, hb⟩ ⟨k, hc⟩ => ⟨n + k, by rw [passes_add, hb, hc]⟩)
    (fun _ _ => ⟨1, rfl⟩) st True.intro
  rw [← hn]
  obtain ⟨ha, hmv, hid, m, hm, hM⟩ := settled_passes st hN n
  exact ⟨ha, hmv, hid, m, hm, n, rfl, hM⟩

theorem settle_idle (st : Stepping) (h : st.s.attests = false ∨ st.s.lingers = true) : settleAttestations st = st :=
  SettleRepeat.settle_of_pass_eq (pass_idle st h)

theorem Moved.stated {st0 x : Stepping} {m : List Effect} {j : Nat} (h : Moved st0 x m j) :
    x.s.tasks.getD j default = st0.s.tasks.getD j default ∨
    x.s.tasks.getD j default = { st0.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
    (((st0.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st0.s.tasks.getD j default) = false) ∧
     ((x.s.tasks.getD j default).wait = WaitAttestation ∨
      ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st0.s.tasks.getD j default).id) ∨
               (f.kind = EffectJoin ∧ f.join.task = (st0.s.tasks.getD j default).id))) ∨
    (holdable (st0.s.tasks.getD j default) = true ∧ aTaskVerifies x.s.tasks = true ∧
      (st0.s.tasks.getD j default).wait ≠ WaitVerifying ∧
      x.s.tasks.getD j default = { st0.s.tasks.getD j default with wait := WaitVerifying }) ∨
    Retried st0 m j (x.s.tasks.getD j default) := by
  rcases h with h | h | ⟨hp, ⟨hw, -⟩ | hf⟩ | h | h
  · exact Or.inl h
  · exact Or.inr (Or.inl h.2)
  · exact Or.inr (Or.inr (Or.inl ⟨hp, Or.inl hw⟩))
  · exact Or.inr (Or.inr (Or.inl ⟨hp, Or.inr hf⟩))
  · exact Or.inr (Or.inr (Or.inr (Or.inl h)))
  · exact Or.inr (Or.inr (Or.inr (Or.inr h)))

theorem MovedR.stated {st0 x : Stepping} {m : List Effect} {j n : Nat}
    (h : MovedR st0 x m j n) (hx : SettleRepeat.passes n st0 = x) :
    x.s.tasks.getD j default = st0.s.tasks.getD j default ∨
    x.s.tasks.getD j default = { st0.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
    (((st0.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st0.s.tasks.getD j default) = false) ∧
     ((x.s.tasks.getD j default).wait = WaitAttestation ∨
      ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st0.s.tasks.getD j default).id) ∨
               (f.kind = EffectJoin ∧ f.join.task = (st0.s.tasks.getD j default).id))) ∨
    RepeatedHold st0 x.s.tasks j ∨ RepeatedRetry st0 x.s.tasks j := by
  rcases h with h | h | ⟨hp, ⟨hw, -⟩ | hf⟩ | h | h
  · exact Or.inl h
  · exact Or.inr (Or.inl h.2)
  · exact Or.inr (Or.inr (Or.inl ⟨hp, Or.inl hw⟩))
  · exact Or.inr (Or.inr (Or.inl ⟨hp, Or.inr hf⟩))
  · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨n, congrArg (fun st => st.s.tasks) hx, h⟩)))
  · exact Or.inr (Or.inr (Or.inr (Or.inr ⟨n, congrArg (fun st => st.s.tasks) hx, h⟩)))

def dupStep : LineStep := { (default : LineStep) with phase := Implementing, role := Implementer, implements := true }

def dupTask : Task := { (default : Task) with id := "x", line := [dupStep], «at» := 1, state := TaskRunning }

/-- Two running tasks of id `x` on an attesting plan: the first waits for nothing, the second for its attestation,
its implementer row at place 1 completed, so its work stands (doc.go:653). -/
def dupCase : Stepping :=
  { s := { (default : State) with
      attests := true, tasks := [dupTask, { dupTask with wait := WaitAttestation }],
      rows := [{ (default : Row) with task := "x", place := 1, role := Implementer, completed := 1 }] },
    effects := [], «at» := 0 }

/-- `dupCase`'s second task alone. -/
def soloCase : Stepping :=
  { dupCase with s.tasks := [{ dupTask with wait := WaitAttestation }] }

/-- A rejected attester whose rejoin is held only when the other task verifies. -/
private def rejoinHoldCase (other : TaskState) : Stepping :=
  let review : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, attests := true }
  let attester := { dupTask with line := [review], wait := WaitAttestation }
  let otherTask : Task := { (default : Task) with id := "other", state := other }
  let row : Row := { (default : Row) with task := "x", place := 1, role := Reviewer, completed := 1, verdict := VerdictFail }
  { dupCase with s.tasks := [attester, otherTask], s.rows := [row] }

/-- The repeating settle witnesses the exact hold on the first pass. -/
example : RepeatedHold (rejoinHoldCase TaskVerifying) (settleAttestations (rejoinHoldCase TaskVerifying)).s.tasks 0 := by
  refine ⟨2, by decide +kernel, 0, by decide, Or.inl rfl, ?_⟩
  decide +kernel

/-- With no verifier the same rejoin emits a join and waits for it, rather than writing a verifying wait. -/
example :
    let out := settleAttestations (rejoinHoldCase TaskDone)
    (out.s.tasks.getD 0 default).wait = WaitJoin ∧
      out.effects.any (fun e => e.kind == EffectJoin && e.join.task == "x") = true := by
  decide +kernel

private def passedOwnRetryCase : Stepping :=
  let X := retryBeforeMergeCase
  { X with s.tasks := [{ X.s.tasks.getD 0 default with state := TaskPassed }] }

/-- An actual pass retries the first missing attester of a passed existing pull request. -/
example : RepeatedRetry passedOwnRetryCase (settleAttestations passedOwnRetryCase).s.tasks 0 := by
  refine ⟨1, by decide +kernel, 0, by decide, ?_⟩
  refine ⟨(settlePass passedOwnRetryCase).effects, by decide +kernel, ?_⟩
  refine ⟨by unfold OwnRetryOrigin; decide +kernel, passedOwnRetryCase, Keep.refl _, DoneOrSame.refl _, by decide +kernel,
    ⟨[], by decide +kernel⟩, Or.inl (by decide +kernel)⟩

end SettleFrame

open SettleFrame in
/--
INFRA-6532 R4, what the settle of the attestations may move. On a plan that does not attest, or a tree that lingers,
it is nothing. Else it keeps the keys, `movedAt` and every task's id, only adds effects `m`, and leaves each task
as it was, or made done with its wait cleared (Go's `finishAttested`, which reads no wait), or, only where the task
waited for its attestation or implements nothing, waiting for its attestation or ended (`end_step`)
or asked to rejoin (`join`) by an effect of `m` that names it. The separate `RepeatedHold` case identifies the pass
and the holdable task at its input, possibly after an ordinary attestation wait. That pass has a verifier and sets
only the task's wait to `WaitVerifying`. `RepeatedRetry` identifies the actual pass that retried an
existing pull request's own attester. `settle_moves` in `SettleAttest.lean` states each pass's rule.
`hN` is the input State's distinct-task-ids contract. The runner loads `State.tasks` from the
`plan_tasks` rows of `State.generation` only (`TestLoadOnlyIncludesTasksOfTheCurrentGeneration`,
`infra-3570/co-composed` at `c693bf2499b7`); the State type alone does not enforce that.
`register_plan` reads plans through
`plan.FromBlocks` (`packages/daemon/internal/api/plan.go:417`), which refuses a repeated id across
task or role blocks (`packages/daemon/internal/plan/blocks.go:46-53,66-69`; tested in
`packages/daemon/internal/plan/plan_test.go:404-413`). The store also keys `plan_tasks` by
`(issue, generation, task)` (`packages/daemon/internal/store/migrations/20261117034837_issue_plans.up.sql:75-95`).
The hypothesis is not implied by the Lean State type: `settle_moves_false_dup` shows why it is needed.
-/
theorem settle_moves_frame (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    let out := settleAttestations st
    ((st.s.attests = false ∨ st.s.lingers = true) → out = st) ∧
    out.s.applied = st.s.applied ∧ out.s.movedAt = st.s.movedAt ∧ out.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    ∃ m, out.effects = st.effects ++ m ∧
      ∀ j, out.s.tasks.getD j default = st.s.tasks.getD j default ∨
           out.s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
           (((st.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st.s.tasks.getD j default) = false) ∧
            ((out.s.tasks.getD j default).wait = WaitAttestation ∨
             ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st.s.tasks.getD j default).id) ∨
                      (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id))) ∨
           RepeatedHold st out.s.tasks j ∨ RepeatedRetry st out.s.tasks j := by
  intro out
  obtain ⟨ha, hm, hid, m, he, n, hx, hM⟩ := settled_settle st hN
  exact ⟨settle_idle st, ha, hm, hid, m, he, fun j => (hM j).stated hx⟩

open SettleFrame in
/-- `settle_moves_frame` of one pass of the settle (`settlePass`), which `settle_moves` reads. -/
theorem pass_moves_frame (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    let out := settlePass st
    ((st.s.attests = false ∨ st.s.lingers = true) → out = st) ∧
    out.s.applied = st.s.applied ∧ out.s.movedAt = st.s.movedAt ∧ out.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    ∃ m, out.effects = st.effects ++ m ∧
      ∀ j, out.s.tasks.getD j default = st.s.tasks.getD j default ∨
           out.s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
           (((st.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st.s.tasks.getD j default) = false) ∧
            ((out.s.tasks.getD j default).wait = WaitAttestation ∨
             ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st.s.tasks.getD j default).id) ∨
                      (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id))) ∨
           (holdable (st.s.tasks.getD j default) = true ∧
            aTaskVerifies out.s.tasks = true ∧ (st.s.tasks.getD j default).wait ≠ WaitVerifying ∧
            out.s.tasks.getD j default = { st.s.tasks.getD j default with wait := WaitVerifying }) ∨
           Retried st m j (out.s.tasks.getD j default) := by
  intro out
  obtain ⟨ha, hm, hid, m, he, hM⟩ := settled_pass st hN
  exact ⟨pass_idle st, ha, hm, hid, m, he, fun j => (hM j).stated⟩

/--
Without distinct ids `settle_moves_frame`'s statement fails: in `dupCase` the second task's pass of the settle finds
the first task by their shared id and moves it on. The first task implements and waited for nothing, and ends passed.
-/
theorem settle_moves_false_dup :
    ¬ ∀ st : Stepping,
      let out := settleAttestations st
      ((st.s.attests = false ∨ st.s.lingers = true) → out = st) ∧
      out.s.applied = st.s.applied ∧ out.s.movedAt = st.s.movedAt ∧ out.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
      ∃ m, out.effects = st.effects ++ m ∧
        ∀ j, out.s.tasks.getD j default = st.s.tasks.getD j default ∨
             out.s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
             (((st.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st.s.tasks.getD j default) = false) ∧
              ((out.s.tasks.getD j default).wait = WaitAttestation ∨
               ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st.s.tasks.getD j default).id) ∨
                        (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id))) ∨
             SettleFrame.RepeatedHold st out.s.tasks j := by
  intro h
  obtain ⟨-, -, -, -, m, -, hj⟩ := h SettleFrame.dupCase
  have h0 : ((settleAttestations SettleFrame.dupCase).s.tasks.getD 0 default).state = TaskPassed := by decide
  rcases hj 0 with h1 | h1 | ⟨hp, -⟩ | hh
  · have h2 := congrArg Task.state h1
    rw [h0] at h2
    exact absurd h2 (by decide)
  · have h2 := congrArg Task.state h1
    rw [h0] at h2
    exact absurd h2 (by decide)
  · rcases hp with hp | hp
    · exact absurd hp (by decide)
    · exact absurd hp (by decide)
  · exact absurd hh.wait_eq (by decide)

/-- With distinct ids the third case is reached: alone, the task that waits for its attestation is moved on, ends
passed, and an `end_step` names it. -/
theorem settle_moves_coverage :
    (SettleFrame.soloCase.s.tasks.map (·.id)).Nodup ∧
    ((settleAttestations SettleFrame.soloCase).s.tasks.getD 0 default).state = TaskPassed ∧
    (settleAttestations SettleFrame.soloCase).effects.any
      (fun f => f.kind == EffectEndStep && f.step.task == "x") = true := by
  decide

/-- info: 'Workflow.settle_moves_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_moves_frame

/--
info: 'Workflow.settle_moves_false_dup' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settle_moves_false_dup

/--
info: 'Workflow.settle_moves_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settle_moves_coverage

end Workflow
