import Cores.ProgressLine.Workflow.EvidenceSortedStep
import Cores.ProgressLine.Workflow.HeadsWalk
import Cores.ProgressLine.Workflow.StaleEvidenceRules

namespace ProgressLine
open _root_.Workflow

/-!
# One rerun per pass of an input (INFRA-6532, #10082, (ii))

LEGION's decision of 2026-12-18 07:39Z reruns an attester whose own evidence for an input it reads is stale. This
module bounds those reruns, at the evidence level (LEGION's choice of the coordinator's form (A), 2026-12-18):

- (a) A pass writes a current row at each input's passed head. A test's or a step's pass, through its report
  (`pass_writes_current`); a reviewer's, through its round's approval (`approve_writes_current`).
- (b) The outcomes of the rerun's report. A refusal, the all-on-main failure (`onMain_failure_refused`) or any other,
  records nothing (`report_refused_records_nothing`); a failure takes each input it names off main back, which then
  runs, so no join of it is ready until it passes again (`fail_outcome`); a pass is (a).
- (c) No core event alone, with no agent's report and no engine's write of a pull request between, makes an input pass
  again or changes the evidence (`core_event_keeps`, `core_events_keep`, `HeadsWalk.lean`).
- The frame of the report's step after its write (`afterKeep_frame`): from the write through the report's moves, every
  task but the reporter keeps its passed head, and the evidence is what the write left. The bound needs it: the first
  settle that could rerun the attester is the report step's own (`report.settleStep`).
- The bound (`rerun_once`): once a rerun's test or step passes, its own row of each input it reads is a current pass
  at the step's end, and stays so through any run of core events alone.

The premises the bound names are sorted evidence (every step keeps it, `EvidenceSortedStep.step_sorted`) and no row
of the attester's there of a later attempt or run (`NoLaterRow`, which `putAttestation` would keep). Its witness and
controls on ProgressProof's route are `Witnesses/RerunOnce.lean`.
-/

namespace Workflow

namespace StaleEvidenceOnce

set_option linter.unusedSimpArgs false

open EvidenceSorted StaleEvidence

/-! ## Join inputs, sorted by key -/

/-- The order `putInput` keeps a list of inputs in. -/
def inputCmp (x y : Input) : Ordering := compare x.key y.key

theorem inputLaws : CmpLaws inputCmp where
  trans := fun {x y z} h h' => by
    unfold inputCmp at h h' ⊢
    exact Std.TransCmp.lt_trans h h'
  swap := fun x y => by
    unfold inputCmp
    exact Std.OrientedCmp.eq_swap
  cong := fun {x y} h z => by
    unfold inputCmp at h ⊢
    have hk : x.key = y.key := Std.LawfulEqCmp.compare_eq_iff_eq.mp h
    rw [hk]
    exact ⟨rfl, rfl⟩
  refl := fun x => by
    unfold inputCmp
    exact Std.LawfulEqCmp.compare_eq_iff_eq.mpr rfl

/-- A list of inputs sorted strictly by key. -/
def InputsSorted (l : List Input) : Prop := l.Pairwise fun x y => inputCmp x y = .lt

theorem putInput_spec {l : List Input} (hs : InputsSorted l) (a : Input) :
    InputsSorted (putInput l a) ∧ a ∈ putInput l a ∧ ∀ y, y.key ≠ a.key → (y ∈ putInput l a ↔ y ∈ l) := by
  obtain ⟨h1, h2, h3⟩ := put_spec' inputLaws hs a
  exact ⟨h1, h2, fun y hy => h3 y fun he => hy (Std.LawfulEqCmp.compare_eq_iff_eq.mp he)⟩

