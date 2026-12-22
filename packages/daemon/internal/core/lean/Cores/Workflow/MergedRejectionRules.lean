import Cores.Workflow.Proofs

/-!
# A review's rejection sends no merged work back, and tells the reviewer instead

LEGION's decisions on INFRA-3570: a failure that names only work on main is refused (2026-12-17 22:48Z, (i)(a), and
2026-12-18 00:00Z: an integration task whose own pull request merged holds its inputs' work, so it is refused too);
a rejection that fails only merged work writes no fail and tells the reviewer once (22:48Z (i)(b)); the own pull
request alone decides that a task's work is on main, and a linked rejection of merged work tells the reviewer (22:48Z
(iii)); a linked rejection while the own pull request holds no decision tells the reviewer once (22:48Z (iv)); no step
changes a task whose own pull request merged to main except to close it (22:52Z).

- `RejectionRule` states the first part over any rejection function: it returns work only for a task whose own pull
  request did not merge to main and, for a task that implements nothing, only while some input it attests is not on
  main by its own pull request. `rejectedAttestation_rule` proves it of the copy.
- `TellRule` states the tell over any tell function: where `rejectionTell` names a case the fact tells, a told record
  of its kind stands afterwards, so the reviewer was told, now or before. Every case is told outside the reviewer's
  completion; at the completion every case but the clarification, which main's core does not tell there (Go
  `review.go:749-767` at ee7c1f79, 8594292a). `tellRejection_rule` proves it of the copy. The cases include the
  engine's clarification of a decided rejection that names no failed input (`ToldFailureClarification`,
  `ClarifyFailure.lean`), which `Faults/ClarifySilent.lean` plants silent.

`Faults/MergedRejection.lean` plants the copy's functions at `origin/infra-6532/s2-on-cutover` 324e7d84, which
break each rule on rows 8 and site 4 of the model-coverage report of 2026-12-17.
-/

namespace Workflow.MergedRejectionRules

open Workflow AttestRules

/-- A rejection returns work only for a task whose own pull request did not merge to main, and, for a task that
implements nothing, only while some input it attests is not on main by its own pull request. -/
def RejectionRule (rej : Stepping → Task → Row → Bool × Stepping) : Prop :=
  ∀ st t row, (rej st t row).1 = true →
    onMain t = false ∧ (implements t = true ∨ ¬ AllOnMain st.s (attestedInputs st.s t t.«at»))

/-- Where `rejectionTell` names a case the fact `by_` tells (any case outside the reviewer's completion; at the
completion any but the clarification), a told record of its kind stands after the tell. -/
def TellRule (tell : Stepping → Task → Row → Nat → String → Stepping) : Prop :=
  ∀ st t row other by_ k, rejectionTell st.s t row other = some k →
    (k.1 = ToldFailureClarification → by_ ≠ byCompletion) → ∃ m ∈ (tell st t row other by_).s.told, m.kind = k.1

theorem onMain_of_all {s : State} {ids failed : List String} (hall : AllOnMain s ids)
    (hsub : ∀ x ∈ failed, x ∈ ids) (hne : failed ≠ []) : onMainFailure s failed = true :=
  (onMainFailure_iff s failed).mpr ⟨hne, fun id h => hall.2 id (hsub id h)⟩

theorem headD_mem_of_length {l : List String} (h : l.length = 1) : l.headD "" ∈ l := by
  match l, h with
  | [_], _ => simp

/-- A task `taskOf` returns that stands on main by its own pull request is the task asked for: the default task it
returns otherwise has no pull request. -/
theorem taskOf_id_of_onMain {l : List Task} {a : String} (h : onMain (taskOf l a).1 = true) :
    (taskOf l a).1.id = a := by
  unfold taskOf at h ⊢
  rcases hti : taskIndex l a with ⟨i, ok⟩
  rw [hti] at h
  cases ok
  · dsimp only at h
    simp only [Bool.false_eq_true, ↓reduceIte] at h
    exact absurd h (by decide)
  · have := (taskIndex_found_proof (l := l) (id := a) (by rw [hti])).2
    rw [hti] at this
    dsimp only
    simp only [↓reduceIte]
    exact this

