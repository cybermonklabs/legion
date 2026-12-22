import Cores.Workflow.ProofsBase

/-!
# What the attestation group writes: `rejectedAttestation`, `returnAttested` and `settleAttestations`

The shapes `Proofs.lean` needs for the clauses of a valid report on an attesting plan (INFRA-6532
R9): what a round's rejection writes, what a return of failed inputs writes and tells, and what the
settle of the attestations does to each task. `ProofsBase.lean` holds the readings and the words
(`EvidenceOnly`, `forIn_invariant`, `bind_forIn_opt`) these use.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-! ## A round's rejection -/

/-- What `rejectedAttestation` writes: only evidence; nothing where it returns no work; and, where `t`'s own pull
request has not merged to main (LEGION 2026-12-17 22:52Z: no rejection returns a task whose own pull request merged to
main), no evidence and a return for a task that implements or a step that attests nothing. -/
theorem rejectedAttestation_shape (st : Stepping) (t : Task) (row : Row) :
    EvidenceOnly st (rejectedAttestation st t row).2 ∧
    ((rejectedAttestation st t row).1 = false → (rejectedAttestation st t row).2 = st) ∧
    (onMain t = false → (implements t = true ∨ attestedInputs st.s t t.«at» = []) →
      rejectedAttestation st t row = (true, st)) := by
  unfold rejectedAttestation
  simp only [Id.run_pure, Id.run_bind]
  split
  · rename_i hm
    exact ⟨⟨rfl, rfl⟩, fun _ => rfl, fun h => absurd hm (by simp [h])⟩
  split
  · exact ⟨⟨rfl, rfl⟩, fun h => absurd h (by simp), fun _ _ => rfl⟩
  rename_i hi
  split
  · exact ⟨⟨rfl, rfl⟩, fun h => absurd h (by simp), fun _ _ => rfl⟩
  rename_i hn
  have hcontra : ¬ (implements t = true ∨ attestedInputs st.s t t.«at» = []) := by
    rintro (h | h)
    · exact hi h
    · exact hn (by simp only [h, List.length_nil, beq_self_eq_true])
  split
  · refine bind_forIn_opt (c := (false, st)) (init := (none, ()))
      (Q := fun d => EvidenceOnly st d.2 ∧ (d.1 = false → d.2 = st) ∧
        (onMain t = false → (implements t = true ∨ attestedInputs st.s t t.«at» = []) →
          d = (true, st))) _ _ _ (Or.inl rfl) ?_ ?_
    · intro id b hb
      repeat' split
      all_goals simp only [ForInStep.run]
      all_goals first | exact Or.inr rfl | exact Or.inl rfl | exact hb
    · rintro p (hp | hp) <;> simp only [hp]
      · exact ⟨⟨rfl, rfl⟩, fun _ => rfl, fun _ h => absurd h hcontra⟩
      · exact ⟨⟨rfl, rfl⟩, fun _ => rfl, fun _ h => absurd h hcontra⟩
  repeat' split
  all_goals first
    | exact ⟨⟨rfl, rfl⟩, fun _ => rfl, fun _ h => absurd h hcontra⟩
    | exact ⟨⟨rfl, rfl⟩, fun h => absurd h (by simp), fun _ h => absurd h hcontra⟩

/-- What LEGION's rejection that returns nothing tells at the reviewer's completion (2026-12-17 22:48Z (i)(b), (iii),
(iv)): at most one role message, to the reviewer's role. -/
def ReviewerTells (l : List Effect) : Prop :=
  l.length ≤ 1 ∧ ∀ f ∈ l, f.kind = EffectRoleMessage ∧ f.message.role = Reviewer

/-- A step that writes only the state's told records and its effect allocator, and appends only the reviewer's tell
(`ReviewerTells`). -/
def TellsOnly (st p : Stepping) : Prop :=
  (∃ told last, p.s = { st.s with told, lastEffect := last }) ∧
  (∃ msgs, p.effects = st.effects ++ msgs ∧ ReviewerTells msgs) ∧ p.«at» = st.«at»

theorem TellsOnly.refl (st : Stepping) : TellsOnly st st :=
  ⟨⟨st.s.told, st.s.lastEffect, rfl⟩, ⟨[], by simp, by simp [ReviewerTells]⟩, rfl⟩

theorem TellsOnly.tasks {st p : Stepping} (h : TellsOnly st p) : p.s.tasks = st.s.tasks := by
  obtain ⟨⟨told, last, hs⟩, -, -⟩ := h
  rw [hs]

