import Cores.Workflow.Stepping

/-!
# The order of the queue of held starts, and the copy's insert into it

`doc.go:108-109` keeps the held starts as a queue: "AgentWaiters, by (Since, Task, Episode): the issue's agent waiters
in the record's FIFO order (StepWaitSince, task)". The rules read that order. An `AgentAvailable` starts "eligible
core-owned waiters ... in Since/task order", and "an earlier eligible legacy or core waiter sharing either the logical
agent or claim agent blocks it" (`doc.go:385-387`). A start found busy waits "from the Since of a wait of no episode
the engine kept for that task, place and Generation, which keeps its place in the queue and leaves, and from t where
none is" (`doc.go:399-400`).

`WaitersKeepOrder` states the order over a step function: given held starts in that order, the step leaves its held
starts in that order, so a new held start stands at the place its stored Since, task and episode give it. Which Since
it stores is `AwaitAgentHoldsStart`'s (`C5Answers.lean`): the kept wait's, else the event's time. The starting passes
(`StartPointRule`, `AgentAvailableRule`, `C5Points.lean`) read the queue from first to last, so they start in
Since/task order. `C5Starts.lean` proves it of the copy (`waiters_keep_order`) through the three writes of
`AgentWaiters`: a removal (`WaitersOrdered.sublist`), the failed input written in place (`WaitersOrdered.set_keys`)
and `waitAgent`'s insert (`put_waitersOrdered`, from `put_pairwise` for any sorted `put`).
-/

namespace Workflow

/-- `doc.go:108-109`: held start `a` stands before `b` in the queue, by (Since, Task, Episode). -/
def WaitsBefore (a b : AgentWaiter) : Prop :=
  a.since < b.since ∨ a.since = b.since ∧ (a.task < b.task ∨ a.task = b.task ∧ a.episode < b.episode)

instance (a b : AgentWaiter) : Decidable (WaitsBefore a b) := by unfold WaitsBefore; infer_instance

/-- Held starts in the queue's order: each stands before every later one. -/
def WaitersOrdered (ws : List AgentWaiter) : Prop := ws.Pairwise WaitsBefore

instance (ws : List AgentWaiter) : Decidable (WaitersOrdered ws) := by unfold WaitersOrdered; infer_instance

/-- The order of the queue of held starts (`doc.go:108-109`, `385-387` and `399-400`), over a step function: given
held starts in order by (Since, Task, Episode), the step leaves its held starts in that order. -/
def WaitersKeepOrder (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), WaitersOrdered s.agentWaiters → WaitersOrdered (stepFn s e).1.agentWaiters

/-! ## The order -/

theorem WaitsBefore.trans {a b c : AgentWaiter} (h1 : WaitsBefore a b) (h2 : WaitsBefore b c) : WaitsBefore a c := by
  unfold WaitsBefore at *
  rcases h1 with h1 | ⟨e1, h1 | ⟨t1, h1⟩⟩ <;> rcases h2 with h2 | ⟨e2, h2 | ⟨t2, h2⟩⟩
  · exact Or.inl (Int64.lt_trans h1 h2)
  · exact Or.inl (e2 ▸ h1)
  · exact Or.inl (e2 ▸ h1)
  · exact Or.inl (e1 ▸ h2)
  · exact Or.inr ⟨e1.trans e2, Or.inl (String.lt_trans h1 h2)⟩
  · exact Or.inr ⟨e1.trans e2, Or.inl (t2 ▸ h1)⟩
  · exact Or.inl (e1 ▸ h2)
  · exact Or.inr ⟨e1.trans e2, Or.inl (t1 ▸ h2)⟩
  · exact Or.inr ⟨e1.trans e2, Or.inr ⟨t1.trans t2, Int64.lt_trans h1 h2⟩⟩

