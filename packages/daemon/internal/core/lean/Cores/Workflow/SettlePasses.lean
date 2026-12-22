import Cores.Workflow.SettleAttest
import Cores.Workflow.SettleKeeps
import Cores.Workflow.SettleFixpoint
import Cores.Workflow.LackingRules

/-!
# The seven passes of a `Settle`, in the order doc.go gives them

doc.go "A Settle at time t" (lines 671-695): the attestations settle; then each open run that is over ends; then,
where the issue is in the workflow and its tree neither lingers nor waits, each task held for its children at its
retro (or at its merge on the line of the retro beside the merge) is released; then, where the tree does not linger,
each carried join is made again; then the tasks whose own head's read lacks an input return (`returnLacking`, whose
rule `LackingRules.returnLacking_spec` states); then the attesters holding the agent a held start of a returned input
waits for are rejoined, since their runs are stale; then each open run that is over ends again. `settle_passes`
states that a `Settle` is these seven passes in this order, each one from the stepping the one before it left:
`AttestationsRepeated` (the settle of the attestations: its pass, `AttestationsSettled`, what `settle_moves` states,
keeping the time, the open runs and the settings, repeated until a pass changes nothing), `RunsEnded`, `HeldReleased`,
`JoinedAgain`, the return pass (the copy's `returnLacking`, applied as a function), `AgentsReleased` and `RunsEnded`;
the six relations name six steppings. A release enters the task's place as a move enters it (`Entry` of Proofs.lean),
and a hold that still holds the task is told as a move tells it.

<<<<<<< HEAD
The settle repeats its pass, so the first pass is `AttestationsRepeated`, the chain of `AttestationsSettled` passes.

`AgentsReleased` states the release of the attesters whole: every test it makes reads the stepping the pass begins
with; each task it releases is rejoined (`LackingRules.RejoinedBy`) and every other task stays; and its output is the
chain of those rejoins in the order the pass makes them, each exact (`SettleAttest.rejoinedFrom`).
`agentsReleased_release` proves the copy's `releaseBlockingAttesters` meets it, and `AgentsReleased.unique` that it
fixes the pass's output.
||||||| 78952305fa53
The settle repeats its pass, so the first pass is `AttestationsRepeated`, the chain of `AttestationsSettled` passes.
=======
The settle repeats its pass, so the attestations settle is `AttestationsRepeated`, the chain of `AttestationsSettled`
passes, from the stepping the release of the waits for a verifying leaves (`VerifyingReleased`).
>>>>>>> origin/main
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

/-! ## The release pass fixes its output -/

/-- Two steppings of one state, one list of effects and one time are one. -/
theorem stepping_eq_of_fields {Y Z : Stepping} (h1 : Y.s = Z.s) (h2 : Y.effects = Z.effects)
    (h3 : Y.«at» = Z.«at») : Y = Z := by
  cases Y; cases Z
  simp only at h1 h2 h3
  subst h1 h2 h3
  rfl

/-- A release states its output whole: two outputs of one task's release are one. -/
theorem ReleaseOne.unique {k : Nat} {X Y1 Y2 : Stepping} (h1 : ReleaseOne k X Y1) (h2 : ReleaseOne k X Y2) :
    Y1 = Y2 := by
  by_cases hh : HeldAtRetro (X.s.tasks.getD k default)
  · cases hr : (retroHoldOf X.s (X.s.tasks.getD k default)).2
    · obtain ⟨ha1, -, he1⟩ := h1.2.2 hh hr
      obtain ⟨ha2, -, he2⟩ := h2.2.2 hh hr
      obtain ⟨hs, he⟩ := SettleAttest.entry_unique he1 he2
      exact stepping_eq_of_fields hs he (ha1.trans ha2.symm)
    · obtain ⟨ha1, hs1, he1⟩ := h1.2.1 hh hr
      obtain ⟨ha2, hs2, he2⟩ := h2.2.1 hh hr
      exact stepping_eq_of_fields (hs1.trans hs2.symm) (he1.trans he2.symm) (ha1.trans ha2.symm)
  · exact (h1.1 hh).trans (h2.1 hh).symm

/-- The release pass fixes its output: two outputs of one stepping are one. -/
theorem HeldReleased.unique {B C1 C2 : Stepping} (h1 : HeldReleased B C1) (h2 : HeldReleased B C2) : C1 = C2 := by
  by_cases hs : B.s.outOfWorkflow = true ∨ B.s.lingers = true ∨ B.s.treeWaits = true
  · exact (h1.2.1 hs).trans (h2.2.1 hs).symm
  · simp only [not_or, Bool.not_eq_true] at hs
    obtain ⟨X, hx0, hxn, hX⟩ := h1.2.2 hs.1 hs.2.1 hs.2.2
    obtain ⟨Z, hz0, hzn, hZ⟩ := h2.2.2 hs.1 hs.2.1 hs.2.2
    have key : ∀ k, k ≤ B.s.tasks.length → X k = Z k := by
      intro k
      induction k with
      | zero => intro _; rw [hx0, hz0]
      | succ k ih =>
        intro hk
        have hk' := ih (by omega)
        have hz := hZ k (by omega)
        rw [← hk'] at hz
        exact (hX k (by omega)).unique hz
    rw [← hxn, ← hzn]
    exact key _ (Nat.le_refl _)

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

/-! ## The release of the attesters holding an agent a returned input waits for

Go's `releaseBlockingAttesters` (`settle.go`), the sixth pass, read from the stepping `D` it begins with. Each test
below reads `D`: the pass rejoins a task only where, in `D`, a held start passes the release's test
(`WaiterReleases`) and the task is an attester of that start's task holding that start's agent (`BlockingAttester`).
The copy reads the stepping its loops leave; `agentsReleased_release` shows the two readings agree, because a rejoin
writes no field those tests read but the rejoined task, which then waits for its join and so passes neither test. -/

/-- The task the held start `w` is for in `s`: the task of the start's task id, as the release finds it
(`taskIndex`). -/
def waiterTask (s : State) (w : AgentWaiter) : Task := s.tasks.getD (taskIndex s.tasks w.task).1 default

/-- Go's test, in `releaseBlockingAttesters`, of the held start `w` read in `s`: a start the core holds waiting for its
agent (`episode` not 0), of the issue's generation, held by none of the issue's children, a valid wait
(`invalidAgentWait` gives no withdrawal), whose task is found, stands at a step of its line, runs, is held by none of
the issue's children and stands at its last implementation step. -/
def WaiterReleases (s : State) (w : AgentWaiter) : Prop :=
  w.episode ≠ 0 ∧ w.generation = s.generation ∧ w.childrenHeld = false ∧ invalidAgentWait s w = "" ∧
    (taskIndex s.tasks w.task).2 = true ∧ (stepAt (waiterTask s w) (waiterTask s w).«at»).2 = true ∧
    (waiterTask s w).state = TaskRunning ∧ (waiterTask s w).agentHeldByChildren = false ∧
    (waiterTask s w).«at» = lastImplementation (waiterTask s w)

/-- The agent the held start `w` runs under in `s`: `startIdentity` at its task's step, with the start's claim, as
`agentWaitReady` reads it. -/
def waiterIdentity (s : State) (w : AgentWaiter) : AgentIdentity :=
  startIdentity s (waiterTask s w) (stepAt (waiterTask s w) (waiterTask s w).«at»).1 w.claim

/-- Go's test, in `rejoinBlockingAttesters`, of the task `t` read in `s`, for the task `input` and the agent
`identity`: `t` stands at a step of its line, is another task than `input`, runs waiting for nothing, is held by none
of the issue's children, implements nothing, its step there is no owner's and no merge and attests `input`
(`attestedInputs`), its agent there (`startIdentity` with its claim, `claimOf`) matches `identity` (`agentsMatch`),
and `s.openRuns` holds a run of the issue's generation of `t` at its place and its step's role. Whether `t`'s own work
is on main is not read: a task that implements nothing rejoins without replaying work already on main. -/
def BlockingAttester (s : State) (input : String) (identity : AgentIdentity) (t : Task) : Prop :=
  (stepAt t t.«at»).2 = true ∧ t.id ≠ input ∧ t.state = TaskRunning ∧ t.wait = "" ∧
    t.agentHeldByChildren = false ∧ implements t = false ∧ (stepAt t t.«at»).1.owner = false ∧
    (stepAt t t.«at»).1.phase ≠ Merging ∧ (attestedInputs s t t.«at»).contains input = true ∧
    agentsMatch identity (startIdentity s t (stepAt t t.«at»).1 (claimOf s t t.«at»)) = true ∧
    (s.openRuns.any fun r => r.generation == s.generation && r.task == t.id && r.place == t.«at» &&
      r.role == (stepAt t t.«at»).1.role) = true

/-- The `k`-th held start of `s` (in `s.agentWaiters`) passes the release's test, and the task at index `j` of `s` is
an attester of that start's task holding that start's agent; both read in `s`. -/
def ReleasesAt (s : State) (k j : Nat) : Prop :=
  WaiterReleases s (s.agentWaiters.getD k default) ∧
    BlockingAttester s (waiterTask s (s.agentWaiters.getD k default)).id
      (waiterIdentity s (s.agentWaiters.getD k default)) (s.tasks.getD j default)

/-- The `k`-th held start of `s` releases the task at index `j`, and no held start before it does: the release
rejoins that task while it reads the `k`-th start. -/
def FirstReleaseAt (s : State) (k j : Nat) : Prop := ReleasesAt s k j ∧ ∀ i < k, ¬ ReleasesAt s i j

/-- Some held start of `s` releases the task at index `j`. -/
def ReleasedAttester (s : State) (j : Nat) : Prop := ∃ k < s.agentWaiters.length, ReleasesAt s k j

/-- The rejoin of the task at index `j` of `X`, giving `Y` (`rejoinAttester`, doc.go lines 654-656, stated as
`SettleAttest.rejoinedFrom`). Where the task's first attesting place is a step of its line: each task owed for it is
mooted as entry superseded, in `owed`'s order, numbered after `X`'s last effect, and withdrawn; the task stands at that
place, running, waiting for its join, its Pass and JoinAttempt raised (`SettleAttest.Rejoined`); each row of that
step's role there keeps of its report the completion's time and verdict alone (`rejoinedRow`), and at a reviewer's
step no linked pull request keeps a decision; its join is asked at that place, from where it stood, numbered after the
moots; nothing else changes. Where that place is no step of its line, `Y` is `X`. -/
def AttesterRejoined (j : Nat) (X Y : Stepping) : Prop :=
  ((stepAt (X.s.tasks.getD j default) (firstAttesting (X.s.tasks.getD j default))).2 = true →
    Y = SettleAttest.rejoinedFrom X j) ∧
  ((stepAt (X.s.tasks.getD j default) (firstAttesting (X.s.tasks.getD j default))).2 = false → Y = X)

/-- The release's read of the task at index `j` while it reads the `k`-th held start of `s`: the task is rejoined
(`AttesterRejoined`) where that start is the first that releases it (`FirstReleaseAt`); otherwise nothing changes, so a
task an earlier start released is not rejoined again. -/
def AttesterStep (s : State) (k j : Nat) (X Y : Stepping) : Prop :=
  (FirstReleaseAt s k j → AttesterRejoined j X Y) ∧ (¬ FirstReleaseAt s k j → Y = X)

/-- `B` is `A` after the steps `R 0`, ..., `R (n - 1)` in turn, each from the stepping the one before it left. -/
def PassChain (R : Nat → Stepping → Stepping → Prop) (A : Stepping) (n : Nat) (B : Stepping) : Prop :=
  ∃ X : Nat → Stepping, X 0 = A ∧ X n = B ∧ ∀ i < n, R i (X i) (X (i + 1))

/-- The release's read of the `k`-th held start of `s`: each task of `s`, in index order (`AttesterStep`). -/
def WaiterPass (s : State) (k : Nat) (Y Z : Stepping) : Prop := PassChain (AttesterStep s k) Y s.tasks.length Z

/-- The release pass from `D`: each held start of `D`, in `D.s.agentWaiters`' order (`WaiterPass`), every test read
in `D`. -/
def ReleaseChain (D E : Stepping) : Prop := PassChain (WaiterPass D.s) D D.s.agentWaiters.length E

/-- The fields of a state the release does not write: all but its tasks, owed tasks, rows, linked pull requests and
last effect id. -/
def releaseFrame (s : State) : State :=
  { s with tasks := [], owed := [], rows := [], linked := [], lastEffect := 0 }

/-- Go's `releaseBlockingAttesters` (`settle.go`), from the stepping `D` to `E`. On a plan that does not
attest, or a tree that lingers, nothing. Else the event's time is kept, and every field of the state but its tasks,
owed tasks, rows, linked pull requests and last effect id (`releaseFrame`: the open runs, the generation, the settings,
the held starts and the running agents among them); there are as many tasks; each task some held start of `D` releases
(`ReleasedAttester`: the start passes `WaiterReleases` and the task is a `BlockingAttester` of the start's task under
the start's agent, both read in `D`) is rejoined (`LackingRules.RejoinedBy`: where its first attesting place is a step
of its line, back there, running, waiting for its join, its Pass and JoinAttempt raised), and every other task is as
it was; and `E` is the chain of those rejoins in the order the pass makes them (`ReleaseChain`: the held starts in
order, the tasks in index order, each task at the first start that releases it), each rejoin whole
(`AttesterRejoined`: its owed tasks mooted and withdrawn, its step's round cleared, its join asked). -/
def AgentsReleased (D E : Stepping) : Prop :=
  ((D.s.attests = false ∨ D.s.lingers = true) → E = D) ∧
  (D.s.attests = true → D.s.lingers = false →
    E.«at» = D.«at» ∧ releaseFrame E.s = releaseFrame D.s ∧ E.s.tasks.length = D.s.tasks.length ∧
    (∀ j < D.s.tasks.length,
      (ReleasedAttester D.s j →
        LackingRules.RejoinedBy (D.s.tasks.getD j default) (E.s.tasks.getD j default)) ∧
      (¬ ReleasedAttester D.s j → E.s.tasks.getD j default = D.s.tasks.getD j default)) ∧
    ReleaseChain D E)

/-! ### The relation fixes the pass's output -/

theorem PassChain.refl {R : Nat → Stepping → Stepping → Prop} (A : Stepping) : PassChain R A 0 A :=
  ⟨fun _ => A, rfl, rfl, fun _ h => absurd h (Nat.not_lt_zero _)⟩

theorem PassChain.extend {R : Nat → Stepping → Stepping → Prop} {A b b' : Stepping} {k : Nat}
    (h : PassChain R A k b) (hR : R k b b') : PassChain R A (k + 1) b' := by
  obtain ⟨X, h0, hk, hX⟩ := h
  refine ⟨fun j => if j ≤ k then X j else b', by simp [h0], by simp only [show ¬ k + 1 ≤ k by omega, ↓reduceIte],
    fun j hj => ?_⟩
  by_cases hjk : j < k
  · simp only [Nat.le_of_lt hjk, ↓reduceIte, show j + 1 ≤ k by omega]
    exact hX j hjk
  · have hj' : j = k := by omega
    subst hj'
    simp only [Nat.le_refl, ↓reduceIte, show ¬ j + 1 ≤ j by omega]
    rw [hk]
    exact hR

/-- A chain of steps each of which fixes its output fixes its output. -/
theorem PassChain.unique {R : Nat → Stepping → Stepping → Prop}
    (hR : ∀ i X Y1 Y2, R i X Y1 → R i X Y2 → Y1 = Y2) {A B1 B2 : Stepping} {n : Nat}
    (h1 : PassChain R A n B1) (h2 : PassChain R A n B2) : B1 = B2 := by
  obtain ⟨X, hx0, hxn, hX⟩ := h1
  obtain ⟨Z, hz0, hzn, hZ⟩ := h2
  have key : ∀ k, k ≤ n → X k = Z k := by
    intro k
    induction k with
    | zero => intro _; rw [hx0, hz0]
    | succ k ih =>
      intro hk
      have hk' := ih (by omega)
      have hz := hZ k (by omega)
      rw [← hk'] at hz
      exact hR k _ _ _ (hX k (by omega)) hz
  rw [← hxn, ← hzn]
  exact key n (Nat.le_refl n)

theorem attesterStep_unique (s : State) (k : Nat) :
    ∀ j X Y1 Y2, AttesterStep s k j X Y1 → AttesterStep s k j X Y2 → Y1 = Y2 := by
  intro j X Y1 Y2 h1 h2
  rcases Classical.em (FirstReleaseAt s k j) with hF | hF
  · by_cases hok : (stepAt (X.s.tasks.getD j default) (firstAttesting (X.s.tasks.getD j default))).2 = true
    · exact ((h1.1 hF).1 hok).trans ((h2.1 hF).1 hok).symm
    · have hok' := Bool.eq_false_iff.mpr hok
      exact ((h1.1 hF).2 hok').trans ((h2.1 hF).2 hok').symm
  · exact (h1.2 hF).trans (h2.2 hF).symm

theorem waiterPass_unique (s : State) : ∀ k X Y1 Y2, WaiterPass s k X Y1 → WaiterPass s k X Y2 → Y1 = Y2 :=
  fun k _ _ _ h1 h2 => PassChain.unique (attesterStep_unique s k) h1 h2

theorem attests_of_not {D : Stepping} (hc : ¬ (D.s.attests = false ∨ D.s.lingers = true)) :
    D.s.attests = true ∧ D.s.lingers = false := by
  constructor
  · cases hx : D.s.attests
    · exact absurd (Or.inl hx) hc
    · rfl
  · cases hx : D.s.lingers
    · rfl
    · exact absurd (Or.inr hx) hc

/-- The release relation fixes its output: two outputs of one stepping are one. -/
theorem AgentsReleased.unique {D E1 E2 : Stepping} (h1 : AgentsReleased D E1) (h2 : AgentsReleased D E2) :
    E1 = E2 := by
  by_cases hc : D.s.attests = false ∨ D.s.lingers = true
  · exact (h1.1 hc).trans (h2.1 hc).symm
  · obtain ⟨ha, hl⟩ := attests_of_not hc
    exact PassChain.unique (waiterPass_unique D.s) (h1.2 ha hl).2.2.2.2 (h2.2 ha hl).2.2.2.2

/-- On a plan that does not attest, the release changes nothing. -/
theorem AgentsReleased.eq_of_not_attests {D E : Stepping} (h : AgentsReleased D E) (ha : D.s.attests = false) :
    E = D :=
  h.1 (Or.inl ha)

/-- On a tree that lingers, the release changes nothing. -/
theorem AgentsReleased.eq_of_lingers {D E : Stepping} (h : AgentsReleased D E) (hl : D.s.lingers = true) : E = D :=
  h.1 (Or.inr hl)

/-- Where no held start releases a task, the chain is the stepping it begins with. -/
theorem releaseChain_none {D : Stepping} (hn : ∀ k j, ¬ ReleasesAt D.s k j) : ReleaseChain D D :=
  ⟨fun _ => D, rfl, rfl, fun k _ =>
    ⟨fun _ => D, rfl, rfl, fun j _ => ⟨fun hF => absurd hF.1 (hn k j), fun _ => rfl⟩⟩⟩

/-- Where no held start releases a task, the release changes nothing. -/
theorem AgentsReleased.eq_of_none {D E : Stepping} (h : AgentsReleased D E) (hn : ∀ k j, ¬ ReleasesAt D.s k j) :
    E = D := by
  by_cases hc : D.s.attests = false ∨ D.s.lingers = true
  · exact h.1 hc
  · obtain ⟨ha, hl⟩ := attests_of_not hc
    exact PassChain.unique (waiterPass_unique D.s) (h.2 ha hl).2.2.2.2 (releaseChain_none hn)

/-- Where `OpenRuns` holds no run, no task holds an agent in an open run, and the release changes nothing. -/
theorem AgentsReleased.eq_of_noOpenRuns {D E : Stepping} (h : AgentsReleased D E) (hr : D.s.openRuns = []) :
    E = D :=
  h.eq_of_none fun _ _ hR => by
    obtain ⟨-, -, -, -, -, -, -, -, -, -, -, h11⟩ := hR
    rw [hr] at h11
    simp at h11

/-- Where the core holds no start waiting for its agent, the release changes nothing. -/
theorem AgentsReleased.eq_of_noWaiters {D E : Stepping} (h : AgentsReleased D E) (hw : D.s.agentWaiters = []) :
    E = D := by
  by_cases hc : D.s.attests = false ∨ D.s.lingers = true
  · exact h.1 hc
  · obtain ⟨ha, hl⟩ := attests_of_not hc
    obtain ⟨X, h0, hn, -⟩ := (h.2 ha hl).2.2.2.2
    rw [hw] at hn
    exact hn.symm.trans h0

theorem releaseFrame_eq {a b : State} (h : releaseFrame a = releaseFrame b) :
    a.generation = b.generation ∧ a.attests = b.attests ∧ a.lingers = b.lingers ∧
      a.ownArchitect = b.ownArchitect ∧ a.runningAgentsKnown = b.runningAgentsKnown ∧
      a.runningAgents = b.runningAgents ∧ a.openRuns = b.openRuns ∧ a.agentWaiters = b.agentWaiters ∧
      a.mergeCannotLand = b.mergeCannotLand ∧ a.outOfWorkflow = b.outOfWorkflow ∧ a.treeWaits = b.treeWaits := by
  have h1 := congrArg State.generation h
  have h2 := congrArg State.attests h
  have h3 := congrArg State.lingers h
  have h4 := congrArg State.ownArchitect h
  have h5 := congrArg State.runningAgentsKnown h
  have h6 := congrArg State.runningAgents h
  have h7 := congrArg State.openRuns h
  have h8 := congrArg State.agentWaiters h
  have h9 := congrArg State.mergeCannotLand h
  have h10 := congrArg State.outOfWorkflow h
  have h11 := congrArg State.treeWaits h
  exact ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, h11⟩

/-- The release keeps what `SettleKeeps.Kept` names. -/
theorem AgentsReleased.kept {D E : Stepping} (h : AgentsReleased D E) : SettleKeeps.Kept D E := by
  by_cases hc : D.s.attests = false ∨ D.s.lingers = true
  · rw [h.1 hc]
    exact SettleKeeps.Kept.refl D
  · obtain ⟨ha, hl⟩ := attests_of_not hc
    obtain ⟨hat, hfr, -⟩ := h.2 ha hl
    obtain ⟨hg, -, hli, -, -, -, hor, -, hm, hoo, htw⟩ := releaseFrame_eq hfr
    exact ⟨hat, hor, hg, hli, hm, hoo, htw⟩

/-! ### The copy's loops, in its own words -/

/-- The body of `rejoinBlockingAttesters`' loop, in the copy's own words, for the task at index `ti`. -/
def attesterBody (input : String) (identity : AgentIdentity) (ti : Nat) (st : Stepping) :
    Id (ForInStep Stepping) := do
  let t := st.s.tasks.getD ti default
  let (step, ok) := stepAt t t.«at»
  if !ok || t.id == input || t.state != TaskRunning || t.wait != "" || t.agentHeldByChildren || implements t ||
      step.owner || step.phase == Merging || !(attestedInputs st.s t t.«at»).contains input ||
      !agentsMatch identity (startIdentity st.s t step (claimOf st.s t t.«at»)) ||
      !(st.s.openRuns.any fun r => r.generation == st.s.generation && r.task == t.id && r.place == t.«at» &&
        r.role == step.role) then
    return .yield st
  return .yield (rejoinAttester st ti)

/-- The body of `releaseBlockingAttesters`' loop, in the copy's own words, for the held start `w`. -/
def releaseBody (w : AgentWaiter) (st : Stepping) : Id (ForInStep Stepping) := do
  if w.episode == 0 || w.generation != st.s.generation || w.childrenHeld || invalidAgentWait st.s w != "" then
    return .yield st
  let (ui, ok) := taskIndex st.s.tasks w.task
  if !ok then
    return .yield st
  let input := st.s.tasks.getD ui default
  let (step, ok) := stepAt input input.«at»
  if !ok || input.state != TaskRunning || input.agentHeldByChildren || input.«at» != lastImplementation input then
    return .yield st
  return .yield (rejoinBlockingAttesters st input.id (startIdentity st.s input step w.claim))

theorem rejoinBlockingAttesters_eq (st : Stepping) (input : String) (identity : AgentIdentity) :
    rejoinBlockingAttesters st input identity =
      Id.run (forIn [0:st.s.tasks.length] st (attesterBody input identity)) := by
  unfold rejoinBlockingAttesters
  rfl

theorem releaseBlockingAttesters_eq (st : Stepping) :
    releaseBlockingAttesters st = if (!st.s.attests || st.s.lingers) = true then st
      else Id.run (forIn st.s.agentWaiters st releaseBody) := by
  unfold releaseBlockingAttesters
  rfl

/-- A loop over `[0:n]` that never leaves early, read at each index. -/
theorem forIn_range_pos {β : Type} (n : Nat) (init : β) (f : Nat → β → Id (ForInStep β))
    (P : Nat → β → Prop) (h0 : P 0 init)
    (hs : ∀ k b, k < n → P k b → ∃ b', f k b = ForInStep.yield b' ∧ P (k + 1) b') :
    P n (Id.run (forIn [0:n] init f)) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  have hsize : [0:n].size = n := by simp [Std.Legacy.Range.size]
  rw [hsize]
  exact SettleKeeps.forIn_range_induct n init f P h0 hs

theorem rel_beq_false {α : Type} [BEq α] [LawfulBEq α] {a b : α} (h : a ≠ b) : (a == b) = false :=
  Bool.eq_false_iff.mpr fun h' => h (beq_iff_eq.mp h')

theorem rel_bne_false {α : Type} [BEq α] [LawfulBEq α] {a b : α} (h : a = b) : (a != b) = false :=
  Bool.eq_false_iff.mpr fun h' => (bne_iff_ne.mp h') h

theorem rel_beq_true {α : Type} [BEq α] [LawfulBEq α] {a b : α} (h : a = b) : (a == b) = true :=
  beq_iff_eq.mpr h

theorem rel_bne_true {α : Type} [BEq α] [LawfulBEq α] {a b : α} (h : a ≠ b) : (a != b) = true :=
  bne_iff_ne.mpr h

/-- A held start that passes the release's test in the stepping the loop holds has its attesters rejoined. -/
theorem releaseBody_go {b : Stepping} {w : AgentWaiter} (h : WaiterReleases b.s w) :
    releaseBody w b =
      ForInStep.yield (rejoinBlockingAttesters b (waiterTask b.s w).id (waiterIdentity b.s w)) := by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9⟩ := h
  have b1 : (w.episode == 0) = false := rel_beq_false h1
  have b2 : (w.generation != b.s.generation) = false := rel_bne_false h2
  have b4 : (invalidAgentWait b.s w != "") = false := rel_bne_false h4
  unfold waiterIdentity
  unfold waiterTask at h6 h7 h8 h9 ⊢
  unfold releaseBody
  dsimp only [Id.run, pure, bind]
  split
  · next hc =>
    simp only [b1, b2, h3, b4, Bool.or_false] at hc
    all_goals exact absurd hc (by decide)
  · generalize taskIndex b.s.tasks w.task = q at h5 h6 h7 h8 h9 ⊢
    obtain ⟨ui, ok⟩ := q
    dsimp only at h5 h6 h7 h8 h9 ⊢
    split
    · next hc =>
      rw [h5] at hc
      exact absurd hc (by decide)
    · generalize stepAt (b.s.tasks.getD ui default) (b.s.tasks.getD ui default).«at» = p at h6 ⊢
      obtain ⟨step, ok'⟩ := p
      dsimp only at h6 ⊢
      have b7 : ((b.s.tasks.getD ui default).state != TaskRunning) = false := rel_bne_false h7
      have b9 : ((b.s.tasks.getD ui default).«at» != lastImplementation (b.s.tasks.getD ui default)) = false :=
        rel_bne_false h9
      split
      · next hc =>
        simp only [h6, b7, h8, b9, Bool.not_true, Bool.or_false] at hc
        all_goals exact absurd hc (by decide)
      · rfl

/-- A held start that fails the release's test in the stepping the loop holds changes nothing. -/
theorem releaseBody_skip {b : Stepping} {w : AgentWaiter} (h : ¬ WaiterReleases b.s w) :
    releaseBody w b = ForInStep.yield b := by
  unfold releaseBody
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  · next hc1 =>
    generalize hq : taskIndex b.s.tasks w.task = q
    obtain ⟨ui, ok⟩ := q
    dsimp only
    split
    · rfl
    · next hc2 =>
      generalize hp : stepAt (b.s.tasks.getD ui default) (b.s.tasks.getD ui default).«at» = p
      obtain ⟨step, ok'⟩ := p
      dsimp only
      split
      · rfl
      · next hc3 =>
        exfalso
        apply h
        have hX : waiterTask b.s w = b.s.tasks.getD ui default := by
          unfold waiterTask
          rw [hq]
        refine ⟨fun he => hc1 (by simp only [rel_beq_true he, Bool.true_or, Bool.or_true]),
          Classical.byContradiction fun hne => hc1 (by simp only [rel_bne_true hne, Bool.true_or, Bool.or_true]),
          Bool.eq_false_iff.mpr fun hx => hc1 (by simp only [hx, Bool.true_or, Bool.or_true]),
          Classical.byContradiction fun hne => hc1 (by simp only [rel_bne_true hne, Bool.true_or, Bool.or_true]),
          ?_, ?_, ?_, ?_, ?_⟩
        · rw [hq]
          show ok = true
          exact Classical.byContradiction fun hne =>
            hc2 (by simp only [Bool.eq_false_iff.mpr hne, Bool.not_false])
        · rw [hX, hp]
          show ok' = true
          exact Classical.byContradiction fun hne =>
            hc3 (by simp only [Bool.eq_false_iff.mpr hne, Bool.not_false, Bool.true_or])
        · rw [hX]
          exact Classical.byContradiction fun hne =>
            hc3 (by simp only [rel_bne_true hne, Bool.true_or, Bool.or_true])
        · rw [hX]
          exact Bool.eq_false_iff.mpr fun hx => hc3 (by simp only [hx, Bool.true_or, Bool.or_true])
        · rw [hX]
          exact Classical.byContradiction fun hne => hc3 (by simp only [rel_bne_true hne, Bool.or_true])

/-- An attester that passes the test in the stepping the loop holds is rejoined. -/
theorem attesterBody_go {input : String} {identity : AgentIdentity} {j : Nat} {c : Stepping}
    (h : BlockingAttester c.s input identity (c.s.tasks.getD j default)) :
    attesterBody input identity j c = ForInStep.yield (rejoinAttester c j) := by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, h11⟩ := h
  unfold attesterBody
  dsimp only [Id.run, pure, bind]
  generalize c.s.tasks.getD j default = T at h1 h2 h3 h4 h5 h6 h7 h8 h9 h10 h11 ⊢
  generalize stepAt T T.«at» = p at h1 h7 h8 h10 h11 ⊢
  obtain ⟨step, ok⟩ := p
  dsimp only at h1 h7 h8 h10 h11 ⊢
  have b2 : (T.id == input) = false := rel_beq_false h2
  have b3 : (T.state != TaskRunning) = false := rel_bne_false h3
  have b4 : (T.wait != "") = false := rel_bne_false h4
  have b8 : (step.phase == Merging) = false := rel_beq_false h8
  split
  · next hc =>
    simp only [h1, b2, b3, b4, h5, h6, h7, b8, h9, h10, h11, Bool.not_true, Bool.or_false] at hc
    all_goals exact absurd hc (by decide)
  · rfl

/-- A task that fails the test in the stepping the loop holds is left. -/
theorem attesterBody_skip {input : String} {identity : AgentIdentity} {j : Nat} {c : Stepping}
    (h : ¬ BlockingAttester c.s input identity (c.s.tasks.getD j default)) :
    attesterBody input identity j c = ForInStep.yield c := by
  unfold attesterBody
  dsimp only [Id.run, pure, bind]
  generalize c.s.tasks.getD j default = T at h ⊢
  generalize hp : stepAt T T.«at» = p
  obtain ⟨step, ok⟩ := p
  dsimp only
  split
  · rfl
  · next hc =>
    exfalso
    apply h
    unfold BlockingAttester
    rw [hp]
    dsimp only
    refine ⟨?_, fun he => hc (by simp only [rel_beq_true he, Bool.true_or, Bool.or_true]),
      Classical.byContradiction fun hne => hc (by simp only [rel_bne_true hne, Bool.true_or, Bool.or_true]),
      Classical.byContradiction fun hne => hc (by simp only [rel_bne_true hne, Bool.true_or, Bool.or_true]),
      Bool.eq_false_iff.mpr fun hx => hc (by simp only [hx, Bool.true_or, Bool.or_true]),
      Bool.eq_false_iff.mpr fun hx => hc (by simp only [hx, Bool.true_or, Bool.or_true]),
      Bool.eq_false_iff.mpr fun hx => hc (by simp only [hx, Bool.true_or, Bool.or_true]),
      fun he => hc (by simp only [rel_beq_true he, Bool.true_or, Bool.or_true]), ?_, ?_, ?_⟩
    · exact Classical.byContradiction fun hne =>
        hc (by simp only [Bool.eq_false_iff.mpr hne, Bool.not_false, Bool.true_or])
    · exact Classical.byContradiction fun hne =>
        hc (by simp only [Bool.eq_false_iff.mpr hne, Bool.not_false, Bool.true_or, Bool.or_true])
    · exact Classical.byContradiction fun hne =>
        hc (by simp only [Bool.eq_false_iff.mpr hne, Bool.not_false, Bool.true_or, Bool.or_true])
    · exact Classical.byContradiction fun hne =>
        hc (by simp only [Bool.eq_false_iff.mpr hne, Bool.not_false, Bool.true_or, Bool.or_true])

/-! ### What the tests read -/

/-- A held start `invalidAgentWait` keeps names a task waiting for its agent. -/
theorem invalidAgentWait_waits {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    (s.tasks.getD (taskIndex s.tasks w.task).1 default).wait = WaitAgent := by
  unfold invalidAgentWait at h
  simp only [Id.run] at h
  split at h
  · exact absurd h (by decide)
  split at h
  · exact absurd h (by decide)
  split at h
  · exact absurd h (by decide)
  · next hw =>
    simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hw
    exact hw.1

/-- The release's test of a held start reads, of the state, its generation, the owner's architect, the tasks' ids, the
task of the start's id and the running agents. -/
theorem waiterReleases_congr {s s' : State} (hg : s'.generation = s.generation)
    (ho : s'.ownArchitect = s.ownArchitect) (hids : s'.tasks.map (·.id) = s.tasks.map (·.id))
    (hk : s'.runningAgentsKnown = s.runningAgentsKnown) (hr : s'.runningAgents = s.runningAgents) (w : AgentWaiter)
    (ht : waiterTask s' w = waiterTask s w) :
    (WaiterReleases s' w ↔ WaiterReleases s w) ∧ waiterIdentity s' w = waiterIdentity s w := by
  have hi : taskIndex s'.tasks w.task = taskIndex s.tasks w.task := SettleAttest.taskIndex_ids hids w.task
  have hw : invalidAgentWait s' w = invalidAgentWait s w := by
    have ht' : s'.tasks.getD (taskIndex s.tasks w.task).1 default =
        s.tasks.getD (taskIndex s.tasks w.task).1 default := by
      have h := ht
      unfold waiterTask at h
      rw [hi] at h
      exact h
    unfold invalidAgentWait claimOf
    rw [hi, hg, ho]
    generalize taskIndex s.tasks w.task = p at ht' ⊢
    obtain ⟨ti, ok⟩ := p
    dsimp only at ht' ⊢
    rw [ht']
  refine ⟨?_, ?_⟩
  · unfold WaiterReleases
    rw [hg, hw, hi, ht]
  · unfold waiterIdentity
    rw [ht]
    unfold startIdentity
    rw [hk, hr]

/-- The test of an attester reads, of the state, whether the plan attests, the tasks' ids, needs, lines and heads, the
running agents, the owner's architect, the open runs and the generation. -/
theorem blockingAttester_congr {s s' : State} (ha : s'.attests = s.attests)
    (hv : s'.tasks.map SettleAttest.view = s.tasks.map SettleAttest.view)
    (hk : s'.runningAgentsKnown = s.runningAgentsKnown) (hr : s'.runningAgents = s.runningAgents)
    (ho : s'.ownArchitect = s.ownArchitect) (hor : s'.openRuns = s.openRuns) (hg : s'.generation = s.generation)
    (input : String) (identity : AgentIdentity) (t : Task) :
    BlockingAttester s' input identity t ↔ BlockingAttester s input identity t := by
  have h1 : attestedInputs s' t t.«at» = attestedInputs s t t.«at» := by
    unfold attestedInputs
    rw [ha, SettleAttest.implementationInputs_view hv t]
  have h2 : ∀ (step : LineStep) (claim : String), startIdentity s' t step claim = startIdentity s t step claim := by
    intro step claim
    unfold startIdentity
    rw [hk, hr]
  have h3 : claimOf s' t t.«at» = claimOf s t t.«at» := by
    unfold claimOf
    rw [ho]
  unfold BlockingAttester
  rw [h1, h2, h3, hor, hg]

/-- A rejoined task that ran keeps the fields the join readers read. -/
theorem view_rejoined {T : Task} (hs : T.state = TaskRunning) :
    SettleAttest.view (SettleAttest.Rejoined T) = SettleAttest.view T := by
  simp [SettleAttest.view, SettleAttest.Rejoined, stepsPassed, hs]

/-- A write of task `i` that keeps its view keeps the tasks' views. -/
theorem view_set_keeps {l : List Task} {i : Nat} {x : Task}
    (h : SettleAttest.view x = SettleAttest.view (l.getD i default)) :
    (l.set i x).map SettleAttest.view = l.map SettleAttest.view := by
  rw [List.map_set]
  conv => rhs; rw [← SettleFrame.set_getD_self l i, List.map_set]
  rw [h]

/-- A rejoin of a running task that implements nothing keeps the time, every field `releaseFrame` keeps and the tasks'
views. -/
theorem rejoin_kept (c : Stepping) (j : Nat) (hi : implements (c.s.tasks.getD j default) = false)
    (hs : (c.s.tasks.getD j default).state = TaskRunning) :
    (rejoinAttester c j).«at» = c.«at» ∧ releaseFrame (rejoinAttester c j).s = releaseFrame c.s ∧
      (rejoinAttester c j).s.tasks.map SettleAttest.view = c.s.tasks.map SettleAttest.view := by
  by_cases hok : (stepAt (c.s.tasks.getD j default) (firstAttesting (c.s.tasks.getD j default))).2 = true
  · rw [SettleAttest.rejoin_full c j hi hok]
    refine ⟨rfl, rfl, ?_⟩
    show (c.s.tasks.set j (SettleAttest.Rejoined (c.s.tasks.getD j default))).map SettleAttest.view =
      c.s.tasks.map SettleAttest.view
    exact view_set_keeps (view_rejoined hs)
  · rw [SettleAttest.rejoin_noop c j (Bool.eq_false_iff.mpr hok)]
    exact ⟨rfl, rfl, rfl⟩

theorem attesterRejoined_rejoin (c : Stepping) (j : Nat) (hi : implements (c.s.tasks.getD j default) = false) :
    AttesterRejoined j c (rejoinAttester c j) :=
  ⟨fun hok => SettleAttest.rejoin_full c j hi hok, fun hok => SettleAttest.rejoin_noop c j hok⟩

/-! ### The loops' invariant -/

/-- The tasks the release has rejoined when it reads the `k`-th held start of `s` at the task of index `j`: those an
earlier start releases, and those the `k`-th releases at an index before `j`. -/
def ReleasedBefore (s : State) (k j i : Nat) : Prop :=
  (∃ k' < k, ReleasesAt s k' i) ∨ (ReleasesAt s k i ∧ i < j)

theorem before_zero (s : State) (i : Nat) : ¬ ReleasedBefore s 0 0 i := by
  unfold ReleasedBefore
  rintro (⟨k', hk', -⟩ | ⟨-, h⟩)
  · exact Nat.not_lt_zero _ hk'
  · exact Nat.not_lt_zero _ h

theorem not_before_self_of_first {s : State} {k j : Nat} (hF : FirstReleaseAt s k j) :
    ¬ ReleasedBefore s k j j := by
  unfold ReleasedBefore
  rintro (⟨k', hk', hr⟩ | ⟨-, h⟩)
  · exact hF.2 k' hk' hr
  · exact Nat.lt_irrefl j h

theorem before_succ_of_first {s : State} {k j : Nat} (hF : FirstReleaseAt s k j) (i : Nat) :
    ReleasedBefore s k (j + 1) i ↔ ReleasedBefore s k j i ∨ i = j := by
  unfold ReleasedBefore
  constructor
  · rintro (h | ⟨h1, h2⟩)
    · exact Or.inl (Or.inl h)
    · by_cases hij : i = j
      · exact Or.inr hij
      · exact Or.inl (Or.inr ⟨h1, by omega⟩)
  · rintro ((h | ⟨h1, h2⟩) | hij)
    · exact Or.inl h
    · exact Or.inr ⟨h1, by omega⟩
    · rw [hij]
      exact Or.inr ⟨hF.1, by omega⟩

theorem before_iff_of_not_first {s : State} {k j : Nat} (hF : ¬ FirstReleaseAt s k j) (i : Nat) :
    ReleasedBefore s k (j + 1) i ↔ ReleasedBefore s k j i := by
  unfold ReleasedBefore
  constructor
  · rintro (h | ⟨h1, h2⟩)
    · exact Or.inl h
    · by_cases hij : i = j
      · rw [hij] at h1
        rw [hij]
        exact Or.inl (Classical.byContradiction fun hn => hF ⟨h1, fun k' hk' hr => hn ⟨k', hk', hr⟩⟩)
      · exact Or.inr ⟨h1, by omega⟩
  · rintro (h | ⟨h1, h2⟩)
    · exact Or.inl h
    · exact Or.inr ⟨h1, by omega⟩

theorem before_next (s : State) (k n i : Nat) (hi : i < n) :
    ReleasedBefore s k n i ↔ ReleasedBefore s (k + 1) 0 i := by
  unfold ReleasedBefore
  constructor
  · rintro (⟨k', hk', hr⟩ | ⟨hr, -⟩)
    · exact Or.inl ⟨k', by omega, hr⟩
    · exact Or.inl ⟨k, by omega, hr⟩
  · rintro (⟨k', hk', hr⟩ | ⟨-, h⟩)
    · by_cases hkk : k' < k
      · exact Or.inl ⟨k', hkk, hr⟩
      · have hkk' : k' = k := by omega
        rw [hkk'] at hr
        exact Or.inr ⟨hr, hi⟩
    · exact absurd h (Nat.not_lt_zero _)

theorem before_skip {s : State} {k : Nat} (hW : ¬ WaiterReleases s (s.agentWaiters.getD k default)) (i : Nat) :
    ReleasedBefore s (k + 1) 0 i ↔ ReleasedBefore s k 0 i := by
  unfold ReleasedBefore
  constructor
  · rintro (⟨k', hk', hr⟩ | ⟨-, h⟩)
    · by_cases hkk : k' < k
      · exact Or.inl ⟨k', hkk, hr⟩
      · have hkk' : k' = k := by omega
        rw [hkk'] at hr
        exact absurd hr.1 hW
    · exact absurd h (Nat.not_lt_zero _)
  · rintro (⟨k', hk', hr⟩ | ⟨-, h⟩)
    · exact Or.inl ⟨k', by omega, hr⟩
    · exact absurd h (Nat.not_lt_zero _)

theorem before_end (s : State) (i : Nat) :
    ReleasedBefore s s.agentWaiters.length 0 i ↔ ReleasedAttester s i := by
  unfold ReleasedBefore ReleasedAttester
  constructor
  · rintro (h | ⟨-, h⟩)
    · exact h
    · exact absurd h (Nat.not_lt_zero _)
  · intro h
    exact Or.inl h

/-- What the release's loops keep when they read the `k`-th held start of `D` at the task of index `j`, holding `b`:
the time, every field `releaseFrame` keeps and the tasks' views as in `D`; each task already rejoined
(`ReleasedBefore`) rejoined from `D`'s, every other task as in `D`. -/
def ReleaseInv (D : Stepping) (k j : Nat) (b : Stepping) : Prop :=
  b.«at» = D.«at» ∧ releaseFrame b.s = releaseFrame D.s ∧
    b.s.tasks.map SettleAttest.view = D.s.tasks.map SettleAttest.view ∧
    ∀ i < D.s.tasks.length,
      (ReleasedBefore D.s k j i →
        LackingRules.RejoinedBy (D.s.tasks.getD i default) (b.s.tasks.getD i default)) ∧
      (¬ ReleasedBefore D.s k j i → b.s.tasks.getD i default = D.s.tasks.getD i default)

theorem releaseInv_zero (D : Stepping) : ReleaseInv D 0 0 D :=
  ⟨rfl, rfl, rfl, fun i _ => ⟨fun h => absurd h (before_zero D.s i), fun _ => rfl⟩⟩

theorem releaseInv_length {D c : Stepping} {k j : Nat} (h : ReleaseInv D k j c) :
    c.s.tasks.length = D.s.tasks.length :=
  SettleFrame.length_of_ids (SettleAttest.ids_of_view h.2.2.1)

theorem ReleaseInv.congr {D b : Stepping} {k j k' j' : Nat} (h : ReleaseInv D k j b)
    (hiff : ∀ i < D.s.tasks.length, ReleasedBefore D.s k' j' i ↔ ReleasedBefore D.s k j i) :
    ReleaseInv D k' j' b := by
  obtain ⟨h1, h2, h3, h4⟩ := h
  exact ⟨h1, h2, h3, fun i hi => ⟨fun hb => (h4 i hi).1 ((hiff i hi).mp hb),
    fun hb => (h4 i hi).2 fun hb' => hb ((hiff i hi).mpr hb')⟩⟩

theorem ReleaseInv.stay {D c : Stepping} {k j : Nat} (h : ReleaseInv D k j c) (hF : ¬ FirstReleaseAt D.s k j) :
    ReleaseInv D k (j + 1) c :=
  h.congr fun i _ => before_iff_of_not_first hF i

theorem ReleaseInv.set {D c c' : Stepping} {k j : Nat} (h : ReleaseInv D k j c) (hF : FirstReleaseAt D.s k j)
    (hat : c'.«at» = c.«at») (hfr : releaseFrame c'.s = releaseFrame c.s)
    (hv : c'.s.tasks.map SettleAttest.view = c.s.tasks.map SettleAttest.view)
    (hne : ∀ i, i ≠ j → c'.s.tasks.getD i default = c.s.tasks.getD i default)
    (hjj : LackingRules.RejoinedBy (D.s.tasks.getD j default) (c'.s.tasks.getD j default)) :
    ReleaseInv D k (j + 1) c' := by
  obtain ⟨h1, h2, h3, h4⟩ := h
  refine ⟨hat.trans h1, hfr.trans h2, hv.trans h3, fun i hi => ⟨fun hb => ?_, fun hb => ?_⟩⟩
  · by_cases hij : i = j
    · rw [hij]
      exact hjj
    · rw [hne i hij]
      exact (h4 i hi).1 (((before_succ_of_first hF i).mp hb).resolve_right hij)
  · have hij : i ≠ j := fun he => hb ((before_succ_of_first hF i).mpr (Or.inr he))
    rw [hne i hij]
    exact (h4 i hi).2 fun hb' => hb ((before_succ_of_first hF i).mpr (Or.inl hb'))

theorem ReleaseInv.rejoin {D c : Stepping} {k j : Nat} (h : ReleaseInv D k j c) (hF : FirstReleaseAt D.s k j)
    (hTc : c.s.tasks.getD j default = D.s.tasks.getD j default)
    (hs : (D.s.tasks.getD j default).state = TaskRunning) (hi : implements (D.s.tasks.getD j default) = false)
    (hjc : j < c.s.tasks.length) : ReleaseInv D k (j + 1) (rejoinAttester c j) := by
  have hi' : implements (c.s.tasks.getD j default) = false := by rw [hTc]; exact hi
  have hs' : (c.s.tasks.getD j default).state = TaskRunning := by rw [hTc]; exact hs
  obtain ⟨-, hne, hrj, -⟩ := LackingRules.rejoinAttester_spec c j hjc hi'
  obtain ⟨hat, hfr, hv⟩ := rejoin_kept c j hi' hs'
  rw [hTc] at hrj
  exact h.set hF hat hfr hv hne hrj

theorem ReleaseInv.blocking {D c : Stepping} {k j : Nat} (h : ReleaseInv D k j c) (input : String)
    (identity : AgentIdentity) (t : Task) :
    BlockingAttester c.s input identity t ↔ BlockingAttester D.s input identity t := by
  obtain ⟨-, hfr, hv, -⟩ := h
  obtain ⟨hg, ha, -, ho, hk, hr, hor, -⟩ := releaseFrame_eq hfr
  exact blockingAttester_congr ha hv hk hr ho hor hg input identity t

/-- Where either reading of a held start passes the release's test, the task it is for is the one of `D`: a task
waiting for its agent is no attester the release rejoins, and a rejoined task waits for its join. -/
theorem ReleaseInv.waiterTask_eq {D b : Stepping} {k : Nat} (h : ReleaseInv D k 0 b) {w : AgentWaiter}
    (hw : WaiterReleases D.s w ∨ WaiterReleases b.s w) : waiterTask b.s w = waiterTask D.s w := by
  obtain ⟨-, -, hv, ht⟩ := h
  have hi : taskIndex b.s.tasks w.task = taskIndex D.s.tasks w.task :=
    SettleAttest.taskIndex_ids (SettleAttest.ids_of_view hv) w.task
  have hfound : (taskIndex D.s.tasks w.task).2 = true := by
    rcases hw with hw | hw
    · exact hw.2.2.2.2.1
    · rw [← hi]
      exact hw.2.2.2.2.1
  have hwait : (D.s.tasks.getD (taskIndex D.s.tasks w.task).1 default).wait = WaitAgent ∨
      (b.s.tasks.getD (taskIndex D.s.tasks w.task).1 default).wait = WaitAgent := by
    rcases hw with hw | hw
    · exact Or.inl (invalidAgentWait_waits hw.2.2.2.1)
    · have hx := invalidAgentWait_waits hw.2.2.2.1
      rw [hi] at hx
      exact Or.inr hx
  obtain ⟨hR, hS⟩ := ht _ (SettleFrame.taskIndex_bound hfound)
  unfold waiterTask
  rw [hi]
  rcases Classical.em (ReleasedBefore D.s k 0 (taskIndex D.s.tasks w.task).1) with hrb | hrb
  · exfalso
    have hRB := hR hrb
    rcases hrb with ⟨k', -, hr⟩ | ⟨-, h0⟩
    · have hwD : (D.s.tasks.getD (taskIndex D.s.tasks w.task).1 default).wait = "" := hr.2.2.2.2.1
      rcases hwait with hx | hx
      · rw [hwD] at hx
        exact absurd hx (by decide)
      · by_cases ok0 : (stepAt (D.s.tasks.getD (taskIndex D.s.tasks w.task).1 default)
            (firstAttesting (D.s.tasks.getD (taskIndex D.s.tasks w.task).1 default))).2 = true
        · rw [hRB.1 ok0] at hx
          have hj : (SettleAttest.Rejoined (D.s.tasks.getD (taskIndex D.s.tasks w.task).1 default)).wait =
              WaitJoin := rfl
          rw [hj] at hx
          exact absurd hx (by decide)
        · rw [hRB.2 (Bool.eq_false_iff.mpr ok0), hwD] at hx
          exact absurd hx (by decide)
    · exact Nat.not_lt_zero _ h0
  · exact hS hrb

/-! ### The loops meet the chain -/

/-- One pass of `rejoinBlockingAttesters`' loop, at the task of index `j`, for a held start the release's test passes
in `D`. -/
theorem attester_step {D b c : Stepping} {k j : Nat}
    (hW : WaiterReleases D.s (D.s.agentWaiters.getD k default)) (hj : j < D.s.tasks.length)
    (hc : PassChain (AttesterStep D.s k) b j c ∧ ReleaseInv D k j c) :
    ∃ c', attesterBody (waiterTask D.s (D.s.agentWaiters.getD k default)).id
        (waiterIdentity D.s (D.s.agentWaiters.getD k default)) j c = ForInStep.yield c' ∧
      (PassChain (AttesterStep D.s k) b (j + 1) c' ∧ ReleaseInv D k (j + 1) c') := by
  obtain ⟨hch, hinv⟩ := hc
  have hT := hinv.2.2.2 j hj
  have hBA := hinv.blocking (waiterTask D.s (D.s.agentWaiters.getD k default)).id
    (waiterIdentity D.s (D.s.agentWaiters.getD k default))
  rcases Classical.em (FirstReleaseAt D.s k j) with hF | hF
  · have hTc : c.s.tasks.getD j default = D.s.tasks.getD j default := hT.2 (not_before_self_of_first hF)
    have hBD := hF.1.2
    have hBc : BlockingAttester c.s (waiterTask D.s (D.s.agentWaiters.getD k default)).id
        (waiterIdentity D.s (D.s.agentWaiters.getD k default)) (c.s.tasks.getD j default) := by
      rw [hBA, hTc]
      exact hBD
    obtain ⟨-, -, hs, -, -, hi, -⟩ := hBD
    have hi' : implements (c.s.tasks.getD j default) = false := by rw [hTc]; exact hi
    refine ⟨rejoinAttester c j, attesterBody_go hBc,
      hch.extend ⟨fun _ => attesterRejoined_rejoin c j hi', fun hn => absurd hF hn⟩, ?_⟩
    exact hinv.rejoin hF hTc hs hi (by rw [releaseInv_length hinv]; exact hj)
  · refine ⟨c, ?_, hch.extend ⟨fun h => absurd h hF, fun _ => rfl⟩, hinv.stay hF⟩
    rcases Classical.em (BlockingAttester c.s (waiterTask D.s (D.s.agentWaiters.getD k default)).id
        (waiterIdentity D.s (D.s.agentWaiters.getD k default)) (c.s.tasks.getD j default)) with hBc | hBc
    · have hwait : (c.s.tasks.getD j default).wait = "" := hBc.2.2.2.1
      have hok : (stepAt (c.s.tasks.getD j default) (firstAttesting (c.s.tasks.getD j default))).2 = false := by
        rcases Classical.em (ReleasedBefore D.s k j j) with hrb | hrb
        · have hR := hT.1 hrb
          by_cases ok0 : (stepAt (D.s.tasks.getD j default) (firstAttesting (D.s.tasks.getD j default))).2 = true
          · rw [hR.1 ok0] at hwait
            have hjw : (SettleAttest.Rejoined (D.s.tasks.getD j default)).wait = WaitJoin := rfl
            rw [hjw] at hwait
            exact absurd hwait (by decide)
          · rw [hR.2 (Bool.eq_false_iff.mpr ok0)]
            exact Bool.eq_false_iff.mpr ok0
        · have hEq := hT.2 hrb
          have hB0 := (hBA _).mp hBc
          rw [hEq] at hB0
          have hex : ∃ i < k, ReleasesAt D.s i j :=
            Classical.byContradiction fun hn => hF ⟨⟨hW, hB0⟩, fun i hi hr => hn ⟨i, hi, hr⟩⟩
          exact (hrb (Or.inl hex)).elim
      rw [attesterBody_go hBc, SettleAttest.rejoin_noop c j hok]
    · exact attesterBody_skip hBc

/-- `rejoinBlockingAttesters` for a held start the release's test passes in `D`: the start's pass of the chain. -/
theorem attesters_released {D b : Stepping} {k : Nat}
    (hW : WaiterReleases D.s (D.s.agentWaiters.getD k default)) (hb : ReleaseInv D k 0 b) :
    WaiterPass D.s k b (rejoinBlockingAttesters b (waiterTask D.s (D.s.agentWaiters.getD k default)).id
        (waiterIdentity D.s (D.s.agentWaiters.getD k default))) ∧
      ReleaseInv D k D.s.tasks.length (rejoinBlockingAttesters b
        (waiterTask D.s (D.s.agentWaiters.getD k default)).id
        (waiterIdentity D.s (D.s.agentWaiters.getD k default))) := by
  rw [rejoinBlockingAttesters_eq, releaseInv_length hb]
  exact forIn_range_pos D.s.tasks.length b
    (attesterBody (waiterTask D.s (D.s.agentWaiters.getD k default)).id
      (waiterIdentity D.s (D.s.agentWaiters.getD k default)))
    (fun j c => PassChain (AttesterStep D.s k) b j c ∧ ReleaseInv D k j c) ⟨PassChain.refl b, hb⟩
    (fun _ _ hj hc => attester_step hW hj hc)

/-- One pass of `releaseBlockingAttesters`' loop, at the `k`-th held start of `D`. -/
theorem waiter_step {D b : Stepping} {k : Nat}
    (hb : PassChain (WaiterPass D.s) D k b ∧ ReleaseInv D k 0 b) :
    ∃ b', releaseBody (D.s.agentWaiters.getD k default) b = ForInStep.yield b' ∧
      (PassChain (WaiterPass D.s) D (k + 1) b' ∧ ReleaseInv D (k + 1) 0 b') := by
  obtain ⟨hch, hinv⟩ := hb
  obtain ⟨hg, -, -, ho, hkn, hra, -⟩ := releaseFrame_eq hinv.2.1
  have hids : b.s.tasks.map (·.id) = D.s.tasks.map (·.id) := SettleAttest.ids_of_view hinv.2.2.1
  rcases Classical.em (WaiterReleases D.s (D.s.agentWaiters.getD k default)) with hW | hW
  · have ht := hinv.waiterTask_eq (Or.inl hW)
    obtain ⟨hiff, hid⟩ := waiterReleases_congr hg ho hids hkn hra (D.s.agentWaiters.getD k default) ht
    obtain ⟨hpass, hinv'⟩ := attesters_released hW hinv
    refine ⟨rejoinBlockingAttesters b (waiterTask D.s (D.s.agentWaiters.getD k default)).id
      (waiterIdentity D.s (D.s.agentWaiters.getD k default)), ?_, hch.extend hpass,
      hinv'.congr fun i hi => (before_next D.s k D.s.tasks.length i hi).symm⟩
    rw [releaseBody_go (hiff.mpr hW), ht, hid]
  · have hWb : ¬ WaiterReleases b.s (D.s.agentWaiters.getD k default) := fun hWb =>
      hW ((waiterReleases_congr hg ho hids hkn hra _ (hinv.waiterTask_eq (Or.inr hWb))).1.mp hWb)
    exact ⟨b, releaseBody_skip hWb,
      hch.extend ⟨fun _ => b, rfl, rfl, fun j _ => ⟨fun hF => absurd hF.1.1 hW, fun _ => rfl⟩⟩,
      hinv.congr fun i _ => before_skip hW i⟩

theorem release_waiters_loop (D : Stepping) :
    ReleaseChain D (Id.run (forIn D.s.agentWaiters D releaseBody)) ∧
      ReleaseInv D D.s.agentWaiters.length 0 (Id.run (forIn D.s.agentWaiters D releaseBody)) :=
  SettleFrame.forIn_pos D.s.agentWaiters D releaseBody
    (fun k b => PassChain (WaiterPass D.s) D k b ∧ ReleaseInv D k 0 b) ⟨PassChain.refl D, releaseInv_zero D⟩
    (fun _ _ _ hb => waiter_step hb)

/-- **The copy's release meets the rule**: `releaseBlockingAttesters` is the release `AgentsReleased` states, from any
stepping, with no assumption. -/
theorem agentsReleased_release (D : Stepping) : AgentsReleased D (releaseBlockingAttesters D) := by
  refine ⟨fun h => ?_, fun ha hl => ?_⟩
  · have hc : (!D.s.attests || D.s.lingers) = true := by
      rcases h with h | h <;> simp [h]
    rw [releaseBlockingAttesters_eq, if_pos hc]
  · have hc : ¬ (!D.s.attests || D.s.lingers) = true := by simp [ha, hl]
    rw [releaseBlockingAttesters_eq, if_neg hc]
    obtain ⟨hch, hat, hfr, hv, ht⟩ := release_waiters_loop D
    refine ⟨hat, hfr, SettleFrame.length_of_ids (SettleAttest.ids_of_view hv), fun j hj => ⟨fun hr => ?_, fun hr => ?_⟩,
      hch⟩
    · exact (ht j hj).1 ((before_end D.s j).mpr hr)
    · exact (ht j hj).2 fun hb => hr ((before_end D.s j).mp hb)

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
states); then, where the plan attests and the tree does not linger, each attester holding the agent that a start the
core holds for a returned input waits for is rejoined (`AgentsReleased`: every test read in the stepping
the return pass left, the rejoins in the pass's order, each exact); then each open run that is over ends again, in
`OpenRuns`' order (`RunsEnded`). Each pass works on the stepping the pass before it left, and the `Settle`'s state and
effects are the last one's.

`hN` is the input's distinct-task-ids contract, as `settle_moves` takes it: the step finds a task by its id.
-/
theorem settle_passes (s : State) (t : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
<<<<<<< HEAD
    ∃ A B C D E F : Stepping,
      AttestationsRepeated { s, effects := [], «at» := t } A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ AgentsReleased (returnLacking D) E ∧ RunsEnded none E F ∧
        settle s t = (F.s, F.effects) := by
  have hR := runsEnded_endOverRuns (settleAttestations { s, effects := [], «at» := t }) none
  have hNB : ((endOverRuns (settleAttestations { s, effects := [], «at» := t }) none).s.tasks.map (·.id)).Nodup := by
    rw [hR]
    show ((settleAttestations { s, effects := [], «at» := t }).s.tasks.map (·.id)).Nodup
    rw [(SettleFrame.settled_settle _ hN).2.2.1]
||||||| 78952305fa53
    ∃ A B C D : Stepping,
      AttestationsRepeated { s, effects := [], «at» := t } A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ settle s t = ((returnLacking D).s, (returnLacking D).effects) := by
  have hR := runsEnded_endOverRuns (settleAttestations { s, effects := [], «at» := t }) none
  have hNB : ((endOverRuns (settleAttestations { s, effects := [], «at» := t }) none).s.tasks.map (·.id)).Nodup := by
    rw [hR]
    show ((settleAttestations { s, effects := [], «at» := t }).s.tasks.map (·.id)).Nodup
    rw [(SettleFrame.settled_settle _ hN).2.2.1]
=======
    ∃ R A B C D : Stepping,
      VerifyingReleased { s, effects := [], «at» := t } R ∧
      AttestationsRepeated R A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ settle s t = ((returnLacking D).s, (returnLacking D).effects) := by
  have hNR : ((releaseVerifying { s, effects := [], «at» := t }).s.tasks.map (·.id)).Nodup := by
    rw [releaseVerifying_ids]
>>>>>>> origin/main
    exact hN
<<<<<<< HEAD
  exact ⟨_, _, _, _, _, _, copy_repeated _ hN, hR, heldReleased_releaseHeldRetro _ hNB, joinedAgain_joinCarried _,
    agentsReleased_release _, runsEnded_endOverRuns _ none, rfl⟩
||||||| 78952305fa53
  exact ⟨_, _, _, _, copy_repeated _ hN, hR, heldReleased_releaseHeldRetro _ hNB, joinedAgain_joinCarried _, rfl⟩
=======
  have hR := runsEnded_endOverRuns (settleAttestations (releaseVerifying { s, effects := [], «at» := t })) none
  have hNB : ((endOverRuns (settleAttestations (releaseVerifying { s, effects := [], «at» := t }))
      none).s.tasks.map (·.id)).Nodup := by
    rw [hR]
    show ((settleAttestations (releaseVerifying { s, effects := [], «at» := t })).s.tasks.map (·.id)).Nodup
    rw [(SettleFrame.settled_settle _ hNR).2.2.1]
    exact hNR
  exact ⟨_, _, _, _, _, rfl, copy_repeated _ hNR, hR, heldReleased_releaseHeldRetro _ hNB,
    joinedAgain_joinCarried _, rfl⟩
>>>>>>> origin/main

/-- `settle_passes` over a step function `f`: doc.go "A Settle at time t", at every input with distinct task ids and
<<<<<<< HEAD
every event of kind `Settle`, whatever its other fields, `f`'s answer to it is the seven passes in their order from the
event's time (the attestation settle, the run end, the release of the held retros, the carried joins, the return pass,
the release of the attesters holding an agent a returned input waits for, the run end), each run end ending only the
runs that are over. -/
||||||| 78952305fa53
every event of kind `Settle`, whatever its other fields, `f`'s answer to it is the five passes in their order from the
event's time, the run end ending only the runs that are over. -/
=======
every event of kind `Settle`, whatever its other fields, `f`'s answer to it is the six passes in their order from the
event's time, the run end ending only the runs that are over. -/
>>>>>>> origin/main
def SettlePassesAt (f : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventSettle → (s.tasks.map (·.id)).Nodup →
<<<<<<< HEAD
    ∃ A B C D E F : Stepping,
      AttestationsRepeated { s, effects := [], «at» := e.«at» } A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ AgentsReleased (returnLacking D) E ∧ RunsEnded none E F ∧ f s e = (F.s, F.effects)
||||||| 78952305fa53
    ∃ A B C D : Stepping,
      AttestationsRepeated { s, effects := [], «at» := e.«at» } A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ f s e = ((returnLacking D).s, (returnLacking D).effects)
=======
    ∃ R A B C D : Stepping,
      VerifyingReleased { s, effects := [], «at» := e.«at» } R ∧
      AttestationsRepeated R A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ f s e = ((returnLacking D).s, (returnLacking D).effects)
>>>>>>> origin/main

/-- `SettlePassesAt` read at `NewSettle t`. -/
theorem SettlePassesAt.at_newSettle {f : State → Event → State × List Effect} (h : SettlePassesAt f) (s : State)
    (t : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
<<<<<<< HEAD
    ∃ A B C D E F : Stepping,
      AttestationsRepeated { s, effects := [], «at» := t } A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ AgentsReleased (returnLacking D) E ∧ RunsEnded none E F ∧
        f s (NewSettle t) = (F.s, F.effects) :=
||||||| 78952305fa53
    ∃ A B C D : Stepping,
      AttestationsRepeated { s, effects := [], «at» := t } A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ f s (NewSettle t) = ((returnLacking D).s, (returnLacking D).effects) :=
=======
    ∃ R A B C D : Stepping,
      VerifyingReleased { s, effects := [], «at» := t } R ∧
      AttestationsRepeated R A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ f s (NewSettle t) = ((returnLacking D).s, (returnLacking D).effects) :=
>>>>>>> origin/main
  h s (NewSettle t) rfl hN

theorem step_settle_at (s : State) (t : Core.Time) : step s (NewSettle t) = settle s t := by
  simp [step, NewSettle, EventSettle, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable,
    EventAwaitAgent]

/-- The copy's `step` answers every event of kind `Settle` with `settle` at the event's time, reading no other field. -/
theorem step_settle_kind {s : State} {e : Event} (he : e.kind = EventSettle) : step s e = settle s e.«at» := by
  simp [step, he, EventSettle, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent]

/-- The copy's `step` meets `SettlePassesAt`. -/
theorem settle_passes_step : SettlePassesAt step := fun s e he hN => by
<<<<<<< HEAD
  obtain ⟨A, B, C, D, E, F, hA, hB, hC, hD, hE, hF, hS⟩ := settle_passes s e.«at» hN
  exact ⟨A, B, C, D, E, F, hA, hB, hC, hD, hE, hF, (step_settle_kind he).trans hS⟩
||||||| 78952305fa53
  obtain ⟨A, B, C, D, hA, hB, hC, hD, hS⟩ := settle_passes s e.«at» hN
  exact ⟨A, B, C, D, hA, hB, hC, hD, (step_settle_kind he).trans hS⟩
=======
  obtain ⟨R, A, B, C, D, hR0, hA, hB, hC, hD, hS⟩ := settle_passes s e.«at» hN
  exact ⟨R, A, B, C, D, hR0, hA, hB, hC, hD, (step_settle_kind he).trans hS⟩
>>>>>>> origin/main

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

/-- info: 'Workflow.settle_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_passes
/-- info: 'Workflow.settle_passes_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_passes_coverage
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