/-- What a rejection that returns nothing tells at any fact (Go `review.go:741-767` at ee7c1f79): at most one tell to
the reviewer's role, a role message, or, outside the reviewer's completion, a prompt (`EffectTell`, main's engine's cap
prompt: the failure on main and the engine's clarification). -/
def ReviewerPrompts (l : List Effect) : Prop :=
  l.length ≤ 1 ∧ ∀ f ∈ l, f.kind = EffectRoleMessage ∧ f.message.role = Reviewer ∨
    f.kind = EffectTell ∧ f.tell.role = Reviewer

/-- A step that writes only the state's told records and its effect allocator, and appends only the reviewer's tell
or prompt (`ReviewerPrompts`). -/
def PromptsOnly (st p : Stepping) : Prop :=
  (∃ told last, p.s = { st.s with told, lastEffect := last }) ∧
  (∃ msgs, p.effects = st.effects ++ msgs ∧ ReviewerPrompts msgs) ∧ p.«at» = st.«at»

theorem PromptsOnly.refl (st : Stepping) : PromptsOnly st st :=
  ⟨⟨st.s.told, st.s.lastEffect, rfl⟩, ⟨[], by simp, by simp [ReviewerPrompts]⟩, rfl⟩

theorem PromptsOnly.tasks {st p : Stepping} (h : PromptsOnly st p) : p.s.tasks = st.s.tasks := by
  obtain ⟨⟨told, last, hs⟩, -, -⟩ := h
  rw [hs]

theorem TellsOnly.prompts {st p : Stepping} (h : TellsOnly st p) : PromptsOnly st p := by
  obtain ⟨hs, ⟨msgs, he, hl, hm⟩, ha⟩ := h
  exact ⟨hs, ⟨msgs, he, hl, fun f hf => Or.inl (hm f hf)⟩, ha⟩

/-- `tellReviewerOnce` writes its told record and tells the reviewer by a role message or a prompt, or does nothing. -/
theorem tellReviewerOnce_prompts (st : Stepping) (t : Task) (row : Row) (other : Nat) (kind : String) (prompt : Bool)
    (words : String → String → String) : PromptsOnly st (tellReviewerOnce st t row other kind prompt words) := by
  unfold tellReviewerOnce
  dsimp only [Id.run, pure, bind]
  split
  · exact PromptsOnly.refl st
  · split
    · split
      · exact ⟨⟨_, _, rfl⟩, ⟨[_], rfl, by simp [ReviewerPrompts, EffectTell]⟩, rfl⟩
      · exact ⟨⟨_, _, rfl⟩, ⟨[_], rfl, by simp [ReviewerPrompts]⟩, rfl⟩
    · exact ⟨⟨_, _, rfl⟩, ⟨[], by simp, by simp [ReviewerPrompts]⟩, rfl⟩

/-- `tellReviewerOnce` with no prompt writes its told record and tells the reviewer by a role message, or does
nothing. -/
theorem tellReviewerOnce_shape (st : Stepping) (t : Task) (row : Row) (other : Nat) (kind : String)
    (words : String → String → String) : TellsOnly st (tellReviewerOnce st t row other kind false words) := by
  unfold tellReviewerOnce
  dsimp only [Id.run, pure, bind]
  split
  · exact TellsOnly.refl st
  · split
    · simp only [Bool.false_eq_true, ↓reduceIte]
      exact ⟨⟨_, _, rfl⟩, ⟨[_], rfl, by simp [ReviewerTells]⟩, rfl⟩
    · exact ⟨⟨_, _, rfl⟩, ⟨[], by simp, by simp [ReviewerTells]⟩, rfl⟩

/-- `tellClarification` writes its told record and asks the reviewer by a prompt, or does nothing. -/
theorem tellClarification_shape (st : Stepping) (t : Task) (row : Row) (inputs : List String) :
    PromptsOnly st (tellClarification st t row inputs) := by
  unfold tellClarification
  dsimp only [Id.run, pure, bind]
  split
  · exact PromptsOnly.refl st
  · split
    · exact ⟨⟨_, _, rfl⟩, ⟨[_], rfl, by simp [ReviewerPrompts, EffectTell]⟩, rfl⟩
    · exact ⟨⟨_, _, rfl⟩, ⟨[], by simp, by simp [ReviewerPrompts]⟩, rfl⟩

/-- `tellRejection` tells or prompts only (`PromptsOnly`), at any fact. -/
theorem tellRejection_prompts (st : Stepping) (t : Task) (row : Row) (other : Nat) (by_ : String) :
    PromptsOnly st (tellRejection st t row other by_) := by
  unfold tellRejection
  split
  · split
    · split
      · exact tellClarification_shape _ _ _ _
      · exact PromptsOnly.refl st
    · exact tellReviewerOnce_prompts _ _ _ _ _ _ _
  · exact PromptsOnly.refl st

/-- At the reviewer's completion `tellRejection` tells only (`TellsOnly`): role messages, and no clarification. -/
theorem tellRejection_shape (st : Stepping) (t : Task) (row : Row) (other : Nat) :
    TellsOnly st (tellRejection st t row other byCompletion) := by
  unfold tellRejection
  split
  · split
    · simp only [bne_self_eq_false, Bool.false_eq_true, ↓reduceIte]
      exact TellsOnly.refl st
    · simp only [bne_self_eq_false, Bool.and_false]
      exact tellReviewerOnce_shape _ _ _ _ _ _
  · exact TellsOnly.refl st

theorem tellRejection_tasks (st : Stepping) (t : Task) (row : Row) (other : Nat) (by_ : String) :
    (tellRejection st t row other by_).s.tasks = st.s.tasks := (tellRejection_prompts st t row other by_).tasks

/-- The round (`openRound`, LEGION 2026-12-17 23:07Z; INFRA-6532 spec R7 revised 2026-12-19; since c2101c3a the generic
`EffectOpen` of kind `round`) writes only the effect allocator, appends its effect, and records its episode as the
task's round (`RoundSet`). -/
theorem openRound_state (st : Stepping) (ti : Nat) :
    ∃ last tasks, (openRound st ti).s = { st.s with lastEffect := last, tasks } ∧ RoundSet st.s.tasks tasks ti := by
  unfold openRound
  dsimp only
  split
  · exact ⟨_, _, rfl, _, rfl⟩
  · exact ⟨st.s.lastEffect, st.s.tasks, rfl, RoundSet.refl _ _⟩

theorem openRound_tasks (st : Stepping) (ti : Nat) :
    RoundSet st.s.tasks (openRound st ti).s.tasks ti := by
  obtain ⟨last, tasks, h, hr⟩ := openRound_state st ti
  rw [h]
  exact hr

theorem openRound_owed (st : Stepping) (ti : Nat) : (openRound st ti).s.owed = st.s.owed := by
  obtain ⟨last, tasks, h, -⟩ := openRound_state st ti
  rw [h]


/-! ## A return of failed inputs -/

/--
What `returnAttested` answers. The three readings `Proofs.lean` needs of its answer: it returns
nothing on a plan that does not attest, on an implementing task, or where the step attests no input;
it returns on an attesting plan's non-implementing task that attests inputs wherever some input failed,
whatever state each failed input is in (LEGION's decision of 2026-12-16 16:46Z: no failure of inputs
falls to `returnPlace`, so the task never runs again at the same failing head); and where no input
failed it returns nothing and leaves the step as it was, so the failure falls to `returnPlace`
(LEGION's decision of 2026-12-16 11:25Z).
-/
theorem returnAttested_answers (st : Stepping) (ti : Nat) (c : Handoff) (reason : String) :
    let T := st.s.tasks.getD ti default
    let failed := failedInputs st.s T T.«at»
      (entryRun st.s.runs T.id T.«at» (stepAt T T.«at»).1.role).1.entry
    ((st.s.attests = false ∨ implements T = true ∨ attestedInputs st.s T T.«at» = []) →
      returnAttested st ti c reason = (false, st)) ∧
    (st.s.attests = true → implements T = false → attestedInputs st.s T T.«at» ≠ [] → failed ≠ [] →
      (returnAttested st ti c reason).1 = true) ∧
    (st.s.attests = true → implements T = false → attestedInputs st.s T T.«at» ≠ [] → failed = [] →
      returnAttested st ti c reason = (false, st)) := by
  unfold returnAttested
  simp only [Id.run_pure, Id.run_bind]
  refine ⟨fun h => ?_, fun ha hi hne hfn => ?_, fun ha hi hne hf => ?_⟩
  · have hg : (!st.s.attests || implements (st.s.tasks.getD ti default) ||
        (attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) = true := by
      rcases h with h | h | h
      · simp only [h, Bool.not_false, Bool.true_or]
      · simp only [h, Bool.or_true, Bool.true_or]
      · simp only [h, List.length_nil, beq_self_eq_true, Bool.or_true]
    simp only [hg, ↓reduceIte]
    rfl
  all_goals
    have hg : (!st.s.attests || implements (st.s.tasks.getD ti default) ||
        (attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) = false := by
      have hl : ((attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) =
          false := by
        simp only [beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff]
        exact hne
      simp only [ha, hi, hl, Bool.not_true, Bool.or_self, Bool.false_or]
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
  · have hfe : ((failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
        (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry).length == 0) =
        false := by
      simp only [beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff]
      exact hfn
    simp only [hfe, Bool.false_eq_true, ↓reduceIte]
    rfl
  · have hfe : ((failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
        (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry).length == 0) =
        true := by
      simp only [hf, List.length_nil, beq_self_eq_true]
    simp only [hfe, ↓reduceIte]
    rfl

/-- info: 'Workflow.rejectedAttestation_shape' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejectedAttestation_shape

/--
info: 'Workflow.returnAttested_answers' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms returnAttested_answers


/-! ## The failed input an `owe_task` carries -/

theorem take_set_ge {α : Type} [Inhabited α] : ∀ (l : List α) (n i : Nat) (x : α), n ≤ i →
    (l.set i x).take n = l.take n
  | _, 0, _, _, _ => by simp
  | [], _ + 1, _, _, _ => by simp
  | a :: l, n + 1, 0, x, h => absurd h (by omega)
  | a :: l, n + 1, i + 1, x, h => by
    simp only [List.set_cons_succ, List.take_succ_cons, List.cons.injEq, true_and]
    exact take_set_ge l n i x (by omega)

/-- `oweFailedFrom` rewrites one effect at an index at or after `from`, so it keeps what came before
and the list's length. -/
theorem oweFailedFrom_prefix (effects : List Effect) (from_ : Nat) (id : String) (why : FailedInput) :
    ∃ m, oweFailedFrom effects from_ id why = effects.take from_ ++ m := by
  unfold oweFailedFrom
  simp only [Id.run_pure, Id.run_bind]
  have key : ∀ p : Option Nat × Nat, (p.1 = none ∨ ∃ i, p.1 = some i ∧ from_ ≤ i) →
      ((Id.run (forIn effects p fun e __s =>
          if (decide (__s.2 ≥ from_) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id) = true then
            pure (ForInStep.yield (some __s.2, __s.2 + 1))
          else pure (ForInStep.yield (__s.1, __s.2 + 1))) : Option Nat × Nat).1 = none ∨
        ∃ i, (Id.run (forIn effects p fun e __s =>
          if (decide (__s.2 ≥ from_) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id) = true then
            pure (ForInStep.yield (some __s.2, __s.2 + 1))
          else pure (ForInStep.yield (__s.1, __s.2 + 1))) : Option Nat × Nat).1 = some i ∧ from_ ≤ i) := by
    intro p hp
    refine forIn_invariant effects p _ (fun q => q.1 = none ∨ ∃ i, q.1 = some i ∧ from_ ≤ i) hp ?_
    intro e q hq
    split
    · rename_i hc
      simp only [Bool.and_eq_true, decide_eq_true_eq] at hc
      exact Or.inr ⟨q.2, rfl, hc.1.1⟩
    · exact hq
  have hk := key (none, 0) (Or.inl rfl)
  split
  · exact ⟨effects.drop from_, (List.take_append_drop from_ effects).symm⟩
  · rename_i at_ heq
    rcases hk with h | ⟨i, hi, hge⟩
    · rw [heq] at h
      cases h
    · rw [heq] at hi
      cases hi
      refine ⟨(effects.set at_ { effects.getD at_ default with owe.failed := why }).drop from_, ?_⟩
      show effects.set at_ { effects.getD at_ default with owe.failed := why } = _
      rw [← take_set_ge effects from_ at_ { effects.getD at_ default with owe.failed := why } hge]
      exact (List.take_append_drop from_ _).symm

/-- info: 'Workflow.oweFailedFrom_prefix' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms oweFailedFrom_prefix

/-! ## Telling the head of a failed input -/

/-- What `tellInputHead` writes: nothing but the told set, and `EffectTell`s of the input it names. -/
def TellShape (st p : Stepping) (input source verdict head : String) : Prop :=
  p.s.tasks = st.s.tasks ∧ p.s.applied = st.s.applied ∧ p.s.issue = st.s.issue ∧ p.s.runs = st.s.runs ∧
    p.s.movedAt = st.s.movedAt ∧ p.s.evidence = st.s.evidence ∧
    ∃ m, p.effects = st.effects ++ m ∧
      ∀ f ∈ m, f.kind = EffectTell ∧
        f.tell.why = inputHeadWords input st.s.issue verdict head source f.tell.task

theorem tellShape_emit {st p : Stepping} {e : Effect} {input source verdict head : String} {told : Told}
    (h : TellShape st p input source verdict head) (hk : e.kind = EffectTell)
    (hw : e.tell.why = inputHeadWords input p.s.issue verdict head source e.tell.task) :
    TellShape st (emit { p with s.told := putTold p.s.told told } e).2 input source verdict head := by
  obtain ⟨ht, hap, hiss, hruns, hmv, hev, m, hm, hf⟩ := h
  refine ⟨ht, hap, hiss, hruns, hmv, hev, m ++ [{ e with id := p.s.lastEffect + 1 }], ?_, ?_⟩
  · simp only [emit, hm, List.append_assoc]
  · intro f hfm
    rcases List.mem_append.mp hfm with hfm | hfm
    · exact hf f hfm
    · simp only [List.mem_singleton] at hfm
      subst hfm
      exact ⟨hk, by simpa only [hiss] using hw⟩

theorem tellInputHead_shape (st : Stepping) (input source verdict head : String) :
    TellShape st (tellInputHead st input source verdict head) input source verdict head := by
  unfold tellInputHead
  simp only [Id.run_pure, Id.run_bind]
  refine forIn_invariant _ st _ (fun p => TellShape st p input source verdict head)
    ⟨rfl, rfl, rfl, rfl, rfl, rfl, [], (List.append_nil st.effects).symm, by simp⟩ ?_
  rintro id p h
  repeat' split
  all_goals first
    | exact h
    | exact tellShape_emit h rfl rfl

/-- info: 'Workflow.tellInputHead_shape' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tellInputHead_shape

/-! ## The tells of a return -/

/-- `forIn_invariant`, where the step may read that the element is one of the list's. -/
theorem forIn_invariant_mem {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β)) (P : β → Prop)
    (h0 : P init) (hs : ∀ a ∈ l, ∀ b, P b → P (ForInStep.run (f a b))) :
    P (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hs a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y =>
      have hy : P y := h1
      exact ih y hy fun b hb => hs b (List.mem_cons_of_mem _ hb)
    | done y =>
      have hy : P y := h1
      exact hy

/-- What the tells of a list of failed inputs write. -/
def TellsShape (st p : Stepping) (t : Task) (l : List String) : Prop :=
  p.s.tasks = st.s.tasks ∧ p.s.applied = st.s.applied ∧ p.s.issue = st.s.issue ∧ p.s.runs = st.s.runs ∧
    p.s.movedAt = st.s.movedAt ∧ p.s.evidence = st.s.evidence ∧
    ∃ m, p.effects = st.effects ++ m ∧
      ∀ f ∈ m, f.kind = EffectTell ∧ ∃ id ∈ l,
        f.tell.why = inputHeadWords id st.s.issue "failed"
          (evidenceOf st.s.evidence id t.id t.«at»).1.readHead
          (evidenceOf st.s.evidence id t.id t.«at»).1.sourceHead f.tell.task

theorem tellsShape_step {st p : Stepping} {t : Task} {l : List String} {id : String} (hid : id ∈ l)
    (h : TellsShape st p t l) :
    TellsShape st (tellInputHead p id (evidenceOf p.s.evidence id t.id t.«at»).1.sourceHead "failed"
      (evidenceOf p.s.evidence id t.id t.«at»).1.readHead) t l := by
  obtain ⟨ht, hap, hiss, hruns, hmv, hev, m, hm, hf⟩ := h
  obtain ⟨ht', hap', hiss', hruns', hmv', hev', m', hm', hf'⟩ :=
    tellInputHead_shape p id (evidenceOf p.s.evidence id t.id t.«at»).1.sourceHead "failed"
      (evidenceOf p.s.evidence id t.id t.«at»).1.readHead
  refine ⟨ht'.trans ht, hap'.trans hap, hiss'.trans hiss, hruns'.trans hruns, hmv'.trans hmv,
    hev'.trans hev, m ++ m', by rw [hm', hm, List.append_assoc], ?_⟩
  intro f hfm
  rcases List.mem_append.mp hfm with hfm | hfm
  · exact hf f hfm
  · refine ⟨(hf' f hfm).1, id, hid, ?_⟩
    have := (hf' f hfm).2
    rw [this, hiss, hev]

theorem returnAttested_tells (st : Stepping) (t : Task) (l : List String) :
    TellsShape st (Id.run (forIn l st fun id p =>
      pure (ForInStep.yield (tellInputHead p id
        (evidenceOf p.s.evidence id t.id t.«at»).1.sourceHead "failed"
        (evidenceOf p.s.evidence id t.id t.«at»).1.readHead)))) t l := by
  refine forIn_invariant_mem l st _ (fun p => TellsShape st p t l)
    ⟨rfl, rfl, rfl, rfl, rfl, rfl, [], (List.append_nil st.effects).symm, by simp⟩ ?_
  intro id hid p h
  exact tellsShape_step hid h

/-- info: 'Workflow.returnAttested_tells' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnAttested_tells

/-! ## The running agents and the agent waits -/

/-- `forgetRunningAgent` changes only the running agents. -/
theorem forgetRunningAgent_eq (q : Stepping) (task : String) :
    ∃ ra, forgetRunningAgent q task = { q with s.runningAgents := ra } := by
  unfold forgetRunningAgent
  split
  · exact ⟨q.s.runningAgents, rfl⟩
  · dsimp only
    split
    · exact ⟨_, rfl⟩
    · exact ⟨q.s.runningAgents, rfl⟩

/-- The starts `waitAttestation` withdraws: those owed at the task's place and role. -/
abbrev waitMatch (t : Task) : Owed → Bool :=
  fun o => o.task == t.id && o.place == t.«at» && o.role == (stepAt t t.«at»).1.role

/-- `waitAttestation` whole: where the task does not yet wait for its attestation, the starts owed at its place and
role are withdrawn (their moots emitted, entry superseded), its occupant is forgotten and it waits; else nothing
changes. -/
theorem waitAttestation_spec (st : Stepping) (ti : Nat) :
    ∃ ra, waitAttestation st ti =
      if ((st.s.tasks.getD ti default).wait != WaitAttestation) = true then
        { s := { st.s with
            owed := st.s.owed.filter (fun o => !waitMatch (st.s.tasks.getD ti default) o),
            lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter (waitMatch (st.s.tasks.getD ti default))),
            runningAgents := ra,
            tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with wait := WaitAttestation } },
          effects := st.effects ++ emitted (mootOf st.s.issue Core.EntrySuperseded) st.s.lastEffect
            (st.s.owed.filter (waitMatch (st.s.tasks.getD ti default))),
          «at» := st.«at» }
      else st := by
  have hdef : waitAttestation st ti =
      if ((st.s.tasks.getD ti default).wait != WaitAttestation) = true then
        { forgetRunningAgent (mootOwed st (waitMatch (st.s.tasks.getD ti default)) Core.EntrySuperseded)
            (st.s.tasks.getD ti default).id with
          s.tasks := putTask (forgetRunningAgent (mootOwed st (waitMatch (st.s.tasks.getD ti default))
            Core.EntrySuperseded) (st.s.tasks.getD ti default).id).s.tasks ti
            { st.s.tasks.getD ti default with wait := WaitAttestation } }
      else st := rfl
  obtain ⟨ra, hr⟩ := forgetRunningAgent_eq
    (mootOwed st (waitMatch (st.s.tasks.getD ti default)) Core.EntrySuperseded) (st.s.tasks.getD ti default).id
  refine ⟨ra, ?_⟩
  rw [hdef, hr, mootOwed_eq]

/-- `rememberRunningAgent` changes only the running agents. -/
theorem rememberRunningAgent_eq (q : Stepping) (t : Task) (step : LineStep) (claim : String) :
    ∃ ra, rememberRunningAgent q t step claim = { q with s.runningAgents := ra } := by
  unfold rememberRunningAgent
  split
  · exact ⟨q.s.runningAgents, rfl⟩
  · exact ⟨_, rfl⟩

/-- `rememberHeldRetroAgent` changes only the running agents. -/
theorem rememberHeldRetroAgent_eq (q : Stepping) (task : String) :
    ∃ ra, rememberHeldRetroAgent q task = { q with s.runningAgents := ra } := by
  unfold rememberHeldRetroAgent
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first
    | exact ⟨q.s.runningAgents, rfl⟩
    | exact rememberRunningAgent_eq _ _ _ _

/-- What `mootAgentTask` keeps: everything but the agent waits, the last effect's id and the effects it
appends. -/
def AgentMoots (q p : Stepping) : Prop :=
  ∃ ws L m, p.s = { q.s with agentWaiters := ws, lastEffect := L } ∧ p.effects = q.effects ++ m ∧ p.«at» = q.«at»

theorem agentMoots_eq_of {q p : Stepping} (h : AgentMoots q p) :
    ∃ ws L m, p = { q with s.agentWaiters := ws, s.lastEffect := L, effects := q.effects ++ m } := by
  obtain ⟨ws, L, m, hs, he, ha⟩ := h
  refine ⟨ws, L, m, ?_⟩
  rcases p with ⟨ps, pe, pa⟩
  simp only at hs he ha
  subst hs he ha
  rfl

theorem mootAgentTask_moots (q : Stepping) (task : String) (by_ : Core.Withdrawal) :
    AgentMoots q (mootAgentTask q task by_) := by
  unfold mootAgentTask withdrawAgentWaits
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_invariant (β := Stepping × Nat) _ _ _ (fun p => AgentMoots q p.1) ?_ ?_
  · exact ⟨q.s.agentWaiters, q.s.lastEffect, [], rfl, by simp, rfl⟩
  intro _ b hb
  obtain ⟨ws, L, m, hs, he, ha⟩ := hb
  split
  · exact ⟨ws, L, m, hs, he, ha⟩
  · split
    · refine ⟨?ws, L, m, ?hs, he, ha⟩
      case hs => simp only [ForInStep.run, removeAgentWait, hs]; rfl
    · refine ⟨?ws, ?L, ?m, ?hs, ?he, ha⟩
      case hs => simp only [ForInStep.run, mootAgentWait, removeAgentWait, emit, hs]; rfl
      case he => simp only [ForInStep.run, mootAgentWait, removeAgentWait, emit, he, List.append_assoc]; rfl

theorem mootAgentTask_eq (q : Stepping) (task : String) (by_ : Core.Withdrawal) :
    ∃ ws L m, mootAgentTask q task by_ = { q with s.agentWaiters := ws, s.lastEffect := L, effects := q.effects ++ m } :=
  agentMoots_eq_of (mootAgentTask_moots q task by_)

/-- The withdrawals of `task`'s held starts, numbered after `last`: one for each of its waits with an episode, in
order, by `by_`, or by `RunEnd` for a wait of another generation. -/
def startWithdrawals (issue : String) (generation : Int64) (task : String) (by_ : Core.Withdrawal) :
    Core.EffectID → List AgentWaiter → List Effect
  | _, [] => []
  | last, w :: ws =>
    if (w.task == task && w.episode != 0) = true then
      { (default : Effect) with
        id := last + 1, kind := EffectMoot,
        moot := { kind := "start", subject := agentWaitSubject issue w, episode := w.episode,
                  by_ := if w.generation != generation then Core.RunEnd else by_ } } ::
        startWithdrawals issue generation task by_ (last + 1) ws
    else startWithdrawals issue generation task by_ last ws

abbrev agentTaskStep (task : String) (by_ : Core.Withdrawal) (_ : AgentWaiter) (p : Stepping × Nat) :
    Id (ForInStep (Stepping × Nat)) :=
  let w := p.1.s.agentWaiters.getD p.2 default
  if (w.task != task) = true then pure (ForInStep.yield (p.1, p.2 + 1))
  else if (w.episode == 0) = true then pure (ForInStep.yield (removeAgentWait p.1 p.2, p.2))
  else pure (ForInStep.yield
    (mootAgentWait p.1 p.2 (if (w.generation != p.1.s.generation) = true then Core.RunEnd else by_), p.2))

/-- `mootAgentTask`'s loop runs once per wait of the list it started on, whatever it iterates, and the index it
carries is the number of waits it kept. -/
theorem mootAgentTask_loop (task : String) (by_ : Core.Withdrawal) :
    ∀ (rest xs pre : List AgentWaiter) (q : Stepping), xs.length = rest.length → q.s.agentWaiters = pre ++ rest →
      let ms := startWithdrawals q.s.issue q.s.generation task by_ q.s.lastEffect rest
      (forIn (m := Id) xs (q, pre.length) (agentTaskStep task by_)).1 =
        { q with
          s.agentWaiters := pre ++ rest.filter (·.task != task),
          s.lastEffect := q.s.lastEffect + Int64.ofNat ms.length,
          effects := q.effects ++ ms }
  | [], xs, pre, q, hl, hq => by
    obtain rfl : xs = [] := List.length_eq_zero_iff.mp hl
    rcases q with ⟨qs, qe, qa⟩
    simp only at hq
    simp [startWithdrawals, ← hq]
    rfl
  | w :: rest, xs, pre, q, hl, hq => by
    obtain ⟨x, xs, rfl⟩ : ∃ x xs', xs = x :: xs' := List.exists_cons_of_length_eq_add_one hl
    simp only [List.length_cons, Nat.add_right_cancel_iff] at hl
    have hw : q.s.agentWaiters.getD pre.length default = w := by simp [hq]
    have hrm : q.s.agentWaiters.take pre.length ++ q.s.agentWaiters.drop (pre.length + 1) = pre ++ rest := by
      simp [hq]
    by_cases ht : (w.task != task) = true
    · have hs : agentTaskStep task by_ x (q, pre.length) = pure (ForInStep.yield (q, pre.length + 1)) := by
        simp only [agentTaskStep, hw, ht, ↓reduceIte]
      rw [List.forIn_cons, hs]
      simp only [pure_bind]
      have ih := mootAgentTask_loop task by_ rest xs (pre ++ [w]) q hl (by simp [hq])
      simp only [List.length_append, List.length_singleton] at ih
      rw [ih]
      have hc : (w.task == task && w.episode != 0) = false := by
        simp only [bne_iff_ne, ne_eq] at ht ⊢
        simp [ht]
      simp [startWithdrawals, hc, ht]
    · have ht' : w.task = task := by simpa using ht
      by_cases he : (w.episode == 0) = true
      · have hs : agentTaskStep task by_ x (q, pre.length) =
            pure (ForInStep.yield (removeAgentWait q pre.length, pre.length)) := by
          simp only [agentTaskStep, hw, ht, he, Bool.false_eq_true, ↓reduceIte]
        rw [List.forIn_cons, hs]
        simp only [pure_bind]
        have ih := mootAgentTask_loop task by_ rest xs pre (removeAgentWait q pre.length) hl
          (by simp only [removeAgentWait, hrm])
        rw [ih]
        have hc : (w.task == task && w.episode != 0) = false := by
          simp only [beq_iff_eq] at he
          simp [he]
        have hsw : startWithdrawals q.s.issue q.s.generation task by_ q.s.lastEffect (w :: rest) =
            startWithdrawals q.s.issue q.s.generation task by_ q.s.lastEffect rest := by
          rw [startWithdrawals, ite_eq_right (by simp [hc])]
        simp [hsw, ht', removeAgentWait]
      · have hs : agentTaskStep task by_ x (q, pre.length) =
            pure (ForInStep.yield (mootAgentWait q pre.length
              (if (w.generation != q.s.generation) = true then Core.RunEnd else by_), pre.length)) := by
          simp only [agentTaskStep, hw, ht, he, Bool.false_eq_true, ↓reduceIte]
        rw [List.forIn_cons, hs]
        simp only [pure_bind]
        have ih := mootAgentTask_loop task by_ rest xs pre
          (mootAgentWait q pre.length (if (w.generation != q.s.generation) = true then Core.RunEnd else by_)) hl
          (by simp only [mootAgentWait, removeAgentWait, emit, hw]; exact hrm)
        rw [ih]
        have hc : (w.task == task && w.episode != 0) = true := by
          simp only [beq_iff_eq] at he
          simp [he, ht']
        rw [startWithdrawals, ite_eq_left hc]
        simp only [List.length_cons, mootAgentWait, removeAgentWait, emit, hw,
          List.filter_cons, ht', bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, List.append_assoc,
          List.cons_append, List.nil_append, Int64.ofNat_add, Int64.add_assoc]
        rw [Int64.add_comm 1]
        rfl

/-- `mootAgentTask` drops every wait of `task` and withdraws, in order, the held start of each that has one. -/
theorem mootAgentTask_spec (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    let ms := startWithdrawals st.s.issue st.s.generation task by_ st.s.lastEffect st.s.agentWaiters
    mootAgentTask st task by_ = { st with
      s.agentWaiters := st.s.agentWaiters.filter (·.task != task),
      s.lastEffect := st.s.lastEffect + Int64.ofNat ms.length,
      effects := st.effects ++ ms } := by
  intro ms
  unfold mootAgentTask withdrawAgentWaits
  exact mootAgentTask_loop task by_ st.s.agentWaiters st.s.agentWaiters [] st rfl rfl

/-- info: 'Workflow.mootAgentTask_spec' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mootAgentTask_spec

/-- The withdrawals of the held starts `which` names, numbered after `last`: one for each with an episode, in order, by
`by_`, or by `RunEnd` for one of another generation (`withdrawAgentWaits`). -/
def waitWithdrawals (issue : String) (generation : Int64) (which : AgentWaiter → Bool) (by_ : Core.Withdrawal) :
    Core.EffectID → List AgentWaiter → List Effect
  | _, [] => []
  | last, w :: ws =>
    if (which w && w.episode != 0) = true then
      { (default : Effect) with
        id := last + 1, kind := EffectMoot,
        moot := { kind := "start", subject := agentWaitSubject issue w, episode := w.episode,
                  by_ := if w.generation != generation then Core.RunEnd else by_ } } ::
        waitWithdrawals issue generation which by_ (last + 1) ws
    else waitWithdrawals issue generation which by_ last ws

abbrev withdrawStep (which : AgentWaiter → Bool) (by_ : Core.Withdrawal) (_ : AgentWaiter) (p : Stepping × Nat) :
    Id (ForInStep (Stepping × Nat)) :=
  let w := p.1.s.agentWaiters.getD p.2 default
  if (!which w) = true then pure (ForInStep.yield (p.1, p.2 + 1))
  else if (w.episode == 0) = true then pure (ForInStep.yield (removeAgentWait p.1 p.2, p.2))
  else pure (ForInStep.yield
    (mootAgentWait p.1 p.2 (if (w.generation != p.1.s.generation) = true then Core.RunEnd else by_), p.2))

/-- `withdrawAgentWaits`'s loop runs once per wait of the list it started on, whatever it iterates, and the index it
carries is the number of waits it kept. -/
theorem withdrawAgentWaits_loop (which : AgentWaiter → Bool) (by_ : Core.Withdrawal) :
    ∀ (rest xs pre : List AgentWaiter) (q : Stepping), xs.length = rest.length → q.s.agentWaiters = pre ++ rest →
      let ms := waitWithdrawals q.s.issue q.s.generation which by_ q.s.lastEffect rest
      (forIn (m := Id) xs (q, pre.length) (withdrawStep which by_)).1 =
        { q with
          s.agentWaiters := pre ++ rest.filter (fun w => !which w),
          s.lastEffect := q.s.lastEffect + Int64.ofNat ms.length,
          effects := q.effects ++ ms }
  | [], xs, pre, q, hl, hq => by
    obtain rfl : xs = [] := List.length_eq_zero_iff.mp hl
    rcases q with ⟨qs, qe, qa⟩
    simp only at hq
    simp [waitWithdrawals, ← hq]
    rfl
  | w :: rest, xs, pre, q, hl, hq => by
    obtain ⟨x, xs, rfl⟩ : ∃ x xs', xs = x :: xs' := List.exists_cons_of_length_eq_add_one hl
    simp only [List.length_cons, Nat.add_right_cancel_iff] at hl
    have hw : q.s.agentWaiters.getD pre.length default = w := by simp [hq]
    have hrm : q.s.agentWaiters.take pre.length ++ q.s.agentWaiters.drop (pre.length + 1) = pre ++ rest := by
      simp [hq]
    by_cases ht : (!which w) = true
    · have hs : withdrawStep which by_ x (q, pre.length) = pure (ForInStep.yield (q, pre.length + 1)) := by
        simp only [withdrawStep, hw, ht, ↓reduceIte]
      rw [List.forIn_cons, hs]
      simp only [pure_bind]
      have ih := withdrawAgentWaits_loop which by_ rest xs (pre ++ [w]) q hl (by simp [hq])
      simp only [List.length_append, List.length_singleton] at ih
      rw [ih]
      have hf : which w = false := by simpa using ht
      have hc : (which w && w.episode != 0) = false := by simp [hf]
      simp [waitWithdrawals, hc, hf]
    · have ht' : which w = true := by simpa using ht
      by_cases he : (w.episode == 0) = true
      · have hs : withdrawStep which by_ x (q, pre.length) =
            pure (ForInStep.yield (removeAgentWait q pre.length, pre.length)) := by
          simp only [withdrawStep, hw, ht, he, Bool.false_eq_true, ↓reduceIte]
        rw [List.forIn_cons, hs]
        simp only [pure_bind]
        have ih := withdrawAgentWaits_loop which by_ rest xs pre (removeAgentWait q pre.length) hl
          (by simp only [removeAgentWait, hrm])
        rw [ih]
        have hc : (which w && w.episode != 0) = false := by
          simp only [beq_iff_eq] at he
          simp [he]
        have hsw : waitWithdrawals q.s.issue q.s.generation which by_ q.s.lastEffect (w :: rest) =
            waitWithdrawals q.s.issue q.s.generation which by_ q.s.lastEffect rest := by
          rw [waitWithdrawals, ite_eq_right (by simp [hc])]
        simp [hsw, ht', removeAgentWait]
      · have hs : withdrawStep which by_ x (q, pre.length) =
            pure (ForInStep.yield (mootAgentWait q pre.length
              (if (w.generation != q.s.generation) = true then Core.RunEnd else by_), pre.length)) := by
          simp only [withdrawStep, hw, ht, he, Bool.false_eq_true, ↓reduceIte]
        rw [List.forIn_cons, hs]
        simp only [pure_bind]
        have ih := withdrawAgentWaits_loop which by_ rest xs pre
          (mootAgentWait q pre.length (if (w.generation != q.s.generation) = true then Core.RunEnd else by_)) hl
          (by simp only [mootAgentWait, removeAgentWait, emit, hw]; exact hrm)
        rw [ih]
        have hc : (which w && w.episode != 0) = true := by
          simp only [beq_iff_eq] at he
          simp [he, ht']
        rw [waitWithdrawals, ite_eq_left hc]
        simp only [List.length_cons, mootAgentWait, removeAgentWait, emit, hw,
          List.filter_cons, ht', Bool.not_true, Bool.false_eq_true, ↓reduceIte, List.append_assoc,
          List.cons_append, List.nil_append, Int64.ofNat_add, Int64.add_assoc]
        rw [Int64.add_comm 1]
        rfl

/-- `withdrawAgentWaits` drops every wait `which` names and withdraws, in order, the held start of each that has an
episode. -/
theorem withdrawAgentWaits_spec (st : Stepping) (which : AgentWaiter → Bool) (by_ : Core.Withdrawal) :
    let ms := waitWithdrawals st.s.issue st.s.generation which by_ st.s.lastEffect st.s.agentWaiters
    withdrawAgentWaits st which by_ = { st with
      s.agentWaiters := st.s.agentWaiters.filter (fun w => !which w),
      s.lastEffect := st.s.lastEffect + Int64.ofNat ms.length,
      effects := st.effects ++ ms } := by
  intro ms
  unfold withdrawAgentWaits
  exact withdrawAgentWaits_loop which by_ st.s.agentWaiters st.s.agentWaiters [] st rfl rfl

/-- info: 'Workflow.withdrawAgentWaits_spec' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms withdrawAgentWaits_spec

/-- A reset's withdrawal of the reruns' unrun starts (`supersedeReruns`) writes the owed starts, which it only drops,
the counter, the waits and the effects alone. -/
theorem supersedeReruns_eq (st : Stepping) (t : Task) :
    ∃ ow L ws E, (∀ o ∈ ow, o ∈ st.s.owed) ∧ supersedeReruns st t =
      { st with s.owed := ow, s.lastEffect := L, s.agentWaiters := ws, effects := E } := by
  unfold supersedeReruns
  simp only [Id.run_bind, Id.run_pure]
  show ∃ ow L ws E, (∀ o ∈ ow, o ∈ st.s.owed) ∧ withdrawAgentWaits _ _ _ = _
  have hloop : ∀ b : Stepping, (∃ ow L E, (∀ o ∈ ow, o ∈ st.s.owed) ∧
        b = { st with s.owed := ow, s.lastEffect := L, effects := E }) →
      ∃ ow L ws E, (∀ o ∈ ow, o ∈ st.s.owed) ∧ withdrawAgentWaits b
        (fun w => w.task == t.id && t.reruns.contains w.place && w.place != t.«at») Core.EntrySuperseded =
        { st with s.owed := ow, s.lastEffect := L, s.agentWaiters := ws, effects := E } := by
    rintro b ⟨ow, L, E, hsub, rfl⟩
    rw [withdrawAgentWaits_spec]
    exact ⟨ow, _, _, _, hsub, rfl⟩
  apply hloop
  refine forIn_invariant _ _ _ (fun b => ∃ ow L E, (∀ o ∈ ow, o ∈ st.s.owed) ∧
    b = { st with s.owed := ow, s.lastEffect := L, effects := E })
    ⟨st.s.owed, st.s.lastEffect, st.effects, fun _ h => h, rfl⟩ ?_
  rintro place b ⟨ow, L, E, hsub, rfl⟩
  split
  · rw [mootOwed_eq]
    exact ⟨_, _, _, fun o ho => hsub o (List.mem_filter.mp ho).1, rfl⟩
  · exact ⟨ow, L, E, hsub, rfl⟩

/-- info: 'Workflow.supersedeReruns_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms supersedeReruns_eq

/-- `setAgentWaitFailure` changes only the agent waits. -/
theorem setAgentWaitFailure_eq (q : Stepping) (ep : Core.EffectID) (f : FailedInput) :
    ∃ ws, setAgentWaitFailure q ep f = { q with s.agentWaiters := ws } := by
  unfold setAgentWaitFailure
  simp only [Id.run_bind]
  generalize hr : (forIn q.s.agentWaiters ((none : Option Stepping), 0) _ : Id (Option Stepping × Nat)) = r
  have key : r.1 = none ∨ ∃ ws, r.1 = some { q with s.agentWaiters := ws } := by
    rw [← hr]
    refine forIn_invariant _ _ _ (fun r : Option Stepping × Nat => r.1 = none ∨
      ∃ ws, r.1 = some { q with s.agentWaiters := ws }) (Or.inl rfl) ?_
    intro w b _
    split
    · exact Or.inr ⟨_, rfl⟩
    · exact Or.inl rfl
  rcases key with h | ⟨ws, h⟩
  · refine ⟨q.s.agentWaiters, ?_⟩
    simp only [Id.run] at h ⊢
    rw [h]
    rfl
  · refine ⟨ws, ?_⟩
    simp only [Id.run] at h ⊢
    rw [h]
    rfl

/-- One pass of the return's search, newest first, for the start of `id` it owed: a start that waits for
its agent carries `why` in its wait too, and the search stops at the first match. -/
abbrev markStep (id : String) (why : FailedInput) (e : Effect) (r : Stepping) : Id (ForInStep Stepping) :=
  if ((e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id) = true then
    if (e.kind == EffectAwaitAgent) = true then pure (ForInStep.done (setAgentWaitFailure r e.id why))
    else pure (ForInStep.done r)
  else pure (ForInStep.yield r)

/-- The return's search of the effects after `from_`. -/
def markAgentWait (q : Stepping) (from_ : Nat) (id : String) (why : FailedInput) : Stepping :=
  Id.run (forIn (q.effects.drop from_).reverse q (markStep id why))

theorem markAgentWait_eq (q : Stepping) (from_ : Nat) (id : String) (why : FailedInput) :
    ∃ ws, markAgentWait q from_ id why = { q with s.agentWaiters := ws } := by
  unfold markAgentWait markStep
  refine forIn_invariant _ _ _ (fun r : Stepping => ∃ ws, r = { q with s.agentWaiters := ws })
    ⟨q.s.agentWaiters, rfl⟩ ?_
  rintro e r ⟨ws, rfl⟩
  split
  · split
    · obtain ⟨ws', h⟩ := setAgentWaitFailure_eq { q with s.agentWaiters := ws } e.id why
      exact ⟨ws', h⟩
    · exact ⟨ws, rfl⟩
  · exact ⟨ws, rfl⟩

end Workflow
