import Cores.Workflow.SettleAttest

/-!
# A rejoin enables nothing

A rejoin sends a task that implements nothing back to its first attesting place, waiting for its join (`Rejoined`): it
keeps the task's id, needs, line and heads, and its steps no longer stand passed. Every reader the settle of the
attestations decides by reads a task's steps passed only to require them: a join is ready only where each input
passed, a need is done only where it is done or passed and on main, an attester covers its inputs only where they
passed. While a task verifies, the rejoin instead holds a passed task, or one that waits for its attestation, waiting
for that verifying (`Waited`, `waitVerifying`): only its wait changes, and no reader of another task reads a wait. So where the tasks
`b` are the tasks `a` with some tasks rejoined or held so (`RejoinLe a b`), each of those readers that holds on `b`
holds on `a`: a ready join, the same join there (`joinInputs_rej`), the needs done (`inputsDone_rej`), an attestation
complete (`complete_rej`) and an open gate (`gateOpen_rej`). The join reads each need and implementation input but a
carried need that did not merge (`joinIds`, `carriedUnmerged`); where the join is ready on `b`, each of those passed on
`b`, so `b` holds there `a`'s task or `a`'s held, of the same carried mark, and the join reads the same ids
(`joinInputs_same`). A rejoin ends a task's carried mark (`Rejoined`, `endedUnmerged`), so an attesting step reads on
`a` what it reads on `b` but the inputs `a` marks (`attestedInputs_rej`), so it may read more on `b`
(`attestedInputs_thins`): not the same inputs, but an attester covered on `b` is covered on `a` (`attesterCovered_rej`).
The step of the settle's fixpoint that a pass moving no task leaves a state the next pass keeps
(`SettleStill.pass_after_still`) reads it: a pass's rejoins and holds make nothing finishable, rejoinable or movable in
the next pass.
-/

namespace Workflow

namespace RejoinMono

open SettleAttest

set_option linter.unusedSimpArgs false

/-! ## A rejoined task -/

theorem rejoined_stepsPassed (t : Task) : stepsPassed (Rejoined t) = false := by
  simp [stepsPassed, Rejoined]; decide

theorem rejoined_isDone (t : Task) : isDone (Rejoined t) = false := by
  simp [isDone, Rejoined]; decide

theorem rejoined_inputDone (t : Task) : inputDone (Rejoined t) = false := by
  simp [inputDone, standsOnMain, rejoined_isDone, rejoined_stepsPassed]

theorem rejoined_endedUnmerged (t : Task) : (Rejoined t).endedUnmerged = false := rfl

/-- A task held waiting for a verifying (`waitVerifying`): only its wait changes. -/
def Waited (t : Task) : Task := { t with wait := WaitVerifying }

/-- What `waitVerifying` leaves of a task: the task, or the task held waiting for the verifying. -/
theorem verifyingHeld_cases (t : Task) : verifyingHeld t = t ∨ verifyingHeld t = Waited t := by
  unfold verifyingHeld
  split
  · exact Or.inr rfl
  · exact Or.inl rfl

/-! ## Tasks with some rejoined -/

/-- `b` is `a` with some tasks rejoined, or held waiting for a verifying. -/
def RejoinLe (a b : List Task) : Prop :=
  a.length = b.length ∧ ∀ i, b.getD i default = a.getD i default ∨ b.getD i default = Rejoined (a.getD i default) ∨
    b.getD i default = Waited (a.getD i default)

theorem RejoinLe.refl (a : List Task) : RejoinLe a a := ⟨rfl, fun _ => Or.inl rfl⟩

/-- A field a rejoin and a hold keep reads the same of both lists. -/
theorem RejoinLe.map {α : Type} {a b : List Task} (h : RejoinLe a b) (f : Task → α)
    (hf : ∀ t, f (Rejoined t) = f t) : b.map f = a.map f := by
  apply List.ext_getElem (by simp [h.1])
  intro i h1 h2
  have hb : i < b.length := by simpa using h1
  have ha : i < a.length := by simpa using h2
  simp only [List.getElem_map]
  have hi := h.2 i
  have e1 : b.getD i default = b[i] := by simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hb]
  have e2 : a.getD i default = a[i] := by simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem ha]
  rw [e1, e2] at hi
  rcases hi with hi | hi | hi <;> rw [hi]
  · exact hf _
  · let t := a[i]
    calc
      f (Waited t) = f (Rejoined (Waited t)) := (hf (Waited t)).symm
      _ = f (Rejoined t) := rfl
      _ = f t := hf t

theorem RejoinLe.ids {a b : List Task} (h : RejoinLe a b) : b.map (·.id) = a.map (·.id) :=
  h.map (·.id) (fun _ => rfl)

theorem RejoinLe.taskOf {a b : List Task} (h : RejoinLe a b) (id : String) :
    (Workflow.taskOf b id).2 = (Workflow.taskOf a id).2 ∧
      ((Workflow.taskOf b id).1 = (Workflow.taskOf a id).1 ∨
        (Workflow.taskOf b id).1 = Rejoined (Workflow.taskOf a id).1 ∨
        (Workflow.taskOf b id).1 = Waited (Workflow.taskOf a id).1) := by
  unfold Workflow.taskOf
  rw [taskIndex_ids h.ids id]
  generalize taskIndex a id = p
  obtain ⟨i, ok⟩ := p
  cases ok
  · exact ⟨rfl, Or.inl rfl⟩
  · exact ⟨rfl, h.2 i⟩

/-- A task of `b` whose steps passed is `a`'s, or `a`'s held waiting for a verifying. -/
theorem RejoinLe.taskOf_passed {a b : List Task} (h : RejoinLe a b) (id : String)
    (hp : stepsPassed (Workflow.taskOf b id).1 = true) :
    (Workflow.taskOf b id).2 = (Workflow.taskOf a id).2 ∧
      ((Workflow.taskOf b id).1 = (Workflow.taskOf a id).1 ∨
        (Workflow.taskOf b id).1 = Waited (Workflow.taskOf a id).1) := by
  obtain ⟨hok, hv⟩ := h.taskOf id
  rcases hv with hv | hv | hv
  · exact ⟨hok, Or.inl hv⟩
  · rw [hv, rejoined_stepsPassed] at hp
    exact absurd hp (by decide)
  · exact ⟨hok, Or.inr hv⟩

/-- A task `b` holds carried from an ended change whose work did not merge, `a` holds so: a rejoin ends the mark, and a
hold keeps it. -/
theorem RejoinLe.marked {a b : List Task} (h : RejoinLe a b) (id : String)
    (hb : (Workflow.taskOf b id).1.endedUnmerged = true) : (Workflow.taskOf a id).1.endedUnmerged = true := by
  obtain ⟨-, hv⟩ := h.taskOf id
  rcases hv with hv | hv | hv
  · rw [← hv]; exact hb
  · rw [hv, rejoined_endedUnmerged] at hb
    exact absurd hb (by decide)
  · rw [hv] at hb
    exact hb

/-! ## Loops that stop early -/

/-- Two lists related element by element. -/
inductive All2 {α : Type} (rel : α → α → Prop) : List α → List α → Prop
  | nil : All2 rel [] []
  | cons {u v : α} {l m : List α} : rel u v → All2 rel l m → All2 rel (u :: l) (v :: m)

theorem forIn_congr_mem {α β : Type} (L : List α) (init : β) (f g : α → β → Id (ForInStep β))
    (h : ∀ a ∈ L, ∀ b, f a b = g a b) : forIn L init f = forIn L init g := by
  induction L generalizing init with
  | nil => rfl
  | cons a L ih =>
    rw [List.forIn_cons, List.forIn_cons, h a List.mem_cons_self init]
    congr 1
    funext r
    cases r with
    | done _ => rfl
    | yield r => exact ih r fun a ha b => h a (List.mem_cons_of_mem _ ha) b