/-- Two held starts with one Since, task and episode stand alike in the queue. -/
theorem WaitsBefore.congr {a a' b b' : AgentWaiter}
    (ha : a'.since = a.since ∧ a'.task = a.task ∧ a'.episode = a.episode)
    (hb : b'.since = b.since ∧ b'.task = b.task ∧ b'.episode = b.episode) (h : WaitsBefore a b) :
    WaitsBefore a' b' := by
  unfold WaitsBefore at *
  rw [ha.1, ha.2.1, ha.2.2, hb.1, hb.2.1, hb.2.2]
  exact h

theorem WaitersOrdered.sublist {l l' : List AgentWaiter} (hs : l'.Sublist l) (h : WaitersOrdered l) :
    WaitersOrdered l' :=
  List.Pairwise.sublist hs h

/-- A held start written in place, keeping its Since, task and episode, keeps the queue's order. -/
theorem WaitersOrdered.set_keys {l : List AgentWaiter} {j : Nat} {w x : AgentWaiter} (h : WaitersOrdered l)
    (hj : l[j]? = some w) (hk : x.since = w.since ∧ x.task = w.task ∧ x.episode = w.episode) :
    WaitersOrdered (l.set j x) := by
  have key : ∀ (q : Nat) (hq : q < l.length), (l.set j x)[q]'(by simpa using hq) = l[q] ∨
      (l.set j x)[q]'(by simpa using hq) = x ∧ l[q] = w := by
    intro q hq
    rw [List.getElem_set]
    split
    · rename_i hjq
      subst hjq
      exact Or.inr ⟨rfl, Option.some.inj ((List.getElem?_eq_getElem hq).symm.trans hj)⟩
    · exact Or.inl rfl
  have keys : ∀ (q : Nat) (hq : q < l.length),
      ((l.set j x)[q]'(by simpa using hq)).since = l[q].since ∧ ((l.set j x)[q]'(by simpa using hq)).task = l[q].task ∧
        ((l.set j x)[q]'(by simpa using hq)).episode = l[q].episode := by
    intro q hq
    rcases key q hq with h1 | ⟨h1, h2⟩
    · rw [h1]
      exact ⟨rfl, rfl, rfl⟩
    · rw [h1, h2]
      exact hk
  unfold WaitersOrdered at *
  rw [List.pairwise_iff_getElem] at h ⊢
  intro q r hq hr hqr
  simp only [List.length_set] at hq hr
  exact WaitsBefore.congr (keys q hq) (keys r hr) (h q r hq hr hqr)

/-! ## The copy's binary search and `put` on a sorted list -/

namespace Queue

variable {α : Type} {β : Type} [Inhabited α]

/-- The body of the loop of `Workflow.binarySearchFunc`, as its `do` block writes it. -/
def body (x : List α) (v : β) (cmp : α → β → Ordering) (_ : α) (s : Nat × Nat) :
    Id (ForInStep (Nat × Nat)) :=
  if (!decide (s.fst < s.snd)) = true then pure (ForInStep.done (s.fst, s.snd))
  else
    if (cmp (x.getD ((s.fst + s.snd) / 2) default) v == Ordering.lt) = true then
      pure (ForInStep.yield ((s.fst + s.snd) / 2 + 1, s.snd))
    else pure (ForInStep.yield (s.fst, (s.fst + s.snd) / 2))

theorem unfold (x : List α) (v : β) (cmp : α → β → Ordering) :
    Workflow.binarySearchFunc x v cmp =
      ((Id.run (forIn x (0, x.length) (body x v cmp))).1,
        decide ((Id.run (forIn x (0, x.length) (body x v cmp))).1 < x.length) &&
          cmp (x.getD (Id.run (forIn x (0, x.length) (body x v cmp))).1 default) v == Ordering.eq) :=
  rfl

/-- The loop's invariant: below `i` the list is below the target, from `j` it is not. -/
def Inv (x : List α) (v : β) (cmp : α → β → Ordering) (s : Nat × Nat) : Prop :=
  s.1 ≤ s.2 ∧ s.2 ≤ x.length ∧ (∀ q, q < s.1 → cmp (x.getD q default) v = .lt) ∧
    (∀ q, s.2 ≤ q → q < x.length → cmp (x.getD q default) v ≠ .lt)

theorem loop (x : List α) (v : β) (cmp : α → β → Ordering)
    (hmono : ∀ q r, q ≤ r → r < x.length → cmp (x.getD r default) v = .lt →
      cmp (x.getD q default) v = .lt) :
    ∀ (ys : List α) (s : Nat × Nat), Inv x v cmp s → s.2 - s.1 ≤ ys.length →
      Inv x v cmp (Id.run (forIn ys s (body x v cmp))) ∧
        (Id.run (forIn ys s (body x v cmp))).1 = (Id.run (forIn ys s (body x v cmp))).2 := by
  intro ys
  induction ys with
  | nil =>
    intro s hs hm
    simp only [List.forIn_nil, Id.run_pure, List.length_nil] at *
    exact ⟨hs, by have := hs.1; omega⟩
  | cons a ys ih =>
    intro s hs hm
    obtain ⟨h1, h2, hlo, hhi⟩ := hs
    rw [List.forIn_cons]
    by_cases hlt : s.1 < s.2
    · have hb : body x v cmp a s =
          if (cmp (x.getD ((s.fst + s.snd) / 2) default) v == Ordering.lt) = true then
            pure (ForInStep.yield ((s.fst + s.snd) / 2 + 1, s.snd))
          else pure (ForInStep.yield (s.fst, (s.fst + s.snd) / 2)) := by
        simp [body, hlt]
      rw [hb]
      have hh1 : s.1 ≤ (s.1 + s.2) / 2 := by omega
      have hh2 : (s.1 + s.2) / 2 < s.2 := by omega
      by_cases hc : (cmp (x.getD ((s.fst + s.snd) / 2) default) v == Ordering.lt) = true
      · rw [ite_eq_left_iff.mpr (fun h => absurd hc h)]
        simp only [Id.run_bind, Id.run_pure] at *
        refine ih _ ⟨by simp; omega, by simpa using h2, ?_, ?_⟩ (by simp at hm ⊢; omega)
        · intro q hq
          have hc' : cmp (x.getD ((s.1 + s.2) / 2) default) v = .lt := by simpa using hc
          exact hmono q _ (by simp at hq; omega) (by omega) hc'
        · simpa using hhi
      · rw [ite_eq_right_iff.mpr (fun h => absurd h hc)]
        simp only [Id.run_bind, Id.run_pure] at *
        refine ih _ ⟨by simp; omega, by simp; omega, by simpa using hlo, ?_⟩ (by simp at hm ⊢; omega)
        · intro q hq hqn hql
          have : cmp (x.getD ((s.1 + s.2) / 2) default) v = .lt :=
            hmono _ q (by simpa using hq) hqn hql
          exact hc (by rw [this]; rfl)
    · have hb : body x v cmp a s = pure (ForInStep.done (s.1, s.2)) := by simp [body, hlt]
      rw [hb]
      simp only [Id.run_bind, Id.run_pure]
      exact ⟨⟨h1, h2, hlo, hhi⟩, by omega⟩

/-- On a list ordered for the target, the search ends at the first place not below it, and finds the target exactly
when that place holds it. -/
theorem spec (x : List α) (v : β) (cmp : α → β → Ordering)
    (hmono : ∀ q r, q ≤ r → r < x.length → cmp (x.getD r default) v = .lt →
      cmp (x.getD q default) v = .lt) :
    (Workflow.binarySearchFunc x v cmp).1 ≤ x.length ∧
      (∀ q, q < (Workflow.binarySearchFunc x v cmp).1 → cmp (x.getD q default) v = .lt) ∧
      (∀ q, (Workflow.binarySearchFunc x v cmp).1 ≤ q → q < x.length →
        cmp (x.getD q default) v ≠ .lt) ∧
      (Workflow.binarySearchFunc x v cmp).2 =
        (decide ((Workflow.binarySearchFunc x v cmp).1 < x.length) &&
          cmp (x.getD (Workflow.binarySearchFunc x v cmp).1 default) v == Ordering.eq) := by
  obtain ⟨⟨_, h2, hlo, hhi⟩, heq⟩ := loop x v cmp hmono x (0, x.length)
    ⟨Nat.zero_le _, Nat.le_refl _, fun q hq => absurd hq (Nat.not_lt_zero q),
      fun q hq hqn => absurd hqn (by omega)⟩ (by simp)
  rw [unfold]
  refine ⟨by rw [heq]; exact h2, hlo, fun q hq hqn => hhi q (by rw [← heq]; exact hq) hqn, rfl⟩

end Queue

/-- The copy's `put` keeps a list sorted by `R`, where `cmp` answers `.lt` exactly for `R`, `R` is transitive, a
place neither below nor equal to `v` stands after it, and an equal place stands as `v` does. -/
theorem put_pairwise {α : Type} [Inhabited α] {R : α → α → Prop} {cmp : α → α → Ordering}
    (hlt : ∀ a b, cmp a b = .lt ↔ R a b) (htrans : ∀ a b c, R a b → R b c → R a c)
    (hgt : ∀ a b, cmp a b ≠ .lt → cmp a b ≠ .eq → R b a)
    (heq : ∀ a b, cmp a b = .eq → ∀ c, (R c a → R c b) ∧ (R a c → R b c))
    {l : List α} (hl : l.Pairwise R) (v : α) : (put l v cmp).Pairwise R := by
  have hget : ∀ q (h : q < l.length), l.getD q default = l[q] := fun q h => by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h, Option.getD_some]
  have hR : ∀ q r (hq : q < l.length) (hr : r < l.length), q < r → R l[q] l[r] :=
    fun q r hq hr hqr => List.pairwise_iff_getElem.1 hl q r hq hr hqr
  have hmono : ∀ q r, q ≤ r → r < l.length → cmp (l.getD r default) v = .lt → cmp (l.getD q default) v = .lt := by
    intro q r hqr hr h
    rcases Nat.lt_or_eq_of_le hqr with hqr | rfl
    · rw [hget q (by omega)]
      rw [hget r hr] at h
      exact (hlt _ _).2 (htrans _ _ _ (hR q r (by omega) hr hqr) ((hlt _ _).1 h))
    · exact h
  obtain ⟨hle, hlo, hhi, hfound⟩ := Queue.spec l v cmp hmono
  unfold put
  generalize binarySearchFunc l v cmp = r at hle hlo hhi hfound ⊢
  obtain ⟨i, found⟩ := r
  dsimp only at hle hlo hhi hfound ⊢
  cases found with
  | true =>
    have h := hfound.symm
    simp only [Bool.and_eq_true, decide_eq_true_eq, beq_iff_eq] at h
    obtain ⟨hi, he⟩ := h
    rw [hget i hi] at he
    simp only [↓reduceIte]
    rw [List.pairwise_iff_getElem]
    intro q r hq hr hqr
    simp only [List.length_set] at hq hr
    rw [List.getElem_set, List.getElem_set]
    split <;> split
    · omega
    · rename_i hiq hir
      subst hiq
      exact (heq _ _ he _).2 (hR i r hi hr hqr)
    · rename_i hiq hir
      subst hir
      exact (heq _ _ he _).1 (hR q i hq hi hqr)
    · exact hR q r hq hr hqr
  | false =>
    simp only [Bool.false_eq_true, ↓reduceIte]
    have hsplit := List.pairwise_append.1 (show (l.take i ++ l.drop i).Pairwise R by
      rw [List.take_append_drop]; exact hl)
    have hafter : ∀ b ∈ l.drop i, R v b := by
      intro b hb
      obtain ⟨k, hk, rfl⟩ := List.mem_iff_getElem.1 hb
      rw [List.getElem_drop]
      simp only [List.length_drop] at hk
      have hi : i < l.length := by omega
      have hne : cmp l[i] v ≠ .eq := by
        intro hc
        have h := hfound.symm
        rw [hget i hi, hc] at h
        simp [hi] at h
      have hnlt : cmp l[i] v ≠ .lt := by
        have := hhi i (Nat.le_refl i) hi
        rwa [hget i hi] at this
      have hvi : R v l[i] := hgt _ _ hnlt hne
      rcases Nat.eq_zero_or_pos k with rfl | hk0
      · simpa using hvi
      · exact htrans _ _ _ hvi (hR i (i + k) hi (by omega) (by omega))
    rw [List.pairwise_append, List.pairwise_cons]
    refine ⟨hsplit.1, ⟨hafter, hsplit.2.1⟩, fun a ha b hb => ?_⟩
    have hav : R a v := by
      obtain ⟨k, hk, rfl⟩ := List.mem_iff_getElem.1 ha
      rw [List.getElem_take]
      simp only [List.length_take] at hk
      have h := hlo k (by omega)
      rw [hget k (by omega)] at h
      exact (hlt _ _).1 h
    rcases List.mem_cons.1 hb with rfl | hb
    · exact hav
    · exact hsplit.2.2 a ha b hb

/-! ## `waitAgent`'s insert -/

theorem string_compare_lt (a b : String) : compare a b = .lt ↔ a < b := compareOfLessAndEq_eq_lt

theorem string_compare_gt (a b : String) : compare a b = .gt ↔ b < a := by
  rw [Std.OrientedCmp.gt_iff_lt]
  exact compareOfLessAndEq_eq_lt

/-- `waitAgent`'s insert (`Step.lean`, `put` with the queue's comparator) keeps the queue in order. -/
theorem put_waitersOrdered {l : List AgentWaiter} (hl : WaitersOrdered l) (v : AgentWaiter) :
    WaitersOrdered (put l v fun a b =>
      (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode)) := by
  refine put_pairwise (R := WaitsBefore) ?_ (fun a b c => WaitsBefore.trans) ?_ ?_ hl v
  · intro a b
    simp only [Ordering.then_eq_lt, Std.compare_eq_lt, Std.compare_eq_iff_eq, string_compare_lt, WaitsBefore]
  · intro a b hlt hne
    have hgt : ((compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode)) =
        .gt := by
      revert hlt hne
      cases ((compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode)) <;> simp
    simp only [Ordering.then_eq_gt, Std.compare_eq_gt, Std.compare_eq_iff_eq, string_compare_gt] at hgt
    unfold WaitsBefore
    rcases hgt with h | ⟨e1, h | ⟨e2, h⟩⟩
    · exact Or.inl h
    · exact Or.inr ⟨e1.symm, Or.inl h⟩
    · exact Or.inr ⟨e1.symm, Or.inr ⟨e2.symm, h⟩⟩
  · intro a b h c
    simp only [Ordering.then_eq_eq, Std.compare_eq_iff_eq] at h
    obtain ⟨h1, h2, h3⟩ := h
    have hk : b.since = a.since ∧ b.task = a.task ∧ b.episode = a.episode := ⟨h1.symm, h2.symm, h3.symm⟩
    exact ⟨WaitsBefore.congr ⟨rfl, rfl, rfl⟩ hk, WaitsBefore.congr hk ⟨rfl, rfl, rfl⟩⟩

/-! ## The axioms check -/

/-- info: 'Workflow.WaitsBefore.trans' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms WaitsBefore.trans
/-- info: 'Workflow.WaitsBefore.congr' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms WaitsBefore.congr
/-- info: 'Workflow.WaitersOrdered.sublist' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms WaitersOrdered.sublist
/-- info: 'Workflow.WaitersOrdered.set_keys' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms WaitersOrdered.set_keys
/-- info: 'Workflow.Queue.loop' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Queue.loop
/-- info: 'Workflow.Queue.spec' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Queue.spec
/-- info: 'Workflow.put_pairwise' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms put_pairwise
/-- info: 'Workflow.string_compare_lt' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms string_compare_lt
/-- info: 'Workflow.string_compare_gt' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms string_compare_gt
/-- info: 'Workflow.put_waitersOrdered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms put_waitersOrdered

end Workflow


namespace Workflow

namespace AwaitAgentRepeat

private def runKeyCmp : Run → Run → Ordering :=
  compareLex (compareOn (·.task)) (compareLex (compareOn (·.place))
    (compareLex (compareOn (·.role)) (compareOn (·.entry))))

private instance : Std.TransCmp runKeyCmp :=
  inferInstanceAs (Std.TransCmp (compareLex (compareOn fun r : Run => r.task)
    (compareLex (compareOn fun r : Run => r.place) (compareLex (compareOn fun r : Run => r.role)
      (compareOn fun r : Run => r.entry)))))

/-- Runs are ordered by task, place, role and entry, the loader's order (`workflowcore/load.go`, `Core.runs`). -/
def RunsOrdered (runs : List Run) : Prop := runs.Pairwise (fun a b => (runKeyCmp a b).isLE)

instance (runs : List Run) : Decidable (RunsOrdered runs) := by unfold RunsOrdered; infer_instance

private def insertRun (v : Run) : List Run → List Run
  | [] => [v]
  | r :: rs => match runKeyCmp r v with
    | .lt => r :: insertRun v rs
    | .eq => v :: rs
    | .gt => v :: r :: rs

private theorem insertRun_at (v : Run) :
    ∀ (i : Nat) (l : List Run), i ≤ l.length →
      (∀ j, j < i → runKeyCmp (l.getD j default) v = .lt) →
      (i < l.length → runKeyCmp (l.getD i default) v ≠ .lt) →
      insertRun v l =
        if (decide (i < l.length) && runKeyCmp (l.getD i default) v == .eq) = true
        then l.set i v else l.take i ++ v :: l.drop i
  | 0, [], _, _, _ => rfl
  | 0, r :: rs, _, _, hn => by
    cases h : runKeyCmp r v
    · exact (hn (by simp) h).elim
    · simp [insertRun, h]
    · simp [insertRun, h]
  | i + 1, [], hi, _, _ => by simp at hi
  | i + 1, r :: rs, hi, hlo, hhi => by
    have h : runKeyCmp r v = .lt := hlo 0 (by omega)
    simp only [List.length_cons] at hi hhi
    have ih := insertRun_at v i rs (by omega)
      (fun j hj => hlo (j + 1) (by omega))
      (fun hi => hhi (by omega))
    simpa only [insertRun, h, List.length_cons, Nat.succ_lt_succ_iff, List.getD_cons_succ,
      List.take_succ_cons, List.drop_succ_cons, List.set_cons_succ, List.cons_append, apply_ite (List.cons r)]
      using congrArg (List.cons r) ih

private theorem putRun_insert {l : List Run} (hl : RunsOrdered l) (v : Run) :
    putRun l v = insertRun v l := by
  have hmono : ∀ q r, q ≤ r → r < l.length → runKeyCmp (l.getD r default) v = .lt →
      runKeyCmp (l.getD q default) v = .lt := by
    intro q r hqr hr h
    rcases Nat.lt_or_eq_of_le hqr with hqr | rfl
    · have hq : q < l.length := by omega
      have hbefore := List.pairwise_iff_getElem.1 hl q r hq hr hqr
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hq, Option.getD_some]
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hr, Option.getD_some] at h
      exact Std.TransCmp.lt_of_isLE_of_lt hbefore h
    · exact h
  obtain ⟨hi, hlo, hhi, hf⟩ := Queue.spec l v runKeyCmp hmono
  change put l v runKeyCmp = _
  unfold put
  generalize binarySearchFunc l v runKeyCmp = result at hi hlo hhi hf ⊢
  obtain ⟨i, found⟩ := result
  dsimp only at hi hlo hhi hf ⊢
  rw [hf]
  exact (insertRun_at v _ l hi hlo (hhi _ (Nat.le_refl _))).symm

