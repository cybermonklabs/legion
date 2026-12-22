import Cores.Workflow.C5Starts
import Cores.Workflow.SettleAttest

/-!
# A task is made done only through the settle of the attestations

LEGION's decision of 2026-12-16 16:46Z (INFRA-3570): a failure of an attester revokes each failed input, which goes
back to its last implementation step, and "it becomes done again only as any task does, through `finishAttested`".
This module holds what the statement over every step reads, and the gate's half of its proof: the gate of the settle
(`AttestationComplete`, whose `taskAttested` the copy's `finishPass` reads) gives a pass from every attester that reads
the task, at the task's passed head and read at a head of the attester's (`attested_of_taskAttested`), as the gate
reads it (`attesterCovered`, `Attest.lean`: `a.sourceHead != input.passedHead` with `input := taskOf s.tasks id`, and
`a.readHead == ""`, refuse); guarantee 7a(1) of INFRA-3570's plan and CHECK's assumption DK-6. What an attester reads
depends only on the tasks' ids, needs and lines (`shape`), the plan's attests, the evidence, and the carried mark of the
task it would read (`attestedAs`, `attested_congr`). The walk over every function of the copy is `DoneOnlyWalk.lean`.
-/

namespace Workflow

namespace DoneOnly

/-- The fields of a task that say what it attests and what attests it, but for a carried mark (`endedUnmerged`), which
`attestedAs` reads apart: its id, needs, line and named attestation targets. -/
abbrev TaskShape := String × List String × List LineStep × Option (List String)

def shape (t : Task) : TaskShape := (t.id, t.needs, t.line, t.attestationTargets)

/-- Every attester of `s` that reads `id` at a place of its line, as the gate reads them (`attesterCovered`), holds a
pass for it there in `s`'s evidence, at `id`'s passed head (the head of the attested task, not the attester's) and read
at a head of the attester's, as the gate requires (`Attest.lean`'s `attesterCovered`: `a.sourceHead != input.passedHead`
or `a.readHead == ""` refuses, with `input := taskOf s.tasks id`). -/
def AttestedByAll (s : State) (id : String) : Prop :=
  ∀ X ∈ s.tasks, ∀ k < X.line.length, isStepPlace X (Int64.ofNat (k + 1)) = true →
    id ∈ attestedInputs s X (Int64.ofNat (k + 1)) →
    ∃ e ∈ s.evidence, e.task = id ∧ e.attester = X.id ∧ e.position = Int64.ofNat (k + 1) ∧ e.verdict = VerdictPass ∧
      e.sourceHead = (taskOf s.tasks id).1.passedHead ∧ e.readHead ≠ ""

/-- `AttestedByAll` with the head the passes are at given: every attester of `s` that reads `id` holds a pass for it at
`head`, read at a head of its own. The walk (`DoneOnlyWalk.lean`) carries it with the head of the task it writes. -/
def AttestedAtHead (s : State) (id head : String) : Prop :=
  ∀ X ∈ s.tasks, ∀ k < X.line.length, isStepPlace X (Int64.ofNat (k + 1)) = true →
    id ∈ attestedInputs s X (Int64.ofNat (k + 1)) →
    ∃ e ∈ s.evidence, e.task = id ∧ e.attester = X.id ∧ e.position = Int64.ofNat (k + 1) ∧ e.verdict = VerdictPass ∧
      e.sourceHead = head ∧ e.readHead ≠ ""

theorem attestedByAll_iff {s : State} {id : String} :
    AttestedByAll s id ↔ AttestedAtHead s id (taskOf s.tasks id).1.passedHead := Iff.rfl

/-- With distinct ids, the task of the id of the task at `i` is that task. -/
theorem taskOf_at {l : List Task} (hN : (l.map (·.id)).Nodup) {i : Nat} (hi : i < l.length) :
    (taskOf l (l.getD i default).id).1 = l.getD i default := by
  unfold taskOf
  rw [C5Frames.taskIndex_nodup hN hi]
  rfl

/-- With distinct ids, a task of the list read back at its own id's index. -/
theorem getD_taskIndex_of_mem {l : List Task} (hN : (l.map (·.id)).Nodup) {t : Task} (ht : t ∈ l) :
    l.getD (taskIndex l t.id).1 default = t := by
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem ht
  have e : l.getD j default = l[j] := by rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]
  have hi := Rows.taskIndex_nodup hN hj
  rw [e] at hi
  rw [hi, e]