/-- A loop that stops early with a result where a check fails, and otherwise goes on with no result, ends with no
result only where the check held of every element. -/
theorem forIn_none_all {α R A : Type} (P : α → Prop) (f : α → Option R × A → Id (ForInStep (Option R × A)))
    (hf : ∀ a acc, (P a ∧ ∃ acc', f a (none, acc) = .yield (none, acc')) ∨
      ∃ r acc', f a (none, acc) = .done (some r, acc')) :
    ∀ (L : List α) (acc : A), (forIn L ((none : Option R), acc) f).1 = none → ∀ a ∈ L, P a
  | [], _, _ => fun _ h => by simp at h
  | a :: L, acc, hn => by
    rw [List.forIn_cons] at hn
    rcases hf a acc with ⟨hp, acc', he⟩ | ⟨r, acc', he⟩
    · rw [he] at hn
      intro b hb
      rcases List.mem_cons.mp hb with rfl | hb
      · exact hp
      · exact forIn_none_all P f hf L acc' hn b hb
    · rw [he] at hn
      simp at hn

/-- A loop whose only early stop is with the result `v` ends with no result or with `v`. -/
theorem forIn_some_val {α R A : Type} (v : R) (f : α → Option R × A → Id (ForInStep (Option R × A)))
    (hf : ∀ a acc, (∃ acc', f a (none, acc) = .yield (none, acc')) ∨ ∃ acc', f a (none, acc) = .done (some v, acc')) :
    ∀ (L : List α) (acc : A) (r : R), (forIn L ((none : Option R), acc) f).1 = some r → r = v
  | [], _, _, h => by simp at h
  | a :: L, acc, r, hn => by
    rw [List.forIn_cons] at hn
    rcases hf a acc with ⟨acc', he⟩ | ⟨acc', he⟩
    · rw [he] at hn
      exact forIn_some_val v f hf L acc' r hn
    · rw [he] at hn
      exact (Option.some.inj hn).symm

