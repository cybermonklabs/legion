import Cores.Workflow.SettleAttest
import Cores.Workflow.SettleKeeps
import Cores.Workflow.SettleFixpoint

/-!
# The six passes of a `Settle`, in the order doc.go gives them

doc.go "A Settle at time t": the attestations settle; then each open run that is over ends; then, where the issue is
in the workflow and its tree neither lingers nor waits, each task held for its children at its retro (or at its merge
on the line of the retro beside the merge) is released; then, where the tree does not linger, each carried join is made
again; then each task the return pass names returns or rejoins (`returnLacking`); then, where the issue is in the
workflow, each task's merge is judged (To judge T's merge). `settle_passes` states that a `Settle` is these six passes
in this order, each one from the stepping the one before it left: `AttestationsRepeated` (the settle of the
attestations: its pass, `AttestationsSettled`, what `settle_moves` states, keeping the time, the open runs and the
settings, repeated until a pass changes nothing), `RunsEnded`, `HeldReleased`, `JoinedAgain`, the copy's
`returnLacking` (whose rule `LackingRules.returnLacking_spec` states) and `MergesFinished`. A release enters the task's
place as a move enters it (`Entry` of Proofs.lean), and a hold that still holds the task is told as a move tells it. A
merge judged finishes whole (`MergeFinish`, To finish a merge), tells its merger and the owner once that the task's
branch is ahead of its base (`BranchAheadTold`), or asks the read of the task's branch (`BranchReadAsked`).

The settle repeats its pass, so the attestations settle is `AttestationsRepeated`, the chain of `AttestationsSettled`
passes, from the stepping the release of the waits for a verifying leaves (`VerifyingReleased`).
-/

namespace Workflow

namespace SettlePasses

open SettleRules SettleKeeps

set_option linter.unusedSimpArgs false

/-- doc.go: a task held for its children at its retro, or at its merge on a line that holds no retro, at a place of
its line. -/
def HeldAtRetro (t : Task) : Prop := (stepAt t t.«at»).2 = true ∧ t.state = TaskHeldForChildren ∧ HoldPoint t

instance (t : Task) : Decidable (HeldAtRetro t) := by unfold HeldAtRetro; infer_instance

/-- doc.go: the report of `t`'s last step, at the place that counts its steps (steps stand first on a line): that
step's row's Version, Role, Session, Commit as Head, Verdict, Summary and Report as Body, under its phase's handoff
word where the step's role writes that record; none where that place is no place of its line. -/
def lastStepReport (s : State) (t : Task) : Handoff :=
  if (stepAt t (stepCount t)).2 = true then
    let step := (stepAt t (stepCount t)).1
    let row := rowAt s.rows t.id (stepCount t) step.role
    { word := if (handoffOf step.phase).2 = step.role then (handoffOf step.phase).1 else "",
      version := row.version, role := row.role, session := row.session, head := row.commit, verdict := row.verdict,
      summary := row.summary, body := row.report }
  else default

/-- doc.go:697-699, a hold on the acceptance that still holds the task at index `k` of `X`, told as a move tells it,
with no phase-finished notice before it, from `X` to `Y`, whole: the task held for its children, the hold's code
added to its told codes where they lack it, and then the retro-held notice numbered after `X`'s last effect id;
nothing else. A move's hold also updates the running agents (`Entry`); a release does not move the task. -/
def HoldTold (X : Stepping) (k : Nat) (Y : Stepping) : Prop :=
  let T := X.s.tasks.getD k default
  let hold := retroHoldOf X.s T
  let fresh := !T.retroHeldTold.contains hold.1.code
  let held := { T with
    state := TaskHeldForChildren,
    retroHeldTold := if fresh = true then sortStrings (T.retroHeldTold ++ [hold.1.code]) else T.retroHeldTold }
  Y.s = { X.s with
    tasks := X.s.tasks.set k held,
    lastEffect := if fresh = true then X.s.lastEffect + 1 else X.s.lastEffect } ∧
  Y.effects = X.effects ++ (if fresh = true then [{ retroHeldOf X.s T hold.1 with id := X.s.lastEffect + 1 }] else [])

/-- doc.go's release of the task at index `k` of `X`, giving `Y`. A task not held for its children at its retro is
left. Where one of the three holds on the acceptance still holds it, that hold is told as a move tells it, with no
phase-finished notice before it (`HoldTold`). Where none does, the task runs again where it stands, MovedAt is the
event's time, and its place is entered as a move enters it, not moved back, with no reason and no notice of the move,
carrying the report of its last step. -/
def ReleaseOne (k : Nat) (X Y : Stepping) : Prop :=
  (¬ HeldAtRetro (X.s.tasks.getD k default) → Y = X) ∧
  (HeldAtRetro (X.s.tasks.getD k default) → (retroHoldOf X.s (X.s.tasks.getD k default)).2 = true →
    Y.«at» = X.«at» ∧ HoldTold X k Y) ∧
  (HeldAtRetro (X.s.tasks.getD k default) → (retroHoldOf X.s (X.s.tasks.getD k default)).2 = false →
    Y.«at» = X.«at» ∧ Y.s.movedAt = X.«at» ∧
      Entry { X with s.movedAt := X.«at» } k { X.s.tasks.getD k default with state := TaskRunning } false
        (lastStepReport X.s { X.s.tasks.getD k default with state := TaskRunning }) "" default [] Y.s Y.effects)

/-- doc.go's third pass from the stepping `B`: where OutOfWorkflow, Lingers or TreeWaits holds, nothing; else each
task, in task order, released by `ReleaseOne` from the stepping the task before it left. -/
def HeldReleased (B C : Stepping) : Prop :=
  SettleKeeps.Kept B C ∧
  (B.s.outOfWorkflow = true ∨ B.s.lingers = true ∨ B.s.treeWaits = true → C = B) ∧
  (B.s.outOfWorkflow = false → B.s.lingers = false → B.s.treeWaits = false →
    ∃ X : Nat → Stepping, X 0 = B ∧ X B.s.tasks.length = C ∧
      ∀ k < B.s.tasks.length, ReleaseOne k (X k) (X (k + 1)))

/-- doc.go "A Settle at time t", its first pass: where no task verifies, each task that waits for a verifying waits
again as it did before the hold, a running task for its attestation and a passed one for nothing (`releaseVerifying`;
LEGION's ruling (a)), so the passes after it do what the verifying held back. -/
def VerifyingReleased (st R : Stepping) : Prop := R = releaseVerifying st

/-- One pass of doc.go's pass after the release from `st`: the settle's pass of the attestations, as `settle_moves`
states it, keeping the event's time, the open runs and the settings the later passes read. Each task does what its rule
says (`AttestRule`): made done where its attestation is complete, sent back to its first attesting place or, while a
task verifies, held waiting for that verifying (`verifyingHeld`), or moved on; and the pass is the chain of its tasks'
steps from the tasks the rounds leave (`SettleAttest.SettleStep`). -/
def AttestationsSettled (st A : Stepping) : Prop :=
  SettleKeeps.Kept st A ∧
  ((st.s.attests = false ∨ st.s.lingers = true) → A = st) ∧
  A.s.applied = st.s.applied ∧ A.s.movedAt = st.s.movedAt ∧ A.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
  ∃ m, A.effects = st.effects ++ m ∧
    (∀ j, A.s.tasks.getD j default = st.s.tasks.getD j default ∨
         A.s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
         (((st.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st.s.tasks.getD j default) = false) ∧
          ((A.s.tasks.getD j default).wait = WaitAttestation ∨
           ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st.s.tasks.getD j default).id) ∨
                    (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id))) ∨
         (holdable (st.s.tasks.getD j default) = true ∧
          A.s.tasks.getD j default = { st.s.tasks.getD j default with wait := WaitVerifying })) ∧
    (st.s.attests = true → st.s.lingers = false →
      (∀ j, j < st.s.tasks.length → SettleAttest.AttestRule st j (A.s.tasks.getD j default) m) ∧
      SettleAttest.SettleChain st A)