theorem rejectedAttestation_rule : RejectionRule rejectedAttestation := by
  intro st t row
  unfold rejectedAttestation
  simp only [Id.run_pure, Id.run_bind]
  split
  · simp
  rename_i hm
  have hm' : onMain t = false := by simpa using hm
  split
  · rename_i hi
    exact fun _ => ⟨hm', Or.inl hi⟩
  split
  · rename_i hn
    refine fun _ => ⟨hm', Or.inr fun hall => hall.1 ?_⟩
    simpa [List.length_eq_zero_iff] using hn
  split
  · rename_i hf
    refine bind_forIn_opt (c := (false, st)) (init := (none, ()))
      (Q := fun d : Bool × Stepping => d.1 = true →
        onMain t = false ∧
          (implements t = true ∨ ¬ AllOnMain st.s (attestedInputs st.s t t.«at»))) _ _ _ (Or.inl rfl) ?_ ?_
    · intro id b hb
      repeat' split
      all_goals simp only [ForInStep.run]
      all_goals first | exact Or.inr rfl | exact Or.inl rfl | exact hb
    · rintro p (hp | hp) <;> simp only [hp]
      · intro h
        refine ⟨hm', Or.inr fun hall => ?_⟩
        have hne : failedInputs st.s t t.«at» (entryRun st.s.runs t.id (rolePlace t Reviewer) Reviewer).1.entry ≠ [] := by
          intro he
          simp [he] at hf
        have := onMain_of_all hall (failedInputs_mem _ _ _ _) hne
        simp [this] at h
      · simp
  repeat' split
  all_goals first
    | (intro h; simp at h; done)
    | (rename_i hl _ hno
       intro _
       refine ⟨hm', Or.inr fun hall => hno ?_⟩
       have hlen : (attestedInputs st.s t t.«at»).length = 1 := by
         simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or, Decidable.not_not] at hl
         exact hl.1
       have hon := hall.2 _ (headD_mem_of_length hlen)
       rw [taskOf_id_of_onMain hon]
       exact (onMainFailure_iff _ _).mpr ⟨by simp, by simpa using hon⟩)

theorem told_emit (X : Stepping) (f : Effect) : (emit X f).2.s.told = X.s.told := by rw [emit_eq]

theorem mem_putTold_self (l : List Told) (v : Told) : v ∈ putTold l v := mem_put_self _ _ _

theorem tellReviewerOnce_told (st : Stepping) (t : Task) (row : Row) (other : Nat) (kind : String) (prompt : Bool)
    (words : String → String → String) :
    ∃ m ∈ (tellReviewerOnce st t row other kind prompt words).s.told, m.kind = kind := by
  unfold tellReviewerOnce
  dsimp only [Id.run, pure, bind]
  split
  · rename_i hc
    exact ⟨_, List.contains_iff_mem.mp hc, rfl⟩
  · split
    · split
      · rw [told_emit]
        exact ⟨_, mem_putTold_self _ _, rfl⟩
      · rw [told_emit]
        exact ⟨_, mem_putTold_self _ _, rfl⟩
    · exact ⟨_, mem_putTold_self _ _, rfl⟩

theorem tellClarification_told (st : Stepping) (t : Task) (row : Row) (inputs : List String) :
    ∃ m ∈ (tellClarification st t row inputs).s.told, m.kind = ToldFailureClarification := by
  unfold tellClarification
  dsimp only [Id.run, pure, bind]
  split
  · rename_i hc
    exact ⟨_, List.contains_iff_mem.mp hc, rfl⟩
  · split
    · rw [told_emit]
      exact ⟨_, mem_putTold_self _ _, rfl⟩
    · exact ⟨_, mem_putTold_self _ _, rfl⟩

theorem tellRejection_rule : TellRule tellRejection := by
  rintro st t row other by_ ⟨kind, failed⟩ hk hby
  unfold tellRejection
  rw [hk]
  dsimp only
  split
  · rename_i hc
    have hcl : kind = ToldFailureClarification := beq_iff_eq.mp hc
    have hb : (by_ != byCompletion) = true := bne_iff_ne.mpr (hby hcl)
    rw [if_pos hb]
    obtain ⟨m, hm, hmk⟩ := tellClarification_told st t row failed
    exact ⟨m, hm, hmk.trans hcl.symm⟩
  · exact tellReviewerOnce_told _ _ _ _ _ _ _

