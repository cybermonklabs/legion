import Cores.Workflow.Rows.Effects

/-!
# The round cap's tells, exactly

doc.go, "To count a review round": a counted round that reaches the cap tells the owner the pull request is
blocked; the first time at that cap it also posts the cap's message and tells each agent of the task's
typed steps (`capAgents`) what the cap asks. `capTells` writes that list from those words;
`countRound_tells_exact` proves it is what the copy's `countRound` tells. `cap_enter` says that entering a
task adds no effect of the cap's kinds (`isCap`), so a return's cap effects are its count's tells and no
others.
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-- The effects of the cap's kinds: a post, a tell, or a notice that the pull request is blocked. -/
def isCap (e : Effect) : Bool :=
  e.kind == EffectPost || e.kind == EffectTell || (e.kind == EffectNotice && e.notice.kind == NoticePullRequestBlocked)

/-- The cap's tells for task `t` whose round at place `p` is counted at the cap: the post and the agents'
tells where `t` was not told at this cap, and the owner's notice. -/
def capTells (s : State) (t : Task) (p : Int64) : List Effect :=
  let t' := { t with rounds := t.rounds + 1, capTold := s.roundCap }
  let counted := t'.rounds - t'.conflictRounds
  let told := t.capTold != s.roundCap
  let agents := if told then capAgents s t' else []
  let message := capReachedWords s.roundCap counted t'.conflictRounds ++
    (if told then capPromptedWords t' agents else "")
  let body : Message := { (default : Message) with body := message ++ taskSentence t' }
  let post : List Effect := if told then [{ (default : Effect) with kind := EffectPost, message := body }] else []
  let notice : Effect := { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := s.owner, kind := NoticePullRequestBlocked, task := t'.id, place := p,
      why := taskLabel t' ++ message ++ " " ++ stalledWorkWords } }
  let prompt := capPromptWords s.issue t' s.roundCap counted agents
  post ++ [notice] ++ agents.map fun a => { (default : Effect) with
    kind := EffectTell, tell := { claim := a.claim, role := a.role, task := t'.id, why := prompt } }

theorem forIn_append_map {α β : Type} (l : List α) (init : List β) (g : α → β) :
    (forIn (m := Id) l init (fun a r => pure (ForInStep.yield (r ++ [g a]))) : Id (List β)) = init ++ l.map g := by
  induction l generalizing init with
  | nil => simp only [List.forIn_nil, List.map_nil, List.append_nil]; rfl
  | cons x xs ih =>
    rw [List.forIn_cons]
    show (forIn (m := Id) xs (init ++ [g x]) _ : Id (List β)) = _
    rw [ih]
    simp

/-- The copy's `countRound` tells `capTells` where no merge-forward is open for the head and the round
reaches a positive cap. -/
theorem countRound_tells_exact (s : State) (t : Task) (pr : PullRequest) (p : Int64)
    (hm : openMergeForHead pr = false)
    (hc : (s.roundCap > 0 && t.rounds + 1 - t.conflictRounds >= s.roundCap) = true) :
    (countRound s t pr p).2 = capTells s t p := by
  unfold countRound capTells
  simp only [Id.run_bind, id_pure, id_run, id_bind, hm, Bool.false_eq_true, ↓reduceIte, hc, Bool.true_and,
    Bool.not_true]
  by_cases ht : (t.capTold != s.roundCap) = true
  · simp only [ht, ↓reduceIte]
    erw [forIn_append_map]
    simp
  · have hct : t.capTold = s.roundCap := by simpa using ht
    simp only [ht, Bool.false_eq_true, ↓reduceIte]
    simp [hct]

/-- Where the round is not at the cap, or a merge-forward is open, the count tells nothing. -/
theorem countRound_tells_none (s : State) (t : Task) (pr : PullRequest) (p : Int64)
    (h : openMergeForHead pr = true ∨ (s.roundCap > 0 && t.rounds + 1 - t.conflictRounds >= s.roundCap) = false) :
    (countRound s t pr p).2 = [] := by
  unfold countRound
  rcases h with h | h
  · simp only [Id.run_bind, id_pure, id_run, id_bind, h, ↓reduceIte]
  · by_cases hm : openMergeForHead pr = true
    · simp only [Id.run_bind, id_pure, id_run, id_bind, hm, ↓reduceIte]
    · simp only [Bool.not_eq_true] at hm
      simp [h, hm]

theorem capTells_cap (s : State) (t : Task) (p : Int64) : ∀ e ∈ capTells s t p, isCap e = true := by
  intro e he
  unfold capTells at he
  simp only [List.mem_append, List.mem_map, List.mem_singleton] at he
  split at he
  · rcases he with (he | rfl) | ⟨a, -, rfl⟩
    · simp at he; subst he; simp [isCap]
    · simp [isCap]
    · simp [isCap]
  · rcases he with (he | rfl) | ⟨a, -, rfl⟩
    · simp at he
    · simp [isCap]
    · simp [isCap]

/-- The cap's tells read no count of runs again. -/
theorem capTells_reruns (s : State) (t : Task) (p r : Int64) : capTells s { t with reruns := r } p = capTells s t p := by
  unfold capTells capAgents capPromptedWords capPromptWords taskSentence taskLabel isStepPlace stepAt
  rfl

/-- A rerun's tell is a notice of a kind other than the cap's. -/
theorem rerunTells_cap (s : State) (t : Task) (again : Bool) : ∀ e ∈ (rerunTells s t again).2, isCap e = false := by
  unfold rerunTells
  dsimp only
  repeat' split
  all_goals
    intro e he
    simp only [List.mem_cons, List.not_mem_nil, or_false] at he
    try (subst he; simp (config := { decide := true }) [isCap, EffectPost, EffectTell, EffectNotice,
      NoticePullRequestBlocked, NoticeRerunFresh, NoticeRerunController])

/-! ## Entering a task adds no effect of the cap's kinds -/

theorem moot_not_cap : ∀ e : Effect, e.kind = EffectMoot → isCap e = false := by
  intro e h; simp [isCap, h, EffectMoot, EffectPost, EffectTell, EffectNotice]

theorem count_ite_emit_cap (p : Effect → Bool) {c : Prop} [Decidable c] (X : Stepping) (E : Effect) :
    count p (if c then (emit X E).2 else X) = count p X + (if c ∧ p { E with id := X.s.lastEffect + 1 } = true then 1 else 0) := by
  by_cases hc : c
  · simp only [hc, ↓reduceIte, true_and, count_emit]
  · simp only [hc, ↓reduceIte, false_and, Nat.add_zero]

theorem count_ite_emit_cap_id (p : Effect → Bool) {c : Prop} [Decidable c] (X : Stepping) (E : Effect) :
    count p (@ite (Id Stepping) c _ (emit X E).2 X) =
      count p X + (if c ∧ p { E with id := X.s.lastEffect + 1 } = true then 1 else 0) :=
  count_ite_emit_cap p X E

macro "cap_kinds" : tactic =>
  `(tactic| simp (config := { decide := true }) only [isCap, EffectNotice, EffectMoot, EffectOpen, EffectOweTask,
    EffectAwaitAgent, EffectAwaitChildren, EffectTakeMerge, EffectTellCloseHolds, EffectRecordDefect, EffectEndStep,
    EffectPost, EffectTell, NoticePullRequestBlocked, NoticeAwaitingChildren, NoticeRetroHeld, String.reduceBEq,
    count_mk, beq_self_eq_true, Bool.or_true, Bool.true_or, Bool.and_true, Bool.or_false, Bool.false_or,
    Bool.and_false, Bool.false_and, Bool.true_and, Bool.false_eq_true, ↓reduceIte, Nat.add_zero, and_false,
    false_and, and_true, true_and, ite_self])

theorem cap_waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    count isCap (waitAgent st t step start since) = count isCap st := by
  have := count_mootAgentTask isCap moot_not_cap st t.id Core.EntrySuperseded
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, count, emit, List.countP_append, List.countP_singleton]
  simp only [count] at this
  simp [isCap, EffectOpen, EffectAwaitAgent, EffectPost, EffectTell, EffectNotice, this]

theorem count_ite_eq (p : Effect → Bool) {c : Prop} [Decidable c] (a b : Stepping) (k : Nat)
    (ha : count p a = k) (hb : count p b = k) : count p (if c then a else b) = k := by
  split
  · exact ha
  · exact hb

theorem count_ite_eq_id (p : Effect → Bool) {c : Prop} [Decidable c] (a b : Stepping) (k : Nat)
    (ha : count p a = k) (hb : count p b = k) : count p (@ite (Id Stepping) c _ a b) = k :=
  count_ite_eq p a b k ha hb

theorem cap_mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    count isCap (mootOwed st m by_) = count isCap st := count_mootOwed isCap moot_not_cap st m by_

theorem cap_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    count isCap (mootAgentTask st task by_) = count isCap st := count_mootAgentTask isCap moot_not_cap st task by_

/-- Closes `count isCap X = count isCap st` goals left with a conditional emit at the end. -/
macro "cap_finish" hn:ident : tactic =>
  `(tactic| (first
    | rfl
    | omega
    | (first
        | refine count_ite_eq _ _ _ _ ?_ ?_
        | refine count_ite_eq_id _ _ _ _ ?_ ?_
        | (symm; refine count_ite_eq _ _ _ _ ?_ ?_)
        | (symm; refine count_ite_eq_id _ _ _ _ ?_ ?_)) <;>
      (simp only [count_emit, count_tellEnded, count_remember, count_rememberHeld, count_forget, count_mk, owe,
         count_ite, count_ite', cap_mootOwed, cap_mootAgentTask]
       cap_kinds
       try simp only [$hn:ident, Bool.and_false, and_false, false_and, Bool.false_eq_true, ↓reduceIte, Nat.add_zero]
       try (repeat' split)
       all_goals first | rfl | omega)))

section
variable (n : Notice) (hn : (n.kind == NoticePullRequestBlocked) = false)
include hn


theorem cap_holdsStart (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) :
    count isCap (holdsStart st t mb c n).2 = count isCap st := by
  have hn' : (n.kind == "pr-blocked") = false := hn
  unfold holdsStart holdRetro awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  repeat' split
  all_goals
    try simp only [count_ite, count_ite', count_emit, count_tellEnded, count_mk]
    try cap_kinds
    try simp only [hn', Bool.and_false, and_false, false_and, Bool.false_eq_true, ↓reduceIte, Nat.add_zero]
    try (repeat' split)
  all_goals cap_finish hn'

theorem cap_takeMerge (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    count isCap (takeMerge st t step claim n) = count isCap st := by
  have hn' : (n.kind == "pr-blocked") = false := hn
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_emit, count_tellEnded, count_mk]
  cap_kinds
  simp only [hn', Bool.and_false, and_false, false_and, Bool.false_eq_true, ↓reduceIte, Nat.add_zero]

set_option maxHeartbeats 4000000 in
theorem cap_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (fromAgent : Bool) (failed : FailedInput) :
    count isCap (enterReady st t step claim mb c reason n fromAgent failed) = count isCap st := by
  have hn' : (n.kind == "pr-blocked") = false := hn
  have htm := fun x => cap_takeMerge n hn x t step claim
  have hmo := fun x m b => count_mootOwed isCap moot_not_cap x m b
  have hma := fun x k b => count_mootAgentTask isCap moot_not_cap x k b
  cases fromAgent
  all_goals
    unfold enterReady
    simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite_emit_cap, count_ite_emit_cap_id,
      count_ite, count_ite', count_emit, count_tellEnded, count_forget, count_remember, count_rememberHeld, hmo, hma,
      htm, count_mk, owe, Bool.not_false, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    cap_kinds
    try simp only [hn', Bool.and_false, and_false, false_and, Bool.false_eq_true, ↓reduceIte, Nat.add_zero]
    try (repeat' split)
    all_goals cap_finish hn'

/-- `enter` adds no effect of the cap's kinds, where its phase-finished notice is not one. -/
theorem cap_enter (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) :
    count isCap (enter st t mb c reason n) = count isCap st := by
  have h1 := cap_holdsStart n hn (forgetRunningAgent st t.id) t mb c
  rw [show count isCap (forgetRunningAgent st t.id) = count isCap st from count_forget _ _ _] at h1
  have hw := fun x a b d e => cap_waitAgent x a b d e
  have hr := fun a b c' d e f g h => cap_enterReady n hn a b c' d e f g h
  have hmo := fun x m b => count_mootOwed isCap moot_not_cap x m b
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c n = p at h1 ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at h1 ⊢
  rw [← h1]
  have hn' : (n.kind == "pr-blocked") = false := hn
  simp only [count_ite, count_ite', count_emit, count_tellEnded, count_rememberHeld, hmo, hw, hr, count_mk]
  cap_kinds
  try simp only [hn', Bool.and_false, and_false, false_and, Bool.false_eq_true, ↓reduceIte, Nat.add_zero]
  try (repeat' split)
  all_goals cap_finish hn'

end
end Workflow.Rows