private theorem mem_insertRun (v : Run) :
    ∀ l y, y ∈ insertRun v l → y ∈ l ∨ y = v
  | [], y, hy => Or.inr (by simpa [insertRun] using hy)
  | r :: rs, y, hy => by
    unfold insertRun at hy
    split at hy
    · rcases List.mem_cons.1 hy with rfl | hm
      · exact Or.inl List.mem_cons_self
      · exact (mem_insertRun v rs y hm).imp (List.mem_cons_of_mem _) id
    · exact (List.mem_cons.1 hy).elim Or.inr (fun h => Or.inl (List.mem_cons_of_mem _ h))
    · exact (List.mem_cons.1 hy).elim Or.inr Or.inl

/-- A run insertion uses the same comparator as the loader and keeps its order. -/
theorem putRun_ordered {l : List Run} (hl : RunsOrdered l) (v : Run) : RunsOrdered (putRun l v) := by
  rw [putRun_insert hl]
  induction l with
  | nil => simp [RunsOrdered, insertRun]
  | cons r rs ih =>
    obtain ⟨hr, hrs⟩ := List.pairwise_cons.1 hl
    unfold insertRun
    split
    · rename_i h
      apply List.pairwise_cons.2
      refine ⟨fun y hy => ?_, ih hrs⟩
      rcases mem_insertRun v rs y hy with hY | rfl
      · exact hr y hY
      · exact Ordering.isLE_of_eq_lt h
    · rename_i h
      exact List.pairwise_cons.2 ⟨fun y hy => by rw [← Std.TransCmp.congr_left (c := y) h]; exact hr y hy, hrs⟩
    · rename_i h
      have hv : (runKeyCmp v r).isLE := Ordering.isLE_of_eq_lt (Std.OrientedCmp.lt_of_gt h)
      exact List.pairwise_cons.2 ⟨fun y hy => (List.mem_cons.1 hy).elim
        (fun he => he.symm ▸ hv) (fun hm => Std.TransCmp.isLE_trans hv (hr y hm)), hl⟩