/-- In a sorted list of inputs, `headOf` reads the head of the input of the key. -/
theorem headOf_sorted {l : List Input} (hs : InputsSorted l) {x : Input} (hx : x ∈ l) : headOf l x.key = x.head := by
  have hm : ∀ k k', k ≤ k' → k' < l.length → compare (l.getD k' default).key x.key = .lt →
      compare (l.getD k default).key x.key = .lt := by
    intro k k' hk hk' h
    rcases Nat.lt_or_eq_of_le hk with hlt | rfl
    · have hp : inputCmp (l.getD k default) (l.getD k' default) = .lt := by
        rw [getD_eq_getElem' (by omega), getD_eq_getElem' hk']
        exact List.pairwise_iff_getElem.mp hs k k' (by omega) hk' hlt
      exact Std.TransCmp.lt_trans hp h
    · exact h
  obtain ⟨hle, hlo, hhi, hfound⟩ := binarySearch_spec l x.key (fun «in» key => compare «in».key key) hm
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hx
  unfold headOf
  generalize hb : binarySearchFunc l l[j].key (fun «in» key => compare «in».key key) = b at hle hlo hhi hfound ⊢
  obtain ⟨i, found⟩ := b
  dsimp only at hle hlo hhi hfound ⊢
  have hself : compare l[j].key l[j].key = .eq := Std.LawfulEqCmp.compare_eq_iff_eq.mpr rfl
  have hij : i ≤ j := by
    refine Nat.le_of_not_lt fun h => ?_
    have := hlo j h
    rw [getD_eq_getElem' hj, hself] at this
    cases this
  have hji : j ≤ i := by
    refine Nat.le_of_not_lt fun h => ?_
    have hp : inputCmp (l.getD i default) l[j] = .lt := by
      rw [getD_eq_getElem' (by omega)]
      exact List.pairwise_iff_getElem.mp hs i j (by omega) hj h
    exact hhi i (Nat.le_refl _) (by omega) hp
  have hij' : i = j := by omega
  subst hij'
  have hf : found = true := by
    rw [hfound, getD_eq_getElem' hj, hself]
    simp [hj]
  rw [hf, getD_eq_getElem' hj]
  rfl

/-! ## The inputs a completion reads -/

/-- The loop of `completionInputs` over the attested inputs, from a sorted list: where it returns nothing early, it
ends with a sorted list holding each input at its passed head. -/
theorem completion_loop (s : State) (t : Task) (ids : List String) (start : List Input) (hs : InputsSorted start)
    (f : String → Option (List Input × Bool) × List Input → Id (ForInStep (Option (List Input × Bool) × List Input)))
    (hf : ∀ id b, b.1 = none → f id b = pure (.done (some ([], false), b.2)) ∨
      f id b = pure (.yield (none, putInput b.2 { key := id, head := (taskOf s.tasks id).1.passedHead })))
    (hnone : (forIn ids (none, start) f).run.1 = none) :
    InputsSorted (forIn ids (none, start) f).run.2 ∧
      ∀ id ∈ ids, { key := id, head := (taskOf s.tasks id).1.passedHead } ∈ (forIn ids (none, start) f).run.2 := by
  have h := forIn_pos_early ids (none, start) f
    (fun n b => b.1 = none ∧ InputsSorted b.2 ∧
      ∀ m < n, { key := ids.getD m default, head := (taskOf s.tasks (ids.getD m default)).1.passedHead } ∈ b.2)
    (fun b => b.1 ≠ none) ⟨rfl, hs, fun m hm => absurd hm (Nat.not_lt_zero _)⟩ (by
      intro n _ b hb
      obtain ⟨hb1, hb2, hb3⟩ := hb
      rcases hf (ids.getD n default) b hb1 with he | he
      · exact Or.inr ⟨_, he, by simp⟩
      · obtain ⟨p1, p2, p3⟩ := putInput_spec hb2
          { key := ids.getD n default, head := (taskOf s.tasks (ids.getD n default)).1.passedHead }
        refine Or.inl ⟨_, he, rfl, p1, fun m hm => ?_⟩
        rcases Nat.lt_succ_iff_lt_or_eq.mp hm with hm | rfl
        · by_cases hk : ids.getD m default = ids.getD n default
          · rw [hk]; exact p2
          · exact (p3 _ hk).mpr (hb3 m hm)
        · exact p2)
  rcases h with hq | ⟨-, hp2, hp3⟩
  · exact absurd hnone hq
  · refine ⟨hp2, fun id hid => ?_⟩
    obtain ⟨m, hm, rfl⟩ := List.getElem_of_mem hid
    have := hp3 m hm
    simpa [List.getD_eq_getElem?_getD, hm] using this

/-- `forIn_pos_early` of a loop named by an equation about its result. -/
theorem forIn_eq_early {α β : Type} [Inhabited α] {l : List α} {init : β} {f : α → β → Id (ForInStep β)} {r : β}
    (h : forIn l init f = r) (P : Nat → β → Prop) (Q : β → Prop) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      (∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b') ∨
      (∃ b', f (l.getD n default) b = pure (ForInStep.done b') ∧ Q b')) :
    Q r ∨ P l.length r := by
  have := forIn_pos_early l init f P Q h0 hs
  rw [show (forIn l init f).run = r from h] at this
  exact this

/-- The join's inputs, where its join is ready, are sorted by key. -/
theorem joinInputs_sorted (tasks : List Task) (t : Task) (h : (joinInputs tasks t).2 = true) :
    InputsSorted (joinInputs tasks t).1 := by
  unfold joinInputs at h ⊢
  dsimp only at h ⊢
  generalize hr : forIn (m := Id) (joinIds tasks t)
    ((none : Option (List Input × Bool)), ([] : List Input)) _ = r at h ⊢
  have key := forIn_eq_early hr (fun _ b => b.1 = none ∧ InputsSorted b.2) (fun b => b.1 = some ([], false))
    ⟨rfl, List.Pairwise.nil⟩ (by
      intro n _ b hb
      obtain ⟨hb1, hb2⟩ := hb
      split
      · exact Or.inr ⟨_, rfl, rfl⟩
      · split
        · exact Or.inl ⟨_, rfl, rfl, (putInput_spec (putInput_spec hb2 _).1 _).1⟩
        · exact Or.inl ⟨_, rfl, rfl, (putInput_spec hb2 _).1⟩)
  obtain ⟨o, acc⟩ := r
  rcases key with hq | ⟨hp1, hp2⟩
  · dsimp only at hq
    subst hq
    exact absurd h (by simp [Id.run])
  · dsimp only at hp1 hp2
    subst hp1
    exact hp2

/-- The loop of `completionInputs` returns early only with no inputs, not ready. -/
theorem completion_loop_some (s : State) (ids : List String) (start : List Input)
    (f : String → Option (List Input × Bool) × List Input → Id (ForInStep (Option (List Input × Bool) × List Input)))
    (hf : ∀ id b, b.1 = none → f id b = pure (.done (some ([], false), b.2)) ∨
      f id b = pure (.yield (none, putInput b.2 { key := id, head := (taskOf s.tasks id).1.passedHead })))
    {r : List Input × Bool} (hsome : (forIn ids (none, start) f).run.1 = some r) : r = ([], false) := by
  have h := forIn_pos_early ids (none, start) f (fun _ b => b.1 = none) (fun b => b.1 = some ([], false)) rfl (by
    intro n _ b hb
    rcases hf (ids.getD n default) b hb with he | he
    · exact Or.inr ⟨_, he, rfl⟩
    · exact Or.inl ⟨_, he, rfl⟩)
  rcases h with hq | hq
  · rw [hq] at hsome
    exact (Option.some_inj.mp hsome).symm
  · rw [hq] at hsome
    cases hsome

/-- A completion's inputs, where they are ready, hold each attested input at its passed head. -/
theorem completionInputs_head (s : State) (t : Task) (p : Int64) (himp : implements t = false)
    (h : (completionInputs s t p).2 = true) {id : String} (hid : id ∈ attestedInputs s t p) :
    headOf (completionInputs s t p).1 id = (taskOf s.tasks id).1.passedHead := by
  unfold completionInputs at h ⊢
  simp only [himp, Bool.false_eq_true, ↓reduceIte] at h ⊢
  have hr : (joinInputs s.tasks t).2 = true := by
    cases hj : (joinInputs s.tasks t).2
    · simp [hj, Id.run] at h
    · rfl
  have hs0 := joinInputs_sorted s.tasks t hr
  simp only [hr, Bool.not_true, Bool.false_eq_true, ↓reduceIte, Id.run_bind] at h ⊢
  revert h
  split
  · rename_i r heq
    have hr0 := completion_loop_some s _ _ _ (by
      intro id b _
      split
      · exact Or.inl rfl
      · exact Or.inr rfl) heq
    subst hr0
    intro h
    simp [Id.run] at h
  · rename_i heq
    intro _
    obtain ⟨hs1, hm⟩ := completion_loop s t _ _ hs0 _ (by
      intro id b _
      split
      · exact Or.inl rfl
      · exact Or.inr rfl) heq
    have := headOf_sorted hs1 (hm id hid)
    exact this

/-! ## (a) A pass writes a current row at each input's passed head -/

/-- With no failure, the report settles on no failed input. -/
theorem attestationReport_nofail (task : String) (inputs failed : List String) :
    (attestationReport task inputs failed false).1 = [] := by
  cases failed <;> simp [attestationReport, Id.run] <;> (try split) <;> rfl

/-- The row a report at `t`'s attesting place keeps of input `id`. -/
def keptRow (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (id : String) : Attestation :=
  let fails := r.verdict == VerdictFail ||
    r.role == Reviewer && (r.failedTasks.length > 0 || row.decision.state == DecisionChangesRequested)
  let failed := (attestationReport t.id (attestedInputs s t t.«at») r.failedTasks fails).1
  { task := id, attester := t.id, position := t.«at», entry := entry.entry, attempt := t.joinAttempt,
    sourceHead := headOf (completionInputs s t t.«at»).1 id, readHead := r.commit,
    verdict := if failed.contains id then VerdictFail else if (r.role == Reviewer && !fails) then VerdictRead
      else VerdictPass,
    report := r.record }

theorem forIn_snoc {α β : Type} (l : List α) (acc : List β) (f : α → List β → Id (ForInStep (List β))) (g : α → β)
    (hf : ∀ x acc, f x acc = pure (ForInStep.yield (acc ++ [g x]))) : (forIn l acc f).run = acc ++ l.map g := by
  induction l generalizing acc with
  | nil => simp only [List.forIn_nil, List.map_nil, List.append_nil]; rfl
  | cons x l ih =>
    rw [List.forIn_cons, hf]
    show (forIn l (acc ++ [g x]) f).run = _
    rw [ih]
    simp

/-- The rows a report keeps: one per attested input, each its `keptRow`. -/
theorem attestationsKept_eq (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) :
    attestationsKept s t row entry r = (attestedInputs s t t.«at»).map (keptRow s t row entry r) := by
  unfold attestationsKept
  simp only [Id.run_bind]
  show (forIn (m := Id) (attestedInputs s t t.«at») [] _).run = _
  rw [forIn_snoc _ [] _ (keptRow s t row entry r) (fun x acc => ?_), List.nil_append]
  unfold keptRow
  dsimp only
  split <;> split <;> rename_i h1 h2 <;> simp only [h1, h2, ↓reduceIte, Bool.false_eq_true]

theorem bind_id' {α β : Type} (x : Id α) (f : α → Id β) : (x >>= f) = f x := rfl

/-- Closes a step of the copy's old-head loop, branch by branch (`AttestRules`'s own). -/
local macro "head_steps" : tactic =>
  `(tactic| ((intro _ _; dsimp only; repeat' split) <;> first | rfl | (exfalso; simp_all [AttestRules.OldAt])))

/-- Where the copy's `attestationOf` of a current report at `t`'s attesting place refuses nothing, has inputs and is no
late review, it keeps `attestationsKept`, its completion ready. -/
theorem attestationOf_pass (s : State) (t : Task) (row : Row) (entry : Run) (r : Report)
    (hat : s.attests = true) (hsp : isStepPlace t t.«at» = true) (hne : attestedInputs s t t.«at» ≠ [])
    (hc : (attestationOf s t row entry r true false).2.1 = "") :
    (attestationOf s t row entry r true false).1 = attestationsKept s t row entry r ∧
      (completionInputs s t t.«at»).2 = true := by
  revert hc
  unfold attestationOf
  simp only [Id.run, pure, bind_id', hat, hsp, Bool.not_true, Bool.true_and, Bool.or_false, Bool.false_or,
    Bool.false_eq_true, ↓reduceIte]
  by_cases h1 : ownOnMainFailure t row r = true
  · rw [ite_eq_left h1]; intro hc; simp at hc
  rw [ite_eq_right h1]
  by_cases h2 : implementsOnSettledPullRequest s t r = true
  · rw [ite_eq_left h2]; intro hc; simp at hc
  rw [ite_eq_right h2]
  rcases heq : attestationReport t.id (attestedInputs s t t.«at») r.failedTasks
    (r.verdict == VerdictFail ||
      r.role == Reviewer && (decide (r.failedTasks.length > 0) || row.decision.state == DecisionChangesRequested))
    with ⟨failed, code, words⟩
  try dsimp only
  by_cases h3 : (code != "") = true
  · rw [ite_eq_left h3]; intro hc; simp only [bne_iff_ne, ne_eq] at h3; exact absurd hc h3
  rw [ite_eq_right h3]
  by_cases h4 : (r.role == Reviewer && decide (failed.length > 0) && row.decision.state == DecisionApproved) = true
  · rw [ite_eq_left h4]; intro hc; simp at hc
  rw [ite_eq_right h4]
  by_cases h5 : (!false && onMainFailure s failed) = true
  · rw [ite_eq_left h5]; intro hc; simp at hc
  rw [ite_eq_right h5]
  have h6 : ¬ (((attestedInputs s t t.«at»).length == 0 && !(stepAt t t.«at»).1.implements) = true) := by
    simp only [Bool.and_eq_true, beq_iff_eq, List.length_eq_zero_iff]
    exact fun h => hne h.1
  rw [ite_eq_right h6]
  by_cases h7 : (t.wait != "") = true
  · rw [ite_eq_left h7]; intro hc; simp at hc
  rw [ite_eq_right h7]
  by_cases h8 : (!(completionInputs s t t.«at»).2) = true
  · rw [ite_eq_left h8]; intro hc; simp at hc
  rw [ite_eq_right h8]
  have hready : (completionInputs s t t.«at»).2 = true := by simpa using h8
  split
  · intro hc; simp at hc
  split
  · rename_i o heq2
    intro hc
    obtain ⟨h9, -⟩ := AttestRules.head_some (t := t) (r := r) (by head_steps) heq2
    rw [h9] at hc
    exact absurd hc (by decide)
  · intro _
    exact ⟨rfl, hready⟩

/-- No row the evidence holds for a key of `K` is of a later attempt or run than the row of `K` that writes it, so each
write takes (`putAttestation` keeps the later row). -/
def NoLater (ev K : List Attestation) : Prop :=
  ∀ a ∈ K, ¬ ((evidenceOf ev a.task a.attester a.position).2 = true ∧
    (compare a.attempt (evidenceOf ev a.task a.attester a.position).1.attempt).then
      (compare a.entry (evidenceOf ev a.task a.attester a.position).1.entry) = .lt)

theorem compare_then_self {α β : Type} [Ord α] [Ord β] [Std.LawfulEqOrd α] [Std.LawfulEqOrd β] (a : α) (b : β) :
    (compare a a).then (compare b b) ≠ .lt := by
  have ha : compare a a = .eq := Std.LawfulEqCmp.compare_eq_iff_eq.mpr rfl
  have hb : compare b b = .eq := Std.LawfulEqCmp.compare_eq_iff_eq.mpr rfl
  rw [ha, hb]
  decide

/-- Rows written one after another leave the row of every other key as it was. -/
theorem foldl_put_other : ∀ (K ev : List Attestation), Sorted ev → ∀ {task attester : String} {position : Int64},
    (∀ c ∈ K, ¬ Matches c task attester position) →
    evidenceOf (K.foldl putAttestation ev) task attester position = evidenceOf ev task attester position
  | [], _, _, _, _, _, _ => rfl
  | b :: K, ev, hs, task, attester, position, hk => by
    rw [List.foldl_cons, foldl_put_other K _ (putAttestation_sorted hs b) fun c hc => hk c (List.mem_cons_of_mem _ hc),
      evidenceOf_putAttestation_other hs b (hk b List.mem_cons_self)]

/-- **The rows written are the rows read.** On sorted evidence, rows of distinct keys, written one after another where
none is older than the row it replaces, are each the row `evidenceOf` reads back for its key. -/
theorem foldl_put_reads : ∀ (K ev : List Attestation), Sorted ev → (∀ a ∈ K, ∀ b ∈ K, SameKey a b → a = b) →
    NoLater ev K → ∀ a ∈ K, evidenceOf (K.foldl putAttestation ev) a.task a.attester a.position = (a, true)
  | [], _, _, _, _, _, ha => absurd ha List.not_mem_nil
  | b :: K, ev, hs, hu, hn, a, ha => by
    rw [List.foldl_cons]
    have hs' := putAttestation_sorted hs b
    have hb : evidenceOf (putAttestation ev b) b.task b.attester b.position = (b, true) :=
      evidenceOf_putAttestation_self hs b (hn b List.mem_cons_self)
    by_cases haK : a ∈ K
    · refine foldl_put_reads K _ hs' (fun x hx y hy => hu x (List.mem_cons_of_mem _ hx) y (List.mem_cons_of_mem _ hy))
        (fun c hc => ?_) a haK
      by_cases hm : Matches b c.task c.attester c.position
      · have hcb : c = b := hu c (List.mem_cons_of_mem _ hc) b List.mem_cons_self ⟨hm.1.symm, hm.2.1.symm, hm.2.2.symm⟩
        rw [hcb, hb]
        exact fun h => compare_then_self b.attempt b.entry h.2
      · rw [evidenceOf_putAttestation_other hs b hm]
        exact hn c (List.mem_cons_of_mem _ hc)
    · have hab : a = b := by
        rcases List.mem_cons.mp ha with h | h
        · exact h
        · exact absurd h haK
      subst hab
      rw [foldl_put_other K _ hs' fun c hc hm => haK (by
        rw [hu a List.mem_cons_self c (List.mem_cons_of_mem _ hc) ⟨hm.1.symm, hm.2.1.symm, hm.2.2.symm⟩]; exact hc)]
      exact hb

/-- No row `t` holds of an input in `ids` at its place is of a later join attempt or run than `t`'s at the run's
`entry`: a write of `t`'s rows there takes (`putAttestation` keeps the later row). -/
def NoLaterRow (ev : List Attestation) (t : Task) (entry : Int64) (ids : List String) : Prop :=
  ∀ id ∈ ids, ¬ ((evidenceOf ev id t.id t.«at»).2 = true ∧
    (compare t.joinAttempt (evidenceOf ev id t.id t.«at»).1.attempt).then
      (compare entry (evidenceOf ev id t.id t.«at»).1.entry) = .lt)

/-- **(a), the pass of a tester or a step.** A current report at `t`'s attesting place that passes (not a reviewer's,
its verdict a pass), that `attestationOf` refuses nothing of and that is no late review, keeps, for every input `t`
reads there, `t`'s row of that input and place at the input's passed head, a pass; on sorted evidence where no row is
of a later attempt or run, each is the row `evidenceOf` reads back. -/
theorem pass_writes_current (s : State) (t : Task) (row : Row) (entry : Run) (r : Report)
    (hat : s.attests = true) (hsp : isStepPlace t t.«at» = true) (himp : implements t = false)
    (hv : r.verdict = VerdictPass) (hrole : r.role ≠ Reviewer)
    (hc : (attestationOf s t row entry r true false).2.1 = "") (ev : List Attestation) (hs : Sorted ev)
    (hnl : NoLaterRow ev t entry.entry (attestedInputs s t t.«at»)) {id : String}
    (hid : id ∈ attestedInputs s t t.«at») :
    (evidenceOf ((attestationOf s t row entry r true false).1.foldl putAttestation ev) id t.id t.«at»).2 = true ∧
      (evidenceOf ((attestationOf s t row entry r true false).1.foldl putAttestation ev) id t.id t.«at»).1.sourceHead =
        (taskOf s.tasks id).1.passedHead ∧
      (evidenceOf ((attestationOf s t row entry r true false).1.foldl putAttestation ev) id t.id t.«at»).1.verdict =
        VerdictPass := by
  obtain ⟨hk, hready⟩ := attestationOf_pass s t row entry r hat hsp (List.ne_nil_of_mem hid) hc
  rw [hk, attestationsKept_eq]
  have hnl' : NoLater ev ((attestedInputs s t t.«at»).map (keptRow s t row entry r)) := by
    intro a ha
    obtain ⟨i, hi, rfl⟩ := List.mem_map.mp ha
    exact hnl i hi
  have hmem : keptRow s t row entry r id ∈ (attestedInputs s t t.«at»).map (keptRow s t row entry r) :=
    List.mem_map_of_mem hid
  have hu : ∀ a ∈ (attestedInputs s t t.«at»).map (keptRow s t row entry r),
      ∀ b ∈ (attestedInputs s t t.«at»).map (keptRow s t row entry r), SameKey a b → a = b := by
    intro a ha b hb hab
    obtain ⟨i, -, rfl⟩ := List.mem_map.mp ha
    obtain ⟨j, -, rfl⟩ := List.mem_map.mp hb
    have : i = j := hab.1
    rw [this]
  have hread := foldl_put_reads _ ev hs hu hnl' _ hmem
  have ht : (keptRow s t row entry r id).task = id := rfl
  have ha : (keptRow s t row entry r id).attester = t.id := rfl
  have hp : (keptRow s t row entry r id).position = t.«at» := rfl
  rw [ht, ha, hp] at hread
  rw [hread]
  refine ⟨rfl, completionInputs_head s t t.«at» himp hready hid, ?_⟩
  have hf : (r.verdict == VerdictFail ||
      r.role == Reviewer && (decide (r.failedTasks.length > 0) || row.decision.state == DecisionChangesRequested)) =
      false := by
    rw [hv, beq_eq_false_iff_ne.mpr hrole]
    simp [VerdictPass, VerdictFail]
  unfold keptRow
  dsimp only
  rw [hf, attestationReport_nofail, beq_eq_false_iff_ne.mpr hrole]
  simp

/-- The run `entryRun` finds is of the role asked, or none. -/
theorem entryRun_role (runs : List Run) (task : String) (place : Int64) (role : String) :
    (entryRun runs task place role).1 = default ∨ (entryRun runs task place role).1.role = role := by
  rw [CaseRules.entryRun_rule]
  cases h : CaseRules.runThere runs task place role with
  | none => exact Or.inl rfl
  | some v =>
    right
    have := List.find?_some h
    simp only [decide_eq_true_eq] at this
    exact this.1.2.2

/-- The run `roleEntryRun` finds is of the role asked, or none. -/
theorem roleEntryRun_role (runs : List Run) (role : String) :
    (roleEntryRun runs role).1 = default ∨ (roleEntryRun runs role).1.role = role := by
  rw [CaseRules.roleEntryRun_rule]
  cases h : CaseRules.latestOfRole runs role with
  | none => exact Or.inl rfl
  | some v =>
    right
    have := List.find?_some h
    simp only [decide_eq_true_eq] at this
    exact this.1

/-- A report not of a reviewer is no late review: the late review is judged on the reviewer's run. -/
theorem late_of_not_reviewer (s : State) (r : Report) (hrole : r.role ≠ Reviewer) :
    lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := by
  have he : (Case.entry s r).role ≠ Reviewer := by
    unfold Case.entry Case.entryOf
    split
    · rcases roleEntryRun_role s.runs r.role with h | h
      · rw [h]; decide
      · rw [h]; exact hrole
    · rcases entryRun_role s.runs (Case.task s r).id (Case.place s r) r.role with h | h
      · dsimp only; rw [h]; decide
      · dsimp only; rw [h]; exact hrole
  unfold lateReviewReport
  simp [beq_eq_false_iff_ne.mpr he]

/-! ## The report's write, then the rest of its step -/

/-- The rows a current report keeps, as rule 17 computes them (`report`, `Step.lean:666-667`). -/
abbrev keptNow (s : State) (r : Report) : List Attestation :=
  (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r true
    (lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r)).1

/-- What rule 17 does with a taken current report of a passing test or step once it has kept the report's rows: rows,
emits, the late review's tells and the report's own task's move on. -/
inductive AfterKeep (s : State) (t : Core.Time) (r : Report) : Stepping → Prop
  | keep {st : Stepping} (row : Row) : st = takenWith s t r row →
      AfterKeep s t r (keepAttestations st (Case.index s r) r (keptNow s r))
  | plain {st : Stepping} (f : Effect) : AfterKeep s t r st → AfterKeep s t r (emit st f).2
  | rows {st : Stepping} (rows : List Row) : AfterKeep s t r st → AfterKeep s t r { st with s.rows := rows }
  | lateReview {st : Stepping} (ti : Nat) (entry : Int64) (c : Handoff) (row : Row) : AfterKeep s t r st →
      AfterKeep s t r (tellLateReview st ti entry c row)
  | moveOn {st : Stepping} (c : Handoff) (n : Notice) (w : StepRecord) : AfterKeep s t r st →
      AfterKeep s t r (moveOn st (Case.index s r) c n w)
  | ite {a b : Stepping} {p : Prop} [Decidable p] : AfterKeep s t r a → AfterKeep s t r b →
      AfterKeep s t r (if p then a else b)

/-- The output of such a report: an `AfterKeep` stepping, settled. -/
def FinishesK (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ st, AfterKeep s t r st ∧ out = ((settleAttestations st).s, (settleAttestations st).effects)

theorem finishesK_ite {s : State} {t : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id (State × List Effect)} (ha : FinishesK s t r a.run) (hb : FinishesK s t r b.run) :
    FinishesK s t r (if p then a else b).run := by
  split
  · exact ha
  · exact hb

theorem finishesK_settle {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : AfterKeep s t r st) :
    FinishesK s t r (pure (report.settleStep st) : Id (State × List Effect)).run := ⟨st, h, rfl⟩

theorem finishesK_settle' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : AfterKeep s t r st) :
    FinishesK s t r (report.settleStep st) := ⟨st, h, rfl⟩

open Lean Elab Tactic Meta in
/-- One step of `AfterKeep` by the head of the stepping the goal names. -/
elab "after_step" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  let x := tgt.appArg!
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let ctor ← (match n with
    | some ``ite => `(tactic| apply AfterKeep.ite)
    | some ``Prod.snd => do
      let inner := match x with
        | .proj _ _ e => e
        | _ => x.appArg!
      let f ← Term.exprToSyntax inner.appArg!
      `(tactic| refine AfterKeep.plain (f := $f) ?_)
    | some ``Workflow.moveOn => `(tactic| apply AfterKeep.moveOn)
    | some ``Workflow.tellLateReview => `(tactic| apply AfterKeep.lateReview)
    | some ``Workflow.keepAttestations => `(tactic| (apply AfterKeep.keep; rfl))
    | some ``Workflow.Stepping.mk => `(tactic| apply AfterKeep.rows)
    | _ => throwError "after_step: no constructor for {x.getAppFn}" : TacticM (TSyntax `tactic))
  evalTactic ctor

open C5Reach in
set_option maxHeartbeats 1000000 in
/-- A taken current report of a test or a step that passes, not a reviewer's, on a plan that attests: its output is an
`AfterKeep` stepping, settled. -/
theorem report_pass_after {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : Current s r)
    (ha : s.attests = true) (hst : Case.stands s r = Testing ∨ Case.stands s r = StepPhase)
    (hv : r.verdict = VerdictPass) (hrole : r.role ≠ Reviewer) : FinishesK s t r (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  obtain ⟨f0, f1, f2, f3⟩ := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8, l9, l10⟩ := RefusedLater.bools hR
  have fc : Case.current s r = true := hC
  have hsite : site s r = (Case.task s r).«at» := by simp only [site, fc, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.true_and] at l3 l4 l7 l8 l9 l10
  have hl := late_of_not_reviewer s r hrole
  have sP : (Case.stands s r == Planning || Case.stands s r == Retro) = false := by
    rcases hst with h | h <;> rw [h] <;> decide
  have sI : (Case.stands s r == Implementing) = false := by
    rcases hst with h | h <;> rw [h] <;> decide
  have sT : (Case.stands s r == Testing || Case.stands s r == StepPhase) = true := by
    rcases hst with h | h <;> rw [h] <;> decide
  have sR : (Case.stands s r == Retro && r.rating != 0) = false := by
    rcases hst with h | h <;> rw [h] <;>
      simp only [show (Testing == Retro) = false by decide, show (StepPhase == Retro) = false by decide,
        Bool.false_and]
  have vP : (r.verdict == VerdictPass) = true := by rw [hv]; decide
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_entry hJ.entry_bools, ↓ite_return l2, Bool.false_eq_true, ↓reduceIte,
    Bool.not_true, Bool.true_and, Bool.false_and, f0, f1, f2, f3, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7, l8, l9, l10,
    fwk, ha, sP, sI, sT, sR, vP, Bool.and_false, Bool.false_or]
  repeat' (with_reducible apply finishesK_ite)
  all_goals first | with_reducible apply finishesK_settle | with_reducible apply finishesK_settle'
  all_goals repeat' after_step

/-! ## The frame of the report's moves after its write -/

theorem KeepsHeads.keepAttestations {a x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (h : KeepsHeads a x) : KeepsHeads a (Workflow.keepAttestations x ti r kept) := by
  unfold Workflow.keepAttestations
  simp only [Id.run_bind]
  generalize hX : Id.run (forIn kept x fun a r' => ForInStep.yield { r' with s.evidence := putAttestation r'.s.evidence a })
    = X
  have hX' : KeepsHeads a X := by
    rw [← hX]
    exact C5Reach.forIn_keep (KeepsHeads a) h fun _ _ b hb => KeepsHeads.mk hb rfl
  split
  · exact hX'
  · refine KeepsHeads.put hX' rfl ?_
    refine C5Reach.forIn_keep (fun T : Task => HeadsWalk.HeadOK a.s ti T) (HeadsWalk.HeadOK.congr (hX'.task ti) rfl) ?_
    intro _ _ b hb
    split
    · exact HeadsWalk.HeadOK.congr hb rfl
    · exact hb

theorem keepEvidence_loop (kept : List Attestation) : ∀ st : Stepping,
    (Id.run (forIn kept st fun a r' => ForInStep.yield { r' with s.evidence := putAttestation r'.s.evidence a })).s.evidence =
      kept.foldl putAttestation st.s.evidence := by
  induction kept with
  | nil => intro st; rfl
  | cons a l ih =>
    intro st
    rw [List.forIn_cons]
    exact ih _

/-- The evidence a report's write leaves: its rows, written one after another. -/
theorem keepAttestations_evidence (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    (keepAttestations st ti r kept).s.evidence = kept.foldl putAttestation st.s.evidence := by
  unfold keepAttestations
  simp only [Id.run_bind]
  rw [← keepEvidence_loop kept st]
  split <;> rfl

theorem KeepsHeads.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KeepsHeads a x) : KeepsHeads a (Workflow.tellLateReview x ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' kh_step

/-- **The frame of the report's moves after its write.** From the report's write of its rows through the rest of its
step before the settle: every task but the report's own keeps its id and passed head, and the evidence is what the
write left. -/
theorem afterKeep_frame {s : State} {t : Core.Time} {r : Report} (hN : (s.tasks.map (·.id)).Nodup) {st : Stepping}
    (h : AfterKeep s t r st) :
    KeepsHeadsBut (Case.index s r) { s, effects := [], «at» := t } st ∧
      st.s.evidence = (keptNow s r).foldl putAttestation s.evidence := by
  induction h with
  | keep row hst =>
    subst hst
    have hT : KeepsHeads { s, effects := [], «at» := t } (takenWith s t r row) := by
      unfold takenWith
      exact KeepsHeads.closeOwed (KeepsHeads.mk (KeepsHeads.refl _ hN) rfl)
    refine ⟨KeepsHeadsBut.of (KeepsHeads.keepAttestations hT), ?_⟩
    rw [keepAttestations_evidence]
    unfold takenWith
    rw [closeOwed_eq]
  | plain f _ ih =>
    refine ⟨ih.1.keeps (KeepsHeads.emit (KeepsHeads.refl _ ih.1.nodup)), ?_⟩
    rw [emit_eq]
    exact ih.2
  | rows rows _ ih => exact ⟨ih.1.keeps (KeepsHeads.mk (KeepsHeads.refl _ ih.1.nodup) rfl), ih.2⟩
  | lateReview ti entry c row _ ih =>
    rename_i st _
    refine ⟨ih.1.keeps (KeepsHeads.tellLateReview (KeepsHeads.refl _ ih.1.nodup)), ?_⟩
    rw [(KeepsDone.tellLateReview (ti := ti) (entry := entry) (c := c) (row := row)
      (KeepsDone.refl st ih.1.nodup)).2.2.1]
    exact ih.2
  | moveOn c n w _ ih =>
    rename_i st _
    refine ⟨ih.1.trans (KeepsHeadsBut.moveOn st _ c n w ih.1.nodup), ?_⟩
    rw [(KeepsDone.moveOn (ti := Case.index s r) (c := c) (n := n) (w := w) (KeepsDone.refl st ih.1.nodup)).2.2.1]
    exact ih.2
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

/-- A task other than the one at `xi` keeps its passed head, read by id. -/
theorem taskOf_head_but {xi : Nat} {a b : Stepping} (h : KeepsHeadsBut xi a b) {id : String}
    (hne : id ≠ (a.s.tasks.getD xi default).id) :
    (taskOf b.s.tasks id).1.passedHead = (taskOf a.s.tasks id).1.passedHead := by
  unfold taskOf
  rw [SettleAttest.taskIndex_ids h.ids id]
  have hf : (taskIndex a.s.tasks id).2 = true →
      (a.s.tasks.getD (taskIndex a.s.tasks id).1 default).id = id := fun hok => SettleFrame.taskIndex_found hok
  generalize taskIndex a.s.tasks id = p at hf
  obtain ⟨j, ok⟩ := p
  cases ok
  · simp only [Bool.false_eq_true, ↓reduceIte]
  · simp only [↓reduceIte]
    refine (h.2.2 j).2 fun hj => hne ?_
    rw [← hj]
    exact (hf rfl).symm

/-! ## The bound -/

/-- **One rerun per pass of an input.** Once a rerun attester's attesting step, a test or a step that implements
nothing, reports a pass that the core takes, each input `id` it reads there is left, at the step's end, with the
attester's own row at that place a current pass at the input's passed head: the settle reads no stale evidence of it
there (`ownEvidenceStaleAt` false), so it reruns the attester for it no more. And no run of core events alone, with no
agent's report and no engine's write of a pull request between (`CoreAlone`), makes it stale again: only a new pass
of the input, or a new report, can. The premises: distinct task ids and evidence sorted by `putAttestation`'s key (kept
by every step, `EvidenceSortedStep.step_sorted`), and no row of the attester's there of a later attempt or run
(`NoLaterRow`), which `putAttestation` would keep. The reviewer's pass is its round's approval, whose rows are passes
at each input's passed head (`approve_writes_current`). -/
theorem rerun_once (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup)
    (hs : Sorted s.evidence) (hT : Taken s r) (hC : Current s r) (ha : s.attests = true)
    (hst : Case.stands s r = Testing ∨ Case.stands s r = StepPhase) (hv : r.verdict = VerdictPass)
    (hrole : r.role ≠ Reviewer) (himp : implements (Case.task s r) = false)
    (hsp : isStepPlace (Case.task s r) (Case.task s r).«at» = true)
    (hnl : NoLaterRow s.evidence (Case.task s r) (Case.entry s r).entry
      (attestedInputs s (Case.task s r) (Case.task s r).«at»))
    {id : String} (hid : id ∈ attestedInputs s (Case.task s r) (Case.task s r).«at») (hne : id ≠ (Case.task s r).id)
    (es : List Event) (hes : ∀ e ∈ es, CoreAlone e) :
    ownEvidenceStaleAt (stepAll (step s (NewReport t r)).1 es) (Case.task s r) (Case.task s r).«at» id = false := by
  have hS : step s (NewReport t r) = report s t r := by
    unfold step
    simp only [NewReport, show (EventReport == EventReport) = true by decide, ↓reduceIte]
  rw [hS]
  obtain ⟨st, hA, hout⟩ := report_pass_after (t := t) hT hC ha hst hv hrole
  have hF := afterKeep_frame hN hA
  have hstN := hF.1.nodup
  have hB : KeepsHeadsBut (Case.index s r) { s, effects := [], «at» := t } (settleAttestations st) :=
    hF.1.keeps (KeepsHeads.settleAttestations (KeepsHeads.refl st hstN))
  have hE : (settleAttestations st).s.evidence = (keptNow s r).foldl putAttestation s.evidence := by
    rw [(KeepsDone.settleAttestations (KeepsDone.refl st hstN)).2.2.1]
    exact hF.2
  rw [hout]
  dsimp only
  have hC2 := core_events_keep (settleAttestations st).s es hB.nodup hes
  rw [ownEvidenceStaleAt_congr hC2.2.1 hC2.1 hC2.2.2]
  -- the report refuses nothing of its attestations, and is no late review
  obtain ⟨-, -, -, l4, -⟩ := RefusedLater.bools hT.2
  have fc : Case.current s r = true := hC
  have hl := late_of_not_reviewer s r hrole
  have hc : (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r true false).2.1 = "" := by
    simp only [Case.late, fc, Bool.true_and, hl, bne_eq_false_iff_eq] at l4
    exact l4
  have hk : keptNow s r = (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r true false).1 := by
    unfold keptNow
    rw [hl]
  obtain ⟨h1, h2, h3⟩ := pass_writes_current s (Case.task s r) (Case.row s r) (Case.entry s r) r ha hsp himp hv
    hrole hc s.evidence hs hnl hid
  rw [← hk] at h1 h2 h3
  unfold ownEvidenceStaleAt
  rw [hE, h1, h2, h3, taskOf_head_but hB hne]
  simp

/-- info: 'ProgressLine.Workflow.StaleEvidenceOnce.rerun_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerun_once

/-! ## (b) The four outcomes of the rerun's report -/

/-- A stepping that records nothing of `s`: its tasks and evidence are `s`'s. -/
def SameTE (s : State) (X : Stepping) : Prop := X.s.tasks = s.tasks ∧ X.s.evidence = s.evidence

theorem SameTE.emit {s : State} {X : Stepping} {f : Effect} (h : SameTE s X) : SameTE s (emit X f).2 := by
  rw [emit_eq]; exact h

theorem SameTE.owe {s : State} {X : Stepping} {k : EffectKind} {o : Owe} (h : SameTE s X) : SameTE s (owe X k o) := by
  rw [owe_eq]; exact h

theorem SameTE.ite {s : State} {X Y : Stepping} {p : Prop} [Decidable p] (hx : SameTE s X) (hy : SameTE s Y) :
    SameTE s (if p then X else Y) := by
  split
  · exact hx
  · exact hy

theorem sameTE_refuse {s : State} {X : Stepping} {st : Int64} {c w : String} (h : SameTE s X) :
    (refuse X st c w).1.tasks = s.tasks ∧ (refuse X st c w).1.evidence = s.evidence := by
  unfold refuse
  rw [emit_eq]
  exact h

open C5Reach in
/-- **(b), the refusals.** A report the core does not take records nothing: the step leaves every task and the
evidence as they were. That is the refused all-on-main failure (`onMain_failure_refused`) and every other refusal, so
the attester stays at its step with its report owed. -/
theorem report_refused_records_nothing (s : State) (t : Core.Time) (r : Report) (h : ¬ Taken s r) :
    (report s t r).1.tasks = s.tasks ∧ (report s t r).1.evidence = s.evidence := by
  have h0 : SameTE s { s, effects := [], «at» := t } := ⟨rfl, rfl⟩
  rcases report_cases s r with h1 | h1 | h1 | h1 | h1 | h1 | h1 | h1 | ⟨hJ, hRL⟩ | h1
  · rw [report_invalidReturnTo h1]; exact sameTE_refuse h0
  · rw [report_noRun h1]
    rcases servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
      with h2 | ⟨code, w, h2⟩
    · rw [h2]; exact ⟨rfl, rfl⟩
    · rw [h2]; exact sameTE_refuse h0
  · obtain ⟨w, hw⟩ := report_stale (t := t) h1
    rw [hw]; exact sameTE_refuse h0
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h1
    rw [hw]; exact sameTE_refuse h0
  · obtain ⟨w, hw⟩ := report_author (t := t) h1
    rw [hw]; exact sameTE_refuse h0
  · obtain ⟨hW, hs⟩ := h1
    have hT := hW.1
    have f0 := (Fresh.bools hT.1.1).1
    obtain ⟨g1, g2, g3⟩ := OfTask.bools hT
    have fwk := OfTheWorker.bool hW
    simp only [Case.worker] at fwk
    navigate [↓ite_serves hT.1, f0, g1, g2, g3, fwk, hs]
    exact sameTE_refuse h0
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h1
    rw [hw]; exact sameTE_refuse h0
  · obtain ⟨w, hw⟩ := report_behind (t := t) h1
    rw [hw]; exact sameTE_refuse (SameTE.ite (SameTE.ite (SameTE.emit h0) (SameTE.owe h0)) h0)
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact sameTE_refuse h0
    · rw [hw]; exact sameTE_refuse h0
  · exact absurd h1 h

/-- An attestation refused for an all-on-main failure (`FAILED_INPUTS_ON_MAIN`) is a report the core does not take. -/
theorem onMain_failure_refused (s : State) (r : Report)
    (h : (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r) (Case.late s r)).2.1 =
      "FAILED_INPUTS_ON_MAIN") : ¬ Taken s r := by
  rintro ⟨-, hR⟩
  exact hR (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ((attestationRefused_copy s r).mpr (by rw [h]; decide)))))))

/-- A join is ready only where each input it joins has passed: each id it reads, and each carried need it skips (the
carried case reads only a passed need). -/
theorem joinInputs_ready_passed (tasks : List Task) (t : Task) (h : (joinInputs tasks t).2 = true) :
    ∀ id ∈ t.needs ++ implementationInputs tasks t, stepsPassed (taskOf tasks id).1 = true := by
  have hj : ∀ id ∈ joinIds tasks t, stepsPassed (taskOf tasks id).1 = true := by
    unfold joinInputs at h
    dsimp only at h
    generalize hr : forIn (m := Id) (joinIds tasks t)
      ((none : Option (List Input × Bool)), ([] : List Input)) _ = r at h
    have key := forIn_eq_early hr
      (fun n b => b.1 = none ∧ ∀ m < n, stepsPassed (taskOf tasks ((joinIds tasks t).getD m default)).1 = true)
      (fun b => b.1 = some ([], false)) ⟨rfl, fun m hm => absurd hm (Nat.not_lt_zero _)⟩ (by
        intro n _ b hb
        obtain ⟨hb1, hb2⟩ := hb
        split
        · exact Or.inr ⟨_, rfl, rfl⟩
        · rename_i hc
          have hp : stepsPassed (taskOf tasks ((joinIds tasks t).getD n default)).1 = true := by
            cases hs : stepsPassed (taskOf tasks ((joinIds tasks t).getD n default)).1
            · exact (hc (by rw [hs]; simp)).elim
            · rfl
          have hstep : ∀ m < n + 1, stepsPassed (taskOf tasks ((joinIds tasks t).getD m default)).1 = true :=
            fun m hm => by
              rcases Nat.lt_succ_iff_lt_or_eq.mp hm with hm | rfl
              · exact hb2 m hm
              · exact hp
          split
          · exact Or.inl ⟨_, rfl, rfl, hstep⟩
          · exact Or.inl ⟨_, rfl, rfl, hstep⟩)
    obtain ⟨o, acc⟩ := r
    rcases key with hq | ⟨hp1, hp2⟩
    · dsimp only at hq
      subst hq
      exact absurd h (by simp [Id.run])
    · intro id hid
      obtain ⟨m, hm, rfl⟩ := List.getElem_of_mem hid
      have := hp2 m hm
      simpa [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hm] using this
  intro id hid
  by_cases hc : carriedUnmerged (taskOf tasks id).1 = true
  · exact carriedUnmerged_passed hc
  · exact hj id (List.mem_filter.mpr ⟨hid, by simpa using hc⟩)

/-- A completion's inputs are ready only where each input it attests, other than the attester itself, has passed. -/
theorem completion_ready_passed (s : State) (t : Task) (p : Int64) (himp : implements t = false)
    (h : (completionInputs s t p).2 = true) : ∀ id ∈ attestedInputs s t p, id ≠ t.id →
      stepsPassed (taskOf s.tasks id).1 = true := by
  unfold completionInputs at h
  simp only [himp, Bool.false_eq_true, ↓reduceIte] at h
  have hr : (joinInputs s.tasks t).2 = true := by
    cases hj : (joinInputs s.tasks t).2
    · simp [hj, Id.run] at h
    · rfl
  simp only [hr, Bool.not_true, Bool.false_eq_true, ↓reduceIte, Id.run_bind] at h
  generalize hr2 : forIn (m := Id) (attestedInputs s t p)
    ((none : Option (List Input × Bool)), (joinInputs s.tasks t).1) _ = R at h
  have key := forIn_eq_early hr2
    (fun n b => b.1 = none ∧ ∀ m < n, (attestedInputs s t p).getD m default ≠ t.id →
      stepsPassed (taskOf s.tasks ((attestedInputs s t p).getD m default)).1 = true)
    (fun b => b.1 = some ([], false)) ⟨rfl, fun m hm => absurd hm (Nat.not_lt_zero _)⟩ (by
      intro n _ b hb
      obtain ⟨hb1, hb2⟩ := hb
      split
      · exact Or.inr ⟨_, rfl, rfl⟩
      · rename_i hc
        refine Or.inl ⟨_, rfl, rfl, fun m hm hne => ?_⟩
        rcases Nat.lt_succ_iff_lt_or_eq.mp hm with hm | rfl
        · exact hb2 m hm hne
        · cases hs : stepsPassed (taskOf s.tasks ((attestedInputs s t p).getD m default)).1
          · exact (hc (by
              rw [hs]
              simp only [Bool.not_false, Bool.and_true, Bool.or_eq_true, bne_iff_ne, ne_eq]
              exact Or.inr hne)).elim
          · rfl)
  obtain ⟨o, acc⟩ := R
  rcases key with hq | ⟨hp1, hp2⟩
  · dsimp only at hq
    subst hq
    exact absurd h (by simp [Id.run])
  · intro id hid hne
    obtain ⟨m, hm, rfl⟩ := List.getElem_of_mem hid
    have := hp2 m hm (by simpa [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hm] using hne)
    simpa [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hm] using this

/-- The tasks a report that refuses nothing over its named tasks fails are inputs its step attests. -/
theorem names_mem {inputs : List String} {row : Row} {r : Report} (hn : AttestRules.namedCode inputs row r = "") :
    ∀ id ∈ AttestRules.Names inputs row r, id ∈ inputs := by
  intro id hid
  unfold AttestRules.Names at hid
  split at hid
  · unfold AttestRules.namedCode at hn
    by_cases h1 : inputs = [] ∧ r.failedTasks ≠ []
    · rw [ite_eq_left h1] at hn; simp at hn
    rw [ite_eq_right h1] at hn
    by_cases h2 : ¬ AttestRules.Fails row r ∧ r.failedTasks ≠ []
    · rw [ite_eq_left h2] at hn; simp at hn
    rw [ite_eq_right h2] at hn
    by_cases h3 : ¬ AttestRules.Distinct inputs r.failedTasks
    · rw [ite_eq_left h3] at hn; simp at hn
    exact (Classical.not_not.mp h3).1 id hid
  · split at hid
    · exact hid
    · simp at hid

/-- Where `attestationOf` of a current report at an attesting place refuses nothing, neither do its named tasks. -/
theorem namedCode_of_pass (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (late : Bool)
    (hat : s.attests = true) (hsp : isStepPlace t t.«at» = true)
    (hc : (attestationOf s t row entry r true late).2.1 = "") :
    AttestRules.namedCode (attestedInputs s t t.«at») row r = "" := by
  rw [AttestRules.attestationOf_code] at hc
  unfold AttestRules.attestCode at hc
  by_cases h1 : true = true ∧ AttestRules.OwnOnMain t row r
  · rw [ite_eq_left h1] at hc; simp at hc
  rw [ite_eq_right h1] at hc
  by_cases h2 : true = true ∧ standing t = Implementing ∧ AttestRules.Settled s.pullRequest r
  · rw [ite_eq_left h2] at hc; simp at hc
  rw [ite_eq_right h2] at hc
  have h3 : ¬ ¬ (true = true ∧ s.attests = true ∧ isStepPlace t t.«at» = true) := fun h => h ⟨rfl, hat, hsp⟩
  rw [ite_eq_right h3] at hc
  by_cases h4 : AttestRules.namedCode (attestedInputs s t t.«at») row r ≠ ""
  · rw [ite_eq_left h4] at hc; exact absurd hc h4
  exact Classical.not_not.mp h4

/-- **(b), the failure.** Where a current report at `t`'s attesting place refuses nothing and fails input `id`, other
than `t`, whose work is not on main: `id` is an input `t` attests there, it has passed, so it is revocable and the
return takes it (`returnInputs`); the task returned runs, not passed; and a task that joins it while it runs has no
join ready, so `t` does not run again until `id` passes again. -/
theorem fail_outcome (s : State) (t : Task) (row : Row) (entry : Run) (r : Report)
    (hat : s.attests = true) (hsp : isStepPlace t t.«at» = true) (himp : implements t = false)
    (hc : (attestationOf s t row entry r true false).2.1 = "") {id : String}
    (hf : id ∈ (attestationReport t.id (attestedInputs s t t.«at») r.failedTasks
      (r.verdict == VerdictFail ||
        r.role == Reviewer && (decide (r.failedTasks.length > 0) || row.decision.state == DecisionChangesRequested))).1)
    (hm : onMain (taskOf s.tasks id).1 = false) (hself : id ≠ t.id) :
    id ∈ attestedInputs s t t.«at» ∧ revocable (taskOf s.tasks id).1 = true ∧
      stepsPassed (returnedInput s id) = false ∧
      ∀ (tasks : List Task) (u : Task), stepsPassed (taskOf tasks id).1 = false →
        id ∈ u.needs ++ implementationInputs tasks u → (joinInputs tasks u).2 = false := by
  have hn := namedCode_of_pass s t row entry r false hat hsp hc
  rcases heq : attestationReport t.id (attestedInputs s t t.«at») r.failedTasks
    (r.verdict == VerdictFail ||
      r.role == Reviewer && (decide (r.failedTasks.length > 0) || row.decision.state == DecisionChangesRequested))
    with ⟨failed, code, words⟩
  rw [heq] at hf
  obtain ⟨hcode, -⟩ := AttestRules.report_rule heq (AttestRules.fails_iff row r)
  have hnames := AttestRules.report_names heq (AttestRules.fails_iff row r) (hcode.trans hn)
  have hin : id ∈ attestedInputs s t t.«at» := names_mem hn id (hnames ▸ hf)
  have hready := (attestationOf_pass s t row entry r hat hsp (List.ne_nil_of_mem hin) hc).2
  have hp := completion_ready_passed s t t.«at» himp hready id hin hself
  refine ⟨hin, ?_, ?_, fun tasks u hr hu => ?_⟩
  · unfold revocable
    rw [hp, hm]
    rfl
  · show (TaskRunning == TaskPassed || TaskRunning == TaskVerifying || TaskRunning == TaskDone) = false
    decide
  · cases hj : (joinInputs tasks u).2
    · rfl
    · rw [joinInputs_ready_passed tasks u hj id hu] at hr
      cases hr

/--
info: 'ProgressLine.Workflow.StaleEvidenceOnce.report_refused_records_nothing' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms report_refused_records_nothing
/-- info: 'ProgressLine.Workflow.StaleEvidenceOnce.fail_outcome' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fail_outcome

/-! ## (a) The reviewer's pass: its round's approval -/

/-- The row the approval of `t`'s round writes of input `id`. -/
def approvalRow (st : Stepping) (t : Task) (row : Row) (id : String) : Attestation :=
  { task := id, attester := t.id, position := t.«at»,
    entry := (entryRun st.s.runs t.id (rolePlace t Reviewer) Reviewer).1.entry, attempt := t.joinAttempt,
    sourceHead := (taskOf st.s.tasks id).1.passedHead, readHead := row.decision.head, verdict := VerdictPass,
    report := row.record }

/-- The approval's loop over its inputs: where it returns early, it returns no approval; else its rows are each
input's row, in order. -/
theorem approve_loop (l : List String) (g : String → Attestation) (st : Stepping)
    (f : String → Option (Bool × Stepping) × List Attestation →
      Id (ForInStep (Option (Bool × Stepping) × List Attestation)))
    (hf : ∀ id b, f id b = pure (.done (some (false, st), b.2)) ∨ f id b = pure (.yield (none, b.2 ++ [g id]))) :
    ((forIn (m := Id) l (none, []) f).1 = none → (forIn (m := Id) l (none, []) f).2 = l.map g) ∧
      ∀ o, (forIn (m := Id) l (none, []) f).1 = some o → o = (false, st) := by
  have h := forIn_pos_early l (none, []) f (fun n b => b.1 = none ∧ b.2 = (l.take n).map g)
    (fun b => b.1 = some (false, st)) ⟨rfl, by simp⟩ (by
      intro n hn b hb
      rcases hf (l.getD n default) b with he | he
      · exact Or.inr ⟨_, he, rfl⟩
      · refine Or.inl ⟨_, he, rfl, ?_⟩
        dsimp only
        rw [hb.2, List.take_succ_eq_append_getElem hn, List.map_append, List.getD_eq_getElem?_getD,
          List.getElem?_eq_getElem hn]
        rfl)
  rcases h with hq | ⟨hp1, hp2⟩
  · have hq' : (forIn (m := Id) l (none, []) f).1 = some (false, st) := hq
    refine ⟨fun hn => ?_, fun o ho => ?_⟩
    · rw [hq'] at hn; cases hn
    · rw [hq'] at ho; exact (Option.some_inj.mp ho).symm
  · have hp1' : (forIn (m := Id) l (none, []) f).1 = none := hp1
    have hp2' : (forIn (m := Id) l (none, []) f).2 = (l.take l.length).map g := hp2
    refine ⟨fun _ => by rw [hp2', List.take_length], fun o ho => ?_⟩
    rw [hp1'] at ho; cases ho

/-- **(a), the reviewer's pass.** Where the approval of `t`'s round takes (`approveAttestation` answers true) and `t`
attests inputs there, it writes, for each, `t`'s row of that input and place at the input's passed head, a pass; on
sorted evidence where no row is of a later attempt or run, each is the row `evidenceOf` reads back. -/
theorem approve_writes_current (st : Stepping) (t : Task) (row : Row) (hs : Sorted st.s.evidence)
    (hnl : NoLaterRow st.s.evidence t (entryRun st.s.runs t.id (rolePlace t Reviewer) Reviewer).1.entry
      (attestedInputs st.s t t.«at»))
    (hA : (approveAttestation st t row).1 = true) {id : String} (hid : id ∈ attestedInputs st.s t t.«at») :
    (evidenceOf (approveAttestation st t row).2.s.evidence id t.id t.«at»).2 = true ∧
      (evidenceOf (approveAttestation st t row).2.s.evidence id t.id t.«at»).1.sourceHead =
        (taskOf st.s.tasks id).1.passedHead ∧
      (evidenceOf (approveAttestation st t row).2.s.evidence id t.id t.«at»).1.verdict = VerdictPass := by
  have hu : ∀ a ∈ (attestedInputs st.s t t.«at»).map (approvalRow st t row),
      ∀ b ∈ (attestedInputs st.s t t.«at»).map (approvalRow st t row), SameKey a b → a = b := by
    intro a ha b hb hab
    obtain ⟨i, -, rfl⟩ := List.mem_map.mp ha
    obtain ⟨j, -, rfl⟩ := List.mem_map.mp hb
    have : i = j := hab.1
    rw [this]
  have hnl' : NoLater st.s.evidence ((attestedInputs st.s t t.«at»).map (approvalRow st t row)) := by
    intro a ha
    obtain ⟨i, hi, rfl⟩ := List.mem_map.mp ha
    exact hnl i hi
  have hread := foldl_put_reads _ st.s.evidence hs hu hnl' _ (List.mem_map_of_mem hid)
  revert hA
  let P : Bool × Stepping → Prop := fun x => x.1 = true →
    evidenceOf x.2.s.evidence id t.id t.«at» = (approvalRow st t row id, true)
  suffices hP : P (approveAttestation st t row) by
    intro hA
    rw [hP hA]
    exact ⟨rfl, rfl, rfl⟩
  show P (approveAttestation st t row)
  unfold approveAttestation
  simp only [Id.run, pure, bind_id']
  have h0 : ¬ (((attestedInputs st.s t t.«at»).length == 0) = true) := by
    simp only [beq_iff_eq, List.length_eq_zero_iff]
    exact List.ne_nil_of_mem hid
  rw [ite_eq_right h0]
  by_cases h1 : (row.decision.head == "" || t.wait != "") = true
  · rw [ite_eq_left h1]; intro h; cases h
  rw [ite_eq_right h1]
  split
  · rename_i o heq
    rw [(approve_loop (attestedInputs st.s t t.«at») (approvalRow st t row) st _ (by
      intro id b
      split
      · exact Or.inl rfl
      · split
        · exact Or.inl rfl
        · exact Or.inr rfl)).2 o heq]
    intro h; cases h
  · rename_i heq
    intro _
    show evidenceOf (Id.run (forIn _ st fun a r' => ForInStep.yield
      { r' with s.evidence := putAttestation r'.s.evidence a })).s.evidence id t.id t.«at» = _
    rw [keepEvidence_loop, (approve_loop (attestedInputs st.s t t.«at») (approvalRow st t row) st _ (by
      intro id b
      split
      · exact Or.inl rfl
      · split
        · exact Or.inl rfl
        · exact Or.inr rfl)).1 heq]
    exact hread

/--
info: 'ProgressLine.Workflow.StaleEvidenceOnce.approve_writes_current' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms approve_writes_current
/-- info: 'ProgressLine.Workflow.StaleEvidenceOnce.pass_writes_current' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_writes_current
/-- info: 'ProgressLine.Workflow.StaleEvidenceOnce.afterKeep_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms afterKeep_frame
/-- info: 'ProgressLine.Workflow.StaleEvidenceOnce.report_pass_after' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_pass_after
/--
info: 'ProgressLine.Workflow.StaleEvidenceOnce.onMain_failure_refused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms onMain_failure_refused

end StaleEvidenceOnce

end Workflow

end ProgressLine