/-- One pass of the copy's settle meets `AttestationsSettled`. -/
theorem pass_settled (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    AttestationsSettled st (settlePass st) :=
  ⟨SettleKeeps.Kept.settlePass (SettleKeeps.Kept.refl st), settle_moves st hN⟩

/-- The attestations settle from `st`: a chain of passes, each `AttestationsSettled` and each changing something,
at most one more than the tasks, ending at `A`, where one more pass changes nothing. -/
def AttestationsRepeated (st A : Stepping) : Prop :=
  ∃ (k : Nat) (X : Nat → Stepping), k ≤ st.s.tasks.length + 1 ∧ X 0 = st ∧ X k = A ∧
    (∀ i, i < k → AttestationsSettled (X i) (X (i + 1)) ∧ X (i + 1) ≠ X i) ∧ AttestationsSettled A A

/-- The copy's settle of the attestations meets `AttestationsRepeated` (`SettleFixpoint.settle_repeats`). -/
theorem copy_repeated (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    AttestationsRepeated st (settleAttestations st) := by
  obtain ⟨k, hk, he, hne, hfix⟩ := SettleFixpoint.settle_repeats st hN
  refine ⟨k, fun i => SettleRepeat.passes i st, hk, rfl, he.symm, fun i hi => ⟨?_, hne i hi⟩, ?_⟩
  · show AttestationsSettled (SettleRepeat.passes i st) (SettleRepeat.passes (i + 1) st)
    rw [SettleRepeat.passes_succ']
    exact pass_settled _ (SettleFixpoint.passes_ids i st hN).1
  · have h := pass_settled (SettleRepeat.passes k st) (SettleFixpoint.passes_ids k st hN).1
    rw [hfix] at h
    rw [he]
    exact h

/-- A relation each pass's input stands in to its output, reflexive and transitive, holds from `AttestationsRepeated`'s
input to its output. -/
theorem AttestationsRepeated.rel {st A : Stepping} (h : AttestationsRepeated st A) (P : Stepping → Stepping → Prop)
    (hrefl : ∀ x, P x x) (htrans : ∀ a b c, P a b → P b c → P a c)
    (hstep : ∀ x y, AttestationsSettled x y → P x y) : P st A := by
  obtain ⟨k, X, -, h0, hk, hs, -⟩ := h
  have : ∀ i, i ≤ k → P st (X i) := by
    intro i hi
    induction i with
    | zero => rw [h0]; exact hrefl st
    | succ i ih => exact htrans _ _ _ (ih (by omega)) (hstep _ _ (hs i (by omega)).1)
  rw [← hk]
  exact this k (Nat.le_refl k)

/-- `AttestationsRepeated` keeps what each pass keeps (`SettleKeeps.Kept`). -/
theorem AttestationsRepeated.kept {st A : Stepping} (h : AttestationsRepeated st A) : SettleKeeps.Kept st A :=
  h.rel SettleKeeps.Kept SettleKeeps.Kept.refl (fun _ _ _ => SettleKeeps.Kept.trans) fun _ _ hs => hs.1

/-- `AttestationsRepeated` keeps the tasks' ids, as each pass does. -/
theorem AttestationsRepeated.ids {st A : Stepping} (h : AttestationsRepeated st A) :
    A.s.tasks.map (·.id) = st.s.tasks.map (·.id) :=
  h.rel (fun a b => b.s.tasks.map (·.id) = a.s.tasks.map (·.id)) (fun _ => rfl)
    (fun _ _ _ h1 h2 => h2.trans h1) fun _ _ hs => hs.2.2.2.2.1

/-- On a plan that does not attest, or a tree that lingers, `AttestationsRepeated` names its input: a pass changes
nothing there, so the chain has no pass. -/
theorem AttestationsRepeated.idle {st A : Stepping} (h : AttestationsRepeated st A)
    (hi : st.s.attests = false ∨ st.s.lingers = true) : A = st := by
  obtain ⟨k, X, -, h0, hk, hs, -⟩ := h
  cases k with
  | zero => rw [← hk, h0]
  | succ k =>
    exfalso
    obtain ⟨h1, hne⟩ := hs 0 (Nat.zero_lt_succ k)
    rw [h0] at h1 hne
    exact hne (h1.2.1 hi)

/-- Where every pass from `st` leaves `st`, `AttestationsRepeated` names `st`: the chain has no pass. -/
theorem AttestationsRepeated.still {st A : Stepping} (h : AttestationsRepeated st A)
    (hs : ∀ y, AttestationsSettled st y → y = st) : A = st := by
  obtain ⟨k, X, -, h0, hk, hst, -⟩ := h
  cases k with
  | zero => rw [← hk, h0]
  | succ k =>
    exfalso
    obtain ⟨h1, hne⟩ := hst 0 (Nat.zero_lt_succ k)
    rw [h0] at h1 hne
    exact hne (hs _ h1)

/-- `AttestationsRepeated` ends at a stepping its pass leaves. -/
theorem AttestationsRepeated.last {st A : Stepping} (h : AttestationsRepeated st A) : AttestationsSettled A A := by
  obtain ⟨-, -, -, -, -, -, h⟩ := h
  exact h

/-- Where the tasks' ids are distinct, `AttestationsSettled` names the copy's pass. -/
theorem settled_eq_pass {x y : Stepping} (hN : (x.s.tasks.map (·.id)).Nodup) (h : AttestationsSettled x y) :
    y = settlePass x := by
  by_cases hi : x.s.attests = false ∨ x.s.lingers = true
  · rw [h.2.1 hi]
    exact (SettleFrame.pass_idle x hi).symm
  · have ha : x.s.attests = true := by
      cases hx : x.s.attests
      · exact absurd (Or.inl hx) hi
      · rfl
    have hl : x.s.lingers = false := by
      cases hx : x.s.lingers
      · rfl
      · exact absurd (Or.inr hx) hi
    obtain ⟨-, -, -, -, -, _m, -, -, hr⟩ := h
    exact SettleAttest.chain_is_the_copy hN ha hl (hr ha hl).2

/-- Where the tasks' ids are distinct, `AttestationsRepeated` names the copy's settle of the attestations: each pass is
the copy's (`settled_eq_pass`), and the chain ends at the first pass that changes nothing. -/
theorem AttestationsRepeated.is_the_copy {st A : Stepping} (hN : (st.s.tasks.map (·.id)).Nodup)
    (h : AttestationsRepeated st A) : A = settleAttestations st := by
  obtain ⟨k, X, hk, h0, hA, hstep, hfix⟩ := h
  have hX : ∀ i, i ≤ k → X i = SettleRepeat.passes i st := by
    intro i hi
    induction i with
    | zero => exact h0
    | succ i ih =>
      have h1 := (hstep i (by omega)).1
      rw [ih (by omega)] at h1
      rw [settled_eq_pass (SettleFixpoint.passes_ids i st hN).1 h1, SettleRepeat.passes_succ']
  have hAk : A = SettleRepeat.passes k st := by rw [← hA, hX k (Nat.le_refl k)]
  have hNA : (A.s.tasks.map (·.id)).Nodup := by rw [hAk]; exact (SettleFixpoint.passes_ids k st hN).1
  have hfk : settlePass (SettleRepeat.passes k st) = SettleRepeat.passes k st := by
    rw [← hAk]; exact (settled_eq_pass hNA hfix).symm
  obtain ⟨k', -, he', hne', hfix'⟩ := SettleFixpoint.settle_repeats st hN
  rw [hAk, he']
  rcases Nat.lt_trichotomy k k' with hlt | heq | hgt
  · exfalso
    apply hne' k hlt
    rw [SettleRepeat.passes_succ', hfk]
  · rw [heq]
  · exfalso
    have h2 := (hstep k' hgt).2
    rw [hX (k' + 1) hgt, hX k' (Nat.le_of_lt hgt), SettleRepeat.passes_succ', hfix'] at h2
    exact h2 rfl

/-- The settle that does nothing does not settle `completeCase`: its passed task's attestation is complete, and the
rule makes it done. -/
theorem identity_does_not_settle :
    ¬ AttestationsSettled SettleAttest.completeCase SettleAttest.completeCase := by
  rintro ⟨-, -, -, -, -, m, -, -, hr⟩
  have hA := ((hr rfl rfl).1 0 (by decide)).1 rfl (by decide +kernel)
  have h1 := congrArg Task.state hA
  exact absurd h1 (by decide)

/--
info: 'Workflow.SettlePasses.identity_does_not_settle' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms identity_does_not_settle
/-- info: 'Workflow.SettlePasses.pass_settled' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_settled
/-- info: 'Workflow.SettlePasses.copy_repeated' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_repeated
/-- info: 'Workflow.SettlePasses.AttestationsRepeated.kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AttestationsRepeated.kept
/-- info: 'Workflow.SettlePasses.AttestationsRepeated.ids' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AttestationsRepeated.ids
/-- info: 'Workflow.SettlePasses.AttestationsRepeated.idle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AttestationsRepeated.idle

/-! ## The copy's release meets the rule -/

theorem heldAtRetro_bool (t : Task) :
    HeldAtRetro t ↔ (!(stepAt t t.«at»).2 || t.state != TaskHeldForChildren) = false ∧ (heldBefore t).2 = true := by
  rw [heldBefore_iff_holdPoint]
  unfold HeldAtRetro
  by_cases h1 : (stepAt t t.«at»).2 = true <;> by_cases h2 : t.state = TaskHeldForChildren <;> simp [h1, h2]

theorem lastReport_eq (s : State) (t : Task) : lastReport s t = lastStepReport s t := by
  unfold lastReport lastStepReport
  by_cases h : (stepAt t (stepCount t)).2 = true
  · simp only [h, Bool.not_true, Bool.false_eq_true, ↓reduceIte, bne_iff_ne, ne_eq, ite_not]
  · simp only [h, Bool.not_false, ↓reduceIte, Bool.false_eq_true]

theorem default_notice_kind : (default : Notice).kind = "" := rfl

/-- A hold that still holds the task at index `k` is told as a move tells it (`HoldTold`). -/
theorem holdRetro_told {X : Stepping} {k : Nat} {hold : RetroHold}
    (hr : retroHoldOf X.s (X.s.tasks.getD k default) = (hold, true)) :
    HoldTold X k (holdRetro X k (X.s.tasks.getD k default) hold default) := by
  unfold HoldTold
  dsimp only
  generalize X.s.tasks.getD k default = T at hr ⊢
  rw [hr, holdRetro_eq, tellEnded_spec]
  have hl : afterTold (default : Notice) X.s.lastEffect = X.s.lastEffect := by
    simp [afterTold, default_notice_kind]
  have he : toldAt (default : Notice) (X.s.lastEffect + 1) = [] := by
    simp [toldAt, default_notice_kind]
  by_cases hf : (!T.retroHeldTold.contains hold.code) = true
  · simp only [hf, ↓reduceIte, emit_eq, hl, he, List.append_nil]
    constructor <;> first | trivial | rfl
  · have hf0 : (!T.retroHeldTold.contains hold.code) = false := by simpa using hf
    simp only [hf0, Bool.false_eq_true, ↓reduceIte, hl, he, List.append_nil]
    constructor <;> first | trivial | rfl

/-- The release loop after the tasks before `k`: a chain of releases from `B`, keeping what `Kept` names and every
task's id. -/
def ReleasedSoFar (B : Stepping) (k : Nat) (b : Stepping) : Prop :=
  ∃ X : Nat → Stepping, X 0 = B ∧ X k = b ∧ (∀ j < k, ReleaseOne j (X j) (X (j + 1))) ∧
    SettleKeeps.Kept B b ∧ b.s.tasks.map (·.id) = B.s.tasks.map (·.id)

theorem ReleasedSoFar.extend {B b b' : Stepping} {k : Nat} (h : ReleasedSoFar B k b) (hR : ReleaseOne k b b')
    (hK : SettleKeeps.Kept b b') (hI : b'.s.tasks.map (·.id) = b.s.tasks.map (·.id)) :
    ReleasedSoFar B (k + 1) b' := by
  obtain ⟨X, h0, hk, hX, hKb, hIb⟩ := h
  refine ⟨fun j => if j ≤ k then X j else b', by simp [h0], by simp only [show ¬ k + 1 ≤ k by omega, ↓reduceIte],
    fun j hj => ?_, hKb.trans hK, hI.trans hIb⟩
  by_cases hjk : j < k
  · simp only [Nat.le_of_lt hjk, ↓reduceIte, show j + 1 ≤ k by omega]
    exact hX j hjk
  · have hj' : j = k := by omega
    subst hj'
    simp only [Nat.le_refl, ↓reduceIte, show ¬ j + 1 ≤ j by omega]
    rw [hk]
    exact hR

/-- The task at index `k` of `b`, running again. -/
def runningAt (b : Stepping) (k : Nat) : Task := { b.s.tasks.getD k default with state := TaskRunning }

/-- `b` with the task at index `k` running again and `MovedAt` the stepping's time, as the release enters it. -/
def releasedFrom (b : Stepping) (k : Nat) : Stepping :=
  { { b with s.tasks := putTask b.s.tasks k (runningAt b k) } with s.movedAt := b.«at» }

theorem heldReleased_releaseHeldRetro (B : Stepping) (hN : (B.s.tasks.map (·.id)).Nodup) :
    HeldReleased B (releaseHeldRetro B) := by
  refine ⟨SettleKeeps.Kept.releaseHeldRetro (SettleKeeps.Kept.refl B), fun h => ?_, fun h1 h2 h3 => ?_⟩
  · unfold releaseHeldRetro
    rcases h with h | h | h <;> simp [h]
  · unfold releaseHeldRetro
    simp only [h1, h2, h3, Bool.or_false, Bool.false_eq_true, ↓reduceIte, Std.Legacy.Range.forIn_eq_forIn_range',
      Id.run_bind, Id.run_pure]
    have hsize : [:B.s.tasks.length].size = B.s.tasks.length := by simp [Std.Legacy.Range.size]
    rw [hsize]
    generalize hres : (forIn (List.range' 0 B.s.tasks.length) B _ : Id Stepping) = res
    have hP : ReleasedSoFar B B.s.tasks.length res := by
      rw [← hres]
      refine forIn_range_induct _ _ _ (ReleasedSoFar B)
        ⟨fun _ => B, rfl, rfl, fun _ h => absurd h (Nat.not_lt_zero _), SettleKeeps.Kept.refl B, rfl⟩ ?_
      intro k b hk hb
      have hbl : k < b.s.tasks.length := by
        obtain ⟨-, -, -, -, -, hI⟩ := hb
        rw [SettleFrame.length_of_ids hI]; exact hk
      have hbN : (b.s.tasks.map (·.id)).Nodup := by
        obtain ⟨-, -, -, -, -, hI⟩ := hb
        rw [hI]; exact hN
      by_cases hH : HeldAtRetro (b.s.tasks.getD k default)
      · obtain ⟨hc1, hc2⟩ := (heldAtRetro_bool _).mp hH
        have hc2' : (!(heldBefore (b.s.tasks.getD k default)).2) = false := by rw [hc2]; rfl
        cases hr : (retroHoldOf b.s (b.s.tasks.getD k default)).2
        · simp only [hc1, hc2', hr, Bool.false_eq_true, ↓reduceIte]
          have hKX : SettleKeeps.Kept b (releasedFrom b k) := ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
          have hids2 : (releasedFrom b k).s.tasks.map (·.id) = b.s.tasks.map (·.id) := SettleFrame.map_id_set rfl
          have hti : taskIndex b.s.tasks (runningAt b k).id = (k, true) := SettleFrame.taskIndex_nodup hbN hbl
          have hti2 : taskIndex (releasedFrom b k).s.tasks (runningAt b k).id = (k, true) := by
            rw [taskIndex_map hids2, hti]
          have hFr := SettleFrame.frame_enter (releasedFrom b k) (runningAt b k) false
            (lastReport (releasedFrom b k).s (runningAt b k)) "" default (by rw [hti2]) (by rw [hids2]; exact hbN)
          have hE := (enters (B := { b with s.movedAt := b.«at» }) (i := k) (T' := runningAt b k) rfl
            (by show (taskIndex b.s.tasks (runningAt b k).id).1 = k; rw [hti]) hbl false
            (lastStepReport b.s (runningAt b k)) "" default).2.2.2
          have hY : enter (releasedFrom b k) (runningAt b k) false (lastReport (releasedFrom b k).s (runningAt b k))
              "" default = enter { { b with s.movedAt := b.«at» } with
                s.tasks := ({ b with s.movedAt := b.«at» } : Stepping).s.tasks.set k (runningAt b k) }
              (runningAt b k) false (lastStepReport b.s (runningAt b k)) "" default := by
            rw [lastReport_eq]
            rfl
          refine ⟨enter (releasedFrom b k) (runningAt b k) false (lastReport (releasedFrom b k).s (runningAt b k))
            "" default, rfl, hb.extend ⟨fun h => absurd hH h, fun _ h => by rw [hr] at h; exact absurd h (by decide),
            fun _ _ => ⟨(SettleKeeps.Kept.enter hKX).1, hFr.1.2.1, ?_⟩⟩ (SettleKeeps.Kept.enter hKX)
            (hFr.1.2.2.1.trans hids2)⟩
          rw [hY]
          exact hE
        · simp only [hc1, hc2', hr, Bool.false_eq_true, ↓reduceIte]
          have hrr : retroHoldOf b.s (b.s.tasks.getD k default) =
              ((retroHoldOf b.s (b.s.tasks.getD k default)).1, true) := Prod.ext rfl hr
          have hK := SettleKeeps.Kept.holdRetro (ti := k) (t := b.s.tasks.getD k default)
            (hold := (retroHoldOf b.s (b.s.tasks.getD k default)).1) (n := default) (SettleKeeps.Kept.refl b)
          refine ⟨_, rfl, hb.extend ⟨fun h => absurd hH h, fun _ _ => ⟨hK.1, holdRetro_told hrr⟩,
            fun _ h => by rw [hr] at h; exact absurd h (by decide)⟩ hK
            (SettleFrame.frame_holdRetro b k _ _ default rfl).1.2.2.1⟩
      · have hb' : (!(stepAt (b.s.tasks.getD k default) (b.s.tasks.getD k default).«at»).2 ||
            (b.s.tasks.getD k default).state != TaskHeldForChildren) = true ∨
            (!(heldBefore (b.s.tasks.getD k default)).2) = true := by
          rw [heldAtRetro_bool] at hH
          cases h1 : (!(stepAt (b.s.tasks.getD k default) (b.s.tasks.getD k default).«at»).2 ||
            (b.s.tasks.getD k default).state != TaskHeldForChildren)
          · right
            have h2 : (heldBefore (b.s.tasks.getD k default)).2 = false := by
              cases h2 : (heldBefore (b.s.tasks.getD k default)).2
              · rfl
              · exact absurd ⟨h1, h2⟩ hH
            rw [h2]; rfl
          · left; rfl
        refine ⟨b, ?_, hb.extend ⟨fun _ => rfl, fun h => absurd h hH, fun h => absurd h hH⟩
          (SettleKeeps.Kept.refl b) rfl⟩
        rcases hb' with h | h
        · simp only [h, ↓reduceIte]; rfl
        · simp only [h, ↓reduceIte, Bool.or_eq_true]
          split <;> rfl
    obtain ⟨X, h0, hX, hR, -, -⟩ := hP
    exact ⟨X, h0, hX, hR⟩

/-! ## A pass only adds effects -/

theorem output_prefix {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suffix : List Effect}
    {s' : State} {effs : List Effect} (h : EntryOutput next last ra pre suffix s' effs) :
    ∃ l, effs.map unId = pre.map unId ++ l := by
  rw [h.2]
  exact ⟨(stamped last suffix).map unId, List.map_append⟩

theorem prefix_trans {a b c : List Effect} (h1 : ∃ l, b.map unId = a.map unId ++ l)
    (h2 : ∃ l, c.map unId = b.map unId ++ l) : ∃ l, c.map unId = a.map unId ++ l := by
  obtain ⟨l1, h1⟩ := h1
  obtain ⟨l2, h2⟩ := h2
  exact ⟨l1 ++ l2, by rw [h2, h1, List.append_assoc]⟩

theorem prefix_append (a l : List Effect) : ∃ m, (a ++ l).map unId = a.map unId ++ m :=
  ⟨l.map unId, List.map_append⟩

theorem prefix_of_out {B pre effs : List Effect} (hp : B <+: pre) (h : ∃ l, effs.map unId = pre.map unId ++ l) :
    ∃ l, effs.map unId = B.map unId ++ l := by
  obtain ⟨t, rfl⟩ := hp
  obtain ⟨l, hl⟩ := h
  exact ⟨t.map unId ++ l, by rw [hl, List.map_append, List.append_assoc]⟩

theorem by_prop {P Q R G : Prop} (h1 : P → Q) (h2 : ¬ P → R) (hq : Q → G) (hr : R → G) : G :=
  (Classical.em P).elim (fun p => hq (h1 p)) (fun p => hr (h2 p))

theorem by_bool {b : Bool} {Q R G : Prop} (h1 : b = true → Q) (h2 : b = false → R) (hq : Q → G) (hr : R → G) :
    G := by
  cases b
  · exact hr (h2 rfl)
  · exact hq (h1 rfl)

/-- An entry only adds effects to its stepping's. -/
theorem Entry.prefix {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) : ∃ l, effs.map unId = B.effects.map unId ++ l := by
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact prefix_of_out (by simp [List.prefix_append]) (output_prefix (h3 hh hc ha))
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => prefix_of_out (by simp [List.prefix_append]) (output_prefix ho)) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht))
          (fun ho => prefix_of_out (by simp [List.prefix_append]) (output_prefix ho)) (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => prefix_of_out (by simp [List.prefix_append]) (output_prefix ho))
          (fun ho => prefix_of_out (by simp [List.prefix_append]) (output_prefix ho))
    · exact prefix_of_out (by simp [List.prefix_append]) (output_prefix (h2 hh hc))
  · exact prefix_of_out (by simp [List.prefix_append]) (output_prefix (h1 hh))

/-- A release only adds effects. -/
theorem ReleaseOne.prefix {k : Nat} {X Y : Stepping} (h : ReleaseOne k X Y) :
    ∃ l, Y.effects.map unId = X.effects.map unId ++ l := by
  obtain ⟨h1, h2, h3⟩ := h
  by_cases hH : HeldAtRetro (X.s.tasks.getD k default)
  · cases hr : (retroHoldOf X.s (X.s.tasks.getD k default)).2
    · obtain ⟨l, hl⟩ := Entry.prefix (h3 hH hr).2.2
      exact ⟨l, hl⟩
    · obtain ⟨-, -, he⟩ := h2 hH hr
      rw [he]
      exact ⟨_, List.map_append⟩
  · rw [h1 hH]
    exact ⟨[], by simp⟩

/-- The release pass only adds effects. -/
theorem HeldReleased.prefix {B C : Stepping} (h : HeldReleased B C) :
    ∃ l, C.effects.map unId = B.effects.map unId ++ l := by
  obtain ⟨-, h1, h2⟩ := h
  cases ho : B.s.outOfWorkflow
  · cases hl : B.s.lingers
    · cases ht : B.s.treeWaits
      · obtain ⟨X, h0, hn, hX⟩ := h2 ho hl ht
        suffices ∀ k ≤ B.s.tasks.length, ∃ l, (X k).effects.map unId = B.effects.map unId ++ l by
          rw [← hn]; exact this _ (Nat.le_refl _)
        intro k
        induction k with
        | zero => intro _; rw [h0]; exact ⟨[], by simp⟩
        | succ k ih => intro hk; exact prefix_trans (ih (by omega)) (hX k (by omega)).prefix
      · rw [h1 (Or.inr (Or.inr ht))]; exact ⟨[], by simp⟩
    · rw [h1 (Or.inr (Or.inl hl))]; exact ⟨[], by simp⟩
  · rw [h1 (Or.inl ho)]; exact ⟨[], by simp⟩

/-- Where no task is held at its retro, the release pass changes nothing. -/
theorem later_same {B C : Stepping} (hC : HeldReleased B C)
    (hn : ∀ k, k < B.s.tasks.length → ¬ HeldAtRetro (B.s.tasks.getD k default)) : C = B := by
  obtain ⟨-, h1, h2⟩ := hC
  by_cases hc : B.s.outOfWorkflow = true ∨ B.s.lingers = true ∨ B.s.treeWaits = true
  · exact h1 hc
  · simp only [not_or, Bool.not_eq_true] at hc
    obtain ⟨X, hX0, hXn, hXr⟩ := h2 hc.1 hc.2.1 hc.2.2
    have key : ∀ j, j ≤ B.s.tasks.length → X j = B := by
      intro j
      induction j with
      | zero => intro _; exact hX0
      | succ j ih =>
        intro hj
        have hXj := ih (by omega)
        rw [(hXr j (by omega)).1 (by rw [hXj]; exact hn j (by omega)), hXj]
    rw [← hXn]
    exact key _ (Nat.le_refl _)

/-- The release pass keeps the linger the first pass kept. -/
theorem lingers_released {st A B C : Stepping} (hK : SettleKeeps.Kept st A) (hl : st.s.lingers = false)
    (hB : RunsEnded none A B) (hC : HeldReleased B C) : C.s.lingers = false := by
  have hBl : B.s.lingers = A.s.lingers := by rw [hB]
  rw [hC.1.2.2.2.1, hBl, hK.2.2.2.1, hl]

/-- Where nothing is held at its retro, the later passes' effects and owed tasks are the run end's after the first
pass's, then the carried joins. -/
theorem later_effects {st A B C D : Stepping} (hK : SettleKeeps.Kept st A) (hl : st.s.lingers = false)
    (hB : RunsEnded none A B) (hC : HeldReleased B C) (hD : JoinedAgain C D)
    (hn : ∀ k, k < A.s.tasks.length → ¬ HeldAtRetro (A.s.tasks.getD k default)) :
    D.effects = A.effects ++ (runEnds A.s A.effects none).1 ++ numbered B.s.lastEffect (carriedJoins A.s.tasks) ∧
      D.s.owed = (runEnds A.s A.effects none).2.1 := by
  have hBt : B.s.tasks = A.s.tasks := by rw [hB]
  have hCB : C = B := later_same hC (fun k hk => by rw [hBt] at hk ⊢; exact hn k hk)
  have hCl := lingers_released hK hl hB hC
  rw [hD.2 hCl, hCB]
  rw [hCB] at hCl
  refine ⟨?_, ?_⟩
  · show B.effects ++ numbered B.s.lastEffect (carriedJoins B.s.tasks) = _
    rw [hBt]
    rw [hB]
  · show B.s.owed = _
    rw [hB]

/-- Where nothing is held at its retro, the later passes keep whether the plan attests as the first pass left it. -/
theorem later_attests {st A B C D : Stepping} (hK : SettleKeeps.Kept st A) (hl : st.s.lingers = false)
    (hB : RunsEnded none A B) (hC : HeldReleased B C) (hD : JoinedAgain C D)
    (hn : ∀ k, k < A.s.tasks.length → ¬ HeldAtRetro (A.s.tasks.getD k default)) :
    D.s.attests = A.s.attests := by
  have hBt : B.s.tasks = A.s.tasks := by rw [hB]
  have hCB : C = B := later_same hC (fun k hk => by rw [hBt] at hk ⊢; exact hn k hk)
  have hCl := lingers_released hK hl hB hC
  rw [hD.2 hCl, hCB]
  show B.s.attests = A.s.attests
  rw [hB]

/-! ## The last pass: each task's merge judged -/

/-- doc.go "To judge T's merge" (lines 643-647) at a `Settle`, which applies no linked pull request's merge: T's merge
has what finishes it where the merger's row at T's At holds a completion, T's step there the merger's (the merger's
report taken), or where LinkedMerged (a pull request the issue links merged to main as the issue's). -/
def SettleTriggered (s : State) (T : Task) : Prop :=
  (stepAt T T.«at»).1.role = Merger ∧ (rowAt s.rows T.id T.«at» Merger).completed ≠ 0 ∨ s.linkedMerged = true

instance (s : State) (T : Task) : Decidable (SettleTriggered s T) := by unfold SettleTriggered; infer_instance

/-- doc.go "To judge T's merge" (lines 649-651), the read of the branch of the task at index `k` of `X` asked, from `X`
to `Y`, whole: read_branch names the task's ID, At and its step's Role, numbered after `X`'s last effect; nothing else
changes. -/
def BranchReadAsked (X : Stepping) (k : Nat) (Y : Stepping) : Prop :=
  let T := X.s.tasks.getD k default
  Y = { X with
    s.lastEffect := X.s.lastEffect + 1,
    effects := X.effects ++ [{ (default : Effect) with
      id := X.s.lastEffect + 1, kind := EffectReadBranch,
      step := { (default : StepRecord) with task := T.id, place := T.«at», role := (stepAt T T.«at»).1.role } }] }

/-- doc.go "To finish a merge" (lines 652-657), the finish of the merge of the task at index `k` of `X`, from `X` to
`Y`, whole: MovedAt is the step's time; each task still owed to the task at its place is mooted as no longer wanted,
numbered after `X`'s last effect (`Leaves`, as a task that leaves its place moots them); the task is verifying;
MergerOwed is whether the run of the step's role (the merger) at the task's place with the highest Entry is given
(`entryRun`) and that role's row there holds no completion; the task's agent leaves the running agents (`leftAgents`),
as a task done past its last place leaves them; and finish_merge names the task's ID, At and its step's Role, with no
Merge (a `Settle` applies no linked pull request's merge), numbered after the moots. Nothing else changes. -/
def MergeFinish (X : Stepping) (k : Nat) (Y : Stepping) : Prop :=
  let T := X.s.tasks.getD k default
  let role := (stepAt T T.«at»).1.role
  let L := Leaves { X with s.movedAt := X.«at» } T.id T.«at»
  Y = { s := { L.s with
          mergerOwed := (entryRun X.s.runs T.id T.«at» role).2 && (entryRun X.s.runs T.id T.«at» role).1.given &&
            (rowAt X.s.rows T.id T.«at» role).completed == 0,
          runningAgents := leftAgents X.s T.id,
          tasks := X.s.tasks.set k { T with state := TaskVerifying },
          lastEffect := L.s.lastEffect + 1 },
        effects := L.effects ++ [{ (default : Effect) with
          id := L.s.lastEffect + 1, kind := EffectFinishMerge,
          step := { (default : StepRecord) with task := T.id, place := T.«at», role } }],
        «at» := X.«at» }

/-- doc.go "To judge T's merge" (lines 658-659), the tell of the task at index `k` of `X` whose branch a read found
ahead of its base (`branchAhead`), from `X` to `Y`, whole: where the told record of that head stands (`aheadTold`: the
issue, its generation, the task and the head), nothing changes; else the record is written (`putTold`), a role message
carrying the words of the tell (`branchAheadWords`: the branch, the base and the task) goes to the task's merger (the
claim of the run of the merger's role at the task's place with the highest Entry, else the claim the step's start runs
under: `aheadMerger`) where that claim is not empty and the issue's key is an issue key, and then a pull-request-missing
notice carrying the same words goes to the owner, naming the task and its place, each numbered after the effect before
it. Nothing else changes. -/
def BranchAheadTold (X : Stepping) (k : Nat) (Y : Stepping) : Prop :=
  let T := X.s.tasks.getD k default
  let told : Stepping := { X with s.told := putTold X.s.told (aheadTold X.s T) }
  let notice : Core.EffectID → Effect := fun i => { (default : Effect) with
    id := i, kind := EffectNotice,
    notice := { (default : Notice) with
      to := X.s.owner, kind := NoticePullRequestMissing, task := T.id, place := T.«at», why := branchAheadWords T } }
  (X.s.told.contains (aheadTold X.s T) = true → Y = X) ∧
  (X.s.told.contains (aheadTold X.s T) = false →
    Y = if (aheadMerger X.s T != "" && isIssueKey X.s.issue) = true then
        { told with
          s.lastEffect := X.s.lastEffect + 1 + 1,
          effects := X.effects ++ [{ (default : Effect) with
            id := X.s.lastEffect + 1, kind := EffectRoleMessage,
            message := { «to» := aheadMerger X.s T, role := (stepAt T T.«at»).1.role, body := branchAheadWords T } }] ++
            [notice (X.s.lastEffect + 1 + 1)] }
      else { told with s.lastEffect := X.s.lastEffect + 1, effects := X.effects ++ [notice (X.s.lastEffect + 1)] })

/-- doc.go "To judge T's merge" at a `Settle`, the judgment of the merge of the task at index `k` of `X`, giving `Y`:
where the task has nothing left to merge (`mergeFinishes`) and its merge has what finishes it (`SettleTriggered`), the
merge finishes where its branch read clear (`branchClear`, `MergeFinish`); where it did not, its merger and the owner
are told once where a read found the branch ahead of its base (`branchAhead`, `BranchAheadTold`), and else the read of
its branch is asked (`BranchReadAsked`); else nothing changes. -/
def MergeJudged (k : Nat) (X Y : Stepping) : Prop :=
  let T := X.s.tasks.getD k default
  (¬ (mergeFinishes X.s T = true ∧ SettleTriggered X.s T) → Y = X) ∧
  (mergeFinishes X.s T = true → SettleTriggered X.s T → T.branchClear = false → T.branchAhead.head = "" →
    BranchReadAsked X k Y) ∧
  (mergeFinishes X.s T = true → SettleTriggered X.s T → T.branchClear = false → T.branchAhead.head ≠ "" →
    BranchAheadTold X k Y) ∧
  (mergeFinishes X.s T = true → SettleTriggered X.s T → T.branchClear = true → MergeFinish X k Y)

/-- doc.go's last pass of a `Settle` from the stepping `R` the return pass left: where OutOfWorkflow, nothing; else
each task's merge, in task order, judged by `MergeJudged` from the stepping the task before it left. -/
def MergesFinished (R E : Stepping) : Prop :=
  (R.s.outOfWorkflow = true → E = R) ∧
  (R.s.outOfWorkflow = false →
    ∃ X : Nat → Stepping, X 0 = R ∧ X R.s.tasks.length = E ∧
      ∀ k < R.s.tasks.length, MergeJudged k (X k) (X (k + 1)))

/-- The copy's trigger of a merge's finish at a `Settle` (`mergeTrigger`, naming no linked pull request) is
`SettleTriggered`. -/
theorem mergeTrigger_settle (s : State) (T : Task) : (mergeTrigger s T default).2 = true ↔ SettleTriggered s T := by
  unfold mergeTrigger SettleTriggered
  by_cases h1 : (stepAt T T.«at»).1.role = Merger <;>
  by_cases h2 : (rowAt s.rows T.id T.«at» Merger).completed = 0 <;>
  simp [h1, h2]

/-- The copy's finish of a merge, from the stepping whose MovedAt is its time and naming no linked pull request, is
`MergeFinish`. -/
theorem mergeFinish_finishMerge (X : Stepping) (k : Nat) :
    MergeFinish X k (finishMerge { X with s.movedAt := X.«at» } k default) := by
  unfold MergeFinish finishMerge
  simp only [Id.run_pure, Id.run_bind, ↓pairMatch]
  rw [mootOwed_leaves, forgetRunningAgent_left]
  rfl

/-- The copy's tell of a branch ahead (`tellBranchAhead`) of the task at index `k` meets `BranchAheadTold`. -/
theorem branchAheadTold_tellBranchAhead (X : Stepping) (k : Nat) :
    BranchAheadTold X k (tellBranchAhead X (X.s.tasks.getD k default)) := by
  refine ⟨fun hc => ?_, fun hc => ?_⟩
  · unfold tellBranchAhead
    rw [if_pos hc]
  · have hc' : ¬ (X.s.told.contains (aheadTold X.s (X.s.tasks.getD k default)) = true) := by
      rw [hc]; decide
    unfold tellBranchAhead
    rw [if_neg hc']
    dsimp only
    by_cases hm : (aheadMerger X.s (X.s.tasks.getD k default) != "" && isIssueKey X.s.issue) = true
    · simp only [if_pos hm]
      try rfl
    · simp only [if_neg hm]
      try rfl

/-- A tell of a branch ahead states its output whole: two outputs of one stepping are one. -/
theorem branchAheadTold_unique {k : Nat} {X Y1 Y2 : Stepping} (h1 : BranchAheadTold X k Y1)
    (h2 : BranchAheadTold X k Y2) : Y1 = Y2 := by
  cases hc : X.s.told.contains (aheadTold X.s (X.s.tasks.getD k default))
  · exact (h1.2 hc).trans (h2.2 hc).symm
  · exact (h1.1 hc).trans (h2.1 hc).symm

/-- The copy's judgment of one task's merge at a `Settle` (`settleMergeFinish`, naming no linked pull request) meets
`MergeJudged`. -/
theorem mergeJudged_settleMergeFinish (k : Nat) (X : Stepping) : MergeJudged k X (settleMergeFinish X k default) := by
  refine ⟨fun hn => ?_, fun hm hg hb ha => ?_, fun hm hg hb ha => ?_, fun hm hg hb => ?_⟩
  · refine C5Reach.settleMergeFinish_of_not X k default fun hm => ?_
    cases hg : (mergeTrigger X.s (X.s.tasks.getD k default) default).2
    · rfl
    · exact absurd ⟨hm, (mergeTrigger_settle _ _).mp hg⟩ hn
  · rw [C5Reach.settleMergeFinish_of_read X k default hm ((mergeTrigger_settle _ _).mpr hg) hb ha]
    rfl
  · rw [C5Reach.settleMergeFinish_of_ahead X k default hm ((mergeTrigger_settle _ _).mpr hg) hb ha]
    exact branchAheadTold_tellBranchAhead X k
  · rw [C5Reach.settleMergeFinish_of_finish X k default hm ((mergeTrigger_settle _ _).mpr hg) hb,
      C5Reach.mergeTrigger_fst]
    exact mergeFinish_finishMerge X k

/-- The copy's last pass of a `Settle` (`settleMergeFinishes`) meets `MergesFinished`. -/
theorem mergesFinished_settleMergeFinishes (R : Stepping) : MergesFinished R (settleMergeFinishes R) := by
  refine ⟨fun h => ?_, fun h => ?_⟩
  · unfold settleMergeFinishes
    simp [h]
  · unfold settleMergeFinishes
    simp only [h, Bool.false_eq_true, ↓reduceIte, Std.Legacy.Range.forIn_eq_forIn_range', Id.run_bind, Id.run_pure]
    have hsize : [:R.s.tasks.length].size = R.s.tasks.length := by simp [Std.Legacy.Range.size]
    rw [hsize]
    generalize hres : (forIn (List.range' 0 R.s.tasks.length) R _ : Id Stepping) = res
    have hP : ∃ X : Nat → Stepping, X 0 = R ∧ X R.s.tasks.length = res ∧
        ∀ j < R.s.tasks.length, MergeJudged j (X j) (X (j + 1)) := by
      rw [← hres]
      refine forIn_range_induct _ _ _
        (fun k b => ∃ X : Nat → Stepping, X 0 = R ∧ X k = b ∧ ∀ j < k, MergeJudged j (X j) (X (j + 1)))
        ⟨fun _ => R, rfl, rfl, fun _ h => absurd h (Nat.not_lt_zero _)⟩ ?_
      intro k b _ ⟨X, h0, hk, hX⟩
      refine ⟨settleMergeFinish b k default, rfl,
        fun j => if j ≤ k then X j else settleMergeFinish b k default, by simp [h0],
        by simp only [show ¬ k + 1 ≤ k by omega, ↓reduceIte], fun j hj => ?_⟩
      by_cases hjk : j < k
      · simp only [Nat.le_of_lt hjk, ↓reduceIte, show j + 1 ≤ k by omega]
        exact hX j hjk
      · have hj' : j = k := by omega
        subst hj'
        simp only [Nat.le_refl, ↓reduceIte, show ¬ j + 1 ≤ j by omega]
        rw [hk]
        exact mergeJudged_settleMergeFinish j b
    exact hP

/-- A judgment of one task's merge states its output whole: two outputs of one stepping are one. -/
theorem mergeJudged_unique {k : Nat} {X Y1 Y2 : Stepping} (h1 : MergeJudged k X Y1) (h2 : MergeJudged k X Y2) :
    Y1 = Y2 := by
  by_cases hc : mergeFinishes X.s (X.s.tasks.getD k default) = true ∧ SettleTriggered X.s (X.s.tasks.getD k default)
  · cases hb : (X.s.tasks.getD k default).branchClear
    · by_cases ha : (X.s.tasks.getD k default).branchAhead.head = ""
      · exact (show Y1 = _ from h1.2.1 hc.1 hc.2 hb ha).trans (show Y2 = _ from h2.2.1 hc.1 hc.2 hb ha).symm
      · exact branchAheadTold_unique (h1.2.2.1 hc.1 hc.2 hb ha) (h2.2.2.1 hc.1 hc.2 hb ha)
    · exact (show Y1 = _ from h1.2.2.2 hc.1 hc.2 hb).trans (show Y2 = _ from h2.2.2.2 hc.1 hc.2 hb).symm
  · exact (h1.1 hc).trans (h2.1 hc).symm

/-- The last pass fixes its output: two outputs of one stepping are one. -/
theorem mergesFinished_unique {R E1 E2 : Stepping} (h1 : MergesFinished R E1) (h2 : MergesFinished R E2) :
    E1 = E2 := by
  cases ho : R.s.outOfWorkflow
  · obtain ⟨X, hx0, hxn, hX⟩ := h1.2 ho
    obtain ⟨Z, hz0, hzn, hZ⟩ := h2.2 ho
    have key : ∀ k, k ≤ R.s.tasks.length → X k = Z k := by
      intro k
      induction k with
      | zero => intro _; rw [hx0, hz0]
      | succ k ih =>
        intro hk
        have hk' := ih (by omega)
        have hz := hZ k (by omega)
        rw [← hk'] at hz
        exact mergeJudged_unique (hX k (by omega)) hz
    rw [← hxn, ← hzn]
    exact key _ (Nat.le_refl _)
  · exact (h1.1 ho).trans (h2.1 ho).symm

/-- Where no task of `R` has nothing left to merge, the last pass changes nothing. -/
theorem mergesFinished_none {R E : Stepping} (hE : MergesFinished R E)
    (h : ∀ t ∈ R.s.tasks, mergeFinishes R.s t = false) : E = R := by
  cases ho : R.s.outOfWorkflow
  · obtain ⟨X, hX0, hXn, hXr⟩ := hE.2 ho
    have key : ∀ j, j ≤ R.s.tasks.length → X j = R := by
      intro j
      induction j with
      | zero => intro _; exact hX0
      | succ j ih =>
        intro hj
        have hXj := ih (by omega)
        have hmem : R.s.tasks.getD j default ∈ R.s.tasks := by
          simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (show j < R.s.tasks.length by omega)]
        have hm : mergeFinishes (X j).s ((X j).s.tasks.getD j default) = false := by
          rw [hXj]
          exact h _ hmem
        rw [(hXr j (by omega)).1 (fun hc => by rw [hm] at hc; exact absurd hc.1 (by decide)), hXj]
    rw [← hXn]
    exact key _ (Nat.le_refl _)
  · exact hE.1 ho

/-- `mergeFinishes` reads a running task: a task that does not run has no merge for the last pass to finish. -/
theorem mergeFinishes_not_running {s : State} {t : Task} (h : t.state ≠ TaskRunning) : mergeFinishes s t = false := by
  cases hm : mergeFinishes s t
  · rfl
  · exact absurd (C5Reach.mergeFinishes_facts hm).1 h

/-- `mergeFinishes` holds only of a task at its merge with nothing of its own to merge (`mergesWithNoPull`). -/
theorem mergeFinishes_noPull {s : State} {t : Task} (h : mergesWithNoPull t = false) : mergeFinishes s t = false := by
  unfold mergeFinishes
  simp [h]

/-! ### Fixtures -/

/-- Task `a` is held for its children at its retro, place 2, with no hold left on the acceptance, and an open run of
its own retro's place that is not the retro of no phase; task `c` runs at its testing place waiting for a join a
re-admission carried. -/
def settleState : State := { (default : State) with
  issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", lastEffect := 4,
  tasks := [
    { (default : Task) with
      id := "a", «at» := 2, state := TaskHeldForChildren,
      line := [lineStep Implementing Implementer "i" true, lineStep Retro Implementer "i"] },
    { (default : Task) with
      id := "c", «at» := 1, state := TaskRunning, wait := WaitJoin, joinUnqueued := true, joinAttempt := 2,
      line := [lineStep Testing Tester "t"] }],
  openRuns := [
    { generation := 3, task := "a", place := 2, role := Implementer, claim := "i", entry := 1, retroOpen := false }] }

/-- Task `m` runs at its merge, place 1, waiting for nothing, with no pull request of its own; the merger's row there
holds a completion (the merger's report taken) and a given run of the merger stands there; its branch read clear where
`clear`. -/
def mergeState (clear : Bool) : State := { (default : State) with
  issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", lastEffect := 4,
  tasks := [
    { (default : Task) with
      id := "m", «at» := 1, state := TaskRunning, line := [lineStep Merging Merger "m"], branchClear := clear }],
  rows := [{ (default : Row) with task := "m", place := 1, role := Merger, claim := "m", completed := 400 }],
  runs := [{ (default : Run) with task := "m", place := 1, role := Merger, claim := "m", entry := 1, given := true }] }

end SettlePasses

open SettleRules SettleKeeps SettlePasses

/-! ## A `Settle` -/

/--
doc.go "A Settle at time t": where no task verifies, each task that waits for a verifying waits again as it did before
the hold (`VerifyingReleased`); then the attestations settle (`AttestationsRepeated`: its pass, what `settle_moves`
states, keeping the event's time, `OpenRuns` and the settings, repeated until a pass changes nothing); then each open
run that is over ends, in `OpenRuns`' order
(`RunsEnded`); then each task held for its children at its retro, or at its merge on the line of the retro beside
the merge, is released where OutOfWorkflow, Lingers and TreeWaits are false (`HeldReleased`); then each carried join
is made again where Lingers is false (`JoinedAgain`); then each task whose own head's read lacks an input, and each
task that implements, passed or at the merge's gate, no run of which stands at its place in the current generation
(LEGION's decisions of 2026-12-17 06:33Z and 08:05Z), returns to its last implementation step, and each such passed
task that implements nothing is rejoined (08:05Z) (`returnLacking`, whose rule `LackingRules.returnLacking_spec`
states); then, where OutOfWorkflow is false, each task's merge is judged in task order (`MergesFinished`: a task with
nothing left to merge whose merge has what finishes it has its merge finished where its branch read clear, its merger
and the owner told once where a read found its branch ahead of its base, and the read of its branch asked where
neither holds). Each pass works on the stepping the pass before it left, and the
`Settle`'s state and effects are the last one's.

`hN` is the input's distinct-task-ids contract, as `settle_moves` takes it: the step finds a task by its id.
-/
theorem settle_passes (s : State) (t : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    ∃ R A B C D E : Stepping,
      VerifyingReleased { s, effects := [], «at» := t } R ∧
      AttestationsRepeated R A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ MergesFinished (returnLacking D) E ∧ settle s t = (E.s, E.effects) := by
  have hNR : ((releaseVerifying { s, effects := [], «at» := t }).s.tasks.map (·.id)).Nodup := by
    rw [releaseVerifying_ids]
    exact hN
  have hR := runsEnded_endOverRuns (settleAttestations (releaseVerifying { s, effects := [], «at» := t })) none
  have hNB : ((endOverRuns (settleAttestations (releaseVerifying { s, effects := [], «at» := t }))
      none).s.tasks.map (·.id)).Nodup := by
    rw [hR]
    show ((settleAttestations (releaseVerifying { s, effects := [], «at» := t })).s.tasks.map (·.id)).Nodup
    rw [(SettleFrame.settled_settle _ hNR).2.2.1]
    exact hNR
  exact ⟨_, _, _, _, _, _, rfl, copy_repeated _ hNR, hR, heldReleased_releaseHeldRetro _ hNB,
    joinedAgain_joinCarried _, mergesFinished_settleMergeFinishes _, rfl⟩

/-- `settle_passes` over a step function `f`: doc.go "A Settle at time t", at every input with distinct task ids and
every event of kind `Settle`, whatever its other fields, `f`'s answer to it is the six passes in their order from the
event's time, the run end ending only the runs that are over. -/
def SettlePassesAt (f : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventSettle → (s.tasks.map (·.id)).Nodup →
    ∃ R A B C D E : Stepping,
      VerifyingReleased { s, effects := [], «at» := e.«at» } R ∧
      AttestationsRepeated R A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ MergesFinished (returnLacking D) E ∧ f s e = (E.s, E.effects)

/-- `SettlePassesAt` read at `NewSettle t`. -/
theorem SettlePassesAt.at_newSettle {f : State → Event → State × List Effect} (h : SettlePassesAt f) (s : State)
    (t : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    ∃ R A B C D E : Stepping,
      VerifyingReleased { s, effects := [], «at» := t } R ∧
      AttestationsRepeated R A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ MergesFinished (returnLacking D) E ∧ f s (NewSettle t) = (E.s, E.effects) :=
  h s (NewSettle t) rfl hN

theorem step_settle_at (s : State) (t : Core.Time) : step s (NewSettle t) = settle s t := by
  simp [step, NewSettle, EventSettle, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable,
    EventAwaitAgent]

/-- The copy's `step` answers every event of kind `Settle` with `settle` at the event's time, reading no other field. -/
theorem step_settle_kind {s : State} {e : Event} (he : e.kind = EventSettle) : step s e = settle s e.«at» := by
  simp [step, he, EventSettle, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent]

/-- The copy's `step` meets `SettlePassesAt`. -/
theorem settle_passes_step : SettlePassesAt step := fun s e he hN => by
  obtain ⟨R, A, B, C, D, E, hR0, hA, hB, hC, hD, hE, hS⟩ := settle_passes s e.«at» hN
  exact ⟨R, A, B, C, D, E, hR0, hA, hB, hC, hD, hE, (step_settle_kind he).trans hS⟩

/-- The return pass changes nothing where the plan does not attest. -/
theorem returnLacking_not_attests {st : Stepping} (h : st.s.attests = false) : returnLacking st = st := by
  rw [returnLacking_eq]
  simp [h]

/-- The return pass takes no task that neither passed nor runs, and rejoins none. -/
theorem returnsLacking_state {s : State} {t : Task} (hp : t.state ≠ TaskPassed) (hr : t.state ≠ TaskRunning) :
    returnsLacking s t = false ∧ rejoinsUnread s t = false := by
  have h1 : (t.state == TaskPassed) = false := by simpa using hp
  have h2 : (t.state == TaskRunning) = false := by simpa using hr
  unfold returnsLacking rejoinsUnread
  simp [h1, h2]

/-- A task that reads no implementation input holds every attestation head its read must hold. -/
theorem containsAttestationHeads_of_noInputs {s : State} {t : Task} (h : implementationInputs s.tasks t = []) :
    containsAttestationHeads s t = true := by
  have hfold : ∀ l : List Attestation,
      List.foldl (fun (_ : Option Bool × Unit) (_ : Attestation) => ((none : Option Bool), ())) (none, ()) l =
        (none, ()) := by
    intro l
    induction l with
    | nil => rfl
    | cons _ _ ih => simpa using ih
  unfold containsAttestationHeads
  simp [h, hfold]

/-- A task that reads no implementation input needs no attestation head. -/
theorem neededAttestationHeads_of_noInputs {s : State} {t : Task} (h : implementationInputs s.tasks t = []) :
    neededAttestationHeads s t = [] := by
  have hfold : ∀ l : List Attestation, List.foldl (fun (b : List Input) (_ : Attestation) => b) [] l = [] := by
    intro l
    induction l with
    | nil => rfl
    | cons _ _ ih => simpa using ih
  unfold neededAttestationHeads
  simp [h, hfold]

/-- For a task that reads no implementation input, a read of its own head stands for the inputs it needs now where it
covered the joined head and compared the inputs its join takes now, which are ready. -/
theorem readStands_of_noInputs {s : State} {t : Task} (h : implementationInputs s.tasks t = [])
    (hc : ownHeadCovered t = true) (hk : t.readComparedKnown = true) (hj : (joinInputs s.tasks t).2 = true)
    (he : t.readCompared = (joinInputs s.tasks t).1) : readStands s t = true := by
  unfold readStands readInputs
  rw [neededAttestationHeads_of_noInputs h]
  generalize joinInputs s.tasks t = p at hj he ⊢
  obtain ⟨i, r⟩ := p
  dsimp only at hj he
  subst hj
  simp [hc, hk, he]

/-- The return pass takes a task whose own current head's read stands for the inputs it needs now (`readStands`,
main's `ReadStands` at cybermonklabs/legion#9982's 22fa0ba1), whose join is current and that reads no implementation
input neither back nor to a rejoin: its read lacks nothing, and it can be read. Restated at LEGION's decisions of
2026-12-17 06:33Z and 08:05Z, which return or rejoin a task no read of whose head stands where its read is due and
cannot be asked. -/
theorem returnsLacking_read {s : State} {t : Task} (hc : readStands s t = true)
    (hj : joinedCurrent s.tasks t = true) (hi : implementationInputs s.tasks t = []) :
    returnsLacking s t = false ∧ rejoinsUnread s t = false := by
  have hl : readLacksInput s t = false := by
    unfold readLacksInput
    simp [hj, containsAttestationHeads_of_noInputs hi]
  have hu : unreadable s t = false := by
    unfold unreadable
    simp [hc]
  unfold returnsLacking rejoinsUnread
  simp [hl, hu]

/-- The return pass changes nothing where it returns and rejoins no task. -/
theorem returnLacking_none {st : Stepping}
    (h : ∀ t ∈ st.s.tasks, returnsLacking st.s t = false ∧ rejoinsUnread st.s t = false) :
    returnLacking st = st := by
  rw [returnLacking_eq]
  split
  · rfl
  · refine forIn_invariant_mem st.s.tasks st _ (fun p => p = st) rfl ?_
    intro t ht p hp
    subst hp
    simp only [lackingStep, (h t ht).1, (h t ht).2, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    rfl

/-- The return pass changes nothing where each task's own current head's read stands for the inputs it needs now (it
covered the joined head and compared the inputs the task's join takes now, main's `ReadStands` at 22fa0ba1), its join
is current and it reads no implementation input, or it neither passed nor waits for attestation. -/
theorem returnLacking_read {st : Stepping}
    (h : ∀ t ∈ st.s.tasks, (ownHeadCovered t = true ∧ t.readComparedKnown = true ∧
      t.readCompared = (joinInputs st.s.tasks t).1 ∧ joinedCurrent st.s.tasks t = true ∧
      implementationInputs st.s.tasks t = []) ∨
      t.state ≠ TaskPassed ∧ (t.state ≠ TaskRunning ∨ t.wait ≠ WaitAttestation)) :
    returnLacking st = st := by
  refine returnLacking_none fun t ht => ?_
  rcases h t ht with ⟨hc, hk, he, hj, hi⟩ | ⟨hp, hw⟩
  · have hready : (joinInputs st.s.tasks t).2 = true := by
      have hj' := hj
      unfold joinedCurrent at hj'
      generalize joinInputs st.s.tasks t = p at hj' ⊢
      obtain ⟨i, r⟩ := p
      cases r
      · simp at hj'
      · rfl
    exact returnsLacking_read (readStands_of_noInputs hi hc hk hready he) hj hi
  · have h1 : (t.state == TaskPassed) = false := by simpa using hp
    have h2 : (t.state == TaskRunning && t.wait == WaitAttestation) = false := by
      rcases hw with hw | hw
      · simp [show (t.state == TaskRunning) = false by simpa using hw]
      · simp [show (t.wait == WaitAttestation) = false by simpa using hw]
    have h3 : (t.state == TaskRunning && t.wait == WaitAttestation && merges t) = false := by
      rw [h2, Bool.false_and]
    constructor
    · unfold returnsLacking
      simp [h1, h3]
    · unfold rejoinsUnread
      simp [h1, h3]

/-- A `Settle` of `settleState`: no attestation settle, as the plan does not attest; the run of `a`'s retro place is
over, as `a` is held for its children and stands in no step, and ends first; then `a` is released and its retro
entered, its task owed, `MovedAt` the event's time; then `c` is joined again at its attempt 2, Carried. -/
theorem settle_passes_coverage :
    (settleState.tasks.map (·.id)).Nodup ∧
    HeldAtRetro (settleState.tasks.getD 0 default) ∧ (retroHoldOf settleState (settleState.tasks.getD 0 default)).2 = false ∧
    RunOver settleState none (settleState.openRuns.getD 0 default) ∧
    JoinsAgain (settleState.tasks.getD 1 default) ∧
    let out := step settleState (NewSettle 300)
    out.2.map (·.kind) = [EffectEndStep, EffectOweTask, EffectOpen, EffectJoin] ∧
    (out.2.getD 0 default).step.task = "a" ∧ (out.2.getD 0 default).step.result = ResultStopped ∧
    (out.2.getD 1 default).owe.task = "a" ∧ (out.2.getD 1 default).owe.place = 2 ∧
    (out.2.getD 3 default).join.task = "c" ∧ (out.2.getD 3 default).join.attempt = 2 ∧
    (out.2.getD 3 default).join.carried = true ∧
    (out.1.tasks.getD 0 default).state = TaskRunning ∧ out.1.movedAt = 300 ∧
    (out.1.tasks.getD 1 default).joinUnqueued = false ∧ out.1.openRuns = [] := by
  decide +kernel

/-- A `Settle` of `mergeState`: the earlier passes leave it, and the last pass judges `m`'s merge, which has nothing
left to merge and which the merger's report taken finishes. Where its branch read clear the merge finishes: `m` is
verifying, `MovedAt` the event's time, and `finish_merge` names `m`'s merge with no linked pull request. Where it did
not, `read_branch` names `m`'s merge and the tasks stay as they were. The relation can fail: `MergesFinished` refuses
the stepping left as it is where the merge finishes. -/
theorem settle_passes_merge_coverage :
    (step (mergeState true) (NewSettle 300)).2.map (·.kind) = [EffectFinishMerge] ∧
    ((step (mergeState true) (NewSettle 300)).2.getD 0 default).step.task = "m" ∧
    ((step (mergeState true) (NewSettle 300)).2.getD 0 default).merge = default ∧
    ((step (mergeState true) (NewSettle 300)).1.tasks.getD 0 default).state = TaskVerifying ∧
    (step (mergeState true) (NewSettle 300)).1.movedAt = 300 ∧
    (step (mergeState false) (NewSettle 300)).2.map (·.kind) = [EffectReadBranch] ∧
    ((step (mergeState false) (NewSettle 300)).2.getD 0 default).step.task = "m" ∧
    (step (mergeState false) (NewSettle 300)).1.tasks = (mergeState false).tasks ∧
    ¬ MergesFinished { s := mergeState true, effects := [], «at» := 300 }
      { s := mergeState true, effects := [], «at» := 300 } := by
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, fun h => ?_⟩
  have he := mergesFinished_unique h (mergesFinished_settleMergeFinishes _)
  have hs : ((settleMergeFinishes { s := mergeState true, effects := [], «at» := 300 }).s.tasks.getD 0 default).state =
      TaskVerifying := by
    decide +kernel
  rw [← he] at hs
  exact absurd hs (by decide +kernel)

/-- info: 'Workflow.settle_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_passes
/-- info: 'Workflow.settle_passes_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_passes_coverage
/-- info: 'Workflow.settle_passes_merge_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_passes_merge_coverage
/--
info: 'Workflow.SettlePasses.mergesFinished_settleMergeFinishes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms mergesFinished_settleMergeFinishes
/-- info: 'Workflow.SettlePasses.mergesFinished_unique' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mergesFinished_unique
/--
info: 'Workflow.SettlePasses.heldReleased_releaseHeldRetro' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms heldReleased_releaseHeldRetro
/-- info: 'Workflow.SettlePasses.holdRetro_told' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms holdRetro_told
/-- info: 'Workflow.SettlePasses.HeldReleased.prefix' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms HeldReleased.prefix
/-- info: 'Workflow.SettlePasses.later_same' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms later_same
/-- info: 'Workflow.SettlePasses.lingers_released' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms lingers_released
/-- info: 'Workflow.SettlePasses.later_effects' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms later_effects
/-- info: 'Workflow.step_settle_at' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_settle_at
/-- info: 'Workflow.step_settle_kind' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_settle_kind
/-- info: 'Workflow.SettlePassesAt.at_newSettle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettlePassesAt.at_newSettle
/-- info: 'Workflow.settle_passes_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_passes_step

namespace Acceptance.Settle

open SettlePasses

/-- `AttestationsSettled` holds `settle_moves`' relation. -/
theorem moves_of_settled {st A : Stepping} (h : AttestationsSettled st A) : MovesBody st A := h.2

/-- One pass of the copy's settle of the attestations (`settlePass`) meets `AttestationsSettled`. -/
theorem copy_settled (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    AttestationsSettled st (settlePass st) :=
  SettlePasses.pass_settled st hN

/--
info: 'Workflow.Acceptance.Settle.moves_of_settled' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms moves_of_settled
/--
info: 'Workflow.Acceptance.Settle.copy_settled' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms copy_settled

end Acceptance.Settle

end Workflow
