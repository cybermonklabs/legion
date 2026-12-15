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

theorem rejectedAttestation_shape (st : Stepping) (t : Task) (row : Row) :
    EvidenceOnly st (rejectedAttestation st t row).2 ∧
    ((rejectedAttestation st t row).1 = false → (rejectedAttestation st t row).2 = st) ∧
    ((implements t = true ∨ attestedInputs st.s t t.«at» = []) → rejectedAttestation st t row = (true, st)) := by
  unfold rejectedAttestation
  simp only [Id.run_pure, Id.run_bind]
  split
  · exact ⟨⟨rfl, rfl⟩, fun h => absurd h (by simp), fun _ => rfl⟩
  rename_i hi
  split
  · exact ⟨⟨rfl, rfl⟩, fun h => absurd h (by simp), fun _ => rfl⟩
  rename_i hn
  have hcontra : ¬ (implements t = true ∨ attestedInputs st.s t t.«at» = []) := by
    rintro (h | h)
    · exact hi h
    · exact hn (by simp only [h, List.length_nil, beq_self_eq_true])
  split
  · refine bind_forIn_opt (c := (false, st)) (init := (none, ()))
      (Q := fun d => EvidenceOnly st d.2 ∧ (d.1 = false → d.2 = st) ∧
        ((implements t = true ∨ attestedInputs st.s t t.«at» = []) → d = (true, st))) _ _ _ (Or.inl rfl) ?_ ?_
    · intro id b hb
      repeat' split
      all_goals simp only [ForInStep.run]
      all_goals first | exact Or.inr rfl | exact Or.inl rfl | exact hb
    · rintro p (hp | hp) <;> simp only [hp]
      · exact ⟨⟨rfl, rfl⟩, fun h => absurd h (by simp), fun _ => rfl⟩
      · exact ⟨⟨rfl, rfl⟩, fun _ => rfl, fun h => absurd h hcontra⟩
  repeat' split
  all_goals first
    | exact ⟨⟨rfl, rfl⟩, fun _ => rfl, fun h => absurd h hcontra⟩
    | exact ⟨⟨rfl, rfl⟩, fun h => absurd h (by simp), fun h => absurd h hcontra⟩


/-! ## A return of failed inputs -/

/--
What `returnAttested` answers. The three readings `Proofs.lean` needs of its answer: it returns
nothing on a plan that does not attest, on an implementing task, or where the step attests no input;
it returns on an attesting plan's non-implementing task that attests inputs; and it leaves the step
as it was when no input failed.
-/
theorem returnAttested_answers (st : Stepping) (ti : Nat) (c : Handoff) (round : Bool) :
    let T := st.s.tasks.getD ti default
    let failed := failedInputs st.s T T.«at»
      (entryRun st.s.runs T.id T.«at» (stepAt T T.«at»).1.role).1.entry
    ((st.s.attests = false ∨ implements T = true ∨ attestedInputs st.s T T.«at» = []) →
      returnAttested st ti c round = (false, st)) ∧
    (st.s.attests = true → implements T = false → attestedInputs st.s T T.«at» ≠ [] →
      (returnAttested st ti c round).1 = true) ∧
    (st.s.attests = true → implements T = false → attestedInputs st.s T T.«at» ≠ [] → failed = [] →
      returnAttested st ti c round = (true, st)) := by
  unfold returnAttested
  simp only [Id.run_pure, Id.run_bind]
  refine ⟨fun h => ?_, fun ha hi hne => ?_, fun ha hi hne hf => ?_⟩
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
  · split
    · rfl
    · rfl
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

end Workflow