/-! ## What an attester reads depends on the shapes alone -/

theorem shape_eq {u v : Task} (h : shape u = shape v) : u.id = v.id ∧ u.needs = v.needs ∧ u.line = v.line := by
  have h' : u.id = v.id ∧ u.needs = v.needs ∧ u.line = v.line ∧
      u.attestationTargets = v.attestationTargets := by simpa [shape] using h
  exact ⟨h'.1, h'.2.1, h'.2.2.1⟩

theorem shape_targets {u v : Task} (h : shape u = shape v) : u.attestationTargets = v.attestationTargets :=
  congrArg (fun k : TaskShape => k.2.2.2) h

theorem ids_of_shape {a b : List Task} (h : a.map shape = b.map shape) : a.map (·.id) = b.map (·.id) := by
  have := congrArg (List.map Prod.fst) h
  simpa [List.map_map, Function.comp_def, shape] using this

theorem length_of_shape {a b : List Task} (h : a.map shape = b.map shape) : a.length = b.length := by
  simpa using congrArg List.length h

theorem getD_shape {a b : List Task} (h : a.map shape = b.map shape) (i : Nat) :
    shape (a.getD i default) = shape (b.getD i default) := by
  have h' := congrArg (fun l => l[i]?) h
  simp only [List.getElem?_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  rcases ha : a[i]? with _ | x <;> rcases hb : b[i]? with _ | y <;> simp_all

theorem taskOf_shape {a b : List Task} (h : a.map shape = b.map shape) (id : String) :
    (taskOf a id).2 = (taskOf b id).2 ∧ shape (taskOf a id).1 = shape (taskOf b id).1 := by
  unfold taskOf
  rw [SettleAttest.taskIndex_ids (ids_of_shape h) id]
  generalize taskIndex b id = p
  obtain ⟨i, ok⟩ := p
  cases ok
  · exact ⟨rfl, rfl⟩
  · exact ⟨rfl, getD_shape h i⟩

theorem implements_shape {u v : Task} (h : shape u = shape v) : implements u = implements v := by
  unfold implements; rw [(shape_eq h).2.2]

theorem visitInputs_shape {a b : List Task} (h : a.map shape = b.map shape) :
    ∀ (fuel : Nat) (id : String) (acc : List String × List String),
      visitInputs a fuel id acc = visitInputs b fuel id acc
  | 0, _, _ => rfl
  | fuel + 1, id, (seen, found) => by
    have ih := visitInputs_shape h fuel
    obtain ⟨hok, hv⟩ := taskOf_shape h id
    simp only [visitInputs]
    generalize taskOf a id = p at hok hv
    generalize taskOf b id = q at hok hv
    obtain ⟨u, ok⟩ := p
    obtain ⟨v, ok'⟩ := q
    dsimp only at hok hv ⊢
    subst hok
    have himp := implements_shape hv
    have hn := (shape_eq hv).2.1
    have hfun : (fun acc need => visitInputs a fuel need acc) = (fun acc need => visitInputs b fuel need acc) := by
      funext acc need; exact ih need acc
    simp only [himp, hn, hfun]

theorem implementationInputs_shape {a b : List Task} (h : a.map shape = b.map shape) {t u : Task}
    (htu : shape t = shape u) : implementationInputs a t = implementationInputs b u := by
  have hneeds : a.map (fun u => u.needs.length) = b.map (fun u => u.needs.length) := by
    have := congrArg (List.map (fun v : TaskShape => v.2.1.length)) h
    simpa [List.map_map, Function.comp_def, shape] using this
  have hn := (shape_eq htu).2.1
  have hfuel : needsFuel a t = needsFuel b u := by unfold needsFuel; rw [hneeds, hn]
  unfold implementationInputs
  simp only [hfuel, visitInputs_shape h, hn]
  congr 1
  congr 1
  funext s
  congr 1
  exact SettleAttest.forIn_congr_ids (ids_of_shape h) _ _ fun u v r huv => by simp only [huv]

theorem stepAt_shape {u v : Task} (h : shape u = shape v) (p : Int64) : stepAt u p = stepAt v p := by
  unfold stepAt; rw [(shape_eq h).2.2]

theorem isStepPlace_shape {u v : Task} (h : shape u = shape v) (p : Int64) : isStepPlace u p = isStepPlace v p := by
  unfold isStepPlace; rw [stepAt_shape h]

theorem lastImplementation_shape {u v : Task} (h : shape u = shape v) : lastImplementation u = lastImplementation v := by
  unfold lastImplementation; rw [(shape_eq h).2.2]

/-- What an attesting step of `X` at `place` reads of a task whose carried mark is `m`: `attestedInputs`, read for that
task's mark. A task that implements reads itself from its last implementation on; any other its implementation inputs,
but none whose mark is set. -/
def attestedAs (s : State) (X : Task) (place : Int64) (m : Bool) : List String :=
  if !s.attests then []
  else
    let (step, ok) := stepAt X place
    if !ok || !step.attests then []
    else if implements X then
      if place < lastImplementation X then [] else [X.id]
    else if m then [] else implementationInputs s.tasks X

/-- An attesting step reads a task exactly where it reads it for that task's own carried mark. -/
theorem mem_attestedInputs_iff (s : State) (X : Task) (p : Int64) (id : String) :
    id ∈ attestedInputs s X p ↔ id ∈ attestedAs s X p (taskOf s.tasks id).1.endedUnmerged := by
  unfold attestedInputs attestedAs
  rcases stepAt X p with ⟨step, ok⟩
  dsimp only
  by_cases h1 : (!s.attests) = true
  · simp only [h1, ↓reduceIte]
  · simp only [h1, Bool.false_eq_true, ↓reduceIte]
    by_cases h2 : (!ok || !step.attests) = true
    · simp only [h2, ↓reduceIte]
    · simp only [h2, Bool.false_eq_true, ↓reduceIte]
      by_cases h3 : implements X = true
      · simp only [h3, ↓reduceIte]
      · simp only [h3, Bool.false_eq_true, ↓reduceIte]
        cases hm : (taskOf s.tasks id).1.endedUnmerged <;> simp [List.mem_filter, hm]

theorem attestedAs_shape {s s' : State} (ha : s.attests = s'.attests) (h : s.tasks.map shape = s'.tasks.map shape)
    {t u : Task} (htu : shape t = shape u) (p : Int64) (m : Bool) : attestedAs s t p m = attestedAs s' u p m := by
  unfold attestedAs
  rw [ha, stepAt_shape htu, implements_shape htu, lastImplementation_shape htu, (shape_eq htu).1,
    implementationInputs_shape h htu]

/-- `AttestedAtHead` with the attested task's carried mark given (`attestedAs`): every attester of `s` that reads `id`,
as a task of mark `m`, holds a pass for it at `head`, read at a head of its own. -/
def AttestedMarked (s : State) (id head : String) (m : Bool) : Prop :=
  ∀ X ∈ s.tasks, ∀ k < X.line.length, isStepPlace X (Int64.ofNat (k + 1)) = true →
    id ∈ attestedAs s X (Int64.ofNat (k + 1)) m →
    ∃ e ∈ s.evidence, e.task = id ∧ e.attester = X.id ∧ e.position = Int64.ofNat (k + 1) ∧ e.verdict = VerdictPass ∧
      e.sourceHead = head ∧ e.readHead ≠ ""

theorem attestedMarked_iff {s : State} {id head : String} :
    AttestedAtHead s id head ↔ AttestedMarked s id head (taskOf s.tasks id).1.endedUnmerged := by
  unfold AttestedAtHead AttestedMarked
  simp only [mem_attestedInputs_iff]

/-- The passes every attester holds for a task of a given carried mark are the same in two states of the same attests,
shapes and evidence. -/
theorem attestedMarked_congr {s s' : State} (ha : s.attests = s'.attests) (h : s.tasks.map shape = s'.tasks.map shape)
    (he : s.evidence = s'.evidence) {id head : String} {m : Bool} (hA : AttestedMarked s id head m) :
    AttestedMarked s' id head m := by
  intro X' hX' k hk hp hin
  obtain ⟨j, hj, hjX⟩ := List.getElem_of_mem hX'
  have hlen := length_of_shape h
  have hj' : j < s.tasks.length := by omega
  have hsh : shape s.tasks[j] = shape X' := by
    have := getD_shape h j
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj', List.getElem?_eq_getElem hj,
      Option.getD_some] at this
    rw [this, hjX]
  have hline := (shape_eq hsh).2.2
  obtain ⟨e, he', h1, h2, h3, h4⟩ := hA s.tasks[j] (List.getElem_mem hj') k (by rw [hline]; exact hk)
    (by rw [isStepPlace_shape hsh]; exact hp) (by rw [attestedAs_shape ha h hsh]; exact hin)
  exact ⟨e, he ▸ he', h1, h2.trans (shape_eq hsh).1, h3, h4⟩

/-- A set mark only drops reads: what an attesting step reads of a task of mark `true`, it reads of one of mark
`false`. -/
theorem attestedAs_mark (s : State) (X : Task) (p : Int64) {id : String} (h : id ∈ attestedAs s X p true) :
    id ∈ attestedAs s X p false := by
  unfold attestedAs at h ⊢
  generalize stepAt X p = sp at h ⊢
  obtain ⟨step, ok⟩ := sp
  dsimp only at h ⊢
  by_cases h1 : (!s.attests) = true
  · simp [h1] at h
  · simp only [h1, Bool.false_eq_true, ↓reduceIte] at h ⊢
    by_cases h2 : (!ok || !step.attests) = true
    · simp [h2] at h
    · simp only [h2, Bool.false_eq_true, ↓reduceIte] at h ⊢
      by_cases h3 : implements X = true
      · simpa only [h3, ↓reduceIte] using h
      · simp [h3] at h

/-- Every pass held for a task read as unmarked is held for it read as marked, which fewer steps read. -/
theorem attestedMarked_mark {s : State} {id head : String} (hA : AttestedMarked s id head false) :
    AttestedMarked s id head true :=
  fun X hX k hk hp hin => hA X hX k hk hp (attestedAs_mark s X _ hin)

/-- What every attester reads of a task, and the passes it holds for it at a head, carry from one state to another of
the same attests, shapes and evidence where that task, marked in the first, is marked in the second: a mark set only in
the second drops reads. -/
theorem attested_congr {s s' : State} (ha : s.attests = s'.attests) (h : s.tasks.map shape = s'.tasks.map shape)
    (he : s.evidence = s'.evidence) {id head : String}
    (hm : (taskOf s.tasks id).1.endedUnmerged = true → (taskOf s'.tasks id).1.endedUnmerged = true)
    (hA : AttestedAtHead s id head) : AttestedAtHead s' id head := by
  rw [attestedMarked_iff] at hA ⊢
  have h2 := attestedMarked_congr ha h he hA
  cases hb : (taskOf s'.tasks id).1.endedUnmerged
  · have hc : (taskOf s.tasks id).1.endedUnmerged = false := by
      cases hc : (taskOf s.tasks id).1.endedUnmerged
      · rfl
      · exact absurd (hm hc) (by rw [hb]; decide)
    rw [hc] at h2
    exact h2
  · cases hc : (taskOf s.tasks id).1.endedUnmerged
    · rw [hc] at h2
      exact attestedMarked_mark h2
    · rw [hc] at h2
      exact h2

/-! ## The gate gives a pass from every attester -/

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

/-- A loop of an `Option (Option γ)` early answer that never answers `some none` ran every pass, each keeping `P`. -/
theorem forIn_early_ne_none {α β γ : Type} [Inhabited α] {l : List α} {init : Option (Option γ) × β}
    {f : α → Option (Option γ) × β → Id (ForInStep (Option (Option γ) × β))}
    (P : Nat → Option (Option γ) × β → Prop)
    (hne : (Id.run (forIn l init f)).1 ≠ some none) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      (∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b') ∨
      (∃ b', f (l.getD n default) b = pure (ForInStep.done b') ∧ b'.1 = some none)) :
    P l.length (Id.run (forIn l init f)) := by
  rcases forIn_pos_early l init f P (fun b => b.1 = some none) h0 hs with hq | hp
  · exact absurd hq hne
  · exact hp

theorem ne_some_none_of_some_some {γ : Type} {o : Option (Option γ)} {x : γ} (h : o = some (some x)) :
    o ≠ some none := by
  rw [h]; intro h'; cases h'

theorem ne_some_none_of_none {γ : Type} {o : Option (Option γ)} (h : o = none) : o ≠ some none := by
  rw [h]; intro h'; cases h'

/-- The inner loop of `attestedPass`: each id of `L` not yet required is added. -/
def growReq (L req : List String) (g : Bool) : List String × Bool :=
  Id.run (forIn L (req, g) fun id (__s : List String × Bool) =>
    if (!__s.fst.contains id) = true then (pure (ForInStep.yield (__s.fst ++ [id], true)) : Id _)
    else pure (ForInStep.yield (__s.fst, __s.snd)))

theorem growReq_keeps (L req : List String) (g : Bool) : ∀ y ∈ req, y ∈ (growReq L req g).1 := by
  intro y hy
  unfold growReq
  refine forIn_inv (fun c : List String × Bool => y ∈ c.1) hy ?_
  intro a _ b hb
  split
  · exact List.mem_append_left _ hb
  · exact hb

/-- The ids an attester's steps read, as `attestedPass` reads them: itself where it implements, else its
implementation inputs. -/
def readsOf (s : State) (X : Task) : List String :=
  if implements X then [X.id] else implementationInputs s.tasks X

theorem any_contains_mono {l r1 r2 : List String} (h : l.any (fun id => r1.contains id) = true)
    (hs : ∀ y ∈ r1, y ∈ r2) : l.any (fun id => r2.contains id) = true := by
  simp only [List.any_eq_true, List.contains_iff_mem] at h ⊢
  obtain ⟨y, hy, hr⟩ := h
  exact ⟨y, hy, hs y hr⟩

/-- What `attestedPass` answers where it answers: every attester that reads an id required at its start is
covered. -/
theorem attestedPass_covered {s : State} {required : List String} {x : List String × Bool}
    (h : attestedPass s required = some x) :
    ∀ X ∈ s.tasks, X.line.any (fun step => step.attests) = true →
      (readsOf s X).any (fun id => required.contains id) = true → attesterCovered s X = true := by
  unfold attestedPass at h
  simp only [Id.run_bind] at h
  let P : Nat → Option (Option (List String × Bool)) × List String × Bool → Prop := fun n b =>
    b.1 = none ∧ (∀ y ∈ required, y ∈ b.2.1) ∧ ∀ j < n,
      (s.tasks.getD j default).line.any (fun step => step.attests) = true →
      (readsOf s (s.tasks.getD j default)).any (fun id => required.contains id) = true →
      attesterCovered s (s.tasks.getD j default) = true
  have hfin : ∀ b : Option (Option (List String × Bool)) × List String × Bool, P s.tasks.length b →
      ∀ X ∈ s.tasks, X.line.any (fun step => step.attests) = true →
        (readsOf s X).any (fun id => required.contains id) = true → attesterCovered s X = true := by
    intro b hb X hX
    obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hX
    have := hb.2.2 j hj
    simpa [List.getD_eq_getElem?_getD, hj] using this
  split at h <;>
    first
    | (rename_i r heq
       have hr : r = some x := by simpa using h
       subst hr
       have hne := ne_some_none_of_some_some heq
       clear heq h
       revert hne)
    | (rename_i heq
       have hne := ne_some_none_of_none heq
       clear heq h
       revert hne)
  all_goals
    intro hne
    refine hfin _ (forIn_early_ne_none P hne ⟨rfl, fun y hy => hy, fun j hj => absurd hj (Nat.not_lt_zero _)⟩ ?_)
    intro n hn b hb
    obtain ⟨b1, req, grew⟩ := b
    obtain ⟨hb1, hsub, hgood⟩ := hb
    dsimp only at hb1 hsub
    subst hb1
    have hP : ∀ (req' : List String) (g : Bool), (∀ y ∈ required, y ∈ req') →
        ((s.tasks.getD n default).line.any (fun step => step.attests) = true →
          (readsOf s (s.tasks.getD n default)).any (fun id => required.contains id) = true →
          attesterCovered s (s.tasks.getD n default) = true) → P (n + 1) (none, req', g) := by
      intro req' g hs' hA'
      refine ⟨rfl, hs', fun j hj => ?_⟩
      rcases Nat.lt_succ_iff_lt_or_eq.mp hj with hj | rfl
      · exact hgood j hj
      · exact hA'
    dsimp only
    generalize s.tasks.getD n default = A at hP ⊢
    by_cases hat : (A.line.any fun step => step.attests) = true
    · by_cases himp : implements A = true
      · by_cases hany : ([A.id].any fun id => req.contains id) = true
        · by_cases hcov : attesterCovered s A = true
          · refine Or.inl ⟨(none, (growReq [A.id] req grew).1, (growReq [A.id] req grew).2), ?_,
              hP _ _ (fun y hy => growReq_keeps _ _ _ y (hsub y hy)) (fun _ _ => hcov)⟩
            simp only [hat, himp, hany, hcov, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
            rfl
          · simp only [Bool.not_eq_true] at hcov
            refine Or.inr ⟨(some none, req, grew), ?_, rfl⟩
            simp only [hat, himp, hany, hcov, Bool.not_true, Bool.not_false, Bool.false_eq_true, ↓reduceIte]
        · refine Or.inl ⟨(none, req, grew), ?_, hP _ _ hsub (fun _ hr => ?_)⟩
          · simp only [Bool.not_eq_true] at hany
            simp only [hat, himp, hany, Bool.not_true, Bool.not_false, Bool.false_eq_true, ↓reduceIte]
          · simp only [readsOf, himp, ↓reduceIte] at hr
            exact absurd (any_contains_mono hr hsub) hany
      · simp only [Bool.not_eq_true] at himp
        by_cases hany : ((implementationInputs s.tasks A).any fun id => req.contains id) = true
        · by_cases hcov : attesterCovered s A = true
          · refine Or.inl ⟨(none, (growReq (implementationInputs s.tasks A) req grew).1,
              (growReq (implementationInputs s.tasks A) req grew).2), ?_,
              hP _ _ (fun y hy => growReq_keeps _ _ _ y (hsub y hy)) (fun _ _ => hcov)⟩
            simp only [hat, himp, hany, hcov, Bool.not_true, Bool.not_false, Bool.false_eq_true, ↓reduceIte]
            rfl
          · simp only [Bool.not_eq_true] at hcov
            refine Or.inr ⟨(some none, req, grew), ?_, rfl⟩
            simp only [hat, himp, hany, hcov, Bool.not_true, Bool.not_false, Bool.false_eq_true, ↓reduceIte]
        · refine Or.inl ⟨(none, req, grew), ?_, hP _ _ hsub (fun _ hr => ?_)⟩
          · simp only [Bool.not_eq_true] at hany
            simp only [hat, himp, hany, Bool.not_true, Bool.not_false, Bool.false_eq_true, ↓reduceIte]
          · simp only [readsOf, himp, Bool.false_eq_true, ↓reduceIte] at hr
            exact absurd (any_contains_mono hr hsub) hany
    · refine Or.inl ⟨(none, req, grew), ?_, hP _ _ hsub (fun h' => absurd h' hat)⟩
      simp only [Bool.not_eq_true] at hat
      simp only [hat, Bool.not_false, ↓reduceIte]

/-- A step that attests: its line has an attesting step. -/
theorem stepAt_attests {X : Task} {p : Int64} (hok : (stepAt X p).2 = true) (ha : (stepAt X p).1.attests = true) :
    X.line.any (fun step => step.attests) = true := by
  unfold stepAt at hok ha
  split at hok
  · cases hok
  · rename_i hc
    simp only [hc, Bool.false_eq_true, ↓reduceIte] at ha
    rw [List.getD_eq_getElem?_getD] at ha
    rcases hx : X.line[(p - 1).toNatClampNeg]? with _ | y
    · rw [hx] at ha; cases ha
    · rw [hx] at ha
      exact List.any_eq_true.mpr ⟨y, List.mem_of_getElem? hx, ha⟩

/-- An id an attester's step reads: the attester has an attesting step, and the id is one `attestedPass` reads. -/
theorem attests_of_mem {s : State} {X : Task} {p : Int64} {id : String} (h : id ∈ attestedInputs s X p) :
    X.line.any (fun step => step.attests) = true ∧ id ∈ readsOf s X := by
  unfold attestedInputs at h
  split at h
  · simp at h
  · generalize hst : stepAt X p = st at h
    obtain ⟨step, ok⟩ := st
    dsimp only at h
    split at h
    · simp at h
    · rename_i hc
      simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at hc
      have hany := stepAt_attests (X := X) (p := p) (by rw [hst]; exact hc.1) (by rw [hst]; exact hc.2)
      refine ⟨hany, ?_⟩
      unfold readsOf
      split at h
      · rename_i himp
        split at h
        · simp at h
        · simpa [himp] using h
      · rename_i himp
        simp only [List.mem_filter] at h
        simpa [himp] using h.1

/-- The gate of the settle gives a pass from every attester that reads the task, at the task's passed head and read at
a head of the attester's (`AttestationComplete` reads `taskAttested`, whose `attesterCovered` refuses an evidence row
whose `sourceHead` is not the input's `passedHead`, or whose `readHead` is empty). -/
theorem attested_of_taskAttested {s : State} {id : String} (h : taskAttested s id = true) : AttestedByAll s id := by
  unfold taskAttested at h
  simp only [growAttested] at h
  split at h
  · cases h
  · rename_i r g heq
    intro X hX k hk hp hin
    obtain ⟨hany, hr⟩ := attests_of_mem hin
    have hcov := attestedPass_covered heq X hX hany
      (List.any_eq_true.mpr ⟨id, hr, by simp⟩)
    have hb := attesterCovered_spec hcov k hk hp id hin
    simp only [coverBad, Bool.or_eq_false_iff, Bool.not_eq_false', bne_eq_false_iff_eq] at hb
    obtain ⟨⟨⟨⟨⟨hfound, -⟩, -⟩, hsrc⟩, hv⟩, hread⟩ := hb
    obtain ⟨he, h1, h2, h3⟩ := evidenceOf_found hfound
    exact ⟨_, he, h1, h2, h3, hv, hsrc, beq_eq_false_iff_ne.mp hread⟩

/--
info: 'Workflow.DoneOnly.attested_of_taskAttested' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms attested_of_taskAttested
/-- info: 'Workflow.DoneOnly.attested_congr' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms attested_congr

end DoneOnly

end Workflow