/-! ## 8594292a: a rejection of work on main outside the reviewer's completion -/

/-- 8594292a (Go `review.go:411-420` at ee7c1f79): outside the reviewer's completion a request for changes on work that
is on main moves no task, as main's engine applied no such rejection (2b8147d7 `workflow/attestation.go:541-575`): the
reviewer is told, and its next approval passes the step. -/
def OnMainOutsideStays
    (settle : Stepping → Nat → Row → String → Core.Time → Handoff → Notice → StepRecord → Stepping) : Prop :=
  ∀ st ti row by_ «at» c n w, by_ ≠ byCompletion →
    (reviewRound st.s (st.s.tasks.getD ti default) row «at»).outcome = .roundRejected →
    onMain (st.s.tasks.getD ti default) = true → (settle st ti row by_ «at» c n w).s.tasks = st.s.tasks

theorem settleRound_onMain_outside_stays : OnMainOutsideStays settleRound := by
  intro st ti row by_ at_ c n w hby hr hm
  rw [settleRound_mergedRejected_outside hm hby hr]
  exact tellRejection_tasks _ _ _ _ _

/-- 8594292a (Go `review.go:749-767` at ee7c1f79): at the reviewer's completion the tell of a rejection writes no told
record of the engine's clarification: main's core asks none there (2b8147d7 `core/workflow/review.go:518-552`). -/
def CompletionAsksNoClarification (tell : Stepping → Task → Row → Nat → String → Stepping) : Prop :=
  ∀ st t row other, ∀ m ∈ (tell st t row other byCompletion).s.told,
    m.kind = ToldFailureClarification → m ∈ st.s.told

/-- `tellReviewerOnce` writes at most a told record of its kind. -/
theorem tellReviewerOnce_told_mem (st : Stepping) (t : Task) (row : Row) (other : Nat) (kind : String) (prompt : Bool)
    (words : String → String → String) {m : Told}
    (hm : m ∈ (tellReviewerOnce st t row other kind prompt words).s.told) : m ∈ st.s.told ∨ m.kind = kind := by
  unfold tellReviewerOnce at hm
  dsimp only [Id.run, pure, bind] at hm
  split at hm
  · exact Or.inl hm
  · have hput : ∀ {v : Told}, v.kind = kind → m ∈ putTold st.s.told v → m ∈ st.s.told ∨ m.kind = kind :=
      fun hv hp => (mem_put_cases hp).elim (fun e => Or.inr (by rw [e]; exact hv)) Or.inl
    split at hm
    · split at hm
      · rw [told_emit] at hm
        exact hput rfl hm
      · rw [told_emit] at hm
        exact hput rfl hm
    · exact hput rfl hm

theorem tellRejection_completion_asks_no_clarification : CompletionAsksNoClarification tellRejection := by
  intro st t row other m hm hk
  unfold tellRejection at hm
  split at hm
  · rename_i kind failed _
    split at hm
    · simp only [bne_self_eq_false, Bool.false_eq_true, ↓reduceIte] at hm
      exact hm
    · rename_i hkc
      rcases tellReviewerOnce_told_mem _ _ _ _ _ _ _ hm with h | h
      · exact h
      · exact absurd (h.symm.trans hk) (fun e => hkc (beq_iff_eq.mpr e))
  · exact hm

/-- info: 'Workflow.MergedRejectionRules.rejectedAttestation_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejectedAttestation_rule
/-- info: 'Workflow.MergedRejectionRules.tellRejection_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tellRejection_rule
/--
info: 'Workflow.MergedRejectionRules.settleRound_onMain_outside_stays' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms settleRound_onMain_outside_stays
/--
info: 'Workflow.MergedRejectionRules.tellRejection_completion_asks_no_clarification' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms tellRejection_completion_asks_no_clarification

end Workflow.MergedRejectionRules