/-- Two loops over related lists, each pass of the second the first's, or an early stop with a result: where the
second never stops early, both run alike. -/
theorem forIn_rel {α R A : Type} (rel : α → α → Prop) (fA fB : α → Option R × A → Id (ForInStep (Option R × A)))
    (h : ∀ u v acc, rel u v → fB u (none, acc) = fA v (none, acc) ∨ ∃ r acc', fB u (none, acc) = .done (some r, acc'))
    (hyA : ∀ v acc s', fA v (none, acc) = .yield s' → s'.1 = none) :
    ∀ (lB lA : List α), All2 rel lB lA → ∀ acc : A,
      (forIn lB ((none : Option R), acc) fB).1 = none →
        forIn lB ((none : Option R), acc) fB = forIn lA ((none : Option R), acc) fA
  | [], [], _, _, _ => rfl
  | [], _ :: _, hr, _, _ => nomatch hr
  | _ :: _, [], hr, _, _ => nomatch hr
  | u :: lB, v :: lA, hr, acc, hn => by
    cases hr with
    | cons huv hrest =>
      rw [List.forIn_cons, List.forIn_cons] at *
      rcases h u v acc huv with he | ⟨r, acc', he⟩
      · rw [he] at hn ⊢
        generalize hfa : fA v (none, acc) = q at hn ⊢
        cases q with
        | done s => rfl
        | yield s =>
          have hs : s.1 = none := hyA v acc s hfa
          obtain ⟨s1, s2⟩ := s
          simp only at hs
          subst hs
          exact forIn_rel rel fA fB h hyA lB lA hrest s2 hn
      · rw [he] at hn
        simp at hn

theorem all2_self {α : Type} (l : List α) : All2 (· = ·) l l := by
  induction l with
  | nil => exact All2.nil
  | cons a l ih => exact All2.cons rfl ih

/-- `lA` is `lB` with some elements dropped, each element kept related to its own. -/
inductive Thins {α : Type} (rel : α → α → Prop) : List α → List α → Prop
  | nil : Thins rel [] []
  | cons {u v : α} {l m : List α} : rel u v → Thins rel l m → Thins rel (u :: l) (v :: m)
  | skip {u : α} {l m : List α} : Thins rel l m → Thins rel (u :: l) m

theorem thins_refl {α : Type} : ∀ l : List α, Thins (· = ·) l l
  | [] => Thins.nil
  | _ :: l => Thins.cons rfl (thins_refl l)

/-- A list filtered by `Q` is the list filtered by `P` with some elements dropped, where `Q` keeps only what `P` keeps. -/
theorem thins_filter {α : Type} (P Q : α → Bool) (hPQ : ∀ a, Q a = true → P a = true) :
    ∀ L : List α, Thins (· = ·) (L.filter P) (L.filter Q)
  | [] => Thins.nil
  | a :: L => by
    by_cases hq : Q a = true
    · rw [List.filter_cons_of_pos (hPQ a hq), List.filter_cons_of_pos hq]
      exact Thins.cons rfl (thins_filter P Q hPQ L)
    · rw [List.filter_cons_of_neg hq]
      by_cases hp : P a = true
      · rw [List.filter_cons_of_pos hp]
        exact Thins.skip (thins_filter P Q hPQ L)
      · rw [List.filter_cons_of_neg hp]
        exact thins_filter P Q hPQ L

/-- Filtering by `Q` a list first filtered by `P` filters it by `Q`, where `Q` keeps only what `P` keeps. -/
theorem filter_of_le {α : Type} (P Q : α → Bool) (hPQ : ∀ a, Q a = true → P a = true) :
    ∀ L : List α, L.filter Q = (L.filter P).filter Q
  | [] => rfl
  | a :: L => by
    by_cases hq : Q a = true
    · rw [List.filter_cons_of_pos hq, List.filter_cons_of_pos (hPQ a hq), List.filter_cons_of_pos hq,
        ← filter_of_le P Q hPQ L]
    · rw [List.filter_cons_of_neg hq]
      by_cases hp : P a = true
      · rw [List.filter_cons_of_pos hp, List.filter_cons_of_neg hq]
        exact filter_of_le P Q hPQ L
      · rw [List.filter_cons_of_neg hp]
        exact filter_of_le P Q hPQ L

/-- A pass that keeps the loop's state leaves the loop over the rest. -/
theorem forIn_cons_yield {α S : Type} (f : α → S → Id (ForInStep S)) (u : α) (l : List α) (s : S)
    (he : f u s = .yield s) : forIn (u :: l) s f = forIn l s f := by
  rw [List.forIn_cons, he]
  all_goals rfl

/-- Two loops, the first over `lB` and the second over `lA`, `lB` with some elements dropped (`Thins`): each pass of
the first over a kept element the second's, or an early stop with a result, and each pass of the first that keeps its
state or stops early with a result. Where the first never stops early, both run alike. -/
theorem forIn_thins {α R A : Type} (rel : α → α → Prop) (fA fB : α → Option R × A → Id (ForInStep (Option R × A)))
    (h : ∀ u v acc, rel u v → fB u (none, acc) = fA v (none, acc) ∨ ∃ r acc', fB u (none, acc) = .done (some r, acc'))
    (hs : ∀ u acc, fB u (none, acc) = .yield (none, acc) ∨ ∃ r acc', fB u (none, acc) = .done (some r, acc'))
    (hyA : ∀ v acc s', fA v (none, acc) = .yield s' → s'.1 = none) :
    ∀ (lB lA : List α), Thins rel lB lA → ∀ acc : A,
      (forIn lB ((none : Option R), acc) fB).1 = none →
        forIn lB ((none : Option R), acc) fB = forIn lA ((none : Option R), acc) fA
  | [], [], _, _, _ => rfl
  | [], _ :: _, hr, _, _ => nomatch hr
  | u :: lB, v :: lA, hr, acc, hn => by
    cases hr with
    | cons huv hrest =>
      rw [List.forIn_cons, List.forIn_cons] at *
      rcases h u v acc huv with he | ⟨r, acc', he⟩
      · rw [he] at hn ⊢
        generalize hfa : fA v (none, acc) = q at hn ⊢
        cases q with
        | done s => rfl
        | yield s =>
          have hs' : s.1 = none := hyA v acc s hfa
          obtain ⟨s1, s2⟩ := s
          simp only at hs'
          subst hs'
          exact forIn_thins rel fA fB h hs hyA lB lA hrest s2 hn
      · rw [he] at hn
        simp at hn
    | skip hrest =>
      rw [List.forIn_cons] at hn
      rcases hs u acc with he | ⟨r, acc', he⟩
      · rw [he] at hn
        exact (forIn_cons_yield fB u lB _ he).trans (forIn_thins rel fA fB h hs hyA lB (v :: lA) hrest acc hn)
      · rw [he] at hn
        simp at hn
  | u :: lB, [], hr, acc, hn => by
    cases hr with
    | skip hrest =>
      rw [List.forIn_cons] at hn
      rcases hs u acc with he | ⟨r, acc', he⟩
      · rw [he] at hn
        exact (forIn_cons_yield fB u lB _ he).trans (forIn_thins rel fA fB h hs hyA lB [] hrest acc hn)
      · rw [he] at hn
        simp at hn

/-! ## What the joins read -/

theorem visitInputs_rej {a b : List Task} (h : RejoinLe a b) :
    ∀ (fuel : Nat) (id : String) (acc : List String × List String),
      visitInputs b fuel id acc = visitInputs a fuel id acc
  | 0, _, _ => rfl
  | fuel + 1, id, (seen, found) => by
    have ih := visitInputs_rej h fuel
    obtain ⟨hok, hv⟩ := h.taskOf id
    simp only [visitInputs]
    generalize Workflow.taskOf b id = p at hok hv
    generalize Workflow.taskOf a id = q at hok hv
    obtain ⟨u, ok⟩ := p
    obtain ⟨v, ok'⟩ := q
    dsimp only at hok hv ⊢
    subst hok
    have himp : implements u = implements v := by rcases hv with rfl | rfl | rfl <;> rfl
    have hn : u.needs = v.needs := by rcases hv with rfl | rfl | rfl <;> rfl
    have hfun : (fun acc need => visitInputs b fuel need acc) = (fun acc need => visitInputs a fuel need acc) := by
      funext acc need; exact ih need acc
    simp only [himp, hn, hfun]

theorem implementationInputs_rej {a b : List Task} (h : RejoinLe a b) (t : Task) :
    implementationInputs b t = implementationInputs a t := by
  have hneeds : b.map (fun u => u.needs.length) = a.map (fun u => u.needs.length) :=
    h.map _ (fun _ => rfl)
  have hfuel : needsFuel b t = needsFuel a t := by unfold needsFuel; rw [hneeds]
  unfold implementationInputs
  simp only [hfuel, visitInputs_rej h]
  congr 1
  congr 1
  funext s
  congr 1
  exact forIn_congr_ids h.ids _ _ fun u v r huv => by simp only [huv]

/-- Where the join of `t` is ready, each task it reads passed. -/
theorem joinIds_passed (tasks : List Task) (t : Task) (hr : (joinInputs tasks t).2 = true) :
    ∀ id ∈ joinIds tasks t, stepsPassed (Workflow.taskOf tasks id).1 = true := by
  unfold joinInputs at hr
  simp only [Id.run_bind] at hr
  revert hr
  generalize joinIds tasks t = L
  intro hr
  split at hr
  · rename_i r heq
    have hv := forIn_some_val ([], false) _ (fun a acc => by
      dsimp only
      split
      · exact Or.inr ⟨_, rfl⟩
      · split <;> exact Or.inl ⟨_, rfl⟩) L [] r heq
    rw [hv] at hr
    exact absurd hr (by decide)
  · rename_i heq
    refine forIn_none_all (fun id => stepsPassed (Workflow.taskOf tasks id).1 = true) _ (fun a acc => ?_) L [] heq
    dsimp only
    split
    · exact Or.inr ⟨_, _, rfl⟩
    · rename_i hc
      refine Or.inl ⟨?_, ?_⟩
      · simp only [Bool.or_eq_true, Bool.not_eq_true', not_or] at hc
        simpa using hc.1.2
      · split <;> exact ⟨_, rfl⟩

/-- Where the join of `t` is ready, each task it joins passed: one the join reads by `joinIds_passed`, and a carried
need it skips (`carriedUnmerged`) because the carried case reads only a passed need. -/
theorem joinInputs_passed (tasks : List Task) (t : Task) (hr : (joinInputs tasks t).2 = true) :
    ∀ id ∈ t.needs ++ implementationInputs tasks t, stepsPassed (Workflow.taskOf tasks id).1 = true := by
  intro id hid
  by_cases hc : carriedUnmerged (Workflow.taskOf tasks id).1 = true
  · exact carriedUnmerged_passed hc
  · exact joinIds_passed tasks t hr id (List.mem_filter.mpr ⟨hid, by simpa using hc⟩)

/-- Where `b` holds at each id `t`'s join could read `a`'s task, or `a`'s held waiting for a verifying, found alike,
the join of `t` reads alike on both: a hold keeps the carried case (`carriedUnmerged`) and each field the join reads. -/
theorem joinInputs_same {a b : List Task} (t : Task) (hi : implementationInputs b t = implementationInputs a t)
    (hsame : ∀ id ∈ t.needs ++ implementationInputs a t,
      (Workflow.taskOf b id).2 = (Workflow.taskOf a id).2 ∧
        ((Workflow.taskOf b id).1 = (Workflow.taskOf a id).1 ∨
          (Workflow.taskOf b id).1 = Waited (Workflow.taskOf a id).1)) :
    joinInputs b t = joinInputs a t := by
  have hids : joinIds b t = joinIds a t := by
    unfold joinIds
    rw [hi]
    refine List.filter_congr fun id hid => ?_
    obtain ⟨hok, hv⟩ := hsame id hid
    generalize Workflow.taskOf b id = p at hok hv
    generalize Workflow.taskOf a id = q at hok hv
    obtain ⟨u, ok⟩ := p
    obtain ⟨v, ok'⟩ := q
    dsimp only at hok hv ⊢
    subst hok
    rcases hv with rfl | rfl <;> rfl
  unfold joinInputs
  rw [hids]
  dsimp only
  congr 2
  apply forIn_congr_mem
  intro id hid r
  obtain ⟨hok, hv⟩ := hsame id (List.mem_filter.mp hid).1
  generalize Workflow.taskOf b id = p at hok hv
  generalize Workflow.taskOf a id = q at hok hv
  obtain ⟨u, ok⟩ := p
  obtain ⟨v, ok'⟩ := q
  dsimp only at hok hv ⊢
  subst hok
  rcases hv with rfl | rfl <;> rfl

/-- Where the join of `t` is ready on `b`, it is the same join on `a`. -/
theorem joinInputs_rej {a b : List Task} (h : RejoinLe a b) (t : Task) (hr : (joinInputs b t).2 = true) :
    joinInputs b t = joinInputs a t := by
  have hp := joinInputs_passed b t hr
  rw [implementationInputs_rej h t] at hp
  exact joinInputs_same t (implementationInputs_rej h t) fun id hid => h.taskOf_passed id (hp id hid)

theorem joinedCurrent_rej {a b : List Task} (h : RejoinLe a b) (t : Task) (hr : (joinInputs b t).2 = true) :
    joinedCurrent b t = joinedCurrent a t := by
  unfold joinedCurrent
  rw [joinInputs_rej h t hr]

theorem joinReady_rej {a b : List Task} (h : RejoinLe a b) (t : Task) (hr : (joinInputs b t).2 = true) :
    (joinInputs a t).2 = true := by
  rw [← joinInputs_rej h t hr]; exact hr

theorem inputsDone_rej {a b : List Task} (h : RejoinLe a b) (t : Task) (hd : inputsDone b t = true) :
    inputsDone a t = true := by
  unfold inputsDone at hd ⊢
  rw [List.all_eq_true] at hd ⊢
  intro id hid
  have hb := hd id hid
  obtain ⟨hok, hv⟩ := h.taskOf id
  rcases hv with hv | hv | hv
  · rw [← hok, ← hv]; exact hb
  · rw [hv, rejoined_inputDone] at hb
    simp at hb
  · rw [hv] at hb
    rw [← hok]
    exact hb

/-! ## What the attesters' coverage reads -/

/-- A state `sb` is `sa` with some tasks rejoined or held waiting for a verifying, as the attestation readers read
it. -/
structure Rej (sa sb : State) : Prop where
  tasks : RejoinLe sa.tasks sb.tasks
  attests : sb.attests = sa.attests
  evidence : sb.evidence = sa.evidence

/-- A task `sa` holds unmarked, `sb` holds unmarked: a rejoin or a hold sets no carried mark (`RejoinLe.marked`). -/
theorem Rej.unmarked {sa sb : State} (h : Rej sa sb) (id : String)
    (hq : (!(Workflow.taskOf sa.tasks id).1.endedUnmerged) = true) :
    (!(Workflow.taskOf sb.tasks id).1.endedUnmerged) = true := by
  cases hb : (Workflow.taskOf sb.tasks id).1.endedUnmerged
  · rfl
  · rw [h.tasks.marked id hb] at hq
    exact absurd hq (by decide)

/-- What an attesting step reads on `sa` it reads on `sb`, in order, and maybe more (`Thins`): `sb` reads alike the
plan's attests and the implementation inputs, and keeps a carried mark only where `sa` holds it (`Rej.unmarked`): a
rejoin ends the mark (`Rejoined`), which adds the task to the reads of each step that reads it, and a hold keeps it. -/
theorem attestedInputs_thins {sa sb : State} (h : Rej sa sb) (t : Task) (p : Int64) :
    Thins (· = ·) (attestedInputs sb t p) (attestedInputs sa t p) := by
  unfold attestedInputs
  rw [h.attests, implementationInputs_rej h.tasks t]
  generalize stepAt t p = sp
  obtain ⟨step, ok⟩ := sp
  dsimp only
  by_cases h1 : (!sa.attests) = true
  · rw [if_pos h1, if_pos h1]
    exact Thins.nil
  · rw [if_neg h1, if_neg h1]
    by_cases h2 : (!ok || !step.attests) = true
    · rw [if_pos h2, if_pos h2]
      exact Thins.nil
    · rw [if_neg h2, if_neg h2]
      by_cases h3 : implements t = true
      · rw [if_pos h3, if_pos h3]
        exact thins_refl _
      · rw [if_neg h3, if_neg h3]
        exact thins_filter _ _ h.unmarked _

/-- **What an attesting step reads on `sa` is what it reads on `sb`, but the inputs `sa` marks**: a step of a task
that implements reads its own work on both; a step of any other task reads on `sa` each input it reads on `sb` but
those carried on `sa` from an ended change whose work did not merge (`endedUnmerged`), the inputs whose mark a rejoin
ended. So not the same inputs (`Witnesses.MarkReadByAttester.rej_needs_mark`). -/
theorem attestedInputs_rej {sa sb : State} (h : Rej sa sb) (t : Task) (p : Int64) :
    attestedInputs sa t p = if implements t then attestedInputs sb t p
      else (attestedInputs sb t p).filter fun id => !(Workflow.taskOf sa.tasks id).1.endedUnmerged := by
  by_cases h3 : implements t = true
  · rw [if_pos h3]
    unfold attestedInputs
    rw [h.attests]
    generalize stepAt t p = sp
    obtain ⟨step, ok⟩ := sp
    dsimp only
    rw [if_pos h3, if_pos h3]
  · rw [if_neg h3]
    unfold attestedInputs
    rw [h.attests, implementationInputs_rej h.tasks t]
    generalize stepAt t p = sp
    obtain ⟨step, ok⟩ := sp
    dsimp only
    by_cases h1 : (!sa.attests) = true
    · rw [if_pos h1, if_pos h1]
      all_goals rfl
    · rw [if_neg h1, if_neg h1]
      by_cases h2 : (!ok || !step.attests) = true
      · rw [if_pos h2, if_pos h2]
        all_goals rfl
      · rw [if_neg h2, if_neg h2, if_neg h3, if_neg h3]
        exact filter_of_le _ _ h.unmarked _

theorem attesterCovered_rejoined (s : State) (u : Task) : attesterCovered s (Rejoined u) = attesterCovered s u := rfl

theorem implementationInputs_rejoined (tasks : List Task) (u : Task) :
    implementationInputs tasks (Rejoined u) = implementationInputs tasks u := rfl

theorem attesterCovered_waited (s : State) (u : Task) : attesterCovered s (Waited u) = attesterCovered s u := rfl

theorem implementationInputs_waited (tasks : List Task) (u : Task) :
    implementationInputs tasks (Waited u) = implementationInputs tasks u := rfl

/-- Where an attester covers its inputs on `sb`, it covers them on `sa`: each input it reads on `sa` it reads on `sb`
(`attestedInputs_thins`), and an input it reads passed on `sb` passed on `sa`, at the same head. -/
theorem attesterCovered_rej {sa sb : State} (h : Rej sa sb) (t : Task) (hc : attesterCovered sb t = true) :
    attesterCovered sa t = true := by
  unfold attesterCovered at hc ⊢
  simp only [Id.run_bind, h.evidence] at hc ⊢
  split at hc
  · rename_i r heq
    have hr := forIn_some_val false _ (fun x acc => by
      dsimp only
      split
      · simp only [Rows.id_bind]
        split
        · rename_i r' heq'
          have := forIn_some_val false _ (fun id u => by
            try dsimp only
            split
            · exact Or.inr ⟨(), rfl⟩
            · exact Or.inl ⟨(), rfl⟩) _ () r' heq'
          subst this
          exact Or.inr ⟨acc, rfl⟩
        · exact Or.inl ⟨_, rfl⟩
      · exact Or.inl ⟨_, rfl⟩) t.line 1 r heq
    rw [hr] at hc
    exact absurd hc (by decide)
  · rename_i heq
    rw [← forIn_rel (· = ·) _ _ ?hh ?hy t.line t.line (all2_self _) 1 heq, heq]
    · rfl
    case hh =>
      intro u v acc huv
      subst huv
      dsimp only
      by_cases hsp : isStepPlace t acc = true
      · simp only [hsp, ↓reduceIte, Rows.id_bind]
        split
        · rename_i r heq'
          exact Or.inr ⟨r, acc, rfl⟩
        · rename_i heq'
          left
          rw [← forIn_thins (· = ·) _ _ ?ih ?is ?iy _ _ (attestedInputs_thins h t acc) () heq', heq']
          case ih =>
            intro id id' w hid
            subst hid
            try dsimp only
            obtain ⟨hok, hv⟩ := h.tasks.taskOf id
            generalize Workflow.taskOf sb.tasks id = p at hok hv
            generalize Workflow.taskOf sa.tasks id = q at hok hv
            obtain ⟨tb, ok⟩ := p
            obtain ⟨ta, ok'⟩ := q
            dsimp only at hok hv ⊢
            subst hok
            rcases hv with rfl | rfl | rfl
            rotate_right
            · exact Or.inl rfl
            · exact Or.inl rfl
            · by_cases hcb : ((!(evidenceOf sa.evidence id t.id acc).2 || (Rejoined ta).passedHead == "" ||
                  id != t.id && !stepsPassed (Rejoined ta) ||
                  (evidenceOf sa.evidence id t.id acc).1.sourceHead != (Rejoined ta).passedHead ||
                  (evidenceOf sa.evidence id t.id acc).1.verdict != VerdictPass ||
                  (evidenceOf sa.evidence id t.id acc).1.readHead == "") = true)
              · right
                exact ⟨false, (), by rw [if_pos hcb]; rfl⟩
              · left
                have hca : ¬ ((!(evidenceOf sa.evidence id t.id acc).2 || ta.passedHead == "" ||
                    id != t.id && !stepsPassed ta ||
                    (evidenceOf sa.evidence id t.id acc).1.sourceHead != ta.passedHead ||
                    (evidenceOf sa.evidence id t.id acc).1.verdict != VerdictPass ||
                    (evidenceOf sa.evidence id t.id acc).1.readHead == "") = true) := by
                  intro hca
                  apply hcb
                  simp only [rejoined_stepsPassed, Bool.not_false, Bool.and_true] at hcb ⊢
                  simp only [Bool.or_eq_true, Bool.and_eq_true] at hca ⊢
                  show _
                  rcases hca with ((((h1 | h1) | ⟨h1, -⟩) | h1) | h1) | h1
                  · exact Or.inl (Or.inl (Or.inl (Or.inl (Or.inl h1))))
                  · exact Or.inl (Or.inl (Or.inl (Or.inl (Or.inr h1))))
                  · exact Or.inl (Or.inl (Or.inl (Or.inr h1)))
                  · exact Or.inl (Or.inl (Or.inr h1))
                  · exact Or.inl (Or.inr h1)
                  · exact Or.inr h1
                simp only [hcb, hca, ↓reduceIte]
          case is =>
            intro id w
            try dsimp only
            split
            · exact Or.inr ⟨false, (), rfl⟩
            · exact Or.inl rfl
          case iy =>
            intro id w s' hy
            try dsimp only at hy
            split at hy
            · cases hy
            · cases hy; rfl
      · simp only [hsp, Bool.false_eq_true, ↓reduceIte]
        first | exact Or.inl rfl | exact Or.inl trivial | simp
    case hy =>
      intro v acc s' hy
      try dsimp only at hy
      split at hy
      · simp only [Rows.id_bind] at hy
        split at hy
        · cases hy
        · cases hy; rfl
      · cases hy; rfl

theorem visitReads_rej {a b : List Task} (h : RejoinLe a b) (to : String) :
    ∀ (fuel : Nat) (id : String) (seen : List String), visitReads b to fuel id seen = visitReads a to fuel id seen
  | 0, _, _ => rfl
  | fuel + 1, id, seen => by
    have ih := visitReads_rej h to fuel
    obtain ⟨hok, hv⟩ := h.taskOf id
    simp only [visitReads]
    generalize Workflow.taskOf b id = p at hok hv
    generalize Workflow.taskOf a id = q at hok hv
    obtain ⟨u, ok⟩ := p
    obtain ⟨v, ok'⟩ := q
    dsimp only at hok hv ⊢
    subst hok
    have hn : u.needs = v.needs := by rcases hv with rfl | rfl | rfl <;> rfl
    have hfun : (fun (r : Bool × List String) (need : String) => if r.1 then (true, r.2) else
        visitReads b to fuel need r.2) = (fun r need => if r.1 then (true, r.2) else visitReads a to fuel need r.2) := by
      funext r need; rw [ih]
    simp only [hn, ih]

theorem reads_rej {a b : List Task} (h : RejoinLe a b) (fr to : String) : reads b fr to = reads a fr to := by
  have hneeds : b.map (fun u => u.needs.length) = a.map (fun u => u.needs.length) :=
    h.map _ (fun _ => rfl)
  unfold reads
  rw [hneeds, visitReads_rej h]

private theorem attestation_at_mark_rej {a b : State} (h : Rej a b) (e : Attestation)
    (hm : (taskOf b.tasks e.task).1.endedUnmerged = (taskOf a.tasks e.task).1.endedUnmerged) :
    attestationDeclared b e = attestationDeclared a e ∧ attestationNamed b.tasks e = attestationNamed a.tasks e := by
  obtain ⟨hfound, hv⟩ := h.tasks.taskOf e.attester
  have hv' : (taskOf b.tasks e.attester).1.id = (taskOf a.tasks e.attester).1.id ∧
      (taskOf b.tasks e.attester).1.needs = (taskOf a.tasks e.attester).1.needs ∧
      (taskOf b.tasks e.attester).1.line = (taskOf a.tasks e.attester).1.line ∧
      (taskOf b.tasks e.attester).1.attestationTargets = (taskOf a.tasks e.attester).1.attestationTargets := by
    rcases hv with he | he | he <;> rw [he] <;> exact ⟨rfl, rfl, rfl, rfl⟩
  exact attestation_head_read_eq e h.attests hfound hv'.1 hv'.2.2.1 hv'.2.1 hv'.2.2.2
    (h.tasks.taskOf e.task).1 hm

private theorem skip_head_rej {a b : State} (h : Rej a b) (t : Task)
    (hm : ∀ id ∈ implementationInputs a.tasks t,
      (taskOf b.tasks id).1.endedUnmerged = (taskOf a.tasks id).1.endedUnmerged) (e : Attestation) :
    (!(implementationInputs b.tasks t).contains e.task || e.verdict != VerdictPass || reads b.tasks e.attester t.id ||
      !attestationDeclared b e || !attestationNamed b.tasks e) =
    (!(implementationInputs a.tasks t).contains e.task || e.verdict != VerdictPass || reads a.tasks e.attester t.id ||
      !attestationDeclared a e || !attestationNamed a.tasks e) := by
  rw [implementationInputs_rej h.tasks, reads_rej h.tasks]
  by_cases hi : e.task ∈ implementationInputs a.tasks t
  · obtain ⟨hd, hn⟩ := attestation_at_mark_rej h e (hm _ hi)
    rw [hd, hn]
  · have hno : (implementationInputs a.tasks t).contains e.task = false :=
      Bool.eq_false_iff.mpr fun hyes => hi (List.contains_iff_mem.mp hyes)
    simp [hno]

private theorem marks_rej_ready {a b : State} (h : Rej a b) (t : Task) (hr : (joinInputs b.tasks t).2 = true) :
    ∀ id ∈ implementationInputs a.tasks t,
      (taskOf b.tasks id).1.endedUnmerged = (taskOf a.tasks id).1.endedUnmerged := by
  intro id hid
  have hp := joinInputs_passed b.tasks t hr
  rw [implementationInputs_rej h.tasks] at hp
  obtain ⟨-, he | he⟩ := h.tasks.taskOf_passed id (hp id (List.mem_append_right _ hid))
  · rw [he]
  · rw [he] <;> rfl

theorem containsAttestationHeads_rej {sa sb : State} (h : Rej sa sb) (t : Task)
    (hr : (joinInputs sb.tasks t).2 = true) :
    containsAttestationHeads sb t = containsAttestationHeads sa t := by
  unfold containsAttestationHeads
  simp only [h.evidence, skip_head_rej h t (marks_rej_ready h t hr)]
  congr 3
  funext x r
  obtain ⟨hok, hv⟩ := h.tasks.taskOf x.task
  generalize Workflow.taskOf sb.tasks x.task = p at hok hv
  generalize Workflow.taskOf sa.tasks x.task = q at hok hv
  obtain ⟨u, ok⟩ := p
  obtain ⟨v, ok'⟩ := q
  dsimp only at hok hv ⊢
  subst hok
  rcases hv with rfl | rfl | rfl <;> rfl

theorem neededAttestationHeads_rej {sa sb : State} (h : Rej sa sb) (t : Task)
    (hm : ∀ id ∈ implementationInputs sa.tasks t,
      (taskOf sb.tasks id).1.endedUnmerged = (taskOf sa.tasks id).1.endedUnmerged) :
    neededAttestationHeads sb t = neededAttestationHeads sa t := by
  unfold neededAttestationHeads
  simp only [h.evidence, skip_head_rej h t hm]
  congr 3
  funext x r
  obtain ⟨hok, hv⟩ := h.tasks.taskOf x.task
  generalize Workflow.taskOf sb.tasks x.task = p at hok hv
  generalize Workflow.taskOf sa.tasks x.task = q at hok hv
  obtain ⟨u, ok⟩ := p
  obtain ⟨v, ok'⟩ := q
  dsimp only at hok hv ⊢
  subst hok
  rcases hv with rfl | rfl | rfl <;> rfl

/-- Where the join of `t` is ready on `sb`, a read of `t`'s own head stands on `sb` exactly where it stands on `sa`: a
rejoin keeps every input's passed head and the evidence (`readInputs`, main's `ReadStands`). -/
theorem readStands_rej {sa sb : State} (h : Rej sa sb) (t : Task) (hr : (joinInputs sb.tasks t).2 = true) :
    readStands sb t = readStands sa t := by
  have hi : readInputs sb t = readInputs sa t := by
    unfold readInputs
    rw [joinInputs_rej h.tasks t hr, neededAttestationHeads_rej h t (marks_rej_ready h t hr)]
  unfold readStands
  rw [hi]

theorem visitInputs_found (tasks : List Task) : ∀ (fuel : Nat) (id : String) (acc : List String × List String),
    (∀ x ∈ acc.2, implements (taskOf tasks x).1 = true) →
    ∀ x ∈ (visitInputs tasks fuel id acc).2, implements (taskOf tasks x).1 = true
  | 0, _, _, h => h
  | fuel + 1, id, (seen, found), h => by
    have key : ∀ (l : List String) (acc : List String × List String),
        (∀ x ∈ acc.2, implements (taskOf tasks x).1 = true) →
        ∀ x ∈ (l.foldl (fun acc need => visitInputs tasks fuel need acc) acc).2,
          implements (taskOf tasks x).1 = true := by
      intro l
      induction l with
      | nil => intro acc h; exact h
      | cons a l ih => intro acc h; exact ih _ (visitInputs_found tasks fuel a acc h)
    unfold visitInputs
    split
    · exact h
    · generalize hT : taskOf tasks id = p
      obtain ⟨u, ok⟩ := p
      dsimp only
      split
      · exact h
      · split
        · rename_i hu
          intro x hx
          rw [List.mem_append, List.mem_singleton] at hx
          rcases hx with hx | rfl
          · exact h x hx
          · rw [hT]; exact hu
        · exact key _ _ h

/-- An implementation input of a task implements. -/
theorem mem_implementationInputs_implements {tasks : List Task} {t : Task} {id : String}
    (h : id ∈ implementationInputs tasks t) : implements (taskOf tasks id).1 = true := by
  unfold implementationInputs at h
  simp only [Id.run_pure, Id.run_bind] at h
  generalize hA : (forIn (m := Id) t.needs (([] : List String), ([] : List String)) fun need s =>
    pure (ForInStep.yield (visitInputs tasks (needsFuel tasks t) need s))).run = acc at h
  have hacc : ∀ x ∈ acc.2, implements (taskOf tasks x).1 = true := by
    rw [← hA]
    refine forIn_invariant _ _ _ (fun (a : List String × List String) => ∀ x ∈ a.2,
      implements (taskOf tasks x).1 = true) (fun x hx => by simp at hx) ?_
    intro need a ha
    exact visitInputs_found tasks _ need a ha
  have key : ∀ (l : List Task) (init : List String), (∀ x ∈ init, x ∈ acc.2) →
      ∀ x ∈ (forIn (m := Id) l init fun u s =>
        if acc.2.contains u.id = true then pure (ForInStep.yield (s ++ [u.id])) else pure (ForInStep.yield s)).run,
        x ∈ acc.2 := by
    intro l init hi
    refine forIn_invariant _ _ _ (fun (l : List String) => ∀ x ∈ l, x ∈ acc.2) hi ?_
    intro u l hl
    split
    · rename_i hc
      intro x hx
      change x ∈ l ++ [u.id] at hx
      rw [List.mem_append, List.mem_singleton] at hx
      rcases hx with hx | rfl
      · exact hl x hx
      · simpa using hc
    · exact hl
  exact hacc id (key tasks [] (fun x hx => by simp at hx) id h)

/-- Where each task `b` rejoined implements nothing, `b` holds each task that implements as `a` does. -/
theorem RejoinLe.taskOf_implements {a b : List Task} (h : RejoinLe a b)
    (himp : ∀ i, b.getD i default ≠ a.getD i default → implements (a.getD i default) = false) (id : String)
    (hi : implements (Workflow.taskOf a id).1 = true) : Workflow.taskOf b id = Workflow.taskOf a id := by
  unfold Workflow.taskOf at hi ⊢
  rw [taskIndex_ids h.ids id]
  generalize taskIndex a id = p at hi ⊢
  obtain ⟨i, ok⟩ := p
  cases ok
  · rfl
  · simp only [↓reduceIte] at hi ⊢
    by_cases he : b.getD i default = a.getD i default
    · rw [he]
    · rw [himp i he] at hi
      exact absurd hi (by decide)

/-- Where each task `sb` rejoined or held implements nothing and `t`'s needs are done on `sb`, a read of `t`'s own head
stands on `sb` exactly where it stands on `sa`: a rejoin takes no need of `t` (a rejoined task is not done), a hold
changes only a wait, and neither takes an implementation input (each implements). -/
theorem readStands_rej_done {sa sb : State} (h : Rej sa sb)
    (himp : ∀ i, sb.tasks.getD i default ≠ sa.tasks.getD i default → implements (sa.tasks.getD i default) = false)
    (t : Task) (hd : inputsDone sb.tasks t = true) : readStands sb t = readStands sa t := by
  have hsame : ∀ id ∈ t.needs ++ implementationInputs sa.tasks t,
      (Workflow.taskOf sb.tasks id).2 = (Workflow.taskOf sa.tasks id).2 ∧
      ((Workflow.taskOf sb.tasks id).1 = (Workflow.taskOf sa.tasks id).1 ∨
        (Workflow.taskOf sb.tasks id).1 = Waited (Workflow.taskOf sa.tasks id).1) := by
    intro id hid
    rcases List.mem_append.1 hid with hn | hm
    · obtain ⟨hok, hv⟩ := h.tasks.taskOf id
      rcases hv with hv | hv | hv
      · exact ⟨hok, Or.inl hv⟩
      · exfalso
        unfold inputsDone at hd
        rw [List.all_eq_true] at hd
        have hb := hd id hn
        rw [hv, rejoined_inputDone] at hb
        simp at hb
      · exact ⟨hok, Or.inr hv⟩
    · rw [h.tasks.taskOf_implements himp id (mem_implementationInputs_implements hm)]
      exact ⟨rfl, Or.inl rfl⟩
  have hj : joinInputs sb.tasks t = joinInputs sa.tasks t :=
    joinInputs_same t (implementationInputs_rej h.tasks t) hsame
  have hi : readInputs sb t = readInputs sa t := by
    unfold readInputs
    rw [hj, neededAttestationHeads_rej h t]
    intro id hid
    obtain ⟨-, hs | hs⟩ := hsame id (List.mem_append_right _ hid)
    · rw [hs]
    · rw [hs] <;> rfl
  unfold readStands
  rw [hi]

theorem rejoinLe_all2 : ∀ (a b : List Task), RejoinLe a b →
    All2 (fun u v => u = v ∨ u = Rejoined v ∨ u = Waited v) b a
  | [], [], _ => All2.nil
  | [], _ :: _, h => absurd h.1 (by simp)
  | _ :: _, [], h => absurd h.1 (by simp)
  | x :: a, y :: b, h => by
    refine All2.cons (by simpa using h.2 0) (rejoinLe_all2 a b ⟨by simpa using h.1, fun i => ?_⟩)
    simpa using h.2 (i + 1)

/-- Where the attesters reachable from `required` cover their inputs on `sb`, they do on `sa`, and the required ids
grow alike. -/
theorem attestedPass_rej {sa sb : State} (h : Rej sa sb) (required : List String) (x : List String × Bool)
    (hp : attestedPass sb required = some x) : attestedPass sa required = some x := by
  unfold attestedPass at hp ⊢
  simp only [Id.run_bind] at hp ⊢
  split at hp
  · rename_i r heq
    have hr := forIn_some_val none _ (fun u acc => by
      try dsimp only
      split
      · exact Or.inl ⟨_, rfl⟩
      · split <;> (try dsimp only) <;> split
        all_goals first
          | exact Or.inl ⟨_, rfl⟩
          | (split
             · exact Or.inr ⟨_, rfl⟩
             · exact Or.inl ⟨_, rfl⟩)) sb.tasks _ r heq
    subst hr
    cases hp
  · rename_i heq
    rw [← forIn_rel (fun u v => u = v ∨ u = Rejoined v ∨ u = Waited v) _ _ ?hh ?hy sb.tasks sa.tasks
      (rejoinLe_all2 _ _ h.tasks) _ heq, heq]
    · exact hp
    case hh =>
      intro u v acc huv
      try dsimp only
      have hl : u.line = v.line := by rcases huv with rfl | rfl | rfl <;> rfl
      have hi : implements u = implements v := by rcases huv with rfl | rfl | rfl <;> rfl
      have hid : u.id = v.id := by rcases huv with rfl | rfl | rfl <;> rfl
      have hcov : attesterCovered sb u = attesterCovered sb v := by rcases huv with rfl | rfl | rfl <;> rfl
      have himpl : implementationInputs sb.tasks u = implementationInputs sa.tasks v := by
        rcases huv with rfl | rfl | rfl
        · exact implementationInputs_rej h.tasks u
        · rw [implementationInputs_rejoined]; exact implementationInputs_rej h.tasks v
        · rw [implementationInputs_waited]; exact implementationInputs_rej h.tasks v
      simp only [hl, hi, hid, hcov, himpl]
      by_cases hc : attesterCovered sb v = true
      · simp only [hc, attesterCovered_rej h v hc]
        exact Or.inl trivial
      · have hcf : attesterCovered sb v = false := by simpa using hc
        simp only [hcf, Bool.not_false, ↓reduceIte]
        by_cases h1 : (!v.line.any fun step => step.attests) = true
        · simp only [h1, ↓reduceIte]
          exact Or.inl trivial
        · simp only [h1, Bool.false_eq_true, ↓reduceIte]
          by_cases h2 : (!implements v) = true
          · simp only [h2, ↓reduceIte]
            by_cases h3 : (!(implementationInputs sa.tasks v).any fun id => acc.fst.contains id) = true
            · simp only [h3, ↓reduceIte]
              exact Or.inl trivial
            · simp only [h3, Bool.false_eq_true, ↓reduceIte]
              exact Or.inr ⟨_, _, rfl⟩
          · simp only [h2, Bool.false_eq_true, ↓reduceIte]
            by_cases h3 : (![v.id].any fun id => acc.fst.contains id) = true
            · simp only [h3, ↓reduceIte]
              exact Or.inl trivial
            · simp only [h3, Bool.false_eq_true, ↓reduceIte]
              exact Or.inr ⟨_, _, rfl⟩
    case hy =>
      intro v acc s' hy
      try dsimp only at hy
      split at hy
      · cases hy; rfl
      · split at hy <;> (try dsimp only at hy) <;> split at hy
        all_goals first
          | (cases hy; rfl)
          | (split at hy
             · cases hy
             · cases hy; rfl)

theorem growAttested_rej {sa sb : State} (h : Rej sa sb) :
    ∀ (fuel : Nat) (r : List String), growAttested sb fuel r = true → growAttested sa fuel r = true
  | 0, _, _ => rfl
  | fuel + 1, r, hg => by
    unfold growAttested at hg ⊢
    cases hp : attestedPass sb r with
    | none => rw [hp] at hg; cases hg
    | some x =>
      rw [hp] at hg
      rw [attestedPass_rej h r x hp]
      obtain ⟨r', g⟩ := x
      dsimp only at hg ⊢
      split at hg
      · rename_i hgt
        rw [if_pos hgt]
        exact growAttested_rej h fuel r' hg
      · rename_i hgt
        rw [if_neg hgt]

theorem taskAttested_rej {sa sb : State} (h : Rej sa sb) (task : String) (ht : taskAttested sb task = true) :
    taskAttested sa task = true := by
  unfold taskAttested at ht ⊢
  rw [h.tasks.1]
  exact growAttested_rej h _ _ ht

theorem joinedCurrent_ready (tasks : List Task) (t : Task) (h : joinedCurrent tasks t = true) :
    (joinInputs tasks t).2 = true := by
  unfold joinedCurrent at h
  revert h
  generalize joinInputs tasks t = p
  obtain ⟨inputs, ready⟩ := p
  cases ready
  · simp
  · intro _; rfl

/-- **An attestation complete on `sb` is complete on `sa`**: a rejoin makes no task's attestation complete. -/
theorem complete_rej {sa sb : State} (h : Rej sa sb) (t : Task) (hc : AttestationComplete sb t) :
    AttestationComplete sa t := by
  obtain ⟨h1, h2, h3, h4, h5, h6⟩ := hc
  have hr := joinedCurrent_ready _ _ h2
  refine ⟨inputsDone_rej h.tasks t h1, ?_, taskAttested_rej h t.id h3, attesterCovered_rej h t h4, ?_, ?_⟩
  · rw [← joinedCurrent_rej h.tasks t hr]; exact h2
  · rw [← containsAttestationHeads_rej h t hr]; exact h5
  · unfold passedHeadCurrent at h6 ⊢
    rw [← readStands_rej h t hr]; exact h6

theorem attestationCovered_rej {sa sb : State} (h : Rej sa sb) (t : Task) (p : Int64)
    (id : String) (hc : attestationCovered sb t p id = true) :
    attestationCovered sa t p id = true := by
  obtain ⟨_, hv⟩ := h.tasks.taskOf id
  have head : (taskOf sb.tasks id).1.passedHead = (taskOf sa.tasks id).1.passedHead := by
    rcases hv with e | e | e <;> rw [e] <;> rfl
  have passed : inputPassed (taskOf sb.tasks id).1 = true → inputPassed (taskOf sa.tasks id).1 = true := by
    intro hp
    rcases hv with e | e | e
    · simpa only [e] using hp
    · rw [e] at hp
      have hw : (WaitJoin == WaitAttestation) = false := by decide
      simp [inputPassed, rejoined_stepsPassed, waitsAtMergeGate, Rejoined, hw] at hp
    · rw [e] at hp
      have hw : (WaitVerifying == WaitAttestation) = false := by decide
      have hs : stepsPassed (Waited (taskOf sa.tasks id).1) = stepsPassed (taskOf sa.tasks id).1 := rfl
      exact Bool.or_eq_true.mpr (Or.inl (by simpa [inputPassed, hs, waitsAtMergeGate, Waited, hw] using hp))
  simp only [attestationCovered, h.evidence, head, Bool.and_eq_true, Bool.or_eq_true, and_assoc] at hc ⊢
  obtain ⟨he, hn, hi, hs, hv, hr⟩ := hc
  exact ⟨he, hn, hi.imp (fun e => e) passed, hs, hv, hr⟩

theorem gateAttestationsCovered_rej {sa sb : State} (h : Rej sa sb) (t : Task)
    (hc : gateAttestationsCovered sb t = true) : gateAttestationsCovered sa t = true := by
  unfold gateAttestationsCovered at hc ⊢
  refine List.all_eq_true.mpr fun a ha => ?_
  obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem ha
  let u := sa.tasks.getD i default
  let v := sb.tasks.getD i default
  have hib : i < sb.tasks.length := by rw [← h.tasks.1]; exact hi
  have hv : v ∈ sb.tasks := by simp [v, List.getD_eq_getElem?_getD, hib]
  have hab : v = u ∨ v = Rejoined u ∨ v = Waited u := h.tasks.2 i
  have hl : v.line = u.line := by rcases hab with e | e | e <;> rw [e] <;> rfl
  have ha' : sa.tasks[i] = u := by simp [u, List.getD_eq_getElem?_getD, hi]
  rw [ha']
  apply List.all_eq_true.mpr
  intro j hj
  let p := Int64.ofNat (j + 1)
  have hstep : isStepPlace v p = isStepPlace u p := by
    unfold isStepPlace stepAt
    rw [hl]
  have hj' : j ∈ List.range v.line.length := by rwa [hl]
  have hc' := List.all_eq_true.mp (List.all_eq_true.mp hc v hv) j hj'
  change (!isStepPlace u p || _) = true
  rw [hstep] at hc'
  cases hs : isStepPlace u p
  · simp [hs]
  · have allB : ((attestedInputs sb v p).all fun id =>
        !reads sb.tasks t.id id || attestationCovered sb v p id) = true := by simpa [hs] using hc'
    simp only [hs, Bool.not_true, Bool.false_or]
    refine List.all_eq_true.mpr fun key hk => ?_
    have inputs : attestedInputs sb v p = attestedInputs sb u p := by
      rcases hab with e | e | e <;> rw [e] <;> rfl
    have keyB : key ∈ attestedInputs sb v p := by
      rw [inputs]
      rw [attestedInputs_rej h u p] at hk
      split at hk
      · exact hk
      · exact (List.mem_filter.mp hk).1
    have hb := List.all_eq_true.mp allB key keyB
    rw [reads_rej h.tasks] at hb
    apply Bool.or_eq_true.mpr
    rcases Bool.or_eq_true.mp hb with hb | hb
    · exact Or.inl hb
    · have cover : attestationCovered sb v p key = attestationCovered sb u p key := by
        rcases hab with e | e | e <;> rw [e] <;> rfl
      exact Or.inr (attestationCovered_rej h u p key (cover ▸ hb))

theorem gateCoverage_rej {sa sb : State} (h : Rej sa sb) (t : Task) (hc : GateCoverage sb t) :
    GateCoverage sa t := by
  obtain ⟨hh, hn, hj, hg, hc⟩ := hc
  have hr := joinedCurrent_ready _ _ hj
  refine ⟨?_, inputsDone_rej h.tasks t hn, ?_, gateAttestationsCovered_rej h t hg, ?_⟩
  · unfold passedHeadCurrent at hh ⊢
    rw [← readStands_rej h t hr]
    exact hh
  · rw [← joinedCurrent_rej h.tasks t hr]
    exact hj
  · rw [← containsAttestationHeads_rej h t hr]
    exact hc

/-- A rejoin or hold leaves the planned step and the passed heads an auxiliary waiter checks. -/
theorem auxiliaryPending_rej {sa sb : State} (h : RejoinLe sa.tasks sb.tasks) (task : String)
    (hg : sb.generation = sa.generation) (hl : sb.lingers = sa.lingers)
    (hf : sb.outOfWorkflow = sa.outOfWorkflow) (hw : sb.agentWaiters = sa.agentWaiters)
    (hr : sb.openRuns = sa.openRuns)
    (ho : sb.owed.filter (fun o => o.task == task) = sa.owed.filter (fun o => o.task == task)) :
    auxiliaryPending sb task 0 = auxiliaryPending sa task 0 := by
  have fields id : (taskOf sb.tasks id).2 = (taskOf sa.tasks id).2 ∧
      (taskOf sb.tasks id).1.line = (taskOf sa.tasks id).1.line ∧
      (taskOf sb.tasks id).1.passedHead = (taskOf sa.tasks id).1.passedHead := by
    obtain ⟨hok, hv⟩ := h.taskOf id
    exact ⟨hok, by rcases hv with e | e | e <;> rw [e] <;> exact ⟨rfl, rfl⟩⟩
  have inputs (r : AuxiliaryRead) : auxiliaryInputsCurrent sb r = auxiliaryInputsCurrent sa r := by
    unfold auxiliaryInputsCurrent
    congr 1
    funext i
    simp only [(fields i.key).1, (fields i.key).2.2]
  have current (w : AgentWaiter) (r : AuxiliaryRead) :
      auxiliaryWaitCurrent sb w r = auxiliaryWaitCurrent sa w r := by
    unfold auxiliaryWaitCurrent
    dsimp only
    have step : stepAt (taskOf sb.tasks w.task).1 w.place = stepAt (taskOf sa.tasks w.task).1 w.place := by
      unfold stepAt
      rw [(fields w.task).2.1]
    simp only [hg, (fields w.task).1, isStepPlace, step, inputs, hl, hf]
  have waitTest (w : AgentWaiter) :
      w.start.auxiliaryRead.any (auxiliaryWaitCurrent sb w) =
        w.start.auxiliaryRead.any (auxiliaryWaitCurrent sa w) := by
    cases w.start.auxiliaryRead with
    | none => rfl
    | some r => exact current w r
  let owedTest := fun o : Owed => o.auxiliary && o.task == task && (0 == (0 : Int64) || o.place == 0)
  have owedFilter (os : List Owed) :
      os.any owedTest = (os.filter (fun o => o.task == task)).any owedTest := by
    induction os with
    | nil => rfl
    | cons o os ih =>
      cases htask : o.task == task <;> simp [List.filter_cons, owedTest, htask, ih]
  have owes : sb.owed.any owedTest = sa.owed.any owedTest := by
    rw [owedFilter sb.owed, ho, ← owedFilter sa.owed]
  unfold auxiliaryPending
  change (_ || sb.owed.any owedTest || _) = (_ || sa.owed.any owedTest || _)
  simp only [hw, waitTest, hr, hg, owes]

/-- A rejoin or hold cannot open a closed gate if the earlier state also has no
pending auxiliary run whenever the later state has none. -/
theorem gateOpen_rej {sa sb : State} (h : Rej sa sb) (t : Task)
    (hp : auxiliaryPending sb t.id 0 = false → auxiliaryPending sa t.id 0 = false)
    (hg : GateOpen sb t) : GateOpen sa t := by
  obtain ⟨h1, h2, h3⟩ := hg
  refine ⟨fun u hu hne hr => ?_, hp h2, h3.imp id (gateCoverage_rej h t)⟩
  rw [← reads_rej h.tasks] at hr
  obtain ⟨i, hi, hiu⟩ := List.getElem_of_mem hu
  have hib : i < sb.tasks.length := by rw [← h.tasks.1]; exact hi
  have hga : sa.tasks.getD i default = u := by simp [List.getD_eq_getElem?_getD, hi, hiu]
  have hmem : sb.tasks.getD i default ∈ sb.tasks := by
    simp [List.getD_eq_getElem?_getD, hib]
  rcases h.tasks.2 i with he | he | he
  · rw [hga] at he
    rw [he] at hmem
    exact h1 u hmem hne hr
  · rw [hga] at he
    have hd := h1 _ hmem (by rw [he]; exact hne) (by rw [he]; exact hr)
    rw [he, rejoined_inputDone] at hd
    exact absurd hd (by decide)
  · rw [hga] at he
    have hd := h1 _ hmem (by rw [he]; exact hne) (by rw [he]; exact hr)
    rw [he] at hd
    exact hd

end RejoinMono

end Workflow