private theorem insertRun_find_self (r : Run) :
    ∀ (l : List Run), (insertRun r l).find? (fun v => runKeyCmp v r == .eq) = some r
  | [] => by simp [insertRun, List.find?_cons, Std.ReflCmp.compare_self]
  | v :: vs => by
    unfold insertRun
    split <;> rename_i h
    · simp [List.find?_cons, h, insertRun_find_self r vs]
    · simp [List.find?_cons, Std.ReflCmp.compare_self]
    · simp [List.find?_cons, Std.ReflCmp.compare_self]

private theorem runKeyCmp_place {v r : Run} (h : runKeyCmp v r = .eq) : v.place = r.place := by
  change ((compare v.task r.task).then ((compare v.place r.place).then
    ((compare v.role r.role).then (compare v.entry r.entry)))) = .eq at h
  exact Std.LawfulEqOrd.eq_of_compare (Ordering.then_eq_eq.1 (Ordering.then_eq_eq.1 h).2).1

private theorem insertRun_find_other {r v : Run} (hne : v.place ≠ r.place) (l : List Run) :
    (insertRun v l).find? (fun x => runKeyCmp x r == .eq) = l.find? (fun x => runKeyCmp x r == .eq) := by
  have hk : runKeyCmp v r ≠ .eq := fun h => hne (runKeyCmp_place h)
  induction l with
  | nil => simp [insertRun, List.find?_cons, hk]
  | cons x xs ih =>
    unfold insertRun
    split <;> rename_i h
    · simp [List.find?_cons, ih]
    · have he := Std.TransCmp.congr_left (c := r) h
      simp [List.find?_cons, he, hk]
    · simp [List.find?_cons, hk]

private theorem insertRun_id {r : Run} :
    ∀ l, RunsOrdered l → l.find? (fun x => runKeyCmp x r == .eq) = some r → insertRun r l = l
  | [], _, h => by simp at h
  | x :: xs, hs, h => by
    unfold insertRun
    split <;> rename_i hc
    · have ht : xs.find? (fun y => runKeyCmp y r == .eq) = some r := by simpa [List.find?_cons, hc] using h
      rw [insertRun_id xs (List.pairwise_cons.1 hs).2 ht]
    · have he : x = r := by simpa [List.find?_cons, hc] using h
      rw [he]
    · have ht : xs.find? (fun y => runKeyCmp y r == .eq) = some r := by simpa [List.find?_cons, hc] using h
      have hn := (List.pairwise_cons.1 hs).1 r (List.mem_of_find?_eq_some ht)
      simp [hc] at hn

end AwaitAgentRepeat

/-- info: 'Workflow.AwaitAgentRepeat.putRun_ordered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AwaitAgentRepeat.putRun_ordered

end Workflow
